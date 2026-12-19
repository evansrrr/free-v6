'use strict';

// R4-2 阶段一的行为测试：api 客户端从 app.js 拆出后，token 注入、401 重试、
// 保留端口回落 13335、错误码/detail 透传、超时路径必须逐条保真。

const test = require('node:test');
const assert = require('node:assert/strict');

const CLIENT_PATH = '../web/lib/api-client.js';

function loadClient() {
  // 每个用例拿一份全新模块实例：会话状态（token/base）互不串。
  delete require.cache[require.resolve(CLIENT_PATH)];
  return require(CLIENT_PATH);
}

function respond(status, body, headers) {
  const payload = body === undefined ? '' : (typeof body === 'string' ? body : JSON.stringify(body));
  return {
    ok: status >= 200 && status < 300,
    status,
    json: async () => (typeof body === 'string' ? JSON.parse(body) : body),
    headers: headers || {},
  };
}

test('api() injects the bearer token from the Host bridge', async () => {
  const seen = [];
  globalThis.FreeV6Host = {
    isAvailable: () => true,
    invoke: async (cmd) => {
      seen.push(cmd);
      return cmd === 'get_api_token' ? 'tok-1' : 38911;
    },
  };
  globalThis.fetch = async (url, options) => {
    seen.push(`${url} auth=${options.headers.Authorization || 'none'}`);
    return respond(200, { ok: true });
  };
  const client = loadClient();
  const out = await client.api('/status');
  assert.deepEqual(out, { ok: true });
  assert.deepEqual(seen, ['get_api_token', 'get_helper_port', 'http://127.0.0.1:38911/api/v1/status auth=Bearer tok-1']);
});

test('a 401 reloads the token once and retries, never loops', async () => {
  let tokenCalls = 0;
  let statusResponses = 0;
  globalThis.FreeV6Host = {
    isAvailable: () => true,
    invoke: async (cmd) => (cmd === 'get_api_token' ? (tokenCalls++ === 0 ? 'stale' : 'fresh') : 38911),
  };
  globalThis.fetch = async (url, options) => {
    const auth = options.headers.Authorization || '';
    if (auth.endsWith('stale')) {
      statusResponses++;
      return respond(401, { error: 'unauthorized' });
    }
    assert.ok(auth.endsWith('fresh'), 'retry must carry the fresh token');
    return respond(200, { ok: true, round: statusResponses });
  };
  const client = loadClient();
  const out = await client.api('/status');
  assert.equal(out.round, 1);
  assert.equal(tokenCalls, 2, 'exactly one token reload');
});

test('a dead reserved port falls back to the legacy 13335 base for the session', async () => {
  const seen = [];
  globalThis.FreeV6Host = {
    isAvailable: () => true,
    invoke: async (cmd) => (cmd === 'get_api_token' ? 'tok' : 38911),
  };
  globalThis.fetch = async (url) => {
    seen.push(String(url));
    if (String(url).startsWith('http://127.0.0.1:38911/')) {
      throw Object.assign(new Error('connection refused'), { name: 'TypeError' });
    }
    return respond(200, { ok: true });
  };
  const client = loadClient();
  await client.api('/status');
  await client.api('/status');
  assert.deepEqual(seen, [
    'http://127.0.0.1:38911/api/v1/status',
    'http://127.0.0.1:13335/api/v1/status',
    'http://127.0.0.1:13335/api/v1/status',
  ]);
});

// helper 预留端口不可用时会回退到系统新端口并写 state/helper.port；壳的
// get_helper_port 随之返回新端口。前端在连接失败后要重新取一次端口并切过去，
// 不能一直死磕已经没人监听的旧端口。
test('a bind-fallback port is picked up after the reserved port dies', async () => {
  const seen = [];
  let portCalls = 0;
  globalThis.FreeV6Host = {
    isAvailable: () => true,
    invoke: async (cmd) => {
      if (cmd === 'get_api_token') return 'tok';
      portCalls += 1;
      return portCalls === 1 ? 38911 : 38912;
    },
  };
  globalThis.fetch = async (url) => {
    seen.push(String(url));
    if (String(url).startsWith('http://127.0.0.1:38911/')) {
      throw Object.assign(new Error('connection refused'), { name: 'TypeError' });
    }
    return respond(200, { ok: true });
  };
  const client = loadClient();
  await client.api('/status');
  await client.api('/status');
  assert.deepEqual(seen, [
    'http://127.0.0.1:38911/api/v1/status',
    'http://127.0.0.1:38912/api/v1/status',
    'http://127.0.0.1:38912/api/v1/status',
  ]);
  assert.equal(portCalls, 2, 'the port is re-queried only after a connection failure');
});

test('error payload: code and raw detail ride along with the Chinese message', async () => {
  globalThis.FreeV6Host = {
    isAvailable: () => true,
    invoke: async () => 38911,
  };
  globalThis.fetch = async () => respond(409, {
    error: '启动端口被其他程序占用，请关闭其他代理/DNS 软件后重试',
    detail: 'bind: Only one usage of each socket address',
    code: 'port-conflict',
  });
  const client = loadClient();
  await assert.rejects(
    client.api('/proxy/start', { method: 'POST' }),
    (err) => {
      assert.equal(err.code, 'port-conflict');
      assert.equal(err.detail, 'bind: Only one usage of each socket address');
      assert.match(err.message, /启动端口被其他程序占用/);
      return true;
    },
  );
});

test('an AbortError inside the budget becomes a timeout error', async () => {
  globalThis.FreeV6Host = {
    isAvailable: () => true,
    invoke: async () => 38911,
  };
  globalThis.FreeV6ApiTimeouts = { timeoutFor: () => 30 };
  globalThis.fetch = async (url, options) => new Promise((resolve, reject) => {
    options.signal.addEventListener('abort', () => {
      const e = new Error('aborted');
      e.name = 'AbortError';
      reject(e);
    });
  });
  const client = loadClient();
  await assert.rejects(
    client.api('/status'),
    (err) => {
      assert.equal(err.code, 'timeout');
      assert.match(err.message, /请求超时/);
      return true;
    },
  );
  delete globalThis.FreeV6ApiTimeouts;
});

test('resetSession drops the session token/base so the next call re-resolves', async () => {
  const seen = [];
  let round = 0;
  globalThis.FreeV6Host = {
    isAvailable: () => true,
    invoke: async (cmd) => (cmd === 'get_api_token' ? `tok-${++round}` : 38911),
  };
  globalThis.fetch = async (url, options) => {
    seen.push(options.headers.Authorization);
    return respond(200, { ok: true });
  };
  const client = loadClient();
  await client.api('/status');
  client.resetSession();
  await client.api('/status');
  assert.deepEqual(seen, ['Bearer tok-1', 'Bearer tok-2']);
});

// R6-4：超时表加载失败时的兜底必须覆盖真实的最长接口。以前是 180s，
// 而表里的 start 档已到 425s——一次正常的长启动会被兜底误判超时。
test('the fallback tier still covers a long start when the table is missing', () => {
  const saved = globalThis.FreeV6ApiTimeouts;
  delete globalThis.FreeV6ApiTimeouts;
  const client = loadClient();
  assert.equal(client.apiTimeoutMs('/proxy/start'), 420000);
  assert.equal(client.apiTimeoutMs('/proxy/stop'), 420000);
  assert.equal(client.apiTimeoutMs('/status'), 15000);
  if (saved === undefined) delete globalThis.FreeV6ApiTimeouts;
  else globalThis.FreeV6ApiTimeouts = saved;
});
