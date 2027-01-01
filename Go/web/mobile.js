'use strict';
const tab = () =>
  ({
    home: 'home',
    models: 'home',
    pool: 'pool',
    quota: 'pool',
    calls: 'calls',
    captures: 'calls',
    logs: 'calls',
    settings: 'settings',
  })[page];
function mobileTabs() {
  return `<nav class="tabrail" aria-label="底部导航">${[
    ['home', '概览'],
    ['pool', '账号'],
    ['calls', '记录'],
    ['settings', '设置'],
  ]
    .map(([id, t]) =>
      act(
        'go:' + id,
        icon(signs[id], 22) +
          `<span>${t}</span>` +
          (id === 'pool' && issue().length ? `<em>${issue().length}</em>` : ''),
        'mobileTab ' + (tab() === id ? 'active' : '') + (id === 'settings' && dirty() ? ' hasDraft' : ''),
      ),
    )
    .join('')}</nav>`;
}
function mobileBack(title, right = '') {
  return `<div class="mobileBack">${ico('back', 'navBack', '返回', 24)}<h2>${esc(title)}</h2><div class="end">${right}</div></div>`;
}
function mobileHeading() {
  if (page === 'models') return mobileBack('模型目录', ico('copy:models', 'copy', '复制全部 ID', 18, 'pink'));
  if (page === 'home') {
    return `<header class="phoneHomeHeader"><span class="row">${brand('phead')}<small>v${esc(state.version)}</small></span><span class="status ${serviceTone()}"><i class="dot"></i><span id="clock"></span></span></header>`;
  }
  const rec = tab() === 'calls',
    user = tab() === 'pool';
  return (
    `<header><h1>${rec ? '记录' : user ? '账号池' : '设置'}</h1>${rec ? replayStatus() : ''}<div class="end">${page === 'pool' ? (accounts.length > 1 ? act('sort', sortMode ? '完成' : '排序', 'link') : '') + (accounts.length ? ico('mail', showMail ? 'eye' : 'hidden', showMail ? '隐藏邮箱' : '显示邮箱', 21, 'pink') : '') + ico('add', 'plus', '添加账号', 22, 'pink') : rec ? recordActions(page) : ''}</div></header>` +
    (rec
      ? seg('tab', [...recordSections, ['logs', '运行日志']], page)
      : user
        ? seg(
            'tab',
            [
              ['pool', '账号'],
              ['quota', '模型额度'],
            ],
            page,
          )
        : '')
  );
}
// Keep the end of long addresses visible. The action always uses the complete
// address, and the API key is resolved only when the user requests a copy.
function phoneCopyRow(label, value, action) {
  const suffix = Math.min(12, Math.floor(value.length / 2));
  const display = `<span class="phoneValue mono"><span class="nowrap">${esc(value.slice(0, -suffix))}</span><span>${esc(value.slice(-suffix))}</span></span>`;
  const title = label === 'API Key' ? '复制 API Key' : '复制' + label + ' ' + value;
  return act(action, `<span>${label}</span>${display}${icon('copy', 20)}`, 'phoneAccess', title);
}
function phoneTunnelRow() {
  if (!state.options.tunnelEnabled) return '';
  const t = state.tunnel;
  const connected = running && t?.phase === 'connected' && t.active > 0;
  const host = connected && tunnelHosts()[0];
  if (host) return phoneCopyRow('公网地址', 'https://' + host, 'publicURL:' + encodeURIComponent(host));
  const failed = running && t?.phase === 'failed';
  const hint = !running ? '服务启动后自动连接' : failed ? '连接失败' :
    connected && t.error ? '请检查路由' : connected && t.version >= 0 ? '已连接（未配置域名）' :
    connected ? '等待路由…' : t?.phase === 'reconnecting' ? '重连中…' : '连接中…';
  return act('openTunnel', `<span>公网地址</span><small class="${failed ? 'neg' : 'muted'}">${hint}</small>`,
    'phoneAccess', '公网地址 · ' + hint + '，查看隧道设置');
}
function mobileServiceCard() {
  let lan = '';
  if (state.options.lan) {
    if (state.options.mdns) {
      const url = mdnsURL();
      const hint = `<span>局域网域名</span><small class="${mdnsError() ? 'mdnsError' : 'muted'}">${mdnsHint()}</small>`;
      lan = url ? phoneCopyRow('局域网域名', url, 'copy:mdns') : mdnsError()
        ? act('openConfig:server', hint + icon('right', 13), 'phoneAccess', mdnsHint() + '，查看服务与接入')
        : `<div class="phoneAccess">${hint}</div>`;
    }
    const label = state.options.mdns ? '局域网 IP' : '局域网地址';
    lan += state.lanIP ? phoneCopyRow(label, lanURL(), 'copy:lan')
      : `<div class="phoneAccess"><span>${label}</span><small>暂无可用局域网地址</small></div>`;
  }
  return `<section class="panel phoneHero">
 <div class="growrow">${act('copy:url', `<span class="sub inline">${icon('copy', 15)}Base URL</span><b>${baseURLText()}</b>`, 'phoneURL', '复制 Base URL ' + baseURL())}${power(running, state.starting)}</div>
 ${lan}${phoneTunnelRow()}${overviewKeyRow(true)}
 <div class="phoneMetrics">${act('go:pool', `<b>${legal().length}/${accounts.length}</b><span>可用账号</span>`)}${act('go:calls', `<b class="accent">${fmt(state.metrics.total)}</b><span>本周期调用 ›</span>`)}</div>
 <div class="row muted">${icon('clock', 14)}<span id="reset"></span></div></section>`;
}
function mobileHome() {
  if (state.setupPending) {
    const showService = running || state.options.lan || state.options.tunnelEnabled;
    return alerts() + (showService ? mobileServiceCard() : '') + (accounts.length ? setupNext() : setupPanel());
  }
  return (
    alerts() + mobileServiceCard() + `
 <div class="phoneQuick">${act('add', `<i>${icon('plus', 18)}</i>添加账号${icon('right', 14)}`, 'panel')}${act('go:models', `<i>${icon('models', 16)}</i>模型目录${icon('right', 14)}`, 'panel')}</div>
 <div class="mLabel"><h3>账号池</h3>${link('go:pool', '管理')}</div><div class="panel poolBody"><div class="poolTop"><b>${legal().length} / ${accounts.length} 可用</b>${route === 'sticky' ? '粘性调度' : '轮询调度'}</div>${health()}${accounts
   .slice(0, 4)
   .map((a) =>
     act(
       'menu:' + a.id,
       `${rank(a)}<span class="pname"><span class="nowrap">${esc(a.n)}</span>${tier(a.tier)}</span>${stateText(label(a), tone(a)) + icon('more', 18)}`,
       'person',
     ),
   )
   .join(
     '',
   )}${accounts.length > 4 ? act('go:pool', '查看全部 ' + accounts.length + ' 个账号', 'link seeAll') : ''}</div>
 <div class="mLabel"><h3>最近调用</h3>${replayStatus()}${link('go:calls', '全部记录')}</div>${mobileRows(data.slice(0, 5), true)}`
  );
}
function rowTokens(u) {
  if (!u) return '';
  const cached = u.cached ? `<small class="pos">缓存 ${fmt(u.cached)} · ${Math.round((u.cached * 100) / u.input)}%</small>` : '';
  const tools = u.tools ? `<small class="toolInput">工具输入 ${fmt(u.tools)}</small>` : '';
  return `<div class="rowTokens">
    <div>输入 <b>${fmt(u.input)}</b>${cached}${tools}</div>
    <div>输出 <b>${fmt(u.output)}</b>${u.thoughts ? `<small class="accent">思考 ${fmt(u.thoughts)}</small>` : ''}</div>
  </div>`;
}
function mobileCallRow(x, compact = false) {
  const speed = !compact && generationSpeed(x);
  const usage = callTokens(x.usage);
  const error = x.message && x.status >= 400;
  const timing = [
    compact && !error && x.status && usage && `输入 ${fmt(usage.input)} · 输出 ${fmt(usage.output)}`,
    x.first ? '首字 ' + delay(x.first) : !x.status && x.stream && '等待首字',
    (x.status ? '耗时 ' : '已用 ') + callTime(x),
    speed || (!compact && !x.status && x.stream && x.first && '<span class="accent">生成中</span>'),
  ].filter(Boolean);
  return act(
    'row:' + x.id,
    `<div class="row callHeadline">${badgeFor(x)}<b class="mono grow">${esc(x.model || x.path || '—')}</b><small>${clock(x.time)}</small></div>
     <div class="row">${callBadges(x)}</div>
     ${error ? `<small class="rowError ${x.status === 499 ? 'muted' : 'neg'}">${esc(x.message)}</small>` : compact ? '' : rowTokens(usage)}
     <small class="rowTiming">${timing.map((v) => `<span>${v}</span>`).join('')}</small>
     ${capabilityTags(x, compact)}`,
    compact ? 'mCall compact' : 'mCall',
  );
}
function mobileRows(rows, compact = false) {
  const items = rows.map(x => mobileCallRow(x, compact)).join('');
  return `<div class="panel phoneRows" data-window="${compact ? '' : esc(historyResult.windowCursor)}">${items || listEmpty('没有符合条件的请求')}</div>`;
}
function mobileRecords() {
  const rows = rowsFor();
  const ct =
    [scopeModel, scopeProtocol, scopeAccount, scopeApiKey].filter((v) => v !== 'all').length + Number(period !== 'day');
  return `<div class="toolbar">${filterInput('搜索模型、账号、请求 ID')}</div><div class="growrow filterHead">${seg(
    'scope',
    [
      ['all', '全部'],
      ['success', '成功'],
      ['fail', '失败'],
    ],
    scope,
  )}${act('filters', icon('filter', 14) + `筛选${ct ? ' ' + ct : ''}`, ct ? 'soft' : 'btn')}</div>
 ${ct ? `<div class="choiceSummary">${[
   ...(period === 'day' ? [] : [periods.find(([id]) => id === period)?.[1]]),
   ...Object.keys(callFields).filter((key) => callChoices(key).length).map(callChoiceLabel),
 ].map((label) => badge(label, 'pink')).join('')}</div>` : ''}
 ${recordSummary()}<div class="mLabel"><small>共 ${pageTotal()} 条</small></div>
 ${listNotice()}${mobileRows(rows)}${moreRecords()}`;
}
function modalBody(id) {
  if (id === 'filters')
    return `<div class="panel mform">${kv('时间范围', drop('f-time', '时间范围', periods, period))}<div id="dateSlot">${period === 'custom' ? pickDates() : ''}</div></div>
      ${Object.keys(callFields).map((field) => callChoiceList(field, true)).join('')}
      ${act('resetFilters', '重置筛选', 'soft full')}`;
  if (id === 'stop') return state.viaTunnel
    ? '<p>停止服务会断开当前隧道。之后需要从本机或其他入口重新启动服务。</p>'
    : usingLanName()
      ? `<p>停止服务也会停用当前局域网域名。请通过 ${state.lanIP ? esc('http://' + state.lanIP + ':' + consolePortFor(state.options)) : '本机'} 重新打开控制台。</p>`
      : '<p>停止后，客户端将暂时无法发起新的请求。</p>';
  return importForm(id);
}
const modalTitle = (k) =>
  ({
    add: '添加账号',
    filters: '筛选',
    stop: '停止服务？',
    relogin: state.canLogin ? '重新登录' : '重新导入 Cookie',
  })[k];
const modalOK = (k) =>
  k === 'filters'
    ? '完成'
    : k === 'stop'
      ? '停止服务'
      : browserMethod()
        ? loginTask
          ? '登录中…'
          : phone()
            ? '登录'
            : '打开登录窗口'
        : '导入';
function showModal(id, method = 'browser') {
  if (id === 'add' || id === 'relogin') {
    pendingFiles = [];
    loginMethod = state.canLogin ? method : 'cookie';
  }
  if (phone() && id !== 'stop') {
    enterPane(id);
    return;
  }
  const d = $('#dlg');
  d.classList.remove('accountMenu');
  modal = id;
  d.innerHTML = `<div class="sheethead"><h2>${modalTitle(id)}</h2>${phone() ? '' : ico('dismiss', 'close', '关闭', 19)}</div><div class="dialogBody">${modalBody(id)}</div><div class="dialogActions">${act('dismiss', '取消', 'btn')}${act('apply:' + id, modalOK(id), id === 'stop' ? 'danger' : 'primary')}</div>`;
  d.setAttribute('aria-label', modalTitle(id));
  d.showModal();
  if ($('#label')) {
    updateLoginForm();
    if (!browserMethod()) $('#label').focus();
  }
}
function mobilePane() {
  if (pane === 'listing')
    return page === 'calls'
      ? mobileBack('调用记录', ico('export:calls', 'download', '导出筛选结果', 18, 'pink')) + mobileRecords()
      : mobileBack('模型额度') + gallery();
  if (['add', 'filters', 'relogin'].includes(pane))
    return (
      mobileBack(modalTitle(pane), act('apply:' + pane, modalOK(pane), 'link')) +
      `<div class="mFormPage">${modalBody(pane)}</div>`
    );
  if (pane === 'request' && (page === 'captures' || mode === 'raw'))
    return (
      mobileBack('请求与响应', ico('exportBody', 'download', '导出请求与响应', 18, 'pink')) +
      viewerBody(selectedCapture())
    );
  if (pane === 'request')
    return (
      mobileBack(
        mode === 'raw' ? '请求与响应' : '调用详情',
        ico('copy:id', 'copy', '复制请求 ID', 18, 'pink'),
      ) + inspect(eventByID(active))
    );
  if (pane === 'account')
    return (
      mobileBack('账号详情', ico('mail', showMail ? 'eye' : 'hidden', '切换邮箱', 19, 'pink')) +
      quotaClock() +
      accountPanel(account(acct))
    );
  if (pane === 'model')
    return (
      mobileBack(
        page === 'quota' ? '模型额度详情' : '模型详情',
        ico('copy:model', 'copy', '复制模型 ID', 19, 'pink'),
      ) + gallery()
    );
  if (pane === 'retryRules') return mobileRetryRules();
  if (pane === 'config')
    return (
      mobileBack(configTitle(selectedSettings)) +
      `<div class="configGrid phoneConfig">${settingsCard()}${saveArea()}</div>`
    );
  return '';
}
