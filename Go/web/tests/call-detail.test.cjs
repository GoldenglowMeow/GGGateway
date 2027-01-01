'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

// Use the very same classic scripts embedded in the Go binary.
const context = vm.createContext({
  window: { matchMedia: () => ({ matches: false }) },
  document: { querySelector: () => ({ addEventListener() {} }), addEventListener() {} },
});
for (const name of ['artwork', 'views', 'records', 'capture-data', 'capture-viewer', 'call-detail', 'mobile']) {
  const file = path.join(__dirname, '..', name + '.js');
  vm.runInContext(fs.readFileSync(file, 'utf8'), context, { filename: file });
}
const usage = {
  promptTokenCount: 1100, cachedContentTokenCount: 420, toolUsePromptTokenCount: 200,
  candidatesTokenCount: 320, thoughtsTokenCount: 160,
};

test('cached prompts count once, tools and thoughts belong to their respective totals', () => {
  const tokens = context.callTokens(usage);
  assert.deepEqual({ ...tokens }, { input: 1300, output: 480, cached: 420, uncached: 680, tools: 200, text: 320, thoughts: 160 });
  const html = context.tokenComposition(tokens);
  assert.match(html, /缓存命中率 32\.3%/);
  assert.match(html, /思考占比 33\.3%/);
  const shares = [...html.matchAll(/class="tokenShare">([\d.]+)%/g)].map(([, p]) => Math.round(Number(p) * 10));
  assert.equal(shares.length, 5);
  assert.equal(shares.reduce((a, b) => a + b), 1000);
  assert.deepEqual([...context.tokenShares([1, 1, 1])], [334, 333, 333]);
});

test('no fabricated usage, tool section or percentages for an empty response', () => {
  assert.equal(context.tokenComposition(context.callTokens(null)), '');
  const zero = context.tokenComposition(context.callTokens({ promptTokenCount: 0, candidatesTokenCount: 0 }));
  assert.doesNotMatch(zero, /%|工具输入|tokenStrip|NaN/);
  const capped = context.callTokens({ promptTokenCount: 3, cachedContentTokenCount: 4 });
  assert.equal(capped.cached, 3);
  assert.equal(capped.uncached, 0);
  const html = context.tokenComposition(capped);
  assert.match(html, /缓存命中率 100%/);
  assert.match(html, /100\.0%/);
  assert.doesNotMatch(html, /工具输入/);
});

test('timeline handles archived names, escaped notes, continuation and terminal status', () => {
  const step = context.timelineStep;
  assert.match(step({}, { name: '选中账号', note: '<script>' }), /选择账号.*&lt;script&gt;/);
  assert.match(step({}, { name: '自动续写', note: '第 2 轮', outputLimit: 65536 }), /第 2 轮 · 输出上限 65,536 tokens/);
  assert.match(step({ status: 429 }, { name: '请求结束', note: '429' }), /step-failure[\s\S]*HTTP 429/);
  assert.match(step({ status: 499 }, { name: '请求结束' }), /step-neutral/);
  assert.match(step({ status: 200, blocked: true }, { name: '请求结束' }), /step-warning/);
  assert.match(step({ status: 200, finishReason: 'STOP', clientFinish: 'stop' }, { name: '请求结束' }), /STOP → stop/);
});

test('rate uses generation samples and ignores failed calls and very short intervals', () => {
  const x = context.eventRow({ status: 200, usage, stream: true, duration: 2500, first: 500 });
  assert.equal(context.generationSpeed(x), '240 t/s');
  assert.equal(context.generationSpeed({ ...x, total: 599 }), '');
  assert.equal(context.generationSpeed({ ...x, status: 503 }), '');
  assert.equal(context.generationSpeed({ ...x, generationStartTokens: 180, generationEndMs: 2000, generationStartMs: 500 }), '200 t/s');
});

test('mobile records show detailed usage, home stays compact and elapsed time stays live', () => {
  const x = context.eventRow({ id: 'test', time: Date.now(), protocol: 'OpenAI', stream: true, usage, first: 100, message: '<img>' });
  const html = context.mobileRows([x]);
  assert.match(html, /工具输入 200/);
  assert.match(html, /思考 160/);
  assert.match(html, /生成中/);
  assert.match(html, /data-call-start/);
  assert.doesNotMatch(html, /<img>/);
  assert.doesNotMatch(context.mobileRows([x], true), /工具输入|思考 160/);
  assert.match(context.mobileRows([{ ...x, status: 429 }]), /&lt;img&gt;/);
});

test('filtered summaries separate cancellations and use input/output specific rates', () => {
  vm.runInContext('historyResult.stats = { total: 6, ok: 3, errors: 1, cancelled: 1, active: 1, input: 800, cached: 240, output: 250, thoughts: 50 }', context);
  const html = context.recordSummary();
  assert.match(html, /成功率 75% · 取消 1/);
  assert.match(html, /缓存命中 30%/);
  assert.match(html, /含思考 20%/);
});

test('copying an ID does not switch to the capture ID while its detail loads', () => {
  const id = 'a4d362cb-85f2-4c48-b03e-288727a64090';
  vm.runInContext(`page = 'captures'; active = 'raw'; historyResult.items = [{ id: 'raw', capture: '${id}' }]`, context);
  assert.equal(context.originalRequestID(), id);
  vm.runInContext("capDetail = historyResult.items[0]", context);
  assert.equal(context.originalRequestID(), id);
  vm.runInContext("active = 'probe'; historyResult.items = [{ id: 'probe' }]", context);
  assert.equal(context.originalRequestID(), 'probe');
  vm.runInContext("page = 'calls'; active = '4JgYFvXzbpjVCpG4'", context);
  assert.equal(context.originalRequestID(), '4JgYFvXzbpjVCpG4');
});

test('desktop rows show split counts, account and scheduling without expanding a detail', () => {
  const x = context.eventRow({
    id: 'one', time: Date.now(), protocol: 'OpenAI', stream: true, model: 'pg-example',
    account: '账号 <1>', tier: 'Ultra', first: 500, duration: 2500, status: 200, usage,
    retries: 2, switches: 1, rounds: 3, tools: 4, sources: 6, image: true,
  });
  const overview = context.desktopCallRow(x, true);
  const full = context.desktopCallRow(x, false);
  for (const html of [overview, full]) {
    assert.match(html, /class="pill pink">OpenAI<\/span><span class="pill delivery stream">流式/);
    assert.match(html, /账号 &lt;1&gt;.*Ultra/);
    const amounts = html.split('<span class="callAmount">').slice(1);
    assert.equal(amounts.length, 2);
    assert.match(amounts[0], /输入<\/small><strong>1,300<\/strong>/);
    assert.match(amounts[1], /输出<\/small><strong>480<\/strong>/);
    assert.match(html, /重试 ×2.*切号 ×1.*续写 3 轮/);
    assert.match(html, /500 ms.*2\.50 s/s);
  }
  assert.doesNotMatch(overview, /缓存|工具输入|思考|搜索来源|图片输入|t\/s/);
  const [, input, output] = full.split('<span class="callAmount">');
  assert.match(input, /缓存 420.*32\.3%.*工具输入 200/);
  assert.doesNotMatch(input, /思考/);
  assert.match(output, /思考 160/);
  assert.doesNotMatch(output, /缓存|工具输入/);
  assert.match(full, /工具 ×4.*搜索来源 6.*图片输入/);
  assert.match(full, /240 t\/s/);
});

test('desktop rows keep tool badges with the account and wrap token details as whole fields', () => {
  const row = context.desktopCallRow(context.eventRow({
    id: 'flash', time: Date.now(), status: 200, model: 'gemini-3.8-flash',
    protocol: 'OpenAI', stream: false, account: '账号 1', tier: 'Ultra', tools: 1,
    first: 3390, duration: 7850,
    usage: { promptTokenCount: 118, candidatesTokenCount: 23, thoughtsTokenCount: 763 },
  }), false);
  const meta = row.slice(row.indexOf('class="callMeta"'), row.indexOf('class="callAmounts"'));
  assert.match(meta, /账号 1.*Ultra.*工具 ×1/);
  assert.match(row, /class="callCount"><small>输出<\/small><strong>786<\/strong><\/span><span>思考 763<\/span>/);
});

test('recent calls, records and details show the same account and tier badges', () => {
  const x = context.eventRow({
    id: 'helium', time: Date.now(), protocol: 'Gemini', model: 'pg-gemini-helium',
    stream: true, account: '账号 <1>', tier: 'Ultra', status: 200, image: true, capture: 'raw',
  });
  for (const html of [context.desktopCallRow(x, true), context.desktopCallRow(x, false),
    context.mobileRows([x], true), context.mobileRows([x]), context.callSummary(x)]) {
    assert.match(html, /class="pill callAccount nowrap" title="账号 &lt;1&gt;">账号 &lt;1&gt;<\/span><span class="pill tier Ultra">Ultra/);
    assert.doesNotMatch(html, /class="user"/);
  }
  assert.doesNotMatch(context.desktopCallRow({...x, account: ''}, false), /callAccount/);
});

test('format and delivery badges stay paired across records, details and captures', () => {
  const x = context.eventRow({
    id: 'format', time: Date.now(), protocol: 'Gemini', category: 'chat', status: 200, capture: 'raw',
  });
  const pair = /class="pill pink">Gemini<\/span><span class="pill delivery sync">非流/;
  for (const html of [context.mobileRows([x]), context.callSummary(x), context.captureTable([x]), context.capturePanel(x)])
    assert.match(html, pair);
  const json = context.callSummary({ ...x, stream: true, delivery: 'jsonStream' });
  assert.match(json, /class="pill pink">Gemini<\/span><span class="pill delivery stream">流式（JSON 流）/);
  const control = context.captureTable([{ ...x, category: 'control', protocol: '<control>' }]);
  assert.match(control, /class="pill pink">&lt;control&gt;/);
  assert.doesNotMatch(control, /pill delivery/);
});

test('missing usage, actual zero, cancellation, blocked and live phases stay distinguishable', () => {
  const row = changes => context.desktopCallRow(context.eventRow({
    id: 'x', time: Date.now(), path: '/v1/test', stream: true, ...changes,
  }), false);
  const waiting = row({});
  assert.match(waiting, /\/v1\/test/);
  assert.match(waiting, /已用.*data-call-start.*等待首字/s);
  assert.doesNotMatch(waiting, /callAmount"|生成中/);
  assert.match(row({ first: 315 }), /生成中/);
  assert.doesNotMatch(row({ stream: false }), /等待首字|生成中/);
  const blocked = row({ status: 200, blocked: true, usage: { promptTokenCount: 17, candidatesTokenCount: 0 } });
  assert.match(blocked, /内容拦截/);
  assert.match(blocked, /输出<\/small><strong>0<\/strong>/);
  const error = row({ status: 429, message: '出错"<img>' });
  assert.match(error, /rowError neg.*&quot;&lt;img&gt;/);
  assert.doesNotMatch(error, /<img>/);
  assert.match(row({ status: 499, message: '已断开' }), /取消.*rowError muted.*已断开/s);
});

test('all recent rows survive smaller windows and the overview does not page with history', () => {
  const rows = Array.from({ length: 10 }, (_, n) =>
    context.eventRow({ id: String(n), time: Date.now(), status: 200 }));
  context.innerHeight = 600;
  const before = context.callTable(rows, true);
  assert.doesNotMatch(before, /gridrow lbl|callSort|sortHead/);
  vm.runInContext("active = '8'; pageNo = 5", context);
  const selected = context.callTable(rows, true);
  assert.equal((selected.match(/class="gridrow callRow/g) || []).length, 10);
  assert.match(selected, /class="gridrow callRow active" data-action="row:8"/);
  assert.equal(selected.replace('callRow active', 'callRow').replace('aria-current="true"', ''), before);
  vm.runInContext('active = null; pageNo = 0', context);
});

test('desktop sorting retains all criteria and renders the selected field and direction', () => {
  const toolbar = context.callSortControl();
  const options = [...toolbar.matchAll(/<option value="([^"]+)"/g)].map(m => m[1]);
  assert.deepEqual(options.sort(), ['first', 'name', 'status', 'time', 'tokens', 'total', 'user']);
  assert.match(toolbar, /value="time" selected/);
  assert.match(toolbar, /data-action="reverseCalls".*当前降序/);
  vm.runInContext("sortKey = 'tokens'; sortDir = 1", context);
  assert.match(context.callSortControl(), /value="tokens" selected.*当前升序/);
  assert.doesNotMatch(context.callTable([]), /gridrow lbl|sortHead/);
  vm.runInContext("sortKey = ''; sortDir = -1", context);
});

test('desktop and phone use pink for scheduling and features, with a separate warning for blocked content', () => {
  const x = { retries: 2, switches: 1, rounds: 3, tools: 4, sources: 3, image: true, blocked: true };
  const full = context.capabilityTags(x);
  const labels = (html, tone) =>
    [...html.matchAll(new RegExp(`class="pill ${tone}">([^<]+)`, 'g'))].map(m => m[1]);
  const routing = ['重试 ×2', '切号 ×1', '续写 3 轮'];
  const features = ['工具 ×4', '搜索来源 3', '图片输入'];
  assert.deepEqual(labels(full, 'pink'), [...routing, ...features]);
  assert.equal((full.match(/class="callTagGroup"/g) || []).length, 2);
  assert.deepEqual(labels(full, 'limited'), ['内容拦截']);
  const recent = context.capabilityTags(x, true);
  assert.deepEqual(labels(recent, 'pink'), routing);
  assert.doesNotMatch(recent, /工具|搜索来源|图片输入/);
  assert.equal(context.capabilityTags({}), '');
  vm.runInContext('narrow.matches = true', context);
  try {
    assert.deepEqual(labels(context.capabilityTags(x), 'pink'), [...routing, ...features]);
    assert.deepEqual(labels(context.capabilityTags(x, true), 'pink'), routing);
    assert.doesNotMatch(context.capabilityTags(x), /callTagGroup/);
    assert.match(context.capabilityTags(x, true), /内容拦截/);
  } finally {
    vm.runInContext('narrow.matches = false', context);
  }
});

test('filters count the whole matching set, and only chronological lists group by day', () => {
  const rows = [2, 2, 1].map(day => ({time: +new Date(2023, 5, day, 9)}));
  vm.runInContext(`historyResult = {
    stats: {total: 2}, counts: {total: 45, ok: 40, errors: 2, cancelled: 1, active: 2},
    days: {'2023-06-02': 17, '2023-06-01': 28}
  }; sortKey = 'time'`, context);
  assert.match(context.statusSegments(), /全部<span>45.*成功<span>40.*失败<span>3/s);
  const formatted = brief => context.datedRows(rows, brief, (x, date) => '[' + date + ']');
  const chronological = formatted(false);
  assert.equal((chronological.match(/class="recordDay"/g) || []).length, 2);
  assert.match(chronological, /2023-06-02.*17 条.*2023-06-01.*28 条/);
  vm.runInContext("sortKey = 'tokens'", context);
  assert.equal(formatted(false), formatted(true));
  assert.doesNotMatch(formatted(false), /recordDay/);
  assert.match(formatted(false), /06-02.*06-01/);
  vm.runInContext("historyResult = emptyResult(); sortKey = ''", context);
});

test('capture preview keeps request ID in the header and only offers applicable actions', () => {
  vm.runInContext("page = 'captures'; active = 'sample'; capDetail = null", context);
  const x = { id: 'sample', time: Date.now(), total: 1300, size: 900, status: 200, category: 'chat', capture: 'call' };
  const chat = context.capturePanel(x);
  assert.match(chat, /data-action="copy:id".*class="content".*cardFoot.*查看对应调用.*展开请求与响应/s);
  const control = context.capturePanel({ ...x, category: 'control' });
  assert.match(control, /展开请求与响应/);
  assert.doesNotMatch(control, /corresponding/);
});

test('request information shows retries, switches, refreshes and wait time separately', () => {
  const html = context.requestInfo({
    id:'sample', status:200, upstreamRequests:6, retries:2, switches:1, refreshes:1, rounds:1, retryWaitMs:4250,
  }).replace(/<[^>]+>/g, ' ').replace(/\s+/g,' ');
  assert.match(html, /上游请求 6 次 自动重试 2 次 切换账号 1 次 刷新会话 1 次 自动续写 1 轮 累计等待 4\.25 s/);
});

test('only new complete source details expose replay, and the same button cancels it', () => {
  vm.runInContext('state = {options:{}, receiving:[], replay:null}', context);
  const x = { id:'source', model:'model', protocol:'OpenAI', delivery:'sse', capture:'capture', status:200 };
  assert.equal(context.replayAction(x), '');
  x.keyVersion = 'key-generation';
  assert.match(context.replayAction(x), /replayOpen:capture/);
  assert.match(context.replayAction(x, true), /replayOpen:source/);
  assert.doesNotMatch(context.mobileRows([x], true), /replayOpen|回放响应/);
  for (const patch of [{responseCut:true}, {replayOf:'previous'}, {status:499}, {category:'control'}])
    assert.equal(context.replayAction({...x, ...patch}), '');
  assert.match(context.replayAction({...x, status:499, responseSaved:true}), /回放响应/);
  vm.runInContext('state.replay = {id:"capture",token:"ticket",until:Date.now()+300000}', context);
  assert.match(context.replayAction(x), /replayCancel:ticket/);
});

test('capture and call details use the server reason and reject failed Responses even on HTTP 200', () => {
  vm.runInContext('state = {options:{captures:{enabled:true}}, paused:true, replay:null}', context);
  const record = {id:'source', capture:'raw', keyVersion:'key', status:200, protocol:'Responses'};
  for (const patch of [{clientFinish:'failed'}, {replayUnavailable:'缺少 <结束帧>'}]) {
    const x = {...record, ...patch};
    for (const html of [context.callSummary(x), context.capturePanel(x)]) {
      assert.doesNotMatch(html, /replayOpen|<结束帧>/);
      assert.match(html, patch.clientFinish ? /生成失败/ : /缺少 &lt;结束帧&gt;/);
    }
  }
  assert.match(context.replayAction({...record, clientFinish:'incomplete', finishReason:'MAX_TOKENS'}), /replayOpen:raw/);
  const saved = {...record, status:499, responseSaved:true};
  assert.match(context.callSummary(saved), /响应已保存/);
  assert.match(context.replayMark(saved, true), /已保存/);
  assert.doesNotMatch(context.callSummary({...saved, capture:''}), /响应已保存|replayOpen/);
});

test('activity on later pages updates only totals in the applied filter', () => {
  vm.runInContext(`
    historyResult = {items:[], activeUsage:{other:{candidatesTokenCount:10}}, stats:{
      total:100, ok:99, errors:0, cancelled:0, input:50, output:2614, cached:0, thoughts:0
    }};
    state.active = [
      {id:'other',usage:{candidatesTokenCount:17,thoughtsTokenCount:3}},
      {id:'unmatched',usage:{candidatesTokenCount:500}},
    ];`,context);
  assert.match(context.recordSummary(), /2,624/);
  assert.match(context.recordSummary(), /2,624/);
  vm.runInContext("state.active=[]",context);
});
