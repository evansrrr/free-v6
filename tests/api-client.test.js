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

// helper 预留端口不可用时会回退到系统新端口，并通过壳的 get_helper_port 握手
// 结果上报（新壳返回结构化 ready）；前端在连接失败后要重新取一次端口并切过去，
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

test('a stalled host port refresh cannot outlive the request deadline', async () => {
  let portQueries = 0;
  globalThis.FreeV6Host = {
    isAvailable: () => true,
    invoke: (cmd) => {
      if (cmd === 'get_api_token') return Promise.resolve('tok');
      portQueries += 1;
      if (portQueries === 1) return Promise.resolve(38911);
      return new Promise(() => {}); // stalled Host bridge: never settles
    },
  };
  globalThis.FreeV6ApiTimeouts = { timeoutFor: () => 40 };
  const seen = [];
  globalThis.fetch = async (url) => {
    seen.push(String(url));
    throw connectionRefused();
  };
  const client = loadClient();
  const started = Date.now();
  await assert.rejects(
    client.api('/status'),
    (err) => {
      assert.equal(err.code, 'timeout', `got ${err.code}/${err.message}`);
      assert.match(err.message, /请求超时/);
      return true;
    },
  );
  assert.ok(Date.now() - started < 1000, 'must settle at the request deadline');
  assert.equal(portQueries, 2, 'initial port + one refresh lookup');
  assert.deepEqual(seen, ['http://127.0.0.1:38911/api/v1/status'], 'no legacy retry after a refresh timeout');
  delete globalThis.FreeV6ApiTimeouts;
});

test('a pending helper handshake is not-ready and never dials 13335', async () => {
  let fetches = 0;
  globalThis.FreeV6Host = {
    isAvailable: () => true,
    invoke: async (cmd) => {
      if (cmd === 'get_api_token') return 'tok';
      return { state: 'pending' };
    },
  };
  globalThis.fetch = async () => {
    fetches += 1;
    throw new Error('fetch must not be called while the handshake is pending');
  };
  const client = loadClient();
  await assert.rejects(
    client.api('/status'),
    (err) => {
      assert.equal(err.code, 'helper-not-ready');
      assert.match(err.message, /尚未就绪/);
      return true;
    },
  );
  assert.equal(fetches, 0, 'no request may be sent to any guessed port');
});

test('a trusted handshake base never falls back to legacy 13335', async () => {
  const seen = [];
  let portCalls = 0;
  globalThis.FreeV6Host = {
    isAvailable: () => true,
    invoke: async (cmd) => {
      if (cmd === 'get_api_token') return 'tok';
      portCalls += 1;
      return { state: 'ready', port: 38911 };
    },
  };
  globalThis.fetch = async (url) => {
    seen.push(String(url));
    throw connectionRefused();
  };
  const client = loadClient();
  await assert.rejects(
    client.api('/status'),
    (err) => err.name === 'TypeError' && /connection refused/.test(err.message),
  );
  assert.equal(portCalls, 2, 'initial lookup + one refresh lookup');
  assert.deepEqual(seen, ['http://127.0.0.1:38911/api/v1/status']);
  assert.ok(!seen.some((u) => u.includes(':13335/')), 'the token must not reach legacy 13335');
});

test('a trusted handshake port change is retried and sticks for the session', async () => {
  const seen = [];
  let portCalls = 0;
  globalThis.FreeV6Host = {
    isAvailable: () => true,
    invoke: async (cmd) => {
      if (cmd === 'get_api_token') return 'tok';
      portCalls += 1;
      return { state: 'ready', port: portCalls === 1 ? 38911 : 38912 };
    },
  };
  globalThis.fetch = async (url) => {
    const target = String(url);
    seen.push(target);
    if (target.startsWith('http://127.0.0.1:38911/')) throw connectionRefused();
    return respond(200, { ok: true });
  };
  const client = loadClient();
  assert.deepEqual(await client.api('/status'), { ok: true });
  assert.deepEqual(await client.api('/status'), { ok: true });
  assert.equal(portCalls, 2, 'refresh happens only after the connection failure');
  assert.deepEqual(seen, [
    'http://127.0.0.1:38911/api/v1/status',
    'http://127.0.0.1:38912/api/v1/status',
    'http://127.0.0.1:38912/api/v1/status',
  ]);
});

test('a trusted handshake that turns pending on refresh never falls back to 13335', async () => {
  const seen = [];
  let portCalls = 0;
  globalThis.FreeV6Host = {
    isAvailable: () => true,
    invoke: async (cmd) => {
      if (cmd === 'get_api_token') return 'tok';
      portCalls += 1;
      return portCalls === 1 ? { state: 'ready', port: 38911 } : { state: 'failed' };
    },
  };
  globalThis.fetch = async (url) => {
    seen.push(String(url));
    throw connectionRefused();
  };
  const client = loadClient();
  await assert.rejects(client.api('/status'), /connection refused/);
  assert.equal(portCalls, 2);
  assert.deepEqual(seen, ['http://127.0.0.1:38911/api/v1/status']);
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

// ---- 评审修正（#11–#14）：刷新端口后的超时/失败/并发语义 -------------------

function connectionRefused() {
  return Object.assign(new Error('connection refused'), { name: 'TypeError' });
}

test('an AbortError on the refreshed-port retry is a timeout, not a connection error', async () => {
  const seen = [];
  let portQueries = 0;
  globalThis.FreeV6Host = {
    isAvailable: () => true,
    invoke: async (cmd) => {
      if (cmd === 'get_api_token') return 'tok';
      portQueries++;
      return portQueries === 1 ? 38911 : 38912;
    },
  };
  globalThis.FreeV6ApiTimeouts = { timeoutFor: () => 30 };
  let calls = 0;
  globalThis.fetch = async (url, options) => {
    seen.push(String(url));
    calls++;
    if (calls === 1) throw connectionRefused();
    return new Promise((resolve, reject) => {
      const abort = () => {
        const e = new Error('aborted');
        e.name = 'AbortError';
        reject(e);
      };
      if (options.signal.aborted) abort();
      else options.signal.addEventListener('abort', abort);
    });
  };
  const client = loadClient();
  await assert.rejects(
    client.api('/status'),
    (err) => {
      assert.equal(err.code, 'timeout', `got ${err.code}/${err.message}`);
      assert.match(err.message, /请求超时/);
      return true;
    },
  );
  assert.equal(calls, 2, 'initial attempt + one refreshed retry, never the legacy fallback');
  assert.deepEqual(seen, [
    'http://127.0.0.1:38911/api/v1/status',
    'http://127.0.0.1:38912/api/v1/status',
  ]);
  assert.ok(!seen.some((u) => u.includes(':13335/')), 'legacy fallback must not be tried');
  delete globalThis.FreeV6ApiTimeouts;
});

test('a failed refreshed-port retry surfaces its own error and never falls back to or pins 13335', async () => {
  const seen = [];
  let portQueries = 0;
  globalThis.FreeV6Host = {
    isAvailable: () => true,
    invoke: async (cmd) => {
      if (cmd === 'get_api_token') return 'tok';
      portQueries++;
      return portQueries === 1 ? 38911 : 38912;
    },
  };
  globalThis.fetch = async (url) => {
    const target = String(url);
    seen.push(target);
    if (target.startsWith('http://127.0.0.1:38912/')) {
      throw Object.assign(new Error('refreshed port dropped'), { name: 'TypeError' });
    }
    throw connectionRefused();
  };
  const client = loadClient();
  // The reserved port died and the host published the fallback port 38912; the
  // retry on 38912 fails with its own connection error, which must surface.
  const err = await client.api('/status').then(
    () => assert.fail('a failed refreshed retry must reject'),
    (e) => e,
  );
  assert.equal(err.message, 'refreshed port dropped');
  assert.deepEqual(seen, [
    'http://127.0.0.1:38911/api/v1/status',
    'http://127.0.0.1:38912/api/v1/status',
  ]);
  assert.ok(!seen.some((u) => u.includes(':13335/')), 'legacy base must not be tried');
  // The session base stays on the refreshed port: the next request still
  // targets 38912 and, when it recovers, succeeds without ever pinning 13335.
  seen.length = 0;
  globalThis.fetch = async (url) => {
    seen.push(String(url));
    return respond(200, { ok: true });
  };
  assert.deepEqual(await client.api('/status'), { ok: true });
  assert.deepEqual(seen, ['http://127.0.0.1:38912/api/v1/status']);
});

test('two concurrent requests on the same dead port both retry the refreshed port', async () => {
  const seen = [];
  let initialFetches = 0;
  let releaseInitial;
  const initialGate = new Promise((resolve) => { releaseInitial = resolve; });
  let portQueries = 0;
  globalThis.FreeV6Host = {
    isAvailable: () => true,
    invoke: async (cmd) => {
      if (cmd === 'get_api_token') return 'tok';
      portQueries++;
      return portQueries <= 2 ? 38911 : 38912;
    },
  };
  globalThis.fetch = async (url) => {
    const target = String(url);
    seen.push(target);
    if (target.startsWith('http://127.0.0.1:38911/')) {
      // Hold both first attempts until both requests are in flight, so each
      // has already captured its own sentBase before any refresh is published.
      initialFetches++;
      if (initialFetches === 2) releaseInitial();
      await initialGate;
      throw connectionRefused();
    }
    if (target.startsWith('http://127.0.0.1:38912/')) {
      return respond(200, { ok: true, via: 'fresh' });
    }
    throw new Error(`unexpected fetch ${target}`);
  };
  const client = loadClient();
  const [a, b] = await Promise.all([client.api('/status'), client.api('/status')]);
  assert.deepEqual(a, { ok: true, via: 'fresh' });
  assert.deepEqual(b, { ok: true, via: 'fresh' });
  const fresh = seen.filter((u) => u.startsWith('http://127.0.0.1:38912/api/v1/status'));
  assert.equal(fresh.length, 2, `both requests must retry the refreshed port, saw ${seen.join(', ')}`);
  assert.ok(!seen.some((u) => u.includes(':13335/')), `no legacy fallback when a new port was found: ${seen.join(', ')}`);
  // An extra request confirms apiBase converged on the refreshed port.
  await client.api('/status');
  assert.equal(seen[seen.length - 1], 'http://127.0.0.1:38912/api/v1/status');
});

test('a slow legacy success does not overwrite a base another request already published', async () => {
  const seen = [];
  let hostPort = 38911;
  let releaseLegacy;
  const legacyCalls = [];
  globalThis.FreeV6Host = {
    isAvailable: () => true,
    invoke: async (cmd) => (cmd === 'get_api_token' ? 'tok' : hostPort),
  };
  globalThis.fetch = (url) => {
    const target = String(url);
    seen.push(target);
    if (target.startsWith('http://127.0.0.1:38911/')) {
      return Promise.reject(connectionRefused());
    }
    if (target.startsWith('http://127.0.0.1:13335/')) {
      legacyCalls.push(target);
      if (legacyCalls.length === 1) {
        // Request A's legacy fallback parks here until the test releases it.
        return new Promise((resolve) => { releaseLegacy = () => resolve(respond(200, { via: 'legacy' })); });
      }
      return Promise.resolve(respond(200, { via: 'legacy' }));
    }
    if (target.startsWith('http://127.0.0.1:38912/')) {
      return Promise.resolve(respond(200, { via: 'fresh' }));
    }
    return Promise.reject(new Error(`unexpected fetch ${target}`));
  };
  const client = loadClient();
  const requestA = client.api('/status');
  for (let i = 0; i < 200 && legacyCalls.length === 0; i++) {
    await new Promise((resolve) => setTimeout(resolve, 5));
  }
  assert.equal(legacyCalls.length, 1, 'A fell back to legacy and is parked there');
  assert.ok(seen.includes('http://127.0.0.1:38911/api/v1/status'), 'A first tried the reserved port');

  // While A is parked on legacy, the host publishes helper port 38912 and
  // request B lands on it.
  hostPort = 38912;
  assert.deepEqual(await client.api('/status'), { via: 'fresh' });

  // A's slow legacy response arrives after B published the newer base.
  releaseLegacy();
  assert.deepEqual(await requestA, { via: 'legacy' });

  // The session must still point at 38912: the legacy pin cannot win.
  assert.deepEqual(await client.api('/status'), { via: 'fresh' });
  assert.equal(legacyCalls.length, 1, 'later requests must not go to the legacy port');
  assert.ok(seen.includes('http://127.0.0.1:38912/api/v1/status'));
});
