'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

function dashboard(names, stats = [], previousStats = [], {localStorage, keys = []} = {}) {
  const ctx = vm.createContext({ URL, localStorage, window: { matchMedia: () => ({ matches: false }) }, updateSettings() {}, sharedPort: () => false });
  for (const name of ['artwork', 'views', 'quotas', 'tunnel', 'mobile']) {
    const file = path.join(__dirname, '..', name + '.js');
    vm.runInContext(fs.readFileSync(file, 'utf8'), ctx, { filename: file });
  }
  ctx.useState({
    options: {},
    accounts: [{ id: 'a', enabled: true, tier: 'Ultra' }],
    models: names.map(name => ({ name, accounts: ['a'] })),
    quota: { Ultra: { 'pg-gemini-4-neon': { maxRequests: 100, maxTokens: 15000000 } } },
    stats, previousStats, keys,
  });
  return ctx;
}

test('service control prioritizes startup over the server start time on both layouts', () => {
  const ctx = dashboard([]);
  for (const [started, starting, phase, action, label] of [
    [0, false, 'start', 'start', '启动服务'],
    [0, true, 'waiting', 'stop', '取消启动'],
    [1, true, 'waiting', 'stop', '取消启动'],
    [1, false, 'stop', 'stop', '停止服务'],
  ]) {
    ctx.useState({ started, starting, options: {port: 18080}, metrics: {total: 0} });
    for (const html of [ctx.heading(), ctx.mobileServiceCard()]) {
      assert.ok(html.includes(`class="power ${phase}" data-action="${action}" aria-label="${label}"`));
      assert.equal(html.includes('stroke-dasharray="10 6"'), starting);
      assert.equal(html.includes('scale(7.4)'), phase === 'start');
      assert.equal(html.includes('rx="5.4"'), phase === 'stop');
    }
    if (starting) assert.match(ctx.heading(), /status warn.*启动中/);
  }
});

test('phone addresses precede the masked API key in the same service card', () => {
  const ctx = dashboard([]);
  const host = 'gateway-long-subdomain-for-mobile.example.org';
  ctx.useState({
    started: 1, metrics: {total:125}, options: {port:18080,lan:true,tunnelEnabled:true},
    keys: [{id:'a', enabled:true}], keyMasks:{a:'gemini-••••••Jw6I'}, lanIP:'192.168.31.140',
    tunnel:{phase:'connected', active:4, target:4, hosts:['*.example.org',host], protocols:['quic']},
  });
  const html = ctx.mobileServiceCard();
  const commands = Array.from(html.matchAll(/data-action="([^"]+)"/g), m => m[1]);
  assert.deepEqual(commands, ['copy:url','stop','copy:lan','publicURL:' + host,'copy:key','go:pool','go:calls']);
  assert.match(html.replace(/<[^>]*>/g, ''), /http:\/\/192\.168\.31\.140:18080公网地址https:\/\/gateway-long-subdomain-for-mobile\.example\.orgAPI Keygemini-••••••Jw6I/);
  assert.doesNotMatch(html, /lanInfo|QUIC|4\/4|控制台与 API/);
  vm.runInContext('state.options.lan = state.options.tunnelEnabled = false',ctx);
  assert.doesNotMatch(ctx.mobileServiceCard(), /局域网地址|公网地址/);
});

test('overview selects saved enabled IDs on both layouts and keeps the fallback after re-enabling', () => {
  const store = new Map();
  const storage = {
    getItem: k => store.get(k), setItem: (k,v) => store.set(k,v), removeItem: k => store.delete(k),
  };
  const a = {id:'a', name:'Desktop', enabled:true};
  const b = {id:'b', name:'<Phone>', enabled:true};
  const off = {id:'off', name:'Disabled', enabled:false};
  let ctx = dashboard([], [], [], {localStorage:storage, keys:[off,a,b]});
  const update = (keys, mask = '••••1234') => ctx.useState({
    options:{port:18080}, keys, keyMasks:{a:'••••5678',b:mask,off:'••••0000'},
  });
  ctx.selectOverviewKey('b');
  assert.deepEqual([...store], [['gg.overviewKeyID','b']]);
  ctx = dashboard([], [], [], {localStorage:storage, keys:[off,a,b]});
  update([off,a,b]);
  for (const mobile of [false,true]) {
    const row = ctx.overviewKeyRow(mobile);
    assert.match(row,/overviewKeys/);
    assert.match(row,/&lt;Phone&gt;/);
    assert.match(row,/••••1234/);
    assert.doesNotMatch(row,/Disabled|••••5678|<Phone>/);
  }
  ctx.popupAt = (_,html) => { ctx.menu=html; };
  ctx.overviewKeyMenu();
  assert.equal(ctx.menu.match(/role="menuitemradio"/g).length,2);
  assert.match(ctx.menu,/chooseKey:b[^>]*aria-checked="true"/);
  assert.doesNotMatch(ctx.menu,/Disabled|••••0000|<Phone>/);
  update([a,{...b,name:'Tablet'}], '••••4321');
  assert.match(ctx.overviewKeyRow(true),/Tablet.*••••4321/);
  update([{...b,enabled:false},a]);
  assert.doesNotMatch(ctx.overviewKeyRow(false),/overviewKeys/);
  assert.equal(store.get('gg.overviewKeyID'),'a');
  update([b,a]);
  assert.match(ctx.overviewKeyRow(true),/Desktop.*••••5678/);
  update([b]);
  assert.match(ctx.overviewKeyRow(false),/API Key.*••••1234/);
  assert.equal(store.get('gg.overviewKeyID'),'b');
  update([]);
  assert.equal(store.size,0);
  assert.doesNotMatch(ctx.overviewKeyRow(true),/copy:key/);
});

test('phone overview never offers to copy unavailable or stale addresses', () => {
  const ctx = dashboard([]);
  for (const [phase, hint] of [['idle','服务启动后自动连接'],['failed','连接失败'],
    ['reconnecting','重连中'],['connecting','连接中'],['connected','未配置域名']]) {
    ctx.useState({
      started: phase === 'idle' ? 0 : 1, metrics:{total:0}, options: {port:18080,lan:true,tunnelEnabled:true},
      tunnel:{phase, active:1, version:3, hosts:phase === 'connected' ? ['*.example.org'] : ['old.example.org']},
    });
    const html = ctx.mobileServiceCard();
    assert.ok(html.includes(hint),phase);
    assert.match(html,/暂无可用局域网地址/);
    assert.match(html,/data-action="openTunnel"/);
    assert.doesNotMatch(html,/copy:lan|publicURL:|old\.example\.org|copy:key/);
  }
});

test('unused models fill the overview in server catalog order even before the first call', () => {
  const names = ['gemini-4-neon', 'gemini-4-hydrogen', 'gemini-4-carbon', 'gemini-4-argon',
    'gemini-3.8-flash', 'gemini-3.5-flash-lite', 'gemini-3.1-pro-preview', 'gemini-3.6-flash'];
  const ctx = dashboard(names);
  assert.deepEqual(Array.from(ctx.overviewQuotaRows(), r => r.name), names.slice(0, 5));
});

test('accepted calls rank first, then previous usage, then catalog order, without carrying balances over', () => {
  const ctx = dashboard(['a', 'b', 'c', 'd', 'e', 'f'], [
    { id: 'a', model: 'e', accepted: 2, spent: 321 },
    { id: 'a', model: 'd', accepted: 8, spent: 77 },
    { id: 'a', model: 'f', accepted: 0, calls: 100, failed: 97, cancelled: 2 },
    { id: 'a', model: 'removed', accepted: 22 },
  ], [{ id: 'a', model: 'c', accepted: 90, spent: 900 }]);
  const rows = ctx.overviewQuotaRows();
  assert.deepEqual(Array.from(rows, r => r.name), ['d', 'e', 'c', 'a', 'b']);
  assert.equal(rows[2].used, 0);
  assert.equal(rows[2].tokens, 0);
  assert.match(ctx.overviewQuota(), /data-action="crossModel:d"/);
  assert.match(ctx.overviewQuota(), /上限未知/);
});

test('home uses current pool totals even after visiting a filtered quota view', () => {
  const ctx = dashboard(['gemini-4-neon'], [{ id: 'a', model: 'gemini-4-neon', accepted: 32, spent: 5800000 }]);
  vm.runInContext("scopeAccount = 'b'; quotaPeriod = 'previous'; page = 'home';", ctx);
  const [row] = ctx.overviewQuotaRows();
  assert.equal(row.remaining, 68);
  assert.equal(row.tokens, 5800000);
  assert.match(ctx.overviewQuota(), /剩余 68 次/);
  assert.match(ctx.overviewQuota(), /查看全部/);
  vm.runInContext("accounts[0].cooldowns = {'gemini-4-neon': Date.now() + 60000}; accounts[0].cooldownKinds = {'gemini-4-neon': 'requests'};", ctx);
  assert.match(ctx.overviewQuota(), /次数已耗尽/);
  assert.equal(ctx.overviewQuotaRows()[0].remaining, 0);
});

test('overview fits whole rows on resize and gives unused account space to models', () => {
  const ctx = dashboard([]);
  ctx.getComputedStyle = () => ({ rowGap: '14px' });
  const card = (base, n, height) => {
    const rows = Array.from({ length: n }, () => ({ hidden: false, getBoundingClientRect: () => ({ height }) }));
    const visible = () => rows.filter(r => !r.hidden).length;
    return {
      rows, visible,
      getBoundingClientRect: () => ({ height: base + height * visible() }),
      querySelectorAll: () => rows,
    };
  };
  const accounts = card(105, 20, 36), quota = card(42, 5, 72);
  const aside = {
    children: [accounts, quota],
    querySelectorAll: () => [...accounts.rows, ...quota.rows].filter(r => r.hidden),
  };
  ctx.fitOverview(aside, 500);
  assert.deepEqual([accounts.visible(), quota.visible()], [3, 3]);
  ctx.fitOverview(aside, 820);
  assert.deepEqual([accounts.visible(), quota.visible()], [7, 5]);
  accounts.rows.length = 1;
  ctx.fitOverview(aside, 500);
  assert.deepEqual([accounts.visible(), quota.visible()], [1, 4]);
  ctx.fitOverview(aside, 280);
  assert.deepEqual([accounts.visible(), quota.visible()], [1, 1]);
});

test('overview average first token uses the same units as records', () => {
  const ctx = dashboard([]);
  for (const [first, samples, expected] of [[12004, 2, '6.00<small>s'], [1980, 2, '990<small>ms'], [0, 0, '—<small></small>']]) {
    const metrics = { total: 2, ok: 2, errors: 0, first, samples, input: 10, output: 1 };
    ctx.useState({ metrics, options: { port: 18080 }, trend: [metrics, metrics] });
    assert.ok(ctx.metrics().includes(expected));
  }
});

test('mDNS publishes a copyable name only when ready, preserving the IP and tunnel links', () => {
  const ctx = dashboard([]);
  ctx.useState({
    started: 1, metrics: {total:0}, options: {port:18080,lan:true,mdns:true,mdnsName:'',tunnelEnabled:true},
    lanIP:'192.168.1.25', mdnsDefault:'gg-ab12', mdnsState:'ready',
    tunnel:{phase:'connected', active:1, target:1, hosts:['test.example.org'], protocols:['quic']},
  });
  assert.equal(vm.runInContext('mdnsURL()',ctx), 'http://gg-ab12.local:18080');
  assert.match(ctx.accessInfo(), /lanChoice:name.*lanChoice:ip.*copy:mdns.*gg-ab12.local:18080/s);
  assert.match(ctx.mobileServiceCard(), /copy:mdns.*copy:lan.*publicURL:test.example.org/s);
  vm.runInContext("lanChoice='ip'",ctx);
  assert.match(ctx.accessInfo(), /copy:lan.*192.168.1.25:18080/);
  vm.runInContext("lanChoice='name'; state.mdnsState='conflict'",ctx);
  assert.match(ctx.accessInfo(), /openConfig:server.*域名已被其他设备使用/);
  assert.match(ctx.mobileServiceCard(), /域名已被其他设备使用.*copy:lan/s);
  assert.doesNotMatch(ctx.mobileServiceCard(), /copy:mdns/);
  vm.runInContext("state.mdnsState='waiting'", ctx);
  assert.match(ctx.accessInfo(), /等待局域网连接/);
  vm.runInContext("running=false; state.mdnsState='ready'", ctx);
  assert.match(ctx.accessInfo(), /服务启动后生效/);
  assert.doesNotMatch(ctx.accessInfo(), /copy:mdns/);
});

test('disabled daily cooldown preserves usage, reports the past denial and recovers after success', () => {
  const ctx = dashboard(['gemini-4-neon'], [{id:'a', model:'gemini-4-neon', accepted:12, requestsAt:100}]);
  vm.runInContext('state.options.retryPolicy = {dailyCooldown: false}', ctx);
  const current = () => vm.runInContext('quotaData(0, accounts)', ctx);
  assert.equal(current().remaining, 88);
  assert.equal(current().blocked, 0);
  assert.equal(current().note, '曾触发限额 · 可重试');
  vm.runInContext("usageByModel.get('a/gemini-4-neon').successAt=110", ctx);
  assert.equal(current().note, '');
});

test('first use follows actual account, API, protocol and model availability', () => {
  const ctx = dashboard([]);
  const state = {
    setupPending:true, started:0, accounts:[], models:[], options:{port:18080},
    keys:[{id:'one',enabled:true}], keyMasks:{one:'••••••test'},
  };
  ctx.useState(state);
  assert.match(ctx.setupPanel(), /添加第一个账号/);
  assert.doesNotMatch(ctx.setupPanel(), /网页登录/);
  state.canLogin = true;
  assert.match(ctx.setupPanel(), /网页登录/);
  state.accounts = [{id:'a', enabled:true, cooldowns:{limited:Date.now()+60000}}];
  ctx.useState(state);
  assert.match(ctx.setupNext(), /data-action="start"/);
  state.started = 123;
  state.starting = true;
  ctx.useState(state);
  assert.match(ctx.setupNext(), /服务启动中/);
  state.starting = false;
  state.models = [{name:'other',accounts:['b']},{name:'limited',accounts:['a']},{name:'flash',accounts:['a']}];
  ctx.useState(state);
  assert.equal(ctx.setupConnection().url, 'http://127.0.0.1:18080/v1');
  assert.match(ctx.setupNext(), /pg-flash/);
  assert.match(ctx.setupNext(), /••••••test/);
  assert.match(ctx.setupNext(), /data-action="dismissSetup"/);
  vm.runInContext("setupProtocol='gemini'", ctx);
  state.publishedPort=19333;
  assert.equal(ctx.setupConnection().url, 'http://127.0.0.1:19333/v1beta');
  ctx.location={origin:'https://test.example'};
  state.viaTunnel=true;
  assert.equal(ctx.setupConnection().url, 'https://test.example/v1beta');
  state.accounts[0].loginRequired=true;
  ctx.useState(state);
  assert.match(ctx.setupNext(), /查看账号池/);
  assert.doesNotMatch(ctx.setupNext(), /setupCopy/);
});

function quotaPanel() {
  const ctx = dashboard([]);
  ctx.innerWidth = 1280;
  ctx.document = {addEventListener() {}, querySelector: () => ({scrollIntoView() {}, addEventListener() {}})};
  ctx.window.addEventListener = () => {};
  ctx.toast = message => { ctx.message = message; };
  for (const name of ['records', 'capture-data', 'capture-viewer', 'accounts']) {
    const file = path.join(__dirname, '..', name + '.js');
    vm.runInContext(fs.readFileSync(file, 'utf8'), ctx, { filename: file });
  }
  // Navigation clears filters before applying the destination's selection.
  ctx.go = (destination, select) => {
    ctx.destination = destination;
    vm.runInContext("page=destination;period=quotaPeriod='day';scopeAccount=scopeModel='all';model=0",ctx);
    select();
  };
  ctx.useState({
    options: {}, keys: [],
    accounts: [{id:'a',label:'Current',enabled:true,tier:'Free'}],
    models: [{name:'gemini-4-neon',tier:'Pro',accounts:[]},{name:'gemini-3.8-flash',accounts:['a']}],
    stats: [{id:'a',model:'gemini-3.8-flash',tier:'Free',calls:3,accepted:3,spent:64}],
    previousStats:[{id:'old',label:'Old',model:'gemini-3.8-flash',tier:'Free',calls:4,accepted:4,spent:96}],
    quota: {Free:{'pg-gemini-3.8-flash':{maxRequests:50,maxTokens:5000000},'pg-gemini-4-neon':{maxRequests:0,maxTokens:0}}},
  });
  return {ctx, run: source => vm.runInContext(source,ctx)};
}

test('quota details keep the selected model or disable navigation when that model has no balance', () => {
  const {ctx,run} = quotaPanel();
  assert.match(run("page='models';model=0;detailOn=true;gallery()"), /data-action="crossModel:gemini-4-neon"[^>]*disabled/);
  ctx.openRelatedModel('gemini-4-neon');
  assert.equal(run("page"), 'models');
  assert.equal(run("detailModelID(models[model][0])"),'pg-gemini-4-neon');
  ctx.openRelatedModel('gemini-3.8-flash');
  assert.equal(run("page"),'quota');
  assert.equal(run("detailModelID(models[model][0])"),'pg-gemini-3.8-flash');
});

test('switching quota periods drops an invalid account, historical links keep the model and period', () => {
  const {ctx,run} = quotaPanel();
  const previous = "page='quota';quotaPeriod='previous';scopeAccount='old';detailOn=true;gallery()";
  const html = run(previous);
  assert.match(html,/data-action="quotaCalls:old"[^>]*查看 Old 的模型调用记录/);
  assert.doesNotMatch(run("quotaPeriod='day';gallery()"), /没有符合条件的模型/);
  assert.equal(run('scopeAccount'), 'all');
  run(previous);
  ctx.openModelRecords(run('model'), 'old');
  assert.equal(run("[page,period,scopeAccount,scopeModel].join('/')"),'calls/previous/old/gemini-3.8-flash');
  run("page='models'");
  ctx.openModelRecords(1);
  assert.equal(run("[period,scopeAccount,scopeModel].join('/')"),'day/all/gemini-3.8-flash');
});

test('current quota honors direct built-in access without listing retired models', () => {
  const {ctx,run} = quotaPanel();
  ctx.useState({
    options:{}, accounts:[{id:'p',tier:'Pro',enabled:true}], models:[{name:'other',accounts:['p']}],
    stats:['gemini-4-neon','retired'].map(model=>({model,id:'p',calls:1,accepted:1,spent:19})),
    quota:{Pro:{'pg-gemini-4-neon':{maxRequests:50,maxTokens:15000000}}},
    quotaAccess:{'gemini-4-neon':['p']},
  });
  assert.equal(run("page='quota';quotaData(1,quotaAccounts()).remaining"),49);
  assert.equal(run('quotaData(2,quotaAccounts()).remaining'),0);
  assert.equal(run('models[1].info.historyOnly'),true);
  assert.equal(run('accounts[0].enabled=false;quotaData(1,quotaAccounts()).remaining'),0);
});

test('previous quota uses each prior participant’s last tier, and only successes within that period', () => {
  const {ctx,run} = quotaPanel();
  const name = 'gemini-4-hydrogen';
  ctx.useState({
    options:{}, accounts:[{id:'a',label:'Current',enabled:true,tier:'Free'},{id:'new',enabled:true,tier:'Ultra'}],
    models:[{name,accounts:['a','new']}],
    stats:[{id:'old',model:name,successAt:500}],
    previousStats:[
      {id:'a',model:'flash',tier:'Ultra',tierAt:150,accepted:1},
      {id:'a',model:'other',tier:'Free',tierAt:99,accepted:1},
      {id:'old',model:name,tier:'Free',tierAt:120,accepted:10,requestsAt:100,successAt:200},
    ],
    quota:{Free:{['pg-'+name]:{maxRequests:50,maxTokens:10000000}},Ultra:{['pg-'+name]:{maxRequests:150,maxTokens:35000000}}},
  });
  const result = run("page='quota';quotaPeriod='previous';quotaData(0,quotaAccounts())");
  assert.equal(result.req.max,200);
  assert.equal(result.remaining,190);
  assert.equal(result.items.find(x=>x.a.id==='a').a.tier,'Ultra');
  assert.equal(run("accounts[0].tier"),'Free');
  assert.equal(run("priorByModel.get('old/gemini-4-hydrogen').successAt=0;quotaData(0,quotaAccounts()).remaining"),150);
});

test('account panel does not count an active request as successful', () => {
  const {ctx, run} = quotaPanel();
  const panel = counts => {
    ctx.useState({
      options:{}, accounts:[{id:'a',label:'Current',enabled:true,tier:'Free'}],
      models:[], quota:{}, stats:[],
      accountCounts:{a:{calls:1,succeeded:0,failed:0,...counts}},
    });
    return run("accountPanel(accounts[0])").replace(/<[^>]*>/g,'');
  };
  assert.match(panel({}),/本周期调用1 次/);
  assert.match(panel({}),/成功 \/ 失败0 \/ 0/);
  assert.match(panel({succeeded:1}),/成功 \/ 失败1 \/ 0/);
  assert.match(panel({failed:1}),/成功 \/ 失败0 \/ 1/);
  assert.match(panel({cancelled:1}),/成功 \/ 失败0 \/ 0/);
});
