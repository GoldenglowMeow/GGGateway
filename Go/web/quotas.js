'use strict';
const tierOrder = ['Ultra', 'Pro', 'Free'];
const quotaTierFor = (t) => (t === 'ProTrial' ? 'Pro' : t === 'UltraTrial' ? 'Ultra' : tierOrder.includes(t) ? t : 'Free');
const modelFamilies = [['gemini-4', 'Gemini 4'], ['gemini-3', 'Gemini 3'], ['gemma', 'Gemma']];

const restrictionText = (hit) =>
  ({ requests: '次数已耗尽', tokens: 'Token 已耗尽', both: '次数和 Token 已耗尽' })[hit] || '';
let quotaPeriod = 'day',
  unused = false;
const previousQuota = () => page === 'quota' && quotaPeriod === 'previous';
function quotaUsage(a, name) {
  const past = previousQuota();
  const u = (past ? priorByModel : usageByModel).get(a.id + '/' + name);
  const cooled = !past && a.cooldowns?.[name] > Date.now();
  const why = cooled ? a.cooldownKinds?.[name] : '';
  const cutoff = Math.max(past ? 0 : a.clearedAt || 0, u?.successAt || 0);
  const req = why === 'requests' || why === 'both' || Math.max(u?.requestsAt || 0, u?.bothAt || 0) > cutoff;
  const tok = why === 'tokens' || why === 'both' || Math.max(u?.tokensAt || 0, u?.bothAt || 0) > cutoff;
  const hit = req && tok ? 'both' : req ? 'requests' : tok ? 'tokens' : '';
  const retryable = !!hit && !past && state.options?.retryPolicy?.dailyCooldown === false;
  return {
    usage: u,
    cooled, retryable,
    hit: retryable ? '' : hit,
    calls: u?.accepted || 0,
    tokens: u?.spent || 0,
  };
}
function accountAmounts(i, a) {
  const name = models[i][0],
    u = quotaUsage(a, name);
  const tier = quotaTierFor(a.tier);
  const q = state.quota[tier]?.['pg-' + name];
  const requests = q?.maxRequests >= 0 ? q.maxRequests : null,
    tokens = q?.maxTokens >= 0 ? q.maxTokens : null;
  const access = state.quotaAccess;
  const allowed = access
    ? !!access[name]?.includes(a.id) && !(a.cooldowns?.[name] > Date.now())
    : canUseModel(a, i);
  const available = previousQuota()
    ? !!u.usage || (!!q && !(requests === 0 && tokens === 0) &&
        tierOrder.indexOf(tier) <= tierOrder.indexOf(quotaTierFor(models[i].info.tier)) &&
        !(models[i].info.paidOnly && a.tier?.endsWith('Trial')))
    : !state.paused && accountAvailable(a) && allowed && !(requests === 0 && tokens === 0);
  const visible = !!u.usage || u.cooled || available;
  const dim = (used, max, hit) => {
    const solid = max == null ? 0 : Math.min(used, max);
    return {
      used,
      max,
      solid,
      locked: max != null && (!available || u.hit) ? max - solid : 0,
      hit: u.hit === hit || u.hit === 'both',
    };
  };
  return {
    a,
    visible,
    hit: u.hit,
    retryable: u.retryable && available && !u.cooled,
    available,
    req: dim(u.calls, requests, 'requests'),
    tok: dim(u.tokens, tokens, 'tokens'),
    remaining: !available || u.hit ? 0 : requests == null ? null : Math.max(0, requests - u.calls),
  };
}
function quotaData(i, pool) {
  // Only surface models seen in the selected cycle, but include other
  // accounts known to that cycle when adding up the pool's allowance.
  if (previousQuota() && !priorModels.has(models[i][0])) pool = [];
  const items = pool.map((a) => accountAmounts(i, a)).filter((v) => v.visible),
    blocked = items.filter((v) => v.hit).length;
  const combine = (key) => {
    const dims = items.map((v) => v[key]);
    return {
      used: total(dims, (v) => v.used),
      max: dims.length && dims.every((v) => v.max != null) ? total(dims, (v) => v.max) : null,
      solid: total(dims, (v) => v.solid),
      locked: total(dims, (v) => v.locked),
      hit: dims.length > 0 && dims.every((v) => v.hit),
    };
  };
  const req = combine('req'),
    tok = combine('tok'),
    exhausted = blocked > 0 && blocked === items.length;
  const remaining =
    !items.length || items.some((v) => v.remaining == null) ? null : total(items, (v) => v.remaining);
  const free = items.filter((v) => v.available && !v.hit).length;
  let note = '';
  if (exhausted) note = req.hit ? '次数已耗尽' : tok.hit ? 'Token 已耗尽' : '额度已耗尽';
  else if (!free) note = '暂无可调度账号';
  else if (blocked) note = blocked + ' 个账号额度耗尽';
  else if (items.some(v => v.retryable)) note = '曾触发限额 · 可重试';
  else if (remaining === 0) note = '已达预估上限';
  return {
    items,
    blocked,
    free,
    exhausted,
    note,
    req,
    tok,
    used: req.used,
    tokens: tok.used,
    remaining,
    name: models[i][0],
  };
}

const qToken = (n) =>
  n >= 1e6 ? Number((n / 1e6).toFixed(2)) + 'M' : n >= 10000 ? Number((n / 1000).toFixed(1)) + 'K' : fmt(n);
function quotaGauge(row, field, compact = false) {
  const label = field === 'req' ? '次数' : 'Token';
  const { used, max, solid, locked, hit } = row[field];
  const exhausted = row.hit || row.exhausted;
  const show = label === 'Token' ? qToken : fmt;
  const tone = hit
    ? 'limitRed'
    : max > 0 && (solid >= max || ((solid + locked) / max >= 0.8 && solid + locked < max))
      ? 'limitAmber'
      : '';
  const value = show(used) + ' <span>/ ' + (max == null ? '—' : show(max)) + '</span>';
  const w = max > 0 && solid ? Math.max(2, (solid * 100) / max) : 0;
  const stripe = max > 0 ? Math.min(100 - w, (locked * 100) / max) : 0;
  const desc =
    label +
    ' ' +
    fmt(used) +
    ' / ' +
    (max == null ? '上限未知' : fmt(max)) +
    (locked ? '，其中 ' + fmt(locked) + ' 暂不可用' : '');
  const track =
    '<span aria-hidden="true" class="qTrack' +
    (max == null ? ' unknown' : '') +
    (exhausted ? ' exhausted' : '') +
    '">' +
    (w ? '<i style="width:' + w + '%"></i>' : '') +
    (stripe ? '<i class="locked" style="width:' + stripe + '%"></i>' : '') +
    '</span>';
  return (
    '<span class="qGauge ' +
    tone +
    '" title="' +
    desc +
    '" aria-label="' +
    desc +
    '"><span class="qGaugeValue">' +
    (compact ? '<small>' + label + '</small>' : '') +
    '<span>' +
    value +
    '</span></span>' +
    track +
    '</span>'
  );
}
function gaugePair(row) {
  return '<span class="qPair">' + quotaGauge(row, 'req', true) + quotaGauge(row, 'tok', true) + '</span>';
}
const remainingText = (row, withUnit = true) =>
  row.remaining == null ? '未知' : fmt(row.remaining) + (withUnit ? ' 次' : '');
function remainingTitle(row, withUnit = true) {
  const tone =
    row.hit || row.exhausted
      ? 'limitRed'
      : row.remaining == null
        ? 'muted'
        : row.remaining === 0
          ? 'limitAmber'
          : '';
  return '<span class="qRemaining ' + tone + '">' + remainingText(row, withUnit) + '</span>';
}
function quotaRow(m, i, stats) {
  const status = stats.note
    ? '<span class="qLimitLabel ' +
      (stats.exhausted ? 'limitRed' : stats.blocked ? 'sub' : 'limitAmber') +
      '">' +
      stats.note +
      '</span>'
    : '';
  const name = '<span class="qTitle"><span class="mono">pg-' + esc(m) + '</span>' + status + '</span>';
  const cls = 'qItem gridrow ' + (i === model && detailOn ? 'active' : '');
  const content = phone()
    ? '<span class="qLine">' + name + remainingTitle(stats) + '</span>' + gaugePair(stats)
    : name + quotaGauge(stats, 'req') + quotaGauge(stats, 'tok') + remainingTitle(stats, false);
  return act(
    'model:' + i,
    content,
    cls,
    'pg-' + m + ' · ' + (stats.note ? stats.note + ' · ' : '') + '剩余 ' + remainingText(stats),
  );
}
function quotaFootnote() {
  return '<div class="qLegend"><span><i class="qSwatch locked"></i>暂不可用，已从余量中扣除</span><span><i class="qSwatch unknown"></i>上限未知</span></div>';
}
function quotaBreakdown(row, byAccount) {
  const target = row.a.historical
    ? 'quotaCalls:' + row.a.id
    : byAccount
      ? 'quotaFor:' + row.i + '-' + row.a.id
      : 'account:' + row.a.id;
  const name = byAccount
    ? '<span class="mono">' + esc(models[row.i][0]) + '</span>'
    : '<b class="nowrap">' + esc(row.a.n) + '</b>' + tier(row.a.tier);
  const caption = row.retryable ? '曾触发限额 · 可重试' : row.hit
    ? restrictionText(row.hit)
    : !row.available
      ? '当前不可调度'
      : row.remaining === 0
        ? '已达预估上限'
        : '';
  return act(
    target,
    '<span class="qLine"><span class="qIdentity">' +
      name +
      '</span>' +
      remainingTitle(row) +
      '</span>' +
      gaugePair(row) +
      (caption ? '<span class="qHint ' + (row.hit ? 'limitRed' : 'sub') + '">' + caption + '</span>' : ''),
    'qEntry',
    row.a.historical ? '查看 ' + row.a.n + ' 的模型调用记录'
      : byAccount ? '查看 ' + models[row.i][0] + ' 额度' : '查看 ' + row.a.n + ' 账号详情',
  );
}
const quotaClock = () =>
  '<div class="inline quotaClock">' + icon('clock', 14) + '<span id="reset"></span></div>';
function quotaDetail(stats) {
  const count = stats.items.length;
  const label = previousQuota()
    ? '上周期结束时剩余'
    : stats.exhausted
      ? scopeAccount === 'all'
        ? '全池额度已耗尽'
        : stats.note
      : !stats.free
        ? '暂无可调度账号'
        : scopeAccount !== 'all'
          ? '可用余量'
          : stats.free + ' / ' + count + ' 个账号可用';
  return (
    '<div class="qSummary"><div class="qLine"><span class="' +
    (stats.exhausted ? 'limitRed' : 'sub') +
    '">' +
    label +
    '</span>' +
    remainingTitle(stats) +
    '</div>' +
    (count > 1 ? gaugePair(stats) : '') +
    '</div>' +
    (count > 1 ? '<h3>分账号用量</h3>' : '') +
    '<div class="qEntries">' +
    stats.items.map((v) => quotaBreakdown(v, false)).join('') +
    '</div>'
  );
}
function quotaBars(a) {
  const current = models
    .map((m, i) => ({ ...accountAmounts(i, a), i }))
    .filter((x) => x.req.used || x.tok.used || x.hit);
  current.sort((a, b) => Number(!!b.hit) - Number(!!a.hit) || b.req.used - a.req.used);
  return current.length
    ? '<div class="qEntries">' +
        current
          .slice(0, 3)
          .map((v) => quotaBreakdown(v, true))
          .join('') +
        '</div>'
    : '<p class="desc">本周期暂无调用</p>';
}
function overviewQuotaRows() {
  const pool = quotaAccounts();
  const prior = new Map();
  for (const { model, accepted } of state.previousStats || []) {
    if (accepted) prior.set(model, (prior.get(model) || 0) + accepted);
  }
  // Keep the catalog order for ties. Previous usage only affects ranking, never today's limits.
  return models
    .map((m, i) => (m.info.historyOnly ? null : { ...quotaData(i, pool), i }))
    .filter((row) => row?.items.length)
    .sort((a, b) => b.used - a.used || (prior.get(b.name) || 0) - (prior.get(a.name) || 0))
    .slice(0, 5);
}
function overviewQuota() {
  const rows = overviewQuotaRows().map((row) => {
    const status = row.note || (row.remaining == null ? '上限未知' : '剩余 ' + remainingText(row));
    const tone = row.exhausted ? 'limitRed' : row.remaining === 0 && row.free ? 'limitAmber' : 'sub';
    return act(
      'crossModel:' + encodeURIComponent(row.name),
      `<span class="qLine"><span class="qIdentity mono nowrap">${esc(row.name)}</span><span class="qHint ${tone}">${esc(status)}</span></span>` +
        gaugePair(row),
      'qEntry',
      '查看 ' + row.name + ' 的模型额度 · ' + status,
    );
  });
  return panel(
    '模型额度',
    rows.length ? `<div class="overviewQuota">${rows.join('')}</div>` : '<div class="empty">暂无可用模型额度</div>',
    link('go:quota', '查看全部'),
  );
}
function quotaFlag(a) {
  if (!a.enabled || a.problem || !a.limited) return '';
  return (
    '<span class="modelWarning" title="' +
    esc(
      Object.keys(a.cooldowns)
        .filter((k) => k !== '*')
        .join('、'),
    ) +
    '">' +
    limitedCount(a) +
    ' 个模型受限</span>'
  );
}
function quotaAccounts() {
  const active = new Map(accounts.map((a) => [a.id, a]));
  const past = previousQuota();
  const list = past ? new Map() : new Map(active);
  for (const row of (past ? state.previousStats : state.stats) || []) {
    if (!row.id) continue;
    if (!list.has(row.id)) {
      const current = active.get(row.id);
      list.set(row.id, current ? { ...current } :
        { id: row.id, n: row.label || '历史账号', tier: row.tier, historical: true });
    }
    const a = list.get(row.id);
    // A single cycle-level tier drives both the badge and every model's cap.
    if (past && row.tier && (row.tierAt || 0) >= (a.tierAt || 0)) {
      a.tierAt = row.tierAt || 0;
      a.tier = row.tier;
    }
  }
  return Array.from(list.values());
}

function quotaScope() {
  const options = quotaAccounts();
  const account = options.find(a => a.id === scopeAccount);
  if (!account) scopeAccount = 'all';
  return account ? [account] : options;
}

function openModelRecords(index, accountID) {
  if (page === 'quota') quotaScope();
  const name = models[index]?.[0];
  const prev = previousQuota();
  const owner = accountID ?? (page === 'quota' ? scopeAccount : 'all');
  if (!name) return;
  return go('calls', () => {
    scopeModel = name;
    scopeAccount = owner;
    if (prev) period = 'previous';
  });
}

function openRelatedModel(name) {
  const index = models.findIndex(m => m[0] === name);
  if (index < 0 || (page !== 'quota' && !quotaData(index, quotaAccounts()).items.length))
    return toast('该模型当前没有可查看的额度');
  go(page === 'quota' ? 'models' : 'quota', () => {
    model = index;
    if (phone()) pane = 'model';
  });
  if (!phone()) $('.catalogList .gridrow.active')?.scrollIntoView({ block: 'nearest' });
}

function modelQuotaLink(i) {
  const m = models[i];
  if (!m || m.info.historyOnly) return '';
  const quota = page === 'quota';
  const unavailable = !quota && !quotaData(i, quotaAccounts()).items.length;
  return act('crossModel:' + encodeURIComponent(m[0]), quota ? '模型详情' : '模型额度', 'soft',
    unavailable ? '该模型当前没有可查看的额度' : '', unavailable ? 'disabled' : '');
}

const quotaSelect = () =>
  drop('account', '账号', [['all', '全部账号'], ...quotaAccounts().map((a) => [a.id, a.n])], scopeAccount);
const catalogNotice = () =>
  state.fallback ? notice('当前使用内置模型列表', '获取到账号模型目录后会自动更新。') : '';
const quotaOptions = () =>
  drop(
    'quotaPeriod',
    '额度周期',
    [
      ['day', '本额度周期'],
      ['previous', '上一额度周期'],
    ],
    quotaPeriod,
  ) +
  quotaSelect() +
  act('unused', unused ? '显示所有模型' : '仅看已用', unused ? 'soft' : 'btn');
// The model detail switch changes only the ID shown and copied in this pane.
let searchForModel = '';
const detailModelID = (name) =>
  'pg-' + name + (page === 'models' && name && searchForModel === name ? '-search' : '');

function gallery() {
  const quota = page === 'quota';
  const poolAccounts = quota ? quotaScope() : [];
  const stats = quota ? models.map((_, i) => quotaData(i, poolAccounts)) : [];
  const ms = models
    .map((m, i) => [...m, i])
    .filter(
      ([k, n, t, inp, out, all, i]) =>
        ('pg-' + k + ' ' + n).toLowerCase().includes(q.toLowerCase()) &&
        (quota
          ? (!unused || stats[i].used || stats[i].tokens || stats[i].blocked) &&
            (stats[i].items.length || (scopeAccount === 'all' && !previousQuota() && !accounts.length))
          : !models[i].info.historyOnly && (scope === 'all' || k.startsWith(scope))),
    );
  if (ms.length && !ms.some((x) => x[6] === model)) model = ms[0][6];
  const title = quota ? '模型额度' : '模型目录';
  const cols = quota
    ? [
        ['模型', '', 'name'],
        ['已用次数', '', 'used'],
        ['已用 Token', 'token', 'tokens'],
        ['剩余次数', 'rightTxt', 'remaining'],
      ]
    : [
        ['模型'],
        ['等级'],
        ['输入上限', 'rightTxt limits'],
        ['单次输出', 'rightTxt limits'],
        ['可用', 'rightTxt'],
      ];

  if (quota) orderRows(ms, (x) => stats[x[6]][sortKey]);
  const list = ms
    .map(([k, n, t, inp, out, all, i]) => {
      if (quota) return quotaRow(k, i, stats[i]);
      const pool = legal().filter((a) => canUseModel(a, i));
      const row = `<div><b>${esc(n)}</b><small class="mono nowrap">pg-${esc(k)}</small></div>${t === 'Free' ? '<span class="muted">不限</span>' : tier(t)}<span class="rightTxt limits">${inp ? fmt(inp) : '—'}</span><span class="rightTxt limits">${out ? fmt(out) : '—'}</span><span class="rightTxt">${pool.length} 个</span>`;
      const cls = 'gridrow ' + (i === model && detailOn ? 'active' : '');
      if (!quota && !phone())
        return (
          '<div class="' +
          cls +
          '" role="button" tabindex="0" data-action="model:' +
          i +
          '">' +
          row
            .replace('<small class="mono nowrap">', '<small class="modelID"><span class="mono nowrap">')
            .replace(
              '</small>',
              '</span>' + ico('copyOne:' + i, 'copy', '复制模型 ID', 15, 'rowCopy') + '</small>',
            ) +
          '</div>'
        );
      return act('model:' + i, row, cls, n);
    })
    .join('');
  const m = models[model];
  const summary = !m
    ? ''
    : quota
      ? quotaDetail(stats[model])
      : kv('附加 Google 搜索后缀', toggle('modelSearch', searchForModel === m[0], '附加 Google 搜索后缀')) +
        (m.info.version ? kv('版本', esc(m.info.version)) : '') +
        (m[3] ? kv('输入上限', fmt(m[3])) : '') +
        (m[4] && m[5] > m[4]
          ? kv('单次输出上限', fmt(m[4])) + kv('总输出上限', fmt(m[5]))
          : m[4] || m[5]
            ? kv('输出上限', fmt(m[4] || m[5]))
            : '') +
        (m.info.accounts?.length
          ? kv(
              '可调度账号',
              legal()
                .filter((a) => canUseModel(a, model))
                .map((a) => esc(a.n))
                .join('、') || '暂无',
            )
          : '') +
        (m.info.description && m.info.description !== m[1] ? explain(esc(m.info.description)) : '') +
        (!m.info.levels?.length
          ? ''
          : '<h3>思考档位</h3>' +
            m.info.levels
              .map((v) =>
                kv(
                  '<span class="mono modelVariantID">' + esc(detailModelID(m[0]) + '-' + v) + '</span>',
                  ico('copy:level-' + v, 'copy', '复制模型 ID', 15, 'pink'),
                ),
              )
              .join(''));
  const controls =
    (quota ? '' : catalogNotice()) +
    `<div class="toolbar">${filterInput('搜索模型名称或 ID')}${
      quota
        ? quotaOptions()
        : seg(
            'scope',
            [['all', '全部'], ...modelFamilies],
            scope,
          )
    }
 ${quota ? act('go:models', icon('models', 16) + '模型目录', 'btn') : act('copy:models', icon('copy', 14) + '复制全部 ID', 'btn')}</div>
 ${quota && phone() && !previousQuota() ? quotaClock() : ''}`;
  return (
    pageTools(controls) +
    `<div class="mainGrid"><div class="catalogList"><div class="panel table ${quota ? 'quotaTable' : 'modelTable'}">${ms.length?tableHead(cols):''}${list || '<div class="empty">没有符合条件的模型</div>'}</div>${quota ? quotaFootnote() : ''}</div>
 ${
   ms.length && detailOn
     ? panel(
         quota ? '模型额度详情' : '模型详情',
         `<div class="content"><div class="infoTitle">${esc(m[1])}${m[2] === 'Free' ? '' : tier(m[2])}</div><div class="sub mono modelVariantID">${esc(detailModelID(m[0]))}</div>${summary}</div>
 <div class="cardFoot">${act('byModel:' + model, '调用记录', 'btn')}${modelQuotaLink(model)}</div>`,
         `<div class="end">${ico('copy:model', 'copy', '复制模型 ID', 15, 'pink')}${ico('close', 'close', '关闭模型详情', 18)}</div>`,
         quota ? 'inspector quotaInspector' : 'inspector',
       )
     : blankPanel(quota ? '模型额度详情' : '模型详情')
 }</div>`
  );
}
function appModels() {
  const list = models
    .map(([m, name, t, inp, out, all], i) => {
      if (
        models[i].info.historyOnly ||
        !(name + ' pg-' + m).toLowerCase().includes(q.toLowerCase()) ||
        !(scope === 'all' || m.startsWith(scope))
      )
        return '';
      const limits =
        out === all
          ? '输出 ' + (out ? fmt(out) : '—')
          : `<span>单次输出 ${out ? fmt(out) : '—'}</span><span>总输出 ${all ? fmt(all) : '—'}</span>`;
      return `<div class="row mobileModel">${act('model:' + i, `<div class="row"><b>${esc(name)}</b>${t === 'Free' ? '' : tier(t)}</div><span class="mono">pg-${esc(m)}</span><small><span>输入 ${inp ? fmt(inp) : '—'}</span>${limits}</small>`, 'mModelMain')}${ico('copyOne:' + i, 'copy', '复制模型 ID', 19, 'pink')}</div>`;
    })
    .join('');
  return (
    catalogNotice() +
    `<div class="toolbar">${filterInput('搜索模型名称或 ID')}${seg(
      'scope',
      [['all', '全部'], ...modelFamilies],
      scope,
    )}</div><div class="panel mform">${list || '<div class="empty">没有符合条件的模型</div>'}</div>`
  );
}
