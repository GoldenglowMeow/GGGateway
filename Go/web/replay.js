'use strict';

function replayWindow(expiresAt, now = Date.now() + replayClockOffset) {
  if (!expiresAt || expiresAt - now > 300000) return '5 分钟内，仅向下一条符合条件的请求回放一次。';
  return '原记录将在 ' + replayClock({ until: expiresAt }) + ' 后过期，过期前仅向下一条符合条件的请求回放一次。';
}
function checkReplayExpiry(now) {
  const box = $('#rpDialog[open]');
  const expiresAt = Number(box?.dataset.expiresAt);
  if (!expiresAt || expiresAt - now > 300000) return;
  if (expiresAt <= now) {
    box.close();
    toast('原记录已过期');
  } else if (!box.querySelector('[data-replay-until]')) {
    box.querySelector('.rpNote').innerHTML = replayWindow(expiresAt, now);
  }
}
function replayDialog(record, pending, excerpt = '', current = false) {
  const box = $('#rpDialog');
  const title = current ? '待回放响应' : '回放响应';
  const delivery = { sync: '非流式', sse: '流式（SSE）', jsonStream: '流式（JSON 流）' };
  const time = clock(record.time);
  const close = ico('replayClose', 'close', '关闭', 18);
  const summary = '<div class="rpExcerpt"><div class="growrow"><b>返回客户端</b><small>' +
    time + '</small></div><p>' + esc(excerpt || (record.tool ? '工具调用' : record.model)) + '</p></div>';
  const fields = kv('API Key', esc(record.key)) + kv('模型', '<span class="mono">' + esc(record.model) + '</span>') +
    kv('协议', esc(record.protocol)) + kv('返回方式', delivery[record.delivery]);
  const actions = current
    ? act('replayCancel:' + record.token, '取消回放', 'btn') + act('replaySource:' + record.id, '查看原记录', 'soft')
    : act('replayClose', '取消', 'btn') + act('replayConfirm', pending ? '确认替换' : '确认回放', 'soft');
  box.dataset.source = record.id;
  box.dataset.expected = pending?.token || '';
  box.dataset.tool = String(!!record.tool);
  box.dataset.current = String(current);
  box.dataset.expiresAt = current ? '' : record.expiresAt || '';
  box.innerHTML = '<div class="sheethead"><h2 id="rpHeading">' + title + '</h2>' + (!phone() || current ? close : '') +
    '</div><div class="dialogBody">' + summary + '<div class="rpMeta">' + fields + '</div><p class="rpNote">' +
    (current ? '剩余 ' + replayClock(record) + '，等待下一条匹配的请求。' : replayWindow(record.expiresAt)) + '</p>' +
    (record.tool ? '<p class="note">响应包含工具调用，客户端可能再次执行。</p>' : '') +
    (!current && pending ? '<p class="note">将替换 ' + clock(pending.time) + ' 的待回放响应。</p>' : '') +
    '</div><div class="dialogActions">' + actions + '</div>';
  box.showModal();
  box.onclose = () => { if (!box.open) box.replaceChildren(); };
}

// Patch the controls in place, including the cached desktop reader. Its large
// body panes can contain open disclosures, a text selection and search hits.
function syncReplayElements(root) {
  for (const el of root.querySelectorAll('[data-replay-id]'))
    patchElement(el, replayButton(el.dataset.replayId));
  for (const el of root.querySelectorAll('[data-replay-mark]')) {
    if (el.dataset.replayMark === state.replay?.id || el.classList.contains('pink'))
      patchElement(el, replayMarkFor(el.dataset.replayMark, el.dataset.saved));
  }
}

function syncReplayControls(changed, receiving) {
  if (changed) {
    const box = $('#rpDialog');
    const t = state.replay;
    if (box.open && box.dataset.expected !== (t?.token || '')) {
      box.close();
      if (!replayPendingRequest) toast('待回放响应已变更');
    } else if (box.open && box.dataset.current === 'true' && t) {
      patchElement(box.querySelector('.rpMeta .kv'), kv('API Key', esc(t.key)));
      patchElement(box.querySelector('[data-replay-until]'), replayClock(t));
    }
    patchElement($('#root [data-replay-status]'), replayStatus());
    syncReplayElements($('#root'));
    syncReplayElements($('#viewer'));
  }
  if (receiving) {
    const summary = $('#root .callSummary');
    const record = summary && eventByID(active);
    if (record) patchElement(summary, callSummary(record));
  }
}

let replayPendingRequest = false;
async function replayCommand(op, id) {
  const box = $('#rpDialog');
  if (op === 'replayClose') return box.close();
  if (replayPendingRequest || (op === 'replayConfirm' && !box.open)) return;
  const step = navStep, screen = page, selected = active, launch = state.launch;
  const sameView = () => state?.launch === launch && step === navStep && screen === page && selected === active;
  if (op === 'replaySource') {
    box.close();
    closeViewer();
    await api('replay', {op:'locate', id});
    if (!sameView()) return;
    resetViewer();
    viewSides.tab = 'response';
    return go('captures', () => { active = id; q = id; detailOn = true; if (phone()) pane = 'request'; });
  }
  replayPendingRequest = true;
  try {
    if (op === 'replayPending' || op === 'replayOpen') {
      const current = op === 'replayPending';
      const source = current ? state.replay?.id : id;
      if (!source) return;
      const reader = $('#viewer').open, expected = state.replay?.token;
      const preview = await api('replay', {op:'preview', id:source});
      if (!sameView() || reader !== $('#viewer').open) return;
      if ((current && preview.pending?.id !== source) ||
          (state.replay?.token !== expected && state.replay?.token !== preview.pending?.token))
        return toast('待回放响应已变更');
      const pending = preview.pending?.id === source;
      return replayDialog(pending ? preview.pending : preview.record, preview.pending, preview.excerpt, pending);
    }
    const cmd = op === 'replayConfirm'
      ? {op:'arm', id:box.dataset.source, token:box.dataset.expected, confirmTool:box.dataset.tool==='true'}
      : op === 'replayStop' ? {op:'stop', id} : {op:'cancel', token:id};
    await api('replay', cmd);
    box.close();
    await refresh();
  } finally {
    replayPendingRequest = false;
  }
}
