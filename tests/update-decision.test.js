'use strict';

// R4-2 阶段二的行为测试：更新决策从 app.js 拆出后，通道候选筛选、semver
// 比较、哈希形状与 Release 链接逐条保真。

const test = require('node:test');
const assert = require('node:assert/strict');

const { decide } = require('../web/lib/update-decision.js');

const payload = (over = {}) => ({
  update: true,
  version: '1.2.3',
  download: 'https://github.com/evansrrr/free-v6/releases/download/v1.2.3/FreeV6_1.2.3_x64-setup.exe',
  sha256: 'a'.repeat(64),
  notes: '## [1.2.3]\n- stuff',
  tag: 'v1.2.3',
  ...over,
});

test('stable build takes the stable candidate and builds the full info', () => {
  const info = decide({ payload: payload(), currentVersion: '1.0.0', preview: false });
  assert.equal(info.version, '1.2.3');
  assert.equal(info.url, payload().download);
  assert.equal(info.sha, 'a'.repeat(64));
  assert.match(info.notes, /stuff/);
  assert.equal(info.htmlUrl, 'https://github.com/evansrrr/free-v6/releases/tag/v1.2.3');
});

test('stable build never adopts a prerelease even when latest points at one', () => {
  const info = decide({ payload: payload({ version: '2.0.0-rc.1' }), currentVersion: '1.0.0', preview: false });
  assert.equal(info, null, 'a prerelease remote must be refused on the stable channel');
});

test('preview build picks the higher of the two channels', () => {
  const beta = payload({ version: '1.1.0', tag: 'v1.1.0' });
  const info = decide({ payload: payload({ version: '1.2.3', beta: beta }), currentVersion: '1.0.0', preview: true });
  assert.equal(info.version, '1.2.3', 'stable candidate wins when higher');

  const info2 = decide({ payload: payload({ version: '1.1.0', beta: payload({ version: '1.3.0-rc.1', tag: 'v1.3.0-rc.1' }) }), currentVersion: '1.2.0', preview: true });
  assert.equal(info2.version, '1.3.0-rc.1', 'a higher beta candidate wins on the preview channel');
  assert.equal(info2.htmlUrl, 'https://github.com/evansrrr/free-v6/releases/tag/v1.3.0-rc.1');
});

// 预发布客户端必须能升级到同号的正式版：0.5.7-beta.3 → 0.5.7。
// 反过来不行——正式版客户端永远不采纳 beta（即使 beta-channel 上有更新的）。
test('a beta build upgrades to the final release of the same core version', () => {
  const info = decide({
    payload: payload({ version: '0.5.7', tag: 'v0.5.7', beta: payload({ version: '0.5.7-beta.3', tag: 'v0.5.7-beta.3' }) }),
    currentVersion: '0.5.7-beta.3',
    preview: true,
  });
  assert.equal(info.version, '0.5.7');
});

test('a final release never downgrades to a beta of the same core version', () => {
  const info = decide({
    payload: payload({ version: '0.5.7', tag: 'v0.5.7', beta: payload({ version: '0.5.7-beta.4', tag: 'v0.5.7-beta.4' }) }),
    currentVersion: '0.5.7',
    preview: false,
  });
  assert.equal(info, null);
});

test('equal or older remote is not an update', () => {
  assert.equal(decide({ payload: payload({ version: '1.0.0' }), currentVersion: '1.0.0', preview: false }), null);
  assert.equal(decide({ payload: payload({ version: '0.9.0' }), currentVersion: '1.0.0', preview: false }), null);
});

test('a malformed remote version is refused', () => {
  assert.equal(decide({ payload: payload({ version: 'garbage' }), currentVersion: '1.0.0', preview: false }), null);
});

test('a non-hex sha256 is dropped, not carried', () => {
  const info = decide({ payload: payload({ sha256: 'short' }), currentVersion: '1.0.0', preview: false });
  assert.equal(info.sha, '', 'the download side refuses a manifest without a valid hash');
});

test('a missing current version never updates', () => {
  assert.equal(decide({ payload: payload(), currentVersion: '', preview: false }), null);
  assert.equal(decide({ payload: payload(), currentVersion: undefined, preview: false }), null);
});
