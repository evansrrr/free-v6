'use strict';

// E1 构建一致性：侧车 helper 在 Tauri dev/build 与 CI 三处必须用同一组
// 体积参数（-trimpath -buildvcs=false -ldflags "-s -w"）。三处中任意一处
// 漏掉，发布产物/CI 校验就会退回未剥离的 12.7 MB 版本。
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');

const root = path.join(__dirname, '..');
const conf = JSON.parse(fs.readFileSync(path.join(root, 'src-tauri', 'tauri.conf.json'), 'utf8'));
const ci = fs.readFileSync(path.join(root, '.github', 'workflows', 'ci.yml'), 'utf8');

const REQUIRED = ['-trimpath', '-buildvcs=false', '-ldflags "-s -w"'];

function assertHelperBuild(command, label) {
  assert.match(command, /go build\b[^\n]*\.\/cmd\/freev6-helper/, `${label} must build ./cmd/freev6-helper`);
  for (const flag of REQUIRED) {
    assert.ok(command.includes(flag), `${label} is missing ${flag}`);
  }
}

test('tauri.conf.json dev/build helper builds strip the helper', () => {
  assertHelperBuild(conf.build.beforeDevCommand, 'beforeDevCommand');
  assertHelperBuild(conf.build.beforeBuildCommand, 'beforeBuildCommand');
});

test('CI helper sidecar build uses the same flags as tauri.conf.json', () => {
  const lines = ci.split(/\r?\n/).filter((line) => /\bgo build\b/.test(line) && /freev6-helper-x86_64-pc-windows-msvc\.exe/.test(line));
  assert.equal(lines.length, 1, 'expected exactly one helper sidecar build line in ci.yml');
  assertHelperBuild(lines[0], 'ci.yml helper sidecar build');
});
