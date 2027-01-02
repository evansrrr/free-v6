'use strict';

// R4-2 阶段三的行为测试：设置页内核行的渲染决策从 app.js 拆出后，pill 与
// 按钮的显隐/文案、兼容区间拦截分类逐条保真。

const test = require('node:test');
const assert = require('node:assert/strict');

const { decideCoreRow, decideUsbShare } = require('../web/lib/settings-decisions.js');

test('offline helper: no pill, no button', () => {
  const row = decideCoreRow({ helperOnline: false, runtimeChecked: false, runtimePresent: false, runtimeVersion: '', coreUpdate: null, appVersion: '1.0.0' });
  assert.equal(row.checked, false);
  assert.equal(row.pillVisible, true);
  assert.equal(row.pillText, '--');
  assert.equal(row.showButton, false);
});

test('online, checked, no core: pill hidden, download button shows', () => {
  const row = decideCoreRow({ helperOnline: true, runtimeChecked: true, runtimePresent: false, runtimeVersion: '', coreUpdate: null, appVersion: '1.0.0' });
  assert.equal(row.pillVisible, false);
  assert.equal(row.showButton, true);
  assert.equal(row.buttonLabel, '下载');
});

test('installed core: pill shows the version, no button without an update', () => {
  const row = decideCoreRow({ helperOnline: true, runtimeChecked: true, runtimePresent: true, runtimeVersion: 'core-v0.3.0', coreUpdate: null, appVersion: '1.0.0' });
  assert.equal(row.pillVisible, true);
  assert.equal(row.pillText, 'core-v0.3.0');
  assert.equal(row.pillReady, true);
  assert.equal(row.showButton, false);
});

test('an available update turns the button into 更新', () => {
  const row = decideCoreRow({
    helperOnline: true, runtimeChecked: true, runtimePresent: true, runtimeVersion: 'core-v0.3.0',
    coreUpdate: { latest: 'core-v0.4.0', minApp: '', maxApp: '' },
    appVersion: '1.0.0',
  });
  assert.equal(row.showButton, true);
  assert.equal(row.buttonLabel, '更新');
  assert.equal(row.blockedByApp, false);
});

test('tooNew (client newer than the core verifies) blocks the update with an info log', () => {
  const row = decideCoreRow({
    helperOnline: true, runtimeChecked: true, runtimePresent: true, runtimeVersion: 'core-v0.3.0',
    coreUpdate: { latest: 'core-v0.3.0', minApp: '', maxApp: '0.5.6' },
    appVersion: '0.5.7-beta.2',
  });
  assert.equal(row.blockedByApp, true);
  assert.equal(row.showButton, false);
  assert.equal(row.blockedLog.isError, false);
  assert.match(row.blockedLog.message, /暂不提示该内核更新/);
});

test('tooOld (client older than the core requires) blocks with an error log', () => {
  const row = decideCoreRow({
    helperOnline: true, runtimeChecked: true, runtimePresent: true, runtimeVersion: 'core-v0.3.0',
    coreUpdate: { latest: 'core-v0.3.0', minApp: '0.5.7', maxApp: '' },
    appVersion: '0.5.6',
  });
  assert.equal(row.blockedByApp, true);
  assert.equal(row.blockedLog.isError, true);
  assert.match(row.blockedLog.message, /请先更新软件/);
});

test('a suppressed update marks the pill but keeps the 更新 button', () => {
  const row = decideCoreRow({
    helperOnline: true, runtimeChecked: true, runtimePresent: true, runtimeVersion: 'core-v0.3.0',
    coreUpdate: { latest: 'core-v0.3.0', suppressed: true },
    appVersion: '1.0.0',
  });
  assert.match(row.pillText, /曾启动失败/);
  assert.equal(row.showButton, true);
  assert.equal(row.buttonLabel, '更新');
});

test('checked but absent runtime with an update still offers the download', () => {
  const row = decideCoreRow({
    helperOnline: true, runtimeChecked: true, runtimePresent: false, runtimeVersion: '',
    coreUpdate: { latest: 'core-v0.4.0', minApp: '', maxApp: '' },
    appVersion: '1.0.0',
  });
  assert.equal(row.pillVisible, false);
  assert.equal(row.showButton, true);
  assert.equal(row.buttonLabel, '下载');
});

// ── USB 共享子页状态决策 ─────────────────────────────────────────────

test('usb share: disabled shows 未启用 and hides the link', () => {
  const row = decideUsbShare({ usbShare: false, proxyRunning: false, usbInfo: { enabled: false, applied: false } });
  assert.equal(row.statusText, '未启用');
  assert.equal(row.showLink, false);
  assert.equal(row.linkText, '启用后生成');
  assert.equal(row.canSend, false);
  assert.equal(row.isError, false);
});

test('usb share: disabled hides a stale link too', () => {
  const row = decideUsbShare({
    usbShare: false, proxyRunning: false,
    usbInfo: { enabled: false, applied: false, vlessLink: 'vless://x@127.0.0.1:17891#FreeV6-USB' },
  });
  assert.equal(row.statusText, '未启用');
  assert.equal(row.showLink, false);
  assert.equal(row.linkText, '启用后生成');
  assert.equal(row.canSend, false);
});

test('usb share: enabled but not running yet waits for proxy start', () => {
  const row = decideUsbShare({
    usbShare: true, proxyRunning: false,
    usbInfo: { enabled: true, applied: false, vlessLink: 'vless://x@127.0.0.1:17891#FreeV6-USB' },
  });
  assert.equal(row.statusText, '启动免流时自动建立隧道');
  assert.equal(row.showLink, true);
  assert.equal(row.linkText, 'vless://x@127.0.0.1:17891#FreeV6-USB');
  assert.equal(row.canSend, true);
});

test('usb share: applied tunnel reports success', () => {
  const row = decideUsbShare({
    usbShare: true, proxyRunning: true,
    usbInfo: { enabled: true, applied: true, vlessLink: 'vless://x@127.0.0.1:17891#FreeV6-USB' },
  });
  assert.match(row.statusText, /隧道已建立/);
  assert.equal(row.isError, false);
});

test('usb share: stale applied state is ignored once the proxy has stopped', () => {
  const row = decideUsbShare({
    usbShare: true, proxyRunning: false,
    usbInfo: { enabled: true, applied: true, vlessLink: 'vless://x@127.0.0.1:17891#FreeV6-USB' },
  });
  assert.equal(row.statusText, '启动免流时自动建立隧道');
  assert.equal(row.isError, false);
});

test('usb share: no-device and failed reasons are surfaced', () => {
  const noDevice = decideUsbShare({ usbShare: true, proxyRunning: true, usbInfo: { applied: false, reason: 'no-device' } });
  assert.match(noDevice.statusText, /未检测到已授权的 USB 调试设备/);
  assert.equal(noDevice.isError, false);
  const failed = decideUsbShare({ usbShare: true, proxyRunning: true, usbInfo: { applied: false, reason: 'failed', error: '未找到 adb' } });
  assert.equal(failed.statusText, '未找到 adb');
  assert.equal(failed.isError, true);
});

test('usb share: running without a reason yet is pending', () => {
  const row = decideUsbShare({ usbShare: true, proxyRunning: true, usbInfo: null });
  assert.equal(row.statusText, '等待建立隧道');
  assert.equal(row.showLink, false);
});
