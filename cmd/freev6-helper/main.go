package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/yourname/freev6/internal/backgroundjob"
	"github.com/yourname/freev6/internal/fsutil"
	"github.com/yourname/freev6/internal/mihomo"
	"github.com/yourname/freev6/internal/network"
	"github.com/yourname/freev6/internal/usbshare"
	"github.com/yourname/freev6/internal/warp"
)

const defaultListenAddress = "127.0.0.1:13335"

// listenAddress honours FREEV6_API_PORT — the desktop shell reserves a free
// port per launch and passes it down, so a leftover helper (or any other
// program) can never make the new helper fail to bind. Without the variable
// (manual `go run`, older shell) it falls back to the historical fixed port.
func listenAddress() string {
	raw := strings.TrimSpace(os.Getenv("FREEV6_API_PORT"))
	if raw == "" {
		return defaultListenAddress
	}
	port, err := strconv.Atoi(raw)
	if err != nil || port <= 0 || port > 65535 {
		fmt.Fprintf(os.Stderr, "helper: ignoring invalid FREEV6_API_PORT %q\n", raw)
		return defaultListenAddress
	}
	return net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
}

// icsOpTimeout 覆盖 WinRT tethering 异步操作的最坏情况（Stop/Start 各
// 最多 Wait-Op 60s），正常几百毫秒完成；探测单独给短超时。
const (
	icsOpTimeout     = 120 * time.Second
	icsDetectTimeout = 30 * time.Second
	// icsRecoverTimeout 是「切换失败后把热点拉回原上游」以及「失败回滚」的
	// 独立预算。这两步都发生在切换之后，绝不能复用 icsOpTimeout 那个 ctx：
	// 切换失败往往就是它已经超时，复用等于立刻放弃、什么都不做。
	// 脚本最坏情况 = 停等 8s + 起等 15s + PowerShell 启动，60s 足够。
	icsRecoverTimeout = 60 * time.Second

	// tunCleanupTimeout 是删除残留 TUN 默认路由的预算。实测本机四条 netsh
	// 合计约 0.4s；3s 足够，又不会让停止/启动多等太久。
	tunCleanupTimeout = 3 * time.Second
)

var (
	// settingsPutWaitBudget 是交互式设置保存排在另一笔非重放事务后面时
	// 最多等待的时间，必须明显小于前端 /settings 的 10s 默认截止
	// （web/lib/api-timeouts.js DEFAULT_TIMEOUT_MS），让 busy 响应先于客户端
	// 超时到达；超时后请求不会再在后台继续落盘或动任务计划。
	settingsPutWaitBudget = 8 * time.Second
	// settingsPutPollInterval 是等待 settingsPutMu 时的重试间隔。设置保存
	// 是低频操作，毫秒级轮询换来请求取消/重放状态的及时响应。
	settingsPutPollInterval = 5 * time.Millisecond
	// settingsPutWaitHook, when non-nil, runs once when a settings transaction
	// reaches the settingsPutMu wait boundary: the startup replay just before
	// Lock, and an interactive save after its immediate checks have passed and
	// it is about to enter the bounded poll loop. Tests use it to synchronize
	// with that boundary deterministically; production leaves it nil.
	settingsPutWaitHook func()

	errSettingsReplayBusy    = errors.New("正在应用开机自启设置，请稍后重试")
	errSettingsSaveBusy      = errors.New("其他设置正在保存，请稍后重试")
	errSettingsRequestCancel = errors.New("请求已取消，设置未保存")
)

// acquireSettingsPutLock 为一次交互式设置写入（PUT /settings、reset）取得
// settingsPutMu，返回释放函数。三种失败都不产生任何副作用：
//   - 请求在拿到锁时或等待期间已取消（客户端断开/超时）→ 请求取消错误；
//   - 启动自启重放正在排队或持锁 → 立即返回重放 busy，不让 schtasks/reg
//     的预算把保存拖过前端截止时间；
//   - 排在另一笔普通保存后超过 settingsPutWaitBudget → 返回保存 busy。
//
// 取得锁之后、返回之前再查一次 ctx：即使取消恰好与 TryLock 成功同时发生，
// 也不会开始自启副作用或写入设置。
func (h *helper) acquireSettingsPutLock(ctx context.Context) (func(), error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if h.settingsPutMu.TryLock() {
		if ctx.Err() != nil {
			h.settingsPutMu.Unlock()
			return nil, errSettingsRequestCancel
		}
		return h.settingsPutMu.Unlock, nil
	}
	if ctx.Err() != nil {
		return nil, errSettingsRequestCancel
	}
	if h.settingsReplayActive.Load() {
		return nil, errSettingsReplayBusy
	}
	deadline := time.NewTimer(settingsPutWaitBudget)
	defer deadline.Stop()
	ticker := time.NewTicker(settingsPutPollInterval)
	defer ticker.Stop()
	if settingsPutWaitHook != nil {
		settingsPutWaitHook()
	}
	for {
		select {
		case <-ctx.Done():
			return nil, errSettingsRequestCancel
		case <-deadline.C:
			return nil, errSettingsSaveBusy
		case <-ticker.C:
			if ctx.Err() != nil {
				return nil, errSettingsRequestCancel
			}
			if h.settingsReplayActive.Load() {
				return nil, errSettingsReplayBusy
			}
			if h.settingsPutMu.TryLock() {
				if ctx.Err() != nil {
					h.settingsPutMu.Unlock()
					return nil, errSettingsRequestCancel
				}
				return h.settingsPutMu.Unlock, nil
			}
		}
	}
}

// writeSettingsPutLockError 把加锁失败转成明确的中文错误响应：busy 用 503
// 加机器可读 code，前端据此提示稍后重试；取消的请求同样不继续执行。
func writeSettingsPutLockError(writer http.ResponseWriter, err error) {
	code := "settings-lock-failed"
	switch {
	case errors.Is(err, errSettingsReplayBusy):
		code = "autostart-busy"
	case errors.Is(err, errSettingsSaveBusy):
		code = "settings-busy"
	case errors.Is(err, errSettingsRequestCancel):
		code = "request-canceled"
	}
	if code == "autostart-busy" || code == "settings-busy" {
		writer.Header().Set("Retry-After", "1")
	}
	writeJSON(writer, http.StatusServiceUnavailable, map[string]string{"error": err.Error(), "code": code})
}

type helper struct {
	root string
	mu   sync.Mutex
	// apiPort 是本次进程真正绑定成功的 API 端口（由 Serve 前的监听器写入）。
	// 预留端口绑定失败回退到系统分配端口后，它与 FREEV6_API_PORT 不同；USB
	// 共享的 adb reverse 目标必须用它，否则手机连的是没人在听的预留端口。
	// 只在启动时、开始服务前写一次，之后只读，无需加锁。
	apiPort int
	// server 是本地 API 服务器，shutdown 端点用它做有界 Shutdown（不能从
	// handler 里同步调用，所以 handler 只负责调度，见 exitAfterShutdown）。
	server *http.Server
	// settingsMu serializes settings.json read-modify-write transactions across
	// the handlers that write it (settings PUT, chain/cloud import, proxy
	// start, reset). Reads stay lock-free: the atomic write guarantees a reader
	// never observes a partial file.
	settingsMu sync.Mutex
	// configMu serializes "write a content file, then flip the setting that
	// points at it" transactions (chain proxy / cloud profile), including the
	// check that the other mode is off.
	//
	// 锁序固定为 settingsPutMu → configMu → settingsMu。反向（持 settingsMu
	// 再取另一把）会死锁：updateSettings 在持 settingsMu 时调 fn，而 fn 里若
	// 取 configMu，另一条导入路径正持 configMu 等 settingsMu。新增代码不得
	// 破坏这个方向。
	configMu sync.Mutex
	// settingsPutMu 把"保存设置"整段串行化：阶段 1 判断（要不要动自启）、
	// 阶段 2 副作用（schtasks/reg，最长 15s）、阶段 3 写入，必须属于同一个
	// 事务。副作用移出 settingsMu 是为了不卡住导入与启动，但没有这把锁时
	// 两个 PUT /settings（或一个 reset）会在中间插进来：阶段 1 的判断会对
	// 不上文件，阶段 3 也会覆盖对方的写入。reset 的整段（含撤销自启）与
	// 启动时的后台自启重放也持这把锁，所有任务计划写入互斥。
	//
	// 交互式写入（PUT /settings、reset）不直接用 Lock 无限等：统一走
	// acquireSettingsPutLock，有界等待并响应请求取消；自启重放占锁期间
	// 立即返回明确的 busy（见 settingsReplayActive），避免前端 10s 截止后
	// 报超时、后端却仍在之后动任务计划并落盘。
	settingsPutMu sync.Mutex
	// settingsReplayActive 标记启动自启重放正在排队/持有 settingsPutMu。
	// 重放在锁内读设置、跑 schtasks/reg，耗时上限高于前端 /settings 的
	// 10s 截止；交互式保存看到它就直接回 503 autostart-busy，不排在后面
	// 等到超时。只在重放持有锁前后置位/清除（清除发生在 Unlock 之前）。
	settingsReplayActive atomic.Bool
	// lastStop 是最近一次停止免流完成的时刻（UnixNano）。IPv6 前置检查用它
	// 判断要不要重试：TUN 拆除后的几秒里出站必然失败，其余时候一轮定论。
	lastStop atomic.Int64
	// replayMu/replayWG/replayClosed 跟踪启动自启重放 goroutine：退出路径
	// 先关闭调度闸门再有界等待在途重放，避免 applyAutoStart 在
	// 「建任务」与「写 Run 标记」之间被 os.Exit 截断。
	replayMu     sync.Mutex
	replayWG     sync.WaitGroup
	replayClosed bool
	// usbMu protects usbState (the latest USB sharing tunnel outcome shown by
	// /status) and serializes the persisted USB reverse-mapping ownership file.
	usbMu    sync.Mutex
	usbState usbShareState
}

type settings struct {
	Mode        string   `json:"mode"`
	CampusCIDRs []string `json:"campusCidrs"`
	Blacklist   []string `json:"blacklist"`
	DevMode     bool     `json:"devMode"`
	AutoStart   bool     `json:"autoStart"`
	SilentStart bool     `json:"silentStart"`
	// 自动运行免流（设置 → 通用）：打开软件后由前端自动尝试启动免流，
	// 开机自启动时等到网络恢复等合适时机再试；默认关闭。
	AutoRunProxy bool `json:"autoRunProxy"`
	// 快捷键（设置 → 通用）：启用后按 F6 由桌面壳弹出主窗口，即使窗口
	// 处于托盘驻留/静默启动状态；默认关闭。
	HotkeyEnabled bool `json:"hotkeyEnabled"`
	// 共享移动热点（设置 → 通用）：启动免流时把 Windows 移动热点的上游
	// 切到 FreeV6 TUN（ICS 拓扑切换），热点设备走电脑的代理出口，
	// 停止免流自动还原；默认关闭。
	HotspotShare bool `json:"hotspotShare"`
	// USB 共享（设置 → 通用）：启动免流时渲染 VLESS 入站，并经 adb reverse
	// 暴露给 USB 连接的手机（v2rayNG / FlClash 等），手机全部流量走电脑
	// 免流；停止免流时移除端口转发；默认关闭。
	USBShare bool `json:"usbShare"`
	// ADBPath 是可选 adb.exe 路径；空串表示自动探测（PATH / 常见 SDK 目录）。
	ADBPath string `json:"adbPath"`
	// USBShareUUID 是 VLESS 入站的用户 UUID：首次启用时生成并持久化；
	// GUI 不携带此键（省略即保留）。
	USBShareUUID string `json:"usbShareUuid"`
	// 链式代理（设置 → 核心）：来源与开关由 /api/v1/chain-proxy 端点维护。
	// GUI 的 settings PUT 不携带这些键 —— 必须「省略即保留」，否则每次
	// 保存设置都会悄悄关掉链式、把出口切回裸 WARP。
	ChainEnabled    bool   `json:"chainEnabled"`
	ChainSourceType string `json:"chainSourceType"`
	ChainSourceURL  string `json:"chainSourceUrl"`
	// 备用配置（设置 → 核心）：来源与更新时间由 /api/v1/cloud-config 端点
	// 维护，开关由 GUI 主 PUT 携带。与链式代理同理「省略即保留」，否则
	// 一次普通保存就会把学生刚取到的配置悄悄关掉、退回裸 WARP 出口。
	CloudEnabled   bool   `json:"cloudEnabled"`
	CloudSourceURL string `json:"cloudSourceUrl"`
	CloudUpdatedAt string `json:"cloudUpdatedAt"`
	// PortalHost 是校园网登录页地址（学生只输一次，之后用来派生入口）。
	// 存的是归一化后的裸 host，不是派生的完整入口。
	PortalHost string `json:"portalHost"`
}

type proxyRequest struct {
	Mode        string   `json:"mode"`
	CampusCIDRs []string `json:"campusCidrs"`
	DevMode     bool     `json:"devMode"`
}

type registerRequest struct {
	Name string `json:"name"`
}

func defaultCampusCIDRs() []string {
	return []string{"edu.cn"}
}

func defaultSettings() settings {
	return settings{Mode: mihomo.ModeRule, CampusCIDRs: defaultCampusCIDRs(), Blacklist: []string{}}
}

func main() {
	// Route-cleanup failures land in helper.log (this process's stderr) instead
	// of being swallowed.
	network.RouteCleanupLog = os.Stderr
	// Task Manager's Startup tab runs the HKCU Run marker (helper --autostart)
	// at logon; the real launch is the "FreeV6 Autostart" logon task. Exit
	// before binding the API port so the marker never collides with the helper
	// the desktop app spawns.
	if len(os.Args) > 1 && os.Args[1] == "--autostart" {
		return
	}
	root := executableRoot()
	// Pre-listen stages are timed individually so helper.log answers "why did
	// the API take long to come up": job/geodata/rulesets/autostart. Prune and
	// cleanup are optional disk hygiene and run after the listener is bound
	// (see runStartupMaintenance) so a slow first touch (Defender/cold disk)
	// cannot delay /status readiness any more.
	startupStarted := time.Now()
	stageMark := startupStarted
	var startupStages [5]time.Duration
	lap := func(slot int) {
		now := time.Now()
		startupStages[slot] = now.Sub(stageMark)
		stageMark = now
	}
	// 进程树诊断进 helper.log（与 RouteCleanupLog 同一套约定）。
	mihomo.ProcessLog = os.Stderr
	// Job 必须在任何子进程之前创建：helper 自加入后，之后派生的核心、
	// powershell 等自动成为成员，helper 消失时一起退出。
	if err := mihomo.InitProcessJob(); err != nil {
		fmt.Fprintf(os.Stderr, "helper: process job unavailable: %v\n", err)
	}
	lap(0) // job
	h := &helper{root: root}
	// 旧版本预置的地理数据（geosite/geoip/mmdb，合计约 27MB）已经没有引用，
	// 静默清掉；删不掉的（被占用）下次启动再试。
	if removed := mihomo.RemoveLegacyGeodata(root); len(removed) > 0 {
		fmt.Fprintf(os.Stderr, "helper: removed legacy geodata: %v\n", removed)
	}
	lap(1) // geodata
	// 规则集缓存：列表换过之后旧文件不会自己消失，且"序号复用"会让它被
	// 误当成新列表加载。现在 provider 用语义名做文件名，不认识的都清掉。
	if removed := mihomo.RemoveStaleRuleSetFiles(root); len(removed) > 0 {
		fmt.Fprintf(os.Stderr, "helper: removed stale rule sets: %v\n", removed)
	}
	lap(2) // rulesets
	// Re-apply the autostart pieces while the switch is on: refresh the task's
	// exe path after updates move the install directory and rewrite the Task
	// Manager marker entry (migrating old builds' direct-exe form). Task
	// Manager's own enable/disable state is left untouched.
	//
	// 重放（schtasks + reg）不再挡在 listen 前面：这里只读一次设置决定要不要
	// 排队，真正的 applyAutoStart 在监听建立后的 goroutine 里执行
	// （reapplyAutoStartOnStartup）。autoStart 开启时每次启动都要跑子进程，
	// 域控机/安全软件拦截下能拖出 3–6 s 的启动 lag。
	autoStartPending := false
	if current, err := h.loadSettings(); err == nil && current.AutoStart {
		autoStartPending = true
	}
	lap(3) // autostart（仅设置检查；重放已后台化）
	// One line with the pre-listen stage breakdown; the shell timestamps it in
	// helper.log like every other helper stderr line. prune+cleanup run after
	// listen and are reported separately (startup background ...).
	fmt.Fprintf(os.Stderr, "helper: startup stages job=%v geodata=%v rulesets=%v autostart=%v total=%v (prune+cleanup deferred)\n",
		startupStages[0].Round(time.Millisecond), startupStages[1].Round(time.Millisecond),
		startupStages[2].Round(time.Millisecond), startupStages[3].Round(time.Millisecond),
		time.Since(startupStarted).Round(time.Millisecond))
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/status", h.status)
	mux.HandleFunc("/api/v1/runtime", h.runtime)
	mux.HandleFunc("/api/v1/runtime/check", h.runtimeCheck)
	mux.HandleFunc("/api/v1/appearance", h.appearance)
	mux.HandleFunc("/api/v1/runtime/download", h.downloadRuntime)
	mux.HandleFunc("/api/v1/runtime/download/progress", h.runtimeDownloadProgress)
	mux.HandleFunc("/api/v1/settings", h.settings)
	mux.HandleFunc("/api/v1/settings/reset", h.resetSettings)
	mux.HandleFunc("/api/v1/proxy/start", h.startProxy)
	mux.HandleFunc("/api/v1/proxy/stop", h.stopProxy)
	mux.HandleFunc("/api/v1/shutdown", h.shutdown)
	mux.HandleFunc("/api/v1/warp/register", h.registerWarp)
	mux.HandleFunc("/api/v1/update/download", h.updateDownload)
	mux.HandleFunc("/api/v1/update/progress", h.updateProgress)
	mux.HandleFunc("/api/v1/update/latest", h.updateLatest)
	mux.HandleFunc("/api/v1/notice", h.notice)
	mux.HandleFunc("/api/v1/ipv6/probe", h.ipv6Probe)
	mux.HandleFunc("/api/v1/chain-proxy", h.chainProxy)
	mux.HandleFunc("/api/v1/cloud-config", h.cloudConfig)
	mux.HandleFunc("/api/v1/usb-share/send", h.sendUSBShare)
	mux.HandleFunc("/api/v1/usb-share/clash.yaml", h.usbClashProfile)
	// Per-launch bearer token minted by the desktop shell: without it the
	// helper must not serve an unauthenticated loopback API (any browser
	// page could drive proxy start/stop and settings otherwise).
	apiToken := os.Getenv("FREEV6_API_TOKEN")
	if apiToken == "" {
		fmt.Fprintln(os.Stderr, "helper: FREEV6_API_TOKEN is not set; all API requests will be rejected")
	}
	addr := listenAddress()
	server := &http.Server{
		Addr:              addr,
		Handler:           withCORS(guardLocalOnly(requireAuth(apiToken, mux, "/api/v1/usb-share/clash.yaml"))),
		ReadHeaderTimeout: 5 * time.Second,
		// ReadTimeout bounds how long a request may dribble its body, so a slow
		// client cannot pin a handler goroutine (or the proxy start/stop lock)
		// indefinitely. WriteTimeout stays 0: proxy start/stop legitimately runs
		// for minutes. IdleTimeout only reaps idle keep-alive connections.
		ReadTimeout: 30 * time.Second,
		IdleTimeout: 120 * time.Second,
	}
	// Bind with orphan takeover: killing the desktop via Task Manager leaves
	// its helper child alive (Windows doesn't cascade-kill), and that orphan
	// otherwise keeps our address busy forever — every relaunch died on the
	// bind error. The shell now hands out a free port per launch, so this is
	// the second line of defence rather than the only one.
	//
	// 预留端口在「shell 选中 → helper 绑定」之间仍可能被系统排除段/其它进程
	// 抢走（现场 1/41 次 WSAEACCES）。此时不再退出整个 App：退回系统新分配的
	// 回环端口；实际端口由随后的 stderr `starting ... api=` 行自报给壳（可信
	// 握手），state/helper.port 只作诊断提示。
	h.server = server
	// 桌面壳被强杀/崩溃时，helper 自己把会话停干净再退出（旧壳不传这个 env，
	// 监视不启用，行为与之前一致）。
	watchParent(h.shutdownFromParent)
	requestedAddr := addr
	listener, fallbackUsed, err := listenWithFallback(requestedAddr)
	if err != nil {
		fmt.Fprintf(os.Stderr, "helper: %v\n", err)
		os.Exit(1)
	}
	addr = listener.Addr().String()
	server.Addr = addr
	if tcpAddr, ok := listener.Addr().(*net.TCPAddr); ok {
		h.apiPort = tcpAddr.Port
	}
	if fallbackUsed {
		fmt.Fprintf(os.Stderr, "helper: listen fallback to %s (requested %s unavailable)\n", addr, requestedAddr)
	}
	// state/helper.port 只是可选诊断提示，失败仅记日志继续：真正的端口由
	// 下面紧接着打印的 `helper: starting ... api=` 行经 stderr 事件流自报给壳
	// （可信握手）。诊断文件写失败（只读/被目录占位/ACL）绝不能把已经绑定
	// 成功、壳也能连上的 helper 拖死。
	publishHelperPort(filepath.Join(root, "state"), listener)
	// 会话起点：shell 会把这行带上时间戳写进 helper.log，排障时每个会话有
	// 可辨认的起点（root/端口/与 shell 的对应关系都在这一行里）。
	fmt.Fprintf(os.Stderr, "helper: starting root=%s api=%s pid=%d\n", root, addr, os.Getpid())
	// Optional disk hygiene after the API is reachable: stale core rollback
	// copies (38MB each) and interrupted download leftovers. Runs in its own
	// goroutine so the listener is not delayed by a slow filesystem/AV scan.
	go h.runStartupMaintenance()
	if autoStartPending {
		h.startAutoStartReapply()
	}
	if err := server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
		panic(err)
	}
}

// runStartupMaintenance performs the optional post-listen cleanup:
//   - prune stale core rollback copies once the active core has been verified
//     (the R3-8 cleanup for interrupted update leftovers runs alongside);
//   - [R3-8] remove stale .incoming-*/tmp geodata/core download artifacts.
//
// Both are idempotent and best-effort: failures only cost disk space. Timing is
// logged separately so helper.log can prove startup readiness no longer waits
// for them.
func (h *helper) runStartupMaintenance() {
	started := time.Now()
	cleanupStart := time.Now()
	cleanupStartupArtifacts(h.root)
	cleanupDur := time.Since(cleanupStart)
	// Prune only when no start/stop is in flight: the previous-core rollback
	// slot must not disappear under a start that is about to retry it. A busy
	// moment simply skips this round (idempotent; next start/startup retries).
	pruneLabel := "skipped"
	func() {
		if !h.mu.TryLock() {
			return
		}
		defer h.mu.Unlock()
		pruneStart := time.Now()
		defer func() { pruneLabel = time.Since(pruneStart).Round(time.Millisecond).String() }()
		// 上一轮已经实测跑通过的内核不需要再留回滚位：磁盘收敛到一份 38MB。
		// 这里只是提前回收——即使不做，下一次启动免流成功时也会收敛。
		if store := mihomo.NewCoreStore(h.root); store.Verified() {
			if removed := store.Prune(); len(removed) > 0 {
				fmt.Fprintf(os.Stderr, "helper: pruned stale cores: %v\n", removed)
			}
		}
	}()
	fmt.Fprintf(os.Stderr, "helper: startup background cleanup=%v prune=%v total=%v\n",
		cleanupDur.Round(time.Millisecond), pruneLabel, time.Since(started).Round(time.Millisecond))
}

func (h *helper) status(writer http.ResponseWriter, request *http.Request) {
	if !requireMethod(writer, request, http.MethodGet) {
		return
	}
	pidPath := filepath.Join(h.root, "state", "mihomo.pid")
	pid, running, statusErr := mihomo.Status(pidPath)
	admin := false
	adminErr := ""
	ctx, cancel := context.WithTimeout(request.Context(), 3*time.Second)
	defer cancel()
	if runtime.GOOS == "windows" {
		admin, statusErr = network.IsAdministrator(ctx)
		if statusErr != nil {
			adminErr = statusErr.Error()
		}
	}
	currentSettings, settingsErr := h.loadSettings()
	settingsError := ""
	if settingsErr != nil {
		if !errors.Is(settingsErr, os.ErrNotExist) {
			settingsError = settingsErr.Error()
		}
		currentSettings = defaultSettings()
	}
	_, warpErr := os.Stat(filepath.Join(h.root, "state", "warp.json"))
	// 外部控制器 secret（只读探测）：存在即回传给前端用于 9090 直连；
	// 读失败按空串降级——运行中的面板只是暂时取不到数据，不影响免流。
	controllerSecret, secretErr := mihomo.ReadControllerSecret(filepath.Join(h.root, "state"))
	if secretErr != nil {
		controllerSecret = ""
	}
	// USB 共享状态：设置（启用/导入链接）+ 本次会话隧道结果。
	usbShare := h.usbShareInfo(currentSettings)
	// 热点共享状态：仅免流运行中且本会话已切换时有意义。active 用本机
	// 地址探测（无子进程，3s 轮询无压力）；前端观察 shared→断开 的下降沿
	// 弹“下次启动生效”提示。
	var hotspot any
	if running {
		if snap, snapErr := network.LoadSnapshot(filepath.Join(h.root, "state", "network-snapshot.json")); snapErr == nil && snap.Hotspot != nil && snap.Hotspot.Applied {
			hotspot = map[string]any{"shared": true, "active": network.HotspotActive(snap.Hotspot), "path": snap.Hotspot.Path}
		}
	}
	writeJSON(writer, http.StatusOK, map[string]any{
		"ok":               true,
		"root":             h.root,
		"admin":            admin,
		"adminError":       adminErr,
		"proxy":            map[string]any{"running": running, "pid": pid, "error": errorText(statusErr)},
		"warp":             map[string]any{"registered": warpErr == nil},
		"settings":         currentSettings,
		"settingsError":    settingsError,
		"hotspot":          hotspot,
		"usbShare":         usbShare,
		"controllerSecret": controllerSecret,
	})
}

func (h *helper) runtime(writer http.ResponseWriter, request *http.Request) {
	if !requireMethod(writer, request, http.MethodGet) {
		return
	}
	core, err := mihomo.NewCoreStore(h.root).Active()
	writeJSON(writer, http.StatusOK, map[string]any{
		"ok":             true,
		"present":        err == nil,
		"path":           core.Path,
		"version":        core.Version,
		"versionDisplay": core.Parsed().Display(),
		"managed":        core.Managed,
		// legacy=true 表示当前跑的还是老版本遗留的上游 mihomo 内核，
		// 更新检查会把它当成"该升级"，UI 用它解释为什么要更新。
		"legacy":       err == nil && !core.Managed,
		"error":        errorText(err),
		"platform":     runtime.GOOS,
		"architecture": runtime.GOARCH,
	})
}

// checkCoreUpdate 可注入：单测用它覆盖 /runtime/check 的字段形状与网络失败
// 分支，不必真的去打 GitHub。
var checkCoreUpdate = mihomo.CheckCoreUpdate

// runtimeCheck 比对发布清单，回答"有没有新内核"。带 ?force=1 时绕过缓存。
// 网络失败不是致命错误：前端据此决定是否提示，不阻塞启动。
func (h *helper) runtimeCheck(writer http.ResponseWriter, request *http.Request) {
	if !requireMethod(writer, request, http.MethodGet) {
		return
	}
	check, err := checkCoreUpdate(h.root, request.URL.Query().Get("force") == "1")
	writeJSON(writer, http.StatusOK, map[string]any{
		"ok":               err == nil,
		"installed":        check.Installed,
		"latest":           check.Latest,
		"available":        check.Available,
		"legacy":           check.Legacy,
		"notes":            check.Notes,
		"minApp":           check.MinApp,
		"maxApp":           check.MaxApp,
		"downloadMB":       check.DownloadMB,
		"suppressed":       check.Suppressed,
		"suppressedSince":  check.SuppressedSince,
		"suppressedReason": check.SuppressedReason,
		"error":            errorText(err),
	})
}

// runtimeDownloadRun 由后台下载 goroutine 写入、GET /runtime/download/progress
// 读取。骨架（state/busy/err/字节计数器）在 backgroundjob.Job（R4-3），
// 载荷字段（path/version/previous/warning/sha256）由本结构持有、经 WithLock
// 保护。done/total 是字节计数器，切换镜像时归零重算（进度条可能回跳，与
// 更新下载同约定）。
type runtimeDownloadRunState struct {
	job      backgroundjob.Job
	path     string
	version  string
	previous string
	warning  string
	sha256   string
}

var runtimeDownloadRun = runtimeDownloadRunState{}

// downloadRuntime 触发后台下载并立即返回；进度由前端轮询
// GET /api/v1/runtime/download/progress 获取（与更新下载同一套模式）。
func (h *helper) downloadRuntime(writer http.ResponseWriter, request *http.Request) {
	if !requireMethod(writer, request, http.MethodPost) {
		return
	}
	// body 可选：{"force": true} 表示重装当前版本（修复损坏的内核）。
	var input struct {
		Force bool `json:"force"`
	}
	if request.Body != nil {
		_ = json.NewDecoder(io.LimitReader(request.Body, 4<<10)).Decode(&input)
	}
	force := input.Force
	// 重装当前版本会覆盖正被进程映射的 exe，Windows 下 rename 必然失败，
	// 先给一句人话而不是让用户看到 "Access is denied"。
	//
	// 检查必须与 startProxy 互斥：锁外读 pid 会拿到 "Start 尚未写 pid"的假
	// 阴性（内核刚 spawn、检查却放行）；Status 本身报错也不能当作"没在跑"。
	if force {
		if !h.mu.TryLock() {
			writeJSON(writer, http.StatusConflict, map[string]string{"error": "免流启动或停止正在进行，请稍后再重装内核", "code": "proxy-busy"})
			return
		}
		_, running, statusErr := mihomo.Status(filepath.Join(h.root, "state", "mihomo.pid"))
		h.mu.Unlock()
		if statusErr != nil {
			writeJSON(writer, http.StatusInternalServerError, map[string]string{"error": "读取内核运行状态失败: " + statusErr.Error()})
			return
		}
		if running {
			writeJSON(writer, http.StatusConflict, map[string]string{"error": "免流运行中无法重装内核，请先停止"})
			return
		}
	}

	if !runtimeDownloadRun.job.Begin() {
		writeJSON(writer, http.StatusConflict, map[string]string{"error": "内核下载已在进行"})
		return
	}
	runtimeDownloadRun.job.WithLock(func() {
		runtimeDownloadRun.path = ""
		runtimeDownloadRun.version = ""
		runtimeDownloadRun.previous = ""
		runtimeDownloadRun.warning = ""
		runtimeDownloadRun.sha256 = ""
	})

	go func() {
		// 请求体立即返回，下载生命周期与请求解耦：用独立 context 而非
		// request.Context()。清单 + 内核包共用这份总预算，每条镜像另外
		// 有自己的停滞/吞吐预算。
		manifest, manifestErr := mihomo.FetchCoreManifest(h.root, true)
		if manifestErr != nil {
			runtimeDownloadRun.job.Finish("error", manifestErr.Error())
			return
		}
		// R3-4：总预算按清单包大小与最低吞吐动态计算（校园网 250KB/s 下
		// 38MB 需要 ~155s，旧的 4 分钟预算余量太紧）。
		ctx, cancel := context.WithTimeout(context.Background(), coreDownloadBudget(manifest))
		defer cancel()

		store := mihomo.NewCoreStore(h.root)
		// R3-1：下载/解压/自检（prepare）不占启动锁——内核下载几分钟不该
		// 阻塞启动/停止；指针切换 + 清理（commit）在 h.mu 内完成，与
		// startProxy 的关键段互斥，启动中途不再出现"active 被换、回滚位
		// 指错版本"的交错。
		staged, err := store.PrepareUpdate(ctx, manifest, force, runtimeDownloadRun.job.SetProgress)
		if err != nil {
			runtimeDownloadRun.job.Finish("error", err.Error())
			return
		}
		h.mu.Lock()
		result, commitErr := staged.Commit()
		h.mu.Unlock()
		if commitErr != nil {
			staged.Cancel()
			runtimeDownloadRun.job.Finish("error", commitErr.Error())
			return
		}
		runtimeDownloadRun.job.WithLock(func() {
			runtimeDownloadRun.path = result.Path
			runtimeDownloadRun.version = result.Version
			runtimeDownloadRun.previous = result.Previous
			runtimeDownloadRun.warning = result.Warning
			runtimeDownloadRun.sha256 = result.SHA256
		})
		runtimeDownloadRun.job.Finish("done", "")
	}()

	writeJSON(writer, http.StatusOK, map[string]any{"ok": true})
}

// coreDownloadBudget 按包大小与最低吞吐动态计算总预算：最低吞吐下需要的
// 时间 ×1.6 + 60s 余量，下限 4 分钟（保住旧语义），上限 15 分钟（防蠕
// 动镜像无限占资源）。
func coreDownloadBudget(manifest mihomo.CoreManifest) time.Duration {
	const minThroughput = 128 << 10 // 与 mihomo.runtimeMinThroughput 同口径
	size := int64(0)
	if asset, ok := manifest.Asset(); ok {
		size = asset.Size
	}
	if size <= 0 {
		size = 40 << 20
	}
	budget := time.Duration(float64(size)/float64(minThroughput)*1.6*float64(time.Second)) + 60*time.Second
	if budget < 4*time.Minute {
		budget = 4 * time.Minute
	}
	if budget > 15*time.Minute {
		budget = 15 * time.Minute
	}
	return budget
}

// runtimeDownloadProgress 供前端在下载期间每 300ms 轮询一次。
func (h *helper) runtimeDownloadProgress(writer http.ResponseWriter, request *http.Request) {
	if !requireMethod(writer, request, http.MethodGet) {
		return
	}
	var path, version, previous, warning, sha256Hex string
	runtimeDownloadRun.job.WithLock(func() {
		path, version, previous, warning = runtimeDownloadRun.path, runtimeDownloadRun.version, runtimeDownloadRun.previous, runtimeDownloadRun.warning
		sha256Hex = runtimeDownloadRun.sha256
	})
	snap := runtimeDownloadRun.job.Snapshot()
	writeJSON(writer, http.StatusOK, map[string]any{
		"ok":       true,
		"state":    snap.State,
		"done":     snap.Done,
		"total":    snap.Total,
		"path":     path,
		"version":  version,
		"previous": previous,
		"warning":  warning,
		"sha256":   sha256Hex,
		"error":    snap.Err,
	})
}

// resetSettings wipes the user's stored settings back to defaults and removes
// any imported chain proxy. It is a recovery action, not a routine toggle:
// autostart is torn down if it was on, the chain-proxy file is deleted, and
// settings.json is overwritten with defaultSettings(). The running mihomo
// (if any) is untouched — the frontend warns the user to stop first.
func (h *helper) resetSettings(writer http.ResponseWriter, request *http.Request) {
	if !requireMethod(writer, request, http.MethodPost) {
		return
	}
	// 整段持有 settingsPutMu：撤销自启（schtasks）与清空写入必须和 PUT
	// /settings、启动后台自启重放串行，否则重放与 reset 会同时改任务计划，
	// 或 reset 删完任务后又被一次并发保存把开关写回 true。
	// 锁序 settingsPutMu → configMu → settingsMu。
	// 不自启重放占锁时立即回 503 autostart-busy；排在普通保存后最多等
	// settingsPutWaitBudget，取消或超时都不撤销任务计划、不写设置。
	release, lockErr := h.acquireSettingsPutLock(request.Context())
	if lockErr != nil {
		writeSettingsPutLockError(writer, lockErr)
		return
	}
	defer release()
	// 开机自启开着时撤销任务调度：先做有副作用的操作，失败则 500，
	// 否则文件写了但自启任务还挂着。
	if current, err := h.loadSettings(); err == nil && current.AutoStart {
		if syncErr := removeAutoStart(); syncErr != nil {
			writeJSON(writer, http.StatusInternalServerError, map[string]string{"error": syncErr.Error()})
			return
		}
	}
	// 清除已导入的链式代理与备用配置（文件不存在不算错误）。
	//
	// 顺序：先把设置写成默认值，再删内容文件。
	//
	// 写设置不能走 updateSettings —— 它会拒绝覆盖"无法解析"的 settings.json，
	// 而 reset 恰恰是那条错误信息让用户点的按钮（"请在设置中重置"）。走 RMW
	// 会让损坏文件永远修不好，恢复入口变成闭环。先写设置还让"删文件失败"变成
	// 无害状态：开关已经关了，残留文件不再被任何人引用。
	// 与 PUT /settings 互斥（互斥锁已在函数开头取得）：两者都整份写
	// settings，交错会让 reset 被一次保存覆盖（或反过来）。
	h.configMu.Lock()
	defer h.configMu.Unlock()
	defaults := defaultSettings()
	if err := h.overwriteSettings(defaults); err != nil {
		writeJSON(writer, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	for _, path := range []string{h.chainPath(), h.cloudProfilePath()} {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			// 已经生效：文件在不在都不影响启动（开关已关）。返回 500 会让
			// 用户以为没重置，所以只记录。
			fmt.Fprintf(os.Stderr, "reset: remove %s: %v\n", path, err)
		}
	}
	writeJSON(writer, http.StatusOK, map[string]any{"ok": true, "settings": defaults})
}

func (h *helper) settings(writer http.ResponseWriter, request *http.Request) {
	switch request.Method {
	case http.MethodGet:
		current, err := h.loadSettings()
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			writeJSON(writer, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		if err != nil {
			// First launch (no file yet): return full defaults, consistent with
			// /status — a zero-value settings would expose a nil blacklist.
			current = defaultSettings()
		}
		writeJSON(writer, http.StatusOK, current)
	case http.MethodPut:
		body, ok := readBodyLimited(writer, request, 256<<10)
		if !ok {
			return
		}
		var current settings
		if err := json.Unmarshal(body, &current); err != nil {
			writeJSON(writer, http.StatusBadRequest, map[string]string{"error": "请求体不是合法 JSON"})
			return
		}
		if current.Mode == "" {
			current.Mode = mihomo.ModeRule
		}
		if current.Mode != mihomo.ModeRule && current.Mode != mihomo.ModeGlobal && current.Mode != mihomo.ModeDirect {
			writeJSON(writer, http.StatusBadRequest, map[string]string{"error": "mode 只能是 rule、global 或 direct"})
			return
		}
		if current.CampusCIDRs == nil {
			current.CampusCIDRs = defaultCampusCIDRs()
		}
		entries, err := normalizeValidatedEntries(current.CampusCIDRs, mihomo.ValidateCampusTarget)
		if err != nil {
			writeJSON(writer, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		current.CampusCIDRs = entries
		current.ADBPath = strings.TrimSpace(current.ADBPath)
		persisted, loadErr := h.loadSettings()
		if loadErr != nil && !errors.Is(loadErr, os.ErrNotExist) {
			writeJSON(writer, http.StatusInternalServerError, map[string]string{"error": "settings.json 无法解析，请在设置中重置: " + loadErr.Error(), "code": "settings-corrupt"})
			return
		}
		if loadErr != nil {
			persisted = defaultSettings()
		}
		// Merge the omitted fields from the stored settings, then validate the
		// (possibly hand-edited) blacklist. The authoritative merge + persist
		// happens under the settings write lock below.
		mergeSettingsOnto(&current, persisted, body)
		blacklistEntries, err := normalizeValidatedEntries(current.Blacklist, mihomo.ValidateDomain)
		if err != nil {
			writeJSON(writer, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		current.Blacklist = blacklistEntries
		// Re-merge against the freshest settings under the write lock, but do NOT
		// run the autostart side effect here: schtasks/reg can hang on domain
		// machines, and holding settingsMu during that hang blocks imports and
		// startup (the lock-order comment at the top of this file). Side effects
		// run after the lock is released, then the file is persisted; a failed
		// persist rolls the side effect back.
		// 整个请求串行化：阶段 1 的判断、阶段 2 的副作用、阶段 3 的写入必须
		// 属于同一个事务。只把副作用移出 settingsMu 是不够的——两个 PUT
		// （或一个 reset）会在中间插进来，阶段 3 就把对方的写入覆盖掉了。
		// 取得锁即确认请求仍有效；等待重放/别的保存超时或取消时在这里
		// 直接返回，阶段 1–3 都不执行。
		release, lockErr := h.acquireSettingsPutLock(request.Context())
		if lockErr != nil {
			writeSettingsPutLockError(writer, lockErr)
			return
		}
		defer release()

		// 阶段 1（只判断，不落盘）：拿存储里的 autoStart 与本次请求比，决定
		// 要不要动计划任务。probe 是副本，真正的合并留到阶段 3 按当时最新
		// 的存储再做一次。
		var autoStartFlipped bool
		if err := func() error {
			h.settingsMu.Lock()
			defer h.settingsMu.Unlock()
			stored, err := h.loadSettings()
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				return fmt.Errorf("settings.json 无法解析，请在设置中重置: %w", err)
			}
			if err != nil {
				stored = defaultSettings()
			}
			probe := current
			mergeSettingsOnto(&probe, stored, body)
			autoStartFlipped = stored.AutoStart != probe.AutoStart
			return nil
		}(); err != nil {
			writeJSON(writer, http.StatusInternalServerError, map[string]string{"error": err.Error(), "code": "settings-corrupt"})
			return
		}
		// 阶段 2：副作用在锁外跑（schtasks 在域控机上可能挂十几秒，不能占着
		// settingsMu）；settingsPutMu 保证这期间没有第二个设置写入。
		if autoStartFlipped {
			var syncErr error
			if current.AutoStart {
				syncErr = applyAutoStart(h.root)
			} else {
				syncErr = removeAutoStart()
			}
			if syncErr != nil {
				// Nothing was written: the GUI toggle reverts on a non-2xx.
				writeJSON(writer, http.StatusInternalServerError, map[string]string{"error": syncErr.Error(), "code": "autostart-failed"})
				return
			}
		}
		// 阶段 3：在写入事务里按**最新**存储重新合并。阶段 1 之后可能已经有
		// 导入落地（它们只拿 configMu → settingsMu），整体覆盖写会把那些改动
		// 静默回滚。
		if err := h.updateSettings(func(s *settings) error {
			mergeSettingsOnto(&current, *s, body)
			// 首次开启 USB 共享时生成 VLESS 凭据，前端随后可从 /status 取链接。
			// 合法 UUID 统一去除首尾空白，避免带换行的值写进 YAML / 配置对比。
			if usbshare.ValidUUID(current.USBShareUUID) {
				current.USBShareUUID = strings.TrimSpace(current.USBShareUUID)
				// 运行中的内核只接受启动时渲染进 YAML 的旧 UUID；此时替换凭据
				// 会让 /status、v2rayNG 链接和 FlClash profile 下发新 UUID 而
				// 手机怎么都连不上，直到下次重启内核。启动/停止进行中同样拒绝。
				oldUUID := strings.TrimSpace(s.USBShareUUID)
				if usbshare.ValidUUID(oldUUID) && oldUUID != current.USBShareUUID {
					if !h.mu.TryLock() {
						return errUSBShareUUIDBusy
					}
					_, running, _ := mihomo.Status(filepath.Join(h.root, "state", "mihomo.pid"))
					h.mu.Unlock()
					if running {
						return errUSBShareUUIDRunning
					}
				}
			} else if current.USBShare {
				if generated, genErr := usbshare.NewUUID(); genErr == nil {
					current.USBShareUUID = generated
				}
			}
			*s = current
			return nil
		}); err != nil {
			// 运行中更换 USB 共享凭据会让下发的凭据与内核接受的不一致：409，
			// 不回滚任何东西（本次事务没有写入）。
			if errors.Is(err, errUSBShareUUIDBusy) || errors.Is(err, errUSBShareUUIDRunning) {
				writeJSON(writer, http.StatusConflict, map[string]string{"error": err.Error()})
				return
			}
			// Side effect landed but the file did not: undo the task/registry
			// change so the two stores cannot disagree.
			if autoStartFlipped {
				if current.AutoStart {
					_ = removeAutoStart()
				} else {
					_ = applyAutoStart(h.root)
				}
			}
			writeJSON(writer, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(writer, http.StatusOK, current)
	default:
		writeJSON(writer, http.StatusMethodNotAllowed, map[string]string{"error": "不支持的请求方法"})
	}
}

// errUSBShareUUIDBusy / errUSBShareUUIDRunning：运行中的免流（或进行中的
// 启动/停止）不接受更换 USB 共享凭据——内核只认启动时渲染的旧 UUID，此刻
// 替换会让下发的凭据与内核接受的不一致，直到下次重启才恢复一致。
var (
	errUSBShareUUIDBusy    = errors.New("免流正在启动或停止，请稍后再修改 USB 共享凭据")
	errUSBShareUUIDRunning = errors.New("免流运行中不能更换 USB 共享凭据：内核仍接受启动时的凭据，请先停止免流")
)

// describeDNSChanges 把自动修复的改动排成一行日志：WiFi (ipv4/ipv6), Ethernet (ipv4)。
func describeDNSChanges(changes []network.DNSResetChange) string {
	parts := make([]string, 0, len(changes))
	for _, change := range changes {
		var protocols []string
		if change.IPv4 {
			protocols = append(protocols, "ipv4")
		}
		if change.IPv6 {
			protocols = append(protocols, "ipv6")
		}
		parts = append(parts, change.Alias+" ("+strings.Join(protocols, "/")+")")
	}
	return strings.Join(parts, ", ")
}

// clearLeftoverTunRoutes 清掉「内核没在跑、FreeV6TUN 却还在」留下的 auto-route
// 残留（判定与执行见 network.ClearLeftoverTunRoutes）。
//
// 启动流程与 IPv6 探测共用：前者覆盖开发者模式等跳过探测的路径，后者在
// 停止后立刻点检测时先恢复网络。返回清掉的路由条数。
func (h *helper) clearLeftoverTunRoutes(reason string) int {
	pidPath := filepath.Join(h.root, "state", "mihomo.pid")
	_, running, statusErr := mihomo.Status(pidPath)
	ctx, cancel := context.WithTimeout(context.Background(), tunCleanupTimeout)
	defer cancel()
	removed := network.ClearLeftoverTunRoutes(ctx, running, statusErr)
	if removed > 0 {
		fmt.Fprintf(os.Stderr, "helper: %s: cleared %d leftover %s route(s)\n", reason, removed, network.TunDeviceName)
	}
	return removed
}

func (h *helper) startProxy(writer http.ResponseWriter, request *http.Request) {
	if !requireMethod(writer, request, http.MethodPost) {
		return
	}
	// Decode and normalize before taking the proxy lock: a slow or oversized
	// body must never hold the start/stop mutex (start/stop takes minutes).
	var input proxyRequest
	if !readJSONBody(writer, request, 16<<10, &input) {
		return
	}
	if input.Mode == "" {
		input.Mode = mihomo.ModeRule
	}
	if input.CampusCIDRs == nil {
		input.CampusCIDRs = defaultCampusCIDRs()
	}
	h.mu.Lock()
	defer h.mu.Unlock()

	// R4-3：startProxy 拆成五个阶段函数——①出口解析（纯读校验）→
	// ②端口/权限预检 → ③凭据与配置渲染 → ④网络基线 → ⑤起内核。
	// 顺序、副作用位置与错误码与拆分前逐行一致；h.mu 全程持有（启停
	// 互斥语义不变），阶段间只传递结果，写回客户端统一走
	// writeStartStageError。

	// 阶段一：设置/链式/备用配置解析与校验（纯读、无副作用，坏输入最快
	// 失败）。启用却缺内容必须明确报错，绝不静默降级成裸 WARP 出口。
	outlets, stageErr := h.resolveStartOutlets()
	if stageErr != nil {
		writeStartStageError(writer, stageErr)
		return
	}

	// 阶段二：端口自检 + 管理员校验 + 残留 TUN 路由清理。
	if stageErr := h.preflightStart(request, outlets.stored.USBShare); stageErr != nil {
		writeStartStageError(writer, stageErr)
		return
	}

	// 阶段三：凭据读取、配置渲染与落盘（链式/备用配置时先真实 -t 校验）。
	rendered, stageErr := h.renderStartConfig(request, input, outlets)
	if stageErr != nil {
		writeStartStageError(writer, stageErr)
		return
	}

	// 阶段四：网络基线（残留自愈 → DNS 修复 → 快照抓取与落盘）。
	baseline, stageErr := h.prepareNetworkBaseline(request, rendered.snapshotPath, outlets.stored.HotspotShare)
	if stageErr != nil {
		writeStartStageError(writer, stageErr)
		return
	}

	// 阶段五：起内核（失败自动回滚到上一版并重试）。
	core, stageErr := h.startTunnel(request, rendered)
	if stageErr != nil {
		writeStartStageError(writer, stageErr)
		return
	}

	// 内核跑通并应答了控制器：这份内核从此可信，回滚位可以回收。失败路径
	// 不回收——那时回滚位正是要用的东西。只标记本次实际启动的版本：启动
	// 期间内核更新可能已经把 active 换掉，那时不能把没跑过的内核标成
	// "已验证"，也不能按新 active 回收旧版本。
	store := mihomo.NewCoreStore(h.root)
	if store.MarkVerified(core.Version) {
		if removed := store.Prune(); len(removed) > 0 {
			fmt.Fprintf(os.Stderr, "helper: pruned previous core: %v\n", removed)
		}
	}
	// Persist onto the FULL stored settings — saving a partial struct here
	// used to wipe blacklist/devMode on every proxy start, so the developer
	// switch reverted after a page refresh. Re-merge onto the freshest settings
	// under the write lock instead of re-reading with a defaults fallback.
	_ = h.updateSettings(func(s *settings) error {
		*s = mergeStartSettings(*s, input)
		return nil
	})
	// 热点共享（设置 → 通用，非阻断）：mihomo 就绪后才切 ICS，失败回滚
	// 到启动前基线；结果随响应带回前端（成功记日志、失败弹日志界面）。
	hotspotResult := applyHotspotShare(baseline.snapshot, baseline.baseline, rendered.snapshotPath, outlets.stored.HotspotShare)
	// USB 共享（设置 → 通用，非阻断）：mihomo 就绪后用 adb reverse 把手机
	// 本地 VLESS 端口映射到本机入站；失败只回传给前端记日志，不影响免流。
	usbShareResult := h.applyUSBShare(outlets.stored)
	// 自愈结果随响应回给前端（快照损坏 / 上次基线还原失败）：都只影响
	// 历史残留，本次免流照常，因此前端只记日志、不弹窗。
	//
	// DNS 自动修复失败只进 helper.log，不在这里提示：它多半是没提权（免流
	// 本身这时也起不来）或系统状态异常，用户无从操作，每次启动飘一条红字
	// 只是噪音。诊断信息在 helper.log 里。
	var networkNotice any
	if baseline.leftoverWarning != "" {
		networkNotice = map[string]any{"warning": baseline.leftoverWarning, "failed": baseline.leftoverFailed}
	}
	writeJSON(writer, http.StatusOK, map[string]any{"running": true, "hotspot": hotspotResult, "usbShare": usbShareResult, "controllerSecret": rendered.controllerSecret, "core": core.Version, "network": networkNotice})
}

// startOutlets 汇集阶段一（出口解析）的结果。
type startOutlets struct {
	stored       settings
	chainProxies []mihomo.ChainProxy
	cloudNodes   []mihomo.ChainProxy
}

// startStageError 是各阶段统一的失败形状：状态码 + 可选机器码 + 中文消息，
// 可选 detail 携带英文/系统原文给日志排障。
type startStageError struct {
	status  int
	code    string
	message string
	detail  string
}

func writeStartStageError(writer http.ResponseWriter, e *startStageError) {
	payload := map[string]string{"error": e.message}
	if e.code != "" {
		payload["code"] = e.code
	}
	if e.detail != "" {
		payload["detail"] = e.detail
	}
	writeJSON(writer, e.status, payload)
}

// resolveStartOutlets 阶段一：设置与两个出口（链式/备用配置）的读取、解析
// 与校验。纯读、无副作用——坏输入在端口/权限检查之前最快失败。settings
// 与两个内容文件必须一起读（configMu）：导入/清除在提交事务的瞬间，这里
// 可能读到"开关已开、文件刚被删"的中间态，随即报"内容缺失"。锁只包住
// 读取，解析与本函数返回后的长操作都在锁外（start 可能要几分钟）。
func (h *helper) resolveStartOutlets() (startOutlets, *startStageError) {
	out := startOutlets{}
	h.configMu.Lock()
	stored, chainSettingsErr := h.loadSettings()
	var chainData, cloudData []byte
	var chainReadErr, cloudReadErr error
	if chainSettingsErr == nil || errors.Is(chainSettingsErr, os.ErrNotExist) {
		if stored.ChainEnabled {
			chainData, chainReadErr = os.ReadFile(h.chainPath())
		}
		if stored.CloudEnabled {
			cloudData, cloudReadErr = os.ReadFile(h.cloudProfilePath())
		}
	}
	h.configMu.Unlock()
	if chainSettingsErr != nil && !errors.Is(chainSettingsErr, os.ErrNotExist) {
		// A corrupt settings file must abort, never silently fall back to a
		// bare-WARP render while the UI still shows chain/cloud as enabled.
		return out, &startStageError{status: http.StatusInternalServerError, code: "settings-corrupt", message: "settings.json 无法解析，请在设置中重置: " + chainSettingsErr.Error()}
	}
	if chainSettingsErr != nil {
		stored = defaultSettings()
	}
	out.stored = stored
	// 公告总开关：维护者关掉备用配置后，即使本地还留着上次的节点也不许用。
	// 放在端口/权限/网络快照之前——纯读校验，失败不产生任何副作用。
	if stored.CloudEnabled && !h.cloudProfileUnlocked() {
		return out, &startStageError{status: http.StatusBadRequest, code: "cloud-locked", message: "备用配置当前未开放（公告中已关闭或未获取到公告），请在设置中改用其他出口"}
	}
	if stored.ChainEnabled {
		if chainReadErr != nil {
			return out, &startStageError{status: http.StatusBadRequest, message: "链式代理已启用但导入内容缺失，请在设置中重新导入"}
		}
		parsed, parseErr := mihomo.ParseChainProxies(chainData)
		if parseErr != nil {
			return out, &startStageError{status: http.StatusBadRequest, message: "解析链式代理失败: " + parseErr.Error()}
		}
		out.chainProxies = parsed
	}
	// 备用配置：节点即出口，启用时不套 WARP、也就不需要 WARP 凭据。与链式
	// 代理互斥——两者改的是同一个出口，同时开会变成"到底走的哪条"不可解释。
	if stored.CloudEnabled {
		if stored.ChainEnabled {
			return out, &startStageError{status: http.StatusBadRequest, message: "备用配置与链式代理不能同时启用，请在设置中关闭其中一个"}
		}
		if cloudReadErr != nil {
			return out, &startStageError{status: http.StatusBadRequest, message: "备用配置已启用但本地内容缺失，请在设置中重新获取"}
		}
		profile, parseErr := mihomo.ParseCloudProfile(cloudData)
		if parseErr != nil {
			return out, &startStageError{status: http.StatusBadRequest, message: "解析备用配置失败: " + parseErr.Error()}
		}
		if len(profile.Nodes) == 0 {
			return out, &startStageError{status: http.StatusBadRequest, message: "备用配置里没有可用节点，请重新获取"}
		}
		out.cloudNodes = profile.Nodes
	}
	return out, nil
}

// preflightStart 阶段二：端口自检 + 管理员校验 + 残留 TUN 路由清理。
// 端口检查在权限之前：冲突是最常见、也最能自助解决的一类失败。
func (h *helper) preflightStart(request *http.Request, usbShare bool) *startStageError {
	if err := mihomo.CheckListenPorts(); err != nil {
		// error 用人话（会进用户日志面板）；detail 保留英文原文给排障。
		// code 供前端精准 toast。
		return &startStageError{status: http.StatusConflict, code: "port-conflict", message: "启动端口被其他程序占用，请关闭其他代理/DNS 软件后重试", detail: err.Error()}
	}
	if usbShare {
		if err := mihomo.CheckUSBSharePort(); err != nil {
			return &startStageError{status: http.StatusConflict, code: "port-conflict", message: "USB 共享端口 17891 被其他程序占用，请关闭占用程序后重试", detail: err.Error()}
		}
	}
	if runtime.GOOS == "windows" {
		// R3-9：与就绪等待态度一致 —— 客户端断开不能把管理员检查留在半路，
		// 同一 handler 里不再有两种 cancel 态度。
		adminCtx, cancel := context.WithTimeout(context.WithoutCancel(request.Context()), 5*time.Second)
		defer cancel()
		admin, err := network.IsAdministrator(adminCtx)
		if err != nil {
			return &startStageError{status: http.StatusInternalServerError, message: err.Error()}
		}
		if !admin {
			return &startStageError{status: http.StatusForbidden, code: "admin-required", message: "需要管理员权限才能启动免流，请以管理员身份运行 FreeV6"}
		}
	}
	// 上次停止被强杀在「关 TUN 的中途」时，会留下没有会话的 FreeV6TUN 与半段
	// 默认路由：出站全被它吸走，表现是「网连着但什么都打不开」。内核没在跑就
	// 不该留着它——在抓快照/还原热点之前先清掉，用户不必等到 IPv6 探测那一步
	// （开发者模式会跳过探测）。只删路由，保留适配器供 ICS 角色还原使用。
	h.clearLeftoverTunRoutes("start")
	return nil
}

// renderedStart 汇集阶段三的产物：渲染好的配置与后续阶段需要的路径。
type renderedStart struct {
	stateDir         string
	configPath       string
	pidPath          string
	logPath          string
	snapshotPath     string
	controllerSecret string
	device           warp.Device
}

// renderStartConfig 阶段三：凭据读取、配置渲染与落盘。控制器密钥在任何
// 网络变更之前确定，磁盘失败干净中止；渲染结果与就绪检查用同一份值。
// 链式/备用配置启用时用真实 -t 校验合并产物：未知 type/非法字段等只有
// mihomo 能发现的问题，必须在残留自愈与网络快照（副作用）之前暴露。
func (h *helper) renderStartConfig(request *http.Request, input proxyRequest, outlets startOutlets) (*renderedStart, *startStageError) {
	rendered := &renderedStart{}
	// 校园模式下凭据完全用不上（网关由云端节点自带），此时不能因为没注册
	// WARP 就拦人启动——那会让"导入配置即用"的学生永远启不了免流。
	if len(outlets.cloudNodes) == 0 {
		storedDevice, readErr := readDevice(filepath.Join(h.root, "state", "warp.json"))
		if readErr != nil {
			// code 供前端弹「重试注册」引导（凭据缺失/损坏时重新注册即可覆盖重建）
			return nil, &startStageError{status: http.StatusBadRequest, code: "warp-missing", message: fmt.Sprintf("read WARP state: %v", readErr)}
		}
		rendered.device = storedDevice
	}
	// Default blacklist is compiled into the binary (blacklist.txt embedded
	// at build time); a non-empty settings.json blacklist overrides it.
	blacklist, blErr := mihomo.DefaultBlacklist()
	if blErr != nil {
		return nil, &startStageError{status: http.StatusBadRequest, message: blErr.Error()}
	}
	// Reuse the settings already loaded above (outlets.stored) instead of a
	// second read that silently swaps in the built-in blacklist on any error.
	if len(outlets.stored.Blacklist) > 0 {
		blacklist = outlets.stored.Blacklist
	}
	rendered.stateDir = filepath.Join(h.root, "state")
	// 控制器密钥先落盘：磁盘失败在这里干净中止；下面的渲染与内核启动后的
	// 就绪检查都用同一份值。
	controllerSecret, secretErr := mihomo.LoadOrCreateSecret(rendered.stateDir)
	if secretErr != nil {
		return nil, &startStageError{status: http.StatusInternalServerError, message: secretErr.Error()}
	}
	rendered.controllerSecret = controllerSecret
	// USB 共享开启时渲染 VLESS 入站；UUID 首次启用时生成并持久化。
	var usbShareInbound *mihomo.USBShareInbound
	if outlets.stored.USBShare {
		uuid, uuidErr := h.ensureUSBShareUUID(outlets.stored.USBShareUUID)
		if uuidErr != nil {
			return nil, &startStageError{status: http.StatusInternalServerError, message: "生成 USB 共享凭据失败: " + uuidErr.Error()}
		}
		usbShareInbound = &mihomo.USBShareInbound{Port: usbshare.Port, UUID: uuid}
	}
	config, err := mihomo.RenderWithOptions(rendered.device, mihomo.RenderOptions{
		Mode:             input.Mode,
		CampusCIDRs:      input.CampusCIDRs,
		Blacklist:        blacklist,
		DevMode:          input.DevMode,
		ControllerSecret: controllerSecret,
		ChainProxies:     outlets.chainProxies,
		CloudNodes:       outlets.cloudNodes,
		USBShare:         usbShareInbound,
	})
	if err != nil {
		return nil, &startStageError{status: http.StatusBadRequest, message: err.Error()}
	}
	rendered.configPath = filepath.Join(rendered.stateDir, "mihomo.yaml")
	rendered.pidPath = filepath.Join(rendered.stateDir, "mihomo.pid")
	rendered.logPath = filepath.Join(rendered.stateDir, "mihomo.log")
	rendered.snapshotPath = filepath.Join(rendered.stateDir, "network-snapshot.json")
	if err := os.MkdirAll(rendered.stateDir, 0o700); err != nil {
		return nil, &startStageError{status: http.StatusInternalServerError, message: err.Error()}
	}
	if err := fsutil.WriteFileAtomic(rendered.configPath, []byte(config), 0o600); err != nil {
		return nil, &startStageError{status: http.StatusInternalServerError, message: fmt.Sprintf("write mihomo config: %v", err)}
	}
	if len(outlets.chainProxies) > 0 || len(outlets.cloudNodes) > 0 || usbShareInbound != nil {
		chainBinary, discoverErr := mihomo.DiscoverBinary(h.root)
		if discoverErr != nil {
			return nil, &startStageError{status: http.StatusNotFound, code: "core-missing", message: "未找到可用内核，请先在设置中下载"}
		}
		if testErr := mihomo.TestConfig(chainBinary, rendered.configPath, rendered.stateDir); testErr != nil {
			return nil, &startStageError{status: http.StatusBadRequest, message: testErr.Error()}
		}
	}
	return rendered, nil
}

// startBaseline 汇集阶段四的结果：本次抓取的快照、落盘的基线，以及自愈的
// 非致命结论（随响应回给前端记日志）。
type startBaseline struct {
	snapshot        network.Snapshot
	baseline        network.Snapshot
	leftoverWarning string
	leftoverFailed  bool
}

// prepareNetworkBaseline 阶段四：残留自愈 → DNS 修复 → 抓快照 → 基线落盘。
// 快照抓取与基线落盘失败都会中止启动（错误 → 500）；自愈与 DNS 修复失败
// 不阻断。
func (h *helper) prepareNetworkBaseline(request *http.Request, snapshotPath string, hotspotShare bool) (startBaseline, *startStageError) {
	out := startBaseline{}
	// 残留自愈：走到这里说明端口检查已通过（mihomo 必未在跑）。
	healCtx, healCancel := context.WithTimeout(context.Background(), icsOpTimeout)
	leftover := network.HealLeftoverSnapshot(healCtx, snapshotPath, network.RestoreLeftoverSnapshot)
	healCancel()
	if leftover.Warning != "" {
		fmt.Fprintf(os.Stderr, "helper: %s\n", leftover.Warning)
	}
	out.leftoverWarning = leftover.Warning
	out.leftoverFailed = leftover.Failed
	// 默认防护：旧版本停止免流时把当时生效的 DNS（即 DHCP 下发的那些地址）
	// 原样写成了静态。值相同所以当场无感，换网络后静态地址仍指向旧网段，
	// 表现是「Wi-Fi 已连接但打不开网页」，重启网卡也不恢复。
	//
	// 在启动时修的是「机器当前状态」：新快照已经不再记录 DNS，也就不存在
	// 「停止时写回去」这一步；但污染还留在注册表里，不清掉用户这次会话换个
	// 网络照样断解析。只处理「静态值 == DHCP 下发的值」的网卡（见
	// dnsResetCandidate），用户自己设的 DNS 一定不相等，不会被碰。失败不阻断
	// 启动 —— 修不了只是回到修复前的行为，免流本身照常。
	dnsCtx, dnsCancel := context.WithTimeout(context.Background(), 30*time.Second)
	frozenDNS, frozenDNSFailures := network.ResetDNSToDHCP(dnsCtx)
	dnsCancel()
	for _, failure := range frozenDNSFailures {
		fmt.Fprintf(os.Stderr, "helper: restore frozen DNS: %s\n", failure)
	}
	if len(frozenDNS) > 0 {
		fmt.Fprintf(os.Stderr, "helper: restored DNS to DHCP on %s\n", describeDNSChanges(frozenDNS))
	}
	snapshotCtx, snapshotCancel := context.WithTimeout(context.WithoutCancel(request.Context()), 10*time.Second)
	// ICS 共享基线只在热点共享开启时需要：跳过它的 COM 枚举能省掉一次
	// powershell.exe 冷启动（默认关闭热点共享时，启动免流只做一次 GetAdaptersAddresses
	// 系统调用，不再为用不上的基线 spawn 子进程）。
	snapshot, err := network.CaptureSnapshot(snapshotCtx, hotspotShare)
	snapshotCancel()
	if err != nil {
		return out, &startStageError{status: http.StatusInternalServerError, message: err.Error()}
	}
	out.snapshot = snapshot
	// 基线：正常情况下就是刚抓到的这份。上次自愈没能还原干净时沿用旧基线 ——
	// 把「还原失败的现状」重新抓成基线，等于让残留的切换状态从此变成正式
	// 配置，那之后再没有干净基线可回。
	out.baseline = network.AdoptBaseline(snapshot, leftover.Preserved)
	if err := network.SaveSnapshot(snapshotPath, out.baseline); err != nil {
		return out, &startStageError{status: http.StatusInternalServerError, message: err.Error()}
	}
	return out, nil
}

// startTunnel 阶段五：发现内核、起内核、就绪/控制器/pid 三重确认；起不来
// 自动回滚到上一版重试，并把失败版本记入 bad 列表（带时间戳与归因，R3-2）。
// 状态码与错误文本与拆分前一致。
func (h *helper) startTunnel(request *http.Request, rendered *renderedStart) (mihomo.Core, *startStageError) {
	store := mihomo.NewCoreStore(h.root)
	core, err := store.Active()
	if err != nil {
		// 前端把 core-missing 引导到下载弹窗；原始英文错误只进日志排障。
		fmt.Fprintf(os.Stderr, "helper: core discovery failed: %v\n", err)
		return mihomo.Core{}, &startStageError{status: http.StatusNotFound, code: "core-missing", message: "未找到可用内核，请先在设置中下载"}
	}
	// 起内核：Start → 等 /version 就绪 → 控制器鉴权。三步合成一次尝试，
	// 好让"新内核起不来就回滚重试"只写一遍。
	startCore := func(binaryPath string) (int, error) {
		startedPID, startErr := mihomo.Start(binaryPath, rendered.configPath, rendered.stateDir, rendered.pidPath, rendered.logPath)
		if startErr != nil {
			return http.StatusConflict, startErr
		}
		// The core is already spawned, so the readiness wait must finish (and,
		// on failure, the rollback/MarkBad below must stay meaningful) even if
		// the client disconnects. Detach from the request context and rely on
		// our own budget: DeadlineExceeded is still a real failure; a client
		// cancel must not punish a healthy core with a permanent MarkBad.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(request.Context()), 15*time.Second)
		defer cancel()
		if readyErr := mihomo.WaitReady(ctx, "127.0.0.1:9090", 100*time.Millisecond); readyErr != nil {
			_ = mihomo.Stop(rendered.pidPath)
			if errors.Is(readyErr, context.Canceled) {
				return http.StatusBadGateway, fmt.Errorf("start canceled before ready: %w", readyErr)
			}
			return http.StatusBadGateway, errors.New(diagnosticError(readyErr, rendered.logPath))
		}
		if _, checkErr := mihomo.CheckController(ctx, "127.0.0.1:9090", rendered.controllerSecret); checkErr != nil {
			_ = mihomo.Stop(rendered.pidPath)
			return http.StatusBadGateway, errors.New(diagnosticError(checkErr, rendered.logPath))
		}
		// A stale instance can answer 9090 with the same per-install secret
		// while our freshly spawned core already exited: confirm OUR pid is the
		// one still running before reporting success.
		if !mihomo.IsRunning(startedPID) {
			_ = mihomo.Stop(rendered.pidPath)
			return http.StatusBadGateway, errors.New("core exited before becoming ready")
		}
		// 就绪判定不能只看控制器、也不能只看适配器存在：2026-12-21 真机出现过
		// 控制器/进程都在、但 Wintun bind 被系统拒绝（WSAEACCES）导致
		// FreeV6TUN 根本没建，/proxy/start 却回 running=true 的静默无隧道故障。
		// 启动网卡残留也可能让"适配器存在"误报；这里确认的是 TUN 适配器 +
		// auto-route 半段默认路由真正生效。缺失即停核报错（自动运行会按 api
		// 瞬态重试），绝不对外宣称已运行。
		if !waitForTunReady(ctx, network.TunDeviceName, tunReadyBudget, tunReadyPoll) {
			_ = mihomo.Stop(rendered.pidPath)
			return http.StatusBadGateway, errTunNotReady
		}
		return http.StatusOK, nil
	}

	statusCode, startErr := startCore(core.Path)
	if startErr != nil {
		// TUN 未就绪是主机侧端口/驱动瞬态，不是内核版本问题：不标坏、不回滚，
		// 直接返回错误让用户/自动运行稍后重试。
		if errors.Is(startErr, errTunNotReady) {
			return core, &startStageError{status: statusCode, message: startErr.Error()}
		}
		// 自动回滚：新内核起不来时退回上一版再试一次，并把它记进 bad 列表，
		// 后续自动更新不再推这个版本，UI 也能解释"被抑制的更新"。
		if rolled, rollErr := store.Rollback(); rollErr == nil && rolled.Path != core.Path {
			if !errors.Is(startErr, context.Canceled) {
				store.MarkBad(core.Version, startErr.Error())
			}
			fmt.Fprintf(os.Stderr, "helper: core %s failed to start (%v), rolled back to %s\n", core.Version, startErr, rolled.Version)
			if retryStatus, retryErr := startCore(rolled.Path); retryErr == nil {
				return rolled, nil
			} else {
				statusCode, startErr = retryStatus, retryErr
			}
		}
		return core, &startStageError{status: statusCode, message: startErr.Error()}
	}
	return core, nil
}

// applyHotspotShare 执行移动热点上游切换（ICS 拓扑方案）。开关关 → disabled；
// 热点未运行 → not-running；切换失败 → 回滚基线并返回 failed。成功时把
// Hotspot 元数据写回快照，供 /status 探测与停止免流时还原。任何失败都只
// 体现在返回值里，不影响免流本身（非阻断决策）。
//
// snapshot 是本次会话刚抓的现状（判断/切换都用它）；baseline 是要落盘的
// 基线，正常与 snapshot 相同，上次自愈失败时是保留下来的旧基线。
func applyHotspotShare(snapshot network.Snapshot, baseline network.Snapshot, snapshotPath string, enabled bool) map[string]any {
	if !enabled {
		return map[string]any{"applied": false, "reason": "disabled"}
	}
	if len(snapshot.Sharing) == 0 {
		return map[string]any{"applied": false, "reason": "failed", "error": "未取到 ICS 共享基线，无法安全切换"}
	}
	// 探测/切换用独立超时（Background 而非请求上下文）：客户端断开也不能
	// 把系统留在半切换状态。
	detectCtx, detectCancel := context.WithTimeout(context.Background(), icsDetectTimeout)
	status, err := network.DetectHotspot(detectCtx)
	detectCancel()
	if err != nil {
		return map[string]any{"applied": false, "reason": "failed", "error": err.Error()}
	}
	if !status.Active {
		return map[string]any{"applied": false, "reason": "not-running"}
	}
	switchCtx, switchCancel := context.WithTimeout(context.Background(), icsOpTimeout)
	defer switchCancel()
	// 先落「准备切换」的占位元数据，再动 ICS：角色是在 PowerShell 脚本里改的，
	// 脚本执行中途被强杀时进程没有任何机会写回元数据，快照就成了「有 Sharing、
	// 没有 Hotspot」—— 那种形状要么被自愈当成无事发生（热点共享一直坏下去），
	// 要么只能靠事后猜。留痕这一步把窗口封死。
	baseline.Hotspot = &network.HotspotMeta{Applied: true, Path: network.HotspotPathPending}
	if err := network.SaveSnapshot(snapshotPath, baseline); err != nil {
		return map[string]any{"applied": false, "reason": "failed", "error": "保存热点共享状态: " + err.Error()}
	}
	meta, switchErr := switchHotspotTopology(switchCtx, status, snapshot, func(pending network.HotspotMeta) error {
		baseline.Hotspot = &pending
		return network.SaveSnapshot(snapshotPath, baseline)
	})
	if switchErr != nil {
		// 切换没成：把共享角色还原。热点本身有没有被拉回来由
		// switchHotspotTopology 负责（WinRT 失败时它会用探测到的原上游当场
		// 拉起）；只有「热点还关着」时它才会带回一份 winrt 记录 —— 把它留在
		// 基线里，下次启动的自愈才有机会再拉一次。热点没被碰过、或已经恢复时
		// 必须清掉标记，否则停止时会白跑一次还原。
		baseline.Hotspot = nil
		if meta != nil && meta.OriginalProfile != "" {
			baseline.Hotspot = meta
		}
		_ = network.SaveSnapshot(snapshotPath, baseline)
		rollbackCtx, rollbackCancel := context.WithTimeout(context.Background(), icsRecoverTimeout)
		rollbackErr := network.RestoreICSSharing(rollbackCtx, snapshot)
		rollbackCancel()
		if rollbackErr != nil {
			return map[string]any{"applied": false, "reason": "failed",
				"error": fmt.Sprintf("%v；回滚失败: %v", switchErr, rollbackErr)}
		}
		return map[string]any{"applied": false, "reason": "failed", "error": switchErr.Error()}
	}
	baseline.Hotspot = meta
	if err := network.SaveSnapshot(snapshotPath, baseline); err != nil {
		// 元数据落不了盘 → 停止时无法还原 → 也算失败并回滚。同样换新 ctx：
		// 切换可能已经把 switchCtx 的预算用光。
		rollbackCtx, rollbackCancel := context.WithTimeout(context.Background(), icsRecoverTimeout)
		defer rollbackCancel()
		var rollbackErrs []string
		if meta.Path == "winrt" {
			// 用恢复版而不是还原版：切换成功后热点一定在跑，跑不起来的状态
			// 恰恰是最需要拉起来的。
			if recoverErr := network.RecoverWinRT(rollbackCtx, meta.OriginalProfile); recoverErr != nil {
				rollbackErrs = append(rollbackErrs, recoverErr.Error())
			}
		}
		if icsErr := network.RestoreICSSharing(rollbackCtx, snapshot); icsErr != nil {
			rollbackErrs = append(rollbackErrs, icsErr.Error())
		}
		message := "保存热点共享状态: " + err.Error()
		if len(rollbackErrs) > 0 {
			message += "；回滚失败: " + strings.Join(rollbackErrs, "; ")
		}
		return map[string]any{"applied": false, "reason": "failed", "error": message}
	}
	// restarted=true 表示本路径重启过移动热点（WinRT 路径必然 stop→start），
	// 前端据此把“热点短暂断开”作为预期事件记入日志而不是当成故障。
	return map[string]any{"applied": true, "path": meta.Path, "restarted": meta.Path == "winrt"}
}

// switchHotspotTopology 路径选择：识别到热点私有侧网卡 → 经典 ICS 切换；
// 否则（新 WDI 驱动无独立虚拟适配器）或经典路径失败 → WinRT 重绑兜底。
//
// persistPending 在停掉热点之前被调用，用来把「原上游」写进快照：tethering 的
// 停与重开在同一个脚本里，进程被杀在中间时热点会停在关闭状态，而脚本的输出
// 要跑完才有 —— 不先落盘，下次启动就没有东西可还原。
//
// WinRT 路径的全部前提是「知道原上游」：探测不到就不切换。那个脚本会先停
// 热点、再绑 TUN，没有可恢复的上游等于做一件无法撤销的事 —— 失败时用户的
// 热点停着、其他设备断网，而程序没有任何办法把它拉回来。
func switchHotspotTopology(ctx context.Context, status network.HotspotStatus, snapshot network.Snapshot,
	persistPending func(network.HotspotMeta) error) (*network.HotspotMeta, error) {
	var icsErr error
	if status.PrivateAlias != "" {
		if _, err := network.SwitchICS(ctx, status.PrivateAlias); err == nil {
			return &network.HotspotMeta{Applied: true, Path: "ics", PrivateIP: status.PrivateIP}, nil
		} else {
			icsErr = err
			// 经典路径可能已改动角色：先回滚再走兜底，避免两套状态叠加。
			if rollbackErr := network.RestoreICSSharing(ctx, snapshot); rollbackErr != nil {
				return nil, fmt.Errorf("ics: %v（回滚失败: %v）", icsErr, rollbackErr)
			}
		}
	}
	probedProfile := network.ProbeWinRTOriginalProfile(ctx)
	if probedProfile == "" {
		return nil, fmt.Errorf("未能识别移动热点当前的上游连接，已跳过切换（热点保持原样）")
	}
	if persistPending != nil {
		if err := persistPending(network.HotspotMeta{
			Applied: true, Path: "winrt", PrivateIP: status.PrivateIP, OriginalProfile: probedProfile,
		}); err != nil {
			return nil, fmt.Errorf("保存热点共享原上游: %w", err)
		}
	}
	result, err := network.SwitchWinRT(ctx, probedProfile)
	if err != nil {
		// 脚本里的停与启不是原子的：TUN 绑定失败、或者脚本被超时/强杀打断，
		// 热点都可能停在关闭状态（脚本自己的回滚未必跑到）。
		//
		// 只在「热点可能还停着」时才去恢复：准备阶段的失败（TUN/原上游连接
		// 不存在、热点本来就没开）热点分毫未动，脚本自己回滚成功时也已经在
		// 原上游上跑着了 —— 这两种情况再去「恢复」会白白把它停一次，甚至因为
		// 同一个原因再也拉不起来。恢复必须用新 ctx：切换失败往往就是超时，
		// 复用那个 ctx 等于立刻放弃。
		var down *network.HotspotMeta
		switch {
		case result.Stage == "recovered":
			// 脚本自己已经把热点拉回原上游，错误消息里也写明了，不再重复一次。
			err = fmt.Errorf("winrt: %w", err)
		case result.NeedsHotspotRecovery():
			if recoverErr := recoverWinRTHotspot(probedProfile); recoverErr != nil {
				err = fmt.Errorf("winrt: %w；热点未能自动恢复到 %s（%v），请手动打开移动热点", err, probedProfile, recoverErr)
				// 热点还关着：把 winrt 记录留在基线里，下次启动的自愈走的是
				// 「热点关着也拉起」的恢复路径，还能再试一次 —— 清掉标记就等于
				// 连重试的机会都没有了（正常停止会删快照，所以这条只对「本次
				// 会话没有正常停止」的情况生效）。
				down = &network.HotspotMeta{Applied: true, Path: "winrt", PrivateIP: status.PrivateIP, OriginalProfile: probedProfile}
			} else {
				err = fmt.Errorf("winrt: %w；热点已恢复到原上游 %s", err, probedProfile)
			}
		default:
			err = fmt.Errorf("winrt: %w（热点未改动）", err)
		}
		if icsErr != nil {
			return down, fmt.Errorf("ics: %v; %v", icsErr, err)
		}
		return down, err
	}
	originalProfile := result.OriginalProfile
	if originalProfile == "" {
		originalProfile = probedProfile
	}
	return &network.HotspotMeta{Applied: true, Path: "winrt", PrivateIP: status.PrivateIP, OriginalProfile: originalProfile}, nil
}

// recoverWinRTHotspot 在 WinRT 切换失败后把热点拉回原上游。它必须用新的 ctx：
// 切换失败往往就是超时，复用那个 ctx 会立刻失败、等于没试。
func recoverWinRTHotspot(originalProfile string) error {
	recoverCtx, cancel := context.WithTimeout(context.Background(), icsRecoverTimeout)
	defer cancel()
	return network.RecoverWinRT(recoverCtx, originalProfile)
}

func (h *helper) stopProxy(writer http.ResponseWriter, request *http.Request) {
	if !requireMethod(writer, request, http.MethodPost) {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()

	// 顺序与失败策略都收在 internal/lifecycle：还原热点 → 关 TUN → 停核 →
	// 重读 → 清路由 → 删快照。用 Background 而不是请求上下文：客户端断开
	// 不能把一次热点还原砍在半截。
	result, stopErr := runStopSession(context.Background(), h.root)
	h.logStopResult(result)
	if stopErr != nil {
		writeJSON(writer, http.StatusInternalServerError, map[string]string{"error": stopErr.Error()})
		return
	}
	// 免流已停：移除 USB 共享的 adb reverse 隧道（非阻断，失败只记日志）。
	h.clearUSBShare()
	// 记下停止完成的时刻：紧接着的 IPv6 前置检查据此判断"还在过渡态"。
	h.markStopped()
	// 不论热点还原成败都回 200：否则前端会把"已停止"读成"还在运行"。失败
	// 通过结构化字段回传，快照保留给下次启动自愈。
	response := map[string]any{"running": false}
	if result.RestoreErr != nil {
		response["restoreError"] = result.RestoreErr.Error()
	}
	if result.RestoreSkipped != nil {
		response["restoreSkipped"] = result.RestoreSkipped.Error()
	}
	writeJSON(writer, http.StatusOK, response)
}

func (h *helper) registerWarp(writer http.ResponseWriter, request *http.Request) {
	if !requireMethod(writer, request, http.MethodPost) {
		return
	}
	var input registerRequest
	if !readJSONBody(writer, request, 4<<10, &input) {
		return
	}
	if strings.TrimSpace(input.Name) == "" {
		input.Name = "freev6-windows"
	}
	device, err := warp.NewClient(nil).Register(request.Context(), input.Name)
	if err != nil {
		writeJSON(writer, http.StatusBadGateway, map[string]string{"error": describeWarpError(err), "detail": err.Error(), "code": "warp-register"})
		return
	}
	if err := writePrivateJSON(filepath.Join(h.root, "state", "warp.json"), device); err != nil {
		writeJSON(writer, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(writer, http.StatusOK, map[string]any{"registered": true, "deviceId": device.DeviceID})
}

func (h *helper) loadSettings() (settings, error) {
	var current settings
	data, err := os.ReadFile(filepath.Join(h.root, "config", "settings.json"))
	if err != nil {
		return current, err
	}
	if err := json.Unmarshal(data, &current); err != nil {
		return current, err
	}
	if current.CampusCIDRs == nil {
		current.CampusCIDRs = defaultCampusCIDRs()
	}
	if current.Blacklist == nil {
		current.Blacklist = []string{}
	}
	// UUID 校验按去空白后的值判定，读取时统一规范化，避免历史/手工写入的
	// 首尾空白一路带进 YAML、链接或 profile key 比较。
	current.USBShareUUID = strings.TrimSpace(current.USBShareUUID)
	return current, nil
}

// jsonKeyPresent reports whether the top level of a JSON object body carries
// the given key. Used by the settings PUT so an omitted field means "leave the
// stored value alone" rather than "reset to false" (bool zero value).
func jsonKeyPresent(body []byte, key string) bool {
	var probe map[string]json.RawMessage
	if err := json.Unmarshal(body, &probe); err != nil {
		return false
	}
	_, ok := probe[key]
	return ok
}

// mergeStartSettings overlays a proxy-start request onto the stored settings:
// mode/campus CIDRs/devMode reflect what actually started, while fields the
// request never carries (the manually edited blacklist) are preserved.
func mergeStartSettings(stored settings, input proxyRequest) settings {
	stored.Mode = input.Mode
	stored.CampusCIDRs = input.CampusCIDRs
	stored.DevMode = input.DevMode
	return stored
}

func (h *helper) saveSettings(current settings) error {
	path := filepath.Join(h.root, "config", "settings.json")
	data, err := json.MarshalIndent(current, "", "  ")
	if err != nil {
		return err
	}
	return fsutil.WriteFileAtomic(path, append(data, '\n'), 0o600)
}

// overwriteSettings 无条件写入一份设置，不读旧文件。
//
// 只给 reset 用：updateSettings 为了不掩盖损坏会拒绝覆盖坏文件，而 reset 的
// 职责恰恰是把那份坏文件换掉。常规保存必须继续走 updateSettings。
func (h *helper) overwriteSettings(value settings) error {
	h.settingsMu.Lock()
	defer h.settingsMu.Unlock()
	return h.saveSettings(value)
}

// updateSettings runs fn under the settings write lock: it re-reads the stored
// settings, lets fn mutate them in place, then persists atomically. Every
// handler that performs a settings read-modify-write must go through here so
// concurrent writers cannot clobber each other. Side effects (network fetch,
// schtasks, chain parsing) should be completed before this call. A corrupt
// settings file is surfaced as an error instead of being silently overwritten.
func (h *helper) updateSettings(fn func(*settings) error) error {
	h.settingsMu.Lock()
	defer h.settingsMu.Unlock()
	current, err := h.loadSettings()
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("settings.json 无法解析，请在设置中重置: %w", err)
	}
	if err != nil {
		current = defaultSettings()
	}
	if fnErr := fn(&current); fnErr != nil {
		return fnErr
	}
	return h.saveSettings(current)
}

// mergeSettingsOnto copies the "omitted means keep stored value" fields from
// src into dst, so a partial PUT never silently resets chain/cloud/hotspot/etc.
// to their zero values.
func mergeSettingsOnto(dst *settings, src settings, body []byte) {
	if dst.Blacklist == nil {
		dst.Blacklist = src.Blacklist
	}
	if !jsonKeyPresent(body, "autoRunProxy") {
		dst.AutoRunProxy = src.AutoRunProxy
	}
	if !jsonKeyPresent(body, "hotkeyEnabled") {
		dst.HotkeyEnabled = src.HotkeyEnabled
	}
	if !jsonKeyPresent(body, "hotspotShare") {
		dst.HotspotShare = src.HotspotShare
	}
	if !jsonKeyPresent(body, "usbShare") {
		dst.USBShare = src.USBShare
	}
	if !jsonKeyPresent(body, "adbPath") {
		dst.ADBPath = src.ADBPath
	}
	if !jsonKeyPresent(body, "usbShareUuid") {
		dst.USBShareUUID = src.USBShareUUID
	}
	if !jsonKeyPresent(body, "chainEnabled") {
		dst.ChainEnabled = src.ChainEnabled
	}
	if !jsonKeyPresent(body, "chainSourceType") {
		dst.ChainSourceType = src.ChainSourceType
	}
	if !jsonKeyPresent(body, "chainSourceUrl") {
		dst.ChainSourceURL = src.ChainSourceURL
	}
	if !jsonKeyPresent(body, "cloudEnabled") {
		dst.CloudEnabled = src.CloudEnabled
	}
	if !jsonKeyPresent(body, "cloudSourceUrl") {
		dst.CloudSourceURL = src.CloudSourceURL
	}
	if !jsonKeyPresent(body, "cloudUpdatedAt") {
		dst.CloudUpdatedAt = src.CloudUpdatedAt
	}
	if !jsonKeyPresent(body, "portalHost") {
		dst.PortalHost = src.PortalHost
	}
}

func readDevice(path string) (warp.Device, error) {
	var device warp.Device
	data, err := os.ReadFile(path)
	if err != nil {
		return device, err
	}
	if err := json.Unmarshal(data, &device); err != nil {
		return device, err
	}
	return device, nil
}

func writePrivateJSON(path string, value any) error {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	return fsutil.WriteFileAtomic(path, append(data, '\n'), 0o600)
}

func executableRoot() string {
	if configuredRoot := strings.TrimSpace(os.Getenv("FREEV6_ROOT")); configuredRoot != "" {
		return configuredRoot
	}
	executable, err := os.Executable()
	if err != nil {
		return "."
	}
	root := filepath.Dir(executable)
	if strings.EqualFold(filepath.Base(root), "state") {
		return filepath.Dir(root)
	}
	return root
}

func withCORS(next http.Handler) http.Handler {
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		// Echo the Origin only when it is allow-listed; a foreign origin gets
		// no Access-Control-Allow-Origin, so the browser never exposes the
		// response to it. OPTIONS is answered further down the chain (after the
		// Host/Origin guard, before the token check).
		if origin := request.Header.Get("Origin"); origin != "" && allowedOrigin(origin) {
			writer.Header().Set("Access-Control-Allow-Origin", origin)
			writer.Header().Add("Vary", "Origin")
		}
		// Authorization must be allow-listed or the browser preflight rejects
		// the bearer token before the request ever reaches requireAuth. POST
		// and DELETE were both missing from this list even though action
		// endpoints use them — a rejected preflight surfaces in the UI as an
		// opaque "Failed to fetch" (chain-clear's DELETE hit exactly this).
		writer.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization")
		writer.Header().Set("Access-Control-Allow-Methods", "GET, PUT, POST, DELETE, OPTIONS")
		next.ServeHTTP(writer, request)
	})
}

func writeJSON(writer http.ResponseWriter, status int, value any) {
	writer.Header().Set("Content-Type", "application/json")
	// Polled GETs (/status, /runtime, ...) must not enter WebView2's HTTP cache:
	// loopback JSON changes every second and stale entries only add disk writes.
	writer.Header().Set("Cache-Control", "no-store")
	writer.WriteHeader(status)
	_ = json.NewEncoder(writer).Encode(value)
}

// describeWarpError 把 registerWarp 的原始错误翻成用户能行动的中文。
// detail 字段仍回传英文原文，排障不受影响。
func describeWarpError(err error) string {
	if err == nil {
		return ""
	}
	msg := err.Error()
	lower := strings.ToLower(msg)
	switch {
	case strings.Contains(lower, "x509"), strings.Contains(lower, "certificate"),
		strings.Contains(lower, "not yet valid"), strings.Contains(lower, "has expired"),
		strings.Contains(lower, "tls"):
		return "注册失败：TLS 证书校验未通过，请校准系统时间后重试"
	case errors.Is(err, context.DeadlineExceeded),
		strings.Contains(lower, "timeout"), strings.Contains(lower, "timed out"),
		strings.Contains(lower, "context deadline"), strings.Contains(lower, "connection refused"),
		strings.Contains(lower, "no such host"), strings.Contains(lower, "unreachable"):
		return "注册失败：连接 Cloudflare 超时或不可达，请检查网络后重试"
	case strings.Contains(lower, "http 4"):
		return "注册失败：Cloudflare 拒绝了请求，请稍后重试"
	case strings.Contains(lower, "http 5"):
		return "注册失败：Cloudflare 服务暂时不可用，请稍后重试"
	default:
		return "注册失败：网络异常，请检查网络后重试"
	}
}

func errorText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func diagnosticError(err error, logPath string) string {
	message := err.Error()
	tail, tailErr := readFileTail(logPath, 4000)
	if tailErr != nil || tail == "" {
		return message
	}
	return message + "; mihomo log: " + tail
}

// readFileTail returns the last maxBytes of path without slurping the whole
// file — mihomo.log grows to tens of MB over a long session and this runs
// while holding the proxy start/stop lock.
func readFileTail(path string, maxBytes int64) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return "", err
	}
	offset := int64(0)
	if info.Size() > maxBytes {
		offset = info.Size() - maxBytes
	}
	if _, err := file.Seek(offset, io.SeekStart); err != nil {
		return "", err
	}
	data, err := io.ReadAll(file)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(data)), nil
}

// normalizeValidatedEntries 把一组需要校验的目标统一转小写、去空格；任何一项
// 非法就返回其校验错误。与 mihomo 的 normalizeCampusTargets / normalizeBlacklist
// 不同：这里**不静默丢弃空项**——用户在设置里留空应该得到提示，而不是被悄悄
// 忽略（去重与去空留给渲染阶段）。
func normalizeValidatedEntries(values []string, validate func(string) error) ([]string, error) {
	result := make([]string, 0, len(values))
	for _, value := range values {
		entry := strings.ToLower(strings.TrimSpace(value))
		if err := validate(entry); err != nil {
			return nil, err
		}
		result = append(result, entry)
	}
	return result, nil
}
