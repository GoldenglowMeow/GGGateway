'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

function harness() {
  const events = {}, frames = [], timers = [], draws = [];
  let busy = false;
  const listen = (type, f) => { events[type] = f; };
  const ctx = vm.createContext({
    TextDecoder, ReadableStream, AbortController,
    document: { hidden: false, addEventListener: listen },
    window: { addEventListener: listen },
    state: { launch: 'start', revision: 1, active: [], accounts: [{ id: 'a' }] },
    access: 'test', changingPassword: false, saving: false, composing: false,
    requestVersion: 0, refreshTimer: null, offline: false, running: true,
    clearTimeout() {}, setTimeout(fn, ms) { timers.push({fn, ms}); },
    requestAnimationFrame(fn) { frames.push(fn); return frames.length; },
    cancelAnimationFrame() {},
    popAction: '', hidePopup() {}, busyView: () => busy,
    useState(value) { ctx.state = value; }, updateView(fields) { draws.push([...fields].sort()); },
  });
  const file = path.join(__dirname, '..', 'live.js');
  vm.runInContext(fs.readFileSync(file, 'utf8'), ctx, { filename: file });
  return { ctx, events, frames, timers, draws, setBusy(value) { busy = value; } };
}

test('SSE reader preserves split UTF-8, CRLF, comments, multiple lines and frame boundaries', async () => {
  const { ctx } = harness();
  const data = new TextEncoder().encode(': keepalive\r\n\r\nevent: ready\r\ndata: {}\r\n\r\n' +
    'event: patch\ndata: {"label": "账号🌸",\ndata: "revision":3}\n\n' +
    'event: patch\ndata: {"unfinished":1}');
  for (const width of [1, 7, data.length]) {
    const seen = [];
    const body = new ReadableStream({ start(c) {
      for (let i = 0; i < data.length; i += width) c.enqueue(data.slice(i, i + width));
      c.close();
    }});
    await ctx.readEvents(body, (type, value) => seen.push([type, value]), () => {});
    assert.deepEqual(JSON.parse(JSON.stringify(seen)), [['ready', {}], ['patch', { label: '账号🌸', revision: 3 }]]);
    assert.equal(body.locked, false);
  }
});

test('only changed key data dismisses an open overview picker and unblocks the new state', () => {
  const { ctx, frames, setBusy } = harness();
  ctx.popAction = 'overviewKeys';
  ctx.$ = () => ({hidden: false});
  ctx.state.keys = [{id:'a', enabled:true}, {id:'b', enabled:true}];
  ctx.state.keyMasks = {a:'••••1234', b:'••••5678'};
  setBusy(true);
  let closed = 0;
  ctx.hidePopup = () => { closed++; setBusy(false); };
  vm.runInContext('queuedState = {keys:state.keys, keyMasks:{...state.keyMasks}}; queueView()', ctx);
  frames.shift()();
  assert.equal(closed, 0);
  vm.runInContext("queuedState.keys = [{id:'b', enabled:true}]; queueView()", ctx);
  frames.shift()();
  assert.equal(closed, 1);
  assert.equal(ctx.state.keys[0].id, 'b');
});

test('one frame coalesces changes and unchanged objects keep identity during editing', () => {
  const { ctx, frames, draws, timers, setBusy } = harness();
  const original = ctx.state.accounts;
  setBusy(true);
  vm.runInContext("queuedState = { revision: 2, accounts: [{id:'a'}], started: 7 }; queueView('history'); queueView('detail')", ctx);
  assert.equal(frames.length, 1);
  frames.shift()();
  assert.equal(ctx.state.revision, 1);
  vm.runInContext("Object.assign(queuedState, {revision: 4, started: 8, signers: {}})", ctx);
  setBusy(false);
  timers.at(-1).fn();
  frames.shift()();
  assert.equal(ctx.state.revision, 4);
  assert.equal(ctx.state.started, 8);
  assert.equal(ctx.state.accounts, original);
  assert.deepEqual(draws, [['detail', 'history', 'signers', 'started']]);
});

test('replay and receiving controls stay live while a dialog defers unrelated updates', () => {
  const { ctx, frames, draws, setBusy } = harness();
  const changes = [];
  ctx.state.replay = {id:'a', token:'first'};
  ctx.state.receiving = [];
  ctx.syncReplayControls = (replay, receiving) => changes.push([replay, receiving, ctx.state.replay?.token]);
  setBusy(true);
  vm.runInContext("queuedState = {revision:2, started:7, replay:null, receiving:['call']}; queueView()", ctx);
  frames.shift()();
  assert.equal(ctx.state.replay, null);
  assert.deepEqual([...ctx.state.receiving], ['call']);
  assert.equal(ctx.state.revision, 1);
  assert.equal(ctx.state.started, undefined);
  vm.runInContext("Object.assign(queuedState, {revision:3, replay:{id:'a', token:'next'}}); queueView()", ctx);
  frames.shift()();
  assert.deepEqual(changes, [[true, true, undefined], [true, false, 'next']]);
  assert.equal(draws.length, 0);
  setBusy(false);
  ctx.queueView();
  frames.shift()();
  assert.equal(ctx.state.revision, 3);
  assert.equal(changes.length, 2);
  assert.deepEqual(draws, [['started']]);
});

test('an interrupted stream backs off, falls back to polling, and retries SSE', async () => {
  const { ctx, timers, events } = harness();
  let requests = 0, polls = 0;
  ctx.api = async () => { requests++; throw Error('offline'); };
  ctx.run = () => {};
  ctx.refresh = () => { polls++; };
  await ctx.connectStream();
  assert(timers.at(-1).ms >= 750 && timers.at(-1).ms < 1000);
  await timers.at(-1).fn();
  assert(timers.at(-1).ms >= 1500 && timers.at(-1).ms < 1800);
  await timers.at(-1).fn();
  assert.equal(polls, 1);
  ctx.schedule();
  assert.equal(timers.at(-1).ms, 3000);
  ctx.document.hidden = true;
  events.visibilitychange();
  await ctx.connectStream();
  assert.equal(requests, 3);
  ctx.document.hidden = false;
  vm.runInContext('pollUntil = Date.now() - 1', ctx);
  events.visibilitychange();
  assert.equal(timers.at(-1).ms, 0);
  await timers.at(-1).fn();
  assert.equal(requests, 4);
});

test('an obsolete stream cannot change state after logout', async () => {
  const { ctx, frames } = harness();
  let writer;
  ctx.api = async () => ({
    ok: true, headers: { get: () => 'text/event-stream; charset=utf-8' },
    body: new ReadableStream({ start(c) { writer = c; } }),
  });
  const task = ctx.connectStream();
  ctx.resetUpdates();
  writer.enqueue(new TextEncoder().encode('event: ready\ndata: {}\n\nevent: patch\ndata: {"revision":5}\n\n'));
  writer.close();
  await task;
  assert.equal(frames.length, 0);
  assert.equal(ctx.state.revision, 1);
});

test('settings keep the live service controls in sync without repainting a focused input', () => {
  const { ctx, frames, setBusy, draws } = harness();
  let bars = 0;
  Object.assign(ctx, {page: 'settings', born: 0, running: false, phone: () => true, saveStatus: () => bars++});
  setBusy(true);
  for (const [runId,started] of [['one', 5], ['', null]]) {
    ctx.next = { revision: 3, runId, started };
    vm.runInContext('queuedState = next; queueView()',ctx);
    frames.shift()();
    assert.equal(ctx.state.runId, runId);
    assert.equal(ctx.running, Boolean(started));
    assert.equal(ctx.state.revision, 1);
    assert.deepEqual(draws, []);
  }
  assert.equal(bars, 2);
});

test('finishing a failed save restores updates when foregrounded mid-save', () => {
  const {ctx, events, timers} = harness();
  ctx.saving = true;
  ctx.document.hidden = true;
  events.visibilitychange();
  ctx.document.hidden = false;
  events.visibilitychange();
  assert.equal(timers.length, 0);
  ctx.saving = false;
  ctx.resumeAfterSave();
  assert.equal(timers.length, 1);
  assert.equal(timers[0].fn, ctx.connectStream);
  vm.runInContext('liveRequest = new AbortController()',ctx);
  ctx.resumeAfterSave();
  assert.equal(timers.length, 1);
});
