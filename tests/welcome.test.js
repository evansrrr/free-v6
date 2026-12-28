'use strict';

const test = require('node:test');
const assert = require('node:assert/strict');
const welcome = require('../.github/scripts/welcome.js');

function githubStub(items, calls) {
  return {
    paginate: async (method, params) => method(params),
    rest: {
      issues: {
        listForRepo: async (params) => {
          calls.push(['listForRepo', params.creator]);
          return items;
        },
        createComment: async (params) => {
          calls.push(['createComment', params.owner, params.repo, params.issue_number, params.body]);
        },
      },
    },
  };
}

test('isFirstContribution counts earlier issues and pull requests by number', () => {
  assert.equal(welcome.isFirstContribution([], 10), true);
  assert.equal(welcome.isFirstContribution([{ number: 10 }], 10), true, 'current item does not count as prior');
  assert.equal(welcome.isFirstContribution([{ number: 11 }], 10), true, 'later items do not count');
  assert.equal(welcome.isFirstContribution([{ number: 3 }], 10), false);
  assert.equal(welcome.isFirstContribution([{ number: 9 }, { number: 11 }], 10), false);
});

test('shouldWelcome skips maintainer and bots', () => {
  assert.equal(welcome.shouldWelcome({ author: 'evansrrr', currentNumber: 5, items: [] }), false);
  assert.equal(welcome.shouldWelcome({ author: 'dependabot[bot]', currentNumber: 5, items: [] }), false);
  assert.equal(welcome.shouldWelcome({ author: 'contributor', currentNumber: 5, items: [] }), true);
  assert.equal(welcome.shouldWelcome({ author: 'contributor', currentNumber: 5, items: [{ number: 2 }] }), false);
});

test('runIssue welcomes only the first contribution', async () => {
  const calls = [];
  const context = {
    repo: { owner: 'evansrrr', repo: 'free-v6' },
    payload: { issue: { number: 8, user: { login: 'newcomer' } } },
  };
  const first = await welcome.runIssue({ github: githubStub([{ number: 8 }], calls), context });
  assert.equal(first, true);
  assert.deepEqual(calls, [
    ['listForRepo', 'newcomer'],
    ['createComment', 'evansrrr', 'free-v6', 8, welcome.ISSUE_MESSAGE],
  ]);

  calls.length = 0;
  const repeat = await welcome.runIssue({ github: githubStub([{ number: 2 }, { number: 8 }], calls), context });
  assert.equal(repeat, false);
  assert.equal(calls.filter((call) => call[0] === 'createComment').length, 0);
});

test('runPullRequest does not re-welcome authors with earlier pull requests', async () => {
  const calls = [];
  const context = {
    repo: { owner: 'evansrrr', repo: 'free-v6' },
    payload: { pull_request: { number: 9, user: { login: 'serial-pr-author' } } },
  };
  // Earlier PR (number 4) exists even though the author never opened an issue:
  // the previous first-interaction action wrongly greeted every such PR again.
  const greeted = await welcome.runPullRequest({ github: githubStub([{ number: 4 }, { number: 9 }], calls), context });
  assert.equal(greeted, false);
  assert.equal(calls.filter((call) => call[0] === 'createComment').length, 0);

  calls.length = 0;
  const first = await welcome.runPullRequest({ github: githubStub([{ number: 9 }], calls), context });
  assert.equal(first, true);
  assert.deepEqual(calls[1], ['createComment', 'evansrrr', 'free-v6', 9, welcome.PR_MESSAGE]);
});

test('runPullRequest skips bot authors without posting', async () => {
  const calls = [];
  const context = {
    repo: { owner: 'evansrrr', repo: 'free-v6' },
    payload: { pull_request: { number: 9, user: { login: 'dependabot[bot]' } } },
  };
  const greeted = await welcome.runPullRequest({ github: githubStub([], calls), context });
  assert.equal(greeted, false);
  assert.equal(calls.filter((call) => call[0] === 'createComment').length, 0);
});
