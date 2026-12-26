'use strict';

const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');
const gate = require('../web/lib/poll-gate.js');

const activeBase = {
  pageActive: true,
  hidden: false,
  helperOnline: true,
  startupHandled: true,
  autoArmed: false,
  transition: null,
  startFlowBusy: false,
};

test('shouldPollStatus: visible window always polls', () => {
  assert.equal(gate.shouldPollStatus(activeBase), true);
  assert.equal(gate.shouldPollStatus({ ...activeBase, hidden: true }), false);
});

test('shouldPollStatus: hidden launch keeps polling until the helper/auto-run session settles', () => {
  const hidden = { ...activeBase, pageActive: false };
  assert.equal(gate.shouldPollStatus(hidden), false);
  // helper cold start lags; retrying /status is the only way to reach first connect
  assert.equal(gate.shouldPollStatus({ ...hidden, helperOnline: false }), true);
  // first /status success not processed yet (auto-run decision not taken)
  assert.equal(gate.shouldPollStatus({ ...hidden, startupHandled: false }), true);
  // auto-run queued / in flight, or a user transition is in flight
  assert.equal(gate.shouldPollStatus({ ...hidden, autoArmed: true }), true);
  assert.equal(gate.shouldPollStatus({ ...hidden, transition: 'starting' }), true);
  assert.equal(gate.shouldPollStatus({ ...hidden, startFlowBusy: true }), true);
  // browser preview (undefined pageActive) behaves as active
  assert.equal(gate.shouldPollStatus({ ...activeBase, pageActive: undefined }), true);
});

test('shouldPollTraffic: dashboard at 1 Hz, other views throttled to 5 s, paused hidden/inactive/running=false', () => {
  const base = { pageActive: true, hidden: false, running: true, activeView: 'dashboard', now: 10000, lastAt: 9999 };
  assert.equal(gate.shouldPollTraffic(base), true);
  const offview = { ...base, activeView: 'settings' };
  assert.equal(gate.shouldPollTraffic({ ...offview, lastAt: 9997 }), false);
  assert.equal(gate.shouldPollTraffic({ ...offview, lastAt: 5000 }), true);
  assert.equal(gate.shouldPollTraffic({ ...base, pageActive: false }), false);
  assert.equal(gate.shouldPollTraffic({ ...base, hidden: true }), false);
  assert.equal(gate.shouldPollTraffic({ ...base, running: false }), false);
  assert.equal(gate.shouldPollTraffic({ ...base, activeView: 'proxies', lastAt: 0 }), true);
});

test('shouldPollProxies: only while the proxies view is active in a live, connected session', () => {
  const base = { pageActive: true, hidden: false, helperOnline: true, running: true, activeView: 'proxies' };
  assert.equal(gate.shouldPollProxies(base), true);
  assert.equal(gate.shouldPollProxies({ ...base, activeView: 'dashboard' }), false);
  assert.equal(gate.shouldPollProxies({ ...base, pageActive: false }), false);
  assert.equal(gate.shouldPollProxies({ ...base, hidden: true }), false);
  assert.equal(gate.shouldPollProxies({ ...base, running: false }), false);
  assert.equal(gate.shouldPollProxies({ ...base, helperOnline: false }), false);
});

test('trafficHistoryGap: detect hidden/throttled gaps but keep normal 1 s samples', () => {
  assert.equal(gate.trafficHistoryGap(1000), false);
  assert.equal(gate.trafficHistoryGap(5000), false);
  assert.equal(gate.trafficHistoryGap(5001), true);
  assert.equal(gate.trafficHistoryGap(120000), true);
  assert.equal(gate.trafficHistoryGap(NaN), false);
  assert.equal(gate.trafficHistoryGap(3000, 2500), true);
});

test('poll-gate classic script exposes the FreeV6PollGate global', () => {
  const source = fs.readFileSync(path.join(__dirname, '..', 'web', 'lib', 'poll-gate.js'), 'utf8');
  const sandbox = {};
  vm.runInNewContext(source, sandbox);
  const classic = sandbox.FreeV6PollGate;
  assert.ok(classic, 'classic script must define globalThis.FreeV6PollGate');
  assert.equal(classic.OFF_VIEW_TRAFFIC_MS, 5000);
  assert.equal(classic.TRAFFIC_GAP_MS, 5000);
  for (const name of ['shouldPollStatus', 'shouldPollTraffic', 'shouldPollProxies', 'trafficHistoryGap']) {
    assert.equal(typeof classic[name], 'function', `FreeV6PollGate.${name} must be a function`);
  }
  assert.equal(classic.shouldPollStatus(activeBase), true);
  assert.equal(classic.shouldPollTraffic({ pageActive: true, hidden: false, running: true, activeView: 'dashboard' }), true);
});
