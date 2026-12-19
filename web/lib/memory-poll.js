/*
 * 内存卡轮询门控（P0-4）：仪表盘内存卡只在"仪表盘可见"时采样。
 *
 * get_memory_usage 改成轻量实现后单次采样已降到亚毫秒级，但内存卡只在
 * dashboard 显示，其它页面与窗口隐藏期间继续轮询仍是白做工。这里把
 * "何时采样 / 何时立即补采" 的纯决策拆出来，app.js 只负责调用与 DOM。
 *
 * Same UMD shape as lib/single-flight.js.
 */
(function (root, factory) {
  const api = factory();
  if (typeof module === 'object' && module.exports) module.exports = api;
  else root.FreeV6MemoryPoll = api;
})(typeof globalThis !== 'undefined' ? globalThis : this, function () {
  'use strict';

  const MEMORY_VIEW = 'dashboard';
  // 内存数值变化慢；新的采样实现 < 1 ms，3 s 既能及时更新也不心疼 CPU。
  const MEMORY_REFRESH_MS = 3000;

  // 定时器/回到前台时是否该采样：窗口可见且当前正停在仪表盘。
  function shouldSampleMemory(activeView, hidden) {
    return activeView === MEMORY_VIEW && !hidden;
  }

  // 视图切换时是否需要立即补采一次：仅"进入仪表盘"需要；离开不采。
  function shouldRefreshOnViewChange(previousView, nextView) {
    return previousView !== nextView && nextView === MEMORY_VIEW;
  }

  return { MEMORY_VIEW, MEMORY_REFRESH_MS, shouldSampleMemory, shouldRefreshOnViewChange };
});
