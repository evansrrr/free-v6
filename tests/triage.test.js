'use strict';

const test = require('node:test');
const assert = require('node:assert/strict');
const triage = require('../.github/scripts/triage.js');

function pull(overrides = {}) {
  return {
    title: 'fix(web): pause polling when hidden',
    body: 'Fixes #12',
    draft: false,
    author: 'contributor',
    labels: [],
    additions: 10,
    deletions: 5,
    assignees: [],
    requestedReviewers: [],
    ...overrides,
  };
}

test('sizeLabel buckets on additions + deletions boundaries', () => {
  const cases = [
    [0, 'size: xs'],
    [19, 'size: xs'],
    [20, 'size: s'],
    [99, 'size: s'],
    [100, 'size: m'],
    [299, 'size: m'],
    [300, 'size: l'],
    [799, 'size: l'],
    [800, 'size: xl'],
    [5000, 'size: xl'],
  ];
  for (const [total, want] of cases) {
    assert.equal(triage.sizeLabel(total), want, `total=${total}`);
  }
  assert.equal(triage.sizeLabel(-3), 'size: xs');
  assert.equal(triage.sizeLabel(NaN), 'size: xs');
});

test('titleType accepts conventional English titles only', () => {
  assert.equal(triage.titleType('fix(web): drop stale response'), 'fix');
  assert.equal(triage.titleType('feat: add usb share'), 'feat');
  assert.equal(triage.titleType('perf(mihomo)!: shrink polls'), 'perf');
  assert.equal(triage.titleType('chore(deps): bump tauri'), 'chore');
  assert.equal(triage.titleType('Fix(web): capitalized type'), null);
  assert.equal(triage.titleType('update stuff'), null);
  assert.equal(triage.titleType('fix(web):missing space'), null);
  assert.equal(triage.titleType(''), null);
  assert.equal(triage.titleType(null), null);
});

test('planIssue adds needs-triage and assignee only when absent', () => {
  assert.deepEqual(triage.planIssue({ labels: [], assignees: [] }), {
    addLabels: ['status: needs-triage'],
    removeLabels: [],
    assign: ['evansrrr'],
    requestReview: false,
  });
  // An existing status label or assignee is manual state: leave it alone.
  assert.deepEqual(triage.planIssue({
    labels: [{ name: 'status: accepted' }],
    assignees: [{ login: 'someone' }],
  }), {
    addLabels: [],
    removeLabels: [],
    assign: [],
    requestReview: false,
  });
  assert.deepEqual(triage.planIssue({ labels: ['bug'], assignees: [] }).addLabels, ['status: needs-triage']);
});

test('planPullRequest leaves drafts untouched', () => {
  assert.deepEqual(triage.planPullRequest(pull({ draft: true }), 'opened'), {
    addLabels: [],
    removeLabels: [],
    assign: [],
    requestReview: false,
  });
});

test('planPullRequest applies size, type label, assignment and review request', () => {
  const plan = triage.planPullRequest(pull({
    additions: 60,
    deletions: 20,
    labels: ['size: m', 'status: needs-title-fix', 'status: needs-issue-link'],
  }), 'opened');
  assert.deepEqual(plan.addLabels.sort(), ['bug', 'size: s']);
  assert.deepEqual(plan.removeLabels.sort(), ['size: m', 'status: needs-issue-link', 'status: needs-title-fix']);
  assert.deepEqual(plan.assign, ['evansrrr']);
  assert.equal(plan.requestReview, true);
});

test('planPullRequest flags non-conventional titles without type labels', () => {
  const plan = triage.planPullRequest(pull({ title: 'Update polling code', additions: 800 }), 'edited');
  assert.deepEqual(plan.addLabels.sort(), ['size: xl', 'status: needs-title-fix']);
  assert.deepEqual(plan.assign, ['evansrrr']);
  assert.equal(plan.requestReview, false); // edited is not a review-request event
});

test('planPullRequest adds type label per conventional prefix', () => {
  const cases = [
    ['feat(tauri): add tray menu', 'enhancement'],
    ['perf(web): cut polls', 'type: perf'],
    ['docs: explain hotspot setup', 'documentation'],
    ['revert: restore old helper', 'bug'],
    ['refactor(helper): split file', null],
    ['ci: add workflow lint', null],
  ];
  for (const [title, expected] of cases) {
    const plan = triage.planPullRequest(pull({ title, body: 'Fixes #1' }), 'opened');
    const typeLabels = plan.addLabels.filter((l) => !l.startsWith('size:'));
    assert.deepEqual(typeLabels, expected ? [expected] : [], title);
  }
});

test('planPullRequest requires an issue link for fix/feat/perf only', () => {
  assert.ok(triage.planPullRequest(pull({ body: 'no link' }), 'opened').addLabels.includes('status: needs-issue-link'));
  assert.ok(triage.planPullRequest(pull({ title: 'feat: x', body: '' }), 'opened').addLabels.includes('status: needs-issue-link'));
  assert.ok(triage.planPullRequest(pull({ title: 'perf: x', body: 'Closes #3 and resolves #4' }), 'opened').addLabels
    .every((l) => l !== 'status: needs-issue-link'));
  assert.ok(triage.planPullRequest(pull({ title: 'docs: x', body: '' }), 'opened').addLabels
    .every((l) => l !== 'status: needs-issue-link'));
  // skip-changelog opts out; an existing hint is cleared once the link appears.
  const exempt = triage.planPullRequest(pull({ body: '', labels: ['skip-changelog'] }), 'opened');
  assert.ok(exempt.addLabels.every((l) => l !== 'status: needs-issue-link'));
  const linked = triage.planPullRequest(pull({ labels: ['status: needs-issue-link'] }), 'edited');
  assert.ok(linked.removeLabels.includes('status: needs-issue-link'));
});

test('planPullRequest labels dependabot PRs and replaces stale size', () => {
  const plan = triage.planPullRequest(pull({
    title: 'chore(deps): bump the cargo group',
    author: 'dependabot[bot]',
    body: '',
    labels: ['dependencies', 'size: xs'],
    additions: 900,
    deletions: 200,
  }), 'opened');
  assert.ok(!plan.addLabels.includes('dependencies'), 'existing dependencies label is kept, not re-added');
  assert.ok(plan.addLabels.includes('size: xl'));
  assert.deepEqual(plan.removeLabels, ['size: xs']);
  assert.equal(plan.requestReview, true);
});

test('planPullRequest skips review request for maintainer or already-requested reviewer', () => {
  assert.equal(triage.planPullRequest(pull({ author: 'evansrrr' }), 'opened').requestReview, false);
  assert.equal(triage.planPullRequest(pull({ requestedReviewers: ['evansrrr'] }), 'opened').requestReview, false);
  assert.equal(triage.planPullRequest(pull(), 'synchronize').requestReview, false);
  assert.equal(triage.planPullRequest(pull(), 'ready_for_review').requestReview, true);
});

test('runPullRequest wires the plan into GitHub API calls', async () => {
  const calls = [];
  const github = {
    rest: {
      issues: {
        removeLabel: async (args) => calls.push(['removeLabel', args.name]),
        addLabels: async (args) => calls.push(['addLabels', args.labels]),
        addAssignees: async (args) => calls.push(['addAssignees', args.assignees]),
      },
      pulls: {
        requestReviewers: async (args) => calls.push(['requestReviewers', args.reviewers]),
      },
    },
  };
  const context = {
    repo: { owner: 'evansrrr', repo: 'free-v6' },
    payload: {
      action: 'opened',
      pull_request: {
        number: 42,
        title: 'fix(web): pause polling when hidden',
        body: '',
        draft: false,
        user: { login: 'contributor' },
        labels: [{ name: 'size: m' }],
        additions: 12,
        deletions: 3,
        assignees: [],
        requested_reviewers: [],
      },
    },
  };
  await triage.runPullRequest({ github, context });
  assert.deepEqual(calls, [
    ['removeLabel', 'size: m'],
    ['addLabels', ['size: xs', 'bug', 'status: needs-issue-link']],
    ['addAssignees', ['evansrrr']],
    ['requestReviewers', ['evansrrr']],
  ]);
});

test('runIssue wires the issue plan into GitHub API calls', async () => {
  const calls = [];
  const github = {
    rest: {
      issues: {
        removeLabel: async () => { throw new Error('should not remove labels'); },
        addLabels: async (args) => calls.push(['addLabels', args.labels]),
        addAssignees: async (args) => calls.push(['addAssignees', args.assignees]),
      },
      pulls: { requestReviewers: async () => { throw new Error('should not request reviewers'); } },
    },
  };
  const context = {
    repo: { owner: 'evansrrr', repo: 'free-v6' },
    payload: { issue: { number: 7, labels: [], assignees: [] } },
  };
  await triage.runIssue({ github, context });
  assert.deepEqual(calls, [
    ['addLabels', ['status: needs-triage']],
    ['addAssignees', ['evansrrr']],
  ]);
});
