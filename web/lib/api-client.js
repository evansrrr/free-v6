/*
 * Local API client (R4-2 阶段一): per-request timeout tiers, the per-launch
 * bearer token, the reserved-port retry and the 13335 legacy fallback, all in
 * one module so app.js only calls api().
 *
 * Session state (apiToken/apiBase) lives inside this closure — callers never
 * touch it. The Host bridge (lib/host.js) is resolved lazily at call time so
 * node tests can inject their own bridge via globalThis.FreeV6Host.
 *
 * Same UMD shape as lib/version.js: a classic script that also works under
 * `require()` in node:test.
 */
(function (root, factory) {
  const api = factory(root);
  if (typeof module === 'object' && module.exports) module.exports = api;
  else root.FreeV6ApiClient = api;
})(typeof globalThis !== 'undefined' ? globalThis : this, function (root) {
  'use strict';

  const DEFAULT_API_BASE = 'http://127.0.0.1:13335/api/v1';
  const DEFAULT_API_TIMEOUT_MS = 15000;

  let apiBase = null;
  let apiToken = null;

  function hostBridge() {
    const host = root.FreeV6Host;
    return host && typeof host.isAvailable === 'function' ? host : null;
  }

  async function loadApiBase() {
    const host = hostBridge();
    if (!host || !host.isAvailable()) return null;
    try {
      const port = await host.invoke('get_helper_port');
      return typeof port === 'number' && port > 0 ? `http://127.0.0.1:${port}/api/v1` : null;
    } catch (_) {
      return null;
    }
  }

  async function loadApiToken() {
    const host = hostBridge();
    if (!host || !host.isAvailable()) return null;
    try {
      const token = await host.invoke('get_api_token');
      return typeof token === 'string' && token ? token : null;
    } catch (_) {
      return null;
    }
  }

  // 表在 lib/api-timeouts.js（纯函数，node:test 覆盖）。取不到就退到 15s：
  // 宁可保守，也不要让一个加载顺序问题把超时变成"永远"。
  function apiTimeoutMs(path) {
    const table = root.FreeV6ApiTimeouts;
    if (table && typeof table.timeoutFor === 'function') return table.timeoutFor(path);
    // 表没加载成功（脚本被删/缓存错乱）：至少别让 start/stop 退回默认值——
    // 那会让一次正常的长启动被判成超时。420s 与 lib/api-timeouts.js 的
    // start 档一致，改档位时两处一起改。
    return /^\/proxy\/(?:start|stop)\b/.test(String(path || '')) ? 420000 : DEFAULT_API_TIMEOUT_MS;
  }

  function apiTimeoutError(path, timeoutMs) {
    const error = new Error(`请求超时（${Math.round(timeoutMs / 1000)}s）: ${path}`);
    error.code = 'timeout';
    return error;
  }

  async function api(path, options = {}) {
    if (apiToken === null) apiToken = await loadApiToken();
    if (apiBase === null) apiBase = (await loadApiBase()) || DEFAULT_API_BASE;

    // 每个请求自带截止时间：helper 挂死时调用方不能永远等下去（/status 轮询会
    // 一直排队，节点列表会停在旧数据上）。fetch 与其后的 body 读取共用这个
    // signal，所以超时不会只截断连接、留下一个永远读不完的响应。
    const timeoutMs = apiTimeoutMs(path);
    const controller = new AbortController();
    const timer = setTimeout(() => controller.abort(), timeoutMs);
    const doFetch = (base, token) =>
      fetch(`${base}${path}`, {
        ...options,
        signal: controller.signal,
        headers: {
          'Content-Type': 'application/json',
          ...(token ? { Authorization: `Bearer ${token}` } : {}),
          ...(options.headers || {}),
        },
      });
    try {
      let response;
      try {
        response = await doFetch(apiBase, apiToken);
      } catch (err) {
        // 超时不是"端口不对"。回落 13335 会让等待翻倍，而且 13335 上的旧 helper
        // 也不会更快——只对连接失败回落。
        if (err && err.name === 'AbortError') throw apiTimeoutError(path, timeoutMs);
        // helper 绑定预留端口失败时会回退到系统新分配的端口，并把真实端口写进
        // state/helper.port（壳的 get_helper_port 读的就是它）。连接失败时重取
        // 一次 base：端口变了就换到新端口再试；没变才走原来的 13335 回落。
        try {
          const refreshed = await loadApiBase();
          if (refreshed && refreshed !== apiBase) {
            apiBase = refreshed;
            response = await doFetch(apiBase, apiToken);
          }
        } catch (_) {
          response = undefined;
        }
        if (!response) {
          // A dead reserved port means either a not-yet-up helper or a mixed build:
          // the shell dials a random port but the un-replaced old helper still sits
          // on 13335. Retry once on the legacy port and remember it for this session
          // so every later request (status polling, start/stop) reaches the helper.
          // Both helpers read FREEV6_API_TOKEN from the shell, so the token still
          // matches — no need to reload it here.
          const legacy = DEFAULT_API_BASE;
          if (apiBase === legacy) throw err;
          try {
            response = await doFetch(legacy, apiToken);
            apiBase = legacy;
          } catch (_) {
            throw err; // original error: the reserved port is the expected one
          }
        }
      }
      // 401 → the token may be stale (shell reloaded) or was never fetched
      // (invoke raced startup): re-load once and retry once, never loop.
      if (response.status === 401) {
        const fresh = await loadApiToken();
        if (fresh && fresh !== apiToken) {
          apiToken = fresh;
          response = await doFetch(apiBase, apiToken);
        }
      }
      // 204/空体不是错误，但也不能让 JSON.parse 的报错盖住状态码。
      let payload = {};
      if (response.status !== 204) {
        try {
          payload = await response.json();
        } catch (err) {
          if (err && err.name === 'AbortError') throw apiTimeoutError(path, timeoutMs);
          const parseError = new Error(response.ok ? '响应格式错误' : `HTTP ${response.status}`);
          if (response.ok) parseError.code = 'bad-json';
          throw parseError;
        }
      }
      if (!response.ok) {
        const error = new Error(payload.error || `HTTP ${response.status}`);
        // 机器可读错误码（如 port-conflict）随错误对象上抛，上层据此给精准提示
        error.code = payload.code;
        // 英文原文（port-conflict / warp-register 等）单独放 detail，
        // 日志里中文 + 原文各一句。
        error.detail = payload.detail;
        throw error;
      }
      return payload;
    } finally {
      clearTimeout(timer);
    }
  }

  // 测试与"shell 换了新一轮启动"场景：清空会话状态，下次 api() 重新取
  // token/base。
  function resetSession() {
    apiBase = null;
    apiToken = null;
  }

  return { api, loadApiBase, loadApiToken, apiTimeoutMs, apiTimeoutError, resetSession, DEFAULT_API_BASE };
});
