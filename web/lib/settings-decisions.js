/*
 * Settings render decisions (R4-2 阶段三): the pure part of the settings
 * "内核" row — pill visibility/text, download-button visibility/label and the
 * version-range block classification — split out of app.js so CI tests the
 * decisions without a DOM. app.js keeps the DOM writes and the once-per-
 * session log flags.
 *
 * Same UMD shape as lib/version.js.
 */
(function (root, factory) {
  const api = factory(root);
  if (typeof module === 'object' && module.exports) module.exports = api;
  else root.FreeV6SettingsDecisions = api;
})(typeof globalThis !== 'undefined' ? globalThis : this, function (root) {
  'use strict';

  const versionLib = (root && root.FreeV6Version) || require('./version.js');

  // decideCoreRow 决定内核行怎么渲染：
  //   * pill：在线且已检查 → 显示版本（被抑制的更新追加「曾启动失败」）；
  //     否则显示 '--'；未检查且未安装 → 整行 pill 隐藏。
  //   * 按钮：未安装 → 「下载」；有可用更新且未被客户端区间拦下 → 「更新」。
  //   * blockedLog：内核兼容区间（minApp/maxApp）把更新拦下时给出一条
  //     可行动说明（tooOld 是错误级，tooNew 只是"暂不提示"）。
  function decideCoreRow(input) {
    const checked = Boolean(input.helperOnline) && Boolean(input.runtimeChecked);
    const update = input.coreUpdate;
    const hasUpdate = Boolean(update);
    const appVersion = String(input.appVersion || '0.0.0');
    const tooOld = Boolean(update && update.minApp) && versionLib.cmpVersion(appVersion, update.minApp) < 0;
    const tooNew = Boolean(update && update.maxApp) && versionLib.cmpVersion(appVersion, update.maxApp) > 0;
    const blockedByApp = hasUpdate && (tooOld || tooNew);

    let blockedLog = null;
    if (blockedByApp) {
      blockedLog = tooOld
        ? { isError: true, message: `新内核需要 FreeV6 ${update.minApp} 或更高版本，请先更新软件` }
        : { isError: false, message: `客户端版本已超出内核 ${update.latest} 的验证范围（验证至 FreeV6 ${update.maxApp}），暂不提示该内核更新` };
    }

    let pillVisible = true;
    let pillText = '--';
    if (checked && !input.runtimePresent) {
      pillVisible = false;
    } else {
      pillText = checked ? (input.runtimeVersion || '已安装') : '--';
      if (update && update.suppressed) pillText += ' · 曾启动失败';
    }

    const showButton = checked && (!input.runtimePresent || (hasUpdate && !blockedByApp));
    const buttonLabel = input.runtimePresent ? '更新' : '下载';

    return { checked, pillVisible, pillText, pillReady: checked, showButton, buttonLabel, blockedByApp, blockedLog };
  }

  // decideUsbShare 决定 USB 共享子页的状态行与链接展示（设置开关 + /status 的
  // 隧道运行态）：未启用 / 已建立 / 未检测到设备 / 建立失败 / 等待启动。
  function decideUsbShare(input) {
    const info = input.usbInfo || {};
    // Only a disabled-aware link: a stale vlessLink from /status must never
    // re-enable copy/send while USB sharing is switched off.
    const link = input.usbShare && typeof info.vlessLink === 'string' ? info.vlessLink : '';
    let statusText = '未启用';
    if (input.usbShare) {
      // applied 只在本次免流真的在跑时才算就绪：核心退出后 /status 里可能
      // 还留着上次的 applied=true，不能继续提示手机去连接。
      if (info.applied && input.proxyRunning) statusText = '隧道已建立，在手机 VPN 客户端连接即可';
      else if (info.reason === 'no-device') statusText = '未检测到已授权的 USB 调试设备';
      else if (info.reason === 'failed') statusText = info.error || '建立隧道失败';
      else if (!input.proxyRunning) statusText = '启动免流时自动建立隧道';
      else statusText = '等待建立隧道';
    }
    return {
      statusText,
      isError: Boolean(input.usbShare && info.reason === 'failed'),
      showLink: Boolean(link),
      linkText: link || '启用后生成',
      canSend: Boolean(link),
    };
  }

  return { decideCoreRow, decideUsbShare };
});
