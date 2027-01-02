/*
 * Per-endpoint request timeouts, derived from the helper's own budgets.
 *
 * Why a table instead of one number: a client timeout equal to the server
 * budget is a silent wrong answer. `/update/latest` may legitimately take the
 * full 15s budget; aborting at 15s makes the UI report "no update" while the
 * helper is still deciding. Every entry is therefore >= 1.5x the server budget.
 *
 * Same UMD shape as lib/version.js: a classic script that also works under
 * `require()` in node:test.
 */
(function (root, factory) {
  const api = factory();
  if (typeof module === 'object' && module.exports) module.exports = api;
  else root.FreeV6ApiTimeouts = api;
})(typeof globalThis !== 'undefined' ? globalThis : this, function () {
  'use strict';

  // 顺序即优先级。start 与 stop 分开计时：stop 的最坏是"120s 热点还原 + 拆除"
  // （129s，档位按 ×1.5 取 200s）；start 的最坏是"残留自愈 120s + 热点探测 30s
  // + 切换 120s + 回滚 60s + 就绪前的几步"，叠起来能到 400s 量级。档位小于真实
  // 最坏时，用户会看到"启动超时"而 helper 还在继续——界面与真实状态分裂，比多
  // 等几分钟糟得多。
  //
  // 新增接口必须同时登记服务端预算与这里的一档。
  const RULES = [
    [/^\/proxy\/start\b/, 420000],
    [/^\/proxy\/stop\b/, 200000],
    [/^\/chain\b/, 45000],
    [/^\/cloud-config\b/, 45000],
    [/^\/warp\/register\b/, 35000],
    [/^\/runtime\/check\b/, 30000],
    [/^\/update\/latest\b/, 25000],
    [/^\/notice\b/, 20000],
    [/^\/update\/download\b/, 10000],
    [/^\/runtime\/download\b/, 10000],
    [/^\/usb-share\b/, 15000], // 服务端 adb 预算 8s（devices + reverse / am start）
  ];

  // 其余接口（/status、/settings、/progress…）服务端都在 1s 内返回。
  const DEFAULT_TIMEOUT_MS = 10000;

  function timeoutFor(path) {
    const value = String(path || '');
    for (let i = 0; i < RULES.length; i += 1) {
      if (RULES[i][0].test(value)) return RULES[i][1];
    }
    return DEFAULT_TIMEOUT_MS;
  }

  return { timeoutFor, DEFAULT_TIMEOUT_MS };
});
