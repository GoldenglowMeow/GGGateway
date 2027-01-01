'use strict';
const $ = (s) => document.querySelector(s),
  $$ = (s) => [...document.querySelectorAll(s)];
const esc = (v) =>
  String(v ?? '').replace(
    /[<>"'&]/g,
    (k) => ({ '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;', '&': '&amp;' })[k],
  );
const pages = {
  home: '概览',
  pool: '账号池',
  quota: '模型额度',
  models: '模型目录',
  calls: '调用记录',
  captures: '请求与响应',
  logs: '运行日志',
  settings: '设置',
};
const signs = {
  home: 'home',
  pool: 'users',
  quota: 'chart',
  models: 'models',
  calls: 'records',
  captures: 'arrows',
  logs: 'terminal',
  settings: 'settings',
};
const act = (command, inner, cl = '', label = '', attrs = '') =>
  `<button type="button" class="${cl}" data-action="${esc(command)}" ${label ? `title="${esc(label)}" aria-label="${esc(label)}"` : ''} ${attrs}>${inner}</button>`;
const ico = (cmd, name, title, sz = 17, cl = '') => act(cmd, icon(name, sz), 'iconbtn ' + cl, title);
const link = (cmd, label) => act(cmd, esc(label) + icon('right', 13), 'link');
const plus = () => act('add', icon('plus', 15) + '添加账号', 'link');
const badge = (text, cls = '') => `<span class="pill ${cls}">${esc(text)}</span>`;
const tier = (s) => (['Free', 'ProTrial', 'Pro', 'UltraTrial', 'Ultra', 'Plus'].includes(s) ? badge(s, 'tier ' + s) : '');
const deliveryBadge = (x, detailed = false) =>
  x.category === 'control'
    ? ''
    : badge(
        !x.stream
          ? '非流'
          : detailed && x.delivery !== 'jsonStream'
            ? '流式（SSE）'
            : detailed && x.delivery === 'jsonStream'
              ? '流式（JSON 流）'
              : '流式',
        x.stream ? 'delivery stream' : 'delivery sync',
      );
const formatBadges = (x, detailed = false) =>
  (x.protocol ? badge(x.protocol, 'pink') : '') + deliveryBadge(x, detailed);
function callBadges(x, detailed = false) {
  const name = accountName(x);
  const owner = name === '—' ? '' :
    `<span class="pill callAccount nowrap" title="${esc(name)}">${esc(name)}</span>`;
  const replay = x.replayOf ? badge('本地回放', 'pink') :
    detailed && x.responseSaved && x.capture ? badge('响应已保存', 'ok') : '';
  return formatBadges(x, detailed) + owner + tier(x.tier) + replay;
}
const stateText = (s, c) => `<span class="status ${c}"><i class="dot"></i>${esc(s)}</span>`;
const kv = (k, v) => `<div class="kv"><span>${k}</span><span>${v}</span></div>`;
const panel = (title, body, opt = '', cl = '') =>
  `<section class="panel ${cl}"><div class="ph"><h2>${title}</h2>${opt}</div>${body}</section>`;
const seg = (key, list, selected) =>
  `<div class="seg">${list.map(([val, txt]) => act(key + ':' + val, txt, selected === val ? 'active' : '', '', `aria-pressed="${selected === val}"`)).join('')}</div>`;
const drop = (k, label, options, selected) =>
  `<select aria-label="${label}" data-select="${k}">${options.map(([id, n]) => `<option value="${esc(id)}" ${String(id) === String(selected) ? 'selected' : ''}>${esc(n)}</option>`).join('')}</select>`;
const fmt = (n) => Number(n || 0).toLocaleString('en-US');
const short = (n) =>
  n > 999999 ? (n / 1e6).toFixed(2) + 'M' : n > 9999 ? (n / 1e3).toFixed(1) + 'K' : fmt(n);
const badgeFor = (x) =>
  badge(
    x.status || '处理中',
    !x.status
      ? 'pink'
      : x.status === 429 || x.blocked
        ? 'limited'
        : x.status < 400
          ? 'ok'
          : x.status === 499
            ? ''
            : 'bad',
  );
const tone = (a) =>
  !a.enabled ? 'muted' : a.problem ? 'warn' : a.cooling ? 'bad' : a.limited ? 'partial' : 'pos';
const label = (a) =>
  !a.enabled
    ? '已停用'
    : a.problem ||
      (a.cooling ? '冷却中' : a.limited ? '部分受限' : signing(a) === '准备中' ? '准备中' :
        signing(a) === '活跃' ? '已就绪' : '已登录');
const rank = (a) => `<span class="rank ${tone(a)}">${accounts.indexOf(a) + 1}</span>`;
const elapsed = (n) =>
  [Math.floor(n / 3600), Math.floor((n % 3600) / 60), n % 60]
    .map((j) => String(j).padStart(2, '0'))
    .join(':');
const clock = (t) =>
  new Date(t).toLocaleTimeString('zh-CN', {
    hourCycle: 'h23',
    hour: '2-digit',
    minute: '2-digit',
    second: '2-digit',
  });
const when = (t) => new Date(t).toLocaleDateString('zh-CN') + ' ' + clock(t);
const delay = (n) => (n >= 1000 ? (n / 1000).toFixed(2) + ' s' : n + ' ms');
const narrow = window.matchMedia(
  '(max-width: 880px), (pointer: coarse) and (max-width: 1024px) and (max-height:520px)',
);
let keyboardLayout = null;
const phone = () => keyboardLayout ?? narrow.matches;
let state,
  accounts = [],
  models = [],
  data = [],
  acct = '',
  running = false,
  born = 0,
  route = 'sticky',
  resetAt = 0;
let pane = '',
  returnFocus = '',
  modal = '',
  selectedSettings = 'server';
const account = (id) => accounts.find((a) => a.id === id);
const accountName = (x) => x.account || account(x.a)?.n || '—';
const mailOf = (a) => a?.email || '';
const maskedMail = (a) => (!mailOf(a) ? '邮箱待同步' : showMail ? mailOf(a) : '****@*****.***');
const signing = (a) =>
  !running || !a.enabled ? '空闲' : { ready: '活跃', preparing: '准备中' }[state.signers?.[a.id]] || '空闲';
const accountAvailable = (a) =>
  a.enabled && !a.verify && !a.loginRequired && !(a.cooldowns?.['*'] > Date.now());
const legal = () => (state.paused ? [] : accounts.filter(accountAvailable));
const canUseModel = (a, i) =>
  models[i]?.info.accounts?.includes(a.id) && !(a.cooldowns?.[models[i][0]] > Date.now());
const limitedCount = (a) =>
  Object.entries(a.cooldowns || {}).filter(([k, v]) => k !== '*' && v > Date.now()).length;
let priorModels = new Set(),
  usageByAccount = new Map(),
  usageByModel = new Map(),
  priorByModel = new Map();
const countsFor = (a) => usageByAccount.get(a.id) || { calls: 0, succeeded: 0, failed: 0 };
const total = (arr, fn) => arr.reduce((s, x) => s + fn(x), 0);
const average = (m) => (m.samples ? Math.round(m.first / m.samples) : 0);
const speed = (m) => (m.window ? ((1000 * m.generated) / m.window).toFixed(1) + ' t/s' : '—');
const resetCaption = () =>
  (new Date(resetAt).toDateString() === new Date().toDateString() ? '今日' : '明日') +
  ' ' +
  clock(resetAt).slice(0, 5);
function eventRow(x) {
  const tokens = callTokens(x.usage);
  return {
    ...x,
    rid: x.id,
    a: x.accountId,
    first: x.first || 0,
    status: x.status || 0,
    total: x.duration || (!x.status ? Math.max(0, Date.now() - x.time) : 0),
    size: x.bytes || 0,
    input: tokens?.input ?? 0,
    output: tokens?.output ?? 0,
  };
}
function useState(v, changes) {
  const has = (key) => !changes || changes.has(key);
  state = v;
  if (has('keys')) selectOverviewKey(overviewKeyID);
  state.stats ||= [];
  const usage = has('stats') || has('previousStats');
  if (has('accountCounts')) usageByAccount = new Map(Object.entries(v.accountCounts || {}));
  if (usage) {
    const keyed = (x) => [x.id + '/' + x.model, x];
    usageByModel = new Map(state.stats.map(keyed));
    priorByModel = new Map((v.previousStats || []).map(keyed));
    priorModels = new Set((v.previousStats || []).map(row => row.model));
  }
  born = v.started || 0;
  running = !!born;
  resetAt = v.reset;
  if (has('accounts')) {
    accounts = (v.accounts || []).map((a) => ({
      ...a,
      n: a.label,
      limited: limitedCount(a) > 0,
      cooling: a.cooldowns?.['*'] > Date.now(),
      problem: a.loginRequired ? '需重新登录' : a.verify ? '需要验证' : '',
    }));
    if (!account(acct)) acct = accounts[0]?.id || '';
  }
  if (has('models') || usage) {
    const previousName = models[model]?.[0];
    models = (v.models || []).map((m) =>
      Object.assign([m.name, m.display || m.name, m.tier || 'Free', m.input, m.output, m.total || m.output], {
        info: m,
      }),
    );
    const known = new Set(models.map((m) => m[0]));
    for (const x of [...state.stats, ...(v.previousStats || [])])
      if (x.model && !known.has(x.model)) {
        known.add(x.model);
        models.push(
          Object.assign([x.model, x.model, x.tier || 'Free', 0, 0, 0], { info: { historyOnly: true } }),
        );
      }
    model = Math.max(
      0,
      models.findIndex((m) => m[0] === previousName),
    );
  }
  if (has('recent') || has('active')) {
    const live = new Map((v.active || []).map(x => [x.id, x]));
    data = (v.recent || []).map(x => eventRow(live.get(x.id) || x));
  }
  route = v.options.sticky ? 'sticky' : 'cycle';
  if (has('settingsVersion') || has('models') || has('autoStart') || has('quota')) updateSettings(v);
}
const baseURL = () =>
  !globalThis.ggPanel && !state.recoveryConsole && (state.viaTunnel || sharedPort(state.options)) ? location.origin : 'http://127.0.0.1:' + (state.publishedPort || state.options.port);
function baseURLText() {
  const url = new URL(baseURL());
  return (
    '<span class="sub">' +
    esc(url.protocol) +
    '//</span>' +
    esc(url.hostname) +
    (url.port ? '<span class="accent">:' + esc(url.port) + '</span>' : '')
  );
}
const lanURL = () => 'http://' + state.lanIP + ':' + state.options.port;
const lanName = (options = state.options) => (options.mdnsName || state.mdnsDefault) + '.local';
const mdnsURL = () => running && state.options.lan && state.options.mdns && state.mdnsState === 'ready' && state.lanIP
  ? 'http://' + lanName() + ':' + state.options.port : '';
const mdnsError = () => ['conflict', 'failed'].includes(state.mdnsState);
function mdnsHint() {
  if (!running && !state.starting) return '服务启动后生效';
  if (state.mdnsState === 'conflict') return '域名已被其他设备使用';
  if (state.mdnsState === 'failed') return '域名发布失败，可使用 IP 地址访问';
  if (state.mdnsState === 'waiting') return '等待局域网连接';
  return mdnsURL() ? '' : '正在发布…';
}
const usingLanName = () => state.options.lan && state.options.mdns && !state.viaTunnel &&
  location.hostname.toLowerCase().replace(/\.$/, '') === lanName();
// Enterprise WebView policies can deny access even to the localStorage
// property. A preference must not stop the rest of the panel from starting.
function uiPreference(key, value) {
  try {
    if (value === undefined) return localStorage.getItem(key);
    if (value === null) localStorage.removeItem(key);
    else localStorage.setItem(key, value);
  } catch {
    return null;
  }
}
let lanChoice = uiPreference('gg.lanAddress') === 'ip' ? 'ip' : 'name';
let overviewKeyID = uiPreference('gg.overviewKeyID') || '';
const overviewKey = () => state.keys?.find(k => k.enabled && k.id === overviewKeyID);
const hasOtherOverviewKey = () => state.keys.some(k => k.enabled && k.id !== overviewKeyID);
function selectOverviewKey(id) {
  const keys = state.keys || [];
  const next = (keys.find(k => k.enabled && k.id === id) || keys.find(k => k.enabled))?.id || '';
  if (next === overviewKeyID) return;
  overviewKeyID = next;
  uiPreference('gg.overviewKeyID', overviewKeyID || null);
}
function overviewKeyRow(mobile) {
  const k = overviewKey();
  const row = mobile ? 'phoneAccess' : 'key';
  if (!k) return `<div class="${row}"><span>API Key</span><small>未设置</small></div>`;
  const mask = state.keyMasks[k.id];
  if (!hasOtherOverviewKey()) {
    return mobile ? phoneCopyRow('API Key', mask, 'copy:key')
      : act('copy:key', `API Key <span class="mono">${esc(mask)}</span> ${icon('copy', 14)}`, 'key', '复制 API Key');
  }
  const chip = `<span class="keyChip">${icon('key', mobile ? 15 : 13)}<span class="nowrap">${esc(k.name)}</span>${icon('down', mobile ? 15 : 13)}</span>`;
  const picker = act('overviewKeys', chip, 'keyOpener', '切换 API Key · ' + k.name,
    'aria-haspopup="menu" aria-controls="popup" aria-expanded="false"');
  const copy = act('copy:key', `<span class="mono">${esc(mask)}</span>${icon('copy', mobile ? 20 : 14)}`,
    'keyCopy', '复制 API Key · ' + k.name);
  return `<div class="${row} keyPick">${picker}${copy}</div>`;
}
function overviewKeyMenu() {
  const items = state.keys.filter(k => k.enabled).map(k => {
    const active = k.id === overviewKeyID;
    return act('chooseKey:' + encodeURIComponent(k.id),
      `<span class="keyOptionName">${esc(k.name)}</span><span class="mono">${esc(state.keyMasks[k.id])}</span>`,
      'menuLine', '', `role="menuitemradio" aria-checked="${active}" tabindex="${active ? 0 : -1}"`);
  }).join('');
  popupAt('overviewKeys', `<div class="keyMenu" role="menu" aria-label="API Key"><div class="keyTitle">API Key</div>${items}</div>`);
}
function notice(title, message, action = '') {
  return (
    '<div class="note"><div class="growrow"><b class="row">' +
    icon('warn', 16) +
    esc(title) +
    '</b>' +
    action +
    '</div><span class="sub">' +
    esc(message) +
    '</span></div>'
  );
}
function alerts() {
  const problems = issue();
  return (
    releaseNotice() +
    (!state.browser && state.docker
      ? notice('签名浏览器未就绪', '请检查 renderer 容器的运行状态和日志。', act('checkRenderer', '重新检测', 'soft'))
      : '') +
    (!state.browser && !state.docker
      ? notice(
          '未检测到浏览器',
          state.browserHint || '运行签名服务需要 Chromium、Chrome 或 Edge。',
          link('openConfig:about', '运行诊断'),
        )
      : '') +
    (state.storageError ? notice('存储不可用', state.storageError) : '') +
    (state.webFailure && state.webFailure !== state.failure ? notice('Web 管理未启动', state.webFailure, link('openConfig:server', '设置')) : '') +
    (state.failure ? notice('服务启动失败', state.failure, link('openConfig:server', '设置')) : '') +
    (state.paused
      ? notice('上游调用已暂停', state.pauseReason || '请检查当前网络。', act('resume', '恢复调用', 'link'))
      : '') +
    (running && problems.length
      ? notice(
          problems.length + ' 个账号需要处理',
          problems.map((a) => a.n + ' ' + a.problem).join(' · '),
          link('attention', '去处理'),
        )
      : '')
  );
}
function accessInfo() {
  let lan = '';
  if (state.options.lan) {
    const scope = sharedPort(state.options) ? '控制台与 API' : '仅 API';
    const mdns = state.options.mdns;
    const domain = mdns && lanChoice === 'name';
    const value = domain ? mdnsURL() : state.lanIP ? lanURL() : '';
    const select = mdns ? seg('lanChoice', [['name', '域名'], ['ip', 'IP']], lanChoice) : '';
    let address;
    if (value) {
      address = act(domain ? 'copy:mdns' : 'copy:lan', '<span class="nowrap">' + esc(value) + '</span>' + icon('copy', 14),
        'link publicCopy', '复制局域网地址 ' + value);
    } else if (domain && mdnsError()) {
      address = act('openConfig:server', '<span class="nowrap">' + mdnsHint() + '</span>' + icon('right', 13),
        'link publicCopy mdnsError', mdnsHint() + '，查看服务与接入');
    } else {
      address = '<span class="muted nowrap">' + (domain ? mdnsHint() : '暂无可用地址') + '</span>';
    }
    lan = `<div class="tunnelSummary${mdns ? ' hasMDNS' : ''}"><div class="row"><span>局域网地址</span>${select}<span class="sub">${scope}</span></div>${address}</div>`;
  }
  const rows = lan + tunnelOverview();
  return rows ? '<div class="lanInfo">' + rows + '</div>' : '';
}
let rangeStart = '',
  rangeEnd = '',
  sortKey = '',
  sortDir = -1;
let page = 'home',
  active = null,
  model = 0,
  currentLog = 'all',
  mode = 'summary',
  which = 'response',
  showMail = false,
  q = '',
  scope = 'all',
  scopeAccount = 'all',
  scopeProtocol = 'all',
  scopeApiKey = 'all',
  scopeModel = 'all',
  period = 'day',
  pageNo = 0,
  sortMode = false,
  detailOn = false;
let toastId, dragged;

const issue = () => accounts.filter((a) => a.enabled && a.problem);
const recordSections = [
  ['calls', '调用记录'],
  ['captures', '请求与响应'],
];
const desktopPage = () => (page === 'captures' ? 'calls' : page);
const desktopTitle = (id) => (id === 'calls' ? '记录' : pages[id]);
const pageTools = (content) => (phone() ? content : `<div class="pageTools">${content}</div>`);
const nav = (id) => {
  const current = desktopPage() === id;
  const hasUnsaved = id === 'settings' && dirty();
  return act(
    'go:' + id,
    icon(signs[id], 18) +
      '<span>' +
      desktopTitle(id) +
      '</span>' +
      (id === 'pool' && issue().length ? '<em>' + issue().length + '</em>' : ''),
    'nav ' + (current ? 'current' : '') + (hasUnsaved ? ' hasDraft' : ''),
    desktopTitle(id) + (hasUnsaved ? ' · 有尚未保存的修改' : ''),
    current ? 'aria-current="page"' : '',
  );
};
const currentTheme = () => document.documentElement.classList.contains('dark');
function rail() {
  const [, label, glyph] = appearances.find(([id]) => id === appearance) || appearances[0];
  const toggle = () =>
    act('theme', icon(glyph, 18), 'iconbtn', '界面主题 · ' + label,
      'aria-haspopup="menu" aria-controls="popup" aria-expanded="false"');
  $('#rail').innerHTML =
    act(
      'go:home',
      brand('desk') + brand('compact').match(/<svg[\s\S]*?<\/svg>/)[0],
      'brandButton',
      'GG Gateway',
    ) +
    ['home', 'pool', 'quota', 'models'].map(nav).join('') +
    '<div class="rule"></div>' +
    ['calls', 'logs'].map(nav).join('') +
    `<div class="foot">${nav('settings')}<div class="growrow footbar"><div><b>GG Gateway</b><small>v${esc(state.version)}</small></div>${toggle()}</div></div>`;
  $('#mobile').innerHTML =
    `<div class="growrow">${brand('small')}${drop('go', '页面', Object.entries(pages), page)}${toggle()}</div>`;
}
const hasResetHeader = () => !phone() && !previousQuota() && ['home', 'quota', 'pool'].includes(page);
const serviceTone = () => state.starting ? 'warn' : running && state.paused ? 'neg' : running ? 'live' : 'muted';
function heading() {
  return `<header><h1>${desktopTitle(desktopPage())}</h1>${desktopPage() === 'calls' ? '<div class="recordNav">' + seg('tab', recordSections, page) + '</div>' : ''}${hasResetHeader() ? `<div class="titlemeta">${icon('clock', 15)}<span id="reset"></span></div>` : ''}<div class="row service">${replayStatus()}<span class="status ${serviceTone()}"><i class="dot"></i><span id="clock">${state.starting ? '启动中' : running ? '运行中' : '未运行'}</span></span>${power(running, state.starting)}</div></header>`;
}
function stamp() {
  const now = Date.now();
  const replayTime = now + replayClockOffset;
  checkReplayExpiry(replayTime);
  for (const el of $$('[data-replay-until]')) {
    set(el, replayRemaining(+el.dataset.replayUntil, replayTime));
  }
  function set(el, value) {
    if (el.textContent !== value) el.textContent = value;
  }
  for (const el of $$('[data-call-start]'))
    set(el, delay(Math.max(0, now - Number(el.dataset.callStart))));
  for (const el of $$('[data-countdown]'))
    set(el, elapsed(Math.max(0, Math.ceil((Number(el.dataset.countdown) - now) / 1000))));
  const reset = $('#reset');
  if (reset) set(reset, '距额度刷新 ' + elapsed(Math.max(0, Math.floor((resetAt - now) / 1000))) + ' · ' + resetCaption());
  const uptime = $('#clock');
  if (!uptime) return;
  const duration = elapsed(Math.max(0, Math.floor((now - born) / 1000)));
  if (phone()) {
    set(uptime, state.starting ? '启动中' : running && state.paused ? '调用已暂停' : running ? duration : '未运行');
    if (running && !state.paused && !state.starting) uptime.setAttribute('aria-label', '已运行 ' + duration);
    else uptime.removeAttribute('aria-label');
  } else {
    set(uptime, state.starting ? '启动中' : state.paused ? '已暂停' : running && state.active.length
      ? '处理中 ' + state.active.length : running ? '已运行 ' + duration : '未运行');
  }
}
function spark(arr, idx) {
  let mx = Math.max(...arr),
    mn = Math.min(...arr),
    path = '';
  const pts = arr.map((v, i) => [(100 * i) / (arr.length - 1), 32 - ((v - mn) / Math.max(1, mx - mn)) * 26]);
  pts.forEach(([x, y], i) => {
    if (!i) {
      path = `M${x} ${y}`;
      return;
    }
    const [a, b] = pts[i - 1];
    const m = (a + x) / 2;
    path += ` C${m} ${b} ${m} ${y} ${x} ${y}`;
  });
  return `<svg class="spark" viewBox="0 0 101 40" preserveAspectRatio="none" aria-hidden="true"><defs><linearGradient id="sp${idx}" x1="0" x2="0" y1="0" y2="1"><stop stop-color="var(--rose)" stop-opacity=".2"/><stop offset="1" stop-color="var(--rose)" stop-opacity=".01"/></linearGradient></defs><path d="${path} V40 H0 Z" fill="url(#sp${idx})"/><path d="${path}" stroke="var(--rose)" stroke-width="1.55" fill="none" vector-effect="non-scaling-stroke" stroke-linecap="round"/></svg>`;
}
function metrics() {
  const m = state.metrics,
    groups = state.trend,
    sumIn = m.input,
    sumOut = m.output;
  const [latency, unit = ''] = m.samples ? delay(average(m)).split(' ') : ['—'];
  const metric = (title, val, unit, note, values, i) => {
    if (!m.total) {
      val = i === 2 ? '—' : '0';
      unit = '';
      note = '暂无调用记录';
      values = values.map(() => 0);
    }
    return `<section><span class="label">${title}</span><div class="statvalue"><div class="num">${val}<small>${unit}</small></div>${spark(values, i)}</div><div class="hint">${note}</div></section>`;
  };
  return `<div class="panel metrics">
 <section class="address"><span class="label">Base URL</span>
 ${act('copy:url', `<span>${baseURLText()}</span>${icon('copy', 15)}`, 'url inline', '复制 Base URL ' + baseURL())}
 ${overviewKeyRow(false)}</section>
 ${metric(
   '本周期调用',
   fmt(m.total),
   '次',
   `成功率 <b class="pos">${m.ok + m.errors ? ((100 * m.ok) / (m.ok + m.errors)).toFixed(1) + '%' : '—'}</b>`,
   groups.map((a) => a.total),
   0,
 )}
 ${metric(
   'Token 消耗',
   short(sumIn + sumOut),
   '',
   `输入 ${short(sumIn)} · 输出 ${short(sumOut)}`,
   groups.map((a) => a.input + a.output),
   1,
 )}
 ${metric('平均首字', latency, unit, `生成均速 ${speed(m)}`, groups.map(average), 2)}
 ${accessInfo()}
 </div>`;
}
function health() {
  return `<div class="health" style="--accounts:${accounts.length || 1}" aria-label="${legal().length} 个可用账号">${accounts.map((a) => `<i class="${tone(a)}"></i>`).join('')}</div>`;
}
const poolHeightRatio = 0.45;
function overviewSide() {
  // Even the shortest desktop account row is 36px. Avoid rendering an entire large pool.
  const maxRows = Math.ceil((innerHeight * poolHeightRatio) / 36);
  const pool = panel(
    '账号池',
    `<div class="poolBody"><div class="poolTop"><span><b>${legal().length} / ${accounts.length}</b> 可用</span>${route === 'sticky' ? '粘性调度' : '轮询调度'}</div>${health()}${
      accounts.length
        ? accounts
            .slice(0, maxRows)
            .map((a) =>
              act(
                'account:' + a.id,
                `${rank(a)}<span class="pname"><span class="nowrap">${esc(a.n)}</span>${tier(a.tier)}</span>${stateText(label(a), tone(a))}`,
                'person',
              ),
            )
            .join('')
        : '<div class="empty">暂无账号</div>'
    }</div>`,
    `<div class="row poolActions">${plus()}${link('go:pool', '查看全部')}</div>`,
  );
  return `<div class="aside">${pool}${overviewQuota()}</div>`;
}
// Reserve a complete first row in each summary when both fit. At very short
// heights the usual 45% pool cap can otherwise remove the last account.
function fitOverview(aside, height) {
  const [pool, quota] = aside.children;
  for (const row of aside.querySelectorAll('.person[hidden], .qEntry[hidden]')) row.hidden = false;
  const gap = parseFloat(getComputedStyle(aside).rowGap);
  const quotaRows = quota.querySelectorAll('.qEntry');
  let firstQuota = quota.getBoundingClientRect().height;
  for (let i = 1; i < quotaRows.length; i++) firstQuota -= quotaRows[i].getBoundingClientRect().height;
  const hide = [];
  function fit(card, selector, limit, keepFirst = 0) {
    let used = card.getBoundingClientRect().height;
    const rows = card.querySelectorAll(selector);
    for (let i = rows.length - 1; i >= 0 && used > limit; i--) {
      if (i === 0 && used <= keepFirst) break;
      used -= rows[i].getBoundingClientRect().height;
      hide.push(rows[i]);
    }
    return used;
  }
  const available = height - gap - firstQuota;
  const poolHeight = fit(pool, '.person', Math.min(available, height * poolHeightRatio), available);
  fit(quota, '.qEntry', height - poolHeight - gap);
  for (const row of hide) row.hidden = true;
}
function tableHead(fields) {
  return (
    '<div class="gridrow lbl">' +
    fields
      .map(([title, cl, key]) => {
        if (!key || phone()) return '<span class="' + (cl || '') + '">' + title + '</span>';
        const selected = key === sortKey;
        const label = key === 'remaining' && innerWidth < 1070 ? '剩余' : title;
        return act(
          'order:' + key,
          label + icon(selected ? (sortDir === 1 ? 'up' : 'down') : 'sort', 12),
          'sortHead ' + (cl || '') + (selected ? ' chosen' : ''),
          '按' + title + '排序' + (selected ? (sortDir > 0 ? ' · 升序' : ' · 降序') : ''),
        );
      })
      .join('') +
    '</div>'
  );
}
function orderRows(rows, value) {
  if (!sortKey) return rows;
  return rows.sort((a, b) => {
    const x = value(a),
      y = value(b);
    if (x == null || y == null) return x == null ? (y == null ? 0 : 1) : -1;
    return (typeof x === 'string' ? x.localeCompare(y, 'zh-CN') : x - y) * sortDir;
  });
}
function callTable(rows, brief = false) {
  const maxRows = brief ? 10 : 12;
  const count = brief ? rows.length : historyResult.stats.total;
  const pages = Math.max(1, Math.ceil(count / maxRows));
  if (!brief && !loadingRecords && !historyError) pageNo = Math.max(0, Math.min(pageNo, pages - 1));
  const title = brief
    ? `<div class="ph"><h2>最近调用</h2>${link('go:calls', '全部记录')}</div>`
    : recordSummary();
  const body = datedRows(rows.slice(0, maxRows), brief, (x, date) => desktopCallRow(x, brief, date));
  const foot = brief || (historyError && !body) ? '' : `<div class="tableFoot"><span>共 ${fmt(count)} 条</span><div class="right">${act('prev', icon('back', 15), 'iconbtn', '上一页', pageNo ? '' : 'disabled')}${pageNo + 1} / ${pages}${act('next', icon('right', 15), 'iconbtn', '下一页', pageNo + 1 < pages ? '' : 'disabled')}</div></div>`;
  return `<div class="panel table callTable">${title}${body || listEmpty('没有符合条件的请求')}${foot}</div>`;
}
function home() {
  const notices = alerts();
  return (
    (notices ? '<div class="pageTools homeAlerts">' + notices + '</div>' : '') + metrics() +
    (state.setupPending && !accounts.length
      ? setupPanel()
      : `<div class="mainGrid homeGrid">${state.setupPending ? setupNext() : callTable(data, true)}${active === null ? overviewSide() : inspect(eventByID(active))}</div>`)
  );
}

const blankPanel = (label) =>
  `<div class="panel emptyHint">${icon('records', 22)}<h3>${label}</h3>选择左侧一行查看详情</div>`;

const dismissGuide = () => ico('dismissSetup', 'close', '关闭首次使用引导', 16, 'dismissSetup');
let setupProtocol = 'openai';
function setupConnection() {
  const available = legal();
  const preferred = models.find((m, i) => !m.info.historyOnly && available.some(a => canUseModel(a, i)));
  return {
    url: baseURL() + (setupProtocol === 'gemini' ? '/v1beta' : '/v1'),
    model: preferred ? 'pg-' + preferred[0] : '',
  };
}
function setupNext() {
  const card = content => `<section class="setup panel setupNext">${dismissGuide()}
    <div class="setupBody">${content}${data.length ? link('go:calls', '查看调用记录') : ''}</div></section>`;
  if (state.paused)
    return card(`<h2>上游调用已暂停</h2>${act('resume', '恢复调用', 'primary')}`);
  if (!legal().length)
    return card(`<h2>暂无可用账号</h2>${act('go:pool', '查看账号池', 'primary')}`);
  if (!running)
    return card(`<h2>账号已添加</h2><p>启动 API 服务后即可连接客户端。</p>${act('start', '启动服务', 'primary')}`);
  if (state.starting) return card('<h2>服务启动中</h2><p>正在读取账号等级和模型目录…</p>');
  const key = overviewKey(), { url, model } = setupConnection();
  const field = (name, value, action) => act(action,
    `<span>${name}</span><b class="mono">${esc(value).replace(/(\/v1(?:beta)?)$/, '<wbr>$1')}</b>${icon('copy', 16)}`, 'setupValue', '复制' + name);
  return card(`<h2>连接客户端</h2>
    ${seg('setupProtocol', [['openai', 'OpenAI'], ['gemini', 'Gemini']], setupProtocol)}
    <div class="setupValues">
      ${field('Base URL', url, 'setupCopy:url')}
      ${key ? field('API Key', state.keyMasks[key.id], 'copy:key') : link('openConfig:server', '设置 API Key')}
      ${model ? field('模型', model, 'setupCopy:model') : link('go:pool', '查看账号可用状态')}
    </div>
    ${!state.viaTunnel && !sharedPort(state.options) && state.remoteConsole ? '<p>此处为服务器本机地址。远程客户端请使用 API 对应的转发地址。</p>' : ''}
    ${act('go:models', '查看模型目录', 'soft')}`);
}

function setupPanel() {
  return `<section class="setup panel" id="dropZone">
 ${dismissGuide()}
 <svg class="welcome" viewBox="0 0 118 92" fill="none" aria-hidden="true">
 <g transform="rotate(-10 50 42)"><rect x="14" y="12" width="72" height="50" rx="12" fill="currentColor" opacity=".12"/>
 <rect x="14" y="12" width="72" height="50" rx="12" stroke="currentColor" opacity=".16"/></g>
 <g transform="rotate(6 60 48)">
 <rect x="25" y="24" width="74" height="51" rx="12" fill="var(--card)"/>
 <rect x="25" y="24" width="74" height="51" rx="12" fill="currentColor" fill-opacity=".06" stroke="currentColor" stroke-opacity=".6" stroke-width="1.5"/>
 <circle cx="45" cy="43" r="6" fill="currentColor" opacity=".77"/>
 <path d="M34 59c0-5.8 4.5-9 11-9s11 3.2 11 9v1H34Z" fill="currentColor" opacity=".77"/>
 <path d="M65 43h21m-21 10h13" stroke="currentColor" opacity=".42" stroke-width="4" stroke-linecap="round"/>
 </g>
 <circle cx="91" cy="68" r="14" fill="currentColor" stroke="var(--card)" stroke-width="3"/>
 <path d="M85.5 68h11M91 62.5v11" stroke="var(--card)" stroke-width="2.6" stroke-linecap="round"/>
 </svg>
 <h2>添加第一个账号</h2>
 <p>${state.canLogin ? '通过网页登录 Google AI Studio，或导入已有的 Cookie。' : phone() ? '选择文件或粘贴 Google AI Studio 的 Cookie。' : '拖入 Google AI Studio 的 Cookie 文件，支持一次导入多个账号。'}</p>
 <div class="row">${state.canLogin ? act('add', icon('users', 16) + '网页登录', 'primary') : ''}<button class="${state.canLogin ? 'soft' : 'primary'}" data-action="pickCookie" type="button">${icon('docs', 17)}选择文件</button>${act('pasteCookie', icon('copy', 16) + '粘贴 Cookie', 'soft')}</div>
 </section>${phone() ? `<div class="modelShortcut">${link('go:models', '模型目录')}</div>` : ''}`;
}

// HTTP Date has one-second precision. Ignore ordinary rounding and transit
// time. The native panel has no Date header and shares the gateway clock.
let replayClockOffset = 0;
function syncReplayClock(date) {
  const delta = Date.parse(date) - Date.now();
  replayClockOffset = Math.abs(delta) > 2000 ? Math.ceil(delta / 1000) * 1000 : 0;
}
function replayRemaining(until, now = Date.now() + replayClockOffset) {
  return elapsed(Math.max(0, Math.min(300, Math.ceil((until - now) / 1000)))).slice(3);
}
function replayClock(t) {
  return `<span data-replay-until="${t.until}">${replayRemaining(t.until)}</span>`;
}
function replayStatus() {
  const t = state?.replay;
  if (!['calls', 'captures', 'home'].includes(page)) return '';
  if (!t) return '<div data-replay-status hidden></div>';
  return '<div data-replay-status class="rpWaiting">' +
    act('replayPending', icon('replay', 16) + '待回放 ' + replayClock(t), 'rpGo', '查看待回放响应') +
    act('replayCancel:' + t.token, '取消回放', 'rpStop') + '</div>';
}
function replayMark(x, compact = false) {
  if (x.responseCut) return badge('已截断', 'rpMark');
  if (!canReplay(x)) return '';
  return replayMarkFor(x.id, x.responseSaved ? (compact ? '已保存' : '响应已保存') : '');
}
function replayMarkFor(id, saved) {
  const pending = state?.replay?.id === id;
  const label = pending ? '待回放' : saved;
  const attrs = label ? `class="pill ${pending ? 'pink' : 'ok'} rpMark"` : 'hidden';
  return `<span data-replay-mark="${esc(id)}" data-saved="${esc(saved)}" ${attrs}>${esc(label)}</span>`;
}
function replayReason(x) {
  if (x.replayUnavailable) return x.replayUnavailable;
  if (x.responseCut) return '响应已截断，无法回放';
  if (x.protocol === 'Responses' && x.clientFinish === 'failed') return '生成失败，无法回放';
  if (x.status !== 200 && !(x.status === 499 && x.responseSaved)) return '未保存完整响应，无法回放';
  return '';
}
function canReplay(x) {
  return x.keyVersion && x.capture && x.category !== 'control' && !x.replayOf && !replayReason(x);
}
function replayNote(x) {
  if (!x.keyVersion || !x.status || x.category === 'control' || x.replayOf || (!x.capture && !x.replayUnavailable)) return '';
  const reason = replayReason(x);
  return reason ? '<small class="captureNote">' + esc(reason) + '</small>' : '';
}
function replayAction(x, capture = false) {
  if (!x.status && state?.receiving?.includes(x.id))
    return act('replayStop:' + x.id, icon('close', 15) + '停止接收', 'soft rpStart');
  const id = capture ? x.id : x.capture;
  return id && canReplay(x) ? replayButton(id) : '';
}
function replayButton(id) {
  const t = state?.replay;
  const attrs = `data-replay-id="${esc(id)}"`;
  if (t?.id === id)
    return act('replayCancel:' + t.token, icon('close', 15) + '取消回放' + (phone() ? ' ' + replayClock(t) : ''), 'soft rpStart waiting', '', attrs);
  return act('replayOpen:' + id, icon('replay', 15) + '回放响应', 'soft rpStart', '', attrs + ' aria-haspopup="dialog"');
}
