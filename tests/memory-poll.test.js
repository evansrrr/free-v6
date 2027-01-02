'use strict';

// P0-4 内存卡轮询门控：只在仪表盘可见时采样 get_memory_usage；其它视图
// 与窗口隐藏时暂停，切回仪表盘时立即补采一次。

const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const vm = require('node:vm');

const {
  shouldSampleMemory,
  shouldRefreshOnViewChange,
  MEMORY_REFRESH_MS,
} = require('../web/lib/memory-poll.js');

test('samples the memory card only while the dashboard is visible', () => {
  assert.equal(shouldSampleMemory('dashboard', false), true);
  assert.equal(shouldSampleMemory('dashboard', true), false, 'a hidden window pauses polling');
  assert.equal(shouldSampleMemory('settings', false), false, 'the settings view pauses polling');
  assert.equal(shouldSampleMemory('proxies', false), false, 'the proxies view pauses polling');
  assert.equal(shouldSampleMemory(undefined, false), false);
});

test('refreshes immediately when returning to the dashboard, not when leaving it', () => {
  assert.equal(shouldRefreshOnViewChange('settings', 'dashboard'), true);
  assert.equal(shouldRefreshOnViewChange('proxies', 'dashboard'), true);
  assert.equal(shouldRefreshOnViewChange('dashboard', 'settings'), false);
  assert.equal(shouldRefreshOnViewChange('dashboard', 'dashboard'), false);
});

test('keeps the documented 3-5 s refresh interval', () => {
  assert.ok(
    MEMORY_REFRESH_MS >= 3000 && MEMORY_REFRESH_MS <= 5000,
    `unexpected refresh interval: ${MEMORY_REFRESH_MS}`,
  );
});

// 浏览器路径：没有 module.exports 时必须挂到全局（index.html 在 app.js 之前
// 直接 <script> 它；只测 require 路径会漏掉这种"只在浏览器里坏"的问题）。
test('exposes FreeV6MemoryPoll on the global when loaded as a classic script', () => {
  const context = {};
  context.globalThis = context;
  vm.createContext(context);
  vm.runInContext(fs.readFileSync('web/lib/memory-poll.js', 'utf8'), context);
  assert.equal(typeof context.FreeV6MemoryPoll.shouldSampleMemory, 'function');
  assert.equal(context.FreeV6MemoryPoll.shouldSampleMemory('dashboard', false), true);
});

test('index.html loads the memory-poll helper before app.js', () => {
  const html = fs.readFileSync('web/index.html', 'utf8');
  const libAt = html.indexOf('src="lib/memory-poll.js"');
  const appAt = html.indexOf('src="app.js"');
  assert.ok(libAt >= 0, 'index.html must include lib/memory-poll.js');
  assert.ok(appAt > libAt, 'lib/memory-poll.js must load before app.js');
});
