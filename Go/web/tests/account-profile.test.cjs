'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

test('account refresh is available without starting the API and reports a missing address', async () => {
  const events = { addEventListener() {} };
  const notices = [], requests = [];
  const row = { enabled: true };
  const ctx = vm.createContext({
    document: events, window: events, state: {}, running: false,
    api: async (method, args) => requests.push([method, args.action, args.id]),
    refresh: async () => {}, account: () => row, toast: text => notices.push(text),
  });
  vm.runInContext(fs.readFileSync(path.join(__dirname, '../accounts.js'), 'utf8'), ctx);
  assert.equal(ctx.canRefresh(row), true);
  assert.equal(ctx.canRefresh({ enabled: false }), false);
  assert.equal(ctx.canRefresh({ ...row, problem: '需要验证' }), false);
  for (const reason of ['starting', 'paused']) {
    ctx.state[reason] = true;
    assert.equal(ctx.canRefresh(row), false);
    ctx.state[reason] = false;
  }
  await ctx.accountEdit('refresh', 'id');
  row.email = 'user@example.invalid';
  await ctx.accountEdit('refresh', 'id');
  assert.deepEqual(requests, [['account', 'refresh', 'id'], ['account', 'refresh', 'id']]);
  assert.deepEqual(notices, ['已刷新账号，暂未获取到邮箱', '已刷新账号']);
});
