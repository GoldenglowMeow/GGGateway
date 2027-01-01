'use strict';
const configGroups = [
  ['服务与运行', [
    ['server', '服务与接入', 'server'],
    ['keys', 'API Key 管理', 'key'],
    ['signing', '签名设置', 'bolt'],
    ['retry', '重试与冷却', 'retry'],
    ['quota', '模型配额', 'usageBars'],
  ]],
  ['数据', [
    ['calls', '调用记录', 'records'],
    ['logs', '运行日志', 'terminal'],
    ['captures', '请求与响应', 'arrows'],
  ]],
  ['通用', [
    ['display', '外观', 'paintBrush'],
    ['about', '诊断与关于', 'info'],
  ]],
];
const configs = configGroups.flatMap(([, items]) => items);
const customRetryLimits = new Set();
const appearances = [['system', '跟随系统', 'device'], ['light', '浅色', 'sun'], ['dark', '深色', 'moon']];
const configTitle = (k) => (k === 'about' && phone() ? '关于' : configs.find(([key]) => key === k)?.[1] || '设置');
const clearTarget = (kind) => (kind === 'captures' ? '请求和响应数据' : storeKinds[kind]);
const storeKinds = { calls: '调用记录', captures: '请求与响应', logs: '运行日志' };
const clone = (v) => JSON.parse(JSON.stringify(v));

let saved,
  prefs,
  quotaTier = 0,
  diagnostic = null,
  diagnosing = false,
  editingLanName = false,
  previousLanName = '',
  changingPassword = false,
  saving = false;
function capArray(cap) {
  return [cap?.maxRequests >= 0 ? cap.maxRequests : null, cap?.maxTokens >= 0 ? cap.maxTokens : null];
}
function capMap(all = false) {
  const result = {};
  prefs.names.forEach((name, i) =>
    tierOrder.forEach((t, j) => {
      const def = capArray(state.builtInQuota[t]?.[name]);
      const [r, n] = prefs.caps[i][j];
      if (all || r !== def[0] || n !== def[1]) {
        result[t] ??= {};
        result[t][name] = { maxRequests: r ?? -1, maxTokens: n ?? -1 };
      }
    }),
  );
  return result;
}
function updateSettings(v, force = false) {
  if (
    !force &&
    saved &&
    (dirty() || (saved.version === v.settingsVersion && saved.autoStart === v.autoStart &&
      saved.names?.join() === capNames(v).join()))
  )
    return;
  const names = capNames(v);
  saved = {
    ...v.options,
    modelListing: v.options.modelListing || { thinking: false, search: false, combined: false },
    autoStart: v.autoStart,
    tunnelToken: null,
    proxy: v.privateProxy ? '' : v.options.proxy,
    clearProxy: false,
    version: v.settingsVersion,
    names,
    keys: v.keys.map((k) => ({
      id: k.id,
      label: k.name,
      enabled: k.enabled,
      mask: v.keyMasks[k.id],
      value: '',
    })),
    caps: names.map((name) => tierOrder.map((t) => capArray(v.quota[t]?.[name]))),
  };
  editingLanName = false;
  customRetryLimits.clear();
  prefs = clone(saved);
}
function capNames(v) {
  return Array.from(
    new Set([
      ...v.models.map((m) => 'pg-' + m.name),
      ...Object.values(v.quota).flatMap((rows) => Object.keys(rows)),
    ]),
  );
}
const systemTheme = matchMedia('(prefers-color-scheme: dark)');
let appearance = 'system';
function appearanceMenu() {
  const choices = appearances.map(([id, name, glyph]) => {
    const active = id === appearance;
    return act('appearance:' + id, icon(glyph, 16) + esc(name) + (active ? icon('check', 15) : ''),
      'menuLine', '', `role="menuitemradio" aria-checked="${active}" tabindex="${active ? 0 : -1}"`);
  }).join('');
  popupAt('theme', `<div class="appearanceMenu" role="menu" aria-label="界面主题">${choices}</div>`);
}
const dirty = () => !!prefs && JSON.stringify(prefs) !== JSON.stringify(saved);
const consolePortFor = (options) =>
  state.fixedAdminPort || (options.dualPort ? options.adminPort : options.port);
const independentPanel = () => !!globalThis.ggPanel || !!state.recoveryConsole;
const movesConsole = () => !independentPanel() && consolePortFor(prefs) !== consolePortFor(saved);
const optionalWeb = () => state.desktopPanel && !state.fixedAdminPort;
const sharedPort = (options) => consolePortFor(options) === options.port;
// Use the latest announced instance even while editing defers the form patch.
const settingsRun = () => typeof queuedState !== 'undefined' && queuedState?.runId != null
  ? queuedState.runId : state.runId;
const needRestart = () =>
  !!settingsRun() && ['port', 'lan', 'ipv6', 'proxy', 'clearProxy'].some((k) => prefs[k] !== saved[k]);

// Match the saved masks from stateParts, including short keys with a generated prefix.
function maskedApiKey(value) {
  const prefix = value.startsWith('gemini-') ? 'gemini-' : '';
  return prefix + (value.length - prefix.length > 12 ? '••••••' + value.slice(-4) : '••••••••');
}
async function copyApiKey(k, message = '已复制 API Key') {
  if (!k) return toast('未设置 API Key');
  if (k.value) return copy(k.value, '已复制新 API Key，保存设置后生效');
  return copy((await api('reveal', { id: k.id })).value, message);
}
function prefAccess(path, value) {
  const keys = path.split('.'),
    key = keys.pop(),
    obj = keys.reduce((v, k) => v[k], prefs);
  if (value !== undefined) obj[key] = value;
  return obj[key];
}
const approxTokens = (n) =>
  n >= 1000
    ? '≈ ' + new Intl.NumberFormat('en-US', { notation: 'compact', maximumFractionDigits: 2 }).format(n)
    : '';
function numberRow(name, key, min, max, unit = '', unitPicker = '') {
  const id = 'number-' + key.replaceAll('.', '-');
  const range = min + '–' + max + (unit ? ' ' + unit : '');
  const message = name + '应为整数，范围为 ' + range;
  return kv(
    `<label for="${id}">${name}</label><small class="numberRange" id="${id}-range">${range}</small>`,
    `<span class="numField">
      <input id="${id}" type="number" required step="1" inputmode="numeric" min="${min}" max="${max}"
        value="${prefAccess(key) ?? ''}" data-pref="${key}" aria-describedby="${id}-range" title="${message}">
      ${unit && !unitPicker ? `<small>${unit}</small>` : ''}
    </span>${unitPicker}`,
  );
}
function finishNumberEdit(input) {
  if (input.validity.valid) {
    input.defaultValue = input.value;
    return;
  }
  input.value = input.defaultValue;
  input.setCustomValidity('');
  toast(input.title);
}
function togglePref(name, k) {
  return kv(
    name,
    state.docker && ['lan', 'ipv6'].includes(k)
      ? prefAccess(k)
        ? '已启用'
        : '已关闭'
      : toggle('setting:' + k, !!prefAccess(k), name),
  );
}
const explain = (s) => '<p class="desc">' + s + '</p>';

const prefButton = (cmd, glyph, label, style = '', title = '', attrs = '') =>
  act(cmd, (glyph ? icon(glyph, 16) : '') + esc(label), 'prefButton ' + style, title, attrs);

function prefGroup(title, body, hint = '', action = '') {
  return `<div class="settingGroup">
    ${title || action ? `<div class="prefHeading"><h3>${esc(title)}</h3>${action}</div>` : ''}
    <div class="panel prefSurface">${body}</div>
    ${hint ? explain(hint) : ''}
  </div>`;
}

function diskUsage(k) {
  const { bytes = 0 } = state.sizes[k] || {};
  const mb = prefs[k].mb;
  const pct = Math.min(100, bytes * 100 / (Math.max(1, mb) * 1048576));
  const tone = pct >= 95 ? 'full' : pct >= 80 ? 'near' : '';
  return `<div class="diskUsage" data-usage="${k}">
    ${kv('已占用', captureSize(bytes) + ' / ' + fmt(mb) + ' MB')}
    <div class="diskBar ${tone}" aria-hidden="true">${bytes ? `<i style="width:${Math.max(pct, 1.5)}%"></i>` : ''}</div></div>`;
}
function storeCard(k) {
  const cfg = prefs[k];
  const size = state.sizes[k] || { count: 0, bytes: 0 };
  const hourly = k === 'captures' && cfg.hours > 0;
  const unit = k === 'captures'
    ? drop('retention', '保留单位', [['days', '天'], ['hours', '小时']], hourly ? 'hours' : 'days')
    : '';
  const fields = cfg.enabled
    ? numberRow('保留时间', k + (hourly ? '.hours' : '.days'), 1, hourly ? 8760 : 365, hourly ? '小时' : '天', unit) +
      numberRow('存储上限', k + '.mb', 1, 8192, 'MB')
    : '';
  const name = storeKinds[k];
  const policy = togglePref((k === 'captures' ? '保存' : '保留') + name, k + '.enabled') +
    (k === 'captures' && cfg.enabled ? togglePref('客户端断开后继续接收', 'keepReceiving') : '') +
    (fields ? `<div class="storageFields">${fields}</div>` : '');
  const clear = prefButton('erase:' + k, 'trash', '清空' + clearTarget(k), 'destructive', '',
    k === 'captures' && !size.count ? 'disabled' : '');
  const summary = fmt(size.count) + ' 条';
  const note = (k === 'captures' ? '开启后会保存请求与响应的原始内容。' : '关闭后，新记录仅在本次运行期间保留。') +
    '超出保留时间或存储上限时，会自动清理旧记录。' +
    (k === 'captures' && cfg.enabled ? '<br>开启继续接收后，仅接收已发出的请求，最多 10 分钟，仍可能消耗额度。客户端主动停止也可能触发。' : '');
  if (phone()) return prefGroup('保存策略', policy, note) +
    prefGroup('存储占用', `<div class="storageUsage">${kv('已保存', summary)}${diskUsage(k)}</div>
      <div class="storageClear">${clear}</div>`);
  return prefGroup(name, policy + `<div class="storageInfo"><div>
    <small>已保存 ${summary}</small>${diskUsage(k)}</div>${clear}</div>`, note);
}

function keySettings() {
  const add = prefButton('newKey', 'plus', '添加 API Key', 'emphasis');
  const originals = new Map(saved.keys.map(k => [k.id, k]));
  const keys = prefs.keys.map((k, i) => {
    const original = originals.get(k.id);
    const pending = !original || k.value || original.label !== k.label || original.enabled !== k.enabled;
    const mask = k.value ? maskedApiKey(k.value) : k.mask;
    return `<div class="keyItem">
      <div class="keyIdentity">
        <div class="keyName"><b>${esc(k.label)}</b>${pending ? badge('待保存', 'pink') : ''}</div>
        <code class="mono">${esc(mask)}</code>
      </div>
      ${toggle('setting:keys.' + i + '.enabled', k.enabled, '启用 ' + k.label)}
      <div class="keyActions">
        ${prefButton('copyKey:' + i, 'copy', '复制', '', k.value ? '复制待保存的 API Key' : '复制 API Key')}
        ${prefButton('editKey:' + i, 'edit', '编辑', 'emphasis', '编辑 API Key', 'aria-haspopup="dialog"')}
        ${prefButton('delKey:' + i, 'trash', '删除', 'destructive', '删除 API Key')}
      </div>
    </div>`;
  }).join('');
  return prefGroup(phone() ? 'API Key' : 'API Key 管理',
    keys + (phone() || !keys ? `<div class="addKey">${add}</div>` : ''),
    '至少保留一个已启用的 API Key。修改后，点击「保存」生效。', phone() || !keys ? '' : add);
}

const lanNameWarning = '使用 1–63 个英文字母、数字或连字符，首尾不能是连字符。';
const validLanName = name => /^[a-zA-Z0-9](?:[a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?$/.test(name ?? '');
function lanNameSettings() {
  if (!prefs.lan) return '';
  const row = kv('局域网域名（mDNS）<small class="settingHint">允许局域网内的设备通过 .local 域名访问服务</small>',
    toggle('setting:mdns', prefs.mdns, '局域网域名（mDNS）'));
  if (!prefs.mdns) return row;
  const withDomain = content => `<div class="mdnsSettings">${row}${content}</div>`;
  const name = lanName(prefs);
  if (!editingLanName) {
    const active = state.options.lan && state.options.mdns && name === lanName();
    const hint = active && (running || state.starting) ? mdnsHint() : running ? '保存后生效' : '';
    const note = hint ? `<small class="settingHint${active && mdnsError() ? ' mdnsError' : ''}">${hint}</small>` : '';
    return withDomain(`<div class="mdnsField"><div class="kv"><span>域名</span>
      <span><span class="mono nowrap" title="${esc(name)}">${esc(name)}</span>
      ${prefButton('editLanName', 'edit', '编辑', 'emphasis', '编辑局域网域名')}</span></div>${note}</div>`);
  }
  const value = prefs.mdnsName === '' ? state.mdnsDefault : prefs.mdnsName ?? '';
  return withDomain(`<div class="mdnsEdit"><label for="lanHost">域名</label>
    <div class="mdnsInput"><input data-pref="mdnsName" id="lanHost" value="${esc(value)}"
      spellcheck="false" autocapitalize="off" autocomplete="off" aria-describedby="lanNameHelp" required><span>.local</span></div>
    <div class="mdnsActions">${prefButton('resetLanName', '', '恢复默认')}
      ${prefButton('cancelLanName', '', '取消')}</div>
    <small id="lanNameHelp" class="${validLanName(value) ? 'muted' : 'neg'}">${lanNameWarning}</small></div>`);
}

function managementPasswordRow() {
  const source = state.adminPasswordSource;
  return kv('管理密码', source === 'local'
    ? prefButton('changePassword', 'edit', '修改', 'emphasis', '修改管理密码')
    : '<small>' + (source === 'file' ? '由外部文件指定' : source === 'env' ? '由环境变量指定' : '由外部配置指定') + '</small>');
}

function webSettings() {
  const pinned = !!state.fixedAdminPort;
  const enabled = pinned || prefs.webEnabled;
  let fields = pinned ? kv('启动参数', '已指定监听地址') : togglePref('允许浏览器访问', 'webEnabled');
  let detail = '开启后可通过浏览器登录管理页。Windows 管理面板始终可用。';
  if (enabled) {
    if (!pinned) {
      fields += togglePref('允许局域网访问管理页', 'webLAN') + togglePref('单独设置管理端口', 'dualPort');
      if (prefs.dualPort) fields += numberRow('管理端口', 'adminPort', 1025, 65535);
    }
    const changed = !pinned && (prefs.webEnabled !== saved.webEnabled ||
      prefs.webLAN !== saved.webLAN || consolePortFor(prefs) !== consolePortFor(saved));
    if (changed) {
      fields += kv('本机地址', '<small class="mono">http://127.0.0.1:' + esc(consolePortFor(prefs)) + ' · 保存后生效</small>');
    } else if (state.webFailure) {
      fields += kv('启动失败<small class="neg">' + esc(state.webFailure) + '</small>',
        independentPanel() ? prefButton('retryWeb', 'refresh', '重试') : '');
    } else if (state.webRunning) {
      for (const [label, address] of webAddresses()) {
        fields += kv(label + '<small class="mono lanHint">' + esc(address) + '</small>',
          prefButton('copyWebAddress:' + label, 'copy', '复制', '', '复制' + label));
      }
    }
    fields += managementPasswordRow();
    detail = (sharedPort(prefs) ? '与 API 共用端口。' : '') +
      '停止 API 后仍可使用管理密码登录管理页。' + (pinned ? '' : '管理页和 API 的局域网权限分别设置。');
  }
  return prefGroup('Web 管理', fields, detail);
}

function webAddresses() {
  const port = state.consolePort;
  if (!port) return [];
  const hosts = [['本机地址', state.webHost || '127.0.0.1']];
  if (!state.fixedAdminPort && state.options.webLAN && state.lanIP)
    hosts.push(['局域网地址', state.lanIP]);
  return hosts.map(([label, host]) => [label, 'http://' + host + ':' + port]);
}

function portSettings() {
  const pinned = !!state.fixedAdminPort;
  const shared = pinned ? sharedPort(prefs) : !prefs.dualPort;
  let fields = pinned ? kv('端口模式', shared ? '单端口' : '双端口') : togglePref('双端口模式', 'dualPort');
  if (state.desktopPanel) fields = '';
  const portName = shared && !state.desktopPanel ? '服务端口' : 'API 服务端口';
  fields += state.docker ? kv(portName, String(prefs.port)) : numberRow(portName, 'port', 1025, 65535);
  if (!shared && !state.desktopPanel)
    fields += pinned ? kv('控制台端口', String(state.fixedAdminPort)) : numberRow('控制台端口', 'adminPort', 1025, 65535);
  if (!state.desktopPanel) fields += managementPasswordRow();
  if (!state.docker) {
    const address = running && state.lanIP && prefs.lan && state.options.lan && state.options.port === prefs.port
      ? `<small class="mono lanHint">${esc(lanURL())}</small>` : '';
    fields += kv('允许局域网访问' + address, toggle('setting:lan', prefs.lan, '允许局域网访问')) +
      lanNameSettings() + togglePref('兼容 localhost 访问', 'ipv6');
  }
  fields += togglePref('兼容非标准请求路径', 'compatibleRoutes');
  if (typeof state.autoStart === 'boolean') {
    fields += kv('开机自动启动<small class="settingHint">' + esc(state.autoStartError || '登录 Windows 后在后台启动服务') + '</small>',
      toggle('setting:autoStart', !!prefs.autoStart, '开机自动启动'));
  } else if (state.autoStartError) {
    fields += kv('开机自动启动', '<small>' + esc(state.autoStartError) + '</small>');
  }
  if (state.desktopPanel) return prefGroup(phone() ? '本地服务' : '服务与接入', fields,
    '局域网访问仅开放 API。路径兼容可处理多填或漏填的 /v1、/v1beta 前缀。') + webSettings();
  let detail = shared
    ? '控制台和 API 共用一个端口。' + (prefs.lan && prefs.mdns ? '停止 API 后域名会停用，仍可通过 IP 打开控制台。' : '停止 API 后仍可打开控制台。')
    : '控制台与 API 分别监听，停止 API 不影响控制台。';
  if (state.docker) detail += '端口模式和宿主机端口映射由 Docker 配置决定。';
  else if (pinned) detail += '控制台端口由启动参数指定。';
  else detail += shared
    ? '开启局域网访问后，其他设备也可通过管理密码登录控制台。'
    : '局域网访问只开放 API，控制台仅在本机监听。';
  return prefGroup(phone() ? '本地服务' : '服务与接入', fields,
    detail + '路径兼容可处理多填或漏填的 /v1、/v1beta 前缀。');
}

function modelListSettings() {
  const { thinking, search } = prefs.modelListing;
  return prefGroup('模型列表',
    togglePref('列出思考档位后缀', 'modelListing.thinking') +
    togglePref('列出 Google 搜索后缀', 'modelListing.search') +
    (thinking && search ? togglePref('列出组合后缀', 'modelListing.combined') : ''),
    '仅影响客户端拉取的模型列表。关闭后仍可手动使用后缀。');
}

function streamSettings() {
  const scope = prefs.preHeaderHeartbeat;
  const choices = [
    ['tunnel', phone() ? '仅内置隧道' : '仅内置 Cloudflare Tunnel'],
    ['all', '所有流式请求'],
    ['off', '关闭'],
  ];
  const source = scope === 'all' ? '包括本机、局域网、反向代理和内置隧道。'
    : phone() ? '仅适用于内置 Cloudflare Tunnel。' : '';
  const hint = (scope === 'off' ? '等待首包期间不发送心跳。'
    : source + '等待首包满 100 秒时发送心跳，之后每 25 秒一次。发出心跳后，HTTP 状态码固定为 200，后续错误通过流内返回。') +
    'SSE 使用注释保活，Gemini JSON 流使用空文本分片。';
  return prefGroup('流式响应',
    kv('流式空闲心跳<small class="settingHint">首包后，空闲时每 25 秒发送一次</small>',
      toggle('setting:heartbeat', !!prefs.heartbeat, '流式空闲心跳')) +
    kv('首包前保活', drop('preHeaderHeartbeat', '首包前保活', choices, scope)), hint);
}

function changeAdminPassword() {
  if (changingPassword || state.adminPasswordSource !== 'local') return;
  const box = $('#passwordEditor');
  box.innerHTML = `<form>
    <div class="sheethead"><h2 id="passwordTitle">修改管理密码</h2>
      <button type="button" class="iconbtn" aria-label="关闭" data-close>${icon('close',17)}</button>
    </div>
    <div class="dialogBody form">
      <label>新密码<input type="password" name="password" autofocus required autocomplete="new-password" placeholder="12 到 256 位"></label>
      <label>确认新密码<input type="password" name="confirm" required autocomplete="new-password" placeholder="再次输入新密码"></label>
      <p class="desc">保存后立即生效。当前页面保持登录，其他页面需要重新登录。</p>
      <p role="alert"></p>
    </div>
    <div class="dialogActions"><button type="button" class="btn" data-close>取消</button>
      <button type="submit" class="primary" disabled>保存</button></div>
  </form>`;
  const form = box.querySelector('form');
  const {password, confirm} = form.elements;
  const error = form.querySelector('[role="alert"]');
  const save = form.querySelector('[type="submit"]');
  const validate = (checkMatch = false) => {
    const value = password.value;
    const length = [...value].length;
    const message = value && (length < 12 || length > 256) ? '管理密码长度应为 12 到 256 位' :
      value.trim() !== value || /\p{Cc}/u.test(value) ? '管理密码首尾不能有空格，也不能包含控制字符' :
      value === access ? '新密码与当前密码相同' :
      checkMatch && confirm.value && confirm.value !== value ? '两次输入的密码不一致' : '';
    error.textContent = message;
    save.disabled = changingPassword || !!message || !value || !confirm.value;
    return !save.disabled;
  };
  form.oninput = () => validate();
  for (const cancel of form.querySelectorAll('[data-close]'))
    cancel.onclick = () => { if (!changingPassword) box.close(); };
  box.oncancel = (e) => { if (changingPassword) e.preventDefault(); };
  box.onclose = () => { form.reset(); form.remove(); };
  form.onsubmit = async (e) => {
    e.preventDefault();
    if (!validate(true)) return;
    const next = password.value, previous = access;
    changingPassword = true;
    suspendUpdates();
    for (const field of form.elements) field.disabled = true;
    try {
      await api('password', {password: next});
      if (access !== previous) return;
      if (!globalThis.ggPanel) {
        access = next;
        sessionStorage.setItem('gg.token', next);
      }
      box.close();
      toast('管理密码已修改');
    } catch (err) {
      if (access === previous) error.textContent = err.message || '修改失败，请重试';
    } finally {
      changingPassword = false;
      for (const field of form.elements) field.disabled = false;
      resumeUpdates();
    }
  };
  box.showModal();
}

function proxySettings() {
  const input = `<input class="wideInput" aria-label="上游代理" autocomplete="off" type="password"
    placeholder="${state.privateProxy && !prefs.clearProxy ? '已设置，留空保留' : '跟随环境变量'}" data-pref="proxy" value="${esc(prefs.proxy)}">`;
  const remove = state.privateProxy ? togglePref('移除已保存的代理', 'clearProxy') : '';
  return prefGroup('上游代理', `<div class="proxyFields">${kv('代理地址', input)}${remove}</div>`,
    '支持 HTTP、HTTPS 和 SOCKS5，输入 direct 可直连。修改代理会重启正在运行的 API 服务。');
}

function diagnosticGroup() {
  const action = prefButton('diagnose', 'pulse', diagnosing ? '检查中…' : diagnostic ? '重新检查' : '开始检查',
    'emphasis', '', diagnosing ? 'disabled' : '');
  const summary = diagnosing ? '正在检查本地运行环境…'
    : diagnostic ? `上次检查 <time>${esc(when(diagnostic.time))}</time>` : '检查存储、浏览器、账号和服务状态。';
  let result = '';
  if (diagnostic?.error) {
    result = `<div class="diagnosticError" role="alert">${icon('failure', 17)}<span>检查失败，${esc(diagnostic.error)}</span></div>`;
  } else if (diagnostic) {
    const data = diagnostic.data;
    const keys = new Set(['存储', '可用账号', 'API 服务', '上游', '浏览器', '启动方式', ...Object.keys(data)]);
    const rows = [...keys].filter(k => Object.hasOwn(data, k)).map(k => {
      const wide = k === '切换前的浏览器' || String(data[k]).length > 24;
      return `<div${wide ? ' class="wideResult"' : ''}><dt>${esc(k)}</dt><dd>${esc(data[k])}</dd></div>`;
    });
    result = `<dl class="diagnosticResults" aria-label="诊断结果">${rows.join('')}</dl>`;
  }
  return prefGroup('运行诊断', `<div class="diagnosticPanel" aria-live="polite" aria-busy="${diagnosing}">
    <div class="diagnosticBar"><span>${summary}</span>${action}</div>${result}
  </div>`);
}

let releaseInfo = null, releaseTask = null, releaseTimer, releaseFailed = false;
function resetReleaseChecks() {
  clearTimeout(releaseTimer);
  releaseTask?.abort();
  releaseTask = releaseInfo = null;
  releaseFailed = false;
}
function releaseLink() {
  return `<a class="prefButton emphasis" target="_blank" rel="noopener noreferrer" href="${esc(releaseInfo.url)}">查看 v${esc(releaseInfo.latest)}</a>`;
}
function releaseNotice() {
  if (!state.options.autoCheckUpdates || !releaseInfo?.url ||
      uiPreference('gg.skipRelease') === releaseInfo.url) return '';
  return `<div class="note updateNotice"><b>GG Gateway 有新版本</b><div class="row">${releaseLink()}${act('skipRelease','跳过此版本','link')}</div></div>`;
}
function updateSettingsGroup() {
  const stateText = releaseTask ? '正在检查…' : releaseFailed ? '检查失败' :
    releaseInfo?.url ? '有新版本' : releaseInfo?.latest ? '已是最新版本' : '检查更新';
  const actions = (releaseInfo?.url ? releaseLink() : '') +
    prefButton('checkRelease', 'refresh', '检查', '', '检查更新', releaseTask ? 'disabled' : '');
  return prefGroup('软件更新', togglePref('自动检查更新', 'autoCheckUpdates') + kv(stateText, actions),
    releaseFailed ? '无法连接 GitHub，请稍后重试。' :
      releaseInfo?.checkedAt ? '上次检查 ' + when(releaseInfo.checkedAt) : '每天检查一次 Go 版正式发布，更新需手动安装。');
}
function scheduleReleaseCheck() {
  clearTimeout(releaseTimer);
  if (!state?.options.autoCheckUpdates || document.hidden || releaseTask) return;
  const delay = Math.max(0, (releaseInfo?.checkedAt || 0) + 86400000 - Date.now());
  releaseTimer = setTimeout(() => checkRelease(false), Math.min(delay, 86400000));
}
async function checkRelease(manual) {
  if (!state || releaseTask || (!manual && (!state.options.autoCheckUpdates || document.hidden))) return;
  const task = releaseTask = new AbortController();
  if (manual) queueView('release');
  try {
    const result = await api('updates', { manual }, task.signal);
    if (task !== releaseTask || !result.latest) return;
    releaseInfo = result;
    releaseFailed = false;
    if (manual && result.url) uiPreference('gg.skipRelease', null);
  } catch {
    if (task === releaseTask) releaseFailed = true;
  } finally {
    if (task === releaseTask) {
      releaseTask = null;
      queueView('release');
      clearTimeout(releaseTimer);
      if (state?.options.autoCheckUpdates)
        releaseTimer = setTimeout(() => checkRelease(false), releaseFailed ? 900000 : 86400000);
    }
  }
}

function settingsContent(k) {
  switch (k) {
    case 'server':
      return portSettings() + streamSettings() + (phone() ? keySettings() : '') + modelListSettings() + (state.tunnel ? tunnelSettings() : '') + proxySettings();
    case 'keys':
      return keySettings();
    case 'signing':
      return prefGroup(phone() ? '签名浏览器' : '签名设置',
        kv('签名模式', '轻量 WAA 桥接') + numberRow('空闲休眠', 'idleMinutes', 0, 1440, '分钟'),
        '空闲达到指定时间后关闭签名浏览器。设为 0 分钟可让浏览器保持运行。');
    case 'retry':
      return retrySettings();
    case 'quota':
      return quotaSettings();
    case 'calls':
    case 'logs':
    case 'captures':
      return storeCard(k);
    case 'display':
      return prefGroup('外观', kv('界面主题', seg('appearance', appearances, appearance)));
    case 'about': {
      const signOut = prefButton('logout', 'exit', '退出控制台', 'destructive');
      const signOutNote = '退出只会结束当前管理会话，不影响本地服务。';
      return prefGroup('版本与运行状态',
        kv('GG Gateway', 'v' + esc(state.version) + ' · ' + esc(state.os) + ' / ' + esc(state.arch)) +
        kv('浏览器', esc(state.browser || '未检测到')) +
        kv('本地服务', stateText(state.starting ? '启动中' : running ? '运行中' : '未运行', running ? 'pos' : 'muted'))) +
        updateSettingsGroup() + diagnosticGroup() +
        (globalThis.ggPanel ? '' : prefGroup('管理会话', `<div class="signOut">${phone() ? '' : explain(signOutNote)}${signOut}</div>`,
          phone() ? signOutNote : ''));
    }
    default:
      return '';
  }
}
function settingsCard(k = selectedSettings) {
  return `<section class="prefsBlock" id="pref-${k}">${settingsContent(k)}</section>`;
}

function saveStatus() {
  $('#rail [data-action="go:settings"]')?.classList.toggle('hasDraft', dirty());
  const el = $('#saveStatus');
  if (!el) return;
  el.hidden = !dirty();
  const message = movesConsole() ? 'move' : needRestart() ? 'restart' : 'save';
  if (!el.hidden && el.dataset.kind !== message) {
    el.dataset.kind = message;
    el.innerHTML =
      '<div class="row grow">' +
      stateText('尚未保存', 'warn') +
      (movesConsole()
        ? '<small>保存后控制台地址将变更</small>'
        : needRestart()
          ? '<small>保存将重启服务</small>'
          : '') +
      '</div>' +
      act('undoPrefs', '撤销', 'btn') +
      act('savePrefs', '保存', 'primary');
  }
}
const saveArea = () => '<div id="saveStatus" hidden></div>';
function settingsSummary(k) {
  switch (k) {
    case 'server':
      if (prefs.tunnelEnabled && state.tunnel)
        return stateText(prefs.port + ' · 隧道' + (state.tunnel.active ? ' ' + state.tunnel.active + '/' + state.tunnel.target : ''), tunnelLabel()[1]);
      return stateText(prefs.port + ' · ' + (prefs.lan ? '局域网' : '仅本机'), running ? 'pos' : 'muted');
    case 'signing':
      return '轻量 WAA 桥接';
    case 'retry':
      return [prefs.retry ? '重试 ' + prefs.retries + ' 次' : '不重试', prefs.retryPolicy.switch ? '自动切号' : '不切号'].join(' · ');
    case 'quota':
      return Object.keys(capMap()).length ? '自定义' : '默认';
    case 'about':
      return releaseInfo?.url ? '有新版本' : 'v' + esc(state.version);
    default: {
      const bytes = state.sizes[k]?.bytes || 0;
      const size = captureSize(bytes);
      if (k === 'captures') return prefs[k].enabled
        ? stateText(bytes ? '已开启 · ' + size : '已开启', 'accent')
        : bytes ? '已关闭 · ' + size : '已关闭';
      return prefs[k].enabled ? size : bytes ? '未保留 · ' + size : '未保留';
    }
  }
}

function settingsMenu() {
  const mobile = phone();
  const group = ([name, items]) => {
    const links = items.map(([k, label, glyph]) => {
      if (mobile && k === 'keys') return '';
      const title = `<span class="prefGlyph">${icon(glyph, 17)}</span><span class="prefName">${esc(configTitle(k))}</span>`;
      if (!mobile) return act('config:' + k, title, 'nav' + (k === selectedSettings ? ' current' : ''));
      if (k === 'display') {
        return `<label class="prefRow chooseTheme">${title}<span class="prefSummary">${appearances.find(([id]) => id === appearance)?.[1] || '跟随系统'}</span>${icon('chevrons', 16)}
          ${drop('appearance', label, appearances, appearance)}</label>`;
      }
      return act('config:' + k, `${title}<span class="prefSummary">${settingsSummary(k)}</span>${icon('right', 16)}`, 'prefRow');
    }).join('');
    return `<section class="prefMenuGroup"><h3>${name}</h3><div class="panel">${links}</div></section>`;
  };
  return `<nav class="prefNav${mobile ? ' settingsHome' : ''}" aria-label="设置分组">${configGroups.map(group).join('')}</nav>`;
}

function settings() {
  if (phone()) return settingsMenu() + saveArea();
  const content = configs.slice(0, -1).map(([k]) => settingsCard(k)).join('');
  return `<div class="configGrid prefsLayout">${settingsMenu()}
    <div class="settingsPane"><div class="settingsStack">${content}
      <div class="settingsEnd">${settingsCard(configs.at(-1)[0])}</div>
    </div>${saveArea()}</div>
  </div>`;
}

function observePrefs() {
  const stack = $('#root .settingsStack');
  if (!stack) return;
  stack.addEventListener('scroll', scrollPrefs, { passive: true });
  scrollPrefs();
}
function scrollPrefs() {
  const stack = $('#root .settingsStack');
  if (!stack) return;
  const threshold = stack.getBoundingClientRect().top + 24;
  let selected = 'server';
  for (const [k] of configs) if ($('#pref-' + k)?.getBoundingClientRect().top <= threshold) selected = k;
  selectedSettings = selected;
  const nav = $('#root .prefNav');
  for (const el of nav.querySelectorAll('button'))
    el.classList.toggle('current', el.dataset.action === 'config:' + selected);
  if (nav.scrollHeight > nav.clientHeight)
    nav.querySelector('.current')?.scrollIntoView({ block: 'nearest' });
}

// Do not send the management credential to an unverified port. In particular,
// the visible origin can be an SSH forward or an unrelated reverse proxy.
function consoleAddressChanged(port, oldPort, localOnly, losingName = false) {
  const key = access;
  const here = new URL(location.origin);
  const local = ['localhost', '127.0.0.1', '[::1]'].includes(here.hostname);
  const direct =
    here.protocol === 'http:' &&
    Number(here.port || 80) === oldPort &&
    (local || here.hostname === state.lanIP || usingLanName());
  if (losingName && state.lanIP) here.hostname = state.lanIP;
  const canOpen = direct && (local || !localOnly) && (!losingName || !!state.lanIP);
  const localAccessOnly = state.remoteConsole && localOnly;
  const heading = losingName ? '控制台地址已更改' : port === oldPort ? '控制台访问范围已更改' : '控制台端口已更改';
  here.port = String(port);
  logout();
  const box = $('#login');
  const message = canOpen
    ? '新地址为 ' + here.origin + '。请使用原管理密码登录。'
    : localAccessOnly
      ? '控制台已切换为仅本机访问。请在运行 GG Gateway 的电脑上打开 http://127.0.0.1:' + port + '。'
      : '控制台现监听端口 ' + port + '。请更新反向代理或 SSH 端口转发，然后重新打开控制台。';
  box.innerHTML =
    '<section class="panel loginCard">' +
    brand('loginMark') +
    '<h1>' +
    heading +
    '</h1><p class="desc">' +
    esc(message) +
    '</p>' +
    '<button class="soft" type="button" id="copyAdmin">复制管理密码</button>' +
    (canOpen ? '<button class="primary" type="button" id="openConsole">打开新控制台</button>' : '') +
    '</section>';
  $('#copyAdmin').onclick = () => copy(key);
  if (canOpen) $('#openConsole').onclick = () => location.replace(here.href);
}

async function commitSettings() {
  if (saving || !dirty()) return;
  if (prefs.lan && prefs.mdns && prefs.mdnsName !== '' && !validLanName(prefs.mdnsName)) {
    $('#lanHost')?.focus();
    return toast(lanNameWarning);
  }
  const invalid = $('[data-pref]:invalid');
  if (invalid) {
    invalid.reportValidity();
    return;
  }
  if (!state.fixedAdminPort && (!optionalWeb() || prefs.webEnabled) && prefs.dualPort && prefs.port === prefs.adminPort)
    return toast('双端口模式下，控制台和 API 需要使用不同的端口');
  if (!prefs.keys.some((k) => k.enabled)) return toast('至少保留一个已启用的 API Key');
  if (prefs.keys.some((k) => !k.label.trim() || (!k.value && !k.id))) return toast('请填写 API Key 和名称');
  const changes = {};
  for (const k of Object.keys(state.options))
    if (JSON.stringify(prefs[k]) !== JSON.stringify(saved[k])) changes[k] = prefs[k];
  if (changes.captures && !changes.captures.hours) changes.captures = { ...changes.captures, hours: 0 };
  if (prefs.clearProxy && prefs.proxy) return toast('请先关闭“移除已保存的代理”，或清空代理地址');
  if (prefs.clearProxy) changes.proxy = '';
  const edit = { version: saved.version, options: changes };
  if (prefs.autoStart !== saved.autoStart) edit.autoStart = prefs.autoStart;
  if (prefs.tunnelToken != null) edit.tunnelToken = prefs.tunnelToken;
  if (prefs.tunnelEnabled && !(prefs.tunnelToken ?? state.tunnel?.id))
    return toast('请先配置 Tunnel Token');
  if (JSON.stringify(saved.keys) !== JSON.stringify(prefs.keys))
    edit.keys = prefs.keys.map((k) => ({
      id: k.id,
      name: k.label,
      enabled: k.enabled,
      value: k.value || undefined,
    }));
  if (JSON.stringify(saved.caps) !== JSON.stringify(prefs.caps)) edit.quota = capMap();
  const oldPort = consolePortFor(saved),
    nextPort = consolePortFor(prefs);
  const disablingWeb = optionalWeb() && !prefs.webEnabled && !independentPanel();
  const localOnly = optionalWeb() ? !prefs.webLAN : !state.fixedAdminPort && (prefs.dualPort || !prefs.lan);
  const losingName = usingLanName() && (!prefs.mdns || !prefs.lan || lanName(prefs) !== lanName());
  const losingLAN =
    !state.fixedAdminPort && (optionalWeb() ? saved.webLAN : saved.lan && sharedPort(saved)) &&
    localOnly && state.remoteConsole && !state.viaTunnel;
  const restart = needRestart();
  if (restart) edit.restartRun = settingsRun();
  const interruption = restart ? '保存还会重启 API 服务，当前请求会中断。' : '';
  const save = async () => {
    saving = true;
    $('#root').inert = true;
    try {
      await api('preferences', edit);
      tunnelProbe = null;
      if (disablingWeb) {
        logout();
        $('#login').innerHTML = '<section class="panel loginCard"><h1>Web 管理已关闭</h1><p class="desc">可在 Windows 管理面板中重新开启。</p></section>';
        return;
      }
      if (!independentPanel() && !state.viaTunnel && (nextPort !== oldPort || losingLAN || losingName))
        return consoleAddressChanged(nextPort, oldPort, localOnly, losingName);
      await refresh(true, true);
      toast('设置已保存');
    } catch (error) {
      if (!error.restartRun) throw error;
      edit.restartRun = error.restartRun;
      return ask('保存并重启服务？', '服务已在其他窗口启动或重启。继续保存会中断当前请求。', '保存并重启', save);
    } finally {
      saving = false;
      $('#root').inert = false;
      resumeAfterSave();
    }
  };
  if (disablingWeb)
    return ask('关闭 Web 管理？', '当前页面将断开连接。需要在 Windows 管理面板中重新开启。' + interruption, '确认关闭', save, true);
  const tunnelChange = prefs.tunnelToken != null || changes.tunnelConnections != null ||
    changes.tunnelProtocol != null || changes.port != null;
  if (state.viaTunnel && (!prefs.tunnelEnabled || !prefs.tunnelConsole || tunnelChange))
    return ask('更改当前隧道？','当前通过隧道访问控制台。保存后连接可能中断，关闭公网管理后需从本机或其他入口登录。' + interruption,'继续保存',save,true);
  if (prefs.tunnelEnabled && prefs.tunnelConsole && (!saved.tunnelEnabled || !saved.tunnelConsole || prefs.tunnelToken))
    return ask('允许公网访问管理控制台？','隧道域名将同时提供 API 和管理控制台。请妥善保管管理密码，公网访问无法启动本机网页登录。' +
      interruption,'确认并保存',save);
  if (losingName && !losingLAN)
    return ask('更改局域网域名？', '当前控制台通过该域名访问。保存后请使用局域网 IP 或本机地址重新登录。' +
      interruption, '继续保存', save);
  if (movesConsole() || losingLAN) {
    const message = losingLAN
      ? '保存后只能从本机访问控制台，当前局域网连接将断开。'
      : '控制台将从端口 ' +
        oldPort +
        ' 切换到 ' +
        nextPort +
        '，需要重新登录。使用反向代理或 SSH 转发时，请同步修改目标端口。';
    return ask(
      '保存端口设置？',
      message + interruption,
      '保存并切换',
      save,
    );
  }
  if (restart) return ask('保存并重启服务？', '当前请求会中断。', '保存并重启', save);
  return save();
}
function restoreQuota(i, j) {
  return capArray(state.builtInQuota[tierOrder[j]]?.[prefs.names[i]]);
}
function quotaImport() {
  ask('导入模型配额', '粘贴配额 JSON。确认后会先写入设置草稿。', '预览', () =>
    previewCaps($('#quotaJSON').value),
  );
  $('#confirmBox .dialogBody').insertAdjacentHTML(
    'beforeend',
    '<textarea class="mono" id="quotaJSON" rows="9" spellcheck="false" aria-label="配额 JSON"></textarea>',
  );
  $('#quotaJSON').focus();
}
const getCap = (t, m) => {
  const cap = prefs.caps[prefs.names.indexOf('pg-' + m)]?.[tierOrder.indexOf(t)];
  return { maxRequests: cap?.[0] ?? -1, maxTokens: cap?.[1] ?? -1 };
};
function previewCaps(input) {
  let data;
  try {
    data = JSON.parse(input);
  } catch {
    throw Error('请检查 JSON 格式');
  }
  if (!data || typeof data !== 'object' || (data.version != null && data.version !== 1))
    throw Error('配额文件无效');
  const next = capMap(true),
    changes = [];
  let entries = 0;
  const seen = new Map();
  for (const [tierName, rows] of Object.entries(data.tiers || data)) {
    const t = tierOrder.find((x) => x.toLowerCase() === tierName.toLowerCase());
    if (!t || !rows) continue;
    for (const [name, raw] of Object.entries(rows)) {
      const m = name
        .replace(/^models\//, '')
        .replace(/^pg-/, '')
        .replace(/(?:-search)?-(?:minimal|low|medium|high|xhigh)$|-(?:(?:minimal|low|medium|high|xhigh)-)?search$|-nothinking$/, '');
      if (/-latest$/i.test(m)) continue;
      if (!raw || !/^[a-zA-Z0-9][a-zA-Z0-9._-]{0,156}$/.test(m)) throw Error('模型名称或上限无效');
      const key = 'pg-' + m,
        old = getCap(t, m);
      const requests = raw.maxRequests ?? raw.requests ?? raw.rpd ?? raw[0],
        tokens = raw.maxTokens ?? raw.tokens ?? raw.tpd ?? raw[1];
      if (requests == null && tokens == null) throw Error('缺少次数或 Token 上限');
      const parseValue = (v) => {
        if (typeof v === 'number' || (typeof v === 'string' && /^-?\d+$/.test(v.trim()))) return Number(v);
        return NaN;
      };
      const cap = {
        maxRequests: parseValue(requests ?? old.maxRequests),
        maxTokens: parseValue(tokens ?? old.maxTokens),
      };
      if (Object.values(cap).some((x) => !Number.isSafeInteger(x) || x < -1))
        throw Error('配额上限应为整数，未知上限用 -1 表示。');
      const entry = t + '/' + key;
      if (seen.has(entry)) {
        if (seen.get(entry) !== JSON.stringify(cap)) throw Error('同一模型的配额上限不一致');
        continue;
      }
      seen.set(entry, JSON.stringify(cap));
      entries++;
      if (old.maxRequests === cap.maxRequests && old.maxTokens === cap.maxTokens) continue;
      (next[t] ??= {})[key] = cap;

      changes.push(
        key +
          ' · ' +
          t +
          '　' +
          (cap.maxRequests < 0 ? '未知' : fmt(cap.maxRequests)) +
          ' 次 / ' +
          (cap.maxTokens < 0 ? '未知' : fmt(cap.maxTokens)) +
          ' Token',
      );
    }
  }
  if (!entries) throw Error('未找到有效配额');
  if (!changes.length) return toast('配额与当前配置一致');
  ask('将修改 ' + changes.length + ' 项配额', changes.join('\n'), '应用到草稿', () => {
    prefs.names = Array.from(
      new Set([...prefs.names, ...Object.values(next).flatMap((rows) => Object.keys(rows))]),
    );
    prefs.caps = prefs.names.map((name) => tierOrder.map((t) => capArray(next[t]?.[name])));
    paint();
  });
}
async function settingsAction(op, v) {
  switch (op) {
    case 'checkRelease':
      return checkRelease(true);
    case 'skipRelease':
      if (releaseInfo?.url) uiPreference('gg.skipRelease', releaseInfo.url);
      queueView('release');
      return;
    case 'config':
      if (phone()) return enterPane('config', () => (selectedSettings = v), 'config:' + v);
      selectedSettings = v;
      $('#pref-' + v)?.scrollIntoView({ block: 'start' });
      scrollPrefs();
      return;
    case 'editLanName':
      previousLanName = prefs.mdnsName;
      editingLanName = true;
      break;
    case 'cancelLanName':
    case 'resetLanName':
      prefs.mdnsName = op === 'resetLanName' ? '' : previousLanName;
      editingLanName = false;
      break;
    case 'setting':
      if (v === 'tunnelEnabled' && !prefs.tunnelEnabled && !(prefs.tunnelToken ?? state.tunnel?.id))
        return editTunnelToken(true);
      prefAccess(v, !prefAccess(v));
      if ((v === 'mdns' || v === 'lan') && !prefs[v]) {
        editingLanName = false;
        if (prefs.mdnsName !== '' && !validLanName(prefs.mdnsName)) prefs.mdnsName = previousLanName;
      }
      if (v === 'webEnabled') {
        if (!prefs.webEnabled) prefs.webLAN = prefs.tunnelConsole = false;
        else if (!saved.webEnabled) prefs.tunnelConsole = false;
      }
      if ((v === 'dualPort' || v === 'webEnabled') && prefs.dualPort && prefs.port === prefs.adminPort)
        prefs.adminPort = prefs.port === 18081 ? 18080 : 18081;
      break;
    case 'editTunnel':
      return editTunnelToken(false);
    case 'retryWeb':
      await api('retry-web');
      await refresh(true);
      return toast('Web 管理已启动');
    case 'copyWebAddress':
      return copy(webAddresses().find(([label]) => label === v)?.[1]);
    case 'changePassword':
      return changeAdminPassword();
    case 'removeTunnel':
      return ask('清除 Tunnel Token？','保存设置后将删除隧道凭据并关闭隧道。','清除',()=>{
        prefs.tunnelToken = '';
        prefs.tunnelEnabled = prefs.tunnelConsole = false;
        tunnelProbe = null;
        paint();
      },true);
    case 'probeTunnel':
      return probeTunnel();
    case 'retryTunnel':
      tunnelProbe = null;
      if (state.viaTunnel) return ask('重新连接隧道？','控制台的公网连接将暂时中断。','重新连接',()=>serviceAction('tunnel-retry'));
      return serviceAction('tunnel-retry');
    case 'tunnelCount':
      prefs.tunnelConnections = Number(v);
      break;
    case 'tunnelProtocol':
      prefs.tunnelProtocol = v;
      break;
    case 'quotaTier':
      quotaTier = Number(v);
      break;

    case 'capReset':
      return ask(
        '恢复全部默认配额？',
        '所有自定义上限将被重置，保存设置后生效。',
        '恢复默认',
        () => {
          prefs.caps = prefs.names.map((_, i) => tierOrder.map((_, j) => restoreQuota(i, j)));
          paint();
        },
        true,
      );
    case 'capExport':
      return copy(JSON.stringify({ version: 1, tiers: capMap(true) }, null, 2));
    case 'capImport':
      return quotaImport();
    case 'diagnose':
      if (diagnosing) return;
      diagnosing = true;
      diagnostic = null;
      paint();
      try {
        const data = await api('diagnose');
        diagnostic = { data, time: Date.now() };
      } catch (e) {
        diagnostic = { error: e.message || '请稍后重试', time: Date.now() };
      } finally {
        diagnosing = false;
      }
      break;
    case 'copyKey':
      return copyApiKey(prefs.keys[v]);
    case 'editKey':
      return openKeyEditor(Number(v));
    case 'newKey':
      return openKeyEditor();
    case 'delKey':
      return ask(
        '删除 API Key？',
        prefs.keys[v].label + (prefs.keys[v].id ? ' 将在保存后失效。' : ' 尚未保存，删除后将丢弃此项。'),
        '删除',
        () => {
          prefs.keys.splice(Number(v), 1);
          paint();
        },
        true,
      );
    case 'undoPrefs':
      updateSettings(state, true);
      toast('已撤销修改');
      break;
    case 'savePrefs':
      return commitSettings();
  }
  paint();
  if (op === 'editLanName') {
    $('#lanHost')?.focus();
    $('#lanHost')?.select();
  }
}
document.addEventListener('input', (e) => {
  const t = e.target,
    k = t.dataset.pref;
  if (!k) return;
  if (t.type === 'number') {
    // Typing 12 can pass through a valid 1. Roll back the entire edit on error.
    t.setCustomValidity('');
    const valid = t.validity.valid;
    if (!valid) t.setCustomValidity(t.title);
    prefAccess(k, valid ? t.valueAsNumber : Number(t.defaultValue));
    if (k === 'retries' || k === 'retryMs' || k.startsWith('retryPolicy.')) updateRetryPreview();
    if (k.endsWith('.mb')) {
      const kind = k.split('.')[0];
      const box = $(`[data-usage="${kind}"]`);
      if (box) box.outerHTML = diskUsage(kind);
    }
  } else if (k === 'mdnsName') {
    const raw = t.value.trim();
    const valid = validLanName(raw);
    const label = valid ? raw.toLowerCase() : raw;
    prefs.mdnsName = label === state.mdnsDefault ? '' : label || null;
    t.setAttribute('aria-invalid', String(!valid));
    $('#lanNameHelp').className = valid ? 'muted' : 'neg';
  } else prefAccess(k, t.value);
  saveStatus();
});
systemTheme.addEventListener('change', () => {
  if (appearance === 'system' && currentTheme() !== systemTheme.matches) theme(systemTheme.matches);
});
