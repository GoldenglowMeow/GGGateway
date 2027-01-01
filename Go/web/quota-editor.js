'use strict';

const limitModes = [['fixed', '固定上限'], ['unknown', '未知'], ['off', '不可用']];
const limitMode = ([r, t]) => r == null && t == null ? 'unknown' : r === 0 && t === 0 ? 'off' : 'fixed';
const sameLimit = (a, b) => a && a[0] === b[0] && a[1] === b[1];
const limitValue = (n, unit) => n == null ? '未知' : fmt(n) + unit;
function limitSummary(cap) {
  const mode = limitMode(cap);
  return mode === 'fixed' ? limitValue(cap[0], ' 次') + ' · ' + limitValue(cap[1], ' Token')
    : mode === 'off' ? '不可用' : '未知';
}

function quotaSettings() {
  let modified = 0;
  const rows = prefs.names.map((name, i) => {
    const cap = prefs.caps[i][quotaTier];
    const changed = !sameLimit(cap, restoreQuota(i, quotaTier));
    if (changed) modified++;
    const label = `<span class="limitName"><b class="mono">${esc(name)}</b>${changed ? '<i class="dot" title="已修改" aria-label="已修改"></i>' : ''}</span>`;
    const action = phone() ? icon('right', 16) : `<span class="prefButton">${icon('edit', 14)}编辑上限</span>`;
    return act('limit:' + i, `<span>${label}<small>${limitSummary(cap)}</small></span>${action}`, 'limitRow');
  }).join('');
  const head = `${tierOrder[quotaTier]} · ${fmt(prefs.names.length)} 个模型`;
  const tools = prefButton('capImport', 'importData', '导入配额') + prefButton('capExport', 'copy', '复制为 JSON');
  const picker = seg('quotaTier', tierOrder.map((t, i) => [String(i), t]), String(quotaTier));
  const reset = prefButton('capReset', 'retry', '恢复全部默认', 'destructive', '', Object.keys(capMap()).length ? '' : 'disabled');
  return `<div class="quotaHead">${phone() ? '' : '<h3>模型配额</h3>'}<div class="quotaTools">${tools}</div></div>
    <div class="quotaTierPicker">${picker}</div>
    ${prefGroup(head, rows || '<p class="empty">暂无模型</p>', '', modified ? `<small class="accent">已修改 ${modified}</small>` : '')}
    <div class="quotaReset">${reset}</div>`;
}

let limitDraft = null;
function limitInput(draft) {
  if (draft.mode === 'unknown') return [null, null];
  if (draft.mode === 'off') return [0, 0];
  const values = draft.values.map((text) => {
    const v = text.trim();
    if (!v || v === '-') return null;
    return /^\d+$/.test(v) && Number.isSafeInteger(Number(v)) ? Number(v) : NaN;
  });
  return values.some(Number.isNaN) || limitMode(values) !== 'fixed' ? null : values;
}
function beginLimit(i) {
  const name = prefs.names[i];
  const current = prefs.caps[i][quotaTier];
  const baseline = restoreQuota(i, quotaTier);
  const seed = limitMode(current) === 'fixed' ? current : limitMode(baseline) === 'fixed' ? baseline : [null, null];
  limitDraft = {
    name, level: quotaTier, current, baseline, mode: limitMode(current),
    values: seed.map(v => String(v ?? '')), stage: !phone() || dirty(), version: saved.version,
  };
}
function limitEditor() {
  const { name, level, mode, values, baseline, stage } = limitDraft;
  const button = prefButton('limitSave', '', stage ? '应用' : '保存', 'emphasis', '', 'disabled');
  const cancel = prefButton('limitCancel', '', '取消');
  const title = '<h2 id="limitTitle">编辑上限</h2>';
  const head = phone() ? cancel + title + button : title + ico('limitCancel', 'close', '关闭');
  const field = (label, i) => `<label class="limitField"><span>${label}${i ? ' <small id="tokenEstimate"></small>' : ''}</span>
    <input type="text" inputmode="numeric" autocomplete="off" data-limit="${i}" value="${esc(values[i])}" placeholder="未知"></label>`;
  return `<div class="limitTop">${head}</div>
    <div class="limitBody">
      <div class="limitModel"><b class="mono">${esc(name)}</b>${tier(tierOrder[level])}</div>
      ${seg('limitMode', limitModes, mode)}
      <div class="panel limitFields" ${mode === 'fixed' ? '' : 'hidden'}>${field('每日次数', 0)}${field('每日 Token', 1)}</div>
      <p class="limitHint">默认值　${limitSummary(baseline)}</p>
      <p class="limitHint limitError" role="status" hidden></p>
      <div class="limitRevert">${prefButton('limitDefault', 'retry', '恢复默认')}</div>
      ${stage ? '<p class="limitHint">应用后，请在设置中保存更改。</p>' : ''}
    </div>
    ${phone() ? '' : `<div class="limitFoot">${cancel}${button}</div>`}`;
}
function updateLimitEditor() {
  if (!limitDraft) return;
  const dialog = $('#limitEditor');
  const parsed = limitInput(limitDraft);
  const changedTokens = parsed && parsed[1] !== limitDraft.current[1] && limitDraft.mode === 'fixed';
  dialog.querySelector('#tokenEstimate').textContent = changedTokens ? approxTokens(parsed[1]) : '';
  const submit = dialog.querySelector('[data-action="limitSave"]');
  submit.disabled = saving || !parsed || sameLimit(parsed, limitDraft.current);
  dialog.querySelector('.limitRevert').hidden = !!sameLimit(parsed, limitDraft.baseline);
  const message = dialog.querySelector('.limitError');
  message.hidden = !!parsed;
  if (!parsed) {
    const [r,t] = limitDraft.values.map(v => v.trim());
    message.textContent = [r,t].every(v => v === '-' || !v) ? '请至少填写一项，或选择「未知」。'
      : [r,t].every(v => /^0+$/.test(v)) ? '两项均为 0 时，请选择「不可用」。' : '请输入有效的非负整数。';
  }
}
function drawLimitEditor() {
  const dialog = $('#limitEditor');
  dialog.innerHTML = limitEditor();
  updateLimitEditor();
}
function closeLimitEditor() {
  const dialog = $('#limitEditor');
  if (dialog.open) dialog.close();
  dialog.replaceChildren();
  limitDraft = null;
}
async function handleLimit(op, v) {
  if (saving) return;
  const dialog = $('#limitEditor');
  if (op === 'limit') {
    beginLimit(Number(v));
    drawLimitEditor();
    dialog.showModal();
    return;
  }
  const draft = limitDraft;
  if (!draft) return;
  if (op === 'limitCancel') return closeLimitEditor();
  if (op === 'limitMode' || op === 'limitDefault') {
    if (op === 'limitDefault') {
      draft.mode = limitMode(draft.baseline);
      draft.values = draft.baseline.map(n => String(n ?? ''));
    } else draft.mode = v;
    drawLimitEditor();
    return;
  }
  const values = limitInput(draft);
  if (!values || sameLimit(values, draft.current)) return;
  const i = prefs.names.indexOf(draft.name);
  if (i < 0 || draft.version !== saved.version) return toast('设置已变更，请重新打开编辑。');
  if (draft.stage || dirty()) {
    prefs.caps[i][draft.level] = values;
    closeLimitEditor();
    paint();
    return;
  }
  // With no pending edits on mobile, save only the quota being edited.
  const quota = capMap();
  const level = tierOrder[draft.level];
  quota[level] ??= {};
  if (sameLimit(values, draft.baseline)) delete quota[level][draft.name];
  else quota[level][draft.name] = { maxRequests: values[0] ?? -1, maxTokens: values[1] ?? -1 };
  saving = true;
  dialog.inert = true;
  try {
    await api('preferences', { version: draft.version, quota });
    closeLimitEditor();
    await refresh(true, true);
    toast('已保存');
  } finally {
    saving = false;
    dialog.inert = false;
  }
}
$('#limitEditor').addEventListener('input', (e) => {
  if (!limitDraft || e.target.dataset.limit == null) return;
  limitDraft.values[Number(e.target.dataset.limit)] = e.target.value;
  updateLimitEditor();
});
$('#limitEditor').addEventListener('cancel', (e) => {
  e.preventDefault();
  if (!saving) closeLimitEditor();
});
$('#limitEditor').addEventListener('click', (e) => {
  if (saving || phone() || e.target !== e.currentTarget) return;
  const rect = e.currentTarget.getBoundingClientRect();
  if (e.clientX < rect.left || e.clientX > rect.right || e.clientY < rect.top || e.clientY > rect.bottom)
    closeLimitEditor();
});
narrow.addEventListener('change', () => {
  if ($('#limitEditor').open && limitDraft) drawLimitEditor();
});
