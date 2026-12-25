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
  let apiBaseTrusted = false;
  let apiToken = null;

  function hostBridge() {
    const host = root.FreeV6Host;
    return host && typeof host.isAvailable === 'function' ? host : null;
  }

  function baseForPort(port) {
    return `http://127.0.0.1:${port}/api/v1`;
  }

  function helperNotReadyError() {
    const error = new Error('helper 尚未就绪，请稍候');
    error.code = 'helper-not-ready';
    return error;
  }

  // Parse get_helper_port's reply:
  //   number > 0        old shell: reserved port (handshake not observable)
  //   number 0          old shell: reservation failed -> historical 13335 default
  //   {state:"ready",port}   new shell: port reported by the spawned helper on
  //                          its stderr event stream (trusted; never fall back
  //                          to the legacy 13335 listener)
  //   {state:"pending"} / {state:"failed"}  new shell: handshake not ready
  function parseHelperPortReply(raw) {
    if (typeof raw === 'number') {
      if (raw > 0 && raw <= 65535) {
        return { kind: 'ready', base: baseForPort(raw), trusted: false };
      }
      return { kind: 'legacy-default' };
    }
    if (raw && typeof raw === 'object') {
      if (raw.state === 'ready' && typeof raw.port === 'number' && raw.port > 0 && raw.port <= 65535) {
        return { kind: 'ready', base: baseForPort(raw.port), trusted: true };
      }
      if (raw.state === 'pending') return { kind: 'pending' };
      return { kind: 'failed' };
    }
    return { kind: 'failed' };
  }

  async function resolveHostPort() {
    const host = hostBridge();
    if (!host || !host.isAvailable()) return { kind: 'no-host' };
    let raw;
    try {
      raw = await host.invoke('get_helper_port');
    } catch (_) {
      return { kind: 'failed' };
    }
    return parseHelperPortReply(raw);
  }

  // Exported for callers that only need a base string; null means "no ready
  // base" (browser preview, old-shell default fallback, or handshake pending).
  async function loadApiBase() {
    const resolved = await resolveHostPort();
    return resolved.kind === 'ready' ? resolved.base : null;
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
    if (apiBase === null) {
      const resolved = await resolveHostPort();
      if (resolved.kind === 'pending' || resolved.kind === 'failed') {
        // New shell: the helper has not published its bound port yet (or
        // failed). Never guess the reserved port or fall back to 13335 here.
        throw helperNotReadyError();
      }
      if (resolved.kind === 'ready') {
        apiBase = resolved.base;
        apiBaseTrusted = resolved.trusted;
      } else {
        apiBase = DEFAULT_API_BASE;
        apiBaseTrusted = false;
      }
    }
    // The base this request actually sends to. Concurrent requests share the
    // module-level apiBase, so a retry must compare any refreshed port against
    // this request's own base — not against a value another request just
    // published — and must only publish when it still owns the shared slot.
    const sentBase = apiBase;
    const sentTrusted = apiBaseTrusted;

    // 每个请求自带截止时间：helper 挂死时调用方不能永远等下去（/status 轮询会
    // 一直排队，节点列表会停在旧数据上）。fetch 与其后的 body 读取共用这个
    // signal，所以超时不会只截断连接、留下一个永远读不完的响应。
    const timeoutMs = apiTimeoutMs(path);
    const deadline = Date.now() + timeoutMs;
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
      let responseBase = sentBase;
      try {
        response = await doFetch(sentBase, apiToken);
      } catch (err) {
        // 超时不是"端口不对"。回落 13335 会让等待翻倍，而且 13335 上的旧 helper
        // 也不会更快——只对连接失败回落。
        if (err && err.name === 'AbortError') throw apiTimeoutError(path, timeoutMs);
        // helper 绑定预留端口失败时会回退到系统新分配的端口，并在自己的
        // stderr 事件流里自报实际监听端口（壳 get_helper_port 返回结构化握手
        // 结果；state/helper.port 只是诊断提示，不参与鉴权路由）。连接失败时
        // 重新读取一次：端口变了就换到新端口再试；没变才按旧壳逻辑回落 13335。
        //
        // The timer above only aborts fetch; a stalled Host bridge would
        // otherwise leave this lookup pending forever past the request
        // deadline. Race it against the remaining budget and surface the
        // timeout instead of falling through to the legacy retry.
        const remainingMs = deadline - Date.now();
        if (remainingMs <= 0) throw apiTimeoutError(path, timeoutMs);
        let refreshResult = null;
        let refreshTimer = null;
        try {
          refreshResult = await Promise.race([
            resolveHostPort(),
            new Promise((_, reject) => {
              refreshTimer = setTimeout(
                () => reject(apiTimeoutError(path, timeoutMs)),
                remainingMs,
              );
            }),
          ]);
        } catch (refreshErr) {
          if (refreshErr && refreshErr.code === 'timeout') throw refreshErr;
          refreshResult = { kind: 'failed' };
        } finally {
          clearTimeout(refreshTimer);
        }
        const refreshed = refreshResult && refreshResult.kind === 'ready'
          ? refreshResult.base
          : null;
        if (refreshed && refreshed !== sentBase) {
          if (apiBase === sentBase) {
            apiBase = refreshed;
            apiBaseTrusted = Boolean(refreshResult.trusted);
          }
          responseBase = refreshed;
          try {
            response = await doFetch(refreshed, apiToken);
          } catch (retryErr) {
            // The new port is the helper's real address: a timeout there is a
            // timeout, and any other failure is surfaced as-is instead of
            // falling back to (and pinning) the legacy port for the session.
            if (retryErr && retryErr.name === 'AbortError') {
              throw apiTimeoutError(path, timeoutMs);
            }
            throw retryErr;
          }
        } else {
          // Never send the bearer token to the legacy 13335 listener when this
          // launch's base came from the shell handshake (or when the handshake
          // is now pending/failed): only the spawned helper's reported port may
          // receive it. Old shells (numeric port reply) keep the historical
          // mixed-build fallback below.
          if (sentTrusted) throw err;
          if (refreshResult && (refreshResult.kind === 'pending' || refreshResult.kind === 'failed')) {
            throw err;
          }
          // A dead reserved port means either a not-yet-up helper or a mixed build:
          // the shell dials a random port but the un-replaced old helper still sits
          // on 13335. Retry once on the legacy port and remember it for this session
          // so every later request (status polling, start/stop) reaches the helper.
          // Both helpers read FREEV6_API_TOKEN from the shell, so the token still
          // matches — no need to reload it here. Only taken when no new port was
          // found: a failed refreshed-port retry must not land here.
          const legacy = DEFAULT_API_BASE;
          if (sentBase === legacy) throw err;
          try {
            response = await doFetch(legacy, apiToken);
            responseBase = legacy;
            // A slow legacy success must not overwrite a newer base another
            // request published meanwhile (nor pin legacy over it).
            if (apiBase === sentBase) {
              apiBase = legacy;
              apiBaseTrusted = false;
            }
          } catch (legacyErr) {
            if (legacyErr && legacyErr.name === 'AbortError') {
              throw apiTimeoutError(path, timeoutMs);
            }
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
          try {
            response = await doFetch(responseBase, apiToken);
          } catch (retryErr) {
            if (retryErr && retryErr.name === 'AbortError') {
              throw apiTimeoutError(path, timeoutMs);
            }
            throw retryErr;
          }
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
    apiBaseTrusted = false;
    apiToken = null;
  }

  return { api, loadApiBase, loadApiToken, apiTimeoutMs, apiTimeoutError, resetSession, DEFAULT_API_BASE };
});
