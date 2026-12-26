'use strict';

// E1 构建一致性：侧车 helper 在 Tauri dev/build 与 CI 三处必须用同一组
// 体积参数（-trimpath -buildvcs=false -ldflags "-s -w"）。三处中任意一处
// 漏掉，发布产物/CI 校验就会退回未剥离的 12.7 MB 版本。
//
// Tauri 通过 cmd.exe 执行 hook，内嵌双引号会被 Rust 的 Command 转义成
// \" 原样传给 go（`invalid value "\"-s" for flag -ldflags`）。因此
// tauri.conf.json 只引用 scripts\build-helper.cmd，具体命令放在脚本里。
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');

const root = path.join(__dirname, '..');
const conf = JSON.parse(fs.readFileSync(path.join(root, 'src-tauri', 'tauri.conf.json'), 'utf8'));
const ci = fs.readFileSync(path.join(root, '.github', 'workflows', 'ci.yml'), 'utf8');
const scriptPath = path.join(root, 'scripts', 'build-helper.cmd');
const buildScript = fs.readFileSync(scriptPath, 'utf8');

const REQUIRED = ['-trimpath', '-buildvcs=false', '-ldflags "-s -w"'];
const COMMENT_LINE = /^\s*@?(rem\b|::|#)/i;

// Executable batch lines only: a `rem`/`::` (also `@rem`/`@::`) comment
// containing the flags must not be able to satisfy the build-flag assertions.
function executableLines(script) {
  return script.split(/\r?\n/).filter((line) => !COMMENT_LINE.test(line));
}

// Executable YAML lines only: a commented-out CI step must not satisfy the
// helper-build assertions.
function ciGoBuildLines(workflow) {
  return workflow
    .split(/\r?\n/)
    .map((line) => line.trimStart())
    .filter((line) => line && !line.startsWith('#'))
    .filter((line) => /\bgo build\b/.test(line) && /freev6-helper-x86_64-pc-windows-msvc\.exe/.test(line));
}

function assertGoBuildLine(command, label) {
  assert.match(command, /go build\b[^\n]*\.\/cmd\/freev6-helper/, `${label} must build ./cmd/freev6-helper`);
  for (const flag of REQUIRED) {
    assert.ok(command.includes(flag), `${label} is missing ${flag}`);
  }
}

function assertHelperBuild(command, label) {
  assertGoBuildLine(command, label);
  assert.match(command, /freev6-helper-x86_64-pc-windows-msvc\.exe/, `${label} must write the Tauri sidecar`);
}

test('tauri.conf.json hooks delegate to the quote-free helper build script', () => {
  for (const [label, command] of [
    ['beforeDevCommand', conf.build.beforeDevCommand],
    ['beforeBuildCommand', conf.build.beforeBuildCommand],
  ]) {
    assert.match(command, /^scripts[\\/]build-helper\.cmd$/, `${label} should invoke scripts\\build-helper.cmd`);
    assert.ok(!command.includes('"'), `${label} must not contain double quotes (cmd/Rust quoting breaks them)`);
  }
  const buildLines = executableLines(buildScript).filter((line) => /\bgo build\b/.test(line));
  assert.equal(buildLines.length, 1, 'scripts/build-helper.cmd must have exactly one executable go build line');
  assertGoBuildLine(buildLines[0], 'scripts/build-helper.cmd');
  // Paths live in OUT/STAGE variables, so validate them against the full script.
  assert.match(buildScript, /freev6-helper-x86_64-pc-windows-msvc\.exe/, 'scripts/build-helper.cmd must name the sidecar');
  assert.match(buildScript, /freev6-helper-x86_64-pc-windows-msvc\.build\.exe/, 'scripts/build-helper.cmd must stage a temp sidecar');
  // A clean checkout has no gitignored binaries directory: create it before go build.
  assert.ok(
    buildScript.includes('if not exist "src-tauri\\binaries" mkdir "src-tauri\\binaries"'),
    'scripts/build-helper.cmd must create src-tauri\\binaries on clean checkouts',
  );
});

test('helper build-flag validation ignores comments', () => {
  const synthetic = [
    '@rem go build -trimpath -buildvcs=false -ldflags "-s -w" -o x ./cmd/freev6-helper',
    '@:: go build -trimpath -buildvcs=false -ldflags "-s -w" -o x ./cmd/freev6-helper',
    'go build -o x ./cmd/freev6-helper',
  ].join('\n');
  const lines = executableLines(synthetic).filter((line) => /\bgo build\b/.test(line));
  assert.equal(lines.length, 1);
  assert.throws(() => assertGoBuildLine(lines[0], 'synthetic script'));
});

test('CI helper sidecar build uses the same flags as tauri.conf.json', () => {
  const lines = ciGoBuildLines(ci);
  assert.equal(lines.length, 1, 'expected exactly one helper sidecar build line in ci.yml');
  assertHelperBuild(lines[0], 'ci.yml helper sidecar build');
});

test('CI helper build scan ignores commented-out steps', () => {
  const synthetic = [
    '#      - run: go build -trimpath -buildvcs=false -ldflags "-s -w" -o src-tauri/binaries/freev6-helper-x86_64-pc-windows-msvc.exe ./cmd/freev6-helper',
    '      - run: go build -o src-tauri/binaries/freev6-helper-x86_64-pc-windows-msvc.exe ./cmd/freev6-helper',
  ].join('\n');
  const lines = ciGoBuildLines(synthetic);
  assert.equal(lines.length, 1);
  assert.throws(() => assertHelperBuild(lines[0], 'synthetic ci.yml'));
});
