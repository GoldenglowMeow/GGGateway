'use strict';
let batch = 'now',
  sources = [],
  pausedLogs = false;
const emptyResult = () => ({
  items: [],
  stats: { total: 0, input: 0, output: 0 },
  counts: {},
  accounts: {},
  models: {},
  launches: {},
  bytes: 0,
  sources: {},
});
let historyResult = emptyResult(),
  historyKey = '',
  historyKind = '',
  requestKey = '',
  listSerial = 0;
let historyError = '',
  loadingRecords = false;
const pageCache = new Map();
let listTask, detailTask, pendingProfile;
function rowsFor() {
  if (page !== 'calls' || !state.active?.length) return historyResult.items;
  const live = new Map(state.active.map(v => [v.id, v]));
  return historyResult.items.map(row => live.has(row.id) ? eventRow(live.get(row.id)) : row);
}
const captureRows = () => historyResult.items;
let callDetail = null,
  capDetail = null;
function eventByID(id) {
  const live = state.active?.find((x) => x.id === id);
  if (live) return eventRow(live);
  return (
    (callDetail?.id === id ? callDetail : null) ||
    data.find((x) => x.id === id) ||
    pageCache.get('calls')?.value.items.find((x) => x.id === id)
  );
}
const listEmpty = (title) =>
  '<div class="empty">' + (loadingRecords ? '正在读取…' : historyError ? '暂时无法读取记录' : title) + '</div>';
function recordSummary() {
  const s = { ...historyResult.stats };
  // The totals cover the whole filter, including active calls on other pages.
  const baseline = historyResult.activeUsage;
  for (const x of state?.active || []) {
    if (!baseline || !Object.hasOwn(baseline, x.id)) continue;
    const previous = callTokens(baseline[x.id]), next = callTokens(x.usage);
    for (const k of ['input', 'output', 'cached', 'thoughts'])
      s[k] += (next?.[k] || 0) - (previous?.[k] || 0);
  }
  if (!s.total) return '';
  const rate = callRate(s.ok, s.ok + s.errors);
  const card = (name, value, note) =>
    `<section><small>${name}</small><strong>${value}</strong><small>${note}</small></section>`;
  return `<div class="recordSummary">
    ${card('调用', fmt(s.total) + ' 次', `成功率 ${rate} · 取消 ${fmt(s.cancelled)}`)}
    ${card('平均首字', s.samples ? delay(average(s)) : '—', '生成均速 ' + speed(s))}
    ${card('输入 Token', short(s.input), '缓存命中 ' + callRate(s.cached, s.input))}
    ${card('输出 Token', short(s.output), '含思考 ' + callRate(s.thoughts, s.output))}
  </div>`;
}
// The counts precede the status filter. The failure filter also matches
// cancelled requests, which remain separate in the success-rate calculation.
function statusSegments() {
  const c = historyResult.counts || {};
  const option = (key, label, n) => [key, label + (c.total == null ? '' : `<span>${fmt(n)}</span>`)];
  return seg('scope', [
    option('all', '全部', c.total),
    option('success', '成功', c.ok),
    option('fail', '失败', c.errors + c.cancelled),
  ], scope);
}

// Day headings only make sense for chronological pages. Keep the date next
// to the clock in the overview and when a different sort interleaves days.
function datedRows(rows, brief, render) {
  const today = showDate(Date.now());
  const group = !brief && (!sortKey || sortKey === 'time') &&
    (rows.some(x => showDate(x.time) !== today) || Object.keys(historyResult.days || {}).length > 1);
  let previous;
  return rows.map(x => {
    const day = showDate(x.time);
    const date = day.slice(0, 4) === today.slice(0, 4) ? day.slice(5) : day;
    let heading = '';
    if (group && previous !== day) {
      const count = historyResult.days?.[day];
      heading = `<div class="recordDay">${day === today ? '今天' : day}${count ? `<span>${fmt(count)} 条</span>` : ''}</div>`;
      previous = day;
    }
    return heading + render(x, !group && day !== today ? date : '');
  }).join('');
}
const rowClock = (x, date) =>
  `<span class="time rightTxt">${clock(x.time)}${date ? `<small>${date}</small>` : ''}</span>`;

const callSortFields = [
  ['time', '按时间'], ['total', '按耗时'], ['first', '按首字'],
  ['tokens', '按 Token 总量'], ['name', '按模型'], ['user', '按账号'], ['status', '按状态'],
];
function callSortControl() {
  const ascending = sortDir > 0;
  return `<div class="callSort">${drop('callSort', '排序依据', callSortFields, sortKey || 'time')}${act(
    'reverseCalls',
    icon(ascending ? 'ascending' : 'descending', 15) + (ascending ? '升序' : '降序'),
    '',
    ascending ? '当前升序，切换为降序' : '当前降序，切换为升序',
  )}</div>`;
}

function callAmounts(usage, brief) {
  const u = callTokens(usage);
  if (!u) return '';
  const column = (label, total, notes) =>
    `<span class="callAmount"><span class="callCount"><small>${label}</small><strong>${fmt(total)}</strong></span>${notes}</span>`;
  const cached = !brief && u.cached
    ? `<span class="callCache">缓存 ${fmt(u.cached)} <span class="pos">${callRate(u.cached, u.input)}</span></span>` : '';
  const tools = !brief && u.tools ? `<span>工具输入 ${fmt(u.tools)}</span>` : '';
  const thoughts = !brief && u.thoughts ? `<span>思考 ${fmt(u.thoughts)}</span>` : '';
  return `<span class="callAmounts">${column('输入', u.input, cached + tools)}${column('输出', u.output, thoughts)}</span>`;
}

function desktopCallRow(x, brief, date) {
  const model = x.model || x.path || '—';
  const status = x.status === 499 ? '<span class="pill" title="HTTP 499">取消</span>' : badgeFor(x);
  const first = x.first ? `<span class="ttft"><small>首字</small>${delay(x.first)}</span>` : '';
  const speed = !brief && generationSpeed(x);
  const phase = !x.status && x.stream && (x.first ? '生成中' : '等待首字');
  const progress = phase ? `<span class="accent">${phase}</span>` : speed ? `<span>${speed}</span>` : '';
  const error = x.message && (x.status >= 400 || x.blocked)
    ? `<span class="rowError ${x.status === 499 ? 'muted' : 'neg'}" title="${esc(x.message)}">${esc(x.message)}</span>` : '';
  const tags = capabilityTags(x, brief);
  const content = `<span class="callWho">
      <span class="model">${status}<span class="mono" title="${esc(model)}">${esc(model)}</span></span>
      <span class="callMeta"><span class="callByline">${callBadges(x)}</span>${error ? '' : tags}</span>
    </span>
    ${callAmounts(x.usage, brief)}
    <span class="callWhen">
      <span class="callTiming">${first}<span class="cost"><small>${x.status ? '耗时' : '已用'}</small>${callTime(x)}</span></span>
      <span class="callStamp">${progress}${rowClock(x, date)}</span>
    </span>
    ${error ? `<span class="callNotes">${error}${tags}</span>` : ''}`;
  const selected = active === x.id;
  return act('row:' + x.id, content, 'gridrow callRow' + (selected ? ' active' : ''), '',
    selected ? 'aria-current="true"' : '');
}

function capabilityTags(x, compact = false) {
  const count = x.tools || x.toolNames?.length;
  const routing = [
    x.retries && '重试 ×' + x.retries,
    x.switches && '切号 ×' + x.switches,
    x.refreshes && '刷新会话 ×' + x.refreshes,
    x.rounds && '续写 ' + x.rounds + ' 轮',
  ].filter(Boolean);
  const features = [
    !compact && count && '工具 ×' + count,
    !compact && x.sources && '搜索来源 ' + x.sources,
    !compact && x.image && '图片输入',
  ].filter(Boolean);
  const mobile = phone();
  const group = items => {
    const tags = items.map(label => badge(label, 'pink')).join('');
    return mobile || !tags ? tags : `<span class="callTagGroup">${tags}</span>`;
  };
  const tags = group(routing) + group(features) +
    (x.blocked ? badge('内容拦截', 'limited') : '');
  return tags ? `<span class="row wrap callTags">${tags}</span>` : '';
}
const selectedCapture = () => (capDetail?.id === captureID() ? capDetail : null);
const captureID = () => (page === 'captures' ? active : eventByID(active)?.capture);
const captureRecord = () => selectedCapture() || captureRows().find((row) => row.id === active);
function originalRequestID() {
  if (page !== 'captures') return active;
  return captureRecord()?.capture || active;
}
function recordOptions(kind) {
  const filter = (v) => (v === 'all' ? '' : v);
  const opts = { kind, search: q.trim(), timezone: Intl.DateTimeFormat().resolvedOptions().timeZone };
  if (kind === 'logs')
    return { ...opts, launch: batch === 'now' ? state.launch : batch, level: filter(currentLog), sources };
  Object.assign(opts, {
    protocol: filter(scopeProtocol),
    account: filter(scopeAccount),
    sort: sortKey,
    direction: sortDir > 0 ? 'asc' : 'desc',
  });
  if (kind === 'captures') return { ...opts, category: filter(scope) };
  const start = new Date((rangeStart || showDate(Date.now() - 86400000)) + 'T00:00:00');
  const end = new Date((rangeEnd || showDate(Date.now())) + 'T00:00:00');
  end.setDate(end.getDate() + 1);
  return {
    ...opts,
    status: scope === 'success' ? 'ok' : filter(scope),
    model: filter(scopeModel),
    keyIds: filter(scopeApiKey),
    period,
    start: +start,
    end: +end,
  };
}
function invalidateHistory(kind) {
  pageCache.delete(kind);
  if (kind === 'calls') {
    pageCache.delete('cycle:day');
    pageCache.delete('cycle:previous');
  }
  if (historyKind === kind) {
    listTask?.abort();
    historyKey = '';
    requestKey = '';
    listSerial++;
  }
}
// A response to a filter or selection belongs to the current view. Don't
// hold it behind a background snapshot, an open filter menu or a transition.
function presentRecordResult(field, foreground) {
  if (foreground && !document.hidden && !composing) updateView(new Set([field]));
  else queueView(field);
}
const logBoundary = ({ time, id }) => ({ time, id });

// A live update reads only above the first displayed row. Loading older
// entries walks down from the last row, even if a new entry arrives mid-page.
async function readLogWindow(opts, limit, previous, refresh, signal) {
  let serverMs = 0;
  const fetchPage = async (count, bounds) => {
    const part = await api('records', { ...opts, logWindow: true, limit: Math.min(count, 500), ...bounds }, signal);
    signal.throwIfAborted();
    serverMs += part.queryMs || 0;
    return part;
  };
  const reuse = previous?.logCursor && previous.items.length;
  let res, rows, more;
  if (reuse && !refresh) {
    res = previous;
    rows = previous.items.slice(0, limit);
    more = !!previous.before || rows.length < previous.items.length;
  } else {
    res = await fetchPage(limit, reuse ? {
      logCursor: previous.logCursor, afterRow: logBoundary(previous.items[0]),
    } : {});
    rows = res.items.slice();
    more = res.more;
    if (reuse && res.logCursor === previous.logCursor && !more) {
      // Prefix expiry can shrink the window without invalidating the cursor.
      rows = rows.concat(previous.items).slice(0, Math.min(res.stats.total, limit));
      more = rows.length < res.stats.total;
    }
  }
  while (more && rows.length && rows.length < limit) {
    const part = await fetchPage(limit - rows.length, { beforeRow: logBoundary(rows.at(-1)) });
    more = part.more && part.items.length > 0;
    rows.push(...part.items);
  }
  return { ...res, items: rows, before: more ? rows.length : 0, queryMs: serverMs };
}
// Filter and sort before paging. Keep the current list visible during background updates.
function ensureHistory({ typing = false } = {}) {
  if (!['calls', 'logs', 'captures'].includes(page) || (phone() && pane === 'request')) return;
  if (page === 'calls' && scopeApiKey !== 'all' && state.keys) {
    const available = new Set(state.keys.map(k => k.id));
    const selected = callChoices('apiKey').filter(id => id === '@deleted' || available.has(id));
    scopeApiKey = selected.length > 1 ? selected : selected[0] || 'all';
  }
  const kind = page,
    opts = recordOptions(kind);
  const per = kind === 'logs' ? 100 : phone() ? 20 : 12;
  const growing = phone() || kind === 'logs';
  const offset = growing ? 0 : pageNo * per,
    limit = growing ? (pageNo + 1) * per : per;
  const cache = pageCache.get(kind);
  const stamp =
    kind === 'logs' && pausedLogs
      ? cache?.stamp
      : [
          state.launch,
          state.activity[kind],
          kind === 'calls' ? state.activity.links : null,
          kind === 'calls' ? state.settingsVersion : null,
          kind === 'calls' ? state.active.map(x => [
            x.id, x.accountId, x.model, x.protocol, x.status, x.account,
            scopeAccount !== 'all' ? x.charges?.map(c => c.accountId) : null,
            sortKey === 'first' ? x.first : sortKey === 'tokens' ? x.usage : null,
            q ? x.message : null,
          ]) : null,
          kind === 'calls' && period === '24h' ? Math.floor(Date.now() / 10000) : state.start,
        ];
  const profile = JSON.stringify([opts, per, offset, limit]);
  const windowKey = growing && kind !== 'logs'
    ? JSON.stringify([opts, per, state.launch, kind === 'calls' && state.activity.links, state.settingsVersion]) : '';
  const reuseWindow = windowKey && cache?.windowKey === windowKey && cache.value.windowCursor &&
    cache.value.items.length > 0 && cache.value.items.length <= limit;
  const extend = reuseWindow && cache.value.items.length < limit && cache.value.before;
  const logFilter = kind === 'logs' ? JSON.stringify(opts) : '';
  const sameLogs = kind === 'logs' && cache?.logFilter === logFilter;
  const key = JSON.stringify([profile, stamp]);
  // Keep only the first page of each quota cycle, keyed by the exact
  // filters, launch, history revision and cycle boundary. Never pin live rows.
  const cycle = kind === 'calls' && pageNo === 0 && !opts.search && !state.active.length &&
    (period === 'day' || period === 'previous') && Date.now() < state.reset ? 'cycle:' + period : '';
  if (historyKind !== kind) {
    listTask?.abort();
    historyKind = kind;
    const reusable = cache?.profile === profile || sameLogs;
    historyResult = reusable ? cache.value : emptyResult();
    historyKey = reusable ? cache.key : '';
    historyError = '';
    requestKey = '';
    listSerial++;
    loadingRecords = false;
  }
  const cachedCycle = cycle && pageCache.get(cycle);
  if (cachedCycle && cachedCycle.key === key && historyKey !== key) {
    historyResult = cachedCycle.value;
    historyKey = key;
    historyError = '';
    pageCache.set(kind, cachedCycle);
  }
  if (key === historyKey) {
    if (requestKey && requestKey !== key) {
      listTask?.abort();
      listSerial++;
      requestKey = '';
      loadingRecords = false;
    }
    return;
  }
  // Don't abort a valid query over and over when new records arrive faster
  // than the network. The completion schedules a catch-up against the latest state.
  if (key === requestKey || (requestKey && pendingProfile === profile)) return;
  pendingProfile = profile;
  requestKey = key;
  loadingRecords = true;
  historyError = '';
  listTask?.abort();
  listTask = new AbortController();
  const signal = listTask.signal;
  const token = ++listSerial;
  const foreground = cache?.profile !== profile;
  function present() {
    if (page !== kind || (phone() && pane && pane !== 'listing')) return;
    presentRecordResult('history', foreground);
  }
  async function read() {
    if (typing && opts.search) {
      await new Promise((resolve) => setTimeout(resolve, 130));
      if (token !== listSerial || signal.aborted) return;
    }
    const started = Date.now();
    let serverMs = 0, res,
      rows = [];
    if (kind === 'logs') {
      res = await readLogWindow(opts, limit, sameLogs && cache.value,
        !pausedLogs && JSON.stringify(cache?.stamp) !== JSON.stringify(stamp), signal);
      if (token !== listSerial) return;
      serverMs = res.queryMs;
      rows = res.items;
    } else {
      let cursor, resets = 0;
      if (reuseWindow) {
        rows = cache.value.items.slice();
        cursor = cache.value.windowCursor;
      }
      do {
        const part = await api(
          'records',
          { ...opts, offset: offset + rows.length, limit: Math.min(limit - rows.length, 500),
            ...(windowKey ? { window: true, windowCursor: cursor } : {}) },
          signal,
        );
        if (token !== listSerial) return;
        if (windowKey && rows.length && part.windowOffset === 0) {
          // A live call moved or finished between requests. The server
          // returned a fresh first page, never mix the two snapshots.
          rows = [];
          resets++;
        }
        cursor = part.windowCursor;
        res = part;
        serverMs += part.queryMs || 0;
        rows.push(...part.items.map(eventRow));
      } while (res.before && res.items.length && rows.length < limit && resets < 2);
      if (resets >= 2 && rows.length < limit) pageNo = Math.max(0, Math.ceil(rows.length / per) - 1);
      if (reuseWindow) {
        res.refreshFrom = cache.value.windowCursor;
        res.appendOnly = !resets;
      }
    }
    if (kind === 'logs' && batch !== 'now' && !Object.hasOwn(res.launches, batch)) {
      batch = 'now';
      sources = [];
      pausedLogs = false;
      pageNo = 0;
      requestKey = '';
      paint();
      return;
    }
    if (!growing && offset > 0 && !rows.length) {
      pageNo = Math.max(0, Math.ceil(res.stats.total / per) - 1);
      requestKey = '';
      paint();
      return;
    }
    historyResult = { ...res, items: rows };
    const entry = { value: historyResult, profile, stamp, key, logFilter, windowKey };
    pageCache.set(kind, entry);
    // A call may have started on the server before its first live update
    // reached this tab. The response counts cover rows beyond the first page.
    if (cycle && !res.counts?.active && rows.every(row => row.status)) pageCache.set(cycle, entry);
    historyKey = key;
    requestKey = '';
    loadingRecords = false;
    const received = Date.now();
    present();
    const finished = Date.now();
    if (foreground && page === kind && !document.hidden && !composing && finished - started >= 1000) {
      // Only timings and the view kind. Never log the query or record content.
      console.warn('GG Gateway · 记录加载较慢', {
        kind, requestMs: received - started, serverMs, renderMs: finished - received,
      });
    }
  }
  read().catch((e) => {
    if (token !== listSerial) return;
    if (extend) {
      pageNo = Math.max(0, Math.ceil(cache.value.items.length / per) - 1);
      historyKey = cache.key;
    } else if (foreground && !sameLogs) {
      // Keep filter choices, but never show another query's rows, totals or
      // pinned inspector beneath the new filter. A live refresh can keep them.
      const { accounts, models, launches, sources } = historyResult;
      historyResult = { ...emptyResult(), accounts, models, launches, sources };
      if (page === kind && kind !== 'logs') {
        active = null;
        selectLast = false;
        detailTask?.abort();
        detailSerial++;
        detailKey = detailError = '';
        callDetail = capDetail = null;
      }
    }
    historyError = e.message;
    if (!extend) historyKey = key;
    requestKey = '';
    loadingRecords = false;
    present();
  });
}
let detailSerial = 0,
  detailKey = '',
  detailError = '';
function loadDetail() {
  const visible =
    !!active && detailOn && ['calls', 'home', 'captures'].includes(page) && (!phone() || pane === 'request');
  const viewer = $('#viewer');
  const kind = page === 'captures' || mode === 'raw' || viewer.open ? 'captures' : 'calls';
  const id = visible && (kind === 'captures' ? captureID() : active);
  if (!viewer.open && viewer.hasChildNodes() && (phone() || !id || kind !== 'captures' || capDetail?.id !== id)) {
    clearMediaBucket('request');
    clearMediaBucket('response');
    viewer.replaceChildren();
    delete viewer.dataset.capture;
  }
  if (!id) {
    detailTask?.abort();
    detailKey = '';
    detailSerial++;
    detailError = '';
    capDetail = callDetail = null;
    return;
  }
  const progress = kind === 'calls' && state.active?.find((x) => x.id === id);
  if (progress) {
    // The state snapshot includes live events. Keep the final live snapshot
    // while the completed detail is being read from storage.
    if (detailKey !== 'live:' + id) {
      detailTask?.abort();
      detailSerial++;
      detailError = '';
      detailKey = 'live:' + id;
      capDetail = null;
    }
    callDetail = eventRow(progress);
    return;
  }
  const loadPhoneBody = () => {
    if (kind === 'captures' && phone() && pane === 'request' && capDetail?.id === id) {
      loadUpstream(capDetail);
      loadArchivedRequest(capDetail);
    }
  };
  const key = JSON.stringify([kind, id, kind === 'calls' ? state.activity?.links : null]);
  if (detailKey === key) return loadPhoneBody();
  detailKey = key;
  detailError = '';
  if (kind === 'calls') {
    capDetail = null;
    if (callDetail?.id !== id) callDetail = null;
  } else if (capDetail?.id !== id) capDetail = null;
  detailTask?.abort();
  detailTask = new AbortController();
  const token = ++detailSerial;
  const done = () => {
    if ($('#viewer').open) refreshViewer();
    else if (!['add', 'relogin', 'filters'].includes(pane)) presentRecordResult('detail', true);
  };
  api('detail', { kind, id, view: kind === 'captures' ? 'client' : undefined }, detailTask.signal)
    .then((result) => {
      if (token !== detailSerial) return;
      if (kind === 'calls') callDetail = eventRow(result);
      else capDetail = eventRow(result);
      loadPhoneBody();
      done();
    })
    .catch((e) => {
      if (token === detailSerial) {
        detailError = e.message;
        done();
      }
    });
}
const loading = () => '<div class="empty">' + esc(detailError || '正在读取…') + '</div>';
const accountOptions = () => [
  ...new Map([...Object.entries(historyResult.accounts), ...accounts.map((a) => [a.id, a.n])]).entries(),
];
const callFields = { account: '账号', apiKey: 'API Key', model: '模型', protocol: '协议' };
const callProtocols = ['OpenAI', 'Gemini', 'Responses', 'Interactions'].map((name) => [name, name]);
// Preset links carry a single ID. An empty selection means unrestricted.
function callChoices(field) {
  const value = { account: scopeAccount, apiKey: scopeApiKey, model: scopeModel, protocol: scopeProtocol }[field];
  return value === 'all' ? [] : Array.isArray(value) ? value : [value];
}
function callChoiceOptions(field, selected) {
  if (field === 'protocol') return callProtocols;
  if (field === 'apiKey') {
    const options = (state.keys || []).map(k => [k.id, k.name]);
    if (historyResult.hasDeletedKeys || selected.has('@deleted')) options.push(['@deleted', '已删除的 API Key']);
    return options;
  }
  if (field === 'account') {
    const choices = new Map(accountOptions());
    for (const id of selected) if (!choices.has(id)) choices.set(id, '历史账号');
    return [...choices];
  }
  const names = new Set([...models.map((m) => m[0]), ...Object.keys(historyResult.models), ...selected]);
  return Array.from(names, (v) => [v, 'pg-' + v]);
}
function callChoiceLabel(field) {
  const selected = callChoices(field);
  if (!selected.length) return field === 'apiKey' ? '全部 API Key' : '全部' + callFields[field];
  if (selected.length > 1) {
    if (field === 'apiKey') return selected.length + ' 个 API Key';
    return selected.length + (field === 'protocol' ? ' 种' : ' 个') + callFields[field];
  }
  const id = selected[0];
  if (field === 'apiKey') return state.keys?.find(k => k.id === id)?.name || '已删除的 API Key';
  if (field === 'account') return account(id)?.n || historyResult.accounts[id] || '历史账号';
  return field === 'model' ? 'pg-' + id : id;
}
function callChoiceButton(field) {
  const label = callChoiceLabel(field), action = 'callFilter:' + field;
  const open = popAction === action && !$('#popup').hidden;
  return act(action, `<span>${esc(label)}</span>${icon('down', 13)}`,
    'callChoiceButton' + (callChoices(field).length ? ' hasChoice' : ''),
    callFields[field] + ' · ' + label, `aria-expanded="${open}" aria-controls="popup"`);
}
const choiceCountLabel = (n) => n ? '已选 ' + n + ' 项' : '可多选';
function callChoiceList(field, mobile = false) {
  const title = callFields[field], selected = new Set(callChoices(field));
  const options = callChoiceOptions(field, selected);
  const search = field === 'model' || options.length > 6;
  const row = (value, label, extra = false) => {
    const checked = value ? selected.has(value) : !selected.size;
    return `<button type="button" class="menuLine" data-choice-value="${esc(value)}" role="checkbox" aria-checked="${checked}"${extra ? ' data-extra hidden' : ''}>
      <span class="sourceCheck">${icon('check', 13)}</span><span>${esc(label)}</span></button>`;
  };
  let hidden = 0;
  const items = options.map(([value, name], i) => {
    const extra = mobile && i >= 5 && !selected.has(value);
    if (extra) hidden++;
    return row(value, name, extra);
  }).join('');
  return `<section class="choiceGroup" data-choice-group="${field}" aria-label="${title}">
    <div class="choiceHeading"><strong>${title}</strong><small>${choiceCountLabel(selected.size)}</small>${mobile ? '' : act('closeChoices', '完成', 'link')}</div>
    <div class="choiceCard${mobile ? ' panel' : ''}">
      ${search ? `<label class="search">${icon('search', 16)}<input type="search" data-choice-search aria-label="搜索${title}" placeholder="搜索${title}" autocomplete="off"></label>` : ''}
      <div class="choiceRows">${row('', field === 'apiKey' ? '全部 API Key' : '全部' + title)}${items}
        ${hidden ? `<button class="menuLine" type="button" data-more-choices>显示其余 ${hidden} 个${title}${icon('down', 14)}</button>` : ''}
        <div class="choiceEmpty" hidden>没有匹配的${title}</div>
      </div>
    </div>
  </section>`;
}
function showCallFilter(field) {
  const action = 'callFilter:' + field;
  popupAt(action, callChoiceList(field));
  const popup = $('#popup');
  if (popup.hidden) return;
  findAct(action)?.setAttribute('aria-expanded', 'true');
  (popup.querySelector('input') || popup.querySelector('[aria-checked="true"]'))?.focus({ preventScroll: true });
}
function readCallChoices(group) {
  const selected = Array.from(group.querySelectorAll('[data-choice-value][aria-checked="true"]'),
    (row) => row.dataset.choiceValue).filter(Boolean);
  return selected.length > 1 ? selected : selected[0] || 'all';
}
function toggleCallChoice(group, row) {
  const all = group.querySelector('[data-choice-value=""]');
  if (!row || row === all) {
    for (const item of group.querySelectorAll('[data-choice-value]')) item.setAttribute('aria-checked', 'false');
  } else row.setAttribute('aria-checked', String(row.getAttribute('aria-checked') !== 'true'));
  all.setAttribute('aria-checked', 'false');
  const count = group.querySelectorAll('[aria-checked="true"]').length;
  all.setAttribute('aria-checked', String(!count));
  group.querySelector('small').textContent = choiceCountLabel(count);
  // Mobile keeps a draft in the sheet until 完成. Desktop applies each click in place.
  if (!group.closest('#popup')) return;
  const field = group.dataset.choiceGroup, value = readCallChoices(group);
  if (field === 'account') scopeAccount = value;
  if (field === 'apiKey') scopeApiKey = value;
  if (field === 'model') scopeModel = value;
  if (field === 'protocol') scopeProtocol = value;
  patchElement(findAct('callFilter:' + field), callChoiceButton(field));
  changeRecordFilter();
}
function searchCallChoices(input) {
  const group = input.closest('.choiceGroup'), query = input.value.trim().toLowerCase();
  const more = group.querySelector('[data-more-choices]');
  let found = false;
  for (const item of group.querySelectorAll('[data-choice-value]')) {
    if (!item.dataset.choiceValue) continue;
    item.hidden = query ? !item.textContent.toLowerCase().includes(query) : item.hasAttribute('data-extra') &&
      item.getAttribute('aria-checked') !== 'true';
    if (!item.hidden) found = true;
  }
  if (more) {
    const n = group.querySelectorAll('[data-extra][hidden]').length;
    more.hidden = !!query || !n;
    if (!more.hidden) more.firstChild.textContent = '显示其余 ' + n + ' 个' + callFields[group.dataset.choiceGroup];
  }
  group.querySelector('.choiceEmpty').hidden = !query || found;
  group.querySelector('.choiceRows').scrollTop = 0;
}
const accountSelect = () => drop('account', '账号', [['all', '全部账号'], ...accountOptions()], scopeAccount);
const protocolSelect = () => drop('protocol', '协议', [['all', '全部协议'], ...callProtocols], scopeProtocol);
const pageTotal = () => historyResult.stats.total;
const moreRecords = () => (historyResult.before ? act('moreRows', '加载更多', 'link seeAll') : '');
const listNotice = () =>
  historyError
    ? '<div class="note">' + esc(historyError) + act('retryRecords', '重试', 'link') + '</div>'
    : '';
let selectLast = false;
// The previous page stays visible during a filter change, but its rows
// must not pin their details in the new result set.
function staleRecordRows() {
  return loadingRecords && (page === 'calls' || page === 'captures') &&
    pageCache.get(page)?.profile !== pendingProfile;
}
function selectFirst(rows) {
  if (loadingRecords) return;
  if (selectLast && rows.length) {
    active = rows.at(-1).id;
    selectLast = false;
  }
  // An incoming row can move the selected request to the next page. Keep
  // its detail open until the user changes selection, page or filters.
  const pinned = !!active && (page === 'captures' ? capDetail?.id === active :
    callDetail?.id === active || state.active.some(x => x.id === active));
  if (detailOn && rows.length && !pinned && !rows.some((x) => x.id === active)) active = rows[0].id;
  if (!rows.length && !loadingRecords) {
    active = null;
    selectLast = false;
  }
}
function chipValue(t, n) {
  return `<section><small>${t}</small><strong>${n}</strong></section>`;
}
function detailButtons(extra = '') {
  return (
    '<div class="end">' +
    extra +
    ico('prevItem', 'up', '上一条 · ↑', 15) +
    ico('nextItem', 'down', '下一条 · ↓', 15) +
    ico('close', 'close', '收起 · Esc') +
    '</div>'
  );
}

function showDate(t) {
  const d = new Date(t);
  return [
    d.getFullYear(),
    String(d.getMonth() + 1).padStart(2, '0'),
    String(d.getDate()).padStart(2, '0'),
  ].join('-');
}
const periods = [
  ['day', '本额度周期'],
  ['previous', '上一额度周期'],
  ['24h', '近 24 小时'],
  ['all', '全部时间'],
  ['custom', '自定义'],
];
const pickDates = () =>
  '<div class="dateRange"><input type="date" id="rangeStart" aria-label="开始日期" value="' +
  (rangeStart || showDate(Date.now() - 86400000)) +
  '"><span>至</span><input type="date" id="rangeEnd" aria-label="结束日期" value="' +
  (rangeEnd || showDate(Date.now())) +
  '"></div>';
const filterInput = (hint) =>
  `<label class="search">${icon('search', 16)}<input id="query" type="text" autocomplete="off" placeholder="${hint}" value="${esc(q)}" aria-label="${hint}">${ico('clear', 'close', '清空搜索', 14)}</label>`;
function records() {
  const rows = rowsFor();
  selectFirst(rows);
  const controls = `<div class="toolbar callFilters">${filterInput('搜索模型、账号或请求 ID')}${drop('time', '时间范围', periods, period)}${Object.keys(callFields).map(callChoiceButton).join('')}${act('reset', icon('refresh', 14) + '重置', 'btn')}${recordActions('calls')}</div>${period === 'custom' ? pickDates() : ''}`;
  return (
    pageTools(controls + listNotice()) +
    `<div class="mainGrid recordsGrid"><div class="results">
 <div class="row wrap statsBar">${statusSegments()}${callSortControl()}</div>
 ${callTable(rows)}</div>${rows.length && detailOn ? inspect(eventByID(active)) : blankPanel('调用详情')}</div>`
  );
}
const captureCategories = [
  ['chat', '对话请求'],
  ['control', '其他请求'],
  ['all', '全部'],
];
const isUpstreamControl = (x) => x.category === 'control' && x.source === 'Upstream';
const controlLabel = (x) => (isUpstreamControl(x) ? '上游控制请求' : '其他请求');
const captureName = (x) => x.model || x.path || '—';
const captureSize = (n) =>
  n < 1024 ? n + ' B' : n < 1048576 ? (n / 1024).toFixed(1) + ' KB' : (n / 1048576).toFixed(1) + ' MB';

function captureBody(x, side = which) {
  const pack = capturePacks(x)[side];
  return pack.merged || pack.raw;
}
function capturePanel(x) {
  if (!x) return blankPanel('请求与响应详情');
  const chat = x.category !== 'control',
    req = which === 'request';
  const endpoint = (x.method || '') + ' ' + (x.path || '');
  const headers = Object.entries((req ? x.data?.requestHeaders : x.data?.responseHeaders) || {});
  const preview = x.data ? captureBody(x) : '';
  const detail =
    '<div class="infoTitle">' +
    badgeFor(x) +
    '<span class="mono">' +
    esc(captureName(x)) +
    '</span></div>' +
    '<div class="caption">' +
    when(x.time) +
    ' · ' +
    delay(x.total) +
    ' · ' +
    captureSize(x.size) +
    '</div>' +
    '<div class="row capTags">' +
    formatBadges(x) +
    badge(chat ? accountName(x) : controlLabel(x)) + replayMark(x) +
    '</div>' +
    (chat ? '<div class="mono capPath">' + esc(endpoint) + '</div>' : '') +
    seg(
      'body',
      [
        ['request', isUpstreamControl(x) ? '发往上游' : '客户端请求'],
        ['response', isUpstreamControl(x) ? '上游响应' : '返回客户端'],
      ],
      which,
    ) +
    (headers.length
      ? '<details class="capHeaders"><summary>' +
        (req ? '请求头' : '响应头') +
        '</summary>' +
        headers.map(([k, v]) => kv(esc(k), esc(v))).join('') +
        '</details>'
      : '') +
    '<div class="growrow capBodyTitle"><small>' +
    (!req && x.data && capturePacks(x).response.merged ? '合并结果' : '内容预览') +
    '</small>' +
    (req && x.requestParts?.[0]
      ? ico('exportPart:0', 'download', '导出完整请求', 16, 'pink')
      : ico('copy:json', 'copy', '复制当前内容', 16, 'pink')) +
    '</div>' +
    (x.data
      ? '<pre>' +
        renderPreviewSnippet(preview, req && !!x.requestParts?.[0]) +
        '</pre>'
      : loading());
  const foot =
    '<div class="cardFoot">' +
    (chat && x.capture ? act('corresponding', '查看对应调用', 'btn') : '') +
    act('detail:raw', icon('expand', 14) + '展开请求与响应', 'soft') + replayAction(x, true) +
    '</div>';
  const actions = detailButtons(ico('copy:id', 'copy', '复制请求 ID', 16));
  return panel(
    '请求与响应详情',
    '<div class="content">' + detail + replayNote(x) + '</div>' + foot,
    actions,
    'inspector capturePanel',
  );
}
function captureTable(rows) {
  const head = tableHead([
    ['状态'],
    ['模型 / 接口'],
    ['账号', 'capAccount'],
    ['耗时', 'rightTxt capDuration', 'total'],
    ['大小', 'rightTxt', 'size'],
    ['时间', 'rightTxt', 'time'],
  ]);
  const body = datedRows(rows, false, (x, date) =>
    act(
      'row:' + x.id,
      '<span class="rpCode">' + badgeFor(x) + replayMark(x, true) + '</span>' +
        '<span class="capSubject"><span class="mono nowrap" title="' + esc(captureName(x)) + '">' +
        esc(captureName(x)) +
        '</span><span class="row">' +
        '<span class="method">' + esc(x.method) + '</span>' +
        formatBadges(x) + replayMark(x) +
        (x.category === 'control' ? '<span class="dotSep">·</span>' + controlLabel(x) : '') +
        '</span></span>' +
        '<span class="nowrap capAccount" title="' + esc(accountName(x)) + '">' + esc(accountName(x)) +
        '</span><span class="rightTxt capDuration">' + delay(x.total) +
        '</span><span class="rightTxt sizeValue">' + captureSize(x.size) + '</span>' +
        rowClock(x, date),
      'gridrow ' + (active === x.id ? 'active' : ''),
      x.method + ' ' + x.path + ' · 查看请求与响应',
    ),
  );
  if (historyError && !body)
    return '<div class="panel table captureTable">' + head + listEmpty('') + '</div>';
  const pages = Math.max(1, Math.ceil(pageTotal() / 12));
  return (
    '<div class="panel table captureTable">' +
    head +
    (body || listEmpty('没有符合条件的记录')) +
    '<div class="tableFoot"><span>共 ' +
    pageTotal() +
    ' 条</span><div class="right">' +
    act('prev', icon('back', 15), 'iconbtn', '上一页', pageNo ? '' : 'disabled') +
    (pageNo + 1) +
    ' / ' +
    pages +
    act('next', icon('right', 15), 'iconbtn', '下一页', pageNo + 1 < pages ? '' : 'disabled') +
    '</div></div></div>'
  );
}
function mobileCaptureRow(x) {
  return act(
    'row:' + x.id,
    '<div class="row">' +
      badgeFor(x) +
      '<b class="mono nowrap grow">' +
      esc(captureName(x)) +
      '</b><small>' +
      clock(x.time) +
      '</small></div>' +
      '<div class="row">' +
      formatBadges(x) +
      badge(x.category === 'control' ? controlLabel(x) : accountName(x)) + replayMark(x, true) +
      '<small class="right">' +
      delay(x.total) +
      ' · ' +
      captureSize(x.size) +
      '</small></div>',
    'mCall',
  );
}
function capturesPage() {
  const rows = captureRows(),
    summary = pageTotal() + ' 条 · ' + captureSize(historyResult.bytes);
  const search = filterInput('搜索模型、接口、账号或请求 ID');
  const category = seg('category', captureCategories, scope);
  if (phone()) {
    const body = rows.map(mobileCaptureRow).join('');
    return (
      '<div class="toolbar">' +
      search +
      '</div>' +
      listNotice() +
      '<div class="toolbar">' +
      accountSelect() +
      protocolSelect() +
      '</div><div class="captureCategory">' +
      category +
      '</div><div class="mLabel"><small>' +
      summary +
      '</small></div>' +
      '<div class="panel phoneRows" data-window="' + esc(historyResult.windowCursor) + '">' +
      (body || listEmpty('没有符合条件的记录')) +
      '</div>' +
      moreRecords()
    );
  }
  selectFirst(rows);
  const controls =
    '<div class="toolbar">' +
    search +
    accountSelect() +
    protocolSelect() +
    act('reset', icon('refresh', 14) + '重置', 'btn') +
    recordActions('captures') +
    '</div>';
  return (
    pageTools(controls + listNotice()) +
    '<div class="mainGrid recordsGrid"><div class="results"><div class="row wrap statsBar">' +
    category +
    '<span class="right sub">' +
    summary +
    '</span></div>' +
    captureTable(rows) +
    '</div>' +
    (detailOn && rows.length
      ? capturePanel(captureRecord())
      : blankPanel('请求与响应详情')) +
    '</div>'
  );
}
function recordActions(kind) {
  const t = storeKinds[kind];
  return (
    '<div class="recordActions">' +
    (kind === 'logs' ? ico('copy:logs', 'copy', '复制当前日志', 16, 'pink') : '') +
    ico('export:' + kind, 'download', kind === 'captures' ? '导出摘要' : '导出' + t, 16) +
    ico(
      'erase:' + kind,
      'trash',
      kind === 'logs' ? '清空所选启动批次的日志' : '清空' + clearTarget(kind),
      16,
    ) +
    '</div>'
  );
}
function logSources() {
  const types = Object.keys(historyResult.sources);
  const box = (v, n, on) =>
    act(
      'filterLog:' + v,
      '<span class="sourceCheck ' +
        (on ? 'checked' : '') +
        '">' +
        (on ? icon('check', 13) : '') +
        '</span>' +
        n,
      'menuLine',
      '',
      'aria-pressed="' + on + '"',
    );
  popupAt(
    'logSources',
    box('all', '全部来源', !sources.length) + types.map((v) => box(v, esc(v), sources.includes(v))).join(''),
  );
}
function logControls() {
  const mobile = phone();
  const live = batch === 'now';
  const paused = live && pausedLogs;
  const previous = Object.entries(historyResult.launches)
    .filter(([id]) => id && id !== state.launch)
    .sort((a, b) => b[1] - a[1]);
  const controls = seg(
    'level',
    [
      ['all', '全部'],
      ['INFO', 'INFO+'],
      ['WARN', 'WARN+'],
      ['ERROR', 'ERROR'],
    ],
    currentLog,
  );
  const batches = previous.length
    ? drop('batch', '启动批次', [
        ['now', '本次启动'],
        ...previous.map(([id, t]) => [id, mobile ? showDate(t).slice(5) + ' ' + clock(t) : when(t)]),
      ], batch)
    : '';
  const filter = act(
    'logSources',
    icon('filter', 15) + (sources.length ? '来源 ' + sources.length : '全部来源'),
    sources.length ? 'soft' : 'btn',
  );
  const pause = act(
    'pauseLogs',
    icon(paused ? 'refresh' : 'pause', 14) + (paused ? '继续更新' : '暂停更新'),
    paused ? 'soft' : 'btn',
    '',
    live ? '' : 'disabled',
  );
  return (
    '<div class="toolbar logsTools">' +
    filterInput('搜索日志') +
    batches +
    filter +
    pause +
    (mobile ? '' : recordActions('logs')) +
    '</div>' +
    '<div class="row wrap statsBar logStats">' +
    controls +
    '<div class="right sub">' +
    (paused ? stateText('已暂停', 'warn') : '') +
    '<span>' +
    pageTotal() +
    ' 条</span></div></div>'
  );
}
function logRow({ time, source, message, protocol, id }) {
  const tone = protocol === 'ERROR' ? 'bad' : protocol === 'WARN' ? 'limited' : protocol === 'DEBUG' ? '' : 'ok';
  return (
    '<div class="gridrow" data-row-id="' + esc(id) + '"><span class="time">' +
    clock(time) + '</span>' + badge(protocol, tone) +
    (source ? badge(source, 'origin') : '<span></span>') + '<span class="logbox">' +
    esc(message) + '</span>' + ico('copyLog:' + id, 'copy', '复制这条日志', 15, 'rowCopy logCopy') + '</div>'
  );
}
function logs() {
  const items = historyResult.items.map(logRow).join('');
  const header = logControls();
  const title = batch === 'now' ? '本次启动' : '上次启动';
  return (
    pageTools(header + listNotice()) +
    '<div class="panel table allLogs" aria-label="' +
    title +
    '">' +
    tableHead([['时间'], ['级别'], ['来源', 'origin'], ['消息']]) +
    (items || listEmpty('暂无符合条件的日志')) +
    (phone() ? '</div>' + moreRecords() : moreRecords() + '</div>')
  );
}

async function exportRecords(kind, clipboard = false) {
  const blob = await api('records', { ...recordOptions(kind), export: true });
  if (!blob.size) return toast('没有符合条件的记录');
  if (clipboard) return copy(await blob.text());
  const stamp = showDate(Date.now());
  if (kind === 'logs') return download('运行日志-' + stamp + '.log', blob);
  download(storeKinds[kind] + '-' + stamp + '.json', blob, 'application/json');
}
function clearRecords(k) {
  const single = k === 'logs' && page === 'logs',
    launch = single ? (batch === 'now' ? state.launch : batch) : '';
  const title = single ? (batch === 'now' ? '本次启动的日志' : '所选批次的日志') : clearTarget(k);
  const message = single
    ? '将清空该批次的所有日志，包括筛选范围之外的内容。其他批次不受影响。'
    : '将移除全部' + title + '，包括当前筛选范围之外的记录。';
  ask(
    '清空' + title + '？',
    message + '此操作无法撤销。',
    '清空',
    async () => {
      await api('clear', { kind: k, ...(single ? { launch } : { all: true }) });
      invalidateHistory(k);
      recordMemory.delete(k);
      tabMemory.delete('calls');
      if (page === k || (page === 'home' && k === 'calls')) {
        pageNo = 0;
        detailOn = false;
        active = null;
      }
      if (k === 'logs') {
        batch = 'now';
        sources = [];
        pausedLogs = false;
      }
      if (k === 'captures') {
        capDetail = null;
        detailKey = '';
      }
      await refresh(true);
      toast('已清空' + title);
    },
    true,
  );
}
function download(name, data, type = 'text/plain') {
  const a = document.createElement('a'),
    url = URL.createObjectURL(new Blob([data], { type: type + ';charset=utf-8' }));
  a.href = url;
  a.download = name;
  a.click();
  setTimeout(() => URL.revokeObjectURL(url), 2000);
}
