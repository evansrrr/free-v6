'use strict';

/**
 * First-contribution welcome comment.
 *
 * Replaces actions/first-interaction v3.1.0, whose first-PR check counts
 * earlier issues filtered by creator, so an author with prior PRs but no
 * issues is welcomed again on every new PR. Here a contributor is welcomed
 * only when they have no earlier issue or PR in this repository at all.
 */

const MAINTAINER = 'evansrrr';

const ISSUE_MESSAGE = [
  '感谢你的第一条 issue！维护者会尽快查看和分诊。',
  '提交前请确认日志与配置已脱敏（不要包含 token、密码、订阅链接或节点地址）；详细说明见 CONTRIBUTING.md。',
].join('\n');

const PR_MESSAGE = [
  '感谢你的第一个 PR！请确认：',
  '- PR 标题遵循 Conventional Commits（英文，例如 `fix(web): ...`）；',
  '- 已按 PR 模板完成本地验证（Go / Node / Rust / 格式检查）；',
  '- 涉及真实网络、安装或启停的改动，请写明隔离环境实测结果。',
  '详细流程见 CONTRIBUTING.md。',
].join('\n');

function isBot(login) {
  return /\[bot\]$/i.test(String(login || ''));
}

/** No earlier issue/PR (lower number) exists for this author. */
function isFirstContribution(items, currentNumber) {
  const current = Number(currentNumber);
  return !(items || []).some((item) => Number(item && item.number) < current);
}

function shouldWelcome({ author, currentNumber, items, maintainer = MAINTAINER }) {
  if (!author || author === maintainer || isBot(author)) return false;
  return isFirstContribution(items, currentNumber);
}

async function welcome({ github, context, isPullRequest, message }) {
  const payload = isPullRequest ? context.payload.pull_request : context.payload.issue;
  const author = payload && payload.user && payload.user.login;
  const number = payload && payload.number;
  const { owner, repo } = context.repo;
  const items = await github.paginate(github.rest.issues.listForRepo, {
    owner,
    repo,
    creator: author,
    state: 'all',
    per_page: 100,
  });
  if (!shouldWelcome({ author, currentNumber: number, items })) return false;
  await github.rest.issues.createComment({ owner, repo, issue_number: number, body: message });
  return true;
}

async function runIssue({ github, context }) {
  return welcome({ github, context, isPullRequest: false, message: ISSUE_MESSAGE });
}

async function runPullRequest({ github, context }) {
  return welcome({ github, context, isPullRequest: true, message: PR_MESSAGE });
}

module.exports = {
  MAINTAINER,
  ISSUE_MESSAGE,
  PR_MESSAGE,
  isBot,
  isFirstContribution,
  shouldWelcome,
  runIssue,
  runPullRequest,
};
