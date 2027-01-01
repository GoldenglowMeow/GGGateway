'use strict';
let access = globalThis.ggPanel ? "native" :
  new URLSearchParams(location.hash.slice(1)).get('access') || sessionStorage.getItem('gg.token') || '';
history.replaceState(null, '', location.pathname);
let requestVersion = 0,
  refreshTimer,
  offline = false;
function run(promise) {
  Promise.resolve(promise).catch((error) => {
    if (access) toast(error.message || '操作失败');
  });
}
function login(message = '') {
  $('#shell').hidden = true;
  const box = $('#login');
  box.hidden = false;
  box.innerHTML =
    '<form class="panel loginCard">' +
    brand('loginMark') +
    '<h1>登录控制台</h1><label for="access">管理密码</label><input id="access" type="password" placeholder="输入管理密码" autocomplete="current-password" required>' +
    '<div role="alert">' +
    esc(message) +
    '</div><button class="primary" type="submit">登录</button></form>';
  box.querySelector('form').onsubmit = async (e) => {
    e.preventDefault();
    access = $('#access').value.trim();
    if (!access) return;
    box.querySelector('button').disabled = true;
    try {
      await refresh(true);
    } catch (err) {
      login(err.message);
    }
  };
}
function logout(message = '') {
  resetReleaseChecks();
  observeTable(null);
  cancelBrowserLogin();
  loginProbe = null;
  resetUpdates();
  listSerial++;
  detailSerial++;
  listTask?.abort();
  detailTask?.abort();
  access = '';
  composing = false;
  sessionStorage.removeItem('gg.token');
  finishSlide();
  for (const d of $$('dialog')) {
    d.close();
    d.innerHTML = '';
  }
  for (const el of $$('#root,#mobile,#rail,#popup')) el.replaceChildren();
  hidePopup();
  $('#notice')?.remove();
  showMail = false;
  state = saved = prefs = diagnostic = capDetail = callDetail = askAction = limitDraft = null;
  tunnelProbe = null;
  pendingFiles = [];
  data = [];
  accounts = [];
  models = [];
  usageByAccount.clear();
  usageByModel.clear();
  priorByModel.clear();
  priorModels.clear();
  historyResult = emptyResult();
  historyKey = historyKind = requestKey = detailKey = '';
  pageCache.clear();
  pendingFilters = null;
  tabMemory.clear();
  recordMemory.clear();
  page = 'home';
  active = null;
  detailOn = false;
  pane = modal = '';
  navStep = 0;
  resetFilters();
  batch = 'now';
  sources = [];
  pausedLogs = false;
  resetViewer();
  history.replaceState(null, '', location.pathname);
  login(message);
}
function adminAuthorization(password) {
  if (/^[\x20-\x7e]+$/.test(password)) return 'Bearer ' + password;
  const bytes = new TextEncoder().encode('gggateway:' + password);
  let binary = '';
  for (const byte of bytes) binary += String.fromCharCode(byte);
  return 'Basic ' + btoa(binary);
}
async function api(action, data = {}, signal) {
  const token = access;
  if (!token) throw Error('请先登录');
  const res = globalThis.ggPanel
    ? await ggPanel.request(action, data, signal)
    : await fetch('/admin/' + action, {
        method: 'POST',
        signal,
        headers: { Authorization: adminAuthorization(token), 'Content-Type': 'application/json' },
        cache: 'no-store',
        body: JSON.stringify(data),
      });
  if (access !== token) throw Error('会话已切换');
  if (action === 'state' || action === 'events' || action === 'replay')
    syncReplayClock(res.headers.get('Date'));
  if (res.status === 401) {
    // An older request may finish while a password change is being acknowledged.
    if (changingPassword && action !== 'password') throw Error('管理密码正在更新');
    logout('管理密码无效');
    throw Error('管理密码无效');
  }
  if (action === 'events') return res;
  if (res.ok && (action === 'exportCapture' || (action === 'records' && data.export === true))) {
    const blob = await res.blob();
    if (access !== token) throw Error('会话已切换');
    return blob;
  }
  const result = await res.json();
  if (!res.ok) {
    const error = Error(result.error || '请求失败');
    if (action === 'preferences' && res.status === 409 && result.restartRun)
      error.restartRun = result.restartRun;
    throw error;
  }
  return result;
}
function busyView() {
  const field = document.activeElement;
  const filter = ['calls', 'captures', 'logs'].includes(page) && field?.matches('select[data-select]');
  return !!(
    dragRow ||
    dragged ||
    activeSlide ||
    document.querySelector('dialog[open]') ||
    !$('#popup').hidden ||
    importing ||
    saving ||
    ['add', 'relogin', 'filters'].includes(pane) ||
    (!filter && field?.matches('input:not(#query),textarea,select')) ||
    window.getSelection()?.toString()
  );
}
async function refresh(force = false, resetDraft = false) {
  if (!access || changingPassword || (!force && (saving || document.hidden))) return;
  // Keep the live connection across explicit refreshes. Incoming frames
  // wait for the in-flight snapshot before merging by revision.
  clearTimeout(refreshTimer);
  snapshotRequest?.abort();
  const controller = snapshotRequest = new AbortController();
  const rev = ++requestVersion;
  try {
    const reply = await api('state', consoleCursor(), controller.signal);
    if (rev !== requestVersion) return;
    let v = reply.changes ? { ...state, ...reply.changes } : reply;
    if (!reply.changes) v.canLogin = await canUseDesktop(v.browserLogin);
    if (rev !== requestVersion) return;
    const first = !state;
    if (first) {
      $('#login').hidden = true;
      $('#login').replaceChildren();
      $('#shell').hidden = false;
      if (!globalThis.ggPanel) sessionStorage.setItem('gg.token', access);
    }
    if (first || force || state.launch !== v.launch) {
      if (!first && state.launch === v.launch && queuedState?.revision > v.revision)
        v = { ...v, ...queuedState };
      queuedState = null;
      pendingViews.clear();
      if (!first && state.launch !== v.launch) {
        $('#rpDialog').close();
        stopStream();
        pageCache.clear();
        historyKey = requestKey = detailKey = '';
        listTask?.abort();
        listSerial++;
      }
      useState(v);
      if (resetDraft) updateSettings(v, true);
      repaint();
      scheduleReleaseCheck();
      if (first) remember();
    } else if (!reply.changes || reply.changes.revision !== state.revision) {
      const patch = reply.changes || v;
      queuedState = queuedState?.revision > patch.revision ? { ...patch, ...queuedState } : patch;
      queueView();
    }
    offline = false;
  } catch (err) {
    if (rev !== requestVersion && err.name === 'AbortError') return;
    if (!state || force) throw err;
    if (!offline) toast('暂时无法连接控制台，正在重试');
    offline = true;
    pollUntil = Date.now() + 15000;
  } finally {
    if (snapshotRequest === controller) {
      snapshotRequest = null;
      if (queuedState || pendingViews.size) queueView();
      schedule();
    }
  }
}
function repaint() {
  if (!state) return;
  if (composing) return;
  const field = document.activeElement,
    focus = field?.id === 'query',
    cursor = focus ? [field.selectionStart, field.selectionEnd] : null;
  const key = field?.dataset.action;
  paint();
  if (focus && $('#query')) {
    const input = $('#query');
    input.focus({ preventScroll: true });
    input.setSelectionRange(...cursor);
  } else if (key) findAct(key)?.focus({ preventScroll: true });
}
// Explicit navigation and local edits can replace the view. Preserve each
// independent scroll position when the corresponding panel stays open.
function paneOffsets() {
  const saved = {};
  for (const el of $$('#root [data-scroll-pane]')) {
    const open = Array.from(el.querySelectorAll('details[open]'), (d) => d.className);
    if (el.scrollTop || open.length) saved[el.dataset.scrollPane] = { top: el.scrollTop, open };
  }
  return saved;
}
// A desktop page has one list. Its content box changes width whenever the
// native scrollbar appears or disappears, including after live updates.
const scrollGauge = $('#scrollGauge');
let observedTable = null;
const tableSize = new ResizeObserver(() => {
  if (!observedTable?.isConnected) return;
  const width = scrollGauge.offsetWidth - scrollGauge.clientWidth;
  const scrolling = observedTable.scrollHeight > observedTable.clientHeight;
  $('#root').style.setProperty('--table-inset', (scrolling ? 0 : width) + 'px');
});
function observeTable(table) {
  if (observedTable === table) return;
  tableSize.disconnect();
  observedTable = table;
  if (table) {
    tableSize.observe(scrollGauge);
    tableSize.observe(table);
  } else $('#root').style.removeProperty('--table-inset');
}
function restorePanes(saved) {
  observeTable(phone() ? null : $('#root .panel.table'));
  if (phone()) return;
  const setup = (selector, key) => {
    const el = $('#root ' + selector);
    if (!el) return;
    el.dataset.scrollPane = key;
    const prior = saved[key];
    if (!prior) return;
    for (const d of el.querySelectorAll('details')) if (prior.open.includes(d.className)) d.open = true;
    el.scrollTop = prior.top;
  };
  const item = page === 'pool' ? acct : ['models', 'quota'].includes(page) ? model : active;
  setup('.pageTools', 'tools:' + page);
  setup('.inspector', JSON.stringify([page, 'detail', item]));
  setup('.prefNav', 'prefNav');
  setup('.settingsStack', 'settings');
  setup('.setup', 'setup');
  setup('.table', JSON.stringify([
    page, 'list', page === 'logs' ? batch : pageNo, q, scope, scopeModel, scopeProtocol, scopeAccount, scopeApiKey,
    sortKey, sortDir, period, rangeStart, rangeEnd, quotaPeriod, unused, currentLog, sources,
  ]));
}
const sections = {
  home,
  pool,
  models: gallery,
  quota: gallery,
  calls: records,
  captures: capturesPage,
  logs,
  settings,
};
const snapshot = () => ({
  navStep,
  page,
  active,
  acct,
  model,
  currentLog,
  mode,
  which,
  q,
  scope,
  scopeAccount,
  scopeApiKey,
  scopeProtocol,
  scopeModel,
  period,
  quotaPeriod,
  unused,
  rangeStart,
  rangeEnd,
  sortKey,
  sortDir,
  pageNo,
  sortMode,
  selectedSettings,
  pane,
  detailOn,
  returnFocus,
  scroll: window.scrollY,
  panes: paneOffsets(),
});
const findAct = (k) =>
  Array.from(document.querySelectorAll('[data-action]')).find(
    (el) => el.dataset.action === k && el.getClientRects().length,
  );
const remember = () => history.replaceState(snapshot(), '');
const overviewSize = new ResizeObserver(([entry]) => {
  const grid = entry.target;
  if (!grid.isConnected) return;
  const aside = grid.querySelector('.aside');
  if (aside) fitOverview(aside, entry.contentRect.height);
});
function viewContent() {
  if (phone() && pane) return mobilePane();
  let body;
  if (phone() && page === 'home') body = mobileHome();
  else if (phone() && page === 'pool' && !sortMode) body = appPool();
  else if (phone() && page === 'models') body = appModels();
  else if (phone() && page === 'calls') body = mobileRecords();
  else body = sections[page]();
  return (phone() ? mobileHeading() : heading()) + body;
}
function paint() {
  if (!state) return;
  const offsets = paneOffsets();
  const revealLast = selectLast;
  if (sortMode && accounts.length < 2) sortMode = false;
  ensureHistory();
  hidePopup();
  document.body.classList.toggle('phone', phone());
  const secondary = phone() && (pane || page === 'models');
  $('#root').className = [
    secondary ? 'child' : '',
    pane && pane !== 'listing' ? 'paneOpen' : '',
    !phone() && !detailOn && page !== 'home' ? 'fullList' : '',
  ].join(' ');
  if (phone()) {
    $('#rail').innerHTML = '';
    $('#mobile').innerHTML = secondary ? '' : mobileTabs();
  } else {
    rail();
    $('#mobile').innerHTML = '';
  }
  const inner = viewContent();
  overviewSize.disconnect();
  $('#root').innerHTML = inner;
  const overview = page === 'home' && $('#root .homeGrid');
  if (overview) overviewSize.observe(overview);
  if (phone() && (pane === 'add' || pane === 'relogin')) updateLoginForm();
  loadDetail();
  stamp();
  if (page === 'settings') saveStatus();
  $('#root')
    .querySelectorAll('button[data-action^="row:"]')
    .forEach((el) => el.setAttribute('aria-selected', String(el.classList.contains('active'))));
  if (!phone() && ['calls', 'captures', 'models', 'quota', 'pool'].includes(page) && !detailOn) {
    const area = $('.mainGrid');
    area?.querySelector('.emptyHint')?.remove();
  }
  restorePanes(offsets);
  if (revealLast && !selectLast && !phone())
    $('.results .gridrow.active')?.scrollIntoView({ block: 'nearest' });
  observePrefs();
  document.title = (phone() && pane ? $('.mobileBack h2')?.textContent : pages[page]) + ' · GG Gateway';
}
// 只有导航层级变化时才移动整页。筛选、搜索和表单更新仍直接重绘。
const reducedMotion = matchMedia('(prefers-reduced-motion: reduce)');
let navStep = 0,
  activeSlide = null;
function finishSlide() {
  if (!activeSlide) return;
  const { layer, veil, moving, animations } = activeSlide;
  activeSlide = null;
  animations.forEach((a) => a.cancel());
  layer.remove();
  veil.remove();
  moving.classList.remove('movingSheet', 'movingPage');
  moving.style.removeProperty('clip-path');
  $('#stage').classList.remove('presenting');
}
function renderNavigation(y, direction) {
  const root = $('#root'),
    stage = $('#stage'),
    surface = $('#surface');
  const wasChild = root.classList.contains('child'),
    isChild = !!(pane || page === 'models');
  // 跨越底栏时纵向呈现或收起，已在面板内的导航横向进退。
  const horizontal = wasChild && isChild;
  const forward = horizontal ? direction > 0 : isChild;
  const animate =
    direction &&
    (wasChild || isChild) &&
    phone() &&
    document.body.classList.contains('phone') &&
    !reducedMotion.matches &&
    typeof surface.animate === 'function' &&
    !document.hidden;
  if (!animate) {
    if (direction) finishSlide();
    paint();
    window.scrollTo(0, y);
    return;
  }
  // 在上一段动效结束前返回时，从当前可见高度反向移动。
  let start = forward ? 1 : 0;
  if (
    activeSlide &&
    activeSlide.horizontal === horizontal &&
    activeSlide.from === navStep &&
    activeSlide.forward !== forward
  ) {
    const progress = activeSlide.animations[0].effect.getComputedTiming().progress ?? 0;
    start = activeSlide.start + (start - activeSlide.start) * progress;
  }
  finishSlide();
  const end = forward ? 0 : 1,
    distance = Math.abs(end - start);
  if (distance < 0.01) {
    paint();
    window.scrollTo(0, y);
    return;
  }
  const previousY = window.scrollY;
  const layer = document.createElement('div'),
    scrollBox = document.createElement('div'),
    veil = document.createElement('div');
  layer.className = 'screenLeaving';
  scrollBox.className = 'previousScroll';
  veil.className = 'screenVeil';
  layer.inert = true;
  layer.setAttribute('aria-hidden', 'true');
  // fixed + inset: 0 已包含根滚动条预留的两侧间距，不能再加上视口坐标。
  const newRoot = document.createElement('main');
  root.replaceWith(newRoot);
  newRoot.id = 'root';
  root.removeAttribute('id');
  // 移动旧节点，保留表单内容和滚动位置。离场页退出事件与焦点查询。
  root.querySelectorAll('[id]:not(svg *)').forEach((el) => el.removeAttribute('id'));
  scrollBox.append(root);
  layer.append(scrollBox);
  const rail = $('#mobile').firstElementChild;
  if (rail) layer.append(rail);
  layer.querySelectorAll('[data-action]').forEach((el) => el.removeAttribute('data-action'));
  paint();
  window.scrollTo(0, y);
  document.body.append(layer, veil);
  scrollBox.scrollTop = previousY;
  const moving = forward ? surface : layer;
  if (forward) {
    stage.classList.add('presenting');
    if (!horizontal && window.scrollY > 0) moving.style.clipPath = 'inset(' + window.scrollY + 'px 0 0 0)';
  }
  moving.classList.add(horizontal ? 'movingPage' : 'movingSheet');
  const height = Math.max(window.innerHeight, document.documentElement.clientHeight) + 24;
  const translate = (v) =>
    horizontal ? 'translate3d(' + v * 100 + '%,0,0)' : 'translate3d(0,' + v * height + 'px,0)';
  const timing = horizontal
    ? { duration: 340, easing: 'cubic-bezier(.28,.76,.22,1)' }
    : forward
      ? { duration: 380, easing: 'cubic-bezier(.22,.82,.22,1)' }
      : { duration: 300, easing: 'cubic-bezier(.32,.02,.38,1)' };
  timing.duration *= Math.sqrt(distance);
  timing.fill = 'both';
  const slide = moving.animate({ transform: [translate(start), translate(end)] }, timing);
  const dim = horizontal ? 0.09 : 0.13;
  const shade = veil.animate({ opacity: [dim * (1 - start), dim * (1 - end)] }, timing);
  const animations = [slide, shade];
  if (horizontal) {
    const beneath = forward ? layer : surface;
    const offset = (v) => translate((v - 1) * 0.22);
    animations.push(beneath.animate({ transform: [offset(start), offset(end)] }, timing));
  }
  const state = { layer, veil, moving, animations, start, forward, horizontal, from: navStep - direction };
  activeSlide = state;
  slide.onfinish = slide.oncancel = () => {
    if (activeSlide === state) finishSlide();
  };
}
reducedMotion.addEventListener('change', finishSlide);
window.addEventListener('pagehide', finishSlide);
window.addEventListener('resize', () => {
  if (!phone() || innerWidth !== lastWidth) finishSlide();
});
document.addEventListener('visibilitychange', () => {
  if (document.hidden) finishSlide();
});
function push(fn) {
  remember();
  fn();
  navStep++;
  history.pushState({ ...snapshot(), scroll: 0, panes: {} }, '');
  renderNavigation(0, 1);
}
function restore(st, direction = 0) {
  cancelBrowserLogin();
  $('#rpDialog').close();
  if ($('#retryEditor').open) $('#retryEditor').close();
  if ($('#limitEditor').open) closeLimitEditor();
  if ($('#keyEditor').open) $('#keyEditor').close();
  if (!st || !state) return;
  closeViewer();
  if ($('#dlg').open) $('#dlg').close();
  $('#dlg').classList.remove('accountMenu');
  modal = '';
  const focus = returnFocus;
  ({
    page,
    active,
    acct,
    model,
    currentLog,
    mode,
    which,
    q,
    scope,
    scopeAccount,
    scopeApiKey = 'all',
    scopeProtocol,
    scopeModel,
    period,
    quotaPeriod,
    unused,
    rangeStart,
    rangeEnd,
    sortKey,
    sortDir,
    pageNo,
    sortMode,
    selectedSettings,
    pane,
    detailOn,
    returnFocus,
  } = st);
  if (pane === 'account' && !accounts.includes(account(acct))) pane = '';
  if (page === 'home' && !data.length) {
    active = null;
    detailOn = false;
  }
  renderNavigation(st.scroll || 0, direction);
  if (st.panes) restorePanes(st.panes);
  if (focus) findAct(focus)?.focus({ preventScroll: true });
}
history.scrollRestoration = 'manual';
let pendingFilters = null;
window.addEventListener('popstate', (e) => {
  const next = e.state?.navStep ?? navStep,
    dir = Math.sign(next - navStep);
  navStep = next;
  // Apply the sheet's choices before restoring the list, so the outgoing
  // animation never starts a query or paints a page for the old filters.
  const filters = pane === 'filters' && e.state?.page === 'calls' && pendingFilters;
  pendingFilters = null;
  const destination = filters ? { ...e.state, ...filters } : e.state;
  if (filters) history.replaceState(destination, '');
  restore(destination, dir);
  if (state && e.state?.menuAccount && phone()) accountActions(e.state.menuAccount, true);
});
const resetFilters = () => {
  selectLast = false;
  q = '';
  scope = page === 'captures' ? 'chat' : 'all';
  scopeAccount = scopeModel = scopeApiKey = scopeProtocol = currentLog = 'all';
  quotaPeriod = 'day';
  unused = false;
  pageNo = 0;
  period = 'day';
  sortKey = '';
  sortDir = -1;
  rangeStart = rangeEnd = '';
};
function go(dest, after = () => {}, replace = false) {
  const linked = phone() && !replace && (pane || page === 'models') && ['calls', 'quota'].includes(dest);
  const change = () => {
    page = dest;
    resetFilters();
    sortMode = false;
    pane = '';
    returnFocus = '';
    model = 0;
    searchForModel = '';
    active = null;
    mode = dest === 'captures' ? 'raw' : 'summary';
    which = 'response';
    detailOn = dest !== 'home';
    after();
    if (linked && !pane) pane = 'listing';
  };
  if (replace) {
    change();
    paint();
    window.scrollTo(0, 0);
    remember();
  } else push(change);
}
function enterPane(kind, change = () => {}, actName = '') {
  const f = () => {
    pane = kind;
    detailOn = true;
    returnFocus = actName || kind;
    change();
  };
  if (phone()) push(f);
  else {
    f();
    paint();
  }
}
function toast(msg) {
  const el = $('#notice') || document.createElement('div');
  el.id = 'notice';
  el.setAttribute('role', 'status');
  const parent = document.querySelector('dialog[open]') || document.body;
  if (el.parentElement !== parent) parent.appendChild(el);
  el.hidden = false;
  el.textContent = msg;
  clearTimeout(toastId);
  toastId = setTimeout(() => (el.hidden = true), 1800);
}
function theme(dark) {
  uiPreference('gg.appearance', appearance);
  document.documentElement.classList.toggle('dark', dark);
  const color = getComputedStyle(document.documentElement).getPropertyValue('--canvas').trim();
  $('meta[name=theme-color]').setAttribute('content', color);
  globalThis.ggPanel?.theme(dark, color, appearance);
  paint();
}
async function copy(value, message = '已复制') {
  if (value == null || value === '') return toast('暂无可复制的内容');
  let ok = false;
  try {
    await navigator.clipboard.writeText(value);
    ok = true;
  } catch {
    const area = document.createElement('textarea');
    area.value = value;
    const focus = document.activeElement;
    area.className = 'clipboardFallback';
    area.readOnly = true;
    (document.querySelector('dialog[open]') || document.body).appendChild(area);
    try {
      area.select();
      ok = document.execCommand('copy');
    } finally {
      area.remove();
      focus?.focus({ preventScroll: true });
    }
  }
  toast(ok ? message : '浏览器未允许访问剪贴板');
}

function flip(id, delta) {
  const i = accounts.indexOf(account(id)),
    j = i + delta;
  if (i < 0 || j < 0 || j >= accounts.length || !delta) return;
  run(accountEdit('move', id, { to: j }));
}
async function serviceAction(action) {
  if (action === 'stop') {
    $('#dlg').close();
    modal = '';
  }
  try {
    await api(action);
  } finally {
    await refresh(true);
  }
}
function apply(k) {
  if (k === 'stop') return serviceAction('stop');
  if (k === 'filters') {
    if (pendingFilters) return;
    const choose = (field) => readCallChoices($(`#root [data-choice-group="${field}"]`));
    pendingFilters = {
      scopeAccount: choose('account'),
      scopeApiKey: choose('apiKey'),
      scopeModel: choose('model'),
      scopeProtocol: choose('protocol'),
      period: $('#root [data-select="f-time"]').value,
      rangeStart: $('#rangeStart')?.value || '',
      rangeEnd: $('#rangeEnd')?.value || '',
      pageNo: 0,
      active: null,
      scroll: 0,
    };
    history.back();
  } else return browserMethod() ? startBrowserLogin(k) : importAccounts(k);
}
let afterPop = null;
window.addEventListener('popstate', () => {
  if (afterPop) {
    const fn = afterPop;
    afterPop = null;
    fn();
  }
});
function step(dir) {
  if (staleRecordRows()) return;
  const rows =
    page === 'home'
      ? data.slice(0, $$('#root .callTable button.gridrow').length)
      : page === 'captures'
        ? captureRows()
        : rowsFor();
  const ix = rows.findIndex((x) => x.id === active);
  const x = rows[ix + dir];
  if (!x) {
    if (page === 'home') return;
    const next = pageNo + dir;
    if (next < 0 || next * 12 >= historyResult.stats.total) return;
    pageNo = next;
    active = null;
    selectLast = dir < 0;
    paint();
    return;
  }
  active = x.id;
  resetViewer();
  returnFocus = 'row:' + x.id;
  paint();
  const row = findAct(returnFocus);
  row?.focus({ preventScroll: true });
  row?.scrollIntoView({ block: 'nearest' });
}
function collapse() {
  if (phone()) {
    history.back();
    return;
  }
  const cmd =
    returnFocus ||
    (['calls', 'captures'].includes(page)
      ? 'row:' + active
      : page === 'pool'
        ? 'pick:' + acct
        : 'model:' + model);
  active = null;
  detailOn = false;
  pane = '';
  returnFocus = '';
  paint();
  findAct(cmd)?.focus({ preventScroll: true });
}
let selectedCaptureAt = 0;
function dispatch(key) {
  run(handle(key));
}
async function handle(key) {
  if (!state) return;
  const [op, v] = key.split(':');
  if (op.startsWith('replay')) return replayCommand(op, v);
  switch (op) {
    case 'go':
      if ((v === page || (!phone() && v === 'calls' && page === 'captures')) && !pane) {
        for (const el of $$('#root [data-scroll-pane]')) el.scrollTop = 0;
        window.scrollTo(0, 0);
        return;
      }
      return go(v);
    case 'tab':
      return switchRecord(v);
    case 'back':
      return history.back();
    case 'start':
    case 'resume':
      return serviceAction(op);
    case 'stop':
      return state.starting ? serviceAction('stop') : showModal('stop');
    case 'theme':
      return appearanceMenu();
    case 'overviewKeys':
      return overviewKeyMenu();
    case 'dismissSetup':
      await api('dismiss-setup');
      return refresh(true);
    case 'setupProtocol':
      setupProtocol = v;
      return patchElement($('#root .setupNext'), setupNext());
    case 'setupCopy':
      return copy(setupConnection()[v]);
    case 'checkRenderer': {
      const { browser } = await api('state');
      state.browser = browser;
      repaint();
      return toast(browser ? '签名浏览器已就绪' : '签名浏览器仍未就绪');
    }
    case 'chooseKey':
      selectOverviewKey(decodeURIComponent(v));
      hidePopup(true);
      if ($('#root .setupNext')) patchElement($('#root .setupNext'), setupNext());
      return patchElement($('#root .keyPick'), overviewKeyRow(phone()));
    case 'appearance': {
      const fromRail = popAction === 'theme' && !$('#popup').hidden;
      appearance = v;
      theme(v === 'system' ? systemTheme.matches : v === 'dark');
      if (fromRail) findAct('theme')?.focus({ preventScroll: true });
      return;
    }
    case 'loginAs':
      acct = v;
      return showModal('relogin');
    case 'refresh':
      return accountEdit('refresh', v);
    case 'clearModels':
    case 'clearCooldowns':
      return accountEdit(op, v);
    case 'loginMethod':
      return changeLoginMethod(v);
    case 'pasteCookie':
      return showModal('add', 'cookie');
    case 'pickCookie':
      showModal('add', 'cookie');
      $('#cookieFile').click();
      return;
    case 'openConfig':
      go('settings');
      return settingsAction('config', v);
    case 'file':
      return $('#cookieFile').click();
    case 'paste': {
      const field = $('#cookie');
      try {
        field.value = await navigator.clipboard.readText();
        field.dispatchEvent(new Event('input', { bubbles: true }));
      } catch {
        field.focus();
        toast('请在输入框中粘贴 Cookie');
      }
      return;
    }
    case 'retryRecords':
      invalidateHistory(page);
      break;
    case 'logout': {
      if (!hasPendingEdits()) return logout();
      const message = '尚未保存的设置会被丢弃。';
      return ask('退出控制台？', message, '退出', () => logout(), true);
    }
    case 'quotaPeriod':
      quotaPeriod = v;
      break;
    case 'unused':
      unused = !unused;
      break;
    case 'capReset':
    case 'capExport':
    case 'capImport':
      return settingsAction(op, v);
    case 'limit':
    case 'limitMode':
    case 'limitSave':
    case 'limitDefault':
    case 'limitCancel':
      return handleLimit(op, v);
    case 'copyOne':
      return copy('pg-' + models[Number(v)][0]);
    case 'add':
    case 'filters':
    case 'relogin':
      return showModal(op);
    case 'menu':
      return accountActions(v);
    case 'extra':
      hidePopup();
      return accountAction(v, selectedAccountForAction);
    case 'refuse':
    case 'accept':
      return answer(op === 'accept');
    case 'move':
      return;
    case 'mailCopy':
      return copy(mailOf(account(v)));
    case 'menuAction':
      return menuAction(v);
    case 'dismiss':
      if (importing) return;
      cancelBrowserLogin();
      if (modal === 'accountMenu') return hideMenu();
      $('#dlg').close();
      modal = '';
      return;
    case 'apply':
      return apply(v);
    case 'callFilter':
      return showCallFilter(v);
    case 'closeChoices':
      return hidePopup(true);
    case 'resetFilters':
      $('#root [data-select="f-time"]').selectedIndex = 0;
      for (const group of $$('#root .choiceGroup')) {
        toggleCallChoice(group);
        const search = group.querySelector('input');
        if (search) {
          search.value = '';
          searchCallChoices(search);
        }
      }
      $('#dateSlot').innerHTML = '';
      return;
    case 'attention':
      return go('pool', () => {
        scope = 'warn';
        acct = issue()[0]?.id || acct;
      });
    case 'route': {
      const sticky = v === 'sticky';
      if (sticky === state.options.sticky) return;
      if (dirty() && saved.version !== state.settingsVersion) return toast('设置已变更，请先检查设置草稿');
      await api('preferences', { version: state.settingsVersion, options: { sticky } });
      await refresh(true);
      if (dirty() && state.options.sticky === sticky) {
        prefs.sticky = saved.sticky = sticky;
        prefs.version = saved.version = state.settingsVersion;
      }
      return;
    }
    case 'mail':
      showMail = !showMail;
      break;
    case 'sort':
      resetFilters();
      sortMode = !sortMode;
      break;
    case 'account':
      if (phone()) return enterPane('account', () => (acct = v), key);
      return go('pool', () => {
        acct = v;
        detailOn = true;
        if (phone()) pane = 'account';
      });
    case 'pick':
      return enterPane('account', () => (acct = v), key);
    case 'recover':
      return ask('已完成账号验证？', '请确认已在 Google 完成验证，再恢复使用该账号。', '恢复使用', () =>
        accountEdit('clear', v),
      );
    case 'enable':
      return accountEdit('toggle', v);
    case 'viewQuota':
      return go('quota', () => {
        scopeAccount = v;
      });
    case 'quotaFor': {
      const m = v.split('-')[0],
        id = v.slice(m.length + 1);
      return go('quota', () => {
        model = Number(m);
        scopeAccount = id;
        if (phone()) pane = 'model';
      });
    }
    case 'up':
    case 'down':
      return flip(v, op === 'up' ? -1 : 1);
    case 'quotaCalls':
      return openModelRecords(model, v);
    case 'byModel':
      return openModelRecords(+v);
    case 'byAccount':
      return go('calls', () => {
        scopeAccount = v;
      });
    case 'row': {
      if (staleRecordRows()) return;
      if (
        page === 'captures' &&
        !phone() &&
        active === v &&
        detailOn &&
        Date.now() - selectedCaptureAt < 480
      ) {
        selectedCaptureAt = 0;
        return showViewer(key);
      }
      selectedCaptureAt = Date.now();
      resetViewer();
      const reopening = !phone() && !detailOn && page !== 'home';
      enterPane(
        'request',
        () => {
          active = v;
          mode = page === 'captures' ? 'raw' : 'summary';
          which = 'response';
        },
        key,
      );
      // Reopening the inspector narrows the table and can wrap previous rows.
      if (reopening) findAct(key)?.scrollIntoView({ block: 'nearest' });
      return;
    }
    case 'modelSearch': {
      const current = models[model]?.[0];
      if (!current || page !== 'models') return;
      searchForModel = searchForModel === current ? '' : current;
      return updateView(new Set(['models']));
    }
    case 'model':
      searchForModel = '';
      return enterPane('model', () => (model = Number(v)), key);
    case 'crossModel':
      return openRelatedModel(decodeURIComponent(v));
    case 'prevItem':
    case 'nextItem':
      return step(op === 'prevItem' ? -1 : 1);
    case 'close':
      return collapse();
    case 'detail':
      return showViewer(key);
    case 'reverseCalls':
      sortKey ||= 'time';
      sortDir = -sortDir;
      pageNo = 0;
      active = null;
      break;
    case 'order':
      sortDir = sortKey === v ? -sortDir : v === 'name' || v === 'user' ? 1 : -1;
      sortKey = v;
      pageNo = 0;
      active = null;
      break;
    case 'body':
      which = v;
      break;
    case 'closeViewer':
      return closeViewer();
    case 'viewSide':
    case 'viewKind':
    case 'format':
    case 'hit':
    case 'copySide':
    case 'copyFragment':
    case 'fold':
    case 'moreFragments':
    case 'loadFullPart':
    case 'toggleBase64':
    case 'copyMedia':
    case 'zoomMedia':
    case 'closeMediaLightbox':
    case 'exportPart':
    case 'exportBody':
      return viewerAction(op, v);
    case 'corresponding': {
      const id = captureRecord()?.capture;
      if (!id) return toast('未关联调用记录');
      closeViewer();
      if (phone())
        return enterPane(
          'request',
          () => {
            page = 'calls';
            active = id;
            mode = 'summary';
          },
          key,
        );
      recordMemory.set(page, snapshot());
      return go('calls', () => {
        q = id;
        period = 'all';
        active = id;
        returnFocus = 'row:' + id;
      });
    }
    case 'prev':
      pageNo--;
      active = null;
      break;
    case 'next':
      pageNo++;
      active = null;
      break;
    case 'moreRows':
      if (loadingRecords || !historyResult.before) return;
      pageNo++;
      ensureHistory();
      remember();
      return;
    case 'clear':
      q = '';
      pageNo = 0;
      paint();
      $('#query')?.focus();
      return;
    case 'category':
    case 'scope':
      if (page === 'calls' || page === 'captures') return selectRecordSegment(op, v);
      scope = v;
      pageNo = 0;
      active = null;
      break;
    case 'level':
      return selectRecordSegment(op, v);
    case 'erase':
      return clearRecords(v);
    case 'export':
      return exportRecords(v);
    case 'logSources':
      return logSources();
    case 'filterLog':
      sources = v === 'all' ? [] : sources.includes(v) ? sources.filter((t) => t !== v) : [...sources, v];
      hidePopup();
      changeRecordFilter();
      logSources();
      return;
    case 'pauseLogs':
      if (batch !== 'now') return;
      pausedLogs = !pausedLogs;
      break;
    case 'reset':
      resetFilters();
      active = null;
      break;
    case 'retryRules':
    case 'retryCancel':
    case 'retryApply':
    case 'retryRuleReset':
    case 'retryReset':
      return retryAction(op);
    case 'config':
    case 'retryWeb':
    case 'copyWebAddress':
    case 'changePassword':
    case 'cancelLanName':
    case 'editLanName':
    case 'resetLanName':
    case 'editTunnel':
    case 'removeTunnel':
    case 'tunnelCount':
    case 'tunnelProtocol':
    case 'probeTunnel':
    case 'retryTunnel':
    case 'setting':
    case 'quotaTier':
    case 'diagnose':
    case 'checkRelease':
    case 'skipRelease':
    case 'copyKey':
    case 'newKey':
    case 'editKey':
    case 'delKey':
    case 'savePrefs':
    case 'undoPrefs':
      return settingsAction(op, v);
    case 'publicURL': {
      const host = decodeURIComponent(v);
      if (tunnelHosts().includes(host)) return copy('https://' + host, '已复制公网地址');
      return toast('公网地址已变更，请刷新后重试');
    }
    case 'openTunnel':
      go('settings', () => {
        selectedSettings = 'server';
        if (phone()) pane = 'config';
      });
      $('#root .tunnelSettings')?.closest('.settingGroup')?.scrollIntoView({block:'start'});
      return;
    case 'copyLog': {
      const x = historyResult.items.find(item => item.id === v);
      if (!x) return;
      return copy(when(x.time) + ' [' + x.protocol + '] [' + x.source + '] ' + x.message);
    }
    case 'lanChoice':
      lanChoice = v === 'ip' ? 'ip' : 'name';
      uiPreference('gg.lanAddress', lanChoice);
      return updateView(new Set(['mdnsState']));
    case 'copy': {
      if (v === 'mdns') {
        const url = mdnsURL();
        return url ? copy(url, '已复制局域网域名地址') : toast(mdnsHint());
      }
      if (v === 'diagnosis') return copy(eventByID(active)?.diagnosis);
      if (v === 'key') {
        const k = overviewKey();
        return copyApiKey(k, k && hasOtherOverviewKey() ? '已复制「' + k.name + '」的 API Key' : undefined);
      }
      if (v === 'url') return copy(baseURL(), '已复制 Base URL');
      if (v === 'lan') return copy(state.lanIP ? lanURL() : '', '已复制局域网地址');
      if (v === 'logs') return exportRecords('logs', true);
      if (v === 'json') return selectedCapture() ? copy(captureBody(selectedCapture())) : toast('正在读取…');
      const m = detailModelID(models[model]?.[0]);
      const values = {
        model: m,
        models: state.models.map(x => 'pg-' + x.name).join('\n'),
        id: originalRequestID(),
      };
      return copy(v.startsWith('level-') ? m + '-' + v.slice(6) : values[v]);
    }
    default:
      return;
  }
  paint();
  if (op === 'prev' || op === 'next') window.scrollTo(0, 0);
  if (!phone()) findAct(key)?.focus({ preventScroll: true });
}
const recordMemory = new Map();
function switchRecord(id) {
  if (page === id) return;
  recordMemory.set(page, snapshot());
  const cached = recordMemory.get(id);
  if (!cached) return go(id, () => {}, true);
  restore({ ...cached, pane: '', returnFocus: '' });
  remember();
}
const tabMemory = new Map();
function mobileSwitch(id) {
  if (tab() === id) {
    window.scrollTo(0, 0);
    return;
  }
  tabMemory.set(tab(), snapshot());
  const cached = tabMemory.get(id);
  if (!cached) {
    go(id);
    return;
  }
  remember();
  history.pushState({ ...cached, navStep: ++navStep }, '');
  restore(cached);
}

function accountActions(id, fromHistory = false) {
  const a = account(id),
    d = $('#dlg');
  if (!a) return;
  if (!phone()) return accountPopup(a);
  const item = (cmd, title, i) => act('menuAction:' + cmd, icon(i, 18) + title, 'menuItem');
  if (!fromHistory) {
    remember();
    history.pushState({ ...snapshot(), menuAccount: id }, '');
  }
  modal = 'accountMenu';
  d.classList.add('accountMenu');
  d.setAttribute('aria-label', a.n + ' 操作');
  d.dataset.acct = a.id;
  d.innerHTML = `<div class="menuCard"><h3>${esc(a.n)}</h3>
 ${item('detail', '账号详情', 'users')}
 ${item('calls', '本周期调用', 'records')}
 ${item('quota', '模型额度', 'chart')}
 ${item('import', state.canLogin ? '重新登录' : '重新导入 Cookie', 'docs')}
 ${item('rename', '重命名', 'edit')}
 ${a === accounts[0] ? '' : item('first', '移到首位', 'up')}
 ${item('remove', '删除账号', 'trash')}
 ${item('enable', a.enabled ? '停用账号' : '启用账号', 'power')}</div>${act('dismiss', '取消', 'menuCancel')}`;
  d.showModal();
}
function hideMenu(next) {
  modal = '';
  const d = $('#dlg');
  if (d.open) d.close();
  d.classList.remove('accountMenu');
  afterPop = next || null;
  history.back();
}
function menuAction(cmd) {
  const id = $('#dlg').dataset.acct;
  hideMenu(() => {
    if (['first', 'rename', 'remove'].includes(cmd)) return run(accountAction(cmd, id));
    if (cmd === 'detail') enterPane('account', () => (acct = id), 'pick:' + id);
    if (cmd === 'calls') go('calls', () => (scopeAccount = id));
    if (cmd === 'quota') go('quota', () => (scopeAccount = id));
    if (cmd === 'import') {
      acct = id;
      showModal('relogin');
    }
    if (cmd === 'enable') dispatch('enable:' + id);
  });
}
$('#dlg').addEventListener('cancel', (e) => {
  if (importing) {
    e.preventDefault();
    return;
  }
  cancelBrowserLogin();
  if (modal === 'accountMenu') {
    e.preventDefault();
    hideMenu();
  }
});
let hold = 0,
  held = false,
  point;
function fromEmail(el) {
  const b = el.closest('[data-email]');
  return b && account(b.dataset.email);
}
function resetHold() {
  clearTimeout(hold);
  hold = 0;
}
document.addEventListener('pointerdown', (e) => {
  held = false;
  resetHold();
  const a = fromEmail(e.target);
  if (!a?.email || e.pointerType === 'mouse') return;
  point = { x: e.clientX, y: e.clientY };
  hold = setTimeout(() => {
    held = true;
    hold = 0;
    copy(mailOf(a));
  }, 510);
});
document.addEventListener('pointermove', (e) => {
  if (hold && Math.hypot(e.clientX - point.x, e.clientY - point.y) > 8) resetHold();
});
document.addEventListener('pointerup', resetHold);
document.addEventListener('pointercancel', resetHold);
document.addEventListener('contextmenu', (e) => {
  const a = fromEmail(e.target);
  if (!a) return;
  e.preventDefault();
  if (!held) {
    held = true;
    resetHold();
    copy(mailOf(a));
  }
});
document.addEventListener(
  'click',
  (e) => {
    if (held && fromEmail(e.target)) {
      e.stopImmediatePropagation();
      held = false;
    }
  },
  true,
);

document.addEventListener('click', (e) => {
  const row = e.target.closest('[data-choice-value],[data-more-choices]');
  if (row) {
    const group = row.closest('.choiceGroup');
    if (row.hasAttribute('data-more-choices')) {
      const first = group.querySelector('[data-extra][hidden]');
      for (const extra of group.querySelectorAll('[data-extra]')) {
        extra.hidden = false;
        extra.removeAttribute('data-extra');
      }
      row.remove();
      first?.focus({ preventScroll: true });
    } else toggleCallChoice(group, row);
    return;
  }
  const info = e.target.closest('.retryInfo');
  if (info) return toggleRetryInfo(info);
  const target = e.target.closest('[data-action]');
  if (target && !target.disabled) {
    const cmd = target.dataset.action;
    if (phone() && target.classList.contains('mobileTab')) return mobileSwitch(cmd.split(':')[1]);
    if (cmd === 'add' && page === 'pool' && sortMode) sortMode = false;
    dispatch(cmd);
  }
});
let composing = false;
document.addEventListener('compositionstart', (e) => {
  if (e.target.id === 'query') composing = true;
});
document.addEventListener('compositionend', (e) => {
  composing = false;
  if (e.target.id === 'query') search(e.target);
});
document.addEventListener('input', (e) => {
  if (e.target.hasAttribute('data-choice-search')) return searchCallChoices(e.target);
  if (e.target.id === 'query' && !e.isComposing && !composing) search(e.target);
});
function search(target) {
  if (q === target.value || !state) return;
  q = target.value;
  // Keep the search node mounted through typing and IME composition.
  if (['calls', 'logs', 'captures'].includes(page)) return changeRecordFilter({ typing: true });
  pageNo = 0;
  active = null;
  updateView(new Set(['search']));
  const list = $('#root .table');
  if (list) list.scrollTop = 0;
}
// Native selects already display the new option. Keep the list and the
// focused control mounted until their replacement data is available.
function changeRecordFilter(options) {
  pageNo = 0;
  active = null;
  selectLast = false;
  const list = $('#root .table');
  if (list) list.scrollTop = 0;
  ensureHistory(options);
  if (loadingRecords) loadDetail();
  else updateView(new Set(['history']));
}
function selectRecordSegment(op, value) {
  if ((op === 'level' ? currentLog : scope) === value) return;
  if (op === 'level') currentLog = value;
  else scope = value;
  for (const button of $$(`#root [data-action^="${op}:"]`)) {
    const selected = button.dataset.action === op + ':' + value;
    button.classList.toggle('active', selected);
    button.setAttribute('aria-pressed', String(selected));
  }
  changeRecordFilter();
}
document.addEventListener('change', (e) => {
  const t = e.target;
  if (t.dataset.pref) {
    if (t.type === 'number') finishNumberEdit(t);
    return;
  }
  if (t.id === 'rangeStart' || t.id === 'rangeEnd') {
    const a = $('#rangeStart'),
      z = $('#rangeEnd');
    if (a.value > z.value && z.value) {
      if (t === a) z.value = a.value;
      else a.value = z.value;
    }
    if (pane !== 'filters') {
      rangeStart = a.value;
      rangeEnd = z.value;
      changeRecordFilter();
    }
    return;
  }
  const kind = t.dataset.select;
  if (kind?.startsWith('retry')) return changeRetryChoice(t, kind);
  if (kind === 'appearance') return dispatch('appearance:' + t.value);
  if (kind === 'preHeaderHeartbeat') {
    prefs.preHeaderHeartbeat = t.value;
    return paint();
  }
  if (kind === 'tunnelScope') {
    prefs.tunnelConsole = t.value === 'console';
    return paint();
  }
  if (kind === 'f-time') {
    $('#dateSlot').innerHTML = t.value === 'custom' ? pickDates() : '';
    return;
  }
  if (!kind || kind.startsWith('f-')) return;
  if (kind === 'batch') {
    batch = t.value;
    pausedLogs = false;
    sources = [];
    // Keep the pause button in sync while the selected batch is loading.
    syncLogControls($('#root'));
    return changeRecordFilter();
  }
  if (kind === 'quotaPeriod') {
    quotaPeriod = t.value;
    model = 0;
    paint();
    return;
  }
  if (kind === 'retention') {
    const cfg = prefs.captures;
    if (t.value === 'hours') cfg.hours = cfg.days * 24;
    else {
      cfg.days = Math.max(1, Math.ceil(cfg.hours / 24));
      delete cfg.hours;
    }
    return paint();
  }
  if (kind === 'round') {
    viewSides.round = Number(t.value);
    refreshViewer('round');
    return;
  }
  const toggleDates = kind === 'time' && (period === 'custom') !== (t.value === 'custom');
  if (kind === 'callSort') sortKey = t.value;
  if (kind === 'time') period = t.value;
  if (kind === 'scope') scope = t.value;
  if (kind === 'protocol') scopeProtocol = t.value;
  if (kind === 'account') scopeAccount = t.value;
  if (!toggleDates && ['calls', 'captures', 'logs'].includes(page)) return changeRecordFilter();
  pageNo = 0;
  active = null;
  paint();
});
document.addEventListener('keydown', (e) => {
  if (e.key === 'Escape' && hideRetryInfo()) {
    e.preventDefault();
    return;
  }
  if ($('#rpDialog').open || $('#retryEditor').open || $('#keyEditor').open || $('#passwordEditor').open) return;
  if ($('#limitEditor').open) {
    if (e.key === 'Enter' && e.target.matches('[data-limit]') && !e.isComposing)
      $('#limitEditor [data-action="limitSave"]').click();
    return;
  }
  if (e.key === 'Escape' && document.querySelector('.mediaLightbox')) {
    e.preventDefault();
    closeMediaLightbox();
    return;
  }
  if (!$('#popup').hidden && e.key === 'Escape') {
    hidePopup(true);
    return;
  }
  if (e.target.closest('#popup .choiceGroup')) {
    if (e.key === 'Tab') {
      const buttons = $$('#popup :is(input, button):not([hidden])');
      if (e.target === buttons[e.shiftKey ? 0 : buttons.length - 1]) hidePopup(true);
    } else if (['ArrowDown', 'ArrowUp'].includes(e.key)) {
      e.preventDefault();
      const items = $$('#popup [data-choice-value]:not([hidden])');
      const index = items.indexOf(e.target);
      items[index < 0 ? 0 : (index + (e.key === 'ArrowDown' ? 1 : -1) + items.length) % items.length]?.focus();
    }
    return;
  }
  if (e.target.closest('#popup [role="menu"]')) {
    if (e.key === 'Tab') {
      hidePopup(true);
    } else if (['ArrowDown', 'ArrowUp', 'Home', 'End'].includes(e.key)) {
      e.preventDefault();
      const items = $$('#popup [role="menuitemradio"]');
      const next = items.indexOf(e.target) + (e.key === 'ArrowDown' ? 1 : -1);
      const index = e.key === 'Home' ? 0 : e.key === 'End' ? items.length - 1 : (next + items.length) % items.length;
      items[index].focus();
    }
    return;
  }
  if (e.target.classList.contains('moveGrip') && ['ArrowUp', 'ArrowDown'].includes(e.key)) {
    e.preventDefault();
    const cmd = e.target.dataset.action;
    flip(cmd.split(':')[1], e.key === 'ArrowUp' ? -1 : 1);
    findAct(cmd)?.focus();
    return;
  }
  if ($('#confirmBox').open && e.key === 'Enter' && e.target.id === 'newName') {
    run(answer(true));
    return;
  }
  if ($('#viewer').open || $('#confirmBox').open) {
    if (e.target.id === 'findBody' && e.key === 'Enter') {
      e.preventDefault();
      findText(e.shiftKey ? -1 : 1);
    }
    return;
  }
  if (e.target.id === 'findBody' && e.key === 'Enter') {
    e.preventDefault();
    findText(e.shiftKey ? -1 : 1);
    return;
  }
  if ($('#dlg').open) {
    if (e.key === 'Enter' && e.target.id === 'label' && !browserMethod()) run(apply(modal));
    return;
  }
  if (e.key === 'Escape') {
    if (e.target?.id === 'query' && q) {
      dispatch('clear');
      return;
    }
    if (
      (phone() && pane) ||
      (!phone() && detailOn && ['home', 'calls', 'captures', 'pool', 'quota', 'models'].includes(page))
    )
      collapse();
    return;
  }
  if (e.target.matches('input,select,textarea')) return;
  if (e.key === 'Enter' && e.target.matches('[role=button]')) {
    dispatch(e.target.dataset.action);
    return;
  }
  if (
    !phone() &&
    detailOn &&
    active !== null &&
    ['home', 'calls', 'captures'].includes(page) &&
    ['ArrowDown', 'ArrowUp'].includes(e.key)
  ) {
    e.preventDefault();
    step(e.key === 'ArrowDown' ? 1 : -1);
  }
});
document.addEventListener('dragstart', (e) => {
  const row = e.target.closest('[draggable=true]');
  if (!row) return;
  dragged = row.dataset.id;
  e.dataTransfer.setData('text/plain', dragged);
  row.classList.add('dragging');
});
document.addEventListener('dragover', (e) => {
  if (dragged && e.target.closest('[draggable=true]')) e.preventDefault();
});
document.addEventListener('drop', (e) => {
  const row = e.target.closest('[draggable=true]');
  if (row && dragged) {
    e.preventDefault();
    flip(dragged, accounts.indexOf(account(row.dataset.id)) - accounts.indexOf(account(dragged)));
  }
  dragged = null;
});
document.addEventListener('dragend', () => {
  dragged = null;
  $('.dragging')?.classList.remove('dragging');
});
$('#dlg').addEventListener('click', (e) => {
  if (e.target !== e.currentTarget) return;
  const box = e.target.getBoundingClientRect();
  if (e.clientX < box.left || e.clientX > box.right || e.clientY < box.top || e.clientY > box.bottom)
    dispatch('dismiss');
});
$('#dlg').addEventListener('close', () => {
  if (!$('#dlg').open) {
    modal = '';
    $('#dlg').classList.remove('capturePickerDlg');
    $('#dlg').innerHTML = '';
    pendingFiles = [];
  }
});
let lastWidth = innerWidth,
  lastHeight = innerHeight,
  resizer;
function resizeConsole() {
  clearTimeout(resizer);
  resizer = setTimeout(() => {
    const wasPhone = document.body.classList.contains('phone');
    const field = document.activeElement;
    // A touch keyboard can cross the landscape breakpoint without changing
    // width. Keep the mounted editor and its layout until focus leaves it.
    if (state && lastWidth === innerWidth && field?.matches('input, textarea, [contenteditable="true"]')) {
      keyboardLayout = wasPhone;
      field.addEventListener('blur', resizeConsole, { once: true });
      return;
    }
    keyboardLayout = null;
    if (lastWidth === innerWidth && wasPhone === phone() && (wasPhone || innerHeight === lastHeight)) return;
    if (phone() && pane === 'filters' && wasPhone) {
      // The form already reflows in CSS. Rebuilding it would lose the draft on rotation.
      lastWidth = innerWidth;
      lastHeight = innerHeight;
      return;
    }
    lastWidth = innerWidth;
    lastHeight = innerHeight;
    const typed = $('#label')?.value,
      cookie = $('#cookie')?.value,
      index = $('#authIndex')?.value;
    if (wasPhone !== phone()) {
      if ($('#viewer').open) {
        closeViewer();
        mode = 'raw';
      }
      if (modal === 'accountMenu') {
        hideMenu();
        return;
      }
      if (phone()) {
        if ($('#dlg').open && modal !== 'stop' && modal !== 'capturePicker') {
          const what = modal;
          $('#dlg').close();
          enterPane(what);
        } else if (pane) {
          const old = pane;
          pane = '';
          enterPane(old);
        } else if (mode === 'raw' && active != null && page === 'calls') enterPane('request');
        else if (page === 'models') {
          page = 'home';
          go('models');
        }
      } else if (['add', 'relogin', 'filters'].includes(pane)) {
        const what = pane;
        pane = '';
        if (what !== 'filters') showModal(what, loginMethod);
      }
    }
    paint();
    if (typed && $('#label')) $('#label').value = typed;
    if (cookie && $('#cookie')) $('#cookie').value = cookie;
    if (index && $('#authIndex')) $('#authIndex').value = index;
    if (!phone() && (modal === 'add' || modal === 'relogin')) updateLoginForm();
  }, 70);
}
window.addEventListener('resize', resizeConsole);

const hasPendingEdits = () => dirty() ||
  importing || changingPassword || !!loginTask || !!document.querySelector('#passwordEditor[open], #keyEditor[open], #limitEditor[open], #retryEditor[open]');
if (globalThis.ggPanel) ggPanel.unsaved = hasPendingEdits;
window.addEventListener('beforeunload', (event) => {
  if (hasPendingEdits()) {
    event.preventDefault();
    event.returnValue = '';
  }
});
const storedAppearance = uiPreference('gg.appearance');
appearance = appearances.some(([id]) => id === storedAppearance) ? storedAppearance : 'system';
theme(appearance === 'dark' || (appearance === 'system' && systemTheme.matches));
if (access) refresh(true).catch((error) => {
  if (!globalThis.ggPanel) return login(error.message);
  const box = $('#login');
  box.hidden = false;
  box.innerHTML = '<div class="panel loginCard"><h1>无法打开管理面板</h1><p class="desc"></p><button class="primary">重试</button></div>';
  box.querySelector('p').textContent = error.message;
  box.querySelector('button').onclick = () => location.reload();
});
else login();
setInterval(() => {
  if (!state || document.hidden) return;
  stamp();
  if (page === 'calls' && period === '24h' && !busyView()) ensureHistory();
}, 1000);
