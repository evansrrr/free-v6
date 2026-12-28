'use strict';

// Cross-file consistency guards for the GitHub automation configuration:
// labels referenced by workflows/templates must exist in .github/labels.yml,
// every workflow action must be pinned to a 40-hex commit SHA, and every
// workflow must declare top-level permissions.

const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');

const ROOT = path.join(__dirname, '..');
const GH = path.join(ROOT, '.github');

function read(rel) {
  return fs.readFileSync(path.join(ROOT, rel), 'utf8');
}

function labelDefinitions() {
  const text = read('.github/labels.yml');
  const names = [];
  for (const line of text.split(/\r?\n/)) {
    const match = /^-\s+name:\s+"([^"]+)"\s*$/.exec(line);
    if (match) names.push(match[1]);
  }
  return names;
}

test('labels.yml defines unique labels including standard and prefixed groups', () => {
  const names = labelDefinitions();
  assert.ok(names.length >= 30, `expected the full label set, got ${names.length}`);
  assert.equal(new Set(names).size, names.length, 'duplicate label names in labels.yml');
  for (const required of [
    'bug', 'enhancement', 'documentation', 'dependencies', 'good first issue', 'help wanted',
    'area: helper', 'area: network', 'area: tauri', 'area: web', 'area: ci',
    'size: xs', 'size: s', 'size: m', 'size: l', 'size: xl',
    'status: needs-triage', 'status: needs-repro', 'status: waiting-author', 'status: blocked',
    'status: accepted', 'status: needs-issue-link', 'status: needs-title-fix', 'status: stale',
    'priority: high', 'priority: medium', 'priority: low', 'type: perf', 'security',
  ]) {
    assert.ok(names.includes(required), `labels.yml is missing "${required}"`);
  }
});

test('labeler.yml labels exist in labels.yml', () => {
  const names = new Set(labelDefinitions());
  const text = read('.github/labeler.yml');
  const keys = [];
  for (const line of text.split(/\r?\n/)) {
    const match = /^'([^']+)':\s*$/.exec(line);
    if (match) keys.push(match[1]);
  }
  assert.ok(keys.includes('area: helper') && keys.includes('area: web'), 'expected area:* labels in labeler.yml');
  for (const key of keys) assert.ok(names.has(key), `labeler.yml references unknown label "${key}"`);
});

test('issue form labels exist in labels.yml', () => {
  const names = new Set(labelDefinitions());
  const dir = path.join(GH, 'ISSUE_TEMPLATE');
  const files = fs.readdirSync(dir).filter((file) => file.endsWith('.yml') && file !== 'config.yml');
  assert.ok(files.length >= 2, 'expected bug and feature issue forms');
  for (const file of files) {
    const text = fs.readFileSync(path.join(dir, file), 'utf8');
    for (const requiredKey of ['name:', 'description:', 'body:']) {
      assert.match(text, new RegExp(`^${requiredKey}`, 'm'), `${file} is missing ${requiredKey}`);
    }
    const match = /^labels:\s*\[(.*)\]\s*$/m.exec(text);
    assert.ok(match, `${file} must declare labels`);
    const labels = [...match[1].matchAll(/"([^"]+)"/g)].map((m) => m[1]);
    assert.ok(labels.length >= 2, `${file} should carry a type label and a status label`);
    for (const label of labels) assert.ok(names.has(label), `${file} references unknown label "${label}"`);
  }
});

test('labels applied by triage and stale actions exist in labels.yml', () => {
  const names = new Set(labelDefinitions());
  const triage = require('../.github/scripts/triage.js');
  const used = new Set([
    ...Object.values(triage.LABELS),
    ...Object.values(triage.TITLE_TYPE_LABELS).flat(),
    ...triage.SIZE_LABELS,
  ]);
  for (const label of used) assert.ok(names.has(label), `triage applies unknown label "${label}"`);

  const stale = read('.github/workflows/stale.yml');
  const labelLine = /^\s*(?:stale-issue-label|any-of-issue-labels|exempt-issue-labels):\s*'([^']*)'\s*$/gm;
  let match;
  let sawStaleLabel = false;
  while ((match = labelLine.exec(stale)) !== null) {
    for (const label of match[1].split(',').map((s) => s.trim()).filter(Boolean)) {
      sawStaleLabel = true;
      assert.ok(names.has(label), `stale.yml references unknown label "${label}"`);
    }
  }
  assert.ok(sawStaleLabel, 'stale.yml must configure issue labels');
});

test('every workflow action is pinned to a full commit SHA', () => {
  const dir = path.join(GH, 'workflows');
  const files = fs.readdirSync(dir).filter((file) => /\.ya?ml$/.test(file));
  assert.ok(files.length >= 5);
  for (const file of files) {
    const text = fs.readFileSync(path.join(dir, file), 'utf8');
    const uses = /^\s*(?:-\s+)?uses:\s*(\S+)/gm;
    let match;
    while ((match = uses.exec(text)) !== null) {
      const ref = match[1];
      assert.match(
        ref,
        /^[A-Za-z0-9_.-]+\/[A-Za-z0-9_.-]+(?:\/[A-Za-z0-9_./-]+)?@[0-9a-f]{40}$/,
        `${file}: action "${ref}" must be pinned to a 40-hex commit SHA`,
      );
    }
  }
});

test('every workflow declares top-level permissions', () => {
  const dir = path.join(GH, 'workflows');
  for (const file of fs.readdirSync(dir).filter((name) => /\.ya?ml$/.test(name))) {
    const text = fs.readFileSync(path.join(dir, file), 'utf8');
    assert.match(text, /^permissions:/m, `${file} must declare top-level permissions`);
  }
});
