'use strict';

/**
 * Mechanical triage rules for issues and pull requests.
 *
 * The GitHub workflow (.github/workflows/triage.yml) only calls the REST API;
 * every label / assignment decision lives in the pure functions below so it
 * can be unit-tested with `node --test tests/triage.test.js`.
 *
 * Security note: this module runs under `pull_request_target` from the base
 * branch with the repository token. It must never read PR head files or
 * execute contributor code; inputs come from the webhook payload only.
 */

const MAINTAINER = 'evansrrr';

const LABELS = {
  needsTriage: 'status: needs-triage',
  needsIssueLink: 'status: needs-issue-link',
  needsTitleFix: 'status: needs-title-fix',
  dependencies: 'dependencies',
  skipChangelog: 'skip-changelog',
};

const SIZE_LABELS = ['size: xs', 'size: s', 'size: m', 'size: l', 'size: xl'];
// Upper bounds (exclusive) for xs/s/m/l; everything larger is xl.
const SIZE_LIMITS = [20, 100, 300, 800];

// Conventional Commits: English type, optional lowercase scope, optional !,
// then ": " and a summary. Mirrors AGENTS.md rule 1 (English commit/PR titles).
const CONVENTIONAL_TITLE = /^(feat|fix|perf|refactor|test|docs|build|ci|chore|revert)(\([a-z0-9._/-]+\))?!?: .+/;

// Types that map to an existing type label. ci/build are intentionally absent:
// the path-based `area: ci` label already covers workflow changes, and
// `github_actions` means "updates GitHub Actions code".
const TITLE_TYPE_LABELS = {
  fix: ['bug'],
  revert: ['bug'],
  feat: ['enhancement'],
  perf: ['type: perf'],
  docs: ['documentation'],
};

// Type labels are derived from the PR title, so retitling (fix -> docs) must
// drop the previous managed label instead of accumulating both. Labels outside
// this set (area:*, size:*, status:*, dependencies, manual labels) are never
// removed by title classification.
const MANAGED_TYPE_LABELS = ['bug', 'enhancement', 'type: perf', 'documentation'];

// Title-derived labels only; area:* labels come from changed file paths
// (AREA_RULES) and are applied through the same add/remove API calls so this
// workflow is the single label writer and never rewrites the whole label set.
const LINKED_ISSUE = /\b(?:fix(?:es|ed)?|close[sd]?|resolve[sd]?)\s+#\d+/i;

// Path-prefix -> area:* label mapping (formerly actions/labeler; merged here
// so label writes are serialized by this workflow's per-PR concurrency group
// and never resurrect labels that triage removed in a parallel run).
const AREA_RULES = [
  ['area: helper', ['cmd/', 'internal/lifecycle/', 'internal/mihomo/', 'internal/appupdate/']],
  ['area: network', ['internal/network/']],
  ['area: tauri', ['src-tauri/']],
  ['area: web', ['web/', 'tests/']],
  ['area: ci', ['.github/', 'scripts/', 'internal/mirrors/']],
];
const AREA_LABELS = AREA_RULES.map(([label]) => label);

const REVIEW_REQUEST_ACTIONS = ['opened', 'reopened', 'ready_for_review'];

function labelNames(labels) {
  return (labels || []).map((label) => (typeof label === 'string' ? label : label && label.name)).filter(Boolean);
}

/** Removes HTML comments so template hints/commented-out text never match. */
function stripHtmlComments(text) {
  return String(text || '').replace(/<!--[\s\S]*?-->/g, ' ');
}

/** area:* labels for the given changed file paths. */
function areaLabels(files) {
  const matched = new Set();
  for (const file of files || []) {
    for (const [label, prefixes] of AREA_RULES) {
      if (prefixes.some((prefix) => String(file).startsWith(prefix))) matched.add(label);
    }
  }
  return [...matched];
}

/** Returns the conventional type prefix ("fix", "feat", ...) or null. */
function titleType(title) {
  const match = CONVENTIONAL_TITLE.exec(String(title || '').trim());
  return match ? match[1] : null;
}

/** Mutually exclusive size bucket by additions + deletions. */
function sizeLabel(total) {
  const changed = Number.isFinite(total) && total > 0 ? total : 0;
  for (let i = 0; i < SIZE_LIMITS.length; i += 1) {
    if (changed < SIZE_LIMITS[i]) return SIZE_LABELS[i];
  }
  return SIZE_LABELS[SIZE_LABELS.length - 1];
}

/**
 * Plan for a newly opened/reopened issue: ensure a status:* label exists and
 * assign the maintainer when nobody is assigned. Never overwrites manual state.
 */
function planIssue(issue) {
  const labels = labelNames(issue && issue.labels);
  const assignees = (issue && issue.assignees) || [];
  const hasStatus = labels.some((name) => name.startsWith('status:'));
  return {
    addLabels: hasStatus ? [] : [LABELS.needsTriage],
    removeLabels: [],
    assign: assignees.length ? [] : [MAINTAINER],
    requestReview: false,
  };
}

/**
 * Plan for a pull request event. Drafts are left untouched (no labels, no
 * assignment, no review request) until they are marked ready for review.
 */
function planPullRequest(pr, action) {
  const plan = { addLabels: [], removeLabels: [], assign: [], requestReview: false };
  if (!pr || pr.draft) return plan;

  const labels = labelNames(pr.labels);
  const has = (name) => labels.includes(name);
  const add = (name) => {
    if (!has(name) && !plan.addLabels.includes(name)) plan.addLabels.push(name);
  };

  if (!(pr.assignees || []).length) plan.assign.push(MAINTAINER);

  const author = String(pr.author || '');
  const requested = pr.requestedReviewers || [];
  if (author !== MAINTAINER && requested.length === 0 && REVIEW_REQUEST_ACTIONS.includes(action)) {
    plan.requestReview = true;
  }

  // size:* — mutually exclusive, recomputed on every event.
  const size = sizeLabel((pr.additions || 0) + (pr.deletions || 0));
  for (const name of labels) {
    if (name.startsWith('size:') && name !== size) plan.removeLabels.push(name);
  }
  add(size);

  // area:* — derived from changed paths; only area:* labels are touched.
  if (Array.isArray(pr.files)) {
    const wantedAreas = areaLabels(pr.files);
    for (const name of labels) {
      if (name.startsWith('area:') && !wantedAreas.includes(name)) plan.removeLabels.push(name);
    }
    for (const name of wantedAreas) add(name);
  }

  // Title policy: conventional prefix → type labels; otherwise flag the title.
  const type = titleType(pr.title);
  if (!type) {
    add(LABELS.needsTitleFix);
  } else {
    if (has(LABELS.needsTitleFix)) plan.removeLabels.push(LABELS.needsTitleFix);
    const wanted = TITLE_TYPE_LABELS[type] || [];
    for (const name of MANAGED_TYPE_LABELS) {
      if (!wanted.includes(name) && has(name)) plan.removeLabels.push(name);
    }
    for (const name of wanted) add(name);
  }

  if (/dependabot/i.test(author)) add(LABELS.dependencies);

  // Linked issue hint (non-blocking): only fix/feat/perf need one, and
  // skip-changelog explicitly opts out. Manual labels are preserved.
  const wantsIssue = type === 'fix' || type === 'feat' || type === 'perf';
  const linked = LINKED_ISSUE.test(stripHtmlComments(pr.body));
  const exempt = has(LABELS.skipChangelog);
  if (wantsIssue && !linked && !exempt) {
    add(LABELS.needsIssueLink);
  } else if (has(LABELS.needsIssueLink)) {
    plan.removeLabels.push(LABELS.needsIssueLink);
  }

  return plan;
}

async function applyPlan(github, context, number, plan) {
  const { owner, repo } = context.repo;
  const issueNumber = number;
  for (const name of plan.removeLabels) {
    try {
      await github.rest.issues.removeLabel({ owner, repo, issue_number: issueNumber, name });
    } catch (err) {
      if (!err || err.status !== 404) throw err;
    }
  }
  if (plan.addLabels.length) {
    await github.rest.issues.addLabels({ owner, repo, issue_number: issueNumber, labels: plan.addLabels });
  }
  if (plan.assign.length) {
    await github.rest.issues.addAssignees({ owner, repo, issue_number: issueNumber, assignees: plan.assign });
  }
  if (plan.requestReview) {
    try {
      await github.rest.pulls.requestReviewers({ owner, repo, pull_number: issueNumber, reviewers: [MAINTAINER] });
    } catch (err) {
      // 422: reviewer already requested / not a collaborator; 403: token scope.
      if (!err || (err.status !== 422 && err.status !== 403)) throw err;
    }
  }
}

async function runIssue({ github, context }) {
  const issue = context.payload.issue;
  const plan = planIssue({ labels: issue.labels, assignees: issue.assignees });
  await applyPlan(github, context, issue.number, plan);
}

async function runPullRequest({ github, context }) {
  const pr = context.payload.pull_request;
  let files = null;
  if (!pr.draft) {
    const changed = await github.paginate(github.rest.pulls.listFiles, {
      owner: context.repo.owner,
      repo: context.repo.repo,
      pull_number: pr.number,
      per_page: 100,
    });
    files = changed.map((entry) => entry.filename);
  }
  const plan = planPullRequest({
    title: pr.title,
    body: pr.body,
    draft: Boolean(pr.draft),
    author: pr.user && pr.user.login,
    labels: pr.labels,
    additions: pr.additions,
    deletions: pr.deletions,
    assignees: pr.assignees,
    requestedReviewers: (pr.requested_reviewers || []).map((reviewer) => reviewer.login),
    files,
  }, context.payload.action);
  await applyPlan(github, context, pr.number, plan);
}

module.exports = {
  MAINTAINER,
  LABELS,
  SIZE_LABELS,
  TITLE_TYPE_LABELS,
  MANAGED_TYPE_LABELS,
  AREA_LABELS,
  titleType,
  sizeLabel,
  areaLabels,
  stripHtmlComments,
  planIssue,
  planPullRequest,
  runIssue,
  runPullRequest,
};
