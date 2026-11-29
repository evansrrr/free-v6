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

  return { decideCoreRow };
});
