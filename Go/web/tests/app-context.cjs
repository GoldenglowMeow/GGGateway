'use strict';
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

// Mount the console without rendering until the fixture's state is restored.
module.exports = function mountConsole(ctx, page) {
  Object.assign(ctx, {
    URLSearchParams, AbortController, setTimeout, clearTimeout, innerWidth: 1400, innerHeight: 900,
    location: { hash: '', pathname: '/' }, sessionStorage: { getItem() {} },
    history: { replaceState() {} }, setInterval() {}, ResizeObserver: class {},
    getComputedStyle: () => ({ getPropertyValue: () => '' }),
  });
  const element = { addEventListener() {}, setAttribute() {}, querySelector: () => ({}) };
  ctx.document.querySelector = (selector) => selector.includes('[open]') ? null : element;
  ctx.document.documentElement ??= { classList: {} };
  ctx.document.documentElement.classList.toggle = () => {};
  vm.runInContext('const initial = state; state = null', ctx);
  const file = path.join(__dirname, '..', 'app.js');
  vm.runInContext(fs.readFileSync(file, 'utf8'), ctx, { filename: file });
  vm.runInContext("state = initial; page = " + JSON.stringify(page), ctx);
  return ctx;
};
