'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

function panelContext(href = 'https://panel.gggateway.invalid/') {
  let receive, pageError;
  const messages = [];
  const ctx = vm.createContext({
    crypto: require('node:crypto').webcrypto,
    chrome: { webview: {
      addEventListener(type, cb) { assert.equal(type, 'message'); receive = cb; },
      postMessage(value) { messages.push(JSON.parse(value)); },
    }},
    ReadableStream, DOMException, atob, Response,
    location: {href},
    addEventListener(type, cb) { if(type === 'error') pageError=cb; },
  });
  vm.runInContext('window = top = globalThis;', ctx);
  vm.runInContext(fs.readFileSync(path.join(__dirname, '..', 'panel.js'), 'utf8'), ctx);
  if (ctx.ggPanel) assert.deepEqual(messages.shift(), {op:'boot'});
  return { ctx, messages, receive: data => receive({data}), error: e=>pageError(e) };
}

test('the bridge belongs to the bundled document only, including inside another WebView2', () => {
  for (const url of ['https://panel.gggateway.invalid.example/', 'http://localhost:18080/', 'https://panel.gggateway.invalid/other']) {
    assert.equal(panelContext(url).ctx.ggPanel, undefined);
  }
  const {ctx, messages, receive} = panelContext();
  ctx.ggPanel.theme(true, '#0d0e11');
  ctx.ggPanel.unsaved = () => true;
  receive({op: 'closeQuery', id: '5'});
  ctx.ggPanel.unsaved = () => false;
  receive({op: 'closeQuery', id: '6'});
  assert.deepEqual(messages, [{op:'theme',dark:true,color:'#0d0e11'}, {op:'closeReply',id:'5',dirty:true},
    {op:'closeReply',id:'6',dirty:false}]);
});

test('native responses preserve status, UTF-8 across chunks and abort the live stream', async () => {
  const {ctx, messages, receive} = panelContext();
  const response = ctx.ggPanel.request('settings', {port: 18080});
  const { id } = messages[0];
  assert.deepEqual(messages[0], {id,op:'call',action:'settings',body:{port:18080}});
  receive({id, status:400, type:'application/json'});
  const data = Buffer.from('{"error":"端口已被占用"}');
  receive({id,data:data.subarray(0,11).toString('base64')});
  receive({id,data:data.subarray(11).toString('base64')});
  receive({id,done:true});
  const res = await response;
  assert.equal(res.status,400);
  assert.deepEqual(await res.json(), {error:'端口已被占用'});
  const controller = new AbortController();
  const stream = ctx.ggPanel.request('events', {}, controller.signal);
  const eventID = messages.at(-1).id;
  receive({id:eventID, status:200, type:'text/event-stream; charset=utf-8'});
  const reader = (await stream).body.getReader();
  const pending = reader.read();
  controller.abort();
  await assert.rejects(pending, {name:'AbortError'});
  assert.deepEqual(messages.at(-1), {id:eventID,op:'cancel'});
});


test('mapped WebView2 entry initializes the same bridge and reports early JS errors without their contents', () => {
  const panel = panelContext('https://panel.gggateway.invalid/index.html');
  assert.ok(panel.ctx.ggPanel);
  panel.error({filename:'https://panel.gggateway.invalid/app.js', lineno:81,
    error:{name:'TypeError', message:'sensitive value'}});
  assert.deepEqual(panel.messages,[{op:'bootError',file:'app.js',line:81,fault:'TypeError'}]);
  assert.equal(panelContext('https://panel.gggateway.invalid/index.html?admin=1').ctx.ggPanel,undefined);
});
