'use strict';

let tunnelProbe = null, tunnelChecking = false;
const tunnelModes = [['auto', '自动'], ['quic', 'QUIC'], ['http2', 'HTTP/2']];
function activeProtocols(compact = false) {
  const active = state.tunnel?.protocols || [];
  const labels = tunnelModes.slice(1).map(([id, label]) => [label, active.filter(p => p === id).length])
    .filter(([, count]) => count);
  if (labels.length < 2) return labels[0]?.[0] || '';
  return compact ? 'QUIC + HTTP/2' : labels.map(([label, count]) => label + ' × ' + count).join(' · ');
}

function tunnelLabel() {
  const t = state.tunnel;
  if (!state.options.tunnelEnabled) return ['已关闭', 'muted'];
  if (!running || !t || t.phase === 'idle') return ['等待服务启动', 'muted'];
  if (t.phase === 'failed') return ['连接失败', 'bad'];
  if (t.phase === 'reconnecting') return ['重连中', 'warn'];
  if (!t.active) return ['连接中', 'warn'];
  if (t.error && !t.hosts?.length) return ['请检查路由', 'warn'];
  const count = t.active + '/' + t.target;
  if (t.version < 0) return ['等待路由 · ' + count, 'warn'];
  if (!t.hosts?.length) return ['待配置域名 · ' + count, 'warn'];
  return ['已连接 ' + count, t.active === t.target ? 'pos' : 'warn'];
}

const tunnelHosts = () => (state.tunnel?.hosts || []).filter(h => !h.startsWith('*.'));
function publicAddress(host) {
  if (host.startsWith('*.')) return '<span class="mono">' + esc(host) + '</span>';
  return act('publicURL:' + encodeURIComponent(host),
    '<span class="nowrap">https://' + esc(host) + '</span>' + icon('copy',14), 'link publicCopy', '复制公网地址 https://' + host);
}
function tunnelOverview() {
  if (!state.options.tunnelEnabled || !state.tunnel) return '';
  const host = tunnelHosts()[0] || state.tunnel.hosts?.[0];
  const [label, color] = tunnelLabel();
  const protocol = activeProtocols(true);
  const status = stateText(protocol && !state.tunnel.error ? label + ' · ' + protocol : label, color);
  return '<div class="tunnelSummary"><div class="row"><span>公网地址</span>' + status + '</div>' +
    (host ? publicAddress(host) : act('openTunnel', '隧道设置' + icon('right',14), 'link')) + '</div>';
}

function parseTunnelDraft(input) {
  const parts = input.trim().split(/[\s"'=]+/).filter(s => /^eyJ[A-Za-z0-9+/_-]+$/.test(s));
  if (parts.length !== 1) return null;
  try {
    const raw = parts[0], data = JSON.parse(atob(raw.replaceAll('-', '+').replaceAll('_', '/')));
    if (!data.a || !data.s || !/^[\da-f]{8}-(?:[\da-f]{4}-){3}[\da-f]{12}$/i.test(data.t)) return null;
    return {raw, id: data.t};
  } catch { return null; }
}

function editTunnelToken(autoEnable) {
  ask('配置 Tunnel Token', '粘贴 Cloudflare 后台提供的 Token 或完整安装命令。只提取 Token，保存后不会再显示原文。', '应用到草稿', () => {
    const token = parseTunnelDraft(input.value);
    if (!token) return toast('未识别到有效的 Tunnel Token');
    prefs.tunnelToken = token.raw;
    if (autoEnable) prefs.tunnelEnabled = true;
    tunnelProbe = null;
    paint();
  });
  const box = $('#confirmBox');
  const field = document.createElement('div');
  field.className = 'form tunnelInput';
  field.innerHTML = '<input aria-label="Tunnel Token" placeholder="Token 或安装命令" autocomplete="new-password" spellcheck="false" type="password" maxlength="16384"><small aria-live="polite"></small>';
  box.querySelector('.dialogBody').append(field);
  const input = field.querySelector('input'), confirm = box.querySelector('[data-action="accept"]');
  const check = () => {
    const token = parseTunnelDraft(input.value);
    confirm.disabled = !token;
    field.querySelector('small').textContent = token ? 'Tunnel ID · ' + token.id :
      input.value ? '未识别到有效的 Tunnel Token' : '';
  };
  input.addEventListener('input',check);
  box.addEventListener('close', () => { input.value = ''; field.remove(); }, { once: true });
  check();
  input.focus();
}

function tunnelDiagnosticResults(data) {
  if (!data) return '';
  // Keep the outcome visible first, followed by the two transports side by side.
  const keys = ['连接建议', '隧道提示', 'UDP 7844', 'TCP 7844', 'QUIC', 'HTTP/2', 'HTTP/2 检测',
    '代理嗅探排查', 'DNS 提示', '隧道注册', '路由版本', '边缘节点', '公网域名', '边缘 DNS',
    'QUIC 服务器名', 'TLS 服务器名', 'QUIC 目标 IP', '目标 IP', '边缘 TLS'];
  const labels = {'TLS 服务器名':'HTTP/2 服务器名', '目标 IP':'HTTP/2 目标 IP', '边缘 TLS':'HTTP/2 TLS'};
  const pairs = [...new Set([...keys, ...Object.keys(data)])].filter(k => data[k] != null);
  return '<dl class="diagnosticResults" aria-label="隧道诊断">' + pairs.map(k => {
    const wide = k === '连接建议' || k === '隧道提示' || String(data[k]).length > 24;
    return '<div class="' + (wide ? 'wideResult' : '') + '"><dt>' + esc(labels[k] || k) +
      '</dt><dd>' + esc(data[k]) + '</dd></div>';
  }).join('') + '</dl>';
}

function tunnelSettings() {
  const t = state.tunnel;
  const id = prefs.tunnelToken == null ? t.id : parseTunnelDraft(prefs.tunnelToken)?.id;
  const enabled = prefs.tunnelEnabled;
  const changing = enabled && saved.tunnelEnabled && running &&
    (prefs.tunnelProtocol !== saved.tunnelProtocol || prefs.tunnelConnections !== saved.tunnelConnections ||
      prefs.port !== saved.port || prefs.tunnelToken != null);
  const label = changing ? stateText('保存后重连','muted') : prefs.tunnelToken != null || enabled !== saved.tunnelEnabled
    ? stateText(enabled ? '保存后启用' : '保存后关闭','muted') : stateText(...tunnelLabel());
  const status = '<div class="tunnelHead"><div>启用隧道<small>' + label + '</small></div>' +
    toggle('setting:tunnelEnabled',enabled,'启用 Cloudflare Tunnel') + '</div>';
  const credentials = '<div class="tunnelHead"><div>Tunnel Token<small class="mono">' +
    (id ? '•••••••• · ' + esc(id.slice(-8)) : '未配置') +
    '</small></div><div class="row">' + (id ? prefButton('removeTunnel','trash','清除','destructive') : '') +
    prefButton('editTunnel','edit',id ? '编辑' : '配置','emphasis') + '</div></div>';
  const access = optionalWeb() && !prefs.webEnabled ? '<span>仅 API</span>' : drop('tunnelScope','访问范围',[['api','仅 API'],['console','API 与管理控制台']],prefs.tunnelConsole ? 'console':'api');
  const options = enabled ? kv('访问范围',access) +
    kv('连接协议',seg('tunnelProtocol',tunnelModes,prefs.tunnelProtocol)) + kv('隧道连接数',
    seg('tunnelCount',[1,2,3,4].map(n=>[n,String(n)]),prefs.tunnelConnections)) : '';
  let live = '';
  if (enabled && saved.tunnelEnabled && prefs.tunnelToken == null && running) {
    const active = activeProtocols();
    if (active) live += kv('当前协议',esc(active));
    if (t.locations?.length) live += kv('边缘节点',esc(t.locations.join(' · ')));
    for (const host of t.hosts || []) live += '<div class="tunnelSummary"><span>公网地址</span>'+publicAddress(host)+'</div>';
    const problem = t.error || (t.active && t.version >= 0 && !t.hosts?.length ? '请在 Cloudflare 后台为隧道添加公网域名。' : '');
    if (problem) live += '<div class="tunnelNote">' + icon('warn',16) + esc(problem) + '</div>';
  }
  const actions = '<div class="tunnelTools">' +
    (enabled && running && saved.tunnelEnabled ? prefButton('retryTunnel','refresh','重新连接','', '',dirty() ? 'disabled' : '') : '') +
    prefButton('probeTunnel','pulse',tunnelChecking ? '检查中…' : '连接诊断','emphasis','',tunnelChecking ? 'disabled' : '') + '</div>';
  const probe = tunnelDiagnosticResults(tunnelProbe);
  const connection = live ? `<div class="tunnelLive">${live}</div>` : '';
  return prefGroup('Cloudflare Tunnel','<div class="tunnelSettings">'+status+connection+credentials+options+actions+probe+'</div>',
    '在 Cloudflare 后台将公网域名指向 <span class="mono">http://127.0.0.1:' + prefs.port + '</span>。无需开启局域网访问。' +
    (enabled && prefs.tunnelProtocol === 'auto' ? '自动模式优先使用 QUIC，连接失败时改用 HTTP/2。' : '') +
    (enabled && prefs.tunnelConsole ? '公网控制台仍需管理密码，停止服务会断开隧道。' : ''));
}

async function probeTunnel() {
  if (tunnelChecking) return;
  const session = access;
  tunnelChecking = true;
  tunnelProbe = null;
  paint();
  try {
    const data = await api('tunnel-diagnose');
    if (access === session) tunnelProbe = data;
  } finally {
    tunnelChecking = false;
    if (access === session) paint();
  }
}
