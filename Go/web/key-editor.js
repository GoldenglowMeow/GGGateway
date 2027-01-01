'use strict';

function nextKeyName(keys) {
  const names = new Set(keys.map(k => k.label));
  let n = keys.length + 1;
  while (names.has('API Key ' + n)) n++;
  return 'API Key ' + n;
}

function keyEditorError(keys, current, name, value) {
  if (!name) return '请填写名称';
  if (new TextEncoder().encode(name).length > 120) return '名称过长，请缩短后重试';
  if (keys.some(k => k !== current && k.label === name)) return '该名称已被使用';
  if (value.length > 512) return 'API Key 最多 512 个字符';
  if (/[^!-~]/.test(value)) return 'API Key 只能使用英文字母、数字和英文符号，不能包含空格';
  if (value && keys.some(k => k !== current && k.value === value)) return '该 API Key 已存在';
  return '';
}

// Keep the editor independent of the settings draft until the user confirms.
// Saved secrets are only retrieved on an explicit show/copy action.
function openKeyEditor(index) {
  const dialog = $('#keyEditor');
  if (saving || dialog.open) return;
  const keys = prefs.keys, current = keys[index];
  const savedKey = !!current?.id;
  const draft = current || { label: nextKeyName(keys), value: '', enabled: true };
  const button = (action, glyph, label) =>
    `<button type="button" class="iconbtn" data-key="${action}" title="${label}" aria-label="${label}">${icon(glyph, 18)}</button>`;
  dialog.innerHTML = `<form autocomplete="off">
    <h2 id="keyEditorTitle">${current ? '编辑' : '添加'} API Key</h2>
    ${button('close', 'close', '关闭')}
    <div class="keyFields">
      <label for="keyName">名称</label>
      <input id="keyName" autocomplete="off" placeholder="输入名称" spellcheck="false">
      <div class="keyFieldTitle">
        <label for="keyValue">API Key</label>
        <button type="button" class="prefButton" data-key="undo" hidden>${icon('retry', 15)}撤销生成</button>
        <button type="button" class="prefButton emphasis" data-key="generate">${icon('refresh', 15)}随机生成</button>
      </div>
      <div class="keyEntry">
        <input id="keyValue" class="mono" type="password" autocomplete="off" autocapitalize="off"
          autocorrect="off" spellcheck="false" aria-describedby="keyHint keyError" autofocus
          placeholder="${savedKey ? esc(current.mask) : '输入自定义 API Key'}">
        ${button('show', 'eye', '显示 API Key')}${button('copy', 'copy', '复制 API Key')}
      </div>
      <p id="keyHint">可使用英文字母、数字和英文符号。</p>
      <p id="keyError" role="alert"></p>
      <p class="keyEffect"></p>
    </div>
    <button type="button" class="btn" data-key="cancel">取消</button>
    <button type="submit" class="primary" disabled>确定</button>
  </form>`;
  const form = dialog.querySelector('form');
  const action = id => form.querySelector(`[data-key="${id}"]`);
  const name = form.querySelector('#keyName'), field = form.querySelector('#keyValue');
  const error = form.querySelector('#keyError'), effect = form.querySelector('.keyEffect');
  const submit = form.querySelector('[type=submit]');
  const reveal = action('show'), generate = action('generate'), undo = action('undo'), copyButton = action('copy');
  const controller = new AbortController();
  let original = '', beforeGenerate = null, pending = false;
  name.value = draft.label;
  field.value = draft.value;

  const value = () => field.value === original ? '' : field.value;
  function validate(failure = '') {
    const key = value(), label = name.value.trim();
    const problem = keyEditorError(keys, current, label, key);
    error.textContent = failure || problem;
    submit.disabled = pending || !!problem || (!savedKey && !key) ||
      (current && label === current.label && key === current.value);
    generate.disabled = reveal.disabled = pending;
    undo.hidden = beforeGenerate == null;
    undo.disabled = pending;
    copyButton.disabled = pending || (!field.value && !savedKey);
    effect.textContent = !savedKey ? '保存设置后，新 API Key 即可使用。' :
      key ? '保存设置后，原 API Key 将失效。' : '留空保留原 API Key。仅修改名称不会影响已有客户端。';
  }
  function show(visible) {
    field.type = visible ? 'text' : 'password';
    reveal.innerHTML = icon(visible ? 'hidden' : 'eye', 18);
    reveal.title = visible ? '隐藏 API Key' : '显示 API Key';
    reveal.setAttribute('aria-label', reveal.title);
  }
  function replace(text) {
    field.value = text;
    validate();
    field.focus({ preventScroll: true });
    field.select();
  }
  async function load(op) {
    const start = field.value;
    let failure = '';
    pending = true;
    validate();
    try {
      const result = await api(op === 'generate' ? 'generate' : 'reveal',
        op === 'generate' ? {} : {id: current.id}, controller.signal);
      if (!dialog.open || !form.isConnected || field.value !== start) return;
      if (op === 'copy') return await copy(result.value, '已复制 API Key');
      if (op === 'generate') beforeGenerate ??= start;
      else {
        original = result.value;
        show(true);
      }
      replace(result.value);
    } catch (e) {
      if (!controller.signal.aborted) failure = e.message || '操作失败，请重试';
    } finally {
      pending = false;
      if (form.isConnected) validate(failure);
    }
  }
  form.oninput = e => {
    if (e.target === field) beforeGenerate = null;
    validate();
  };
  reveal.onclick = () => {
    if (field.type === 'password' && !field.value && savedKey) return load('show');
    show(field.type === 'password');
    if (field.type === 'password' && field.value === original) field.value = '';
  };
  copyButton.onclick = () => {
    if (!field.value) return load('copy');
    run(copy(field.value, value() ? '已复制新 API Key，保存设置后生效' : '已复制 API Key'));
  };
  generate.onclick = () => load('generate');
  undo.onclick = () => {
    const previous = beforeGenerate;
    beforeGenerate = null;
    replace(previous);
  };
  action('cancel').onclick = action('close').onclick = () => dialog.close();
  form.onsubmit = e => {
    e.preventDefault();
    validate();
    if (submit.disabled) return;
    if (prefs.keys !== keys) return toast('设置已变更，请重新打开编辑');
    const item = { ...draft, label: name.value.trim(), value: value() };
    if (current) keys[index] = item;
    else keys.push(item);
    dialog.close();
    paint();
    const edit = findAct('editKey:' + (index ?? keys.length - 1));
    edit?.closest('.keyItem')?.scrollIntoView({block: 'nearest'});
    edit?.focus({preventScroll: true});
  };
  dialog.addEventListener('close', () => {
    controller.abort();
    form.reset();
    form.remove();
  }, {once: true});
  validate();
  dialog.showModal();
  field.select();
}
