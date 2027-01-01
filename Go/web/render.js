'use strict';

// Background updates keep the existing scroll containers, focus, selection
// and disclosure state. Stable row keys also avoid rewriting every following
// row when a new invocation or log appears at the top.
function domKey(el) {
  if (el.nodeType !== 1) return '';
  const d = el.dataset;
  if (el.id) return '#' + el.id;
  if (d.rowId) return 'row:' + d.rowId;
  if (d.action && (el.classList.contains('gridrow') || el.classList.contains('person') ||
      el.classList.contains('mCall') || el.classList.contains('prefRow'))) return d.action;
  if (el.classList.contains('mainGrid')) return 'grid';
  if (el.classList.contains('metrics')) return 'metrics';
  if (el.classList.contains('inspector')) return 'inspector';
  if (el.classList.contains('table')) return 'table';
  return '';
}
function syncChildren(parent, content) {
  const keys = new Map();
  for (const child of parent.children) {
    const key = domKey(child);
    if (key) keys.set(key, child);
  }
  let current = parent.firstChild;
  for (const next of Array.from(content.childNodes)) {
    const key = domKey(next);
    let node = key ? keys.get(key) : current && !domKey(current) ? current : null;
    if (!node || node.nodeName !== next.nodeName || node.namespaceURI !== next.namespaceURI) {
      parent.insertBefore(next, current);
      continue;
    }
    if (node !== current) parent.insertBefore(node, current);
    syncNode(node, next);
    current = node.nextSibling;
  }
  while (current) {
    const next = current.nextSibling;
    current.remove();
    current = next;
  }
}
function syncNode(el, next) {
  if (el.isEqualNode(next)) return;
  if (el.nodeType !== 1) {
    el.nodeValue = next.nodeValue;
    return;
  }
  if (el.id === 'saveStatus' || el.id === 'clock' || el.id === 'reset' ||
      el.hasAttribute('data-call-start') && el.dataset.callStart === next.dataset.callStart ||
      el.hasAttribute('data-countdown') && el.dataset.countdown === next.dataset.countdown) return;
  for (const name of el.getAttributeNames()) {
    if (name === 'data-scroll-pane' || (name === 'open' && el.tagName === 'DETAILS')) continue;
    if (!next.hasAttribute(name)) el.removeAttribute(name);
  }
  for (const name of next.getAttributeNames()) {
    const value = next.getAttribute(name);
    if (el.getAttribute(name) !== value) el.setAttribute(name, value);
  }
  if (el.tagName === 'INPUT' && el !== document.activeElement && el.type !== 'file') {
    if (el.value !== next.value) el.value = next.value;
    if (el.checked !== next.checked) el.checked = next.checked;
  }
  if (el.tagName === 'SELECT' && el !== document.activeElement) {
    const value = next.value;
    syncChildren(el, next);
    el.value = value;
  } else syncChildren(el, next);
}
function fragment(html) {
  const template = document.createElement('template');
  template.innerHTML = html;
  for (const el of template.content.querySelectorAll('button[data-action^="row:"]'))
    el.setAttribute('aria-selected', String(el.classList.contains('active')));
  return template.content;
}
function patchElement(el, html) {
  if (!el) return;
  const next = fragment(html).firstElementChild;
  if (!next) el.remove();
  else if (el.nodeName === next.nodeName) syncNode(el, next);
  else el.replaceWith(next);
}
function updateAccountBadge() {
  const button = $(phone() ? '#mobile [data-action="go:pool"]' : '#rail [data-action="go:pool"]');
  if (!button) return;
  const count = issue().length;
  const badge = button.querySelector('em');
  if (!count) badge?.remove();
  else {
    const el = badge || button.appendChild(document.createElement('em'));
    if (el.textContent !== String(count)) el.textContent = count;
  }
}
function updateSettingsView(has) {
  const all = has('settingsVersion', 'autoStart', 'models', 'quota');
  const storage = has('sizes');
  const server = has('started', 'starting', 'tunnel', 'lanIP', 'mdnsState', 'mdnsDefault', 'autoStartError');
  if (phone() && pane === 'retryRules') {
    if (all) {
      patchElement($('#mobileRetryRules'), fragment(mobileRetryRules()).querySelector('#mobileRetryRules').outerHTML);
      saveStatus();
    }
    return;
  }
  if (phone() && !pane) {
    if (all || storage || server || has('release')) patchElement($('#root .prefNav'), settingsMenu());
    return;
  }
  for (const [k] of configs) {
    const target = $('#pref-' + k);
    if (!target) continue;
    if (all || (k === 'server' && server) || (k === 'about' && has('started', 'starting', 'browser', 'release')) ||
        (storage && Object.hasOwn(storeKinds, k))) patchElement(target, settingsCard(k));
  }
  if (all) saveStatus();
}
function syncLogControls(root) {
  const tools = root.querySelector('.logsTools'), stats = root.querySelector('.logStats');
  if (!tools || !stats) return false;
  const controls = fragment(logControls());
  syncNode(tools, controls.firstElementChild);
  syncNode(stats, controls.lastElementChild);
  return true;
}
// Log entries never change in place. Keep existing nodes (including a text
// selection or a focused copy button) and build HTML only for new entries.
function updateLogWindow(root, mobile) {
  const table = root.querySelector('.allLogs');
  const rows = historyResult.items;
  if (!table || !rows.length || historyError || root.querySelector('[data-action="retryRecords"]') ||
      !table.querySelector('[data-row-id]') || !syncLogControls(root)) return false;
  table.setAttribute('aria-label', batch === 'now' ? '本次启动' : '上次启动');
  const ids = new Set(rows.map(row => row.id));
  const retained = [];
  for (const el of table.querySelectorAll('[data-row-id]')) {
    if (ids.has(el.dataset.rowId)) retained.push(el);
    else el.remove();
  }
  const more = root.querySelector('[data-action="moreRows"]');
  let first = 0;
  for (const node of retained) {
    const start = first;
    while (first < rows.length && rows[first].id !== node.dataset.rowId) first++;
    if (first === rows.length) return false;
    if (first > start) table.insertBefore(fragment(rows.slice(start, first).map(logRow).join('')), node);
    first++;
  }
  if (first < rows.length) table.insertBefore(fragment(rows.slice(first).map(logRow).join('')), mobile ? null : more);
  if (!historyResult.before) more?.remove();
  else if (!more) {
    const button = fragment(moreRecords());
    if (mobile) table.after(button);
    else table.append(button);
  }
  return true;
}

// Narrow screens keep the loaded prefix in the DOM. An append is safe
// only if the server recognized that exact prefix in the current order.
function updateMobileWindow(root, history) {
  const table = root.querySelector('.phoneRows');
  if (!table || historyError || root.querySelector('[data-action="retryRecords"]')) return false;
  const calls = page === 'calls';
  const rows = historyResult.items;
  if (history) {
    if (!historyResult.refreshFrom || table.dataset.window !== historyResult.refreshFrom || !rows.length) return false;
    const render = x => calls ? mobileCallRow(x) : mobileCaptureRow(x);
    if (historyResult.appendOnly) {
      if (table.childElementCount < rows.length)
        table.append(fragment(rows.slice(table.childElementCount).map(render).join('')));
    } else {
      // Membership changed, e.g. a call completed or was inserted at
      // the front. Reuse immutable rows, including their scroll anchors.
      const ids = new Set(rows.map(row => 'row:' + row.id));
      const keep = new Map();
      for (const el of Array.from(table.children)) {
        const key = el.dataset.action;
        if (!ids.has(key)) el.remove();
        else keep.set(key, el);
      }
      let next = table.firstElementChild;
      for (const row of rows) {
        const el = keep.get('row:' + row.id) || fragment(render(row)).firstElementChild;
        if (el !== next) table.insertBefore(el, next);
        if (calls && el.querySelector('[data-call-start]')) patchElement(el, render(row));
        next = el.nextElementSibling;
      }
    }
    table.dataset.window = historyResult.windowCursor;
    const more = root.querySelector('[data-action="moreRows"]');
    if (!historyResult.before) more?.remove();
    else if (!more) table.after(fragment(moreRecords()));
    const label = root.querySelector('.mLabel small');
    if (label) label.textContent = calls ? '共 ' + pageTotal() + ' 条' : pageTotal() + ' 条 · ' + captureSize(historyResult.bytes);
  }
  if (calls) {
    patchElement(root.querySelector('.recordSummary'), recordSummary());
    for (const live of state.active || []) {
      const row = table.querySelector('[data-action="row:' + CSS.escape(live.id) + '"]');
      if (row) patchElement(row, mobileCallRow(eventRow(live)));
    }
  }
  return true;
}

function updateView(changes) {
  const has = (...keys) => keys.some(k => changes.has(k));
  const service = has('started', 'starting', 'paused');
  const account = has('accounts', 'signers', 'models', 'options', 'canLogin');
  const usage = has('stats', 'previousStats', 'quota', 'quotaAccess', 'accountCounts', 'start');
  const records = ['calls', 'logs', 'captures'].includes(page);
  const mobile = phone();
  const root = $('#root');
  if (has('options')) scheduleReleaseCheck();
  if (has('accounts')) updateAccountBadge();
  if (service && (!mobile || (page === 'home' && !pane)))
    patchElement(root.querySelector('header'), mobile ? mobileHeading() : heading());
  if (service || has('active', 'reset')) stamp();
  if (page === 'settings') {
    updateSettingsView(has);
    return;
  }
  if (records && has('activity', 'active', 'start', 'history', 'settingsVersion')) ensureHistory();
  if (has('active', 'history', 'recent', 'activity')) loadDetail();
  const raw = mobile && pane === 'request' && (page === 'captures' || mode === 'raw');
  if (raw && !has('detail')) return;
  const live = has('active', 'recent', 'detail');
  const summary = has('metrics', 'trend', 'keys', 'keyMasks', 'lanIP', 'mdnsState', 'mdnsDefault', 'tunnel', 'options');
  const notices = has('browser', 'storageError', 'failure', 'webFailure', 'pauseReason', 'release', 'setupPending');
  const refreshPage = page === 'home' ? service || account || usage || live || summary || notices :
    records ? has('history', 'detail') || (page === 'calls' && has('active', 'recent', 'models', 'settingsVersion')) ||
      (has('accounts') && page !== 'logs') || (service && mobile && page === 'calls') :
    service || account || usage || has('search');
  if (!refreshPage) return;

  // Fast paths avoid even generating unrelated panes on the busiest pages.
  if (mobile && (!pane || pane === 'listing') && (page === 'calls' || page === 'captures') &&
      !has('detail', 'accounts', 'models', 'settingsVersion', 'search') && !service &&
      (has('history') || (page === 'calls' && has('active', 'recent'))) &&
      updateMobileWindow(root, has('history'))) return;
  if (page === 'logs' && has('history') && updateLogWindow(root, mobile)) {
    restorePanes({});
    return;
  }
  if (has('detail') && changes.size === 1 && !raw) {
    if (page === 'captures' && $('#root .capturePanel')) {
      patchElement($('#root .capturePanel'), capturePanel(captureRecord()));
      return;
    }
    if (page !== 'captures' && $('#root .inspector')) {
      patchElement($('#root .inspector'), inspect(eventByID(active)));
      return;
    }
  }
  const grid = !mobile && page === 'home' && $('#root .homeGrid');
  if (grid && !state.setupPending && !service && !account && !notices && (accounts.length || data.length)) {
    if (summary) patchElement($('#root .metrics'), metrics());
    if (live) patchElement(grid.querySelector('.callTable'), callTable(data, true));
    if (active && live) patchElement(grid.querySelector('.inspector'), inspect(eventByID(active)));
    else if (!active && usage) {
      patchElement(grid.querySelector('.aside'), overviewSide());
      fitDashboard(grid);
    }
    restorePanes({});
    return;
  }
  if (sortMode && accounts.length < 2) sortMode = false;
  const previous = active, revealLast = selectLast;
  const content = fragment(viewContent());
  if (!mobile && !detailOn && page !== 'home') content.querySelector('.mainGrid .emptyHint')?.remove();
  const oldGrid = root.querySelector('.homeGrid');
  syncChildren(root, content);
  const newGrid = root.querySelector('.homeGrid');
  if (newGrid !== oldGrid) {
    overviewSize.disconnect();
    if (newGrid) overviewSize.observe(newGrid);
  } else if (newGrid) fitDashboard(newGrid);
  if (previous !== active) {
    const panel = root.querySelector('.inspector');
    if (panel) panel.scrollTop = 0;
  }
  restorePanes({});
  if (revealLast && !selectLast && !mobile) $('.results .gridrow.active')?.scrollIntoView({ block: 'nearest' });
  loadDetail();
  stamp();
}
function fitDashboard(grid) {
  const aside = grid.querySelector('.aside');
  if (aside) fitOverview(aside, grid.clientHeight);
}
