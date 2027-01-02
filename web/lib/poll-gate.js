/*
 * 轮询门控（B1/P0-2）：把"什么时候该发起/继续轮询"的决策从 app.js 里拆出来，
 * 纯函数、node:test 直接覆盖。
 *
 * 两个不同的"隐藏"概念：
 *   - hidden        = 浏览器 visibilityState（真正后台页；现状保持不变）
 *   - pageActive    = 宿主窗口可见（最小化保持 true，收集与绘制不暂停；
 *                     仅托盘隐藏/静默启动为 false。Rust SetIsVisible 同步；
 *                     浏览器预览恒 true）
 *
 * 关键安全约束：/status 同时承担"首次连上补查 + 自动启动"决策，helper 冷启动
 * 需要 0.3–2.9 s 才监听。pageActive=false 时只有在会话已经完全落定后才允许
 * 暂停状态轮询；否则静默启动 + 自动运行会永远等不到首次成功响应。
 */
(function (root, factory) {
  const api = factory();
  if (typeof module === 'object' && module.exports) module.exports = api;
  else root.FreeV6PollGate = api;
})(typeof globalThis !== 'undefined' ? globalThis : this, function () {
  'use strict';

  // 非仪表盘视图的流量账本采样间隔：累计计数差值保证字节不丢，只是刷新变慢。
  const OFF_VIEW_TRAFFIC_MS = 5000;
  // 超过这个跨度的两次采样不连成"最近 60 秒"曲线（仍然计入累计账本）。
  const TRAFFIC_GAP_MS = 5000;

  function shouldPollStatus(input) {
    const {
      pageActive,
      hidden,
      helperOnline,
      startupHandled,
      autoArmed,
      transition,
      startFlowBusy,
    } = input || {};
    if (hidden) return false;
    if (pageActive !== false) return true;
    if (!helperOnline) return true;
    if (!startupHandled) return true;
    if (autoArmed || transition || startFlowBusy) return true;
    return false;
  }

  function shouldPollTraffic(input) {
    const { pageActive, hidden, running, activeView, now, lastAt } = input || {};
    if (hidden || pageActive === false || !running) return false;
    if (activeView === 'dashboard') return true;
    const elapsed = Number(now) - Number(lastAt);
    return Number.isFinite(elapsed) && elapsed >= OFF_VIEW_TRAFFIC_MS;
  }

  function shouldPollProxies(input) {
    const { pageActive, hidden, helperOnline, running, activeView } = input || {};
    return !hidden
      && pageActive !== false
      && Boolean(helperOnline)
      && Boolean(running)
      && activeView === 'proxies';
  }

  function trafficHistoryGap(elapsedMs, thresholdMs) {
    const limit = typeof thresholdMs === 'number' ? thresholdMs : TRAFFIC_GAP_MS;
    return Number.isFinite(elapsedMs) && elapsedMs > limit;
  }

  return {
    OFF_VIEW_TRAFFIC_MS,
    TRAFFIC_GAP_MS,
    shouldPollStatus,
    shouldPollTraffic,
    shouldPollProxies,
    trafficHistoryGap,
  };
});
