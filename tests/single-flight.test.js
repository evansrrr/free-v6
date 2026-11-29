'use strict';

// R9-1：状态轮询的单飞行为。helper 半死时 interval 每 3s 触发一次，但同一
// 时刻只能有一个 /status 在飞；晚到的旧响应也不会再覆盖新状态。

const test = require('node:test');
const assert = require('node:assert/strict');

const { createSingleFlight } = require('../web/lib/single-flight.js');
const fs = require('node:fs');
const vm = require('node:vm');

function deferred() {
  let resolve;
  let reject;
  const promise = new Promise((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

test('runs the task and returns its value', async () => {
  const wrapped = createSingleFlight(async (a, b) => a + b);
  assert.equal(await wrapped(1, 2), 3);
});

test('skips a second call while the first is still in flight', async () => {
  const gate = deferred();
  let calls = 0;
  const wrapped = createSingleFlight(async () => {
    calls += 1;
    return gate.promise;
  });

  const first = wrapped();
  assert.equal(await wrapped(), undefined, 'the overlapping tick must be skipped');
  assert.equal(calls, 1, 'the task must not run twice');

  gate.resolve('done');
  assert.equal(await first, 'done');
});

test('allows a new run once the previous one settled', async () => {
  let calls = 0;
  const wrapped = createSingleFlight(async () => {
    calls += 1;
    return calls;
  });
  assert.equal(await wrapped(), 1);
  assert.equal(await wrapped(), 2);
});

test('a rejected task propagates and still releases the guard', async () => {
  let calls = 0;
  const wrapped = createSingleFlight(async () => {
    calls += 1;
    if (calls === 1) throw new Error('boom');
    return 'recovered';
  });

  await assert.rejects(() => wrapped(), /boom/);
  assert.equal(await wrapped(), 'recovered');
});

test('an overlapping call is not queued behind the first', async () => {
  // 关键点：跳过而不是排队。排队会在请求堆积时变慢，且旧结果仍可能写回状态。
  const gate = deferred();
  const order = [];
  const wrapped = createSingleFlight(async (tag) => {
    order.push(tag);
    await gate.promise;
    return tag;
  });

  const first = wrapped('a');
  const second = await wrapped('b');
  gate.resolve();
  assert.equal(second, undefined);
  assert.equal(await first, 'a');
  assert.deepEqual(order, ['a']);
});

// 浏览器路径：没有 module.exports 时必须挂到全局（index.html 在 app.js 之前
// 直接 <script> 它；只测 require 路径会漏掉这种"只在浏览器里坏"的问题）。
test('exposes FreeV6SingleFlight on the global when loaded as a classic script', () => {
  const context = {};
  context.globalThis = context;
  vm.createContext(context);
  vm.runInContext(fs.readFileSync('web/lib/single-flight.js', 'utf8'), context);
  assert.equal(typeof context.FreeV6SingleFlight.createSingleFlight, 'function');
});
