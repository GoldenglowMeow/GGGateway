'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

function viewer(legacy = false) {
  const document = {
    querySelector: () => ({ addEventListener() {} }),
    addEventListener() {},
  };
  const ctx = vm.createContext({ document, window: { matchMedia: () => ({ matches: false }) } });
  if (legacy) vm.runInContext('JSON.rawJSON = undefined', ctx);
  for (const name of ['artwork', 'views', 'records', 'capture-data', 'capture-viewer']) {
    const file = path.join(__dirname, '..', name + '.js');
    vm.runInContext(fs.readFileSync(file, 'utf8'), ctx, { filename: file });
  }
  return ctx;
}

function filterHarness() {
  const ctx = viewer();
  const requests = [], draws = [], timers = [];
  Object.assign(ctx, {
    AbortController, composing: false, snapshotRequest: new AbortController(),
    setTimeout: (fn, ms) => timers.push({fn, ms}),
    callTokens: () => null,
    api: (_, opts, signal) => new Promise((resolve, reject) => requests.push({
      opts, signal, reject, reply: (id, other = {}) => resolve({ items: [{ id, status: 200 }], launches: {}, before: 0, ...other }),
    })),
    updateView: keys => draws.push(['immediate', ...keys]),
    queueView: key => draws.push(['queued', key]),
  });
  const run = script => vm.runInContext(script, ctx);
  run(`state = {launch: 'test', activity: {calls: 1}, active: [], start: 1, reset: Date.now() + 86400000};
       page = 'calls'; ensureHistory()`);
  return { requests, draws, timers, run, settle: () => new Promise(setImmediate) };
}

test('switching quota periods reuses only matching first pages and invalidates on updates or clear', async () => {
  const { requests, run, settle } = filterHarness();
  requests[0].reply('today');
  await settle();
  run("period = 'previous'; ensureHistory()");
  requests[1].reply('previous');
  await settle();
  for (const [period, id] of [['day', 'today'], ['previous', 'previous']]) {
    assert.equal(run(`period = '${period}'; ensureHistory(); historyResult.items[0].id`), id);
    assert.equal(requests.length, 2);
  }
  run("state.activity.calls++; period = 'day'; ensureHistory()");
  assert.equal(requests.length, 3);
  requests[2].reply('updated');
  await settle();
  run('state.start++; ensureHistory()');
  assert.equal(requests.length, 4);
  requests[3].reply('next day');
  await settle();
  run("invalidateHistory('calls'); ensureHistory()");
  assert.equal(requests.length, 5);
  assert.equal(run("pageCache.has('cycle:previous')"), false);
});

test('a live call ahead of its state update is not cached for the next period switch', async () => {
  const { requests, run, settle } = filterHarness();
  requests[0].reply('today', { counts: { active: 1 } });
  await settle();
  run("period = 'previous'; ensureHistory()");
  requests[1].reply('previous');
  await settle();
  run("period = 'day'; ensureHistory()");
  assert.equal(requests.length, 3);
  requests[2].reply('completed');
  await settle();
  assert.equal(run("historyResult.items[0].id"), 'completed');
});

test('a late response cannot replace the restored period after a fast round trip', async () => {
  const { requests, run, settle } = filterHarness();
  requests[0].reply('current');
  await settle();
  run("period = 'previous'; ensureHistory(); period = 'day'; ensureHistory()");
  assert.equal(requests[1].signal.aborted, true);
  requests[1].reply('obsolete');
  await settle();
  assert.equal(run('historyResult.items[0].id'), 'current');
  assert.equal(run('loadingRecords'), false);
});

test('call filters preserve preset links and query every selected dimension before paging', async () => {
  const { requests, run, settle } = filterHarness();
  requests[0].reply('all');
  await settle();
  run("scopeAccount = 'a'; scopeModel = 'gemini-4-neon'; ensureHistory()");
  assert.equal(requests[1].opts.account, 'a');
  assert.equal(requests[1].opts.model, 'gemini-4-neon');
  run(`scopeAccount = ['a', 'b']; scopeModel = ['gemini-4-neon', 'gemini-4-carbon'];
       scopeProtocol = ['Gemini', 'OpenAI']; ensureHistory()`);
  assert.equal(requests[1].signal.aborted, true);
  const { account, model, protocol } = requests[2].opts;
  assert.deepEqual([...account], ['a', 'b']);
  assert.deepEqual([...model], ['gemini-4-neon', 'gemini-4-carbon']);
  assert.deepEqual([...protocol], ['Gemini', 'OpenAI']);
  assert.equal(run("callChoiceLabel('account')"), '2 个账号');
  assert.equal(run("callChoiceLabel('model')"), '2 个模型');
  assert.equal(run("callChoiceLabel('protocol')"), '2 种协议');
  requests[2].reply('combined');
  requests[1].reply('stale');
  await settle();
  assert.equal(run('historyResult.items[0].id'), 'combined');
  run("scopeModel = 'all'; ensureHistory()");
  assert.equal(requests[3].opts.model, '');
  assert.deepEqual([...requests[3].opts.account], ['a', 'b']);
  assert.deepEqual([...requests[3].opts.protocol], ['Gemini', 'OpenAI']);
});

test('filter sheet keeps selected historical and folded choices available, without interpreting names as markup', () => {
  const { run } = filterHarness();
  run(`models = Array.from({length: 9}, (_, i) => ['m' + i]);
    scopeModel = ['m8', 'archived']; scopeAccount = ['gone', 'active'];
    historyResult.accounts = { active: '<test>' };`);
  const model = run("callChoiceList('model', true)");
  assert.match(model, /data-choice-value="m8"[^>]+aria-checked="true">/);
  assert.match(model, /data-choice-value="archived"[^>]+aria-checked="true">/);
  assert.match(model, /显示其余 3 个模型/);
  const accounts = run("callChoiceList('account', true)");
  assert.match(accounts, /历史账号/);
  assert.match(accounts, /&lt;test&gt;/);
  assert.doesNotMatch(accounts, /<test>/);
});

test('only typing waits for search debounce, explicit filters bypass pending state refreshes', async () => {
  const { requests, draws, timers, run, settle } = filterHarness();
  requests[0].reply('initial');
  await settle();
  run("q = 'gemini'; ensureHistory({typing: true})");
  assert.equal(requests.length, 1);
  assert.equal(timers.length, 1);
  run("scopeProtocol = 'Gemini'; ensureHistory()");
  assert.equal(requests.length, 2);
  assert.equal(requests[1].opts.search, 'gemini');
  timers[0].fn();
  requests[1].reply('filtered');
  await settle();
  assert.equal(requests.length, 2);
  assert.deepEqual(draws.at(-1), ['immediate', 'history']);
  run('state.activity.calls++; ensureHistory()');
  requests[2].reply('live');
  await settle();
  assert.deepEqual(draws.at(-1), ['queued', 'history']);
});

test('a failed period switch clears the old inspector and selects a matching row after retry', async () => {
  const { requests, run, settle } = filterHarness();
  requests[0].reply('today', {stats: {total: 15}});
  await settle();
  run("detailOn = true; active = 'today'; callDetail = {id:active}; period = 'previous'; ensureHistory()");
  requests[1].reject(Error('offline'));
  await settle();
  assert.equal(run("historyError === 'offline' && !historyResult.items.length && !historyResult.stats.total && !active && !callDetail"), true);
  run("invalidateHistory('calls'); ensureHistory()");
  requests[2].reply('yesterday', {stats: {total: 1}});
  await settle();
  assert.equal(run("selectFirst(rowsFor()); active"), 'yesterday');
  run('state.activity.calls++; ensureHistory()');
  requests[3].reject(Error('offline again'));
  await settle();
  assert.equal(run("historyResult.items[0].id"), 'yesterday', 'a background failure should retain same-filter data');
});

test('key choices show current names, group removed keys and only filter calls', () => {
  const ctx = viewer();
  const run = script => vm.runInContext(script, ctx);
  run(`state = {keys: [{id:'a', name:'Renamed'}, {id:'b', name:'Second'}]};
    historyResult.hasDeletedKeys=true; scopeApiKey = 'a';`);
  assert.equal(run("callChoiceLabel('apiKey')"), 'Renamed');
  assert.match(run("callChoiceList('apiKey')"), /已删除的 API Key/);
  assert.equal(run("recordOptions('calls').keyIds"), 'a');
  assert.equal(run("recordOptions('captures').keyIds"), undefined);
  assert.equal(run("scopeApiKey = ['a','b']; recordOptions('calls').keyIds.join(',')"), 'a,b');
  assert.doesNotMatch(run("historyResult.hasDeletedKeys = false; callChoiceList('apiKey')"), /已删除的 API Key/);
});

test('the log toolbar keeps its pause control when browsing previous launches', () => {
  const ctx = viewer();
  const run = script => vm.runInContext(script, ctx);
  run(`state = {launch: 'current'}; page = 'logs'; narrow.matches = true;`);
  assert.doesNotMatch(run('logControls()'), /data-select="batch"/);
  run('historyResult.launches = {current: 2000, previous: 1000}');
  const pause = () => run('logControls()').match(/<button[^>]*data-action="pauseLogs"[^>]*>.*?<\/button>/s)?.[0] ?? '';
  assert.match(pause(), /暂停更新/);
  assert.doesNotMatch(pause(), /disabled/);
  run("pausedLogs = true");
  assert.match(pause(), /继续更新/);
  run("batch = 'previous'");
  assert.match(pause(), /disabled.*暂停更新/s);
  assert.doesNotMatch(run('logControls()'), /已暂停/);
  const row = run(`logRow({time: 0, id: 'one', source: 'App<1>', protocol: 'INFO', message: 'ok'})`);
  assert.match(row, /class="pill origin">App&lt;1&gt;<\/span>/);
});

test('log windows only transfer unseen rows and reset if a middle entry changed', async () => {
  const ctx = viewer();
  const requests = [];
  let generation = 'v1';
  const rows = Array.from({length: 900}, (_, i) => ({time: 900 - i, id: String(900 - i)}));
  ctx.api = async (_, options) => {
    const {logWindow, logCursor, beforeRow, afterRow, limit} = options;
    assert.ok(logWindow && limit <= 500);
    const selected = rows.filter(v => !beforeRow || v.time < beforeRow.time)
      .filter(v => !afterRow || logCursor !== generation || v.time > afterRow.time);
    const items = selected.slice(0, limit);
    requests.push(items.length);
    return { logCursor: generation, items, more: selected.length > limit, stats: {total:rows.length} };
  };
  const read = async (count, refresh = false) => {
    ctx.result = await vm.runInContext(`readLogWindow({}, ${count}, globalThis.result, ${refresh}, signal)`, ctx);
    return ctx.result.items.map(x => x.id).join(',');
  };
  ctx.signal = new AbortController().signal;
  for (let n = 100; n <= 900; n += 100) await read(n);
  assert.equal(requests.reduce((sum,n) => sum + n, 0), 900);
  rows.unshift({time:901,id:'901'});
  assert.equal(await read(900, true), rows.slice(0,900).map(x => x.id).join(','));
  assert.equal(requests.at(-1), 1);
  assert.equal(ctx.result.before, 900);
  rows.pop();
  rows.pop();
  await read(900, true);
  assert.equal(ctx.result.items.length, 899);
  assert.equal(ctx.result.before, 0);
  rows.splice(200, 1);
  generation = 'v2';
  assert.equal(await read(900, true), rows.map(x => x.id).join(','));
  assert.deepEqual(requests.slice(-2), [500, 398]);
});

test('loading more paused logs and exporting use stable boundaries when new entries arrive', async () => {
  const ctx = viewer();
  const rows = Array.from({length: 700}, (_, i) => ({time: 700 - i, id: String(700 - i)}));
  let copied, exports = 0;
  ctx.signal = new AbortController().signal;
  ctx.copy = text => copied = text;
  ctx.api = async (_, opts) => {
    if (opts.export) {
      exports++;
      assert.equal(opts.launch, 'test');
      assert.equal(opts.limit, undefined);
      return new Blob([rows.map(x => 'line-' + x.id).join('\n')]);
    }
    const filtered = opts.beforeRow ? rows.filter(x => x.time < opts.beforeRow.time) : rows;
    const items = filtered.slice(0, opts.limit).map(x => ({ ...x, message: 'line-' + x.id }));
    const part = { items, logCursor: 'v1', stats: {total: rows.length}, more: filtered.length > opts.limit };
    rows.unshift({time: rows.length+1, id:String(rows.length+1)});
    return part;
  };
  ctx.result = await vm.runInContext('readLogWindow({}, 700, null, false, signal)', ctx);
  assert.equal(new Set(ctx.result.items.map(x => x.id)).size, 700);
  assert.equal(ctx.result.items.at(-1).id, '1');
  const initial = rows.length;
  await vm.runInContext("state={launch:'test'};exportRecords('logs', true)", ctx);
  const lines = copied.split('\n');
  assert.equal(exports, 1);
  assert.equal(lines.length, initial);
  assert.ok(lines.every((line, i) => line.endsWith('line-' + (initial - i))));
});

test('the first log page renders during a pending snapshot and live changes stay batched', async () => {
  const ctx = viewer();
  const draws = [];
  let requests = 0;
  Object.assign(ctx, {
    AbortController, composing: false, snapshotRequest: new AbortController(),
    api: async () => ({items: [{id: String(++requests), message: 'console'}], launches: {}}),
    updateView: keys => draws.push(['immediate', ...keys]),
    queueView: key => draws.push(['queued', key]),
  });
  vm.runInContext("state = {launch: 'current', activity: {logs: 1}}; page = 'logs'; ensureHistory()", ctx);
  await new Promise(setImmediate);
  assert.deepEqual(draws, [['immediate', 'history']]);
  assert.equal(vm.runInContext('historyResult.items[0].id', ctx), '1');
  vm.runInContext('state.activity.logs++; ensureHistory()', ctx);
  await new Promise(setImmediate);
  assert.deepEqual(draws[1], ['queued', 'history']);
  vm.runInContext('pausedLogs = true; state.activity.logs++; ensureHistory()', ctx);
  await new Promise(setImmediate);
  assert.equal(requests, 2);
});

test('late log responses do not paint another page and a first-load error is visible immediately', async () => {
  const ctx = viewer();
  const draws = [];
  Object.assign(ctx, {
    AbortController, composing: false,
    api: async () => ({items: [], launches: {}}),
    updateView: keys => draws.push([...keys]),
    queueView: key => draws.push([key]),
  });
  vm.runInContext("state = {launch: 'current', activity: {logs: 1}}; page = 'logs'; ensureHistory(); page = 'home'", ctx);
  await new Promise(setImmediate);
  assert.equal(draws.length, 0);
  ctx.api = async () => { throw Error('查询失败'); };
  vm.runInContext("invalidateHistory('logs'); page = 'logs'; ensureHistory()", ctx);
  await new Promise(setImmediate);
  assert.deepEqual(draws, [['history']]);
  assert.equal(vm.runInContext('!loadingRecords && historyError', ctx), '查询失败');
});

test('Gemini JSON heartbeats stay in the wire capture and out of content and fragment counts', () => {
  const ctx = viewer();
  const pulse = {candidates:[{content:{parts:[{text:''}],role:'model'},index:0}]};
  const text = {candidates:[{content:{parts:[{text:'hello'}],role:'model'},index:0}],modelVersion:'demo'};
  const terminal = {candidates:[{index:0,finishReason:'STOP'}],usageMetadata:{totalTokenCount:5}};
  const raw = JSON.stringify([pulse, text, pulse, terminal]);
  const pack = ctx.responsePack(raw);
  assert.equal(pack.raw, raw);
  assert.deepEqual(Array.from(pack.fragments, s => JSON.parse(s)), [text, terminal]);
  const merged = JSON.parse(pack.merged);
  assert.deepEqual(merged.candidates[0].content.parts, [{text:'hello'}]);
  assert.equal(merged.usageMetadata.totalTokenCount, 5);
  const signed = {candidates:[{content:{parts:[{text:'',thoughtSignature:'sig'}],role:'model'},index:0}]};
  assert.deepEqual(Array.from(ctx.fragments(JSON.stringify([pulse, signed]), false)), [JSON.stringify(signed)]);
  assert.equal(ctx.fragments(raw, true).length, 4);
});

test('capture pane prepares only selected responses and reuses the parsed result', () => {
  const ctx = viewer();
  const original = ctx.fragments;
  let calls = 0;
  ctx.fragments = (...args) => { calls++; return original(...args); };
  const record = {
    stream: true,
    data: {
      response: ['a','b'].map(content => 'data: ' + JSON.stringify({ choices: [{ delta: { content } }] }) + '\n\n').join(''),
      upstreamRounds: [{ sent: '1', upstream: '[[1],[2]]' }, { sent: '2', deferredUpstream: true }],
    },
  };
  const packs = ctx.capturePacks(record);
  assert.equal(calls, 0);
  assert.equal(JSON.parse(packs.response.merged).choices[0].message.content, 'ab');
  assert.equal(ctx.capturePacks(record), packs);
  assert.equal(packs.response.fragments.length, 2);
  assert.equal(calls, 1);
  assert.equal(packs.rounds[1].upstream.deferred, true);
  assert.equal(packs.rounds[0].upstream.fragments.length, 2);
  assert.equal(calls, 2);
});

test('export before loading a deferred upstream still uses the full server capture', async () => {
  const ctx = viewer();
  const record = { id: 'preview', rid: 'request', data: { request: 'q', response: 'a', deferredUpstream: true } };
  ctx.record = record;
  vm.runInContext("page = 'captures'; active = record.id; capDetail = record", ctx);
  ctx.api = async (action, data) => {
    assert.equal(action, 'exportCapture');
    assert.equal(data.id, record.id);
    return 'full';
  };
  const downloads = [];
  ctx.download = (name, data) => downloads.push([name, data]);
  await ctx.viewerAction('exportBody');
  assert.deepEqual(downloads, [['request.json', 'full']]);
});

test('layout boundaries preserve Unicode, literal markup and line breaks', () => {
  const ctx = viewer();
  const original = 'a'.repeat(4095) + '🍀' + 'x'.repeat(3230) + '\n' + 'b'.repeat(14500);
  const html = ctx.codeText(original);
  assert.match(html, /codeRuns/);
  assert.equal(html.replace(/<[^>]*>/g, ''), original);
  assert.ok(html.includes('🍀'));
  assert.doesNotMatch(ctx.codeText(original + '<img>'), /<img>/);
});

test('cross-block search counts one hit and never changes the text at the hit limit', () => {
  const ctx = viewer();
  ctx.document.createElement = () => ({
    parts: [],
    append(...items) { this.parts.push(...items); },
  });
  const nodes = ['ab', 'cdef', 'ab', 'cdefabc'].map(data => ({
    data, length: data.length,
    replaceWith(wrap) { this.value = wrap.parts.map(p => typeof p === 'string' ? p : p.textContent).join(''); },
  }));
  const hits = new Array(4999);
  ctx.markText(nodes, /abc/giu, hits);
  assert.equal(hits.length, 5000);
  assert.equal(hits.at(-1).map(m => m.textContent).join(''), 'abc');
  assert.equal(nodes.map(n => n.value ?? n.data).join(''), 'abcdefabcdefabc');
});

test('rawCode keeps interactive jsonTree for normal JSON and falls back to formatted plainCode for dense node graphs', () => {
  const ctx = viewer();
  const small = JSON.stringify({ model: 'pg-gemini-4-neon', messages: [{ role: 'user', content: 'hi' }] });
  const smallHtml = ctx.rawCode(small);
  assert.match(smallHtml, /^<div class="jsonTree">/);
  assert.match(smallHtml, /<details class="node" open>/);

  // Dense nested wire array under 160 KB bytes but exceeding 4000 JSON nodes
  const dense = [];
  for (let i = 0; i < 1200; i++) dense.push([[[null, 'x' + i]], [1, 2, 3]]);
  const denseStr = JSON.stringify(dense);
  assert(denseStr.length < 160000);
  const denseHtml = ctx.rawCode(denseStr);
  assert.match(denseHtml, /^<div class="plainCode">/);
  assert.doesNotMatch(denseHtml, /<details class="node"/);
  assert.match(denseHtml, /codeRuns/);
  assert.equal(JSON.parse(denseHtml.replace(/<[^>]*>/g, '').replace(/&quot;/g, '"').replace(/&amp;/g, '&').replace(/&lt;/g, '<').replace(/&gt;/g, '>')).length, 1200);
});

test('inline base64 image previews support every client protocol and wire format', () => {
  const ctx = viewer();
  const sampleB64 = 'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII='.repeat(2);
  const bigAudio = 'UklGR' + 'A'.repeat(3000);
  const payload = JSON.stringify({
    openai: { type: 'image_url', image_url: { url: 'data:image/png;base64,' + sampleB64 } },
    gemini: { inlineData: { mimeType: 'image/webp', data: sampleB64 } },
    responses: { type: 'image_generation_call', output_format: 'png', result: sampleB64 },
    interactions: { type: 'image', data: sampleB64, mime_type: 'image/jpeg' },
    wirePair: ['image/jpeg', sampleB64],
    audio: { inlineData: { mimeType: 'audio/wav', data: bigAudio } },
  });
  const html = ctx.rawCode(payload);
  assert.match(html, /^<div class="jsonTree">/);
  // Four client formats and a wire image, plus one audio pill.
  assert.equal((html.match(/<img class="mediaThumb"/g) || []).length, 5);
  assert.equal((html.match(/查看 Base64/g) || []).length, 6);
  assert.match(html, /PNG 图片/);
  assert.match(html, /WEBP 图片/);
  assert.match(html, /JPG 图片/);
  assert.match(html, /AUDIO\/WAV/);
  // Raw base64 is NOT dumped into the initial DOM until toggled
  assert.doesNotMatch(html, /UklGRAAAAA/);
});

test('truncated JSON previews stay indented and syntax-highlighted, and auto-load archived request in viewer', async () => {
  const ctx = viewer();
  const truncated = '{"model":"pg-gemini-4-neon","count":3,"messages":[{"role":"user","content":"hello world\n…（仅显示预览，可导出完整请求）';
  const html = ctx.rawCode(truncated);
  assert.match(html, /^<div class="plainCode">/);
  assert.match(html, /<b>&quot;model&quot;<\/b>: <span class="str">&quot;pg-gemini-4-neon&quot;<\/span>/);
  assert.match(html, /<span class="lit">3<\/span>/);
  assert.match(html, /<div class="truncNote">…（仅显示预览，可导出完整请求）<\/div>/);

  // Truncated mid-base64 image preview shows clean image notice instead of raw base64 wall
  const truncImg = '{"messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"data:image/png;base64,' + 'A'.repeat(400) + '\n…（仅显示预览，可导出完整请求）';
  const truncImgHtml = ctx.renderPreviewSnippet(truncImg, true);
  assert.match(truncImgHtml, /PNG 图片（预览已截断，展开可查看完整图片）/);
  assert.doesNotMatch(truncImgHtml, /AAAAAAAAAAAAAAAA/);

  // Auto-load archived request (<= 4 MB) when viewer opens
  const fullReq = JSON.stringify({ model: 'pg-gemini-4-neon', messages: [{ role: 'user', content: 'FULL_REQUEST_BODY' }] });
  let exportedPart = null;
  let refreshedSide = null;
  const mockViewer = { open: true, dataset: {}, querySelectorAll: () => [], replaceChildren() {}, addEventListener() {} };
  ctx.document.querySelector = () => mockViewer;
  ctx.api = async (action, payload) => {
    if (action === 'exportCapture') {
      exportedPart = payload.part;
      return { text: async () => fullReq };
    }
    throw new Error('unexpected ' + action);
  };
  ctx.refreshViewer = (side) => { refreshedSide = side; };
  const rec = {
    id: 'cap-auto',
    rid: 'req-auto',
    requestParts: { 0: 4 },
    data: { request: truncated, response: '{"ok":true}' },
  };
  ctx.rec = rec;
  vm.runInContext("page = 'captures'; active = rec.id; capDetail = rec; viewSides.request = 'request';", ctx);
  await ctx.loadArchivedRequest(rec);
  assert.equal(exportedPart, 0);
  assert.equal(refreshedSide, 'request');
  assert.equal(ctx.capturePacks(rec).request.fullLoaded, true);
  assert.equal(ctx.capturePacks(rec).request.raw, fullReq);
});

test('Responses captures keep named SSE fragments and show output items once', () => {
  const ctx = viewer();
  const response = {
    id: 'resp_test', object: 'response', status: 'completed', usage: { total_tokens: 7 },
    output: [
      { type: 'message', role: 'assistant', content: [{ type: 'output_text', text: 'hello' }] },
      { type: 'function_call', call_id: 'fc_test', name: 'check', arguments: '{"x":1}' },
    ],
  };
  const events = [
    { type: 'response.created', response: { id: 'resp_test', output: [] } },
    { type: 'response.output_text.delta', output_index: 0, delta: 'hello' },
    { type: 'response.output_item.done', output_index: 0, item: response.output[0] },
    { type: 'response.output_item.done', output_index: 1, item: response.output[1] },
    { type: 'response.completed', response },
  ];
  const raw = ': keepalive\r\n\r\n' + events.map((f) =>
    'event: ' + f.type + '\r\ndata: ' + JSON.stringify(f) + '\r\n\r\n').join('');
  const pack = ctx.capturePacks({ protocol: 'Responses', stream: true, data: { response: raw } }).response;
  assert.equal(pack.raw, raw);
  assert.deepEqual(Array.from(pack.fragments, (s) => JSON.parse(s)), events);
  assert.deepEqual(JSON.parse(pack.merged), response);
  assert.deepEqual(JSON.parse(ctx.mergeClient(pack.fragments.slice(0, -1))).output, response.output);
  const legacy = ctx.responsePack(': keepalive\n\ndata: {"choices":[{"delta":{"content":"hi"}}]}\n\ndata: {"choices":[{"delta":{},"finish_reason":"stop"}]}\n\ndata: [DONE]\n\n');
  assert.equal(JSON.parse(legacy.merged).choices[0].message.content, 'hi');
});

test('Interactions captures assemble ordered steps, media, signatures, split calls and final usage', () => {
  const ctx = viewer();
  const events = [
    { event_type: 'interaction.created', interaction: { id: 'i1', model: 'm', status: 'in_progress' } },
    { event_type: 'step.start', index: 0, step: { type: 'thought' } },
    { event_type: 'step.delta', index: 0, delta: { type: 'thought_summary', content: { type: 'text', text: 'why' } } },
    { event_type: 'step.delta', index: 0, delta: { type: 'thought_signature', signature: 'sig' } },
    { event_type: 'step.stop', index: 0 },
    { event_type: 'step.start', index: 1, step: { type: 'model_output' } },
    { event_type: 'step.delta', index: 1, delta: { type: 'text', text: 'A' } },
    { event_type: 'step.delta', index: 1, delta: { type: 'text', text: 'B' } },
    { event_type: 'step.delta', index: 1, delta: { type: 'text_annotation_delta', annotations: [{ type: 'url_citation', start_index: 0, end_index: 2 }] } },
    { event_type: 'step.delta', index: 1, delta: { type: 'image', data: 'AQID', mime_type: 'image/png' } },
    { event_type: 'step.stop', index: 1 },
    { event_type: 'step.start', index: 3, step: { type: 'function_call', id: 'b', name: 'testB', arguments: {} } },
    { event_type: 'step.start', index: 2, step: { type: 'function_call', id: 'a', name: 'testA', arguments: {} } },
    { event_type: 'step.delta', index: 2, delta: { type: 'arguments_delta', arguments: '{"x":' } },
    { event_type: 'step.delta', index: 3, delta: { type: 'arguments_delta', arguments: '{"y":2}' } },
    { event_type: 'step.delta', index: 2, delta: { type: 'arguments_delta', arguments: '1}' } },
    { event_type: 'step.stop', index: 2 }, { event_type: 'step.stop', index: 3 },
    { event_type: 'interaction.completed', interaction: { id: 'i1', status: 'requires_action', usage: { total_tokens: 12 } } },
  ];
  const raw = events.map((f) => 'event: ' + f.event_type + '\ndata: ' + JSON.stringify(f) + '\n\n').join('') +
    'event: done\ndata: [DONE]\n\n';
  const pack = ctx.responsePack(raw);
  assert.equal(pack.fragments.length, events.length);
  assert.deepEqual(JSON.parse(pack.merged), {
    id: 'i1', model: 'm', status: 'requires_action', usage: { total_tokens: 12 }, steps: [
      { type: 'thought', signature: 'sig', summary: [{ type: 'text', text: 'why' }] },
      { type: 'model_output', content: [{ type: 'text', text: 'AB', annotations: [{ type: 'url_citation', start_index: 0, end_index: 2 }] }, { type: 'image', data: 'AQID', mime_type: 'image/png' }] },
      { type: 'function_call', id: 'a', name: 'testA', arguments: { x: 1 } },
      { type: 'function_call', id: 'b', name: 'testB', arguments: { y: 2 } },
    ],
  });
});

test('Interactions preserves unquoted integer IDs in merged view and copy, with or without argument deltas', () => {
  const ctx = viewer();
  const id = '9007199254740993';
  const args = '{"id":' + id + ',"nested":[-' + id + '],"text":"escaped \\"},[ and 12345678901234567"}';
  for (const delta of [false, true]) {
    const frames = [
      '{"event_type":"step.start","step" : {"type":"function_call","name":"read","arguments":' +
        (delta ? '{}' : args) + '} , "index":0}',
      ...(delta ? [args.slice(0, 12), args.slice(12)].map((s) => JSON.stringify({
        event_type: 'step.delta', index: 0, delta: { type: 'arguments_delta', arguments: s },
      })) : []),
      '{"event_type":"step.stop","index":0}',
      '{"event_type":"interaction.completed","interaction":{"status":"requires_action","id":"a"}}',
    ];
    const raw = frames.map((f) => 'data: ' + f + '\n\n').join('');
    const pack = ctx.responsePack(raw);
    assert.equal(ctx.bodyText(pack, 'merged'), pack.merged);
    assert.ok(pack.merged.includes('"arguments":' + args), pack.merged);
    assert.equal(JSON.parse(pack.merged).steps[0].arguments.text, JSON.parse(args).text);
    assert.ok(ctx.rawCode(pack.merged).includes(id));
    assert.equal(pack.raw, raw);
  }
});

test('Gemini IDs survive view, copy and JSON formatting on engines with and without rawJSON', () => {
  for (const legacy of [false, true]) {
    const ctx = viewer(legacy);
    const id = '9007199254740993', other = '-18446744073709551615';
    const args = '{"n":' + id + ',"more":[' + other + '],"text":"\\u0000' + id + '","\\u0000key":"abc\\\"' + id + '"}';
    const frame = '{"candidates":[{"content":{"parts":[{"functionCall":{"name":"f","args":' + args + '}}]}}]}';
    const done = '{"candidates":[{"finishReason":"STOP"}]}';
    const data = ctx.parseExactJSON(args);
    assert.equal(data.n, BigInt(id));
    assert.equal(data.text, '\0' + id);
    assert.equal(data['\0key'], 'abc"' + id);
    assert.equal(ctx.stringifyExactJSON(data), args);
    const pretty = ctx.stringifyExactJSON(data, 2, (k, v) => k === 'text' ? undefined : v);
    assert.ok(pretty.includes(id) && pretty.includes(other) && !pretty.includes('"text"'));
    for (const raw of ['[' + frame + ',' + done + ']', 'data: ' + frame + '\n\ndata: ' + done + '\n\n']) {
      const pack = ctx.responsePack(raw);
      assert.equal(pack.fragments[0], frame);
      assert.ok(pack.merged.includes(args), pack.merged);
      assert.equal(ctx.bodyText(pack, 'merged'), pack.merged);
      assert.ok(ctx.rawCode(pack.merged).includes(id));
    }
  }
});

test('only old-filter rows are inert while the requested list is pending', async () => {
  const { requests, run, settle } = filterHarness();
  requests[0].reply('ok');
  await settle();
  assert.equal(run("state.activity.calls++; ensureHistory(); staleRecordRows()"), false);
  assert.equal(run("scopeProtocol = 'Gemini'; ensureHistory(); staleRecordRows()"), true);
  requests.at(-1).reply('gem');
  await settle();
  assert.equal(run('staleRecordRows()'), false);
});

test('phone detail loads its request archive on first open, but only once', async () => {
  const ctx = viewer();
  const calls = [];
  Object.assign(ctx, {
    AbortController, composing: false, callTokens: () => null,
    refreshViewer() {}, updateView() {}, api: async (action, opts) => {
      calls.push(action);
      if (action === 'exportCapture') return 'full';
      return {id: opts.id, requestParts: {0: 1}, data: {request: 'preview'}};
    },
  });
  ctx.document.querySelector = () => ({open:false, hasChildNodes: () => false});
  vm.runInContext("narrow.matches = true; state = {active: []}; page = 'captures'; active = 'x'; detailOn = true; pane = 'request'; loadDetail()",ctx);
  await new Promise(setImmediate);
  assert.equal(vm.runInContext("loadDetail(); capturePacks(capDetail).request.raw",ctx), 'full');
  assert.deepEqual(calls, ['detail','exportCapture']);
});

test('removing a linked response refreshes an open call, routine additions do not', async () => {
  const ctx = viewer();
  let requests = 0;
  Object.assign(ctx, {
    AbortController, composing:false, callTokens: () => null, updateView() {},
    api:async () => ({id:'x',capture:++requests === 1 ? 'archive' : ''}),
  });
  ctx.document.querySelector = () => ({open:false, hasChildNodes: () => false});
  const run = script => vm.runInContext(script,ctx);
  run("state = {active: [], activity: {links:0,captures:1}}; page='calls';active='x';detailOn=true;loadDetail()");
  await new Promise(setImmediate);
  assert.equal(run('callDetail.capture'),'archive');
  run('state.activity.captures++;loadDetail()');
  assert.equal(requests,1);
  run('state.activity.links++;loadDetail()');
  await new Promise(setImmediate);
  assert.equal(run('callDetail.capture'),'');
  assert.equal(requests,2);
});

test('mobile append transfers only the next page and respects a server order reset', async () => {
  for (const kind of ['calls', 'captures']) {
    const {requests,run,settle} = filterHarness();
    requests.shift().reply('desktop');
    await settle();
    run("narrow.matches = true; page='" + kind + "'; ensureHistory()");
    const first = requests.shift();
    assert.equal(first.opts.window, true);
    assert.equal(first.opts.limit, 20);
    const rows = (start,n) => Array.from({length:n}, (_,i) => ({id:'row-'+(i+start),status:200}));
    first.reply('',{windowCursor:'one',windowOffset:0,items:rows(0,20),before:20});
    await settle();
    run("pageNo++; ensureHistory()");
    const next = requests.shift();
    assert.equal(next.opts.windowCursor, 'one');
    assert.equal(next.opts.offset, 20);
    assert.equal(next.opts.limit, 20);
    next.reply('',{windowCursor:'two',windowOffset:20,items:rows(20,20),before:40});
    await settle();
    assert.equal(run("historyResult.refreshFrom"),'one');
    assert.equal(run("historyResult.appendOnly"),true);
    assert.equal(run("historyResult.items.length"),40);
    run("pageNo++; ensureHistory()");
    const last = requests.shift();
    assert.equal(last.opts.offset,40);
    last.reply('',{windowCursor:'new',windowOffset:0,items:rows(12,60),before:0});
    await settle();
    assert.equal(run("historyResult.appendOnly"),false);
    assert.equal(run("historyResult.items.length"),60);
    assert.equal(run("historyResult.items[0].id"),'row-12');
  }
});
