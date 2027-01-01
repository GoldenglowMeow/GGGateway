'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');
const mountConsole = require('./app-context.cjs');

function settingsContext(mobile = true) {
  const media = { matches: mobile, addEventListener() {} };
  const context = vm.createContext({
    TextEncoder, resumeAfterSave() {},
    window: { matchMedia: () => media, addEventListener() {} },
    matchMedia: () => media,
    document: { querySelector: () => ({ addEventListener() {} }), addEventListener() {} },
  });
  for (const name of ['artwork', 'views', 'records', 'capture-data', 'capture-viewer', 'accounts', 'quotas', 'settings', 'retry-settings', 'key-editor', 'tunnel', 'quota-editor']) {
    const file = path.join(__dirname, '..', name + '.js');
    vm.runInContext(fs.readFileSync(file, 'utf8'), context, { filename: file });
  }
  vm.runInContext(`
    state = {
      models: [{ name: 'model-a' }], quota: {}, builtInQuota: {}, sizes: {}, version: 'test',
      keys: [{ id: 'key-1', name: '默认 API Key', enabled: true }], keyMasks: { 'key-1': '••••' },
      options: { port: 18080, heartbeat: true, preHeaderHeartbeat: 'tunnel',
        calls: { enabled: true }, logs: { enabled: true }, captures: { enabled: false } }
    };
    state.retryDefaults = {
      interval: 'fixed', switch: true, maxAccounts: 0, maxAttempts: 0, refresh: true, dailyCooldown: true, rateSeconds: 60, serviceSeconds: 15,
      rules: {demand: 'retrySwitch', temporary: 'retrySwitch', daily: 'switch', rate: 'switch', service: 'retrySwitch',
        timeout: 'retry', disconnect: 'retry', signing: 'switch', auth: 'switch', verify: 'switch', other: 'return'},
    };
    Object.assign(state.options, retryDefaults());
    updateSettings(state);
  `, context);
  return context;
}

test('model list combinations are opt-in and keep their value when one parent is off', async () => {
  for (const mobile of [false, true]) {
    const ctx = settingsContext(mobile);
    ctx.paint = () => {};
    const card = () => ctx.settingsCard('server');
    const toggleOption = name => ctx.settingsAction('setting', 'modelListing.' + name);
    assert.doesNotMatch(card(), /列出组合后缀/);
    await toggleOption('search');
    assert.doesNotMatch(card(), /列出组合后缀/);
    await toggleOption('thinking');
    assert.match(card(), /data-action="setting:modelListing.combined"[^>]+aria-checked="false"/);
    await toggleOption('combined');
    await toggleOption('thinking');
    assert.doesNotMatch(card(), /列出组合后缀/);
    await toggleOption('thinking');
    assert.match(card(), /data-action="setting:modelListing.combined"[^>]+aria-checked="true"/);
    await toggleOption('search');
    assert.doesNotMatch(card(), /列出组合后缀/);
  }
});

test('model detail copies search before thinking without changing the catalog or quota IDs', () => {
  const ctx = settingsContext(false);
  vm.runInContext(`page = 'models'; searchForModel = 'gemini-helium';`, ctx);
  const get = name => vm.runInContext('detailModelID(' + JSON.stringify(name) + ')', ctx);
  assert.equal(get('gemini-helium'), 'pg-gemini-helium-search');
  assert.equal(get('gemini-4-neon'), 'pg-gemini-4-neon');
  vm.runInContext("page = 'quota'", ctx);
  assert.equal(get('gemini-helium'), 'pg-gemini-helium');
});

test('key list shows only masks, keeps its actions and marks unsaved rows', async () => {
  for (const mobile of [false, true]) {
    const ctx = settingsContext(mobile);
    const list = () => ctx.settingsCard(mobile ? 'server' : 'keys');
    assert.doesNotMatch(list(), /待保存|data-pref="keys\.|renew:|keyInput/);
    let copied;
    ctx.copy = value => { copied = value; };
    ctx.api = async (op, p) => {
      assert.equal(op, 'reveal');
      assert.equal(p.id, 'key-1');
      return { value: 'sk-original-key' };
    };
    await ctx.settingsAction('copyKey', '0');
    assert.equal(copied, 'sk-original-key');
    vm.runInContext("prefs.keys[0].value = 'sk-draft-test-1234';prefs.keys[0].label = '<new>'", ctx);
    const html = list();
    assert.match(html, /&lt;new&gt;.*待保存/);
    assert.match(html, /••••••1234/);
    assert.doesNotMatch(html, /sk-draft|sk-original|<new>/);
    for (const action of ['copyKey:0', 'editKey:0', 'delKey:0', 'newKey', 'setting:keys.0.enabled'])
      assert.ok(html.includes('data-action="' + action + '"'));
    await ctx.settingsAction('copyKey', '0');
    assert.equal(copied, 'sk-draft-test-1234');
  }
});

test('draft masks agree with the stored prefix and short-key display rules', () => {
  const { maskedApiKey } = settingsContext();
  assert.equal(maskedApiKey('short'), '••••••••');
  assert.equal(maskedApiKey('gemini-123456789012'), 'gemini-••••••••');
  assert.equal(maskedApiKey('gemini-1234567890123'), 'gemini-••••••0123');
  assert.equal(maskedApiKey('sk-1234567890123'), '••••••0123');
});

test('custom keys need no prefix and an existing key can be renamed without revealing it', () => {
  const { keyEditorError, nextKeyName } = settingsContext();
  const first = {id: 'x', label: 'API Key 3', value: ''};
  const keys = [first, {label: 'other', value: 'pending'}];
  assert.equal(nextKeyName(keys), 'API Key 4');
  assert.equal(keyEditorError(keys, first, 'renamed', ''), '');
  for (const valid of ['!', 'A@b-1', 'sk-test', 'a'.repeat(512)])
    assert.equal(keyEditorError(keys, null, 'custom', valid), '');
  for (const invalid of ['a b', '中文', 'a\t', 'a'.repeat(513), 'pending'])
    assert.ok(keyEditorError(keys, null, 'custom', invalid));
  assert.ok(keyEditorError(keys, first, 'other', ''));
  assert.ok(keyEditorError(keys, first, '测'.repeat(41), ''));
});

test('settings menu reflects real service and storage state, with keys grouped on mobile', () => {
  const m = settingsContext();
  const html = m.settingsMenu();
  for (const id of ['server', 'signing', 'retry', 'quota', 'calls', 'logs', 'captures', 'about'])
    assert.match(html, new RegExp('data-action="config:' + id + '"'));
  assert.doesNotMatch(html, /config:keys/);
  assert.match(html, /18080 · 仅本机/);
  assert.match(html, /data-select="appearance"/);
  assert.match(m.settingsCard('server'), /copyKey:0/);
  assert.match(m.settingsSummary('captures'), /已关闭/);
  vm.runInContext('prefs.captures.enabled = true; state.sizes.captures = { bytes: 1048576 }', m);
  assert.match(m.settingsSummary('captures'), /已开启 · 1.0 MB/);
  const d = settingsContext(false);
  assert.match(d.settingsMenu(), /config:keys/);
  assert.doesNotMatch(d.settingsCard('server'), /copyKey:0/);
  assert.match(d.settingsCard('keys'), /copyKey:0/);
});

test('pre-header heartbeat is available independently of the tunnel and idle heartbeat', () => {
  for (const mobile of [false, true]) {
    const ctx = settingsContext(mobile);
    const card = () => ctx.settingsCard('server');
    assert.match(card(), /setting:heartbeat[\s\S]*data-select="preHeaderHeartbeat"/);
    assert.match(card(), mobile ? /value="tunnel" selected>仅内置隧道/ : /value="tunnel" selected>仅内置 Cloudflare Tunnel/);
    vm.runInContext("prefs.preHeaderHeartbeat = 'all'; prefs.heartbeat = false", ctx);
    assert.match(card(), /value="all" selected>所有流式请求/);
    assert.match(card(), /Gemini JSON 流使用空文本分片/);
    assert.match(card(), /100 秒[\s\S]*HTTP 状态码固定为 200/);
    assert.equal(vm.runInContext('dirty() && !needRestart()', ctx), true);
    vm.runInContext("prefs.preHeaderHeartbeat = 'off'", ctx);
    assert.match(card(), /value="off" selected>关闭/);
    assert.doesNotMatch(card(), /100 秒|隧道首包前保活/);
  }
});

test('update checks respect settings, skipped releases and manual rechecks', async () => {
  const ctx = settingsContext(false);
  const cache = new Map(), checks = [];
  Object.assign(ctx, {
    AbortController, setTimeout: () => 1, clearTimeout() {}, queueView() {},
    localStorage: {
      getItem: key => cache.get(key), setItem: (key, v) => cache.set(key, v),
      removeItem: key => cache.delete(key),
    },
    async api(route, args) {
      assert.equal(route, 'updates');
      checks.push(args.manual);
      return { latest: '1.2.3', checkedAt: Date.now(), url: 'https://github.com/example/repo/releases/tag/go-v1.2.3' };
    },
  });
  vm.runInContext('state.options.autoCheckUpdates = false', ctx);
  await ctx.checkRelease(false);
  await ctx.checkRelease(true);
  assert.deepEqual(checks, [true]);
  assert.equal(ctx.releaseNotice(), '');
  assert.match(ctx.updateSettingsGroup(), /查看 v1\.2\.3/);
  vm.runInContext('state.options.autoCheckUpdates = true', ctx);
  assert.match(ctx.releaseNotice(), /跳过此版本/);
  await ctx.settingsAction('skipRelease');
  await ctx.checkRelease(false);
  assert.equal(ctx.releaseNotice(), '');
  await ctx.settingsAction('checkRelease');
  assert.match(ctx.releaseNotice(), /go-v1\.2\.3/);
  ctx.resetReleaseChecks();
  assert.equal(ctx.releaseNotice(), '');
});

test('fixed, unknown and unavailable limits survive editing and serialization', () => {
  const ctx = settingsContext();
  const parse = (values, mode = 'fixed') => {
    const result = ctx.limitInput({ values, mode });
    return result && [...result];
  };
  assert.deepEqual(parse(['100', '11000000']), [100, 11000000]);
  assert.deepEqual(parse(['-', '100']), [null, 100]);
  assert.deepEqual(parse(['0', '']), [0, null]);
  assert.deepEqual(parse([], 'unknown'), [null, null]);
  assert.deepEqual(parse([], 'off'), [0, 0]);
  for (const invalid of [['', ''], ['0', '0'], ['1.5', '20'], ['-1', '10'], ['5', '9007199254740992']])
    assert.equal(parse(invalid), null);
  vm.runInContext('prefs.caps[0][0] = [0, 0]', ctx);
  assert.deepEqual({ ...ctx.capMap().Ultra['pg-model-a'] }, { maxRequests: 0, maxTokens: 0 });
  vm.runInContext('prefs.caps[0][0] = [null, null]', ctx);
  assert.deepEqual(Object.keys(ctx.capMap()), []);
});

test('opening a limit editor keeps pending changes separate and uses the selected tier', () => {
  const ctx = settingsContext();
  vm.runInContext(`
    prefs.port = 19080;
    quotaTier = 1;
    state.builtInQuota.Pro = { 'pg-model-a': { maxRequests: 25, maxTokens: 3000 } };
    beginLimit(0);
  `, ctx);
  const draft = vm.runInContext('limitDraft', ctx);
  assert.equal(draft.stage, true);
  assert.equal(draft.mode, 'unknown');
  assert.deepEqual([...draft.values], ['25', '3000']);
  draft.values[0] = '123';
  assert.deepEqual([...vm.runInContext('prefs.caps[0][1]', ctx)], [null, null]);
  assert.match(ctx.limitEditor(), /Pro/);
});

test('sidebar appearance menu offers all three modes and marks the selected mode', () => {
  const ctx = settingsContext(false);
  ctx.document.querySelector = () => ({ hidden: true });
  ctx.popupAt = (_, content) => { ctx.menu = content; };
  for (const mode of ['system', 'light', 'dark']) {
    vm.runInContext(`appearance = '${mode}'`, ctx);
    ctx.appearanceMenu();
    assert.match(ctx.menu, /跟随系统/);
    assert.equal(ctx.menu.match(/role="menuitemradio"/g).length, 3);
    assert.equal(ctx.menu.match(/aria-checked="true"/g).length, 1);
    assert.match(ctx.menu, new RegExp(`appearance:${mode}[^>]*aria-checked="true"`));
  }
});

test('retry limits are visible before editing and an invalid value restores the last valid edit', () => {
  const ctx = settingsContext();
  vm.runInContext('Object.assign(prefs, {retry: true, retries: 2, retryMs: 5000, idleMinutes: 10})', ctx);
  const html = ctx.settingsCard('retry');
  assert.match(html, /id="number-retries-range">1–10 次</);
  assert.match(html, /id="number-retryMs-range">0–60000 毫秒</);
  const input = {
    validity: { valid: true }, defaultValue: '2', value: '4', setCustomValidity() {},
    title: html.match(/aria-describedby="number-retries-range" title="([^"]+)"/)[1],
  };
  let message;
  ctx.toast = text => { message = text; };
  ctx.finishNumberEdit(input);
  input.value = '12';
  input.validity.valid = false;
  ctx.finishNumberEdit(input);
  assert.equal(input.value, '4');
  assert.match(message, /重试次数.*1–10 次/);
});

test('diagnostic results are grouped, timestamped and replaced on failure', () => {
  const ctx = settingsContext(false);
  assert.match(ctx.diagnosticGroup(), /开始检查/);
  vm.runInContext("diagnostic = {time: 1, data: {存储: '正常', 浏览器: '<example>'}}", ctx);
  const html = ctx.diagnosticGroup();
  assert.match(html, /上次检查 <time>/);
  assert.match(html, /<dl[^>]*aria-label="诊断结果">.*<dt>存储<\/dt><dd>正常<\/dd>.*&lt;example&gt;.*<\/dl>/s);
  vm.runInContext("diagnostic = {time: 2, error: '超时'}", ctx);
  const failed = ctx.diagnosticGroup();
  assert.match(failed, /role="alert".*超时/s);
  assert.doesNotMatch(failed, /diagnosticResults/);
});

test('tunnel controls and public links respect the live state and never render the credential', () => {
  const ctx = settingsContext();
  ctx.atob = atob;
  const id = '90740b45-36b8-4efa-bbac-74ca76aafb16';
  const token = Buffer.from(JSON.stringify({ a: 'test', t: id, s: 'Zg==' })).toString('base64');
  assert.equal(ctx.parseTunnelDraft('cloudflared tunnel run --token ' + token).id, id);
  assert.equal(ctx.parseTunnelDraft(token + ' ' + token), null);
  assert.equal(ctx.parseTunnelDraft('unrelated input'), null);
  assert.equal(ctx.tunnelOverview(), '');
  vm.runInContext(`
    running = true;
    state.options.tunnelEnabled = prefs.tunnelEnabled = saved.tunnelEnabled = true;
    state.options.tunnelProtocol = prefs.tunnelProtocol = saved.tunnelProtocol = 'auto';
    state.tunnel = {active:2, target:2, phase:'connected', version:2, id:'${id}',
      protocols:['quic','http2'],hosts:['*.example.org','gateway.example.org']};
  `, ctx);
  const summary = ctx.tunnelOverview();
  assert.match(summary, /已连接 2\/2/);
  assert.match(summary, /QUIC \+ HTTP\/2/);
  const controls = ctx.tunnelSettings();
  assert.doesNotMatch(controls, /tunnelHeartbeat|首包前保活/);
  for (const mode of ['auto','quic','http2']) assert.ok(controls.includes('data-action="tunnelProtocol:' + mode + '"'));
  assert.match(controls, /QUIC × 1 · HTTP\/2 × 1/);
  vm.runInContext("prefs.tunnelProtocol='quic'; state.tunnel.protocols=['http2','http2']",ctx);
  assert.match(ctx.tunnelSettings(), /保存后重连/);
  assert.match(ctx.tunnelOverview(), /已连接 2\/2 · HTTP\/2/);
  assert.doesNotMatch(ctx.tunnelOverview(), /QUIC/);
  assert.match(summary, /https:\/\/gateway\.example\.org/);
  assert.doesNotMatch(summary, /https:\/\/\*/);
  vm.runInContext(`prefs.tunnelToken='${token}'`,ctx);
  assert.ok(!ctx.tunnelSettings().includes(token));
  vm.runInContext("state.tunnel.hosts=[]; state.tunnel.error='端口不一致'",ctx);
  assert.match(ctx.tunnelOverview(), /请检查路由/);
  assert.doesNotMatch(ctx.tunnelOverview(), /publicURL:/);
});

test('tunnel diagnostics put the recommendation before protocol details', () => {
  const ctx = settingsContext();
  const html = ctx.tunnelDiagnosticResults({'TCP 7844':'已连接', 'UDP 7844':'握手超时', '连接建议':'选用 HTTP/2', '边缘节点':'<node>'});
  assert.ok(html.indexOf('连接建议') < html.indexOf('UDP 7844'));
  assert.match(html, /握手超时/);
  assert.match(html, /&lt;node&gt;/);
});

test('only locally managed passwords can be edited in connection settings', () => {
  for (const mobile of [false,true]) {
    const ctx = settingsContext(mobile);
    vm.runInContext("state.adminPasswordSource='local'",ctx);
    assert.match(ctx.settingsCard('server'), /data-action="changePassword"/);
    for (const source of ['env','file']) {
      vm.runInContext(`state.adminPasswordSource='${source}'`,ctx);
      const card = ctx.settingsCard('server');
      assert.doesNotMatch(card, /changePassword/);
      assert.ok(card.includes(source === 'env' ? '由环境变量指定' : '由外部文件指定'));
    }
  }
});

test('Windows startup follows the OS when clean and keeps pending changes while editing', () => {
  for (const mobile of [false,true]) {
    const ctx = settingsContext(mobile);
    const card = () => ctx.settingsCard('server');
    assert.doesNotMatch(card(), /开机自动启动/);
    vm.runInContext("state.autoStart = true; updateSettings(state)",ctx);
    assert.match(card(), /setting:autoStart[^>]*aria-checked="true"/);
    vm.runInContext("state.autoStart = false; updateSettings(state)",ctx);
    assert.match(card(), /setting:autoStart[^>]*aria-checked="false"/);
    vm.runInContext("prefs.autoStart = true; updateSettings(state)",ctx);
    assert.match(card(), /setting:autoStart[^>]*aria-checked="true"/);
    assert.equal(vm.runInContext("dirty() && !needRestart()",ctx),true);
    vm.runInContext("delete state.autoStart; state.autoStartError = '无法读取 Windows 启动项'; updateSettings(state,true)",ctx);
    assert.match(card(), /无法读取 Windows 启动项/);
    assert.doesNotMatch(card(), /setting:autoStart/);
  }
});

test('mDNS settings follow the LAN draft, display a fixed suffix and keep Docker unchanged', () => {
  const ctx = settingsContext(false);
  assert.doesNotMatch(ctx.portSettings(), /mDNS/);
  vm.runInContext("state.mdnsDefault='gg-ab12'; prefs.lan=true; prefs.mdnsName=''",ctx);
  assert.match(ctx.portSettings(), /setting:lan.*局域网域名（mDNS）.*setting:mdns.*setting:ipv6/s);
  assert.doesNotMatch(ctx.portSettings(), /editLanName/);
  vm.runInContext("prefs.mdns=true",ctx);
  assert.match(ctx.portSettings(), /gg-ab12.local.*editLanName/s);
  vm.runInContext("editingLanName=true",ctx);
  assert.match(ctx.portSettings(), /value="gg-ab12".*\.local.*resetLanName/s);
  vm.runInContext("state.docker=true",ctx);
  assert.doesNotMatch(ctx.portSettings(), /setting:lan|setting:mdns|editLanName/);
});

test('mDNS settings omit the stopped hint but retain status and pending changes', () => {
  for (const mobile of [false, true]) {
    const ctx = settingsContext(mobile);
    const render = script => vm.runInContext(script + '; lanNameSettings()', ctx);
    assert.doesNotMatch(render("state.mdnsDefault='gg-ab12'; prefs.lan=true; prefs.mdns=true; running=false"), /服务启动后生效/);
    assert.doesNotMatch(render("state.options.lan=true; state.options.mdns=true"), /服务启动后生效/);
    assert.match(render("state.starting=true; state.mdnsState='publishing'"), /正在发布/);
    assert.match(render("running=true; state.starting=false; state.mdnsState='conflict'"), /域名已被其他设备使用/);
    assert.match(render("prefs.mdnsName='gg-custom'"), /保存后生效/);
  }
});

test('retry choices retain their settings while master switches change the effective action', () => {
  for (const mobile of [false, true]) {
    const ctx = settingsContext(mobile);
    const run = script => vm.runInContext(script, ctx);
    assert.match(ctx.settingsCard('signing'), /签名模式.*空闲休眠/s);
    assert.doesNotMatch(ctx.settingsCard('signing'), /重试次数/);
    assert.match(ctx.settingsCard('retry'), /失败后自动切号/);
    assert.doesNotMatch(ctx.settingsCard('retry'), /签名模式|重试次数/);
    for (const [retry, change, expect] of [
      [true, true, '重试后切号'], [true, false, '仅重试'],
      [false, true, '直接切号'], [false, false, '返回错误'],
    ]) {
      run(`prefs.retry = ${retry}; prefs.retryPolicy.switch = ${change}`);
      assert.equal(ctx.effectiveRetry('demand', 'retrySwitch'), expect);
      assert.equal(run('prefs.retryPolicy.rules.demand'), 'retrySwitch');
      assert.equal(ctx.effectiveRetry('auth', 'switch'), change ? '刷新会话后切号' : '仅刷新会话');
      assert.equal(ctx.effectiveRetry('verify', 'switch'), change ? '标记并切号' : '标记并返回错误');
    }
    const rules = run('retryRulesContent(prefs.retryPolicy.rules)');
    assert.equal(rules.match(/data-select="retryRule-/g).length, 11);
    assert.equal(run("prefs.retryPolicy.rules.other"), 'return');
    assert.equal(ctx.policyChoices('other').length, 4);
    assert.match(rules, /aria-label="其他上游错误" data-select="retryRule-other"/);
    assert.match(rules, /当前生效 · 返回错误/);
    assert.match(ctx.settingsCard('retry'), /每日额度冷却|每日额度耗尽/);
    assert.doesNotMatch(ctx.settingsCard('retry'), /最多尝试账号数/);
    run("prefs.retryPolicy.rules.daily='retrySwitch'");
    assert.match(ctx.settingsCard('retry'), /已自定义/);
    run('Object.assign(prefs, retryDefaults())');
    assert.equal(run('retryPolicyModified()'), false);
  }
});

test('every error and cooldown has its own explanation without changing the action label', () => {
  for (const mobile of [false, true]) {
    const ctx = settingsContext(mobile);
    const rules = vm.runInContext('retryRulesContent(prefs.retryPolicy.rules)', ctx);
    const settings = ctx.settingsCard('retry');
    const scope = mobile ? 'mobile' : 'editor';
    const keys = vm.runInContext('Object.keys(state.retryDefaults.rules)', ctx);
    assert.equal(rules.match(/class="retryInfo"/g).length, keys.length);
    for (const key of keys) {
      const id = 'retryInfo-' + scope + '-' + key;
      assert.ok(rules.includes(`aria-controls="${id}" aria-describedby="${id}"`));
      assert.ok(rules.includes(`role="tooltip" id="${id}" hidden`));
      assert.ok(rules.includes(`data-select="retryRule-${key}"`));
    }
    assert.match(rules, /aria-label="上游服务异常" data-select="retryRule-service"/);
    for (const html of [rules, settings])
      assert.match(html, /<strong>上游服务异常<\/strong>AI Studio 返回可重试的 5xx 错误，或出现特定的服务路由异常。<span>/);
    assert.match(settings, /服务路由异常不会触发冷却/);
    assert.match(rules, /提示模型繁忙的 503 归入「模型高负载」/);
    assert.match(rules, /504，则按「上游服务异常」处理/);
    for (const key of ['daily', 'rate', 'service'])
      assert.ok(settings.includes(`id="retryInfo-cooldown-${key}"`));
    assert.match(settings, /setting:retryPolicy.dailyCooldown/);
    assert.match(settings, /未提供有效刷新时间时，先冷却 1 分钟/);
  }
});

test('retry preview uses the same interval limits and separate custom limits as the service', () => {
  const ctx = settingsContext();
  const run = script => vm.runInContext(script, ctx);
  run("prefs.retry = true; prefs.retries=6; prefs.retryPolicy.interval='exponential'");
  assert.match(ctx.waitPreview(), /5 → 10 → 20 → 40 → 60 → 60 秒/);
  run("prefs.retryPolicy.interval='linear';prefs.retryMs=1250;prefs.retries=3");
  assert.match(ctx.waitPreview(), /1.25 → 2.5 → 3.75 秒/);
  run("prefs.retryPolicy.interval='fixed';prefs.retryMs=0");
  assert.match(ctx.waitPreview(), /立即重试/);
  run("prefs.retryPolicy.maxAccounts=17;prefs.retryPolicy.rateSeconds=42");
  const html = ctx.settingsCard('retry');
  assert.match(html, /value="17" data-pref="retryPolicy.maxAccounts"/);
  assert.match(html, /value="42" data-pref="retryPolicy.rateSeconds"/);
});

test('Windows native panel opens without a probe or web listener and uses the API base URL', async () => {
  const ctx = settingsContext(false);
  ctx.ggPanel = {};
  vm.runInContext(`
    state.desktopPanel = true;
    Object.assign(state.options, {webEnabled:false,webLAN:false,adminPort:18081,dualPort:false});
    updateSettings(state,true);
  `,ctx);
  assert.equal(await ctx.canUseDesktop({native:true}),true);
  assert.equal(vm.runInContext('baseURL()',ctx), 'http://127.0.0.1:18080');
  assert.match(ctx.settingsCard('server'), /setting:webEnabled/);
  assert.doesNotMatch(ctx.settingsCard('server'), /setting:webLAN|setting:dualPort|changePassword/);
  vm.runInContext('prefs.webEnabled = true; prefs.dualPort = true;',ctx);
  assert.equal(vm.runInContext('movesConsole()',ctx),false);
  assert.match(ctx.settingsCard('server'), /setting:webLAN/);
  assert.match(ctx.settingsCard('server'), /number-adminPort/);
  vm.runInContext('state.consolePort=18081;state.webRunning=true;state.options.webLAN=true;state.lanIP="192.168.10.11";',ctx);
  assert.equal(ctx.webAddresses()[1][1],'http://192.168.10.11:18081');
});

test('blocked browser preference storage cannot stop desktop panel startup', () => {
  const ctx = settingsContext(false);
  vm.runInContext("Object.defineProperty(globalThis,'localStorage',{get(){throw new Error('blocked')}})",ctx);
  assert.equal(ctx.uiPreference('gg.appearance'), null);
  assert.doesNotThrow(() => ctx.uiPreference('gg.appearance','dark'));
  assert.doesNotThrow(() => ctx.uiPreference('gg.skipRelease',null));
});

test('saving retention in days explicitly clears the previous hourly limit', async () => {
  for (const mobile of [false, true]) {
    const ctx = settingsContext(mobile);
    ctx.document.querySelector = s => s.endsWith(':invalid') ? null : {};
    ctx.refresh = async () => {};
    ctx.toast = () => {};
    ctx.tunnelProbe = null;
    let sent;
    ctx.api = async (op, body) => {
      assert.equal(op, 'preferences');
      sent = body.options.captures;
    };
    vm.runInContext(`
      state.options.captures = { enabled: true, mb: 200, days: 7, hours: 1 };
      updateSettings(state, true);
      delete prefs.captures.hours;
      prefs.captures.days = 3;
    `, ctx);
    await ctx.commitSettings();
    assert.equal(sent.hours, 0);
    assert.equal(sent.days, 3);
    assert.equal(vm.runInContext("'hours' in prefs.captures", ctx), false);
  }
});

test('save requires confirmation for a queued start and for a later instance replacing it', async () => {
  for (const mobile of [false,true]) {
    const ctx = settingsContext(mobile);
    ctx.document.querySelector = s => s.endsWith(':invalid') ? null : {};
    const messages = [], submitted = [];
    let finish = 0;
    ctx.ask = (title, body, ok, fn) => messages.push({title,body,fn});
    ctx.api = async (op, body) => {
      submitted.push(body.restartRun);
      if (body.restartRun === 'one') throw Object.assign(new Error('changed'), {restartRun:'two'});
    };
    ctx.resumeAfterSave = () => finish++;
    ctx.refresh = async () => {};
    ctx.toast = () => {};
    vm.runInContext("let queuedState = {runId:'one',started:1}; state.options.ipv6=false; updateSettings(state, true); prefs.ipv6=true",ctx);
    await ctx.commitSettings();
    assert.equal(submitted.length,0);
    assert.equal(messages.length,1);
    assert.match(messages[0].body,/中断/);
    await messages.shift().fn();
    assert.deepEqual(submitted,['one']);
    assert.equal(vm.runInContext('dirty() && !saving',ctx),true);
    assert.match(messages[0].body,/其他窗口/);
    await messages.shift().fn();
    assert.deepEqual(submitted,['one','two']);
    assert.equal(finish,2);
  }
});

test('a height-only layout change keeps the active editor mounted until blur', () => {
  const ctx = mountConsole(settingsContext(false), 'settings');
  const media = ctx.window.matchMedia();
  let mobile = false, draws = 0, blur;
  ctx.document.body = { classList: { contains: () => mobile } };
  ctx.setTimeout = fn => fn();
  ctx.clearTimeout = () => {};
  ctx.paint = () => {
    mobile = vm.runInContext('phone()', ctx);
    draws++;
  };
  const resize = height => {
    ctx.innerWidth = 980;
    ctx.innerHeight = height;
    media.matches = height <= 520;
    ctx.resizeConsole();
  };
  resize(600);
  resize(440);
  assert.equal(mobile, true);
  resize(600);
  assert.equal(mobile, false);
  const before = draws;
  ctx.document.activeElement = {
    matches: () => true,
    addEventListener(type, fn) { assert.equal(type, 'blur'); blur = fn; },
  };
  resize(440);
  assert.equal(draws, before);
  assert.equal(vm.runInContext('phone()', ctx), false);
  ctx.document.activeElement = null;
  blur();
  assert.equal(mobile, true);
  assert.equal(draws, before + 1);
});
