'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

function harness() {
  const notices = [], patches = [];
  const box = {
    dataset: {}, open: false, showModal() { this.open = true; },
    close() { this.open = false; this.onclose?.(); }, replaceChildren() { this.innerHTML = ''; },
  };
  const button = { dataset: {replayId:'capture'} };
  const mark = { dataset: {replayMark:'capture', saved:'响应已保存'}, classList: {contains: () => true} };
  const reader = {
    open: true,
    querySelectorAll: selector => selector === '[data-replay-id]' ? [button] : [mark],
  };
  const nodes = { '#rpDialog':box, '#viewer':reader, '#root':{querySelectorAll: () => []} };
  const ctx = vm.createContext({
    window: { matchMedia: () => ({ matches:false }) },
    document: {querySelector: s => s === '#rpDialog[open]' ? box.open && box : nodes[s]},
    patchElement(el, html) { if (el) patches.push(html); },
    toast: msg => notices.push(msg), navStep: 1,
  });
  for (const name of ['artwork', 'views', 'replay']) {
    const file = path.join(__dirname, '..', name + '.js');
    vm.runInContext(fs.readFileSync(file, 'utf8'), ctx, {filename:file});
  }
  const state = vm.runInContext("state = {launch:'run', replay:null}", ctx);
  const record = {id:'capture', key:'local', model:'model', protocol:'Gemini', delivery:'sync', time:Date.now()};
  return {ctx, state, record, box, reader, patches, notices};
}

test('a remote cancellation or replacement closes the old dialog and patches only reader controls', () => {
  const {ctx, state, record, box, reader, patches} = harness();
  const ticket = {...record, token:'one', until:Date.now()+240000};
  ctx.replayDialog(ticket, ticket, 'answer', true);
  ctx.syncReplayControls(true, false);
  assert.equal(box.open, false);
  assert.deepEqual(patches.splice(0).map(html => /replayOpen:capture|响应已保存/.test(html)), [true,true]);
  reader.open = false;
  ctx.replayDialog({...record, id:'other'}, ticket, 'another answer');
  state.replay = {...ticket, token:'two'};
  ctx.syncReplayControls(true, false);
  assert.equal(box.open, false);
  assert.match(patches[0], /replayCancel:two/);
  assert.match(patches[1], /待回放/);
});

test('confirmation respects the capture lifetime and tool warning sent by the server', async () => {
  const {ctx, record, box, notices} = harness();
  const expiresAt = Date.now() + 90000;
  ctx.replayDialog({...record, tool:true, expiresAt}, null, 'answer');
  assert.match(box.innerHTML, /原记录将在 .*01:30.*过期/);
  assert.doesNotMatch(box.innerHTML, /5 分钟/);
  assert.match(box.innerHTML, /客户端可能再次执行/);
  ctx.checkReplayExpiry(expiresAt);
  assert.equal(box.open, false);
  assert.deepEqual(notices, ['原记录已过期']);
  await ctx.replayCommand('replayConfirm');
  assert.match(ctx.replayWindow(null), /5 分钟/);
});

test('a remote device uses the gateway clock for the preview and the waiting countdown', () => {
  const {ctx} = harness();
  const server = Date.UTC(2026, 6, 10, 12, 0, 0);
  ctx.local = server + 120000;
  vm.runInContext('Date.now = () => local', ctx);
  ctx.syncReplayClock(new Date(server).toUTCString());
  assert.equal(ctx.replayRemaining(server + 300000), '05:00');
  assert.match(ctx.replayWindow(server + 90000), /01:30/);
  ctx.local += 1000;
  assert.equal(ctx.replayRemaining(server + 300000), '04:59');
  ctx.syncReplayClock(null);
  assert.equal(ctx.replayRemaining(ctx.local + 60000), '01:00');
});

test('late previews cannot reopen a dialog after leaving a detail or closing its reader', async () => {
  for (const leave of [h => h.ctx.navStep--, h => { h.reader.open = false; }]) {
    const h = harness();
    h.ctx.api = async () => ({record:h.record, pending:null, excerpt:'answer'});
    const task = h.ctx.replayCommand('replayOpen', h.record.id);
    leave(h);
    await task;
    assert.equal(h.box.open, false);
  }
});

test('confirmation sends the reviewed ticket and tool decision without forcing a page repaint', async () => {
  const {ctx, record, box} = harness();
  const refreshes = [];
  ctx.refresh = (force = false) => refreshes.push(force);
  ctx.api = async (action, command) => {
    assert.equal(action, 'replay');
    assert.deepEqual({...command}, {op:'arm', id:'capture', token:'one', confirmTool:true});
  };
  ctx.replayDialog({...record, tool:true}, {id:'other', token:'one', time:record.time}, 'answer');
  await ctx.replayCommand('replayConfirm');
  assert.equal(box.open, false);
  assert.deepEqual(refreshes, [false]);
});
