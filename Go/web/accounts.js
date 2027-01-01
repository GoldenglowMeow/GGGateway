'use strict';
function poolTools() {
  const pending = issue().length;
  return `<div class="poolTools">
 <div class="sideSummary"><span><b>${legal().length} / ${accounts.length}</b> <span class="sub">可用</span></span>${health()}${pending ? `<small>${pending} 个待处理</small>` : ''}</div>
 <div class="row"><span class="sub">调度方式</span>${seg(
   'route',
   [
     ['sticky', icon('grip', 14) + '粘性调度'],
     ['cycle', icon('refresh', 14) + '轮询调度'],
   ],
   route,
 )}</div></div>`;
}
function pool() {
  if (!phone()) return desktopPool();
  const list = accounts.filter(
    (a) =>
      (scope === 'all' || tone(a) === scope) &&
      `${a.n} ${a.tier} ${showMail ? mailOf(a) : ''}`.toLowerCase().includes(q.toLowerCase()),
  );
  if (!list.includes(account(acct)) && list.length) acct = list[0].id;
  return `${poolTools()}<div class="mainGrid accountGrid"><div>
 <div class="toolbar">${
   sortMode
     ? '<span class="grow sub">使用上下箭头调整顺位</span>'
     : filterInput('搜索账号名称') +
       drop(
         'scope',
         '账号状态',
         [
           ['all', '全部状态'],
           ['pos', '可用'],
           ['warn', '待处理'],
           ['muted', '已停用'],
         ],
         scope,
       ) +
       ico('mail', showMail ? 'eye' : 'hidden', showMail ? '隐藏邮箱' : '显示邮箱', 18)
 }
 ${act('sort', icon(sortMode ? 'check' : 'sort', 16) + (sortMode ? '完成' : '排序'), 'btn')}${act('add', icon('plus', 15) + '添加账号', 'primary')}</div>
 <div class="panel table accTable ${sortMode ? 'sortMode' : ''}">${tableHead([['#'], ['账号'], ['等级'], ['状态'], ['签名状态', 'acc-sign'], [sortMode ? '顺位' : '本周期', 'rightTxt cnt']])}
 ${
   list
     .map((a) => {
       const i = accounts.indexOf(a);
       const move = (op, dir, title, disabled) =>
         act(op + ':' + a.id, icon(dir, 17), 'iconbtn', title, disabled ? 'disabled' : '');
       return `<div class="gridrow" data-id="${a.id}" draggable="true">
     ${rank(a)}
     ${act('pick:' + a.id, '<span class="sortName"><b>' + esc(a.n) + '</b>' + tier(a.tier) + '</span><small class="mono">' + esc(maskedMail(a)) + '</small>' + stateText(label(a), tone(a)), 'identity', '查看 ' + a.n + ' 的账号详情')}
     <span class="accMenu">${move('up', 'up', '向上移动', i === 0)}${move('down', 'down', '向下移动', i === accounts.length - 1)}</span>
    </div>`;
     })
     .join('') || '<div class="empty">没有符合条件的账号</div>'
 }</div>
 </div>${list.length && detailOn ? accountPanel(account(acct)) : blankPanel('账号详情')}</div>`;
}
const toggle = (cmd, isOn, title) =>
  act(cmd, '', 'toggle ' + (isOn ? 'on' : ''), title, `role="switch" aria-checked="${isOn}"`);
function accountPanel(a) {
  if (!a) return blankPanel('账号详情');
  const { calls, succeeded, failed } = countsFor(a),
    isBad = !!a.problem;
  const reason =
    a.problem === '需要验证'
      ? '请先在 Google 完成验证，再恢复使用。'
      : state.canLogin
        ? '当前登录状态已失效，请重新登录或导入 Cookie。'
        : '当前登录状态已失效，请重新导入 Cookie。';
  return panel(
    '账号详情',
    `<div class="content">
 <div class="accountCardInfo">${rank(a)}<div class="grow"><div class="infoTitle">${esc(a.n)}${tier(a.tier)}</div><span class="sub">${esc(maskedMail(a))}</span></div>${toggle('enable:' + a.id, a.enabled, '启用账号')}</div>
 ${kv('账号状态', stateText(label(a), tone(a)))}${kv('本周期调用', act('byAccount:' + a.id, `${calls} 次${icon('right', 13)}`, 'accent'))}${kv('成功 / 失败', `${succeeded} / ${failed}`)}
 ${isBad ? `<div class="note">${a.verify ? esc(a.verify) : reason}</div>` : ''}
 ${cooldownList(a)}<h3>模型额度</h3>${quotaBars(a)}
 </div><div class="cardFoot">${act('byAccount:' + a.id, '调用记录', 'btn')}${act(isBad && a.problem === '需要验证' ? 'recover:' + a.id : isBad ? 'relogin' : 'viewQuota:' + a.id, isBad ? (a.problem === '需要验证' ? '已验证，恢复使用' : state.canLogin ? '重新登录' : '导入 Cookie') : '查看模型额度', isBad ? 'primary' : 'soft')}</div>`,
    ico('close', 'close', '关闭账号详情', 18),
    'inspector',
  );
}

function cooldownList(a) {
  if (!a.limited && !a.cooling) return '';
  const dates = Object.entries(a.cooldowns || {}).filter(([, t]) => t > Date.now());
  return (
    '<div class="cooldowns">' +
    dates
      .map(([k, t]) => kv(k === '*' ? '账号冷却' : esc(k), '<span data-countdown="' + t + '"></span>'))
      .join('') +
    act('clearCooldowns:' + a.id, '清除冷却', 'link') +
    (a.limited && a.cooling ? act('clearModels:' + a.id, '仅清除模型冷却', 'link') : '') +
    '</div>'
  );
}
function canRefresh(a) {
  return !state.starting && !state.paused && a.enabled && !a.problem;
}
async function accountEdit(action, id, extra = {}) {
  await api('account', { action, id, ...extra });
  if (action === 'delete') {
    if (scopeAccount === id) scopeAccount = 'all';
    recordMemory.clear();
    tabMemory.clear();
  }
  await refresh(true);
  if (action === 'refresh') toast(account(id)?.email ? '已刷新账号' : '已刷新账号，暂未获取到邮箱');
  if (action === 'delete') toast('已删除账号');
}
let popAction = '',
  selectedAccountForAction = '',
  askAction = null;
function ask(title, body, ok, fn, destructive = false, value = null) {
  const d = $('#confirmBox');
  askAction = fn;
  d.innerHTML =
    '<div class="sheethead"><h2>' +
    esc(title) +
    '</h2>' +
    ico('refuse', 'close', '关闭', 17) +
    '</div><div class="dialogBody"><p>' +
    esc(body) +
    '</p>' +
    (value === null
      ? ''
      : '<div class="form"><input id="newName" maxlength="24" autocomplete="off" aria-label="账号名称" value="' +
        esc(value) +
        '"></div>') +
    '</div><div class="dialogActions">' +
    act('refuse', '取消', 'btn') +
    act('accept', ok, destructive ? 'danger' : 'primary') +
    '</div>';
  d.setAttribute('aria-label', title);
  d.showModal();
  if ($('#newName')) $('#newName').select();
}
function answer(yes) {
  const value = $('#newName')?.value.trim();
  if (yes && value === '') {
    $('#newName').focus();
    return;
  }
  $('#confirmBox').close();
  const callback = askAction;
  askAction = null;
  if (yes && callback) return callback(value);
}
function desktopPool() {
  const list = accounts.filter(
    (a) =>
      (scope === 'all' ||
        (scope === 'warn'
          ? a.enabled && a.problem
          : scope === 'pos'
            ? accountAvailable(a)
            : scope === 'limited'
              ? a.enabled && a.limited && !a.problem && !a.cooling
              : scope === tone(a))) &&
      [a.n, a.tier, showMail ? mailOf(a) : ''].join(' ').toLowerCase().includes(q.trim().toLowerCase()),
  );
  if (!list.includes(account(acct)) && list.length) acct = list[0].id;
  const canMove = !q.trim() && scope === 'all' && list.length > 1;
  const toolbar =
    '<div class="toolbar">' +
    filterInput('搜索账号名称') +
    drop(
      'scope',
      '账号状态',
      [
        ['all', '全部状态'],
        ['pos', '可用'],
        ['warn', '待处理'],
        ['limited', '部分受限'],
        ['bad', '冷却中'],
        ['muted', '已停用'],
      ],
      scope,
    ) +
    ico('mail', showMail ? 'eye' : 'hidden', showMail ? '隐藏邮箱' : '显示邮箱', 18) +
    act('add', icon('plus', 15) + '添加账号', 'primary') +
    '</div>';
  const head = tableHead([
    ['顺位', 'dragCol'],
    ['账号'],
    ['等级', 'aTier'],
    ['状态'],
    ['签名状态', 'aSigner'],
    ['本周期', 'rightTxt aTotal'],
    ['启用', 'aEnabled'],
    ['操作', 'aOps'],
  ]);
  const body = list
    .map((a) => {
      const id = a.id,
        ready = a.enabled && !a.problem;
      const sign = !running || !ready ? '—' : signing(a);
      const grip = act(
        'move:' + id,
        icon('dotsGrip', 15),
        'moveGrip',
        canMove ? '拖动调整顺位，或按上下方向键' : '清除筛选后可调整顺位',
        canMove ? '' : 'disabled',
      );
      const mail =
        '<span class="mailLine"><button type="button" class="mono nowrap" data-action="mail" title="切换邮箱显示">' +
        esc(maskedMail(a)) +
        '</button>' +
        (a.email ? ico('mailCopy:' + id, 'copy', '复制邮箱', 14, 'rowCopy') : '') +
        '</span>';
      const main = !a.enabled
        ? '<span class="disabledSpace"></span>'
        : a.problem === '需要验证'
          ? act('recover:' + id, '恢复', 'link', '已验证，恢复使用')
          : a.problem
            ? act(
                'loginAs:' + id,
                state.canLogin ? '登录' : '导入',
                'link',
                state.canLogin ? '重新登录' : '导入 Cookie',
              )
            : a.cooling
              ? act('clearCooldowns:' + id, '清除冷却', 'link')
              : canRefresh(a)
                ? ico('refresh:' + id, 'refresh', '刷新账号', 16, 'pink')
                : '';
      const ops = '<span class="rowOps">' + main + ico('menu:' + id, 'more', '更多操作', 17) + '</span>';
      const count = countsFor(a).calls;
      return (
        '<div class="gridrow acctItem ' +
        (id === acct && detailOn ? 'active' : '') +
        '" role="button" tabindex="0" data-id="' +
        id +
        '" data-action="pick:' +
        id +
        '">' +
        '<span class="row dragCol">' +
        grip +
        rank(a) +
        '</span><span class="identity"><b class="nowrap">' +
        esc(a.n) +
        '</b>' +
        mail +
        '</span><span class="aTier">' +
        tier(a.tier) +
        '</span>' +
        '<span class="aState">' +
        stateText(label(a), tone(a)) +
        quotaFlag(a) +
        '<small>' +
        sign +
        '</small></span><span class="aSigner sub">' +
        sign +
        '</span>' +
        '<span class="rightTxt aTotal">' +
        count +
        ' 次</span><span class="aEnabled">' +
        toggle('enable:' + id, a.enabled, a.enabled ? '停用账号' : '启用账号') +
        '</span>' +
        ops +
        '</div>'
      );
    })
    .join('');
  return (
    pageTools(poolTools()) +
    '<div class="mainGrid accountGrid"><div class="results">' +
    toolbar +
    '<div class="panel table accountsDesktop">' +
    head +
    (body || '<div class="empty">' + (accounts.length ? '没有符合条件的账号' : '暂无账号') + '</div>') +
    '</div></div>' +
    (list.length && detailOn ? accountPanel(account(acct)) : blankPanel('账号详情')) +
    '</div>'
  );
}
function hidePopup(focus = false) {
  const el = $('#popup');
  if (!el || el.hidden) return;
  el.hidden = true;
  if (popAction === 'theme' || popAction === 'overviewKeys' || popAction.startsWith('callFilter:'))
    findAct(popAction)?.setAttribute('aria-expanded', 'false');
  if (focus) findAct(popAction)?.focus({ preventScroll: true });
}
function popupAt(action, body) {
  const el = $('#popup'),
    btn = findAct(action);
  if (!btn) return;
  if (popAction === action && !el.hidden) {
    hidePopup(true);
    return;
  }
  hidePopup();
  popAction = action;
  el.innerHTML = body;
  el.hidden = false;
  const r = btn.getBoundingClientRect();
  const keys = action === 'overviewKeys';
  const below = innerHeight - r.bottom - 13, above = r.top - 13;
  el.style.maxHeight = keys ? Math.floor(Math.min(336, Math.max(below, above))) + 'px' : '';
  el.style.width = keys && phone() ? Math.min(338, btn.parentElement.clientWidth) + 'px' : '';
  // The phone layout reserves a gutter on both edges, including for fixed elements.
  el.style.left = '0px';
  const x = keys ? r.left - el.getBoundingClientRect().left : r.right - el.offsetWidth;
  el.style.left = Math.max(8, Math.min(innerWidth - el.offsetWidth - 18, x)) + 'px';
  el.style.top = (el.offsetHeight > below ? Math.max(8, r.top - el.offsetHeight - 5) : r.bottom + 5) + 'px';
  const selected = el.querySelector('[role="menuitemradio"][aria-checked="true"]');
  if (selected) {
    btn.setAttribute('aria-expanded', 'true');
    selected.focus({ preventScroll: true });
    el.scrollTop = selected.offsetTop + selected.offsetHeight > el.clientHeight
      ? selected.offsetTop - (el.clientHeight - selected.offsetHeight) / 2 : 0;
  }
}
function accountPopup(a) {
  selectedAccountForAction = a.id;
  const item = (v, t, i) =>
    act('extra:' + v, icon(i, 16) + t, 'menuLine ' + (v === 'remove' ? 'destructive' : ''));
  popupAt(
    'menu:' + a.id,
    item('rename', '重命名', 'edit') +
      (a.problem === '需重新登录'
        ? ''
        : item('import', state.canLogin ? '重新登录' : '导入 Cookie', 'docs')) +
      (a !== accounts[0] ? item('first', '移到首位', 'up') : '') +
      item('calls', '本周期调用', 'records') +
      item('quota', '查看模型额度', 'chart') +
      '<div class="sep"></div>' +
      item('remove', '删除账号', 'trash'),
  );
}
function accountAction(cmd, id) {
  const a = account(id);
  if (!a) return;
  switch (cmd) {
    case 'rename':
      return ask(
        '重命名',
        '账号名称',
        '保存',
        (name) => accountEdit('rename', id, { label: name }),
        false,
        a.n,
      );
    case 'remove':
      return ask(
        '删除账号？',
        '将删除「' + a.n + '」和它的登录信息。此操作无法撤销。',
        '删除',
        () => accountEdit('delete', id),
        true,
      );
    case 'first':
      return flip(id, -accounts.indexOf(a));
    case 'import':
      acct = id;
      return showModal('relogin');
    case 'calls':
      return go('calls', () => (scopeAccount = id));
    case 'quota':
      return go('quota', () => (scopeAccount = id));
  }
}
document.addEventListener('pointerdown', (e) => {
  if (!e.target.closest('#popup,[data-action^="menu:"],[data-action="logSources"],[aria-controls="popup"]')) hidePopup();
});
window.addEventListener('scroll', (e) => {
  const popup = $('#popup');
  if (!popup.hidden && e.target instanceof Node && !popup.contains(e.target)) {
    // Filtering scrolls the results back to the top without moving the toolbar.
    if (!popAction.startsWith('callFilter:') || e.target.contains(findAct(popAction))) hidePopup();
  }
  if (dragRow && e.target === dragRow.list) moveAccount();
}, { passive: true, capture: true });
let dragRow = null;
document.addEventListener('pointerdown', (e) => {
  const button = e.target.closest('.moveGrip:enabled');
  if (!button || e.button !== 0 || !e.isPrimary) return;
  const row = button.closest('.acctItem'), list = row.closest('.accountsDesktop');
  button.setPointerCapture(e.pointerId);
  dragRow = {
    row, button, list, rows: Array.from(list.querySelectorAll('.acctItem')),
    start: e.clientY, y: e.clientY, scroll: list.scrollTop, id: e.pointerId, to: row,
  };
});
document.addEventListener('pointermove', (e) => {
  if (!dragRow || dragRow.id !== e.pointerId) return;
  dragRow.y = e.clientY;
  moveAccount();
});
function moveAccount() {
  const { row, rows, list, y, start, scroll } = dragRow;
  const distance = y - start + list.scrollTop - scroll;
  if (Math.abs(distance) < 4 && !row.classList.contains('moving')) return;
  row.classList.add('moving');
  const from = rows.indexOf(row),
    height = row.offsetHeight;
  const dy = Math.max(-from * height, Math.min((rows.length - 1 - from) * height, distance));
  const index = from + Math.round(dy / height);
  dragRow.to = rows[index];
  rows.forEach((v, i) => {
    v.style.transform =
      'translateY(' +
      (v === row ? dy : i > from && i <= index ? -height : i < from && i >= index ? height : 0) +
      'px)';
  });
  // Keep the handle under the pointer while scrolling past the visible rows.
  const bounds = list.getBoundingClientRect();
  const top = bounds.top + list.querySelector('.lbl').offsetHeight;
  const edge = Math.min(42, (bounds.bottom - top) / 3);
  const delta = Math.min(0, y - top - edge) + Math.max(0, y - bounds.bottom + edge);
  cancelAnimationFrame(dragRow.frame);
  if (delta)
    dragRow.frame = requestAnimationFrame(() => {
      if (dragRow?.row === row && list.isConnected)
        list.scrollTop += Math.sign(delta) * Math.min(16, Math.ceil(Math.abs(delta) / 3));
    });
}
function endMove(e) {
  if (!dragRow || dragRow.id !== e.pointerId) return;
  const { row, to, button } = dragRow;
  cancelAnimationFrame(dragRow.frame);
  dragRow = null;
  row.classList.remove('moving');
  $$('.acctItem').forEach((el) => el.style.removeProperty('transform'));
  if (e.type === 'pointerup' && to !== row) {
    flip(
      row.dataset.id,
      accounts.indexOf(account(to.dataset.id)) - accounts.indexOf(account(row.dataset.id)),
    );
    findAct(button.dataset.action)?.focus({ preventScroll: true });
  }
}
for (const ev of ['pointerup', 'pointercancel', 'lostpointercapture']) document.addEventListener(ev, endMove);

function appPool() {
  const pending = issue().length;
  const body = accounts
    .map((a) => {
      const n = countsFor(a).calls;
      const auth = a.problem === '需重新登录';
      const ctrl = a.problem
        ? auth
          ? act('loginAs:' + a.id, icon('docs', 16) + (state.canLogin ? '重新登录' : '导入 Cookie'), 'soft')
          : act('recover:' + a.id, icon('check', 16) + '已验证，恢复使用', 'soft')
        : a.cooling
          ? act('clearCooldowns:' + a.id, '清除冷却', 'soft')
          : canRefresh(a)
            ? act('refresh:' + a.id, icon('refresh', 15) + '刷新', 'soft')
            : act('pick:' + a.id, '账号详情', 'soft');
      return `<div class="panel accPhone">
   <div class="row">${rank(a)}<b>${esc(a.n)}</b>${tier(a.tier)}<div class="right">${toggle('enable:' + a.id, a.enabled, '启用账号')}</div></div>
   <div class="growrow"><div class="row wrap">${stateText(label(a), tone(a))}${quotaFlag(a)}</div><small>${tone(a) === 'pos' ? signing(a) : '—'}</small></div>
   ${act('mail', `<span class="mono">${esc(maskedMail(a))}</span>`, 'email', '点击切换邮箱，长按复制', `data-email="${a.id}"`)}
   <div class="mScopes">${act('byAccount:' + a.id, `本周期调用 <b class="accent">${n} 次</b>${icon('right', 12)}`)}${act('viewQuota:' + a.id, '模型额度' + icon('right', 12))}</div>
   <div class="row mActions">${ctrl}${ico('menu:' + a.id, 'more', '更多账号操作')}</div></div>`;
    })
    .join('');
  return `<div class="panel poolMobileStats">
 <div class="growrow"><div><b>${legal().length}</b><span class="sub"> / ${accounts.length} 可参与调度</span></div>${link('tab:quota', '查看全池额度')}</div>
 ${health()}<div class="row wrap">${stateText('可用 ' + legal().length, 'pos')}${pending ? stateText('待处理 ' + pending, 'warn') : ''}${accounts.some((a) => a.cooling) ? stateText('冷却 ' + accounts.filter((a) => a.enabled && a.cooling).length, 'bad') : ''}${stateText('停用 ' + accounts.filter((a) => !a.enabled).length, 'muted')}</div>
 <div class="inline muted">${icon('clock', 14)}<span id="reset"></span></div></div>
 <div class="mLabel"><h3>调度方式</h3></div>${seg(
   'route',
   [
     ['sticky', icon('grip', 15) + '粘性调度'],
     ['cycle', icon('refresh', 15) + '轮询调度'],
   ],
   route,
 )}
 <div class="mLabel"><h3>账号</h3></div>${body || act('add', icon('plus', 15) + '添加账号', 'soft full')}`;
}

let loginProbe,
  loginTask,
  loginMethod = 'cookie';

async function desktopProbe(info, action) {
  if (globalThis.ggPanel && info?.native) return { ticket: 'native' };
  if (
    !info ||
    !/^127\.0\.0\.1:\d{1,5}$/.test(info.address) ||
    !['127.0.0.1', 'localhost', '[::1]'].includes(location.hostname) ||
    location.protocol !== 'http:'
  )
    return null;
  const ctrl = new AbortController();
  const timeout = setTimeout(() => ctrl.abort(), 1500);
  try {
    // Never send the admin key, a browser cookie, or an account to the
    // independent loopback check. Never follow a redirect from this port.
    const response = await fetch('http://' + info.address + '/desktop/' + action, {
      credentials: 'omit',
      cache: 'no-store',
      redirect: 'error',
      referrerPolicy: 'no-referrer',
      signal: ctrl.signal,
    });
    if (!response.ok) return null;
    const result = await response.json();
    return result.instance === info.instance ? result : null;
  } catch {
    return null;
  } finally {
    clearTimeout(timeout);
  }
}
async function canUseDesktop(info) {
  if (!info) return false;
  if (globalThis.ggPanel && info.native) return true;
  if (!loginProbe || loginProbe.instance !== info.instance)
    loginProbe = { instance: info.instance, ready: desktopProbe(info, 'check') };
  return !!(await loginProbe.ready);
}
const browserMethod = () => !!state?.canLogin && loginMethod === 'browser';
function changeLoginMethod(value) {
  if (loginTask || importing || readingFile || !$('#cookieFields')) return;
  loginMethod = value;
  updateLoginForm();
  $('#importError').textContent = '';
}
function updateLoginForm() {
  if (!$('#cookieFields')) return;
  const native = browserMethod();
  $('#cookieFields').hidden = native;
  if ($('#browserInfo')) {
    $('#browserInfo').hidden = !native;
    $('#browserInfo').textContent = loginTask
      ? '请在登录窗口中完成 Google 登录。如果没有自动跳转，点击「前往 AI Studio」，再点「完成并保存」。'
      : '在本机弹出的窗口中登录 Google，进入 AI Studio 后点击「完成并保存」。';
    if (!loginTask && (modal || pane) === 'relogin')
      $('#browserInfo').textContent = '在本机窗口中登录 Google，点击「完成并保存」后才会替换原来的登录状态。';
  }
  for (const button of $$('[data-action^="loginMethod:"]')) {
    const active = button.dataset.action === 'loginMethod:' + loginMethod;
    button.classList.toggle('active', active);
    button.setAttribute('aria-pressed', active);
    button.disabled = !!loginTask;
  }
  $('#label').disabled = !!loginTask || (!native && pendingFiles.length > 0);
  const submit = $('[data-action="apply:' + (modal || pane) + '"]');
  if (submit) {
    submit.textContent = modalOK(modal || pane);
    submit.disabled = !!loginTask;
  }
}
function cancelBrowserLogin() {
  loginTask?.abort();
  loginTask = null;
}
async function startBrowserLogin(kind) {
  if (!browserMethod() || loginTask || importing || readingFile || !$('#browserInfo')) return;
  const label = $('#label').value.trim(),
    id = kind === 'relogin' ? acct : '';
  if (kind === 'relogin' && !id) return;
  const ctrl = (loginTask = new AbortController());
  $('#importError').textContent = '';
  updateLoginForm();
  let saved = false;
  try {
    const proof = await desktopProbe(state.browserLogin, 'ticket');
    if (ctrl.signal.aborted) return;
    if (!proof?.ticket) {
      state.canLogin = false;
      loginProbe = null;
      loginMethod = 'cookie';
      $('.loginMethods')?.remove();
      throw Error('未能确认本机访问，请导入 Cookie。');
    }
    const result = await api('browser-login', { id, label, ticket: proof.ticket }, ctrl.signal);
    if (!ctrl.signal.aborted && result.ok) saved = true;
  } catch (error) {
    if (!ctrl.signal.aborted && $('#importError'))
      $('#importError').textContent = error.message || '登录失败，请重试。';
  } finally {
    if (loginTask === ctrl) {
      loginTask = null;
      if (saved) {
        endImport();
        toast(id ? '已更新登录状态' : '已添加账号');
        await refresh(true);
      } else updateLoginForm();
    }
  }
}
window.addEventListener('pagehide', cancelBrowserLogin);

let pendingFiles = [],
  importing = false,
  readingFile = false;
function importForm(id) {
  const target = id === 'relogin' ? account(acct) : null;
  return (
    '<div class="form">' +
    (state.canLogin
      ? '<div class="loginMethods">' +
        seg(
          'loginMethod',
          [
            ['browser', '网页登录'],
            ['cookie', '导入 Cookie'],
          ],
          loginMethod,
        ) +
        '</div>'
      : '') +
    '<label>账号名称（可选）<input id="label" maxlength="40" placeholder="留空按顺位命名" autocomplete="off" value="' +
    esc(target?.n) +
    '"></label>' +
    (state.canLogin ? '<div id="browserInfo" class="desc" role="status"></div>' : '') +
    '<div class="cookieFields" id="cookieFields"><div class="growrow"><b>Cookie</b><div class="row">' +
    act('paste', '粘贴', 'link') +
    act('file', '选择文件', 'link') +
    '</div></div>' +
    '<input hidden type="file" id="cookieFile" accept=".json,.txt,.cookies" ' +
    (target ? '' : 'multiple') +
    '>' +
    '<textarea id="cookie" class="mono" aria-label="Cookie" autocomplete="off" autocapitalize="off" spellcheck="false" placeholder="粘贴 Cookie 或拖入文件"></textarea>' +
    '<small id="fileStatus">支持 Cookie 请求头、JSON、Playwright 或 Netscape 文件。' +
    (target ? '' : '每个文件对应一个账号。') +
    '</small>' +
    '<label>Google 账号序号（可选）<input type="number" id="authIndex" inputmode="numeric" min="0" max="9999" placeholder="' +
    (target?.authUser || 0) +
    '"></label>' +
    '</div><div id="importError" role="alert"></div></div>'
  );
}
async function chooseFiles(list) {
  const area = $('#cookie'),
    files = Array.from(list);
  if (!area || !files.length || importing || readingFile) return;
  const multiple = $('#cookieFile').multiple;
  if (files.length > (multiple ? 50 : 1))
    return toast(multiple ? '一次最多导入 50 个文件' : '请选择单个文件');
  if (files.some((x) => x.size > 2 * 1024 * 1024)) return toast('单个文件不能超过 2 MB');
  readingFile = true;
  try {
    const single = files.length === 1;
    const content = single ? await files[0].text() : '';
    if (area !== $('#cookie')) return;
    pendingFiles = single ? [] : files;
    area.value = content;
    if (single && multiple && !$('#label').value) $('#label').value = files[0].name.replace(/\.[^.]+$/, '');
    $('#label').disabled = !single;
    $('#fileStatus').textContent = single
      ? files[0].name
      : '已选择 ' + files.length + ' 个文件，将按文件名命名';
  } finally {
    readingFile = false;
  }
}
function endImport() {
  pendingFiles = [];
  if ($('#dlg').open) {
    $('#dlg').close();
    $('#dlg').innerHTML = '';
    modal = '';
  } else if (phone() && ['add', 'relogin'].includes(pane)) history.back();
}
async function importAccounts(kind) {
  if (importing || readingFile) return;
  const owner = $('#cookie'),
    label = $('#label').value.trim(),
    id = kind === 'relogin' ? acct : '';
  if (!owner.value.trim() && !pendingFiles.length) return toast('请导入 Cookie');
  if (!$('#authIndex').reportValidity()) return;
  const index = $('#authIndex').value === '' ? null : Number($('#authIndex').value);
  const files = pendingFiles.length ? pendingFiles.slice() : [null];
  let success = 0,
    errors = [],
    failed = [];
  importing = true;
  $('#importError').textContent = '';
  for (const node of $$(
    '#cookie,#authIndex,#label,[data-action="apply:' + kind + '"],[data-action="dismiss"]',
  ))
    node.disabled = true;
  try {
    for (const file of files) {
      if (!access || owner !== $('#cookie')) break;
      const name = file ? file.name.replace(/\.[^.]+$/, '') : label;
      try {
        const cookie = file ? await file.text() : owner.value;
        await api('account', { action: 'import', id, index, label: name, cookie });
        success++;
      } catch (e) {
        if (file) failed.push(file);
        errors.push((file ? file.name + ' · ' : '') + e.message);
      }
    }
  } finally {
    importing = false;
    if (owner === $('#cookie')) {
      pendingFiles = failed;
      for (const node of $$(
        '#cookie,#authIndex,#label,[data-action="apply:' + kind + '"],[data-action="dismiss"]',
      ))
        node.disabled = false;
      $('#label').disabled = failed.length > 0;
      if (errors.length) {
        $('#importError').textContent =
          (success ? '已导入 ' + success + ' 个账号。' : '') + errors.join('、');
        if (failed.length) $('#fileStatus').textContent = '剩余 ' + failed.length + ' 个文件未导入';
      } else {
        endImport();
        toast('已导入 ' + success + ' 个账号');
      }
    }
    await refresh(true);
  }
}
document.addEventListener('change', (e) => {
  if (e.target.id === 'cookieFile') run(chooseFiles(e.target.files));
});
document.addEventListener('input', (e) => {
  if (e.target.id === 'cookie') {
    pendingFiles = [];
    $('#label').disabled = false;
    $('#fileStatus').textContent = '使用输入框中的 Cookie';
  }
});
document.addEventListener('dragover', (e) => {
  if (e.target.id === 'cookie' || e.target.closest('#dropZone')) e.preventDefault();
});
document.addEventListener('drop', (e) => {
  if (e.target.id === 'cookie' || e.target.closest('#dropZone')) {
    e.preventDefault();
    if (e.target.closest('#dropZone')) showModal('add', 'cookie');
    run(chooseFiles(e.dataTransfer.files));
  }
});
