/*
 * 单飞控制（R9-1）：上一轮还没落定时，下一次触发直接跳过。
 *
 * 轮询专用：helper 半死（端口在听、请求不回）时，3s 的 interval 不会把
 * /status 与 /runtime 越叠越多，也不会让晚到的旧响应覆盖新状态。
 * 与 lib 里其它模块同款 UMD，node:test 可直接 require。
 */
(function (root, factory) {
  const api = factory();
  if (typeof module === 'object' && module.exports) module.exports = api;
  else root.FreeV6SingleFlight = api;
})(typeof globalThis !== 'undefined' ? globalThis : this, function () {
  'use strict';

  // createSingleFlight 返回包装后的函数：
  //   * 进行中再次调用 → 立即返回 undefined（调用方不需要区分）；
  //   * 任务抛错照常抛给调用方，但标志一定会复位；
  //   * 参数原样透传，this 也透传。
  function createSingleFlight(task) {
    if (typeof task !== 'function') throw new TypeError('task must be a function');
    let inFlight = false;
    return async function singleFlight(...args) {
      if (inFlight) return undefined;
      inFlight = true;
      try {
        return await task.apply(this, args);
      } finally {
        inFlight = false;
      }
    };
  }

  return { createSingleFlight };
});
