/* ── State ── */

const state = {
  activeView: 'dashboard',
  helperOnline: false,
  proxyRunning: false,
  // /status 的 admin 探测（R3-11）：非管理员时启动必被 helper 拒绝，
  // 提前禁用 FAB 并说明原因。null = 未知（helper 未连上或非 Windows）。
  isAdmin: null,
  adminFabWarned: false,
  mode: 'rule',
  cidrs: [],
  devMode: false,
  autoStart: false,
  silentStart: false,
  autoRunProxy: false,
  hotkeyEnabled: false,
  hotspotShare: false,
  // /status 下报的热点共享运行态（下降沿弹“下次生效”提示用）
  hotspotActive: false,
  // USB 共享（手机 VPN 经 adb reverse 走免流）：设置开关 + 可选 adb 路径；
  // usbInfo 是 /status 下报的隧道运行态（applied/reason/vlessLink）。
  usbShare: false,
  adbPath: '',
  usbInfo: null,
  // FAB 忙碌指示：'starting'|'stopping' 期间 setRunning 不覆盖按钮文字
  transition: null,
  // B1：窗口是否真正活跃（宿主窗口可见；最小化保持活跃，仅托盘隐藏/静默
  // 启动为 false）。Rust 侧 SetIsVisible 同步下发；
  // 浏览器预览/宿主未响应时保持 true（旧行为）。
  pageActive: true,
  // 启动完成后的自动延迟测试延后到接入点页可见时再跑（不隐藏窗口打 28 个探测）
  autoDelayPending: false,
  // Update
  updateInfo: null,
  updatePhase: null,
  updateError: '',
  // Appearance
  dynamicColor: false,
  pureBlack: false,
  dynamicSeed: null,

  // Traffic
  trafficHistory: [],
  totalUpload: 0,
  totalDownload: 0,
  // Poll guard: a slow /connections response must not overlap the next tick.
  trafficPolling: false,
  // Same guard for the (larger) /proxies payload; without it a slow 9090
  // overlaps the next 5s tick.
  proxiesPolling: false,
  // Consecutive malformed snapshots, used to log one degradation warning.
  trafficParseFailures: 0,
  trafficParseWarned: false,

  // Notice（公告板）：启动时由 helper /api/v1/notice 拉取一次
  notices: [],
  noticeStale: false,
  noticeChecked: false, // 本会话是否已成功拉到公告（连上 helper 后只查一次）
  noticeChecking: false, // 请求在途防抖，避免连上瞬间重入
  noticeActive: 0, // 详情面板当前展示第几条（历史列表可切换）

  // Proxy
  proxyGroup: null,       // { now, all: [] }
  proxyDelays: {},
  testingDelay: false,
  delaysReady: false,
  // mihomo external-controller secret（helper /status 下发）：9090 直连
  // 携带的 Bearer；为空（尚无 secret 文件）时不加头。
  controllerSecret: '',
  // 链式代理（设置 → 核心）：/chain-proxy 权威状态 + 接入点页当前分组页签
  chain: { enabled: false, count: 0, sourceType: '', sourceUrl: '', names: [], error: '' },
  // 导入进行中（订阅拉取最长 30s）——独立字段，refreshChainStatus 整体
  // 重建 state.chain 时不能把它冲掉
  chainImporting: false,
  activeProxyTab: 'access',
  // 备用配置（设置 → 核心）：/cloud-config 权威状态。enabled+count>0 时出口
  // 由备用节点直接负责，不再需要 WARP 接入凭据。
  // locked = 公告里的总开关；默认 true（fail-closed），公告检查完才可能放行。
  cloud: { enabled: false, count: 0, names: [], portalHost: '', entryMasked: '', updatedAt: '', error: '', locked: true },
  // 拉取进行中（校园网内一次往返，通常 <2s；校外会等超时）
  cloudBusy: false,

  // Runtime
  runtimePresent: false,
  runtimeChecked: false,
  runtimeVersion: '',
  runtimeLegacy: false,
  // 内核更新检查结果：null 表示没有可用更新（或尚未检查成功）
  coreUpdate: null,
  coreChecking: false,
  coreChecked: false,
  warpRegistered: false,
  warpRegistering: false,
  warpAutoTried: false,
  // 已提示过「新版本被本机应用/系统拦截」，避免每次检查都重复弹
  coreUpdateBlockedLogged: false,
  coreUpdateSuppressedLogged: false,

  // Logs
  logs: [],
};

// Helper API base. The port is reserved per launch by the desktop shell
// (get_helper_port) so no leftover process can keep it pinned; the historical
// 13335 is the fallback for a browser preview, an older shell, or — crucially —
// a mixed build left by a failed in-place update (new shell/UI but an old
// helper still on 13335). The shell passes the same per-launch token to
// whichever helper it spawns, so retrying on 13335 stays authenticated.
// 本地 API 客户端（lib/api-client.js，R4-2 阶段一）：每启动随机的 bearer
// token、保留端口回落 13335、分档超时与 401 重试都收进模块内部；app.js
// 只调 api()，token/base 的会话状态不再出现在这里。
const { api } = globalThis.FreeV6ApiClient;
// 状态轮询的单飞（R9-1）：helper 半死时 3s 的 interval 不会把 /status 与
// /runtime 越叠越多（各 10s 超时），晚到的旧响应也不会再覆盖新状态。
const { createSingleFlight } = globalThis.FreeV6SingleFlight;
// 内存卡轮询门控（P0-4）：只在仪表盘且窗口可见时采样 get_memory_usage，
// 其它视图/隐藏期间定时器空转；切回仪表盘或回到前台时立即补采一次。
// 与 PollGate 一样对模块缺失/缓存撕裂留兜底，不能让解构报错拖垮整页初始化。
const {
  MEMORY_REFRESH_MS,
  shouldSampleMemory,
  shouldRefreshOnViewChange,
} = globalThis.FreeV6MemoryPoll || {
  MEMORY_REFRESH_MS: 3000,
  shouldSampleMemory: (activeView, hidden) => activeView === 'dashboard' && !hidden,
  shouldRefreshOnViewChange: (previousView, nextView) =>
    previousView !== nextView && nextView === 'dashboard',
};
// 轮询门控（P0-2/B1）：纯决策在 lib/poll-gate.js，node:test 覆盖。
// 取不到模块（脚本缺失/缓存撕裂）时退到旧行为：状态/流量照旧，接入点定时器
// 不主动门控（仍受 running/helperOnline 门控）。
const PollGate = globalThis.FreeV6PollGate || {
  OFF_VIEW_TRAFFIC_MS: 5000,
  shouldPollStatus: ({ hidden }) => !hidden,
  shouldPollTraffic: ({ hidden, running }) => !hidden && Boolean(running),
  shouldPollProxies: ({ hidden, pageActive, helperOnline, running, activeView }) =>
    !hidden && pageActive !== false && Boolean(helperOnline) && Boolean(running)
      && activeView === 'proxies',
  trafficHistoryGap: () => false,
};
let pollStatusSingle = null;
let activeStateGen = 0;
let lastTrafficPollAt = 0;
const MAX_LOG = 100;
const TRAFFIC_POINTS = 60;

// Kernel-counter meter: baseline/reset/rate logic lives in traffic.js so it can
// be unit-tested without a DOM. A stale cached index.html without the script
// must not blank the whole UI; traffic simply stays at zero.
const trafficMeter = typeof FreeV6Traffic !== 'undefined' ? FreeV6Traffic.createMeter() : null;
// 缺字段（null/undefined/''）不是 0：那表示这一帧没有计数器，当成 0 会被判成
// 「内核重启、计数归零」，凭空造一次重置/暴涨。判空就放在这里，转换交给
// traffic.js；浏览器缓存了旧版 traffic.js（没有 toCounter）时走 Number 兜底，
// 不能让变量变成 undefined —— 调用抛的 TypeError 会被轮询的 catch 吞掉，流量静默归零。
function trafficCounter(value) {
  if (value === null || value === undefined || value === '') return NaN;
  if (typeof FreeV6Traffic !== 'undefined' && typeof FreeV6Traffic.toCounter === 'function') {
    return FreeV6Traffic.toCounter(value);
  }
  const num = Number(value);
  return Number.isFinite(num) ? num : NaN;
}

const $ = (s) => document.querySelector(s);
const $$ = (s) => [...document.querySelectorAll(s)];

/* ── Utility ── */

// 所有不可信字符串进入 innerHTML 前必须过这里：链式代理节点名来自第三方
// 订阅（可携带 `<img onerror=…>` 之类载荷），日志又会回显解析错误里的
// 节点名——不转义的话 webview 里执行任意脚本 = 窃取 helper token 打穿
// 鉴权。属性上下文（title/data-*）同样覆盖（引号转义）。dataset 读回时
// 浏览器会解码实体，switchProxy 拿到的仍是原始名字。
function escapeHTML(value) {
  return String(value)
    .replaceAll('&', '&amp;')
    .replaceAll('<', '&lt;')
    .replaceAll('>', '&gt;')
    .replaceAll('"', '&quot;')
    .replaceAll("'", '&#39;');
}

function formatBytes(bytes) {
  if (bytes < 1024) return bytes + ' B';
  if (bytes < 1048576) return (bytes / 1024).toFixed(1) + ' KB';
  if (bytes < 1073741824) return (bytes / 1048576).toFixed(1) + ' MB';
  return (bytes / 1073741824).toFixed(2) + ' GB';
}

function formatSpeed(bytesPerSec) {
  if (bytesPerSec < 1024) return bytesPerSec + ' B/s';
  if (bytesPerSec < 1048576) return (bytesPerSec / 1024).toFixed(1) + ' KB/s';
  if (bytesPerSec < 1073741824) return (bytesPerSec / 1048576).toFixed(1) + ' MB/s';
  return (bytesPerSec / 1073741824).toFixed(2) + ' GB/s';
}

/* ── API ── */

// Headers for direct mihomo controller (:9090) calls. Empty secret → no
// header, which pre-secret mihomo instances accept as-is.
function controllerHeaders(extra = {}) {
  return state.controllerSecret
    ? { Authorization: `Bearer ${state.controllerSecret}`, ...extra }
    : extra;
}

// 停止免流。快照损坏/读不出来时 helper 仍会成功停止、只跳过网络状态还原
// （restoreSkipped）——记进日志提示用户，不能静默吞掉。
//
// 顺带量一次端到端耗时：helper 侧的阶段耗时写在 helper.log，"点了停止要等
// 多久"这件事在前端也留一条可核对的记录，省得只有体感没有数字。
async function stopProxyApi() {
  const startedAt = performance.now();
  const payload = await api('/proxy/stop', { method: 'POST' });
  const elapsedMs = performance.now() - startedAt;
  // 停止请求已落定（mihomo 已停）后再递增：让 pollStatus 能区分「停止前
  // 发出的陈旧 /status」与「停止后发出的」——若在发起时递增，停止前发出的
  // 请求会在发起后才快照到新代数，其 running=true 不会被丢弃。
  proxyOpGen += 1;
  // 正常应在 1s 出头收尾（内核自己关 TUN 要 ~1s，这是它的固有耗时）。超过
  // 2s 才是异常，记一行：用户报"停止很慢"时这条日志和 helper.log 的 stop
  // 行能直接对上。
  if (elapsedMs >= 2000) {
    addLog(`停止免流耗时 ${(elapsedMs / 1000).toFixed(1)}s`);
  }
  if (payload.restoreSkipped) {
    addLog(`网络状态还原已跳过（快照不可用）: ${payload.restoreSkipped}`, true);
  }
  return payload;
}

/* Open a URL in the system browser (Tauri opener plugin), or a new tab when
   the UI runs standalone in a normal browser (dev server). */
async function openExternal(url) {
  // Only ever hand http(s) to the OS shell. The opener plugin already scopes
  // mailto:/tel:, but the browser fallback below does not, and a rejected
  // invoke still falls through to it — validate once, here.
  const target = String(url || '');
  if (!/^https?:\/\//i.test(target)) return;
  try {
    if (Host.isAvailable()) {
      await Host.invoke('plugin:opener|open_url', { url: target });
      return;
    }
  } catch (_) { /* fall through to the browser fallback */ }
  window.open(target, '_blank', 'noopener,noreferrer');
}

/* ── Logging ── */

function addLog(message, isError = false) {
  const now = new Date().toLocaleTimeString('zh-CN', { hour: '2-digit', minute: '2-digit', second: '2-digit' });
  state.logs.unshift({ time: now, msg: redactSecrets(message), error: isError });
  if (state.logs.length > MAX_LOG) state.logs.length = MAX_LOG;
  renderLogs();
}

function renderLogs() {
  const el = $('#logList');
  if (!el) return;
  el.innerHTML = state.logs.map(l =>
    `<div class="log-entry${l.error ? ' error' : ''}"><span class="log-time">${escapeHTML(l.time)}</span><span class="log-msg">${escapeHTML(l.msg)}</span></div>`
  ).join('');
}

/* ── Navigation ── */

const VIEW_TITLES = { dashboard: '仪表盘', proxies: '接入点', settings: '设置' };
const MODE_LABELS = { rule: '规则', global: '全局', direct: '直连' };

let viewTransitionGen = 0;

function showView(view) {
  const newView = $(`#${view}View`);
  if (!newView) return;
  // Same target already settled: nothing to do. During a transition the class
  // is not there yet, so repeated clicks still land instead of being swallowed.
  if (view === state.activeView && newView.classList.contains('active') && !newView.classList.contains('exiting')) return;

  const oldId = state.activeView;
  const oldView = oldId && oldId !== view ? $(`#${oldId}View`) : null;
  const gen = ++viewTransitionGen;
  // Synchronous owner: every later read (syncDelayFab, tests, rapid clicks)
  // sees the view the user just asked for.
  state.activeView = view;
  if (view === 'settings') preloadSettingsComponents();
  // 内存卡只在仪表盘显示：从其它视图切回来时立即补采一次，不等 3 s 周期。
  if (shouldRefreshOnViewChange(oldId, view)) refreshMemorySingle();
  // 流量轮询按视图降频/立即补样：累计计数器差值保证切换期间不丢账。
  if (view === 'dashboard') pollTraffic(true);
  // 接入点数据只在接入点页需要：进入即拉一次（正常停止态函数自行返回），
  // 并把启动后待跑的自动延迟测试补上（原流量不在隐藏/其它视图打 28 个探测）。
  if (view === 'proxies') {
    fetchProxies();
    maybeRunPendingAutoDelay();
  }

  // A rapid second switch must not leave a third view behind: collapse any
  // view that is neither the one we animate out nor the one we bring in.
  $$('.view').forEach(v => {
    if (v !== oldView && v !== newView) v.classList.remove('active', 'exiting');
  });

  // 切换期间只把滑块画成透明，**不锁滚动**：新旧视图会短暂同时占位（约
  // 160ms），内容高度翻倍会让滚动条闪现；overflow 保持 auto，所以切到设置页
  // 立刻就能滚，不用等滚动条"出来"。240ms ≈ 退场 160ms + 入场动画余量。
  const main = $('#mainContent');
  if (main) {
    main.classList.add('switching');
    clearTimeout(showView._unlockTimer);
    showView._unlockTimer = setTimeout(() => main.classList.remove('switching'), 240);
  }

  // Exit animation on the previous view. The timeout is generation-guarded so
  // a superseded transition cannot touch the current one.
  if (oldView) {
    oldView.classList.add('exiting');
    setTimeout(() => {
      if (gen !== viewTransitionGen) return;
      oldView.classList.remove('exiting', 'active');
    }, 160);
  }

  // Enter the new view after a short delay.
  setTimeout(() => {
    if (gen !== viewTransitionGen) return;
    $$('.view').forEach(v => {
      if (v !== newView) v.classList.remove('active', 'exiting');
    });
    newView.classList.add('active');
    $('#pageTitle').textContent = VIEW_TITLES[view] || view;
    // FABs are window-anchored: proxy toggle on dashboard, delay test on proxies
    $('#proxyToggle')?.classList.toggle('visible', view === 'dashboard');
    syncDelayFab();
  }, oldView ? 80 : 0);

  // Update nav highlighting immediately
  $$('.nav-item[data-view]').forEach(item => {
    const active = item.dataset.view === view;
    item.classList.toggle('active', active);
    if (active) item.setAttribute('aria-current', 'page');
    else item.removeAttribute('aria-current');
  });
}

/* ── Proxy Toggle ── */

// FAB icons (hand-drawn, single-color currentColor so they follow the theme
// and dynamic color): rounded play triangle / rounded square.
const ICON_PLAY = '<svg viewBox="0 0 24 24" aria-hidden="true"><polygon points="9.1,5.6 17.9,12 9.1,18.4" fill="currentColor" stroke="currentColor" stroke-width="3.4" stroke-linejoin="round"/></svg>';
const ICON_STOP = '<svg viewBox="0 0 24 24" aria-hidden="true"><rect x="6" y="6" width="12" height="12" rx="3.5"/></svg>';
// 窗口「还原」态图标。字体子集里没有 filter_none（会渲染成字母碎片），
// 这里手绘成两个错位方框，形状与 Material 的 filter_none 一致。
const ICON_RESTORE = '<svg viewBox="0 0 24 24" aria-hidden="true">'
  + '<rect x="4.6" y="8.6" width="10.8" height="10.8" rx="1.9" fill="none" stroke="currentColor" stroke-width="2.4"/>'
  + '<path d="M8.6 8.6V6.5A1.9 1.9 0 0 1 10.5 4.6h7A1.9 1.9 0 0 1 19.4 6.5v7a1.9 1.9 0 0 1-1.9 1.9h-2.1" fill="none" stroke="currentColor" stroke-width="2.4" stroke-linejoin="round"/>'
  + '</svg>';

// FAB 文案改为普通 <span class="fab-label">（md-fab 已替换为普通 button）。
// 注意：给普通 button 赋 fab.label 属性是无效的——文案必须写进 span，
// 否则「启动中…」结束后没有任何代码能把按钮文字恢复回来（卡死根因）。
function setFabLabel(text) {
  fabLabel($('#proxyToggle'), text);
}

// 通用 FAB 文案写入：任何带 .fab-label span 的按钮都走这里。
function fabLabel(fab, text) {
  const label = fab?.querySelector('.fab-label');
  if (label) label.textContent = text;
}

function setRunning(running) {
  state.proxyRunning = running;
  const fab = $('#proxyToggle');
  const icon = $('#toggleIcon');

  if (icon) icon.innerHTML = running ? ICON_STOP : ICON_PLAY;
  // 启停进行中（启动中…/停止中…）不让 3s 轮询抢回按钮文字
  if (fab && !state.transition) setFabLabel(running ? '停止免流' : '启动免流');
  fab?.classList.toggle('running', running);
  // 停止后 mihomo 已退出，接入点列表再无数据来源 → 立即清空回空态
  //（覆盖 FAB 停止、停止并退出、轮询检测到已停止、helper 断开四条路径）
  if (!running) clearProxyList();
  // 延迟测试只在运行时可点：停止后 :9090 已退出，无节点可测
  syncDelayFab();
  syncFabAdmin();
}

// R3-11：非管理员时启动必被 helper 拒（admin-required），提前禁用 FAB 并
// 说明原因；运行中不禁（停止不需要管理员）。isAdmin null（旧 helper/未知）
// 时保持原行为。
function syncFabAdmin() {
  const fab = $('#proxyToggle');
  if (!fab) return;
  const blocked = !state.proxyRunning && state.isAdmin === false;
  fab.disabled = blocked;
  fab.title = blocked ? '需要管理员权限才能启动免流：请以管理员身份重新打开 FreeV6' : '';
  if (blocked && !state.adminFabWarned) {
    state.adminFabWarned = true;
    addLog('当前没有管理员权限，无法启动免流；请以管理员身份重新打开 FreeV6', true);
  }
}

// 延迟测试 FAB 的可见性 = 接入点页 + 免流运行中。
// 停止免流后隐藏，避免点了只得到「无节点可测」的空转。
function syncDelayFab() {
  $('#delayTestFab')?.classList.toggle('visible', state.activeView === 'proxies' && state.proxyRunning);
}

// FAB 过渡态文案（检测中…/启动中…）。手动路径由点击处理器驱动，自动启动
// 此前全程不动按钮——整个过程停在「启动免流」，看起来像没反应。transition
// 同时挡住 3s 轮询 setRunning 把文字抢回「启动免流/停止免流」。
function fabPhase(text) {
  const fab = $('#proxyToggle');
  if (!fab) return;
  state.transition = 'starting';
  setFabLabel(text);
}

// 交还过渡态：按最终运行状态定形按钮（自动启动成功/失败/放弃、自动运行
// 开关被关掉时调用）。手动路径由点击处理器的 finally 自行恢复，不走这里。
function fabDone() {
  state.transition = null;
  const fab = $('#proxyToggle');
  if (fab) setFabLabel(state.proxyRunning ? '停止免流' : '启动免流');
}

/* ── start ── */

// core detect → IPv6 check (advisory) → /proxy/start.
// output { ok: true } or { ok: false, reason, message, detail }：
//   core    no runtime core detected
//   busy    last start still in progress
//   api     /proxy/start failed
// auto=true
let startFlowBusy = false;
let startFlowSettled = Promise.resolve(); // 上一次启动流程结束的信号（手动接管等待用）
// 启停操作代数。在主动启停「落定」时自增（启动在 setRunning(true) 后、停止在
// /proxy/stop 完成后），而非「发起」时——若在发起时自增，一个在停止发起后、
// 停止完成前发出的 /status 会快照到新代数，其携带的 running=true 就不会被
// 丢弃（表现为按钮停止后闪回「停止免流」再落回「启动免流」）。pollStatus 在
// 发出 /status 前快照、响应回来后比对，代数变了说明期间有状态落定，丢弃其
// 陈旧的 running 回灌。
let proxyOpGen = 0;
async function startProxyFlow(auto = false) {
  if (startFlowBusy) return { ok: false, reason: 'busy', message: '启动流程正在进行' };
  if (!state.helperOnline) return { ok: false, reason: 'helper', message: 'helper 未连接' };
  startFlowBusy = true;
  let release;
  startFlowSettled = new Promise((resolve) => { release = resolve; });
  try {
    // core detect: fehlen → hint download
    // 核心与 IPv6 检测阶段按钮显示「检测中…」（auto 同样走这套反馈）
    fabPhase('检测中…');
    try {
      applyRuntimeInfo(await api('/runtime'));
    } catch (_) { /* 保持上次已知状态 */ }
    if (!state.runtimePresent) return { ok: false, reason: 'core', message: '未检测到运行内核' };

    // IPv6 check: advisory only. No usable campus IPv6 → remind the user and
    // still try to start: whether the tunnel really works is decided by
    // /proxy/start, not by this hint. Developer mode skips the probe.
    if (!state.devMode) {
      if (!auto) addLog('检测本机 IPv6…');
      let verdict;
      try {
        verdict = await detectPublicIPv6();
      } catch (e) {
        verdict = { ip: '', note: '', warning: `IPv6 检测失败（${e.message}）` };
      }
      if (verdict.warning) {
        // Auto-run retries every 5s; emit the same reminder at most once per
        // automatic session instead of re-toasting/appending on every attempt.
        if (!auto || autoRun.lastIPv6Warning !== verdict.warning) {
          if (auto) autoRun.lastIPv6Warning = verdict.warning;
          addLog(`IPv6 检测提醒：${verdict.warning}（不阻止启动，继续尝试）`);
          showToast(`IPv6 检测提醒：${verdict.warning}`, 'warning');
        }
      } else if (!auto) {
        addLog(`IPv6 检测通过: ${verdict.ip}${verdict.note ? `（${verdict.note}）` : ''}`);
      }
    } else if (!auto) {
      addLog('开发者模式：跳过 IPv6 检测');
    }

    let started;
    try {
      // 热点共享开启时，WinRT 切换会重启移动热点（热点短暂断开是预期行为），
      // 在请求发出前先说明，用户看到热点掉线时不会误以为是故障。
      if (state.hotspotShare) addLog('热点共享：正在切换，移动热点将短暂重启');
      fabPhase('启动中…');
      started = await api('/proxy/start', { method: 'POST', body: JSON.stringify({ mode: state.mode, campusCidrs: state.cidrs, devMode: state.devMode }) });
    } catch (e) {
      return { ok: false, reason: 'api', message: e.message, code: e.code };
    }
    setRunning(true);
    // 启动落定：标记状态变更，供 pollStatus 丢弃陈旧 /status。
    proxyOpGen += 1;
    // 启动响应携带本轮渲染所用的 controller secret，先于下一次 /status
    // 轮询就位，紧随其后的流量/节点请求即可带上 Bearer
    if (typeof started.controllerSecret === 'string') state.controllerSecret = started.controllerSecret;
    reportHotspotResult(started?.hotspot, auto);
    reportNetworkNotice(started?.network);
    addLog(auto ? '自动启动免流成功' : '免流模式已启动');
    scheduleAutoDelayAfterStart();
    return { ok: true };
  } finally {
    startFlowBusy = false;
    release();
  }
}

// /proxy/start 响应里的热点共享结果（非阻断）：成功/未开热点记普通日志，
// 失败记错误日志并展开日志界面（自动启动时先把主窗口叫出来）。
function reportHotspotResult(hs, auto = false) {
  if (!hs) return;
  if (hs.applied) {
    state.hotspotActive = true;
    // restarted（WinRT 路径）会重启热点，明确记入日志；经典路径只切共享角色。
    addLog(hs.restarted ? '已重启移动热点，共享已生效' : '已将移动热点切换到代理出口');
    return;
  }
  if (hs.reason === 'not-running') {
    addLog('未检测到移动热点，共享跳过');
    return;
  }
  if (hs.reason === 'failed') {
    addLog(`热点共享失败: ${hs.error || '未知错误'}`, true);
    if (auto) tauriInvoke('window_show');
    $('#logDrawer')?.classList.add('open');
    $('#scrim')?.classList.add('open');
  }
  // disabled → 静默
}

// /proxy/start 响应里的网络自愈结果（非阻断）：上次会话的快照已过期被跳过，
// 或旧基线还原失败。两者都只影响历史残留，本次免流照常，所以只记日志：
// 前者按提示（信息），后者按错误（用户可能需要手动重新连一次网络）。
function reportNetworkNotice(net) {
  if (!net || !net.warning) return;
  addLog(net.warning, Boolean(net.failed));
}

// 手动启动失败：按原因给出引导弹窗与日志（自动运行的失败见 autoRunFail）
function reportStartFailure(res) {
  if (res.reason === 'core') {
    showCoreDialog();
    addLog('启动已取消：未检测到运行内核，请先下载', true);
  } else {
    addLog(`操作失败: ${res.message}`, true);
    // helper 现在把英文原文放在 detail（port-conflict / warp-register 等），
    // 用户日志保留一句中文 + 一句原文，排障不丢信息。
    if (res.detail) addLog(`详细信息: ${res.detail}`, true);
    // 端口被占（其他/残留的代理软件或上次的 mihomo）：toast 给可执行的指引
    if (res.code === 'port-conflict') showToast('请关闭并退出其他代理软件', 'error');
    // 凭据缺失（warp.json 不存在/损坏）：与注册失败同款 引导弹窗
    if (res.code === 'warp-missing') {
      showToast('接入凭据注册失败', 'error');
      openWarpFailDialog(res.message);
    }
    // 服务端 404 core-missing（前端预判之外的实际缺失，如内核文件被杀软隔离）：
    // 与前端预判同款引导，直接弹下载框而不是把英文错误留在日志里。
    if (res.code === 'core-missing') {
      showCoreDialog();
      showToast('未检测到运行内核，请先下载', 'error');
    }
    // 公告把备用配置关了（或没拿到公告）：出口不可用，引导去关掉备用配置
    if (res.code === 'cloud-locked') {
      showToast('备用配置当前未开放，请在设置中改用其他出口', 'error');
    }
  }
}

/* ── 自动运行免流 (设置 → 通用) ──────────────────────────────── */

// 开关打开后：软件被打开（helper 首次连上）即自动尝试启动免流。开机自启动
// 常落在网络就绪之前，因此接口异常 / 接入凭据未注册都视为“时机未到”，监听
// online 事件并按间隔重试；核心缺失等确定性失败才弹出主窗口交给用户处理。
// 每个会话只走一轮：启动成功、失败或用户手动接管（FAB 启动/停止）后不再自动尝试。
const autoRun = { armed: false, done: false, startupHandled: false, tries: 0, offlineTries: 0, regTries: 0, timer: null, lastWhy: '', lastIPv6Warning: '' };
const AUTO_RUN_RETRY_MS = 5000;
const AUTO_RUN_MAX_TRIES = 60;       // 短预算：已联网但接口/凭据类瞬态未就绪（≈5 分钟）
const AUTO_RUN_MAX_OFFLINE = 120;    // 长预算：开机冷启动「时机未到」类（≈10 分钟）
const AUTO_RUN_MAX_REG_TRIES = 3;    // WARP 凭据自动补注册次数

function disarmAutoRun() {
  autoRun.armed = false;
  if (autoRun.timer) {
    clearTimeout(autoRun.timer);
    autoRun.timer = null;
  }
}

function scheduleAutoRun(delay) {
  if (!autoRun.armed) return;
  if (autoRun.timer) clearTimeout(autoRun.timer);
  autoRun.timer = setTimeout(() => {
    autoRun.timer = null;
    runAutoStart().catch((e) => autoRunFail({ reason: 'api', message: e.message, code: e.code }));
  }, delay);
}

// helper 首次连上（即“软件被打开”）时判断一次：开关已开且免流未运行则排队自动启动。
// 本次会话只认这一次（startupHandled）——中途打开开关不立即启动，按需求要等到
// 下次打开软件才生效；helper 晚些才连上也没问题，首次连上时仍会排队。
function maybeArmAutoRun() {
  if (autoRun.startupHandled) return;
  if (!state.helperOnline) return; // helper 未就绪，等下一次连上再判断
  autoRun.startupHandled = true;
  if (!state.autoRunProxy) return;
  if (state.proxyRunning) { autoRun.done = true; return; }
  if (autoRun.armed || autoRun.done) return;
  autoRun.armed = true;
  autoRun.tries = 0;
  autoRun.offlineTries = 0;
  autoRun.regTries = 0;
  autoRun.lastWhy = '';
  autoRun.lastIPv6Warning = '';
  addLog('自动运行免流已就绪');
  // 自动启动期间按钮给过渡态反馈（排队/重试等待显示「启动中…」）
  fabPhase('启动中…');
  scheduleAutoRun(1200);
}

function autoRunRetry(why, long = false) {
  // long = 开机冷启动「时机未到」类（完全离线 / 无校园 IPv6）：走 10 分钟
  // 长预算。不能只看 navigator.onLine——L2 一连上它就是 true，而校园 v6
  // 前缀往往还要再等几分钟，5 分钟短预算会在网络真正就绪前把自动启动判死。
  if (navigator.onLine && !long) {
    autoRun.tries += 1;
    if (autoRun.tries > AUTO_RUN_MAX_TRIES) {
      autoRunFail({ reason: 'timeout', message: `自动启动免流超时：${why}` });
      return;
    }
  } else {
    // 长预算计数，online 事件仍会立即触发重试
    autoRun.tries = 0;
    autoRun.offlineTries += 1;
    if (autoRun.offlineTries > AUTO_RUN_MAX_OFFLINE) {
      autoRunFail({ reason: 'timeout', message: `自动启动免流超时：${why}` });
      return;
    }
  }
  // 只在原因变化或每 6 次（≈30 秒）记一条，避免刷屏
  if (why !== autoRun.lastWhy ||
      (autoRun.tries > 0 && autoRun.tries % 6 === 0) ||
      (autoRun.offlineTries > 0 && autoRun.offlineTries % 6 === 0)) {
    autoRun.lastWhy = why;
    addLog(`自动运行免流：${why}，稍后重试`);
  }
  // 重试等待期间按钮保持「启动中…」（不落回「启动免流」闪来闪去）
  fabPhase('启动中…');
  scheduleAutoRun(AUTO_RUN_RETRY_MS);
}

// 确定性失败：记日志、弹出主窗口，并给出能解释原因的界面
async function autoRunFail(res) {
  disarmAutoRun();
  autoRun.done = true;
  fabDone(); // 自动启动结束：按钮定形回「启动免流」
  if (!state.autoRunProxy) return; // 期间被用户关掉 → 不再打扰
  addLog(`自动启动免流失败：${res.message}`, true);
  if (res.code === 'port-conflict') showToast('请关闭并退出其他代理软件', 'error');
  try { await tauriInvoke('window_show'); } catch (_) { /* 浏览器预览无宿主 */ }
  if (res.reason === 'core') {
    showCoreDialog();
  } else {
    // 没有专用弹窗：直接展开日志，让用户看到失败原因
    $('#logDrawer')?.classList.add('open');
    $('#scrim')?.classList.add('open');
  }
}

async function runAutoStart() {
  if (!autoRun.armed || !state.autoRunProxy) { disarmAutoRun(); return; }
  if (state.proxyRunning) { disarmAutoRun(); autoRun.done = true; fabDone(); return; }
  if (!state.helperOnline) { autoRunRetry('helper 未连接'); return; }
  if (!navigator.onLine) { autoRunRetry('等待网络恢复', true); return; }
  // /proxy/start 依赖 state/warp.json：凭据注册失败（多因网络未就绪）时按重试兜底，
  // 但只自动补注册有限次，避免反复打 Cloudflare。备用配置可用时不吃这条依赖。
  if (!state.warpRegistered && !cloudReady()) {
    if (!state.warpRegistering && autoRun.regTries < AUTO_RUN_MAX_REG_TRIES) {
      autoRun.regTries += 1;
      registerWarp(true); // 不阻塞等待，成败交给下一轮
    }
    // 注册在途也计入重试，保证整轮自动启动有上限（不会无限等下去）
    autoRunRetry(state.warpRegistering ? '接入凭据注册中' : '接入凭据未就绪');
    return;
  }
  const res = await startProxyFlow(true);
  // 期间被手动接管（FAB 点击已 disarm）→ 不再重试、也不再定形按钮/弹窗，
  // 交由手动流程接管。
  if (!autoRun.armed) return;
  if (res.ok) {
    disarmAutoRun();
    autoRun.done = true;
    fabDone(); // 成功：按钮定形「停止免流」（setRunning 的文案被过渡态挡住）
    return;
  }
  // 开机冷启动的网络未就绪不在检测阶段拦停（IPv6 检测只是提醒），由
  // /proxy/start 的真实失败（api）按瞬态错误重试。
  if (res.reason === 'busy' || res.reason === 'helper') {
    autoRunRetry(res.message);
    return;
  }
  if (res.reason === 'api') {
    // 端口被占是确定性失败，直接弹提示；其余接口错误（快照抖动、
    // WaitReady 超时、开机 IO 风暴下的偶发 500）都视为瞬态重试。
    if (res.code === 'port-conflict') {
      await autoRunFail(res);
      return;
    }
    autoRunRetry(`启动接口异常：${res.message}`);
    return;
  }
  await autoRunFail(res);
}

/* ── IPv6 check (启动免流前的提示性检测) ────────────────────── */

// 判定逻辑全在 web/ipv6gate.js（纯函数，node:test 里跑同一份代码）：
// 校园前缀、逐地址取舍、提醒文案全在那里，这里只负责发请求与打日志。
const IPv6Gate = typeof FreeV6IPv6Gate !== 'undefined' ? FreeV6IPv6Gate : null;

// IPv6 前置检查。helper 只做两件事：列出本机的全局 IPv6（纯本地，微秒级），
// 再逐个地址绑源做一次 TCP 握手确认"这个地址"能出网（字面量地址，不查 DNS、
// 不调回显 API）。
//
// 结论只用于提醒（FreeV6IPv6Gate.decideIPv6Gate，web/ipv6gate.js）：记它要求
// 的日志，把 warning 交给调用方弹 toast，然后照常启动免流。请求本身失败也
// 绝不拦停——由调用方把异常折叠成提醒。
async function detectPublicIPv6() {
  if (!IPv6Gate) throw new Error('检测模块未加载（ipv6gate.js）');
  const res = await api('/ipv6/probe');
  const decision = IPv6Gate.decideIPv6Gate(res);
  for (const message of decision.messages || []) addLog(message);
  return { ip: decision.ip || '', note: decision.note || '', warning: decision.warning || '' };
}

/* ── Dialog layers: focus, inert, Escape ─────────────────────── */

// Closed scrims used to be opacity:0 + pointer-events:none, which left every
// button inside them in the tab order and in the accessibility tree (and kept
// aria-modal="true" on all nine). Closed layers are now [inert]; opening moves
// focus in, Tab is trapped, and closing returns focus to the trigger.
const dialogStack = [];
const DIALOG_BOX = '.net-dialog, .guide-dialog, .update-dialog';
const DIALOG_FOCUSABLE = [
  'a[href]', 'button:not([disabled])', 'input:not([disabled])',
  'select:not([disabled])', 'textarea:not([disabled])',
  '[tabindex]:not([tabindex="-1"])',
  'md-filled-button:not([disabled])', 'md-text-button:not([disabled])',
  'md-icon-button:not([disabled])', 'md-outlined-text-field:not([disabled])',
  'md-outlined-select:not([disabled])',
].join(',');

function dialogFocusables(root) {
  return [...root.querySelectorAll(DIALOG_FOCUSABLE)]
    .filter(el => el.getClientRects().length > 0);
}

function topDialog() {
  return dialogStack[dialogStack.length - 1] || null;
}

function openDialogLayer(scrim, { dismissible = true, canClose = null, initial = null, onClose = null } = {}) {
  if (!scrim) return;
  const existing = dialogStack.findIndex(d => d.scrim === scrim);
  if (existing >= 0) dialogStack.splice(existing, 1);
  dialogStack.push({ scrim, dismissible, canClose, trigger: document.activeElement, onClose });
  scrim.removeAttribute('inert');
  scrim.classList.add('open');
  scrim.querySelector(DIALOG_BOX)?.setAttribute('aria-modal', 'true');
  const target = initial || dialogFocusables(scrim)[0] || scrim.querySelector(DIALOG_BOX);
  target?.focus?.();
}

function closeDialogLayer(scrim, { restore = true } = {}) {
  if (!scrim) return;
  const idx = dialogStack.findIndex(d => d.scrim === scrim);
  const entry = idx >= 0 ? dialogStack.splice(idx, 1)[0] : null;
  scrim.classList.remove('open');
  scrim.setAttribute('inert', '');
  scrim.querySelector(DIALOG_BOX)?.removeAttribute('aria-modal');
  entry?.onClose?.();
  if (!restore) return;
  // Return focus to whatever opened this layer. If that element is gone (the
  // list was re-rendered), fall back to the dialog below, then to the page.
  const back = entry?.trigger;
  if (back && document.contains(back) && typeof back.focus === 'function') {
    back.focus();
    return;
  }
  const below = topDialog();
  const fallback = below ? dialogFocusables(below.scrim)[0] : null;
  fallback?.focus?.();
}

function trapDialogTab(event) {
  const top = topDialog();
  if (!top) return;
  const items = dialogFocusables(top.scrim);
  if (!items.length) return;
  const first = items[0];
  const last = items[items.length - 1];
  const active = document.activeElement;
  const inside = active && top.scrim.contains(active);
  if (event.shiftKey && (!inside || active === first)) {
    event.preventDefault();
    last.focus();
  } else if (!event.shiftKey && (!inside || active === last)) {
    event.preventDefault();
    first.focus();
  }
}

function installDialogKeyboard() {
  document.addEventListener('keydown', (e) => {
    if (e.key === 'Escape') {
      const top = topDialog();
      if (top) {
        if (top.dismissible && (!top.canClose || top.canClose())) {
          e.preventDefault();
          closeDialogLayer(top.scrim);
        }
        return; // an open modal consumes Escape, even a non-dismissible one
      }
      const drawer = $('#logDrawer');
      if (drawer?.classList.contains('open')) {
        e.preventDefault();
        closeLogsDrawer();
      }
      return;
    }
    if (e.key === 'Tab') trapDialogTab(e);
  });
}

/* ── Missing core (启动免流前的下载引导) ────────────────────── */

function showCoreDialog() {
  const dl = $('#coreDialogDownload');
  if (dl) { dl.disabled = false; dl.textContent = '下载'; }
  renderCoreDownloadProgress(0, false); // 复位上次残留的进度态
  openDialogLayer($('#coreDialogScrim'), { initial: $('#coreDialogDownload') });
}

function closeCoreDialog() {
  closeDialogLayer($('#coreDialogScrim'));
}

/* ── Quit confirm (tray 退出) ──────────────────────────────── */

function openQuitDialog() {
  openDialogLayer($('#quitDialogScrim'), { initial: $('#quitDialogCancel') });
}

function closeQuitDialog() {
  closeDialogLayer($('#quitDialogScrim'));
}

function openDevModeDialog() {
  openDialogLayer($('#devModeDialogScrim'), { initial: $('#devModeDialogCancel') });
}

function closeDevModeDialog() {
  closeDialogLayer($('#devModeDialogScrim'));
}

// 清除链式代理的确认弹窗（复用 net-dialog 提示样式，替代原生 confirm）
function openChainClearDialog() {
  openDialogLayer($('#chainClearDialogScrim'), { initial: $('#chainClearDialogCancel') });
}

function closeChainClearDialog() {
  closeDialogLayer($('#chainClearDialogScrim'));
}

/* ── 重置设置（设置 → 关于） ─────────────────────────────────────
   恢复 settings.json 到默认值并清除已导入的链式代理，是恢复操作。
   运行中的 mihomo 不受影响——弹窗会提示先停止免流。 */

function openResetDialog() {
  const hint = $('#resetStopHint');
  if (hint) hint.hidden = !state.proxyRunning;
  openDialogLayer($('#resetDialogScrim'), { initial: $('#resetDialogCancel') });
}

function closeResetDialog() {
  closeDialogLayer($('#resetDialogScrim'));
}

async function resetSettings() {
  try {
    await api('/settings/reset', { method: 'POST' });
    addLog('设置已重置为默认值');
    showToast('设置已重置');
    // settings.json 已变 + chain-proxy.yaml 已删：两端都要重新同步
    await refreshBackendState();
    await refreshChainStatus();
  } catch (e) {
    addLog(`重置设置失败: ${e.message}`, true);
    showToast('重置失败，请重试', 'error');
  }
}

/* ── WARP 注册失败弹窗（重试 = 纯重新注册） ─────────────────── */

function isWarpFailDialogOpen() {
  return Boolean($('#warpFailDialogScrim')?.classList.contains('open'));
}

// body 显示实际错误（自动注册的 DNS 失败、启动时凭据缺失等都汇到这里）；
// 重复打开只刷新内容（自动运行循环失败时不叠弹窗、不重复 toast）。
function openWarpFailDialog(message) {
  const body = $('#warpFailDialogBody');
  if (body) {
    const text = message || '注册接入凭据时出错，请检查网络后重试';
    body.textContent = text.length > 90 ? `${text.slice(0, 89)}…` : text;
  }
  // Auto-run can fail repeatedly; refresh the text instead of stacking layers
  // (stacking would also lose the original focus trigger).
  if (isWarpFailDialogOpen()) return;
  openDialogLayer($('#warpFailDialogScrim'), { initial: $('#warpFailDialogCancel') });
}

function closeWarpFailDialog() {
  closeDialogLayer($('#warpFailDialogScrim'));
}

// 重试 = 仅重新注册（用户已确认；不自动继续启动）。失败会再次进入
// toast+弹窗循环，直到成功或用户取消。
async function retryWarpRegistration() {
  closeWarpFailDialog();
  addLog('正在重试注册接入凭据…');
  await registerWarp(false);
}

async function applyDevMode(next) {
  const sw = $('#devModeSwitch');
  const previous = state.devMode;
  state.devMode = next;
  if (sw) sw.selected = next;
  const saved = await persistSettings();
  if (!saved) {
    state.devMode = previous;
    if (sw) sw.selected = previous;
    return;
  }
  updateSettingsUI();
  addLog(next ? '开发者模式已开启' : '开发者模式已关闭');
  notifyEffectiveNextStart(saved); // 运行中改动要重启免流才生效
}

// Stop 免流 first, then quit — a failed stop keeps the app open so the
// error stays visible instead of quitting over a broken state.
async function stopAndQuit() {
  closeQuitDialog();
  try {
    await stopProxyApi();
    setRunning(false);
    addLog('免流模式已停止');
  } catch (e) {
    addLog(`停止免流失败: ${e.message}`, true);
    return;
  }
  await tauriInvoke('app_quit');
}

function quitDirectly() {
  closeQuitDialog();
  tauriInvoke('app_quit').then(() => {
    if (!Host.isAvailable()) {
      addLog('浏览器预览环境无法退出应用', true);
    }
  });
}

// Called by main.rs (webview.eval) when tray 退出 is clicked — works with
// the window hidden. 免流 running → un-hide and ask: mihomo is an
// independent TUN process that keeps接管流量 after the app exits.
async function handleTrayQuit() {
  if (state.proxyRunning) {
    await tauriInvoke('window_show');
    openQuitDialog();
    return;
  }
  quitDirectly();
}
window.handleTrayQuit = handleTrayQuit;

// B1：Rust 在 SetIsVisible(false/true) 同步下发窗口活跃态（静默启动/
// 托盘隐藏/恢复）。最小化不再暂停：流量收集与图表绘制实时继续，只有窗口
// 隐藏（仅保留托盘）才暂停。暂停只跳过"发请求的入口"：累计计数器语义保证
// 恢复后一次补差仍精确入账（traffic.js elapsed 归一化）；暂停前先把流量统计
// 落盘。连接器/启动决策未落定时由 PollGate.shouldPollStatus 保持状态轮询，
// 防止静默启动 + 自动运行永远等不到首次 /status 成功。
window.__freev6SetActive = function (active) {
  activeStateGen += 1;
  const next = active !== false;
  if (state.pageActive === next) return;
  state.pageActive = next;
  if (!next) {
    flushTrafficStats(true);
    return;
  }
  lastTrafficPollAt = 0;
  if (pollStatusSingle) pollStatusSingle();
  pollTraffic(true);
  refreshMemorySingle();
  if (state.activeView === 'proxies') {
    fetchProxies();
    maybeRunPendingAutoDelay();
  }
};

/* ── First-run guide (欢迎引导) ─────────────────────────────── */

const GUIDE_DONE_KEY = 'freev6-guide-done';
const GUIDE_PAGE_COUNT = 2;
// 标题显示在 hero 里，随页切换
const GUIDE_TITLES = ['欢迎使用 FreeV6', '使用说明与反馈'];
let guidePage = 0;

// 老版本（引导功能上线前）每次启动都会写 freev6-theme / freev6-skip-version 等键。
// 本常量在 app.js 解析时求值，早于 init() → loadSavedTheme() 的写入，因此：
//   有旧痕迹 ⇒ 覆盖安装的老用户 ⇒ 不再显示引导（并补写 GUIDE_DONE_KEY）；
//   无痕迹  ⇒ 全新安装 ⇒ 显示引导。升级安装不会重弹。
const HAD_PRIOR_STORAGE = (() => {
  try {
    return ['freev6-theme', 'freev6-skip-version', 'freev6-dynamic-color', 'freev6-pure-black']
      .some((key) => localStorage.getItem(key) !== null);
  } catch (_) { return false; }
})();

function renderGuide() {
  // 横向轨道：每页占轨道 50%，位移 -50% 即前进一页
  const track = $('#guideTrack');
  if (track) track.style.transform = `translateX(-${guidePage * 50}%)`;
  const title = $('#guideHeroTitle');
  if (title) title.textContent = GUIDE_TITLES[guidePage] || GUIDE_TITLES[0];
  $$('#guideDots .guide-dot').forEach((d, i) => d.classList.toggle('active', i === guidePage));
  // 最后一页：翻页按钮变成「开始使用」
  const next = $('#guideNext');
  if (next) next.textContent = guidePage >= GUIDE_PAGE_COUNT - 1 ? '开始使用' : '继续';
}

function openGuide() {
  guidePage = 0;
  renderGuide();
  // The guide is a blocking consent screen: no Escape, no backdrop dismissal,
  // but it must still trap focus and start on its own primary action.
  openDialogLayer($('#guideScrim'), { dismissible: false, initial: $('#guideNext') });
}

function closeGuide() {
  closeDialogLayer($('#guideScrim'));
}

/* ── Log drawer ──────────────────────────────────────────────── */

function openLogsDrawer() {
  const drawer = $('#logDrawer');
  if (!drawer) return;
  drawer.removeAttribute('inert');
  drawer.classList.add('open');
  $('#scrim')?.classList.add('open');
  $('#closeLogs')?.focus();
}

function closeLogsDrawer() {
  const drawer = $('#logDrawer');
  if (!drawer?.classList.contains('open')) return;
  drawer.classList.remove('open');
  drawer.setAttribute('inert', '');
  $('#scrim')?.classList.remove('open');
  $('#logsButton')?.focus();
}

// Settings rows were plain divs with a click handler, so the whole settings
// page was unreachable by keyboard. Give them button semantics without
// changing the visual markup.
function makeButtonLike(el) {
  if (!el || el.dataset.keyboardReady === '1') return;
  el.dataset.keyboardReady = '1';
  if (!el.hasAttribute('role')) el.setAttribute('role', 'button');
  if (!el.hasAttribute('tabindex')) el.setAttribute('tabindex', '0');
  const label = el.querySelector('.setting-label')?.textContent?.trim();
  if (label && !el.getAttribute('aria-label')) el.setAttribute('aria-label', label);
  el.addEventListener('keydown', (e) => {
    if (e.key === 'Enter' || e.key === ' ') {
      e.preventDefault();
      el.click();
    }
  });
}

// 翻页；到最后一页再点 → 记录已读并关闭（条款只能通过按钮同意）
function advanceGuide() {
  if (guidePage < GUIDE_PAGE_COUNT - 1) {
    guidePage += 1;
    renderGuide();
    return;
  }
  try { localStorage.setItem(GUIDE_DONE_KEY, '1'); } catch (_) { /* ignore */ }
  closeGuide();
}

function guideSeen() {
  try {
    if (localStorage.getItem(GUIDE_DONE_KEY) === '1') return true;
    // 升级安装（老用户）：直接补写标记，之后统一走 GUIDE_DONE_KEY
    if (HAD_PRIOR_STORAGE) {
      localStorage.setItem(GUIDE_DONE_KEY, '1');
      return true;
    }
  } catch (_) { /* ignore */ }
  return false;
}

// URL 带 ?guide 或 #guide 时强制重看，便于预览/演示
function guideForced() {
  return new URLSearchParams(location.search).has('guide') || location.hash === '#guide';
}

/* ── Update (GitHub release check + in-app install) ──────────── */

// UpdateDecision 是 lib/update-decision.js（阶段二拆出的纯决策核心）。
const UpdateDecision = globalThis.FreeV6UpdateDecision;

const UPDATE_OWNER_REPO = 'evansrrr/free-v6';
const SKIP_VERSION_KEY = 'freev6-skip-version';

// Version source: the 关于 row (kept in sync with tauri.conf.json / Cargo.toml
// by the release workflow's tag-version guard). The prerelease suffix matters:
// beta.1 and beta.2 share the numeric part, so dropping "-beta.N" would make
// the updater treat them as the same build and never offer the newer one.
function currentAppVersion() {
  const m = /v(\d+\.\d+\.\d+(?:-[0-9A-Za-z.]+)?)/.exec($('#versionValue')?.textContent || '');
  return m ? m[1] : '';
}

// Version ordering lives in lib/version.js (UMD, covered by node:test).
const VersionLib = window.FreeV6Version;

function splitVersion(value) { return VersionLib.splitVersion(value); }

// beta.1 < beta.2 < 0.5.6
function cmpVersion(a, b) { return VersionLib.cmpVersion(a, b); }

function renderUpdateBadge() {
  const badge = $('#updateBadge');
  if (!badge) return;
  if (state.updateInfo) {
    badge.textContent = `有新版本 v${state.updateInfo.version}`;
    badge.hidden = false;
    $('#versionItem')?.classList.add('clickable');
  } else {
    badge.hidden = true;
    $('#versionItem')?.classList.remove('clickable');
  }
}

// 当前构建是不是测试版：版本串里带 -beta/-alpha 即视为测试通道。
function isPreviewBuild() {
  return /-(beta|alpha)/i.test(currentAppVersion());
}

// 版本信息来自 release 里的 version.json，由 helper 代理获取——完全绕开
// api.github.com（共享配额会间歇403，镜像也不给代理），且 helper 侧无 CORS。
//
// 通道规则：正式版只看 stable（releases/latest 本来就不含预发布，这里再过滤
// 一次是防御）；测试版额外拿一路 beta-channel，两路都参与比较，谁新用谁。
// 所有失败静默：离线、私有仓库(404)、代理/直连都不可用都不阻塞启动。
async function checkForUpdate(autoOpen = true) {
  try {
    const preview = isPreviewBuild();
    const res = await api(`/update/latest${preview ? '?channel=beta' : ''}`);
    if (!res?.update) {
      state.updateInfo = null;
      renderUpdateBadge();
      return null;
    }
    // 决策核心在 lib/update-decision.js（纯函数，node:test 覆盖）：通道
    // 候选筛选、semver 比较、哈希形状校验与 Release 页链接都在那里。
    const info = UpdateDecision.decide({ payload: res, currentVersion: currentAppVersion(), preview, ownerRepo: UPDATE_OWNER_REPO });
    if (!info) {
      state.updateInfo = null;
      renderUpdateBadge();
      return null;
    }
    state.updateInfo = info;
    renderUpdateBadge();
    if (autoOpen && localStorage.getItem(SKIP_VERSION_KEY) !== info.version) openUpdateDialog();
    return state.updateInfo;
  } catch (err) {
    // 手动检查（autoOpen=false）要把失败说清楚，不能误报“已是最新”。
    if (autoOpen === false) throw err instanceof Error ? err : new Error('检查更新失败');
    return null;
  }
}

function updateBusy() {
  return ['downloading', 'stopping', 'applying'].includes(state.updatePhase);
}

function openUpdateDialog() {
  const info = state.updateInfo;
  if (!info || updateBusy()) return;
  $('#updateTitle').textContent = `发现新版本 v${info.version}`;
  $('#updateCurrent').textContent = `当前版本 v${currentAppVersion() || '-'} → v${info.version}`;
  const section = (info.notes.split(/\n---\n/)[0] || '')
    .replace(/^##\s*\[[^\]]+\][^\n]*\n?/, '')
    .trim();
  $('#updateNotes').textContent = section || '打开 Release 页面查看更新内容。';
  $('#updateStopHint').hidden = !state.proxyRunning;
  setUpdatePhase('ready');
  openDialogLayer($('#updateDialogScrim'), {
    initial: $('#updateNow'),
    canClose: () => !updateBusy(),
  });
}

function closeUpdateDialog() {
  if (updateBusy()) return; // 下载/安装进行中不允许关闭
  state.updatePhase = null;
  closeDialogLayer($('#updateDialogScrim'));
}

function setUpdatePhase(phase) {
  state.updatePhase = phase === 'ready' ? null : phase;
  $('#updateActions').hidden = phase !== 'ready';
  $('#updateErrorActions').hidden = phase !== 'error';
  $('#updateProgress').hidden = phase !== 'downloading';
  $('#updateStatus').hidden = phase === 'ready';
}

function setUpdateStatus(text) {
  const el = $('#updateStatus');
  if (el) el.textContent = text;
}

function updateFailed(msg) {
  setUpdatePhase('error');
  setUpdateStatus(msg);
  addLog(`更新失败: ${msg}`, true);
}

// Poll the helper's download progress while the request runs in background.
async function pollUpdateProgress() {
  for (let i = 0; i < 2000; i++) { // up to ~10 min
    await new Promise((r) => setTimeout(r, 300));
    let p;
    try {
      p = await api('/update/progress');
    } catch (_) {
      continue;
    }
    if (p.state === 'downloading') {
      const done = p.done || 0;
      const total = p.total > 0 ? p.total : 0;
      if (total > 0) {
        const pct = Math.min(100, Math.floor((done * 100) / total));
        const spin = $('#updateSpinner');
        if (spin) spin.value = pct;
        $('#updatePercentText').textContent = `${pct}%`;
      } else {
        $('#updatePercentText').textContent = `${(done / 1048576).toFixed(1)} MB`;
      }
      continue;
    }
    if (p.state === 'done' && p.path) return p;
    state.updateError = p.state === 'error' ? (p.error || '下载失败') : '下载状态异常';
    return null;
  }
  state.updateError = '下载超时';
  return null;
}

// 立即更新：下载 → (自动)停止免流 → 干净退出并交给静默安装器。
async function startUpdate() {
  const info = state.updateInfo;
  if (!info || updateBusy()) return;
  if (!state.helperOnline) {
    updateFailed('helper 未连接，无法更新');
    return;
  }
  // 校验值和签名是"这个安装包就是官方发布的那份"的唯一凭据：缺了就不下载。
  // helper 侧同样会拒绝（PUT /update/download 同步 400），这里先拦住，避免
  // 用户先看到进度条、再看到红字。
  if (!info.sha) {
    updateFailed('更新清单缺少 sha256 校验值，已停止下载。请稍后重新检查更新。');
    return;
  }
  setUpdatePhase('downloading');
  setUpdateStatus('正在下载安装包…');
  let prog;
  try {
    const ack = await api('/update/download', {
      method: 'PUT',
      // 发原始的 github.com URL：helper 会把它展开成「5 个镜像 + 直连」并做
      // 停滞换线。前端若先拼 gh-proxy 前缀，host 不再是 github.com，helper
      // 只走单条线路——那家镜像一挂就退化成 3 分钟硬超时。
      body: JSON.stringify({ url: info.url, sha256: info.sha }),
    });
    if (!ack?.ok) throw new Error(ack?.error || '下载任务创建失败');
    prog = await pollUpdateProgress();
  } catch (e) {
    updateFailed(`下载失败: ${e.message}`);
    return;
  }
  if (!prog) {
    updateFailed(state.updateError || '下载失败');
    return;
  }
  if (state.proxyRunning) {
    setUpdatePhase('stopping');
    setUpdateStatus('正在停止免流…');
    try {
      await stopProxyApi();
      setRunning(false);
    } catch (e) {
      updateFailed(`停止免流失败: ${e.message}，更新已中止`);
      return;
    }
  }
  setUpdatePhase('applying');
  setUpdateStatus('正在安装新版本并重启…');
  let applied;
  try {
    applied = await tauriInvoke('update_apply');
  } catch (e) {
    updateFailed(`启动安装器失败: ${e.message}`);
    return;
  }
  if (applied !== 'ok') {
    updateFailed('浏览器预览环境无法安装更新');
    return;
  }
  addLog(`更新到 v${info.version}：安装器已启动，应用即将退出并重启`);
}

/* ── Mode Selector ────────────────────────────────────────────── */

function setMode(mode, persist = true, silent = false) {
  if (mode === state.mode && silent) return;
  const changed = mode !== state.mode;
  state.mode = mode;
  // Sync settings page segmented chips (md-filter-chip)
  $$('#settingsModeGroup .setting-seg').forEach(seg => {
    seg.selected = seg.dataset.mode === mode;
  });
  if (!silent) addLog(`切换为${MODE_LABELS[mode] || mode}模式`);
  // 运行中切换模式要重启免流才生效 → 保存成功后轻提醒
  if (persist) persistSettings().then(saved => { if (changed) notifyEffectiveNextStart(saved); });
}

// 设置写入代数。PUT /settings 发出时 +1、落定（成功/失败）时再 +1；任何
// 在写入开始前发出、写入落定前返回的 /status 响应都会对不上代数，其
// settings 字段整块丢弃。helper 繁忙或被安全软件拖慢时 /status 可能晚于
// 保存落定才返回，携带的还是写入前的旧值——若照单全收，刚拨好的开关会被
// 旧值拨回去，表现就是「自动运行免流按钮不显示状态切换」。
let settingsWriteGen = 0;
// 写入未落定（已 gen++ 但 PUT 还没成功/失败返回）时，任何 /status 快照都
// 不回灌设置字段：慢响应携带的可能是写入开始前的旧值，照单全收会把刚拨好
// 的开关拨回去。
let settingsWritePending = 0;
// USB 共享两个字段的"最后确认值"（= 最近一次成功 PUT 时发送的值，或最近
// 一次轮询从服务器确认的值）。保存失败回滚必须回到确认值，而不是 optimistic
// 期间被中间编辑覆盖的 state 快照。
let usbShareConfirmed = null;
let adbPathConfirmed = null;

function persistSettings() {
  // 失败统一走这里：日志 + 红叉 toast + 隔一个宏任务才返回 false。
  // helper 离线时的失败发生在微任务里，若同步返回调用方会立刻拨回开关，
  // 浏览器一帧都没画过——用户看不到任何「状态切换」，像按钮没反应。
  // 让出一个宏任务，乐观状态至少成像一帧再落回，配合 toast 说清原因。
  const fail = (message) => {
    addLog(message, true);
    showToast(message, 'error');
    return new Promise((resolve) => setTimeout(() => resolve(false), 0));
  };
  if (!state.helperOnline) return fail('helper 未连接，设置未保存');
  settingsWriteGen += 1;
  settingsWritePending += 1;
  // PUT 发送的是整份 state，成功后服务器上的 USB 两个字段就等于此刻快照。
  const snapshotUsbShare = state.usbShare;
  const snapshotAdbPath = state.adbPath;
  return api('/settings', { method: 'PUT', body: JSON.stringify({ mode: state.mode, campusCidrs: state.cidrs, devMode: state.devMode, autoStart: state.autoStart, silentStart: state.silentStart, autoRunProxy: state.autoRunProxy, hotkeyEnabled: state.hotkeyEnabled, hotspotShare: state.hotspotShare, usbShare: state.usbShare, adbPath: state.adbPath, chainEnabled: state.chain.enabled, cloudEnabled: state.cloud.enabled }) })
    .then(() => {
      settingsWriteGen += 1;
      usbShareConfirmed = snapshotUsbShare;
      adbPathConfirmed = snapshotAdbPath;
      addLog('设置已保存');
      return true;
    })
    .catch((e) => { settingsWriteGen += 1; return fail(`保存设置失败: ${e.message}`); })
    .finally(() => { settingsWritePending -= 1; });
}

/* ── Settings save feedback (toast) ─────────────────────────── */

let toastTimer = null;

function showToast(message, type = 'success') {
  const el = $('#toast');
  const text = $('#toastText');
  const icon = el?.querySelector('.toast-icon');
  if (!el || !text) return;
  text.textContent = message;
  // 失败提示用红叉（Material Symbols 的 close 字形）、提醒用黄色感叹号，
  // 成功保持绿勾；md-icon 的字形来自 light DOM 文本，textContent 直接换字形即可。
  if (icon) icon.textContent = type === 'error' ? 'close' : type === 'warning' ? 'warning' : 'check_circle';
  el.classList.toggle('toast-error', type === 'error');
  el.classList.toggle('toast-warning', type === 'warning');
  el.classList.add('show');
  clearTimeout(toastTimer);
  toastTimer = setTimeout(() => el.classList.remove('show'), 3000);
}

// Uncaught errors used to disappear into the WebView console, which nobody can
// open in a release build. Surface them in the in-app log, rate-limited so a
// render loop cannot turn the drawer into a storm.
let lastErrorReport = { key: '', at: 0 };
function reportUiError(label, detail) {
  const msg = String(detail || '未知错误').split('\n')[0].slice(0, 200);
  const key = `${label}|${msg}`;
  const now = Date.now();
  if (key === lastErrorReport.key && now - lastErrorReport.at < 5000) return;
  lastErrorReport = { key, at: now };
  try {
    addLog(`${label}: ${msg}`, true);
    showToast('界面出现异常，详情见日志', 'error');
  } catch (_) { /* never let the reporter throw */ }
}

function installErrorReporting() {
  window.addEventListener('error', (e) => reportUiError('界面错误', e?.message || e?.error?.message));
  window.addEventListener('unhandledrejection', (e) => reportUiError('未处理异步错误', e?.reason?.message || String(e?.reason)));
}

// 免流运行中，模式 / 绕过白名单 / 开发者模式的改动要重启免流才生效；
// 保存成功后弹轻提醒。未在运行时这些设置本就即时生效，不打扰。
function notifyEffectiveNextStart(saved) {
  if (saved && state.proxyRunning) showToast('已保存，将在下次启动免流时生效');
}

/* ── Traffic Chart (Canvas) ───────────────────────────────────── */

let chartCtx = null;
let chartW = 0, chartH = 0;

function initChart() {
  const canvas = $('#trafficCanvas');
  if (!canvas) return;
  chartCtx = canvas.getContext('2d');
  resizeChart();
  window.addEventListener('resize', resizeChart);
}

function resizeChart() {
  const canvas = $('#trafficCanvas');
  if (!canvas) return;
  const rect = canvas.parentElement.getBoundingClientRect();
  const dpr = window.devicePixelRatio || 1;
  chartW = rect.width;
  chartH = rect.height;
  canvas.width = chartW * dpr;
  canvas.height = chartH * dpr;
  canvas.style.width = chartW + 'px';
  canvas.style.height = chartH + 'px';
  chartCtx.setTransform(dpr, 0, 0, dpr, 0, 0);
  drawChart();
}

function drawChart() {
  if (!chartCtx) return;
  // Off-screen (another view active): skip the per-second redraw entirely. The
  // next tick after returning to the dashboard repaints with fresh data.
  if (!chartCtx.canvas.offsetParent) return;
  const ctx = chartCtx;
  const data = state.trafficHistory;
  const len = data.length;

  ctx.clearRect(0, 0, chartW, chartH);

  if (len < 2) {
    // Empty state
    ctx.fillStyle = 'rgba(160,196,255,.08)';
    ctx.fillRect(0, 0, chartW, chartH);
    ctx.fillStyle = getComputedStyle(document.documentElement).getPropertyValue('--md-outline').trim() || '#8e9099';
    ctx.font = '12px "DM Sans", sans-serif';
    ctx.textAlign = 'center';
    ctx.fillText('等待流量数据', chartW / 2, chartH / 2 + 4);
    return;
  }

  // Find max for scaling
  let maxVal = 1024; // minimum 1KB/s scale
  for (const d of data) {
    if (d.up > maxVal) maxVal = d.up;
    if (d.down > maxVal) maxVal = d.down;
  }
  maxVal *= 1.2; // headroom

  const stepX = chartW / (TRAFFIC_POINTS - 1);
  const getStyle = (name) => getComputedStyle(document.documentElement).getPropertyValue(name).trim();

  const upColor = getStyle('--series-up') || getStyle('--md-secondary') || '#bac8db';
  const downColor = getStyle('--series-down') || getStyle('--md-primary') || '#a0c4ff';

  // Convert to RGB for alpha
  function toRGBA(hex, a) {
    hex = hex.replace('#', '');
    if (hex.length === 3) hex = hex[0]+hex[0]+hex[1]+hex[1]+hex[2]+hex[2];
    const r = parseInt(hex.slice(0,2),16), g = parseInt(hex.slice(2,4),16), b = parseInt(hex.slice(4,6),16);
    return `rgba(${r},${g},${b},${a})`;
  }

  const upVals = data.map(d => d.up);
  const downVals = data.map(d => d.down);

  // Draw upload line (dashed: the two series must differ by more than colour)
  ctx.beginPath();
  for (let i = 0; i < upVals.length; i++) {
    const x = (TRAFFIC_POINTS - upVals.length + i) * stepX;
    const y = chartH - (upVals[i] / maxVal) * (chartH - 8) - 2;
    if (i === 0) ctx.moveTo(x, y); else ctx.lineTo(x, y);
  }
  ctx.strokeStyle = toRGBA(upColor, 0.75); // 降透明度：虚线是次要序列，不该比实线抢眼
  ctx.lineWidth = 1.5;
  ctx.lineJoin = 'round';
  ctx.setLineDash([4, 3]);
  ctx.stroke();
  ctx.setLineDash([]);
  // Fill
  ctx.lineTo((TRAFFIC_POINTS - 1) * stepX, chartH);
  ctx.lineTo((TRAFFIC_POINTS - upVals.length) * stepX, chartH);
  ctx.closePath();
  ctx.fillStyle = toRGBA(upColor, 0.08);
  ctx.fill();

  // Draw download line
  ctx.beginPath();
  for (let i = 0; i < downVals.length; i++) {
    const x = (TRAFFIC_POINTS - downVals.length + i) * stepX;
    const y = chartH - (downVals[i] / maxVal) * (chartH - 8) - 2;
    if (i === 0) ctx.moveTo(x, y); else ctx.lineTo(x, y);
  }
  ctx.strokeStyle = downColor;
  ctx.lineWidth = 2;
  ctx.lineJoin = 'round';
  ctx.stroke();
  // Fill
  ctx.lineTo((TRAFFIC_POINTS - 1) * stepX, chartH);
  ctx.lineTo((TRAFFIC_POINTS - downVals.length) * stepX, chartH);
  ctx.closePath();
  ctx.fillStyle = toRGBA(downColor, 0.06);
  ctx.fill();

  const canvas = $('#trafficCanvas');
  if (canvas) {
    canvas.setAttribute('aria-label',
      `最近 60 秒流量曲线：上传 ${formatSpeed(upVals[upVals.length - 1] || 0)}，下载 ${formatSpeed(downVals[downVals.length - 1] || 0)}`);
  }
}

/* ── Stats Ring Chart ─────────────────────────────────────────── */

function updateStatsRing() {
  const circumference = 2 * Math.PI * 13.5; // ≈ 84.8
  // 下载量常比上传量大 2–3 个数量级，线性占比会把上传压成看不见的一小段。
  // 改用对数权重 log10(1+x) 归一化：比例保留「谁多谁少」，但不再被字节数碾压。
  const uploadWeight = Math.log10(1 + state.totalUpload);
  const downloadWeight = Math.log10(1 + state.totalDownload);
  const weightSum = uploadWeight + downloadWeight;
  const uploadLen = weightSum > 0 ? (uploadWeight / weightSum) * circumference : 0;
  const downloadLen = weightSum > 0 ? (downloadWeight / weightSum) * circumference : 0;

  const uploadRing = $('#ringUpload');
  const downloadRing = $('#ringDownload');

  if (uploadRing) {
    uploadRing.setAttribute('stroke-dasharray', `${uploadLen} ${circumference - uploadLen}`);
    uploadRing.setAttribute('transform', `rotate(-90 18 18)`);
  }
  if (downloadRing) {
    // Download starts where upload ends
    const offset = -uploadLen;
    downloadRing.setAttribute('stroke-dasharray', `${downloadLen} ${circumference - downloadLen}`);
    downloadRing.setAttribute('transform', `rotate(${-90 + (uploadLen / circumference) * 360} 18 18)`);
  }

  $('#totalUp').textContent = formatBytes(state.totalUpload);
  $('#totalDown').textContent = formatBytes(state.totalDownload);
}

/* ── Persistent Traffic Stats + detail hint card ─────────────── */
// 本月/累计流量与上面的会话累计同源（pollTraffic 的 delta），存 localStorage
// 跨会话保留；只在本地计算与展示，不上传（见 docs/privacy.md）。

const TRAFFIC_STATS_KEY = 'freev6-traffic-stats';
const TRAFFIC_FLUSH_MS = 3000; // 每秒都有增量：合并写入，避免高频落盘

const trafficStats = { total: { up: 0, down: 0 }, months: {}, dirty: false, lastFlush: 0 };

function monthKey(d = new Date()) {
  return `${d.getFullYear()}-${String(d.getMonth() + 1).padStart(2, '0')}`;
}

function loadTrafficStats() {
  try {
    const raw = localStorage.getItem(TRAFFIC_STATS_KEY);
    if (!raw) return;
    const data = JSON.parse(raw);
    const num = v => (typeof v === 'number' && isFinite(v) && v > 0 ? v : 0);
    if (data?.total) trafficStats.total = { up: num(data.total.up), down: num(data.total.down) };
    if (data?.months && typeof data.months === 'object') {
      const months = {};
      for (const [key, val] of Object.entries(data.months)) {
        if (/^\d{4}-(0[1-9]|1[0-2])$/.test(key) && val) months[key] = { up: num(val.up), down: num(val.down) };
      }
      trafficStats.months = months;
    }
  } catch (_) { /* 数据损坏 → 从零重新累计 */ }
}

function addTrafficStats(up, down) {
  if (up <= 0 && down <= 0) return;
  trafficStats.total.up += up;
  trafficStats.total.down += down;
  const key = monthKey();
  const month = trafficStats.months[key] || (trafficStats.months[key] = { up: 0, down: 0 });
  month.up += up;
  month.down += down;
  trafficStats.dirty = true;
}

function flushTrafficStats(force = false) {
  if (!trafficStats.dirty) return;
  const now = Date.now();
  if (!force && now - trafficStats.lastFlush < TRAFFIC_FLUSH_MS) return;
  try {
    localStorage.setItem(TRAFFIC_STATS_KEY, JSON.stringify({ total: trafficStats.total, months: trafficStats.months }));
    trafficStats.dirty = false;
    trafficStats.lastFlush = now;
  } catch (_) { /* 存储不可用：内存继续累计，下次再试 */ }
}

function renderTrafficHint() {
  const hint = $('#trafficHint');
  if (!hint || hint.hidden) return;
  const key = monthKey();
  const month = trafficStats.months[key] || { up: 0, down: 0 };
  $('#hintMonthKey').textContent = `${key.slice(0, 4)}年${parseInt(key.slice(5), 10)}月`;
  $('#hintMonthUp').textContent = formatBytes(month.up);
  $('#hintMonthDown').textContent = formatBytes(month.down);
  $('#hintMonthSum').textContent = formatBytes(month.up + month.down);
  $('#hintTotalUp').textContent = formatBytes(trafficStats.total.up);
  $('#hintTotalDown').textContent = formatBytes(trafficStats.total.down);
  $('#hintTotalSum').textContent = formatBytes(trafficStats.total.up + trafficStats.total.down);
}

// 卡片下方空间不足（窗口较矮）时翻转到卡片上方；打开时与窗口 resize 时都会跑。
// 流量统计与公告两张卡共用这一套翻转逻辑。
function positionPopover(panel, card) {
  if (!panel || panel.hidden || !card) return;
  panel.classList.remove('above');
  if (card.getBoundingClientRect().bottom + panel.offsetHeight + 10 > window.innerHeight) {
    panel.classList.add('above');
  }
}

function positionTrafficHint() {
  positionPopover($('#trafficHint'), $('#statsCard'));
}

function openTrafficHint() {
  const hint = $('#trafficHint');
  const card = $('#statsCard');
  if (!hint || !card) return;
  hint.hidden = false;
  positionTrafficHint();
  card.classList.add('open');
  card.setAttribute('aria-expanded', 'true');
  renderTrafficHint();
}

function closeTrafficHint() {
  const hint = $('#trafficHint');
  if (!hint || hint.hidden) return;
  hint.hidden = true;
  const card = $('#statsCard');
  card?.classList.remove('open');
  card?.setAttribute('aria-expanded', 'false');
}

function toggleTrafficHint() {
  const hint = $('#trafficHint');
  if (!hint) return;
  if (hint.hidden) openTrafficHint(); else closeTrafficHint();
}

/* ── Notice（公告板） ─────────────────────────────────────────────
   内容来自仓库根 notice.json，由 helper 代取（GET /api/v1/notice），
   每次启动查一次（顶栏刷新也会重查）。任何失败都退化成「暂无公告」或
   上次的本机缓存，绝不弹窗、不阻塞启动。 */

const NOTICE_READ_KEY = 'freev6-notice-read';
const NOTICE_READ_MAX = 50; // 只留最近 50 个 id，localStorage 不无限长

function noticeReadIDs() {
  try {
    const raw = JSON.parse(localStorage.getItem(NOTICE_READ_KEY) || '[]');
    return Array.isArray(raw) ? raw.filter((id) => typeof id === 'string') : [];
  } catch (_) {
    return [];
  }
}

function markNoticesRead(items) {
  try {
    const seen = new Set(noticeReadIDs());
    for (const item of items) seen.add(item.id);
    localStorage.setItem(NOTICE_READ_KEY, JSON.stringify([...seen].slice(-NOTICE_READ_MAX)));
  } catch (_) { /* 存储不可用：本次不记已读，下次启动仍会提示 */ }
}

function noticeUnreadCount() {
  const seen = new Set(noticeReadIDs());
  return state.notices.filter((item) => !seen.has(item.id)).length;
}

// 公告时间统一显示为「MM-DD HH:mm」（本地时区）
function noticeTimeText(iso) {
  const date = new Date(iso);
  if (Number.isNaN(date.getTime())) return '';
  const pad = (n) => String(n).padStart(2, '0');
  return `${pad(date.getMonth() + 1)}-${pad(date.getDate())} ${pad(date.getHours())}:${pad(date.getMinutes())}`;
}

async function checkNotice() {
  if (state.noticeChecking) return;
  // helper 还没连上就不查，也不记失败：等 ensureNoticeChecked 在连上后补跑。
  // 否则启动瞬间 helper 尚未就绪，会把「暂无公告」误报成「连接不上 helper」。
  if (!state.helperOnline) {
    state.noticeChecked = false;
    return;
  }
  state.noticeChecking = true;
  try {
    const res = await api('/notice');
    const list = Array.isArray(res?.notices) ? res.notices : [];
    state.notices = list.filter((item) => item && typeof item.id === 'string' && typeof item.title === 'string');
    state.noticeStale = !!res?.stale;
    if (res?.stale && res?.error) addLog(`公告为离线缓存：${res.error}`, true);
    state.noticeChecked = true; // 拿到 200 就算检查完成；空公告（含 404）≠失败
    // 公告同时承担备用配置的总开关（notice.json 的 cloudProfile）。helper 在
    // 这次拉取后已把开关写进本机缓存，这里重读一次，UI 才能立刻反映锁定状态。
    refreshCloudStatus();
  } catch (_) {
    // 请求失败（helper 中途重启等偶发）：保留已显示内容，留待下次补查
    state.noticeChecked = false;
  } finally {
    state.noticeChecking = false;
  }
  state.noticeActive = 0;
  renderNoticeCard();
  if ($('#noticeHint') && !$('#noticeHint').hidden) {
    renderNoticeHint();
    positionNoticeHint();
  }
}

// helper 首次连上后补查一次；本会话成功过就不再重复。
function ensureNoticeChecked() {
  if (!state.noticeChecked) checkNotice();
}

function renderNoticeCard() {
  const card = $('#noticeCard');
  if (!card) return;
  const latest = state.notices[0];
  const titleEl = $('#noticePreviewTitle');
  const timeEl = $('#noticePreviewTime');

  if (latest) {
    titleEl.textContent = latest.title;
    titleEl.classList.remove('empty');
    const when = noticeTimeText(latest.published);
    timeEl.textContent = state.noticeStale ? `${when} · 离线缓存` : when;
    card.dataset.level = latest.level || 'info';
    card.setAttribute('aria-label', `公告：${latest.title}，点击查看详情`);
  } else {
    titleEl.textContent = '暂无公告';
    titleEl.classList.add('empty');
    timeEl.textContent = '';
    card.dataset.level = 'info';
    card.setAttribute('aria-label', '公告，暂无内容');
  }

  const dot = $('#noticeDot');
  if (dot) dot.hidden = noticeUnreadCount() === 0;
}

function renderNoticeHint() {
  const hint = $('#noticeHint');
  if (!hint) return;
  const titleEl = $('#noticeHintTitle');
  const timeEl = $('#noticeHintTime');
  const bodyEl = $('#noticeHintBody');
  const linkEl = $('#noticeHintLink');
  const historyEl = $('#noticeHintHistory');
  const items = state.notices;

  if (!items.length) {
    titleEl.textContent = '暂无公告';
    timeEl.textContent = '';
    bodyEl.textContent = '维护通知、节点变更和版本提醒都会出现在这里。';
    linkEl.hidden = true;
    historyEl.hidden = true;
    return;
  }

  const index = Math.min(Math.max(state.noticeActive, 0), items.length - 1);
  state.noticeActive = index;
  const item = items[index];

  titleEl.textContent = item.title;
  timeEl.textContent = '';
  const when = document.createElement('span');
  when.textContent = noticeTimeText(item.published);
  timeEl.append(when);
  if (state.noticeStale) {
    const chip = document.createElement('span');
    chip.className = 'notice-stale-chip';
    chip.textContent = '离线缓存';
    timeEl.append(chip);
  }

  bodyEl.textContent = item.body || '（这条公告没有正文）';

  if (item.link) {
    linkEl.hidden = false;
    linkEl.textContent = item.linkText || '查看详情';
    linkEl.dataset.url = item.link;
  } else {
    linkEl.hidden = true;
    delete linkEl.dataset.url;
  }

  // 其余公告在面板底部列出，点一条即可切换（新的在前）
  const others = items.map((entry, i) => ({ entry, i })).filter(({ i }) => i !== index);
  historyEl.hidden = others.length === 0;
  historyEl.innerHTML = others.map(({ entry, i }) => `
    <button class="notice-history-item" data-notice-index="${i}" title="${escapeHTML(entry.title)}">
      <span class="notice-history-title">${escapeHTML(entry.title)}</span>
      <span class="notice-history-date">${escapeHTML(noticeTimeText(entry.published))}</span>
    </button>`).join('');
}

// 事件路径里是否包含某个元素。切换历史公告会在冒泡途中重建面板 DOM，
// 此时事件 target 已被摘除，closest() 会一路返回 null —— 必须用
// composedPath（派发时就缓存好的完整路径）判断「点的是卡内还是卡外」。
function eventPathHas(event, element) {
  if (!element) return false;
  const path = typeof event.composedPath === 'function' ? event.composedPath() : [];
  return path.includes(element);
}

function positionNoticeHint() {
  positionPopover($('#noticeHint'), $('#noticeCard'));
}

function openNoticeHint() {
  const hint = $('#noticeHint');
  const card = $('#noticeCard');
  if (!hint || !card) return;
  hint.hidden = false;
  renderNoticeHint();
  positionNoticeHint();
  card.classList.add('open');
  card.setAttribute('aria-expanded', 'true');
  // 展开即视为已读：先落盘再重渲染卡片，未读圆点随之消失
  markNoticesRead(state.notices);
  renderNoticeCard();
}

function closeNoticeHint() {
  const hint = $('#noticeHint');
  if (!hint || hint.hidden) return;
  hint.hidden = true;
  const card = $('#noticeCard');
  card?.classList.remove('open');
  card?.setAttribute('aria-expanded', 'false');
}

function toggleNoticeHint() {
  const hint = $('#noticeHint');
  if (!hint) return;
  if (hint.hidden) openNoticeHint(); else closeNoticeHint();
}

/* ── mihomo core download (设置页核心行 + 启动拦截弹窗共用) ─── */

// 把 GET /runtime 的结果落到前端状态。三处调用点（启动前检查、状态轮询、
// 重连）共用，避免各写一份字段映射。
function applyRuntimeInfo(runtime) {
  if (!runtime) return;
  state.runtimePresent = Boolean(runtime.present);
  state.runtimeChecked = true;
  state.runtimeVersion = String(runtime.versionDisplay || runtime.version || '');
  state.runtimeLegacy = Boolean(runtime.legacy);
}

// 检查内核更新：与软件更新同一套节奏（启动后静默查一次），失败静默。
// force=true 用于用户主动点「检查」。
// 与 ensureNoticeChecked 同构：helper 就绪前那次检查会失败，连上后补一次。
function ensureCoreChecked() {
  if (!state.coreChecked) checkCoreUpdate();
}

// 默认实时拉清单：6 小时缓存只作"网络失败时的兜底"。否则新版本会被压在
// 缓存里看不见——发版后用户要等半天才收到提示，和软件更新的体验不一致。
async function checkCoreUpdate(force = true) {
  if (state.coreChecking) return state.coreUpdate;
  state.coreChecking = true;
  try {
    const res = await api(`/runtime/check${force ? '?force=1' : ''}`);
    if (!res?.ok) return state.coreUpdate; // 网络问题：保留上次结论
    state.coreChecked = true;
    state.coreUpdate = res.available
      ? {
        latest: res.latest || '',
        downloadMB: res.downloadMB || 0,
        legacy: Boolean(res.legacy),
        minApp: res.minApp || '',
        maxApp: res.maxApp || '',
      }
      // R3-2：latest 曾在本机启动失败（MarkBad）→ 自动更新被抑制。不再是
      // 静默吞掉：显式提示"曾启动失败，可强制重试"，手动更新带 force。
      : res.suppressed
      ? {
        latest: res.latest || '',
        downloadMB: res.downloadMB || 0,
        legacy: Boolean(res.legacy),
        minApp: '',
        maxApp: '',
        suppressed: true,
        suppressedReason: res.suppressedReason || '',
        suppressedSince: res.suppressedSince || '',
      }
      : null;
  } catch (_) {
    return state.coreUpdate;
  } finally {
    state.coreChecking = false;
  }
  updateSettingsUI();
  return state.coreUpdate;
}

// 渲染核心下载进度。active=false 时隐藏进度、恢复按钮文案。进度同时落到
// 弹窗进度条与两个入口按钮（设置页「下载」、弹窗「下载」），保证两个入口
// 都有可见反馈。total>0 时显示百分比，否则（Content-Length 未知）只显示
// 「下载中…」+ 已下载字节在轮询里另算。
function renderCoreDownloadProgress(pct, active) {
  const spinner = $('#coreDialogSpinner');
  const text = $('#coreDialogPercentText');
  const prog = $('#coreDialogProgress');
  if (prog) prog.hidden = !active;
  if (spinner) spinner.value = pct;
  if (text) text.textContent = `${pct}%`;
  const idleLabel = state.runtimePresent ? '更新' : '下载';
  const label = active ? (pct > 0 ? `下载中 ${pct}%` : '下载中…') : idleLabel;
  for (const sel of ['#downloadCore', '#coreDialogDownload']) {
    const b = $(sel);
    if (!b) continue;
    b.disabled = active;
    b.textContent = label;
  }
}

// 轮询 /runtime/download/progress 直到 done/error。返回下载结果（含 version）
// 或 null（失败）。
async function pollCoreDownloadProgress() {
  for (let i = 0; i < 900; i++) { // 上限 ~4.5 分钟，略高于 helper 侧 4 分钟预算
    await new Promise((r) => setTimeout(r, 300));
    let p;
    try {
      p = await api('/runtime/download/progress');
    } catch (_) {
      continue;
    }
    if (p.state === 'downloading') {
      const done = p.done || 0;
      const total = p.total > 0 ? p.total : 0;
      const pct = total > 0 ? Math.min(100, Math.floor((done * 100) / total)) : 0;
      renderCoreDownloadProgress(pct, true);
      continue;
    }
    if (p.state === 'done') return p;
    if (p.state === 'error') {
      const raw = p.error || '未知错误';
      addLog(`内核下载失败: ${raw}`, true);
      showToast(`内核下载失败：${shortCoreDownloadReason(raw)}`, 'error');
      // 首次使用的最大挫败点：原因原本只藏在日志里。给用户 3 秒看清 toast，
      // 再自动展开日志抽屉（校外网/认证网关下装不上时能直接看到镜像错误）。
      setTimeout(openLogsDrawer, 3000);
      return null;
    }
    addLog('下载状态异常', true);
    showToast('内核下载失败：状态异常', 'error');
    setTimeout(openLogsDrawer, 3000);
    return null;
  }
  addLog('下载超时', true);
  showToast('内核下载超时', 'error');
  setTimeout(openLogsDrawer, 3000);
  return null;
}

// 把 helper 的英文下载错误压成 toast 能放下的中文短语；完整原文已在日志里。
function shortCoreDownloadReason(raw) {
  const text = String(raw || '');
  const lower = text.toLowerCase();
  if (/not enough space|disk.{0,12}full|enospc/.test(lower)) return '磁盘空间不足';
  if (/sha256|checksum|hash mismatch|校验/.test(lower)) return '安装包校验失败';
  if (/timeout|timed out|deadline/.test(lower)) return '下载超时（网络过慢或不稳定）';
  if (/http 40[0-9]|forbidden|not found|403|404/.test(lower)) return '镜像不可用';
  if (/tls|x509|certificate/.test(lower)) return '系统时间可能不正确';
  if (/redirect|loop|proxy/.test(lower)) return '下载源异常';
  if (/access is denied|permission/.test(lower)) return '写入被拒绝（杀软或权限）';
  return text.length > 48 ? `${text.slice(0, 48)}…` : (text || '未知错误');
}

// 下载核心；btn 为触发入口按钮（弹窗「下载」或设置页「下载」）。成功返回
// true（弹窗侧据此自动关闭）。
async function downloadCore(btn) {
  if (!state.helperOnline) { addLog('helper 未连接', true); return false; }
  if (btn) btn.disabled = true;
  renderCoreDownloadProgress(0, true);
  const wasRunning = state.proxyRunning;
  try {
    // 被抑制（曾启动失败）的版本手动更新必须带 force，否则 helper 直接
    // 以"此前自检失败过"拒绝，按钮就成了摆设。
    const force = Boolean(state.coreUpdate?.suppressed);
    await api('/runtime/download', { method: 'POST', body: JSON.stringify({ force }) });
    const result = await pollCoreDownloadProgress();
    if (!result) return false;
    state.runtimePresent = true;
    state.runtimeChecked = true;
    state.runtimeVersion = displayCoreVersion(result.version) || state.runtimeVersion;
    state.runtimeLegacy = false;
    state.coreUpdate = null;
    addLog(`内核就绪${result.version ? `: ${displayCoreVersion(result.version)}` : ''}`);
    if (result.warning) addLog(result.warning, true);
    // 内核正在跑时换的是磁盘上的文件，进程还是旧的，重启免流才生效
    // 内核是磁盘上的文件，正在跑的进程还是旧的那份：必须让用户看见"要重启"，
    // 只写日志会被忽略（日志面板默认是收起的）。
    if (wasRunning) {
      addLog('内核已更新，重启免流后生效');
      showToast('内核已更新，重启免流后生效');
    }
    return true;
  } catch (e) {
    addLog(`下载失败: ${e.message}`, true);
    showToast(`内核下载失败：${shortCoreDownloadReason(e.message)}`, 'error');
    setTimeout(openLogsDrawer, 3000);
    return false;
  } finally {
    renderCoreDownloadProgress(0, false);
    if (btn) btn.disabled = false;
    updateSettingsUI();
  }
}

// 内核版本对外显示成 v0.1.0 这种短格式（去掉发布 tag 的 core- 前缀）。
function displayCoreVersion(version) {
  return String(version || '').replace(/^core-/, '');
}

/* ── WARP registration (手动按钮 + 首次使用自动注册) ────────── */

async function registerWarp(isAuto) {
  if (!state.helperOnline) { addLog('helper 未连接', true); return false; }
  if (state.warpRegistering) return false;   // 自动/手动撞车时不重复请求
  state.warpRegistering = true;
  try {
    await api('/warp/register', { method: 'POST', body: JSON.stringify({ name: 'freev6-windows' }) });
    state.warpRegistered = true;
    updateSettingsUI();
    addLog(isAuto ? '已自动注册接入凭据' : '接入凭据注册成功');
    showToast('接入凭据注册成功');
    return true;
  } catch (e) {
    addLog(`${isAuto ? '自动注册接入凭据失败' : '接入凭据注册失败'}: ${e.message}`, true);
    // 弹窗已开（如自动运行重试循环再次失败）时不重复弹 toast，只刷新弹窗内容
    if (!isWarpFailDialogOpen()) showToast('接入凭据注册失败', 'error');
    openWarpFailDialog(e.message);
    return false;
  } finally {
    state.warpRegistering = false;
  }
}

// 第一次使用且 helper 报告未注册 WARP → 自动注册一次。每次启动最多尝试一次，
// 失败交给「注册」按钮或下次启动，避免轮询反复请求 Cloudflare。
function maybeAutoRegisterWarp() {
  // 备用配置可用时不需要 WARP 凭据：别多打一次 Cloudflare，也别让学生
  // 看到"正在自动注册接入凭据"这种与当前出口无关的日志。
  if (state.warpRegistered || state.warpAutoTried || cloudReady()) return;
  state.warpAutoTried = true;
  addLog('未注册接入凭据，正在自动注册…');
  registerWarp(true);
}

/* ── Backend State Refresh ────────────────────────────────────── */

async function refreshBackendState() {
  const genAtStart = settingsWriteGen;
  try {
    const status = await api('/status');
    state.helperOnline = true;
    // helper 刚就绪：公告还没查过的话补查一次（不阻塞后续状态同步）
    ensureNoticeChecked();
    if (genAtStart === settingsWriteGen && settingsWritePending === 0) {
      state.mode = status.settings?.mode || state.mode;
      state.cidrs = status.settings?.campusCidrs || state.cidrs;
      if (typeof status.settings?.devMode === 'boolean') state.devMode = status.settings.devMode;
      if (typeof status.settings?.autoStart === 'boolean') state.autoStart = status.settings.autoStart;
      if (typeof status.settings?.silentStart === 'boolean') state.silentStart = status.settings.silentStart;
      if (typeof status.settings?.autoRunProxy === 'boolean') state.autoRunProxy = status.settings.autoRunProxy;
      if (typeof status.settings?.hotkeyEnabled === 'boolean') state.hotkeyEnabled = status.settings.hotkeyEnabled;
      if (typeof status.settings?.usbShare === 'boolean') state.usbShare = status.settings.usbShare;
      if (typeof status.settings?.adbPath === 'string') state.adbPath = status.settings.adbPath;
      // 这份快照落定且没有写入在途：它就是最新的服务器确认值。
      usbShareConfirmed = state.usbShare;
      adbPathConfirmed = state.adbPath;
    }
    state.usbInfo = status.usbShare || null;

    setMode(state.mode, false, true);
    setRunning(Boolean(status.proxy?.running));
    // 9090 直连凭据：以 helper 的权威值为准（含文件被删后的空串降级）
    state.controllerSecret = typeof status.controllerSecret === 'string' ? status.controllerSecret : '';

    // Runtime info — must complete before updating chip/settings UI
    try {
      const runtime = await api('/runtime');
      // Same mapper as pollStatus: this path used to set only present/checked,
      // leaving runtimeVersion empty until the first 3s poll corrected it.
      applyRuntimeInfo(runtime);
    } catch (_) { /* ignore */ }
    // 链式代理状态：拿不到不影响主流程（helper 刚回过 /status，这里基本必成）
    await refreshChainStatus();
    await refreshCloudStatus();
    if (state.dynamicColor && !state.dynamicSeed) refreshDynamicColor(true);

    state.warpRegistered = status.warp?.registered || false;
    updateSettingsUI();
    // 首次拉到状态：未注册则自动注册（每会话仅一次）
    maybeAutoRegisterWarp();
    // 设置开启时：软件被打开后自动尝试启动免流
    maybeArmAutoRun();

    addLog('已连接 freev6 helper');
  } catch (error) {
    state.helperOnline = false;
    state.runtimePresent = false;
    state.runtimeChecked = false;
    updateSettingsUI();
    if (error && error.code === 'helper-not-ready') {
      // 新壳：helper 尚未在 stderr 自报绑定端口（冷启动 0.3–2.9s）。不是故障，
      // 3s 状态轮询会继续重试；不记红字，也不猜端口。
      addLog('helper 正在启动，等待就绪…');
      return;
    }
    // 401 不是"helper 没起来"，而是端口上活着另一个 token 不同的 helper
    // （重复启动/上次遗留的进程，多见于固定端口的老版本壳）。
    if (error.code === 'unauthorized' || error.message === 'unauthorized') {
      addLog(
        'helper 不可用：本地服务令牌不匹配（端口被另一个 FreeV6 实例或遗留的 freev6-helper.exe 占用，请在任务管理器结束后重开）',
        true,
      );
    } else {
      addLog(`helper 不可用: ${error.message}`, true);
    }
  }
}

/* ── Traffic Polling ──────────────────────────────────────────── */

// Falling-edge latch: when stopped, zero the readout once instead of redrawing
// an empty chart every second forever.
let trafficIdle = false;
// System colour-scheme matchMedia, kept outside `state` so the state shape
// stays a plain data object.
let systemThemeQuery = null;

async function pollTraffic(force = false) {
  if (document.hidden) return;
  if (state.pageActive === false) return;
  if (!state.proxyRunning) {
    if (trafficIdle) return;
    trafficIdle = true;
    // Stopped: zero the chart history, the kernel-counter baseline and the speed readout
    resetTrafficDisplay(true);
    return;
  }
  trafficIdle = false;

  // P0-2：流量账本走累计计数器差值（不丢字节）；只在仪表盘 1 Hz，其它视图
  // 降到 5 s。恢复/切回仪表盘时 force 立即补样。
  const pollNow = Date.now();
  if (!force && !PollGate.shouldPollTraffic({
    pageActive: state.pageActive,
    hidden: document.hidden,
    running: state.proxyRunning,
    activeView: state.activeView,
    now: pollNow,
    lastAt: lastTrafficPollAt,
  })) return;
  lastTrafficPollAt = pollNow;

  // A slow /connections response (many live connections) must not overlap the
  // next tick: two snapshots could be applied out of order and look like a
  // counter reset.
  if (state.trafficPolling) return;
  state.trafficPolling = true;
  const abort = new AbortController();
  const abortTimer = setTimeout(() => abort.abort(), 2500);

  try {
    // mihomo controller connections API. The snapshot also carries the kernel's
    // cumulative counters (uploadTotal/downloadTotal). Use those, never the
    // per-connection sum: a connection disappears from the list when it closes,
    // so summing live connections loses its last window, and, for connections
    // shorter than the poll interval, every byte of it.
    const resp = await fetch('http://127.0.0.1:9090/connections', {
      headers: controllerHeaders(),
      signal: abort.signal,
      cache: 'no-store',
    });
    if (!resp.ok) return;
    const data = await resp.json();

    // Malformed/unsupported snapshots are handled by sampleTrafficTotals so
    // repeated failures can surface a single log line.
    sampleTrafficTotals(trafficCounter(data.uploadTotal), trafficCounter(data.downloadTotal));

    // Update stats
    updateStatsRing();
    flushTrafficStats();
    renderTrafficHint();

    // Redraw chart
    drawChart();
  } catch (_) {
    // mihomo not reachable: show zeros but keep the totals baseline
    resetTrafficDisplay(false);
  } finally {
    clearTimeout(abortTimer);
    state.trafficPolling = false;
  }
}

// Apply one observation of mihomo's cumulative kernel counters. The counters
// only grow while the core runs, so every forwarded byte is accounted exactly
// once — including connections that lived shorter than one poll interval.
function sampleTrafficTotals(upTotal, downTotal) {
  if (!trafficMeter) return;
  const sample = trafficMeter.observe(upTotal, downTotal);

  if (sample.kind === 'invalid') {
    state.trafficParseFailures += 1;
    if (state.trafficParseFailures >= 3 && !state.trafficParseWarned) {
      state.trafficParseWarned = true;
      addLog('流量统计暂不可用：内核未返回 uploadTotal/downloadTotal（已连续 3 次）', true);
    }
    resetTrafficDisplay(false);
    return;
  }

  state.trafficParseFailures = 0;
  state.trafficParseWarned = false;

  // First observation after a reload/helper reconnect is a baseline only: the
  // counters include bytes already persisted before this window opened.
  if (sample.kind === 'first') return;

  // A different core instance restarted the counters. The meter already
  // re-baselined; just clear the readout.
  if (sample.kind === 'reset') {
    resetTrafficDisplay(false);
    return;
  }

  // `t` is wall-clock for display/ordering; the rate was normalized with the
  // meter's monotonic clock.
  //
  // 隐藏暂停/切页降频后的长间隔：累计差值照常精确入账，但那个平均速率点
  // 不代表「最近 60 秒」里的某一秒——清空曲线，避免把几分钟均值画成一个点。
  if (PollGate.trafficHistoryGap(sample.elapsedMs)) state.trafficHistory.length = 0;
  state.trafficHistory.push({ t: Date.now(), up: sample.upRate, down: sample.downRate });
  if (state.trafficHistory.length > TRAFFIC_POINTS) state.trafficHistory.shift();
  state.totalUpload += sample.deltaUp;
  state.totalDownload += sample.deltaDown;
  // 同一份增量同时计入本月 / 累计（跨会话持久化）
  addTrafficStats(sample.deltaUp, sample.deltaDown);

  $('#speedUp').textContent = formatSpeed(sample.upRate);
  $('#speedDown').textContent = formatSpeed(sample.downRate);
}

function resetTrafficDisplay(clearCounters) {
  state.trafficHistory.push({ t: Date.now(), up: 0, down: 0 });
  if (state.trafficHistory.length > TRAFFIC_POINTS) state.trafficHistory.shift();
  if (clearCounters) {
    trafficMeter?.reset();
    state.trafficParseFailures = 0;
    state.trafficParseWarned = false;
  }
  $('#speedUp').textContent = formatSpeed(0);
  $('#speedDown').textContent = formatSpeed(0);
  drawChart();
}

/* ── Status Polling ───────────────────────────────────────────── */

/* ── Memory card (dashboard) ───────────────────────────────────── */
// 数据来自 Rust get_memory_usage（Working Set）。浏览器直接调试时没有
// Tauri bridge，调用返回 undefined —— 保持占位符，且不写日志以免刷屏。
// 只在仪表盘且窗口可见时采样（P0-4）；其它页面与隐藏期间不调 IPC，切回
// 仪表盘/回到前台时由 showView、visibilitychange 立即补一次。
async function refreshMemory() {
  if (state.pageActive === false) return;
  if (!shouldSampleMemory(state.activeView, document.hidden)) return;
  let usage;
  try {
    usage = await tauriInvoke('get_memory_usage');
  } catch (_) {
    return;
  }
  // 请求期间切走或窗口隐藏：丢弃这次响应，切回时会重新采样，避免旧值
  // 在刚切回的仪表盘上闪一下。
  if (state.pageActive === false) return;
  if (!shouldSampleMemory(state.activeView, document.hidden)) return;
  if (!usage) return;
  renderMemory(Number(usage.app) || 0, Number(usage.kernel) || 0);
}

// 单飞：3 s 定时器、切回仪表盘、回到前台可能同时触发；上一轮未落定时
// 直接跳过（与 pollStatusSingle 同一约定）。
const refreshMemorySingle = createSingleFlight(refreshMemory);

function renderMemory(appBytes, kernelBytes) {
  const MB = 1024 * 1024;
  const total = appBytes + kernelBytes;
  const setText = (selector, text) => {
    const el = $(selector);
    if (el) el.textContent = text;
  };
  // 一位小数，整数值不补 .0（与参考版式一致：175 / 47.1）
  const formatMB = (bytes) => {
    const value = Math.round((bytes / MB) * 10) / 10;
    return Number.isInteger(value) ? String(value) : value.toFixed(1);
  };
  setText('#memTotal', total > 0 ? String(Math.round(total / MB)) : '--');
  setText('#memApp', formatMB(appBytes));
  setText('#memKernel', formatMB(kernelBytes));

  const appPct = total > 0 ? (appBytes / total) * 100 : 0;
  const appBar = $('#memBarApp');
  if (appBar) appBar.style.width = `${appPct}%`;
  const kernelBar = $('#memBarKernel');
  if (kernelBar) kernelBar.style.width = `${total > 0 ? 100 - appPct : 0}%`;
}

async function pollStatus() {
  // B1/P0-2：pageActive=false 时，只有会话尚未落定（helper 未连上、首次
  // /status 决策未做、自动启动排队/在途）才继续轮询；否则暂停。
  if (!PollGate.shouldPollStatus({
    pageActive: state.pageActive,
    hidden: document.hidden,
    helperOnline: state.helperOnline,
    startupHandled: autoRun.startupHandled,
    autoArmed: autoRun.armed,
    transition: state.transition,
    startFlowBusy,
  })) return;
  const genAtStart = settingsWriteGen;
  const opGenAtStart = proxyOpGen;
  try {
    const status = await api('/status');
    const firstConnect = !state.helperOnline;
    state.helperOnline = true;
    // Core detection is a cheap local stat — keep polling it so the settings
    // row flips between “已安装” and the download button with no manual refresh
    try {
      const runtime = await api('/runtime');
      const present = Boolean(runtime.present);
      const versionChanged = String(runtime.versionDisplay || runtime.version || '') !== state.runtimeVersion;
      if (firstConnect || !state.runtimeChecked || state.runtimePresent !== present || versionChanged) {
        applyRuntimeInfo(runtime);
        updateSettingsUI();
      }
    } catch (_) { /* 保持上次已知状态 */ }
    if (firstConnect) {
      addLog('已连接 freev6 helper');
      // Helper is up: retry a dynamic-color seed fetch that failed at load
      if (state.dynamicColor && !state.dynamicSeed) refreshDynamicColor(true);
      // 首次连上：同步 WARP 注册状态，未注册则自动注册一次
      state.warpRegistered = Boolean(status.warp?.registered);
      updateSettingsUI();
      maybeAutoRegisterWarp();
      // 首次连上：公告与内核版本各补查一次（启动瞬间的检查可能早于 helper 就绪）
      ensureNoticeChecked();
      ensureCoreChecked();
      // chain/cloud 的开关不会在 /status 里回灌；helper 重连后必须各自刷新，
      // 否则一次失败的写入会一直显示成"已开"（chain 尤其没有别的自愈路径）。
      refreshChainStatus();
      refreshCloudStatus();
    }
    const wasRunning = state.proxyRunning;
    const isRunning = Boolean(status.proxy?.running);
    // R3-11：helper 每轮都探测管理员态；非管理员 + 未运行时提前禁用 FAB
    // （启动必被 403 admin-required 拒绝，与其让用户点了再失败，不如先说。
    state.isAdmin = typeof status.admin === 'boolean' ? status.admin : null;
    syncFabAdmin();
    // 启停操作期间（opGen 变化）不回灌 running：见 proxyOpGen 声明处的说明。
    if (opGenAtStart === proxyOpGen && wasRunning !== isRunning) {
      setRunning(isRunning);
      addLog(isRunning ? '免流模式已启动' : '免流模式已停止');
      if (isRunning) autoDelayTestAfterStart();
    }
    // 设置写入期间（或写入落定前发出的慢响应）不回灌设置字段——旧值会把
    // 用户刚拨好的开关拨回去（见 settingsWriteGen）
    // Not a user setting: the controller secret must follow the helper even
    // while a settings write is in flight, otherwise 9090 calls 401.
    if (typeof status.controllerSecret === 'string') state.controllerSecret = status.controllerSecret;
    if (genAtStart === settingsWriteGen && settingsWritePending === 0) {
      state.mode = status.settings?.mode || state.mode;
      // campusCidrs used to be synced only by refreshBackendState.
      if (Array.isArray(status.settings?.campusCidrs)) state.cidrs = status.settings.campusCidrs;
      setMode(state.mode, false, true);
      // Sync developer mode / auto-start when they changed on the backend
      const nextDevMode = typeof status.settings?.devMode === 'boolean' ? status.settings.devMode : state.devMode;
      const nextAutoStart = typeof status.settings?.autoStart === 'boolean' ? status.settings.autoStart : state.autoStart;
      const nextSilentStart = typeof status.settings?.silentStart === 'boolean' ? status.settings.silentStart : state.silentStart;
      const nextAutoRunProxy = typeof status.settings?.autoRunProxy === 'boolean' ? status.settings.autoRunProxy : state.autoRunProxy;
      const nextHotkeyEnabled = typeof status.settings?.hotkeyEnabled === 'boolean' ? status.settings.hotkeyEnabled : state.hotkeyEnabled;
      const nextHotspotShare = typeof status.settings?.hotspotShare === 'boolean' ? status.settings.hotspotShare : state.hotspotShare;
      const nextUsbShare = typeof status.settings?.usbShare === 'boolean' ? status.settings.usbShare : state.usbShare;
      const nextAdbPath = typeof status.settings?.adbPath === 'string' ? status.settings.adbPath : state.adbPath;
      if (nextDevMode !== state.devMode || nextAutoStart !== state.autoStart || nextSilentStart !== state.silentStart || nextAutoRunProxy !== state.autoRunProxy || nextHotkeyEnabled !== state.hotkeyEnabled || nextHotspotShare !== state.hotspotShare || nextUsbShare !== state.usbShare || nextAdbPath !== state.adbPath) {
        state.devMode = nextDevMode;
        state.autoStart = nextAutoStart;
        state.silentStart = nextSilentStart;
        state.autoRunProxy = nextAutoRunProxy;
        state.hotkeyEnabled = nextHotkeyEnabled;
        state.hotspotShare = nextHotspotShare;
        state.usbShare = nextUsbShare;
        state.adbPath = nextAdbPath;
        updateSettingsUI();
      }
      usbShareConfirmed = state.usbShare;
      adbPathConfirmed = state.adbPath;
    }
    // USB 共享隧道运行态每轮都同步（不影响设置写入代数）。
    state.usbInfo = status.usbShare || null;
    updateUsbShareUI();
    // 热点共享下降沿：仍在共享但 active 掉线 → 弹“下次启动生效”提示，
    // 每次断开只弹一次（hotspotActive 记上次值；停止免流后不弹）。
    const hsStatus = status.hotspot;
    const hsSharedRunning = Boolean(hsStatus?.shared && hsStatus.active !== false && isRunning);
    if (hsStatus?.shared && hsStatus.active === false && state.hotspotActive && isRunning) {
      showToast('热点已断开，将在下次启动免流时重新共享');
      addLog('移动热点已断开，热点共享将在下次启动免流时恢复');
    }
    state.hotspotActive = hsSharedRunning;
    // 状态已同步：helper 连上且设置开启时排队一次自动启动（幂等）
    maybeArmAutoRun();
  } catch (_) {
    if (state.helperOnline) {
      state.helperOnline = false;
      state.runtimePresent = false;
      state.runtimeChecked = false;
      updateSettingsUI();
      setRunning(false);
      addLog('helper 连接断开', true);
    }
  }
}

/* ── Event Wiring ─────────────────────────────────────────────── */

function wireEvents() {
  // Navigation
  $$('.nav-item[data-view]').forEach(item => {
    item.addEventListener('click', () => showView(item.dataset.view));
  });

  // Proxy toggle FAB
  $('#proxyToggle')?.addEventListener('click', async () => {
    if (!state.helperOnline) {
      addLog('helper 未连接，无法操作', true);
      // 主按钮的失败不能只进日志抽屉（用户不一定开着它）：toast 一句可理解的提示，
      // 免得“点了没反应”。helper 启动头几秒与组件异常时最常走到这里。
      showToast('组件未就绪，请稍候再试', 'error');
      return;
    }
    // R3-11：非管理员时启动必被拒，双保险（按钮已禁用，键盘/旧状态兜底）。
    if (!state.proxyRunning && state.isAdmin === false) {
      addLog('当前没有管理员权限，无法启动免流；请以管理员身份重新打开 FreeV6', true);
      showToast('需要管理员权限才能启动免流', 'error');
      return;
    }
    const fab = $('#proxyToggle');
    fab.style.pointerEvents = 'none';
    fab.style.opacity = '0.6';
    // 忙碌指示：进行中展示 启动中…/停止中…，结束（成功/失败）后按最终状态恢复
    state.transition = state.proxyRunning ? 'stopping' : 'starting';
    setFabLabel(state.transition === 'stopping' ? '停止中…' : '启动中…');
    try {
      if (state.proxyRunning) {
        await stopProxyApi();
        setRunning(false);
        addLog('免流模式已停止');
        // 手动接管：本会话不再自动启动
        autoRun.done = true;
        disarmAutoRun();
      } else {
        // 手动接管：取消排队中的自动启动，改由本次点击决定结果
        autoRun.done = true;
        disarmAutoRun();
        // 自动启动仍在途（快照 PowerShell 等可能数秒）：等它落定再手动重试，
        // 避免「启动流程正在进行」。在途流程每一步都有界（IPv6 探测 8s、
        // 快照 10s、就绪 15s），必会落定。等待期间若已启动成功则直接收尾，
        // 不重复启动；否则立刻手动再启动一次，而不是再等下一次自动重试。
        if (startFlowBusy) await startFlowSettled;
        if (state.proxyRunning) {
          addLog('免流模式已启动');
          return;
        }
        const res = await startProxyFlow(false);
        if (!res.ok) reportStartFailure(res);
      }
    } catch (e) {
      addLog(`操作失败: ${e.message}`, true);
    } finally {
      state.transition = null;
      fab.style.pointerEvents = '';
      fab.style.opacity = '';
      // 启动失败→启动免流；停止失败→停止免流
      setFabLabel(state.proxyRunning ? '停止免流' : '启动免流');
    }
  });

  // Log drawer
  $('#logsButton')?.addEventListener('click', openLogsDrawer);

  // Missing-core dialog: 下载 / 取消 / 遮罩 / Escape（下载成功后自动关闭）
  $('#coreDialogDownload')?.addEventListener('click', async () => {
    const ok = await downloadCore($('#coreDialogDownload'));
    if (ok) closeCoreDialog();
  });
  $('#coreDialogCancel')?.addEventListener('click', closeCoreDialog);
  $('#coreDialogScrim')?.addEventListener('click', (e) => {
    if (e.target?.id === 'coreDialogScrim') closeCoreDialog();
  });

  // Quit confirm dialog: act via buttons, dismiss via backdrop or Escape
  $('#quitDialogCancel')?.addEventListener('click', closeQuitDialog);
  $('#quitDialogStopQuit')?.addEventListener('click', stopAndQuit);
  $('#quitDialogScrim')?.addEventListener('click', (e) => {
    if (e.target?.id === 'quitDialogScrim') closeQuitDialog();
  });

  // Developer mode confirm
  $('#devModeDialogCancel')?.addEventListener('click', closeDevModeDialog);
  $('#devModeDialogConfirm')?.addEventListener('click', () => {
    closeDevModeDialog();
    applyDevMode(true);
  });
  $('#devModeDialogScrim')?.addEventListener('click', (e) => {
    if (e.target?.id === 'devModeDialogScrim') closeDevModeDialog();
  });

  // Chain-clear confirm dialog: act via buttons, dismiss via backdrop or Escape
  $('#chainClearDialogCancel')?.addEventListener('click', closeChainClearDialog);
  $('#chainClearDialogConfirm')?.addEventListener('click', () => {
    closeChainClearDialog();
    clearChain();
  });
  $('#chainClearDialogScrim')?.addEventListener('click', (e) => {
    if (e.target?.id === 'chainClearDialogScrim') closeChainClearDialog();
  });

  // 重置设置确认弹窗：确认 = 重置，取消/遮罩/Escape 关闭
  $('#resetDialogCancel')?.addEventListener('click', closeResetDialog);
  $('#resetDialogConfirm')?.addEventListener('click', () => {
    closeResetDialog();
    resetSettings();
  });
  $('#resetDialogScrim')?.addEventListener('click', (e) => {
    if (e.target?.id === 'resetDialogScrim') closeResetDialog();
  });

  // WARP 注册失败弹窗：重试 = 纯重新注册；取消/遮罩/Escape 关闭
  $('#warpFailDialogCancel')?.addEventListener('click', closeWarpFailDialog);
  $('#warpFailDialogRetry')?.addEventListener('click', retryWarpRegistration);
  $('#warpFailDialogScrim')?.addEventListener('click', (e) => {
    if (e.target?.id === 'warpFailDialogScrim') closeWarpFailDialog();
  });

  // First-run guide: 翻页按钮 / 页码点；只能点「开始使用」关闭
  // （不响应 Escape 与遮罩点击 —— 继续使用即代表同意条款）
  $('#guideNext')?.addEventListener('click', advanceGuide);
  $$('#guideDots .guide-dot').forEach((dot) => {
    dot.addEventListener('click', () => {
      guidePage = parseInt(dot.dataset.guideDot, 10) || 0;
      renderGuide();
    });
  });
  // 向导内的协议链接：阻止默认跳转（会把 webview 导走），改用系统浏览器打开
  $('#guideAgreementLink')?.addEventListener('click', (e) => {
    e.preventDefault();
    openExternal('https://github.com/evansrrr/free-v6/blob/main/docs/agreement.md');
  });
  $('#guidePrivacyLink')?.addEventListener('click', (e) => {
    e.preventDefault();
    openExternal('https://github.com/evansrrr/free-v6/blob/main/docs/privacy.md');
  });

  // Update dialog: actions + backdrop/Escape (busy phases are blocked
  // inside closeUpdateDialog)
  $('#updateLater')?.addEventListener('click', closeUpdateDialog);
  $('#updateSkip')?.addEventListener('click', () => {
    const v = state.updateInfo?.version;
    if (v) {
      try { localStorage.setItem(SKIP_VERSION_KEY, v); } catch (_) { /* ignore */ }
      addLog(`跳过版本 v${v}（设置页仍可查看更新）`);
    }
    closeUpdateDialog();
  });
  $('#updateNow')?.addEventListener('click', startUpdate);
  $('#updateClose')?.addEventListener('click', closeUpdateDialog);
  $('#updateOpenPage')?.addEventListener('click', () => {
    if (state.updateInfo) openExternal(state.updateInfo.htmlUrl);
  });
  $('#updateDialogScrim')?.addEventListener('click', (e) => {
    if (e.target?.id === 'updateDialogScrim') closeUpdateDialog();
  });
  $('#closeLogs')?.addEventListener('click', closeLogsDrawer);
  $('#scrim')?.addEventListener('click', closeLogsDrawer);
  $('#copyLogs')?.addEventListener('click', async () => {
    const text = state.logs.map((l) => `[${l.time}] ${l.msg}`).join('\n');
    try {
      await navigator.clipboard.writeText(text);
      showToast('日志已复制');
    } catch (_) {
      addLog('复制日志失败：剪贴板不可用', true);
    }
  });

  // Refresh：整页重载，与 Ctrl+R 等效——重新初始化 UI、状态与轮询。
  // 只同步数据而不重绘时，无变化的界面看起来就是"点了没反应"。
  // 先让图标转起来再重载，否则旋转动画来不及绘制。
  $('#refreshButton')?.addEventListener('click', () => {
    $('#refreshButton')?.classList.add('spinning');
    setTimeout(() => window.location.reload(), 150);
  });

  // 流量统计卡：点击 / 回车弹出「本月 + 累计」详情提示卡
  // 点到提示卡内部不算切换（否则点内容会把它关掉），交给外部点击/Esc 关闭
  $('#statsCard')?.addEventListener('click', (e) => {
    if (e.target?.closest?.('#trafficHint')) return;
    toggleTrafficHint();
  });
  $('#statsCard')?.addEventListener('keydown', (e) => {
    if (e.key === 'Enter' || e.key === ' ') {
      e.preventDefault();
      toggleTrafficHint();
    }
  });
  // 点击提示卡以外区域 / Esc 关闭
  document.addEventListener('click', (e) => {
    if (!e.target?.closest?.('#statsCard')) closeTrafficHint();
  });
  document.addEventListener('keydown', (e) => {
    if (e.key === 'Escape') closeTrafficHint();
  });
  // 提示卡打开期间调整窗口 → 重新判断上/下翻转
  window.addEventListener('resize', positionTrafficHint);

  // 公告卡：交互与流量统计卡一致（点击 / Enter 展开，外部点击 / Esc 收起）。
  // 点到面板内部不算切换，交给面板内的按钮自己处理。
  $('#noticeCard')?.addEventListener('click', (e) => {
    if (eventPathHas(e, $('#noticeHint'))) return;
    toggleNoticeHint();
  });
  $('#noticeCard')?.addEventListener('keydown', (e) => {
    if (eventPathHas(e, $('#noticeHint'))) return;
    if (e.key === 'Enter' || e.key === ' ') {
      e.preventDefault();
      toggleNoticeHint();
    }
  });
  // 公告里的详情链接：只走系统浏览器（link 已在 helper 侧限定 https）
  $('#noticeHintLink')?.addEventListener('click', () => {
    const url = $('#noticeHintLink')?.dataset.url;
    if (url) openExternal(url);
  });
  // 历史公告：点一条切到该条详情
  $('#noticeHintHistory')?.addEventListener('click', (e) => {
    const button = e.target?.closest?.('[data-notice-index]');
    if (!button) return;
    state.noticeActive = parseInt(button.dataset.noticeIndex, 10) || 0;
    renderNoticeHint();
    positionNoticeHint();
  });
  // 点面板内部（含历史列表）不算收起
  document.addEventListener('click', (e) => {
    if (!eventPathHas(e, $('#noticeCard'))) closeNoticeHint();
  });
  document.addEventListener('keydown', (e) => {
    if (e.key === 'Escape') closeNoticeHint();
  });
  window.addEventListener('resize', positionNoticeHint);
  // 离开页面或切到后台时，把未落盘的统计强制写入 localStorage
  window.addEventListener('pagehide', () => flushTrafficStats(true));
  document.addEventListener('visibilitychange', () => {
    if (document.visibilityState === 'hidden') flushTrafficStats(true);
  });
}

/* ── Proxy Page (接入点 / 链式代理两个分组) ─────────────────────── */

const AUTO_SELECT_GROUP = '♻️ 自动选择';
// 必须与 internal/mihomo 的 ChainGroup 逐字符一致（分组名进 mihomo API 路径）
const CHAIN_GROUP = '🔗 链式代理';

// 当前页签对应读/写的 mihomo 分组：接入点沿用自动选择组，链式用导入分组。
function activeProxyGroupKey() {
  return state.activeProxyTab === 'chain' ? CHAIN_GROUP : AUTO_SELECT_GROUP;
}

// 页签切换：清掉上一分组的列表/延迟数据再拉当前分组，避免串数据。
function setProxyTab(tab) {
  state.activeProxyTab = tab === 'chain' ? 'chain' : 'access';
  $$('#proxiesTabs .setting-seg').forEach(chip => {
    chip.selected = chip.dataset.proxyTab === state.activeProxyTab;
  });
  clearProxyList();
  fetchProxies();
}

// 免流停止后清空接入点列表与延迟测试结果，接入点页回到空态。
// setRunning(false) 统一触发：FAB 停止 / 停止并退出 / 轮询检测到已停止 /
// helper 断开。函数声明提升，setRunning 早于本节定义也可安全调用。
function clearProxyList() {
  state.proxyGroup = null;
  state.proxyDelays = {};
  state.delaysReady = false;
  state.testingDelay = false;
  state.autoDelayPending = false;
  resetFab(); // 测试 FAB 若正停在「测试中…」一并复位
  renderNodeGrid();
}

const PROXIES_TIMEOUT_MS = 3000;
const DELAY_PROBE_TIMEOUT_MS = 6000;

// 5 s 定时器只负责"开始拉取"的时机：非接入点页/暂停/停止状态直接不请求；
// 进入接入点页由 showView 立即调用 fetchProxies 补一次。
function pollProxiesTick() {
  if (!PollGate.shouldPollProxies({
    pageActive: state.pageActive,
    hidden: document.hidden,
    helperOnline: state.helperOnline,
    running: state.proxyRunning,
    activeView: state.activeView,
  })) return;
  fetchProxies();
}

async function fetchProxies() {
  if (document.hidden) return;
  if (state.pageActive === false) return;
  // 只在免流运行中拉取：停止后 :9090 已死，僵尸实例/时序竞态不得回填列表
  if (!state.helperOnline || !state.proxyRunning) return;
  if (state.proxiesPolling) return;
  state.proxiesPolling = true;
  // 3s 上限：:9090 可能半死（端口在听、控制接口不回包）。没有超时的话这次
  // 请求会一直挂着，而单飞标志要等它落定才复位——节点列表就此定格到下次刷新。
  const controller = new AbortController();
  const timer = setTimeout(() => controller.abort(), PROXIES_TIMEOUT_MS);
  const groupKey = activeProxyGroupKey();
  try {
    // 只取当前分组：整包 /proxies 46 KB（28 节点详情 + history），单分组端点
    // 实测 ~0.9 KB。mihomo 的单分组响应直接是 {now, all, ...}；旧核心若仍回
    // 整包形状，退回 data.proxies[groupKey] 兼容。
    const resp = await fetch(`http://127.0.0.1:9090/proxies/${encodeURIComponent(groupKey)}`, {
      headers: controllerHeaders(),
      signal: controller.signal,
      cache: 'no-store',
    });
    if (!resp.ok) return;
    const data = await resp.json();
    const info = data && (typeof data.now === 'string' || Array.isArray(data.all))
      ? data
      : data?.proxies?.[groupKey];
    if (!info) return;
    // 页签在请求在途时切过：这份响应属于旧分组，不能写进新页签的状态
    if (groupKey !== activeProxyGroupKey()) return;
    state.proxyGroup = {
      now: info.now || '',
      all: info.all || [],
    };
    renderNodeGrid();
  } catch (_) { /* mihomo not reachable */ }
  finally {
    clearTimeout(timer);
    state.proxiesPolling = false;
    // 在途期间切了分组且当前仍在接入点页且可见/可拉：立即补拉当前分组（不缓到下一个 5 s）
    if (groupKey !== activeProxyGroupKey() && state.activeView === 'proxies'
        && state.helperOnline && state.proxyRunning
        && state.pageActive !== false && !document.hidden) {
      fetchProxies();
    }
  }
}

let nodeGridSignature = '';

// Delay text for one node. Delay comes from mihomo's JSON, so coerce it before
// it reaches innerHTML — a string payload used to be interpolated verbatim.
function latencyView(name, { spinner = true } = {}) {
  const raw = state.proxyDelays[name];
  const delay = raw === undefined ? undefined : Number(raw);
  if (state.testingDelay && delay === undefined) {
    return {
      cls: 'testing',
      testing: true,
      html: spinner
        ? '<md-circular-progress class="node-spinner" indeterminate></md-circular-progress>测试中'
        : '测试中…',
    };
  }
  if (delay === undefined || !Number.isFinite(delay)) {
    return { cls: 'unknown', testing: false, html: '未测试' };
  }
  if (delay < 100) return { cls: 'good', testing: false, html: `${delay} ms` };
  if (delay < 500) return { cls: 'medium', testing: false, html: `${delay} ms` };
  return { cls: 'bad', testing: false, html: delay >= 5000 ? 'Timeout' : `${delay} ms` };
}

function renderNodeGrid() {
  const el = $('#nodeGrid');
  if (!el) return;

  const group = state.proxyGroup;
  if (!group || !group.all.length) {
    // 链式分组在「运行中却无链」（导入发生在启动之后）时给出重启提示，
    // 而不是笼统的“请先启动”。
    let message = '请先启动免流模式以加载节点列表';
    if (state.activeProxyTab === 'chain') {
      message = state.proxyRunning
        ? '启用链式代理，并重启免流后生效'
        : '启动免流模式以加载链式代理节点';
    }
    el.innerHTML = `<div class="empty-state"><md-icon class="empty-state-icon">cloud_off</md-icon><span>${message}</span></div>`;
    nodeGridSignature = '';
    return;
  }

  let nodes = [...group.all];

  // Auto-sort by delay after test
  if (state.delaysReady) {
    nodes.sort((a, b) => {
      const da = Number(state.proxyDelays[a]);
      const db = Number(state.proxyDelays[b]);
      return (Number.isFinite(da) ? da : Infinity) - (Number.isFinite(db) ? db : Infinity);
    });
  }

  const signature = `${group.now}\u0000${nodes.join('\u0001')}`;
  const canPatch = signature === nodeGridSignature
    && el.querySelectorAll('.node-card').length === nodes.length;
  if (canPatch) {
    // Same names, same order: update only the cells that actually changed.
    // 5 s 轮询通常一个字节都没变；旧实现对每张卡无条件写 className /
    // textContent / classList / aria-checked（28 节点 = 每拍 100+ DOM 写）。
    for (const card of el.querySelectorAll('.node-card')) {
      const name = card.dataset.name;
      const view = latencyView(name, { spinner: false });
      const latency = card.querySelector('.node-latency');
      if (latency) {
        const cls = `node-latency ${view.cls}`;
        if (latency.className !== cls) latency.className = cls;
        if (latency.textContent !== view.html) latency.textContent = view.html;
      }
      if (card.classList.contains('testing') !== view.testing) {
        card.classList.toggle('testing', view.testing);
      }
      const selected = name === group.now;
      if (card.classList.contains('selected') !== selected) {
        card.classList.toggle('selected', selected);
        card.setAttribute('aria-checked', String(selected));
      }
    }
    return;
  }
  nodeGridSignature = signature;

  el.innerHTML = nodes.map(name => {
    const selected = name === group.now;
    const view = latencyView(name);
    return `<div class="node-card${selected ? ' selected' : ''}${view.testing ? ' testing' : ''}"
      role="radio" tabindex="0" aria-checked="${selected}" data-name="${escapeHTML(name)}">
      <div class="node-name" title="${escapeHTML(name)}">${escapeHTML(name)}</div>
      <div class="node-latency ${view.cls}">${view.html}</div>
    </div>`;
  }).join('');

  const cards = [...el.querySelectorAll('.node-card')];
  cards.forEach((card, index) => {
    card.addEventListener('click', () => switchProxy(card.dataset.name));
    card.addEventListener('keydown', (e) => {
      if (e.key === 'Enter' || e.key === ' ') {
        e.preventDefault();
        switchProxy(card.dataset.name);
        return;
      }
      const delta = e.key === 'ArrowDown' || e.key === 'ArrowRight' ? 1
        : e.key === 'ArrowUp' || e.key === 'ArrowLeft' ? -1 : 0;
      if (!delta) return;
      e.preventDefault();
      const next = cards[(index + delta + cards.length) % cards.length];
      next?.focus();
      if (next) switchProxy(next.dataset.name);
    });
  });
}

async function switchProxy(name) {
  if (!state.proxyRunning || !AUTO_SELECT_GROUP) return;
  const controller = new AbortController();
  const timer = setTimeout(() => controller.abort(), PROXIES_TIMEOUT_MS);
  try {
    const resp = await fetch(`http://127.0.0.1:9090/proxies/${encodeURIComponent(activeProxyGroupKey())}`, {
      method: 'PUT',
      headers: controllerHeaders({ 'Content-Type': 'application/json' }),
      body: JSON.stringify({ name }),
      signal: controller.signal,
    });
    // 内核拒绝时（节点已删/组正在切换）不能把 now 改成本地值：界面会停在一个
    // 并没有生效的节点上，直到下一次 5s 轮询才纠正。
    if (!resp.ok) throw new Error(`HTTP ${resp.status}`);
    if (state.proxyGroup) state.proxyGroup.now = name;
    renderNodeGrid();
    addLog(`切换接入点: ${name}`);
  } catch (e) {
    addLog(`切换接入点失败: ${e.message}`, true);
  } finally {
    clearTimeout(timer);
  }
}

async function runDelayTest(options = {}) {
  if (state.testingDelay) return;
  const auto = Boolean(options && options.auto);
  state.testingDelay = true;
  state.proxyDelays = {};
  state.delaysReady = false;

  const fab = $('#delayTestFab');
  const fabIcon = $('#fabIcon');
  const fabProgress = $('#fabProgress');
  if (fab) fab.classList.add('loading');
  if (fabIcon) fabIcon.hidden = true;
  if (fabProgress) fabProgress.hidden = false;
  fabLabel(fab, '测试中…');
  renderNodeGrid();

  const group = state.proxyGroup;
  if (!group) {
    // 停止后列表已清空：无节点可测，直接复位——testingDelay 必须拨回，
    // 否则卡在 true 会让下次启动的自动延迟测试被 if (state.testingDelay) 跳过
    state.testingDelay = false;
    resetFab();
    return;
  }

  const nodes = group.all;
  let completed = 0;
  const CONCURRENCY = 6;
  const queue = [...nodes];
  let pausedForVisibility = false;

  async function testNext() {
    // 停止免流会置 testingDelay=false 清空列表：在飞测试立即退出，
    // 不再往已清空的状态里写过期延迟值、也不再改 FAB 文案。
    // 自动测试只在接入点页可见时继续发探测：中途离开/窗口失活就停，
    // 剩余队列记为 autoDelayPending，切回后补跑（手动测试不受此限）。
    while (queue.length && state.testingDelay) {
      if (auto && !autoDelayAllowed()) {
        pausedForVisibility = true;
        return;
      }
      const name = queue.shift();
      let delay = 5000;
      const controller = new AbortController();
      const probeTimer = setTimeout(() => controller.abort(), DELAY_PROBE_TIMEOUT_MS);
      try {
        const resp = await fetch(`http://127.0.0.1:9090/proxies/${encodeURIComponent(name)}/delay?timeout=5000&url=http://www.gstatic.com/generate_204`, {
          headers: controllerHeaders(),
          signal: controller.signal,
          cache: 'no-store',
        });
        if (resp.ok) {
          const data = await resp.json();
          delay = data.delay || 5000;
        }
      } catch (_) { /* 超时/不可达：保持 5000，不能挂住 worker */ }
      finally {
        clearTimeout(probeTimer);
      }
      // await 期间免流可能已停止 → 迟到结果整条丢弃，不写已清空的状态
      if (!state.testingDelay) return;
      // 离开可见场景：这条结果丢弃并把节点放回队首，保证每个节点要么被
      // 记录、要么留在队列里触发 autoDelayPending 续跑（否则别的 worker 把
      // 队列清空后，这个节点会永远没被测却报告完成）。
      if (auto && !autoDelayAllowed()) {
        queue.unshift(name);
        pausedForVisibility = true;
        return;
      }
      state.proxyDelays[name] = delay;
      completed++;
      fabLabel(fab, `测试中 ${completed}/${nodes.length}`);
      renderNodeGrid();
    }
  }

  const workers = [];
  for (let i = 0; i < Math.min(CONCURRENCY, nodes.length); i++) {
    workers.push(testNext());
  }
  await Promise.all(workers);
  // 免流已停止（clearProxyList 把 testingDelay 置 false）→ 收尾不再写入
  if (!state.testingDelay) return;
  if (auto && pausedForVisibility && queue.length > 0) {
    state.testingDelay = false;
    state.autoDelayPending = true;
    resetFab();
    renderNodeGrid();
    if (autoDelayAllowed()) maybeRunPendingAutoDelay();
    else addLog('自动延迟测试已暂停（离开接入点页或窗口失活），切回后继续');
    return;
  }

  state.testingDelay = false;
  state.delaysReady = true;
  resetFab();
  renderNodeGrid(); // re-render with auto-sort
  addLog(`延迟测试完成: ${nodes.length} 个接入点`);
}

function resetFab() {
  const fab = $('#delayTestFab');
  const fabIcon = $('#fabIcon');
  const fabProgress = $('#fabProgress');
  if (fab) {
    fab.classList.remove('loading');
    fabLabel(fab, '测试延迟');
  }
  if (fabIcon) fabIcon.hidden = false;
  if (fabProgress) fabProgress.hidden = true;
}

function wireProxyEvents() {
  $('#delayTestFab')?.addEventListener('click', () => runDelayTest());
  // 接入点/链式代理分组页签（md-filter-chip 自身切换 selected，这里只换数据）
  $$('#proxiesTabs .setting-seg').forEach(chip => {
    chip.addEventListener('click', () => {
      if (chip.dataset.proxyTab) setProxyTab(chip.dataset.proxyTab);
    });
  });
}

/* Auto-run one delay test after 免流模式 starts */
// 启动后自动测试只在接入点页可见时跑（原来停在仪表盘/设置页或静默启动隐藏时
// 也会打 28 个 /delay 探测）。其它情况只记待办，进入接入点页补跑一次。
function autoDelayAllowed() {
  return state.activeView === 'proxies' && state.pageActive !== false && !document.hidden;
}

function scheduleAutoDelayAfterStart() {
  if (autoDelayAllowed()) {
    autoDelayTestAfterStart();
    return;
  }
  state.autoDelayPending = true;
}

function maybeRunPendingAutoDelay() {
  if (!state.autoDelayPending) return;
  if (!autoDelayAllowed()) return;
  autoDelayTestAfterStart();
}

async function autoDelayTestAfterStart() {
  state.autoDelayPending = false;
  addLog('启动完成，自动进行延迟测试');
  // mihomo may need a moment before the proxy list is exposed
  for (let i = 0; i < 10 && (!state.proxyGroup || !state.proxyGroup.all.length); i++) {
    await new Promise(r => setTimeout(r, 1000));
    if (!state.proxyRunning) return;
    // 期间离开接入点页/窗口失活：停止等待，切回时再补跑，不隐身发探测
    if (state.activeView !== 'proxies' || state.pageActive === false || document.hidden) {
      state.autoDelayPending = true;
      return;
    }
    await fetchProxies();
  }
  if (state.testingDelay) return;
  if (state.proxyGroup && state.proxyGroup.all.length) {
    runDelayTest({ auto: true });
  } else {
    addLog('跳过自动延迟测试: 接入点列表未就绪', true);
  }
}

/* ── Settings Page ────────────────────────────────────────────── */

function renderCidrs() {
  const list = $('#cidrList');
  if (!list) return;
  if (!state.cidrs.length) {
    list.innerHTML = '<div class="empty-state" style="padding:16px"><span>还没有网段或域名</span></div>';
    return;
  }
  list.innerHTML = state.cidrs.map((cidr, i) =>
    `<div class="cidr-item"><span>${escapeHTML(cidr)}</span><md-icon-button class="cidr-remove" data-idx="${i}" aria-label="删除"><md-icon>close</md-icon></md-icon-button></div>`
  ).join('');

  list.querySelectorAll('.cidr-remove').forEach(btn => {
    btn.addEventListener('click', () => {
      const idx = Number(btn.dataset.idx);
      const removed = state.cidrs.splice(idx, 1)[0];
      renderCidrs();
      persistSettings().then(notifyEffectiveNextStart);
      addLog(`移除条目: ${removed}`);
    });
  });
}

// SettingsDecisions 是 lib/settings-decisions.js（阶段三拆出的纯决策核心）。
const SettingsDecisions = globalThis.FreeV6SettingsDecisions;

// USB 共享子页：状态行 / 链接文本 / 按钮显隐。决策在
// lib/settings-decisions.js（decideUsbShare，node:test 覆盖），这里只写 DOM。
function updateUsbShareUI() {
  const decision = SettingsDecisions.decideUsbShare({
    usbShare: state.usbShare,
    proxyRunning: Boolean(state.proxyRunning),
    usbInfo: state.usbInfo,
  });
  const statusEl = $('#usbStatusLine');
  if (statusEl) statusEl.textContent = decision.statusText;
  const linkEl = $('#usbLinkText');
  if (linkEl) linkEl.textContent = decision.linkText;
  const copyBtn = $('#usbCopyLink');
  if (copyBtn) copyBtn.hidden = !decision.showLink;
  const sendBtn = $('#usbSendLink');
  if (sendBtn) sendBtn.hidden = !decision.canSend;
  const sendFlBtn = $('#usbSendFlClash');
  if (sendFlBtn) sendFlBtn.hidden = !decision.canSend;
}

function updateSettingsUI() {
  // Mode segmented chips (md-filter-chip)
  $$('#settingsModeGroup .setting-seg').forEach(seg => {
    seg.selected = seg.dataset.mode === state.mode;
  });
  // 直连 option only exists in developer mode
  $('#settingsModeGroup')?.classList.toggle('dev-mode', state.devMode);

  // CIDR list, developer-mode + auto-start switches
  renderCidrs();
  const devSwitch = $('#devModeSwitch');
  if (devSwitch) devSwitch.selected = state.devMode;
  const autoSwitch = $('#autoStartSwitch');
  if (autoSwitch) autoSwitch.selected = state.autoStart;
  const silentSwitch = $('#silentStartSwitch');
  if (silentSwitch) silentSwitch.selected = state.silentStart;
  const autoRunSwitch = $('#autoRunSwitch');
  if (autoRunSwitch) autoRunSwitch.selected = state.autoRunProxy;
  const hotkeySwitch = $('#hotkeySwitch');
  if (hotkeySwitch) hotkeySwitch.selected = state.hotkeyEnabled;
  const hotspotSwitch = $('#hotspotShareSwitch');
  if (hotspotSwitch) hotspotSwitch.selected = state.hotspotShare;
  const usbShareSwitch = $('#usbShareSwitch');
  if (usbShareSwitch) usbShareSwitch.selected = state.usbShare;
  const adbPathInput = $('#adbPathInput');
  if (adbPathInput && document.activeElement !== adbPathInput) adbPathInput.value = state.adbPath;
  updateUsbShareUI();
  const dynSwitch = $('#dynamicColorSwitch');
  if (dynSwitch) dynSwitch.selected = state.dynamicColor;
  const oledSwitch = $('#pureBlackSwitch');
  if (oledSwitch) oledSwitch.selected = state.pureBlack;

  // mihomo core row (status + download merged): pill when installed,
  // download button when the core was not detected, '--' while unknown
  const pill = $('#runtimePill');
  const dlBtn = $('#downloadCore');
  // 决策核心在 lib/settings-decisions.js（阶段三拆出的纯函数，node:test
  // 覆盖）：pill 显隐与文案、按钮显隐与标签、兼容区间拦截分类都在那里；
  // 这里只做 DOM 写回与一次性日志。
  const row = SettingsDecisions.decideCoreRow({
    helperOnline: state.helperOnline,
    runtimeChecked: state.runtimeChecked,
    runtimePresent: state.runtimePresent,
    runtimeVersion: state.runtimeVersion,
    coreUpdate: state.coreUpdate,
    appVersion: currentAppVersion(),
  });
  const update = state.coreUpdate;
  // R3-2：被抑制的更新只提醒一次；更新按钮仍可用（手动强制重试）。
  if (update?.suppressed && !state.coreUpdateSuppressedLogged) {
    state.coreUpdateSuppressedLogged = true;
    const when = update.suppressedSince ? new Date(update.suppressedSince).toLocaleString() : '此前';
    addLog(`内核 ${update.latest} 曾在本机启动失败（${when}${update.suppressedReason ? `：${update.suppressedReason}` : ''}），已暂停自动更新；点「更新」可强制重试`, true);
  }
  if (row.blockedByApp && !state.coreUpdateBlockedLogged) {
    state.coreUpdateBlockedLogged = true;
    // tooOld 是可操作错误（去更新客户端）；tooNew 只是“暂不提示”——客户端比内核
    // 验证范围还新时，把话说成“请更新客户端”语义正好颠倒，且不该用错误级别。
    addLog(row.blockedLog.message, row.blockedLog.isError);
  }
  if (pill) {
    pill.hidden = !row.pillVisible;
    if (row.pillVisible) {
      pill.textContent = row.pillText;
      pill.className = row.pillReady ? 'setting-pill ready' : 'setting-pill';
    }
  }
  if (dlBtn) {
    dlBtn.hidden = !row.showButton;
    if (!dlBtn.hidden) {
      dlBtn.disabled = false;
      dlBtn.textContent = row.buttonLabel;
    }
  }

  // WARP: the register button doubles as 重新注册 once registered
  const warpBtn = $('#registerWarp');
  if (warpBtn) warpBtn.textContent = state.warpRegistered ? '重新注册' : '注册';
}

/* ── Chain proxy (设置 → 核心 → 链式代理) ─────────────────────── */

// 以 helper 的 GET /chain-proxy 为准刷新本地状态；helper 离线时保留上次
// 已知状态（设置页不至于把 pill 闪回未导入）。
async function refreshChainStatus() {
  try {
    const chain = await api('/chain-proxy');
    state.chain = {
      enabled: Boolean(chain.enabled),
      count: chain.count || 0,
      sourceType: chain.sourceType || '',
      sourceUrl: chain.sourceUrl || '',
      names: chain.names || [],
      error: chain.error || '',
    };
  } catch (_) { /* helper offline: keep previous */ }
  updateChainUI();
}

// 同步链式状态到设置页开关/来源行/按钮文案与接入点页分组页签。
function updateChainUI() {
  const sw = $('#chainEnabledSwitch');
  if (sw) sw.selected = state.chain.enabled;
  // 单按钮复用：已有订阅快照时“导入”变“刷新”（点击刷新已存来源；
  // 输入框里填了新地址则按新地址导入）。导入进行中统一显示「导入中…」
  // 并禁用相关控件，覆盖订阅拉取的最长 30s 等待。
  // 注意：md-filled-button 没有 label 属性（那是 md-fab 的 API），可见
  // 文本来自 light DOM —— 必须走 textContent，与下载/注册按钮一致。
  const importBtn = $('#chainImportUrl');
  if (importBtn) {
    if (state.chainImporting) {
      importBtn.textContent = '导入中…';
      importBtn.disabled = true;
    } else {
      importBtn.textContent = state.chain.count > 0 && state.chain.sourceType === 'url' ? '刷新' : '导入';
      importBtn.disabled = false;
    }
  }
  const pickBtn = $('#chainPickFile');
  if (pickBtn) pickBtn.disabled = state.chainImporting;
  const urlField = $('#chainUrlInput');
  if (urlField) urlField.disabled = state.chainImporting;
  const clearBtn = $('#chainClear');
  if (clearBtn) {
    clearBtn.hidden = state.chain.count === 0 && !state.chain.sourceType;
    clearBtn.disabled = state.chainImporting;
  }
  const statusLine = $('#chainStatusLine');
  if (statusLine) {
    if (state.chain.error) {
      statusLine.textContent = `内容异常: ${redactSecrets(state.chain.error)}`;
    } else if (state.chain.count === 0) {
      statusLine.textContent = '尚未导入';
    } else if (state.chain.sourceType === 'url') {
      statusLine.textContent = `订阅：${maskUrl(state.chain.sourceUrl)}（${state.chain.count} 个节点）`;
    } else {
      statusLine.textContent = `本地文件（${state.chain.count} 个节点）`;
    }
  }
  // 页签仅在「已导入且开关开启」时可见；停用/清除/损坏时归位接入点分组
  const chainActive = state.chain.enabled && state.chain.count > 0;
  const tabs = $('#proxiesTabs');
  if (tabs) tabs.hidden = !chainActive;
  if (!chainActive && state.activeProxyTab !== 'access') setProxyTab('access');
}

async function importChain(body, label) {
  if (state.chainImporting) return false; // 双击/回车撞车时不发第二个请求
  state.chainImporting = true;
  updateChainUI(); // 按钮切「导入中…」并禁用，覆盖订阅拉取的最长 30s
  try {
    const result = await api('/chain-proxy', { method: 'PUT', body: JSON.stringify(body) });
    addLog(`链式代理${label}成功：${result.count} 个节点`);
    showToast(`已导入 ${result.count} 个链式节点`);
    await refreshChainStatus();
    // 运行中的 mihomo 是启动时的配置——此刻只让页签/状态就位，节点本身
    // 要重启免流才进链（分组空态文案会提示）。
    fetchProxies();
    return true;
  } catch (e) {
    chainImportFailed(`${label}失败: ${e.message}`, `${label}失败`, e.message);
    return false;
  } finally {
    state.chainImporting = false;
    updateChainUI();
  }
}

// 导入类失败统一提示：日志留完整错误（yaml 定位信息可能很长），
// toast 只给一眼能读完的短句，图标用红叉。
function chainImportFailed(logMessage, toastPrefix, detail = '') {
  addLog(logMessage, true);
  const text = detail ? `${toastPrefix}：${detail}` : toastPrefix;
  showToast(text.length > 48 ? `${text.slice(0, 47)}…` : text, 'error');
}

function submitChainUrl() {
  const typed = $('#chainUrlInput')?.value?.trim() || '';
  // 输入框有地址 → 按新地址导入；空 → 复用已存订阅来源（按钮此时文案是“刷新”）
  const url = typed || (state.chain.sourceType === 'url' ? state.chain.sourceUrl : '');
  if (!url) {
    chainImportFailed('请填写订阅链接', '导入失败', '请先填写订阅链接');
    return;
  }
  importChain({ url }, typed ? '订阅导入' : '订阅刷新');
}

async function importChainFromFile(event) {
  const input = event.target;
  const file = input.files?.[0];
  if (!file) return;
  if (file.size > 2 * 1024 * 1024) {
    chainImportFailed('链式代理文件超过 2MB 上限', '导入失败', '文件超过 2MB 上限');
    input.value = '';
    return;
  }
  try {
    const content = await file.text();
    await importChain({ content }, '文件导入');
  } catch (e) {
    chainImportFailed(`读取文件失败: ${e.message}`, '导入失败', '读取文件失败');
  }
  input.value = ''; // 同一文件允许再次选择
}

async function clearChain() {
  // 确认已由 chain-clear 弹窗完成（net-dialog 样式），这里只执行。
  try {
    await api('/chain-proxy', { method: 'DELETE' });
    addLog('链式代理已清除');
    showToast('链式代理已清除');
    await refreshChainStatus();
    clearProxyList();
    fetchProxies();
  } catch (e) {
    addLog(`清除链式代理失败: ${e.message}`, true);
  }
}

/* ── 备用配置（设置 → 核心） ─────────────────────────────────────
 * 授权判据在服务端（请求源 IP 段），客户端只负责"问"：拿不到就明确说
 * "请连校园网"，绝不降级成裸 WARP 出口。详见 docs/cloud-profile.md。 */

// 备用配置可用 = 已启用且本地有节点：此时 WARP 凭据不再必需。
function cloudReady() {
  return state.cloud.enabled && state.cloud.count > 0;
}

// 兜底脱敏：进入 toast / 日志的文本一律不带入口地址。
// helper 侧的文案已经不带地址，这里防的是以后新增错误路径又漏回来——
// 弹窗会被截图外带，入口不该出现在那种地方。
function redactEntry(text) {
  return String(text ?? '')
    .replace(/https?:\/\/[^\s"'）)]+/gi, '入口')
    .replace(/[0-9a-z]{8,}\.freev6\.cc\.cd/gi, '入口');
}

// Subscription URLs carry their credential in the query string. Keep the host
// so the row stays useful, drop the path/query.
function maskUrl(value) {
  try {
    const url = new URL(String(value));
    if (url.protocol !== 'http:' && url.protocol !== 'https:') return '入口';
    return `${url.origin}${url.pathname.length > 1 ? '/…' : ''}`;
  } catch (_) {
    return '入口';
  }
}

// Log lines quote helper errors that can embed the request URL; scrub the
// well-known credential parameters without hiding the rest of the message.
function redactSecrets(text) {
  return String(text ?? '')
    .replace(/vless:\/\/[^@\/\s]+@/g, 'vless://***@')
    .replace(/([?&](?:token|key|sub|auth|password|signature)=)[^&\s"']+/gi, '$1***');
}

async function refreshCloudStatus() {
  try {
    const cloud = await api('/cloud-config');
    state.cloud = {
      enabled: Boolean(cloud.enabled),
      count: cloud.count || 0,
      names: cloud.names || [],
      portalHost: cloud.portalHost || '',
      entryMasked: cloud.entryMasked || '',
      updatedAt: cloud.updatedAt || '',
      error: cloud.error || '',
      // helper 没给这个字段（旧版本）也按锁定处理
      locked: cloud.locked !== false,
    };
  } catch (_) { /* helper offline: keep previous */ }
  updateCloudUI();
}

function updateCloudUI() {
  const locked = state.cloud.locked;
  // 设置首页的入口也随锁定态灰显：用户不用点进去才知道功能关着。
  const entry = $('#cloudSettingItem');
  if (entry) entry.classList.toggle('locked', locked);
  const entryHint = $('#cloudEntryHint');
  if (entryHint) entryHint.hidden = !locked;
  const sw = $('#cloudEnabledSwitch');
  if (sw) {
    sw.selected = state.cloud.enabled;
    sw.disabled = locked;
  }
  const input = $('#cloudPortalInput');
  if (input) {
    // 有了门户地址就回填，刷新不用重输；用户正在输入时不抢。
    if (!input.value && state.cloud.portalHost) input.value = state.cloud.portalHost;
    input.disabled = state.cloudBusy;
  }
  const fetchBtn = $('#cloudFetch');
  if (fetchBtn) {
    fetchBtn.disabled = state.cloudBusy || locked;
    fetchBtn.textContent = state.cloudBusy ? '获取中…' : (state.cloud.count > 0 ? '刷新' : '获取');
  }
  const clearBtn = $('#cloudClear');
  if (clearBtn) {
    clearBtn.hidden = state.cloud.count === 0;
    clearBtn.disabled = state.cloudBusy;
  }
  const line = $('#cloudStatusLine');
  if (line) {
    if (state.cloud.error) {
      line.textContent = `内容异常: ${redactEntry(state.cloud.error)}`;
    } else if (locked) {
      // 总开关在公告里，客户端无法自行解除；说清楚是"维护者关闭"而不是"你操作错了"
      line.textContent = state.cloud.count > 0
        ? `开发者已关闭备用配置（${state.cloud.count} 个节点已缓存，暂不可用）`
        : '开发者已关闭备用配置，或未能获取到公告';
    } else if (state.cloud.count === 0) {
      line.textContent = '尚未获取';
    } else {
      const parts = [`${state.cloud.count} 个节点`, state.cloud.entryMasked || '入口已保存'];
      if (state.cloud.updatedAt) parts.push(new Date(state.cloud.updatedAt).toLocaleString());
      // 云端 tun/rules 等骨架字段按设计不生效，属于实现细节，不向用户回报。
      line.textContent = parts.join(' · ');
    }
  }
}

async function submitCloudProfile() {
  if (state.cloudBusy) return;
  const portalHost = $('#cloudPortalInput')?.value?.trim() || state.cloud.portalHost;
  if (!portalHost) {
    showToast('请先填写校园网登录页 IP', 'error');
    return;
  }
  state.cloudBusy = true;
  updateCloudUI();
  try {
    const result = await api('/cloud-config', { method: 'PUT', body: JSON.stringify({ portalHost }) });
    addLog(`备用配置获取成功：${result.count} 个节点`);
    showToast(`已获取 ${result.count} 个备用节点`);
    await refreshCloudStatus();
    fetchProxies();
  } catch (e) {
    // campus-only / cloud-locked 是学生最常撞到的两个分支，必须直白，
    // 否则只会看到"获取失败"
    let message;
    if (e.code === 'campus-only') {
      message = '仅限部分高校校园网内获取，请重试';
    } else if (e.code === 'cloud-locked') {
      message = '备用配置当前未开放';
    } else {
      // helper 的文案已经自带「获取备用配置失败：」前缀，这里不再叠加
      message = redactEntry(e.message || '获取备用配置失败');
    }
    addLog(message, true);
    showToast(message, 'error');
  } finally {
    state.cloudBusy = false;
    updateCloudUI();
  }
}

async function clearCloud() {
  try {
    await api('/cloud-config', { method: 'DELETE' });
    addLog('备用配置已清除');
    showToast('备用配置已清除');
    await refreshCloudStatus();
    clearProxyList();
    fetchProxies();
  } catch (e) {
    addLog(`清除备用配置失败: ${redactEntry(e.message)}`, true);
  }
}

function wireSettingsEvents() {
  // Theme select（切换走色彩渐变过渡）
  $('#themeSelect')?.addEventListener('change', (e) => {
    const theme = e.target.value;
    withColorTransition(() => applyTheme(theme));
    addLog(`切换主题: ${theme}`);
  });

  // GitHub project — opens in the system browser
  $('#githubItem')?.addEventListener('click', () => {
    openExternal('https://github.com/evansrrr/free-v6');
  });
  $('#feedbackItem')?.addEventListener('click', () => {
    openExternal('https://github.com/evansrrr/free-v6/issues');
  });
  // 使用说明: 直接在系统浏览器打开使用说明页面
  $('#readmeItem')?.addEventListener('click', () => {
    openExternal('https://www.free-v6.com/guide/usage');
  });

  // 重置设置：弹确认弹窗，不直接执行
  $('#resetSettingsItem')?.addEventListener('click', openResetDialog);

  // 软件版本行：发现新版时显示“有新版本”角标，点击重新打开更新弹窗
  // （即使用户点过“跳过此版本”，这里始终可进入）。旁边的「检查更新」是
  // 显式入口：现在唯一的手动路径是整页 reload，用户不知道。
  $('#versionItem')?.addEventListener('click', () => {
    if (state.updateInfo) openUpdateDialog();
  });
  $('#checkUpdateBtn')?.addEventListener('click', async (e) => {
    e.stopPropagation();
    const btn = $('#checkUpdateBtn');
    if (!btn || btn.disabled) return;
    btn.disabled = true;
    const prev = btn.textContent;
    btn.textContent = '检查中…';
    try {
      const info = await checkForUpdate(false);
      if (info) openUpdateDialog();
      else showToast('当前已是最新版本');
    } catch (_) {
      showToast('检查更新失败，请稍后重试', 'error');
    } finally {
      btn.disabled = false;
      btn.textContent = prev;
    }
  });

  // Mode segmented chips in settings
  $$('#settingsModeGroup .setting-seg').forEach(seg => {
    seg.addEventListener('click', () => {
      if (!seg.dataset.mode) return;
      if (seg.dataset.mode !== state.mode) setMode(seg.dataset.mode);
      // Filter chips toggle themselves on click — re-sync selection from state
      updateSettingsUI();
    });
  });

  // Settings sub-page: whitelist (the blacklist lives in settings.json only)
  const wireSubPage = (itemSelector, pageSelector, backSelector) => {
    $(itemSelector)?.addEventListener('click', () => {
      const page = $(pageSelector);
      const groups = $('.settings-groups');
      if (page && groups) {
        groups.style.display = 'none';
        page.style.display = 'block';
      }
    });
    $(backSelector)?.addEventListener('click', () => {
      const page = $(pageSelector);
      const groups = $('.settings-groups');
      if (page && groups) {
        page.style.display = 'none';
        groups.style.display = '';
      }
    });
  };
  wireSubPage('#cidrSettingItem', '#cidrPage', '#cidrBack');
  wireSubPage('#chainSettingItem', '#chainPage', '#chainBack');
  wireSubPage('#cloudSettingItem', '#cloudPage', '#cloudBack');
  wireSubPage('#usbShareItem', '#usbPage', '#usbBack');

  // 备用配置子页：获取/刷新、清除、开关
  $('#cloudFetch')?.addEventListener('click', submitCloudProfile);
  $('#cloudPortalInput')?.addEventListener('keydown', (e) => { if (e.key === 'Enter') submitCloudProfile(); });
  $('#cloudClear')?.addEventListener('click', clearCloud);
  $('#cloudEnabledSwitch')?.addEventListener('change', (e) => {
    const next = Boolean(e.target.selected);
    if (state.cloud.locked) {
      e.target.selected = false;
      addLog('备用配置当前未开放', true);
      showToast('备用配置当前未开放', 'error');
      return;
    }
    if (next && state.cloud.count === 0) {
      e.target.selected = false; // 程序化复位会再次触发 change，下面的 guard 拦住
      addLog('尚未获取备用配置，无法开启', true);
      return;
    }
    if (next === state.cloud.enabled) return;
    if (next && state.chain.enabled) {
      e.target.selected = false; // 复位开关，否则界面显示"已开"但状态没变
      addLog('链式代理已启用，请先关闭链式代理再启用备用配置', true);
      showToast('请先关闭链式代理', 'error');
      return;
    }
    const prev = state.cloud.enabled;
    const el = e.target;
    state.cloud.enabled = next;
    persistSettings().then((saved) => {
      if (saved) return;
      // The helper rejected the write: leaving the switch on would show a
      // state the backend never accepted (and the poll does not re-sync this
      // field). Roll state, control and derived UI back together.
      state.cloud.enabled = prev;
      el.selected = prev;
      updateCloudUI();
    });
  });

  // Add whitelist entries
  $('#addCidr')?.addEventListener('click', addCidr);
  $('#cidrInput')?.addEventListener('keydown', (e) => { if (e.key === 'Enter') addCidr(); });

  // 链式代理子页：订阅导入/刷新（单按钮复用）、文件导入、清除、开关
  $('#chainImportUrl')?.addEventListener('click', submitChainUrl);
  $('#chainUrlInput')?.addEventListener('keydown', (e) => { if (e.key === 'Enter') submitChainUrl(); });
  $('#chainPickFile')?.addEventListener('click', () => $('#chainFileInput')?.click());
  $('#chainFileInput')?.addEventListener('change', importChainFromFile);
  $('#chainClear')?.addEventListener('click', openChainClearDialog);
  $('#chainEnabledSwitch')?.addEventListener('change', (e) => {
    const next = Boolean(e.target.selected);
    if (next && state.chain.count === 0) {
      e.target.selected = false; // 程序化复位会再次触发 change，下面的 guard 拦住
      addLog('尚未导入链式代理内容，无法开启', true);
      return;
    }
    // 两者改的是同一个出口，同时开会变成"到底走的哪条"不可解释
    if (next && cloudReady()) {
      e.target.selected = false;
      addLog('备用配置已启用，请先关闭备用配置再启用链式代理', true);
      showToast('请先关闭备用配置', 'error');
      return;
    }
    if (next === state.chain.enabled) return;
    const prev = state.chain.enabled;
    const el = e.target;
    state.chain.enabled = next;
    persistSettings().then((saved) => {
      if (saved) return;
      state.chain.enabled = prev;
      el.selected = prev;
      updateChainUI();
    });
  });

  // Developer mode — 打开前必须弹窗确认（取消/遮罩/Esc → 保持关闭）；
  // 关闭直接生效。落库与失败拨回统一走 applyDevMode。
  $('#devModeSwitch')?.addEventListener('change', (e) => {
    const next = e.target.selected;
    if (next === state.devMode) return; // 程序化复位会再次触发 change，忽略
    if (next) {
      e.target.selected = false; // 先拨回，确认通过后才真正开启
      openDevModeDialog();
      return;
    }
    applyDevMode(false);
  });

  // Auto-start with Windows — helper registers the ONLOGON task plus the
  // Task Manager marker entry (tray-only launch). Same contract as developer
  // mode: announce only after the helper confirmed, revert on failure.
  $('#autoStartSwitch')?.addEventListener('change', async (e) => {
    const next = e.target.selected;
    const previous = state.autoStart;
    state.autoStart = next;
    const saved = await persistSettings();
    if (!saved) {
      state.autoStart = previous;
      e.target.selected = previous;
      return;
    }
    addLog(next ? '已开启开机自启动' : '已关闭开机自启动');
  });

  // Silent start — with it on, every launch (autostart or manual) skips the
  // window and only shows the tray icon. Same revert-on-failure contract.
  $('#silentStartSwitch')?.addEventListener('change', async (e) => {
    const next = e.target.selected;
    const previous = state.silentStart;
    state.silentStart = next;
    const saved = await persistSettings();
    if (!saved) {
      state.silentStart = previous;
      e.target.selected = previous;
      return;
    }
    addLog(next ? '已开启静默启动' : '已关闭静默启动');
  });

  // 自动运行免流 —— 打开软件后自动尝试启动；网络未就绪时等待合适时机，
  // 确定性失败则自动弹出主窗口。与静默启动同样的回滚约定。
  $('#autoRunSwitch')?.addEventListener('change', async (e) => {
    const next = e.target.selected;
    const previous = state.autoRunProxy;
    state.autoRunProxy = next;
    const saved = await persistSettings();
    if (!saved) {
      state.autoRunProxy = previous;
      e.target.selected = previous;
      return;
    }
    if (next) {
      // 只保存设置，不立即启动：自动启动按需求发生在“软件被打开”时
      addLog('已开启自动运行免流（下次打开软件生效）');
      autoRun.done = false;
    } else {
      addLog('已关闭自动运行免流');
      disarmAutoRun();
      fabDone(); // 排队中的自动启动取消：按钮不留在「启动中…」
    }
  });

  // 快捷键 —— 启用后按 F6 打开主窗口，即使窗口正驻留托盘/静默启动。
  // 先让桌面壳注册/注销系统级热键（F6 被占用会失败），成功后再落盘；
  // 注册失败则回滚开关，UI 不声称一个没生效的状态。
  $('#hotkeySwitch')?.addEventListener('change', async (e) => {
    const next = e.target.selected;
    const previous = state.hotkeyEnabled;
    state.hotkeyEnabled = next;
    try {
      await tauriInvoke('hotkey_set', { enabled: next });
    } catch (err) {
      state.hotkeyEnabled = previous;
      e.target.selected = previous;
      addLog(`快捷键设置失败: ${err}`, true);
      return;
    }
    const saved = await persistSettings();
    if (!saved) {
      // 落盘失败 → 回滚热键注册与开关状态
      state.hotkeyEnabled = previous;
      e.target.selected = previous;
      tauriInvoke('hotkey_set', { enabled: previous });
      return;
    }
    addLog(next ? '已开启快捷键' : '已关闭快捷键');
  });

  // 共享移动热点 —— 运行中改动下次启动生效（notifyEffectiveNextStart 弹
  // 轻提醒）；保存失败拨回开关（回滚约定同静默启动）。
  $('#hotspotShareSwitch')?.addEventListener('change', async (e) => {
    const next = e.target.selected;
    const previous = state.hotspotShare;
    if (next === previous) return;
    state.hotspotShare = next;
    const saved = await persistSettings();
    if (!saved) {
      state.hotspotShare = previous;
      e.target.selected = previous;
      return;
    }
    addLog(next ? '已开启共享移动热点' : '已关闭共享移动热点');
    notifyEffectiveNextStart(saved);
  });

  // USB 共享（手机 VPN 经 adb reverse 走免流）—— 同热点共享：运行中改动
  // 下次启动生效；保存失败拨回开关。
  $('#usbShareSwitch')?.addEventListener('change', async (e) => {
    const next = e.target.selected;
    const previous = usbShareConfirmed !== null ? usbShareConfirmed : state.usbShare;
    if (next === previous) return;
    state.usbShare = next;
    const saved = await persistSettings();
    if (!saved) {
      state.usbShare = previous;
      e.target.selected = previous;
      return;
    }
    addLog(next ? '已开启 USB 共享（启动免流时建立 adb reverse 隧道）' : '已关闭 USB 共享');
    notifyEffectiveNextStart(saved);
  });

  $('#saveAdbPath')?.addEventListener('click', async () => {
    const input = $('#adbPathInput');
    const next = String(input?.value || '').trim();
    if (next === state.adbPath) {
      showToast('adb 路径未变化');
      return;
    }
    const previous = adbPathConfirmed !== null ? adbPathConfirmed : state.adbPath;
    state.adbPath = next;
    const saved = await persistSettings();
    if (!saved) {
      state.adbPath = previous;
      if (input) input.value = previous;
      return;
    }
    addLog(next ? `已保存 adb 路径: ${next}` : '已清空 adb 路径（自动探测）');
    showToast('adb 路径已保存');
  });

  $('#usbCopyLink')?.addEventListener('click', async () => {
    const link = state.usbInfo?.vlessLink || '';
    if (!link) return;
    try {
      await navigator.clipboard.writeText(link);
      showToast('VLESS 链接已复制');
    } catch (_) {
      addLog('复制失败，请直接在设置页选中链接文本手动复制（链接不在日志中显示）', true);
      return;
    }
    addLog('已复制 USB 共享 VLESS 链接，在手机 v2rayNG 中从剪贴板导入即可');
  });

  $('#usbSendLink')?.addEventListener('click', async () => {
    try {
      await api('/usb-share/send', { method: 'POST', body: JSON.stringify({ client: 'v2rayng' }) });
      showToast('已推送到手机，请在手机上确认导入');
      addLog('已通过 adb 把 VLESS 链接发送到手机 v2rayNG');
    } catch (e) {
      const message = e?.message || '发送失败';
      showToast(message, 'error');
      addLog('发送到 v2rayNG 失败: ' + message, true);
    }
  });

  // FlClash：先 adb reverse 一个配置订阅端口，再用 clash://install-config
  // 深链让 FlClash 拉取“MATCH→VLESS”的全量配置（不绕过国内流量）。
  $('#usbSendFlClash')?.addEventListener('click', async () => {
    try {
      await api('/usb-share/send', { method: 'POST', body: JSON.stringify({ client: 'flclash' }) });
      showToast('已在 FlClash 打开导入');
      addLog('已把 USB 共享配置推送到手机 FlClash，请在手机上确认导入并开启 VPN');
    } catch (e) {
      const message = e?.message || '发送失败';
      showToast(message, 'error');
      addLog('发送到 FlClash 失败: ' + message, true);
    }
  });

  // Dynamic color — seed from the wallpaper (system accent as fallback) via
  // the helper; persists in localStorage and applies immediately.
  $('#dynamicColorSwitch')?.addEventListener('change', async (e) => {
    state.dynamicColor = e.target.selected;
    try { localStorage.setItem('freev6-dynamic-color', state.dynamicColor ? '1' : '0'); } catch (_) {}
    if (state.dynamicColor) {
      await refreshDynamicColor(false);
    } else {
      state.dynamicSeed = null;
      withColorTransition(() => applyDynamicPalette());
      addLog('动态取色已关闭');
    }
  });

  // Pure black background (OLED) — surfaces go #000, dark themes only（渐变过渡）
  $('#pureBlackSwitch')?.addEventListener('change', (e) => {
    state.pureBlack = e.target.selected;
    try { localStorage.setItem('freev6-pure-black', state.pureBlack ? '1' : '0'); } catch (_) {}
    withColorTransition(() => applyPureBlack(state.pureBlack));
    addLog(state.pureBlack ? '已开启纯黑背景（深色主题下生效）' : '纯黑背景已关闭');
  });

  // Download core（设置页「核心」行，与启动拦截弹窗共用 downloadCore）
  $('#downloadCore')?.addEventListener('click', () => { downloadCore($('#downloadCore')); });

  // Register WARP（手动；首次使用的自动注册见 maybeAutoRegisterWarp）
  $('#registerWarp')?.addEventListener('click', () => { registerWarp(false); });
}

// CIDR (10.0.0.0/8) or bare domain (pku.edu.cn); the helper validates precisely
const CIDR_ENTRY_RE = /^[0-9A-Fa-f:.]+\/\d{1,3}$/;
const DOMAIN_ENTRY_RE = /^[A-Za-z0-9]([A-Za-z0-9-]*[A-Za-z0-9])?(\.[A-Za-z0-9]([A-Za-z0-9-]*[A-Za-z0-9])?)+$/;

function addCidr() {
  const input = $('#cidrInput');
  if (!input) return;
  const value = input.value.trim().toLowerCase();
  if (!value) return;
  const valid = value.includes('/')
    ? CIDR_ENTRY_RE.test(value)
    : DOMAIN_ENTRY_RE.test(value);
  if (!valid) {
    addLog(`无效网段或域名: ${value}`, true);
    return;
  }
  if (!state.cidrs.includes(value)) {
    state.cidrs.push(value);
    renderCidrs();
    persistSettings().then(notifyEffectiveNextStart);
    addLog(`添加条目: ${value}`);
  }
  input.value = '';
}

/* ── 色彩切换过渡（主题 / 动态取色 / 纯黑背景） ────────────── */

// View Transitions：旧画面保持不动、新画面淡入，两套颜色在屏上混合渐变，
// 而不是属性一改整屏硬切。连续切换时先 skip 上一个过渡避免排队；
// 不支持 startViewTransition 的环境（老 WebView）退化为直接切换。
let _colorVT = null;
function withColorTransition(fn) {
  if (typeof document.startViewTransition !== 'function') { fn(); return null; }
  if (_colorVT) { try { _colorVT.skipTransition(); } catch (_) {} _colorVT = null; }
  try {
    const t = document.startViewTransition(fn);
    _colorVT = t;
    // ready/finished 都可能因被 skip 而 reject（快速连续切换）——
    // 必须各自接住，否则会冒成 unhandledrejection
    t.ready?.catch(() => {});
    t.finished.then(() => { if (_colorVT === t) _colorVT = null; }, () => {});
    return t;
  } catch (_) { fn(); return null; }
}

function applyTheme(theme) {
  document.documentElement.setAttribute('data-theme', theme);
  try { localStorage.setItem('freev6-theme', theme); } catch (_) {}
  // The derived palette's lightness depends on dark vs light — re-derive
  if (state.dynamicColor && state.dynamicSeed) applyDynamicPalette();
  // 原生云母/亚克力材质的深浅必须跟着走：applyTheme 可能被
  // document.startViewTransition 推迟到快照之后执行，用独立 change 监听
  // 会在 data-theme 还没改时就读到旧的深浅值，导致窗口材质与 UI 相反。
  syncNativeVibrancy();
  // Listen for system changes when in system mode
  if (theme === 'system') {
    if (!systemThemeQuery) {
      systemThemeQuery = window.matchMedia('(prefers-color-scheme: light)');
      systemThemeQuery.addEventListener('change', () => {
        // CSS variables auto-switch via [data-theme="system"] + media query;
        // the derived palette needs a manual re-derive for the new scheme
        // （跟随时也走渐变，避免系统切换时硬跳）
        withColorTransition(() => applyDynamicPalette());
      });
    }
  }
}

function loadSavedTheme() {
  let saved = null;
  try { saved = localStorage.getItem('freev6-theme'); } catch (_) {}
  // Default to following the system color scheme when the user never picked one
  const theme = saved || 'system';
  applyTheme(theme);
  const select = $('#themeSelect');
  if (select) select.value = theme;
}

/* ── Appearance: dynamic color + OLED black ────────────────────── */

const DYNAMIC_PALETTE_VARS = [
  '--md-primary', '--md-on-primary', '--md-primary-container', '--md-on-primary-container',
  '--md-secondary', '--md-on-secondary', '--md-secondary-container', '--md-on-secondary-container',
  '--md-tertiary', '--md-on-tertiary', '--md-tertiary-container', '--md-on-tertiary-container',
];

// Pure colour maths lives in lib/palette.js (UMD) so node:test can cover it
// without a DOM. Only derivePalette is reachable from app code.
const PaletteLib = window.FreeV6Palette;

function derivePalette(seedHex, dark) { return PaletteLib.derivePalette(seedHex, dark); }

function isDarkTheme() {
  const theme = document.documentElement.getAttribute('data-theme');
  if (theme === 'light') return false;
  if (theme === 'dark') return true;
  return window.matchMedia('(prefers-color-scheme: dark)').matches;
}

// Material-You-ish palette is implemented in lib/palette.js; the wrapper at
// the top of this section keeps this file free of colour maths.

function applyDynamicPalette() {
  const root = document.documentElement;
  DYNAMIC_PALETTE_VARS.forEach(name => root.style.removeProperty(name));
  if (!state.dynamicColor || !state.dynamicSeed) return;
  const palette = derivePalette(state.dynamicSeed, isDarkTheme());
  if (!palette) return; // invalid seed (e.g. a short hex from a future helper)
  Object.keys(palette).forEach(name => root.style.setProperty(name, palette[name]));
}

async function refreshDynamicColor(silent = false) {
  if (!state.dynamicColor) return;
  try {
    const res = await api('/appearance');
    if (!res.color) {
      if (!silent) addLog('动态取色：壁纸与系统强调色均不可用', true);
      return;
    }
    state.dynamicSeed = res.color;
    // 后台静默刷新（初始化/断线重连）不动画；用户打开开关时走渐变过渡
    if (silent) applyDynamicPalette();
    else withColorTransition(() => applyDynamicPalette());
    if (!silent) {
      addLog(res.source === 'wallpaper'
        ? `动态取色已应用（壁纸主色 ${res.color}）`
        : `动态取色已应用（系统强调色 ${res.color}）`);
    }
  } catch (e) {
    if (!silent) addLog(`动态取色失败: ${e.message}`, true);
    // silent = background retry; the seed is fetched again on helper (re)connect
  }
}

function applyPureBlack(on) {
  if (on) document.documentElement.setAttribute('data-oled', '1');
  else document.documentElement.removeAttribute('data-oled');
}

function loadAppearancePrefs() {
  try {
    state.dynamicColor = localStorage.getItem('freev6-dynamic-color') === '1';
    state.pureBlack = localStorage.getItem('freev6-pure-black') === '1';
  } catch (_) {}
  applyPureBlack(state.pureBlack);
  if (state.dynamicColor) refreshDynamicColor(true); // helper may still be connecting
}

/* ── Appearance: liquid-glass background (液态玻璃主题) ─────────── */

const bgState = {
  mode: 'default',          // default | wallpaper | acrylic | mica
  wallpaper: null,          // data URL；null = 未设置
};

const BG_MODE_KEY = 'freev6-bg-mode';
const BG_WALLPAPER_KEY = 'freev6-wallpaper';

// 当前深浅色（亚克力/云母 dark 参数）
function bgIsDark() {
  const theme = document.documentElement.getAttribute('data-theme');
  if (theme === 'light') return false;
  if (theme === 'dark') return true;
  return window.matchMedia('(prefers-color-scheme: dark)').matches;
}

// 让原生窗口材质（mica/acrylic 的 dark 参数）与当前主题一致
function syncNativeVibrancy() {
  if (bgState.mode !== 'acrylic' && bgState.mode !== 'mica') return;
  tauriInvoke('set_background', { mode: bgState.mode, dark: bgIsDark() });
}

// 设置 <html data-bg-mode> 并调用 Rust 应用/清除窗口级效果
function setBgModeAttr(mode) {
  const root = document.documentElement;
  root.setAttribute('data-bg-mode', mode);
  // Single source of truth for the glass selectors: styles.css keys off
  // [data-glass], not the five scattered writes of data-bg-mode.
  root.toggleAttribute('data-glass', mode !== 'default');
}
async function applyBackgroundMode(mode, { persist = true } = {}) {
  if (mode === 'wallpaper' && !bgState.wallpaper) mode = 'default';
  bgState.mode = mode;
  setBgModeAttr(mode);
  if (persist) { try { localStorage.setItem(BG_MODE_KEY, mode); } catch (_) {} }
  const select = $('#bgModeSelect');
  if (select) select.value = mode;

  const dark = bgIsDark();
  try {
    const applied = await tauriInvoke('set_background', { mode, dark });
    if (mode === 'mica' && applied === 'acrylic') {
      // 云母不可用（Win10 或新版 Win11）→ 自动落到亚克力
      bgState.mode = 'acrylic';
      setBgModeAttr('acrylic');
      if (select) select.value = 'acrylic';
      if (persist) { try { localStorage.setItem(BG_MODE_KEY, 'acrylic'); } catch (_) {} }
      addLog('云母不可用，已自动降级为亚克力');
    } else if ((mode === 'acrylic' || mode === 'mica') && applied === 'default') {
      // 系统完全不支持 → 回退默认
      bgState.mode = 'default';
      setBgModeAttr('default');
      if (select) select.value = 'default';
      if (persist) { try { localStorage.setItem(BG_MODE_KEY, 'default'); } catch (_) {} }
      addLog('该背景效果在当前系统不可用', true);
    }
  } catch (e) {
    addLog(`背景模式切换失败: ${e}`, true);
    if (mode === 'acrylic' || mode === 'mica') {
      bgState.mode = 'default';
      setBgModeAttr('default');
      if (select) select.value = 'default';
      if (persist) { try { localStorage.setItem(BG_MODE_KEY, 'default'); } catch (_) {} }
    }
  }
}

// 压缩图片为 ≤2560px 的 JPEG data URL（控制 localStorage 体积）
function compressWallpaper(file) {
  return new Promise((resolve, reject) => {
    // A wallpaper is decoded fully before it is downscaled. Cap both the file
    // and the decoded pixel count; a 10000x10000 PNG otherwise blocks the
    // renderer for seconds and pins ~400MB.
    if (file.size > 20 * 1024 * 1024) {
      reject(new Error('图片过大（上限 20 MB）'));
      return;
    }
    const url = URL.createObjectURL(file);
    const img = new Image();
    img.onload = () => {
      URL.revokeObjectURL(url);
      if (img.naturalWidth * img.naturalHeight > 4e7) {
        reject(new Error('图片分辨率过高（上限 4000 万像素）'));
        return;
      }
      const MAX = 2560;
      let { width, height } = img;
      if (width > MAX || height > MAX) {
        const scale = Math.min(MAX / width, MAX / height);
        width = Math.round(width * scale);
        height = Math.round(height * scale);
      }
      const canvas = document.createElement('canvas');
      canvas.width = width;
      canvas.height = height;
      canvas.getContext('2d').drawImage(img, 0, 0, width, height);
      resolve(canvas.toDataURL('image/jpeg', 0.85));
    };
    img.onerror = () => { URL.revokeObjectURL(url); reject(new Error('图片读取失败')); };
    img.src = url;
  });
}

function applyWallpaper(dataUrl) {
  bgState.wallpaper = dataUrl;
  const imgEl = $('#bgImage');
  if (imgEl) imgEl.src = dataUrl;
  try {
    localStorage.setItem(BG_WALLPAPER_KEY, dataUrl);
  } catch (_) {
    addLog('壁纸过大，仅本次生效（无法持久化）', true);
  }
  const clearBtn = $('#clearWallpaperBtn');
  if (clearBtn) clearBtn.hidden = false;
  applyBackgroundMode('wallpaper');
}

function clearWallpaper() {
  bgState.wallpaper = null;
  const imgEl = $('#bgImage');
  if (imgEl) imgEl.removeAttribute('src');
  try { localStorage.removeItem(BG_WALLPAPER_KEY); } catch (_) {}
  const clearBtn = $('#clearWallpaperBtn');
  if (clearBtn) clearBtn.hidden = true;
  if (bgState.mode === 'wallpaper') applyBackgroundMode('default');
}

// 玻璃开关兼容 md-switch API：.selected 属性 + click 派发 change，
// 现有 app.js 的开关接线（读 .selected / 写 .selected / 监听 change）零改动。
function setupGlassSwitches() {
  $$('.glass-switch').forEach((btn) => {
    if (btn._gsInit) return;
    btn._gsInit = true;
    Object.defineProperty(btn, 'selected', {
      configurable: true,
      get() { return btn.getAttribute('aria-checked') === 'true'; },
      set(v) { btn.setAttribute('aria-checked', v ? 'true' : 'false'); },
    });
    btn.addEventListener('click', () => {
      btn.selected = !btn.selected;
      btn.dispatchEvent(new Event('change'));
    });
  });
}

function loadBackgroundPrefs() {
  try {
    bgState.mode = localStorage.getItem(BG_MODE_KEY) || 'default';
    bgState.wallpaper = localStorage.getItem(BG_WALLPAPER_KEY);
  } catch (_) {}
  if (!['default', 'wallpaper', 'acrylic', 'mica'].includes(bgState.mode)) {
    bgState.mode = 'default';
  }
  if (bgState.mode === 'wallpaper' && !bgState.wallpaper) bgState.mode = 'default';

  if (bgState.wallpaper) {
    const imgEl = $('#bgImage');
    if (imgEl) imgEl.src = bgState.wallpaper;
    const clearBtn = $('#clearWallpaperBtn');
    if (clearBtn) clearBtn.hidden = false;
  }
  const select = $('#bgModeSelect');
  if (select) select.value = bgState.mode;

  setBgModeAttr(bgState.mode);
  applyBackgroundMode(bgState.mode, { persist: false });
}

function wireBackgroundEvents() {
  $('#bgModeSelect')?.addEventListener('change', (e) => {
    const mode = e.target.value;
    if (mode === 'wallpaper' && !bgState.wallpaper) {
      const select = $('#bgModeSelect');
      if (select) select.value = bgState.mode;
      $('#wallpaperFileInput')?.click();
      addLog('请选择一张图片作为壁纸');
      return;
    }
    applyBackgroundMode(mode);
    addLog(`切换背景模式: ${mode}`);
  });

  $('#wallpaperItem')?.addEventListener('click', () => $('#wallpaperFileInput')?.click());
  $('#clearWallpaperBtn')?.addEventListener('click', (e) => {
    e.stopPropagation();
    clearWallpaper();
    addLog('已清除壁纸');
  });
  $('#wallpaperFileInput')?.addEventListener('change', async (e) => {
    const file = e.target.files && e.target.files[0];
    e.target.value = ''; // 允许重复选同一张图
    if (!file) return;
    if (!file.type.startsWith('image/')) { addLog('请选择图片文件', true); return; }
    try {
      const dataUrl = await compressWallpaper(file);
      applyWallpaper(dataUrl);
      addLog('壁纸已应用');
    } catch (err) {
      addLog(`壁纸设置失败: ${err.message}`, true);
    }
  });

  // 显式切换主题由 applyTheme -> syncNativeVibrancy 负责（顺序可控）；
  // 这里只兜「跟随系统」时系统深浅变化（data-theme 不变，只有 CSS 媒体查询生效）
  window.matchMedia('(prefers-color-scheme: dark)')?.addEventListener?.('change', syncNativeVibrancy);
}

/* ── Window Controls (immersive titlebar) ─────────────────────── */

// Host bridge lives in lib/host.js; app code never touches __TAURI__ directly.
const Host = window.FreeV6Host;
const tauriInvoke = (cmd, args) => Host.invoke(cmd, args);

function wireTitlebar() {
  const bar = $('#titlebar');
  if (!bar) return;
  const maxIcon = $('#winMaximizeIcon');
  const setMaxIcon = (maximized) => {
    // 还原态用内联 SVG，最大化态仍是字体里的 crop_square
    if (maxIcon) maxIcon.innerHTML = maximized ? ICON_RESTORE : 'crop_square';
  };
  const refreshMax = () => tauriInvoke('window_maximized').then(setMaxIcon);
  refreshMax();

  $('#winMinimize')?.addEventListener('click', () => tauriInvoke('window_minimize'));
  $('#winMaximize')?.addEventListener('click', () =>
    tauriInvoke('window_toggle_maximize').then(setMaxIcon));
  $('#winClose')?.addEventListener('click', () => tauriInvoke('window_close'));
  // Re-sync when the state may have changed elsewhere (e.g. Win+Arrow snap)
  $('#winMaximize')?.addEventListener('mouseenter', refreshMax);

  // Drag anywhere on the bar (except buttons) to move; double-click toggles maximize
  bar.addEventListener('mousedown', (e) => {
    if (e.button !== 0) return;
    if (e.target.closest('.window-controls')) return;
    tauriInvoke('window_start_dragging');
  });
  bar.addEventListener('dblclick', (e) => {
    if (e.target.closest('.window-controls')) return;
    tauriInvoke('window_toggle_maximize').then(setMaxIcon);
  });
}

/* ── Init ─────────────────────────────────────────────────────── */

// Settings-only Material components are split into material-settings.js so the
// first-screen upgrade batch stays small. Preload them once the initial frame
// has painted; showView('settings') also triggers it as a backstop.
function preloadSettingsComponents() {
  if (preloadSettingsComponents._done) return;
  preloadSettingsComponents._done = true;
  import('./material-settings.js').catch(() => {});
}

function init() {
  // B1：宿主窗口真实活跃态（静默启动/初始隐藏时 WebView2 仍按可见渲染）。
  // 浏览器预览/无宿主时命令不可用，保持默认 true。invoke 返回前若已有更新的
  // __freev6SetActive 回调（窗口刚恢复/隐藏），旧快照必须丢弃，不能覆盖它。
  const activeGenAtInit = activeStateGen;
  tauriInvoke('window_is_active')
    .then((active) => {
      if (activeStateGen !== activeGenAtInit) return;
      if (typeof active === 'boolean') state.pageActive = active;
    })
    .catch(() => { /* 宿主未就绪：保持默认 true */ });
  installErrorReporting();
  setupGlassSwitches(); // 先给玻璃开关挂 .selected 兼容，再让各 wiring 读写
  loadSavedTheme();
  loadAppearancePrefs();
  loadBackgroundPrefs();
  loadTrafficStats();
  wireTitlebar();
  wireEvents();
  wireProxyEvents();
  wireSettingsEvents();
  wireBackgroundEvents();
  installDialogKeyboard();
  ['#wallpaperItem', '#cidrSettingItem', '#chainSettingItem', '#cloudSettingItem', '#usbShareItem',
    '#resetSettingsItem', '#readmeItem', '#feedbackItem', '#githubItem']
    .forEach(sel => makeButtonLike($(sel)));
  renderLogs();
  initChart();
  refreshBackendState();
  // 备用配置默认 fail-closed：入口先按锁定态渲染，公告拉到后再解锁。
  updateCloudUI();

  // 公告 / 软件更新 / 内核更新：同一批远程检查，同一个时机触发。三个都是
  // 一次轻量请求、失败都静默，分成三个定时器只会让"什么时候该查"变得难追。
  setTimeout(() => {
    ensureNoticeChecked();
    checkForUpdate();
    ensureCoreChecked();
  }, 1200);

  // Show proxy FAB on initial dashboard view
  $('#proxyToggle')?.classList.add('visible');

  // 首次启动显示欢迎引导（已同意过，或未带强制参数时不显示）
  if (guideForced() || !guideSeen()) setTimeout(openGuide, 400);

  // pollStatus 本身做一次完整的状态同步（/status + /runtime）；外面再包一层
  // 单飞，保证同一时刻只有一份在飞。
  pollStatusSingle = createSingleFlight(pollStatus);
  setInterval(pollStatusSingle, 3000);
  setInterval(pollTraffic, 1000);
  setInterval(pollProxiesTick, 5000);
  refreshMemorySingle();
  setInterval(refreshMemorySingle, MEMORY_REFRESH_MS);

  // 自动运行免流：网络恢复后立即重试（离线期间按间隔静默等待）
  window.addEventListener('online', () => {
    if (!autoRun.armed) return;
    autoRun.tries = 0;
    autoRun.offlineTries = 0;
    autoRun.lastWhy = '';
    addLog('网络已恢复，重新尝试自动启动免流');
    scheduleAutoRun(600);
  });

  // Hidden polls early-return above; on return to the foreground refresh once
  // instead of waiting up to a full interval (traffic is 1s, status 3s).
  // R4-6：节流到每 500ms 最多一次刷新——WebView2 可能高频抖动可见性
  // （实测环境 ~30Hz），不节流的话这里就是 ~90 req/s 的请求风暴。
  let lastVisibilityRefresh = 0;
  document.addEventListener('visibilitychange', () => {
    if (document.hidden) return;
    // B1：宿主已判为不活跃（托盘隐藏/静默启动）时，WebView2 的可见性抖动不能
    // 把轮询重新拉起来；恢复由 Rust 的 __freev6SetActive(true) 统一补刷。
    // 最小化保持 pageActive=true，轮询不中断。
    if (state.pageActive === false) return;
    const now = Date.now();
    if (now - lastVisibilityRefresh < 500) return;
    lastVisibilityRefresh = now;
    pollStatusSingle();
    pollTraffic(true);
    refreshMemorySingle();
    if (state.activeView === 'proxies') {
      fetchProxies();
      maybeRunPendingAutoDelay();
    }
  });

  if ('requestIdleCallback' in window) {
    window.requestIdleCallback(preloadSettingsComponents, { timeout: 2000 });
  } else {
    setTimeout(preloadSettingsComponents, 600);
  }
}

document.addEventListener('DOMContentLoaded', init);
