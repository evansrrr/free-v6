#![cfg_attr(not(debug_assertions), windows_subsystem = "windows")]

mod helper_client;

use std::sync::{
    atomic::{AtomicBool, AtomicU32, AtomicU8, Ordering},
    Arc, Mutex,
};
use std::time::{Duration, Instant};
use tauri::{
    menu::{Menu, MenuItem},
    tray::{MouseButton, MouseButtonState, TrayIconBuilder, TrayIconEvent},
    Manager,
};
use tauri_plugin_shell::{
    process::{CommandChild, CommandEvent},
    ShellExt,
};

struct HelperState {
    child: Mutex<Option<CommandChild>>,
    stopping: Arc<AtomicBool>,
}

// Per-launch bearer token for the helper's loopback API (127.0.0.1:13335).
// Minted once per app launch, handed to the sidecar via FREEV6_API_TOKEN and
// to the web UI through the get_api_token command; never persisted to disk.
struct ApiToken(String);

// Per-launch helper API port handshake. The helper reports the loopback port it
// actually bound on its stderr event stream (read only by this shell's spawned
// child command); state/helper.port is a human diagnostic hint and is never
// trusted for token-bearing requests. Pending until the helper publishes,
// Failed once it exits without publishing (or exits at all).
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
enum HelperPortState {
    Pending,
    Ready(u16),
    Failed,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, serde::Serialize)]
#[serde(tag = "state", rename_all = "lowercase")]
enum HelperPortReply {
    Pending,
    Failed,
    Ready { port: u16 },
}

struct HelperPort {
    state: Mutex<HelperPortState>,
}

impl HelperPort {
    fn new() -> Self {
        Self {
            state: Mutex::new(HelperPortState::Pending),
        }
    }

    fn lock_state(&self) -> std::sync::MutexGuard<'_, HelperPortState> {
        self.state
            .lock()
            .unwrap_or_else(|poisoned| poisoned.into_inner())
    }

    fn reply(&self) -> HelperPortReply {
        match *self.lock_state() {
            HelperPortState::Pending => HelperPortReply::Pending,
            HelperPortState::Failed => HelperPortReply::Failed,
            HelperPortState::Ready(port) => HelperPortReply::Ready { port },
        }
    }

    /// First report wins; later lines cannot retarget an already-ready launch.
    fn report(&self, port: u16) {
        if port == 0 {
            return;
        }
        let mut state = self.lock_state();
        if matches!(*state, HelperPortState::Pending) {
            *state = HelperPortState::Ready(port);
        }
    }

    fn mark_failed(&self) {
        *self.lock_state() = HelperPortState::Failed;
    }

    fn wait_ready(&self, deadline: Instant) -> Option<u16> {
        loop {
            let snapshot = *self.lock_state();
            match snapshot {
                HelperPortState::Ready(port) => return Some(port),
                HelperPortState::Failed => return None,
                HelperPortState::Pending => {}
            }
            if Instant::now() >= deadline {
                return None;
            }
            std::thread::sleep(Duration::from_millis(10));
        }
    }
}

// Set when the app is exiting for real (tray 退出 → app.exit). Close requests
// arriving during teardown must not be swallowed by the close-to-tray handler.
static QUITTING: AtomicBool = AtomicBool::new(false);

// Set true when the helper process has actually exited (the Terminated event
// landed). update_apply waits on this before letting NSIS overwrite files: the
// child.kill() signal is asynchronous, so without the wait the old helper can
// still hold freev6-helper.exe open while NSIS reaches its File copy. On
// Windows a running exe cannot be overwritten; the copy fails and the update
// leaves a mixed build (new shell/web + old fixed-port helper) -> "helper 连不上".
static HELPER_TERMINATED: AtomicBool = AtomicBool::new(false);

// Custom window controls for the frameless (decorations: false) window.
// Invoked from the web UI through __TAURI_INTERNALS__.invoke.

// B1: last applied WebView2 IsVisible state (see transition_active_state in
// lib.rs). All window paths converge on reconcile_webview_active, which runs
// observation, compare-and-store and controller call as ONE main-thread step:
// a bool observed on another thread (hotkey/tray) could go stale before the
// queued with_webview/eval runs and overwrite a close that landed in between.
// The desired state is therefore always derived from the live Tauri window.
static WEBVIEW_ACTIVE: AtomicU8 = AtomicU8::new(freev6_desktop::ACTIVE_STATE_UNSET);
static WEBVIEW_ACTIVE_LOCK: Mutex<()> = Mutex::new(());

fn current_webview_active(app: &tauri::AppHandle) -> bool {
    app.get_webview_window("main")
        .map(|window| {
            freev6_desktop::webview_active(
                window.is_visible().unwrap_or(false),
                window.is_minimized().unwrap_or(false),
            )
        })
        .unwrap_or(false)
}

/// MUST run on the Tauri main thread: window getters, `with_webview` and `eval`
/// then execute inline, so a hide handled on the main thread cannot
/// interleave between reading the state and applying it.
fn reconcile_webview_active_on_main(app: &tauri::AppHandle) {
    let Some(window) = app.get_webview_window("main") else {
        return;
    };
    // Policy (freev6_desktop::webview_active): tray-only/hidden pauses the
    // WebView; minimized stays active so traffic collection and the chart
    // keep running in real time.
    let active = freev6_desktop::webview_active(
        window.is_visible().unwrap_or(false),
        window.is_minimized().unwrap_or(false),
    );
    let _guard = WEBVIEW_ACTIVE_LOCK
        .lock()
        .unwrap_or_else(|poisoned| poisoned.into_inner());
    let current = WEBVIEW_ACTIVE.load(Ordering::Acquire);
    let (next, changed) = freev6_desktop::transition_active_state(current, active);
    if !changed {
        return;
    }
    WEBVIEW_ACTIVE.store(next, Ordering::Release);
    // WebView2 only renders when IsVisible=true; its controller defaults to
    // true regardless of the Tauri window's hidden/minimized state.
    #[cfg(target_os = "windows")]
    {
        let _ = window.with_webview(move |platform| {
            // SAFETY: COM call on the live controller; with_webview runs the
            // closure on the UI thread (inline here, we are already on it).
            unsafe {
                let _ = platform.controller().SetIsVisible(active);
            }
        });
    }
    // IsVisible(false) is not guaranteed to fire visibilitychange, and a
    // hidden launch already loaded the page while the host was inactive.
    let _ = window.eval(format!(
        "window.__freev6SetActive && window.__freev6SetActive({})",
        if active { "true" } else { "false" }
    ));
}

/// Re-derive the active state from the live window on the main thread. Safe to
/// call from any thread (hotkey thread, tray, commands, RunEvent handlers).
fn reconcile_webview_active(app: &tauri::AppHandle) {
    let handle = app.clone();
    let _ = app.run_on_main_thread(move || reconcile_webview_active_on_main(&handle));
}

#[tauri::command]
fn window_is_active(app: tauri::AppHandle) -> bool {
    current_webview_active(&app)
}

#[tauri::command]
fn window_minimize(app: tauri::AppHandle) {
    if let Some(window) = app.get_webview_window("main") {
        if window.minimize().is_ok() {
            reconcile_webview_active(&app);
        }
    }
}

#[tauri::command]
fn window_toggle_maximize(app: tauri::AppHandle) -> bool {
    if let Some(window) = app.get_webview_window("main") {
        // WebviewWindow has no toggle_maximize in this version — flip manually
        let maximized = window.is_maximized().unwrap_or(false);
        if maximized {
            let _ = window.unmaximize();
        } else {
            let _ = window.maximize();
        }
        return !maximized;
    }
    false
}

#[tauri::command]
fn window_maximized(app: tauri::AppHandle) -> bool {
    app.get_webview_window("main")
        .and_then(|window| window.is_maximized().ok())
        .unwrap_or(false)
}

#[tauri::command]
fn window_close(app: tauri::AppHandle) {
    if let Some(window) = app.get_webview_window("main") {
        let _ = window.close();
    }
}

#[tauri::command]
fn window_start_dragging(app: tauri::AppHandle) {
    if let Some(window) = app.get_webview_window("main") {
        let _ = window.start_dragging();
    }
}

// Un-hide the window so the quit confirmation is visible even when the app
// runs tray-only (close-to-tray or 静默启动).
#[tauri::command]
fn window_show(app: tauri::AppHandle) {
    show_main_window(&app);
}

#[tauri::command]
fn app_quit(app: tauri::AppHandle) {
    app.exit(0);
}

/* ── Local API auth (per-launch bearer token) ────────────────────── */

// Token minting, local-time formatting and the update-setup path live in
// the lib crate (R4-3) so cargo test exercises them without the
// requireAdministrator wiring.
use freev6_desktop::{generate_api_token, local_timestamp, parse_helper_start_port, update_setup_path};

#[tauri::command]
fn get_api_token(state: tauri::State<ApiToken>) -> String {
    state.0.clone()
}

#[tauri::command]
fn get_helper_port(state: tauri::State<HelperPort>) -> HelperPortReply {
    state.reply()
}

// Ask the OS for a free loopback port and hand it to the helper. A fixed port
// means any stale helper — or any unrelated program — can stop the app from
// starting, and the browser side then has to guess which helper it is talking
// to. Reserving per launch removes that whole class of failure; the listener
// is dropped immediately, so there is a tiny window where something else could
// grab it, which the helper's bind-error path and helper.log still cover.
fn reserve_helper_port() -> u16 {
    std::net::TcpListener::bind(("127.0.0.1", 0))
        .and_then(|listener| listener.local_addr())
        .map(|addr| addr.port())
        .unwrap_or(0)
}

// In-app update: stop the helper and wait until it has REALLY exited, then
// spawn the NSIS package detached (/S = silent, /FREEV6REL = our POSTINSTALL
// hook relaunched the new build), then exit.
//
// The wait is the whole point. `child.kill()` only signals termination; if
// NSIS reaches its `File /a /oname=freev6-helper.exe` copy while the old helper
// still holds the image mapped, Windows refuses to overwrite the exe, the copy
// fails, and the user is left with a MIXED build: 0.5.4 shell + web UI (which
// dial a reserved random port) but a 0.5.2 helper still pinned to :13335.
// Restarting can't fix that — only a clean reinstall could — which matches the
// field report. Waiting for the Exit event guarantees the file is unlocked
// before NSIS copies, so every component is replaced in the same run.
// `async` + spawn_blocking keeps the multi-second helper-stop/NSIS waits off
// both the Tauri main thread (UI stays responsive while the update dialog is
// shown) and the async-runtime worker pool: the helper exit event is consumed
// by a task on that same runtime to set HELPER_TERMINATED, so blocking an
// async worker through the 15s wait could starve it and abort a good update.
#[tauri::command]
async fn update_apply(app: tauri::AppHandle) -> Result<String, String> {
    tauri::async_runtime::spawn_blocking(move || update_apply_blocking(app))
        .await
        .map_err(|err| format!("更新任务异常: {err}"))?
}

fn update_apply_blocking(app: tauri::AppHandle) -> Result<String, String> {
    use std::os::windows::process::CommandExt;

    // The helper downloads to a fixed per-user cache path (updateSetupDest in
    // cmd/freev6-helper/update.go). Never accept the path from the frontend:
    // as an argument this command was "spawn any local executable" for anyone
    // who could run script in the webview, and this process is elevated.
    let installer = update_setup_path().ok_or_else(|| "安装包不存在，请重新下载".to_string())?;

    // Stop first and reap the child before touching the filesystem.
    //
    // 顺序很关键：先把 stopping 置位（否则 Terminated 事件会被当成崩溃：
    // 弹"组件异常"并 exit(1)），再请求 helper 自己停干净并退出，最后才允许
    // NSIS 覆盖文件。helper 没确认退出就装，正是混合构建的来源。
    mark_helper_stopping(&app);
    match request_helper_shutdown(&app, Duration::from_secs(6)) {
        ShutdownRequest::Accepted => {
            // helper 确认 /shutdown 后还要在退出前做 USB 反向映射清理（adb
            // 预算 8s + 服务监听关闭 5s），退出可能比以前慢；预算放宽到 15s，
            // 保持"安装必须等 helper 真正退出"的要求不变。
            if !wait_helper_terminated(Duration::from_secs(15)) {
                // 已确认收尾、只是还没退出：stopping 保持置位（它随后会退），
                // 但文件还被占着，安装必须中止。
                return Err("helper 已接受停止请求，但未在 15 秒内退出，已中止更新。请稍后重试。".into());
            }
        }
        ShutdownRequest::StoppedOnly => {
            // 旧 helper 没有 /shutdown：/proxy/stop 返回 200 说明会话已停、网络
            // 已还原，剩下的只是进程占着 exe。这时杀它是安全的，也是混合构建
            // 能完成应用内更新的唯一方式（否则旧客户端只能手动重装）。
            stop_helper(&app);
            let _ = wait_helper_terminated(Duration::from_secs(3));
        }
        ShutdownRequest::Refused => {
            // 明确没接受：helper 可能还在跑，而且不会自己退。复位 stopping，
            // 否则它之后真的崩溃时会被当成主动退出——既不弹"组件异常"也不退出。
            if !HELPER_TERMINATED.load(Ordering::Acquire) {
                clear_helper_stopping(&app);
                return Err("helper 未接受退出请求，已中止更新。请手动退出 FreeV6 后重试。".into());
            }
        }
    }
    // A mixed build left behind by an earlier failed update still runs a helper
    // this shell never spawned, so stop_helper cannot reach it: it sits on
    // :13335 holding freev6-helper.exe open, NSIS's File copy fails again and
    // the update "succeeds" without repairing anything. Exactly one app
    // instance can exist (single-instance mutex) and it just stopped its own
    // helper, so anything left with that image name is a stray.
    reap_stray_helpers(Duration::from_secs(3));
    // 兜底：reap 之后还有 helper 活着说明杀不掉，此时安装会把 exe 写成半截。
    // 进程表枚举失败/不完整时同样不能放行：不知道是否还有 helper 占着 exe。
    match classify_helper_pids(process_memory::helper_pids()) {
        HelperScan::None => {}
        HelperScan::Running => {
            clear_helper_stopping(&app);
            return Err(
                "仍有 freev6-helper 进程在运行，已中止更新。请手动退出 FreeV6 后重试。".into(),
            );
        }
        HelperScan::Unknown => {
            eprintln!("update_apply: helper process scan failed or incomplete; aborting update");
            clear_helper_stopping(&app);
            return Err("无法确认 freev6-helper 进程是否仍在运行，已中止更新。请稍后重试。".into());
        }
    }

    std::process::Command::new(&installer)
        .args(["/S", "/FREEV6REL"])
        // DETACHED_PROCESS | CREATE_NEW_PROCESS_GROUP — installer survives us
        .creation_flags(0x0000_0008 | 0x0000_0200)
        .spawn()
        .map_err(|e| format!("启动安装器失败: {e}"))?;
    app.exit(0);
    Ok("ok".into())
}

// Poll the flag set by the helper's event loop on CommandEvent::Terminated.
// Bounded by `timeout` so a stuck child can never block an update forever.
/// 等 helper 真的退出（Terminated 事件落地）。返回是否观察到退出。
fn wait_helper_terminated(timeout: Duration) -> bool {
    let deadline = Instant::now() + timeout;
    while !HELPER_TERMINATED.load(Ordering::Acquire) && Instant::now() < deadline {
        std::thread::sleep(Duration::from_millis(20));
    }
    HELPER_TERMINATED.load(Ordering::Acquire)
}

// Show (or restore) the main GUI window — shared by the tray menu item, the
// tray left-click handler and the hotkey thread. The whole sequence runs as
// one main-thread task so WebView2 is switched on before the first frame and a
// CloseRequested handled on the main thread can never be overwritten by a
// stale "active" queued from the hotkey thread.
fn show_main_window(app: &tauri::AppHandle) {
    let handle = app.clone();
    let _ = app.run_on_main_thread(move || {
        if let Some(window) = handle.get_webview_window("main") {
            let _ = window.unminimize();
            let _ = window.show();
            reconcile_webview_active_on_main(&handle);
            let _ = window.set_focus();
        }
    });
}

// The ONLOGON autostart task launches the exe with --autostart; Task
// Manager's Startup tab toggle lives in StartupApproved\Run\FreeV6 (first
// byte 02 = enabled, 03 = user-disabled). A missing value means the toggle
// was never used → allow (Windows treats absence as enabled). Read through
// reg.exe: std-only, no extra crate.
fn task_manager_allows_autostart() -> bool {
    let output = std::process::Command::new("reg")
        .args([
            "query",
            r"HKCU\Software\Microsoft\Windows\CurrentVersion\Explorer\StartupApproved\Run",
            "/v",
            "FreeV6",
        ])
        .output();
    match output {
        Ok(out) if out.status.success() => {
            let text = String::from_utf8_lossy(&out.stdout);
            text.lines()
                .find_map(|line| line.split("REG_BINARY").nth(1))
                .map(|hex| hex.trim().starts_with("02"))
                .unwrap_or(true)
        }
        _ => true,
    }
}

// Tray-only launch decision: visibility is governed SOLELY by 静默启动
// (设置 → 通用). The logon task still passes --minimized/--autostart (the
// latter is required by the Task-Manager-toggle gate in main()), but those
// flags must no longer force-hide the window — previously boot autostart
// never showed the main window even with 静默启动 off. Old scheduled tasks
// that already carry the flags keep working; only the setting matters.
// Both this and the F6 hotkey read the flag from config/settings.json next
// to the exe (the helper persists the fields there); whitespace is stripped
// first so hand-edited spacing still matches.
fn settings_flag(name: &str) -> bool {
    std::env::current_exe()
        .ok()
        .and_then(|exe| {
            exe.parent()
                .map(|dir| dir.join("config").join("settings.json"))
        })
        .and_then(|path| std::fs::read_to_string(path).ok())
        .map(|raw| {
            let compact: String = raw.chars().filter(|c| !c.is_whitespace()).collect();
            compact.contains(&format!("\"{name}\":true"))
        })
        .unwrap_or(false)
}

fn should_show_window() -> bool {
    !settings_flag("silentStart")
}

/* ── Global hotkey (设置 → 通用「快捷键」) ─────────────────────────── */
// F6 opens the main window even while it is hidden (close-to-tray,
// --minimized, 静默启动). RegisterHotKey binds the hot key to the thread
// that registers it, so a dedicated thread owns BOTH the registration and
// the GetMessage loop that receives WM_HOTKEY. The web UI toggles it at
// runtime via hotkey_set → PostThreadMessageW to that thread; the
// acknowledgment travels back over a channel so a busy F6 (already taken by
// another app) fails the GUI switch instead of silently doing nothing.
// Raw Win32 FFI instead of a crate: nothing else from user32 is needed and
// Cargo.lock stays untouched.
const HOTKEY_ID: i32 = 0x4635_0001; // 'F'6… arbitrary unique id
const HOTKEY_VK_F6: u32 = 0x75;
const HOTKEY_MOD_NOREPEAT: u32 = 0x4000;
const WM_HOTKEY: u32 = 0x0312;
// WM_APP + 1: wParam 1 → register, 0 → unregister (payload from hotkey_set)
const WM_HOTKEY_CMD: u32 = 0x8001;

static HOTKEY_THREAD_ID: AtomicU32 = AtomicU32::new(0);
static HOTKEY_ACK: Mutex<Option<std::sync::mpsc::Sender<bool>>> = Mutex::new(None);

// Win32 MSG. Only message/wParam are read; layout is asserted below and the
// struct is deliberately LARGER than the SDK's MSG so GetMessageW can never
// write past our buffer. Field names mirror the SDK (hence non_snake_case).
#[repr(C)]
#[derive(Default)]
#[allow(non_snake_case)]
struct Win32Msg {
    hwnd: isize,
    message: u32,
    wParam: usize,
    lParam: isize,
    time: u32,
    pt_x: i32,
    pt_y: i32,
    l_private: u32,
    _extra: [u32; 8],
}

const _: () = assert!(std::mem::offset_of!(Win32Msg, message) == 8);
const _: () = assert!(std::mem::offset_of!(Win32Msg, wParam) == 16);

#[link(name = "user32")]
extern "system" {
    fn RegisterHotKey(hWnd: isize, id: i32, fsModifiers: u32, vk: u32) -> i32;
    fn UnregisterHotKey(hWnd: isize, id: i32) -> i32;
    fn GetMessageW(lpMsg: *mut Win32Msg, hWnd: isize, filterMin: u32, filterMax: u32) -> i32;
    fn PeekMessageW(lpMsg: *mut Win32Msg, hWnd: isize, filterMin: u32, filterMax: u32, remove: u32) -> i32;
    fn PostThreadMessageW(idThread: u32, msg: u32, wParam: usize, lParam: isize) -> i32;
    fn MessageBoxW(hWnd: isize, lpText: *const u16, lpCaption: *const u16, uType: u32) -> i32;
}

#[link(name = "shell32")]
extern "system" {
    fn ShellExecuteW(
        hwnd: isize,
        operation: *const u16,
        file: *const u16,
        parameters: *const u16,
        directory: *const u16,
        show: i32,
    ) -> isize;
}

#[link(name = "kernel32")]
extern "system" {
    fn GetCurrentThreadId() -> u32;
    fn CreateMutexW(attributes: *mut u8, initial_owner: i32, name: *const u16) -> *mut u8;
    fn GetLastError() -> u32;
}

// Runs on its own thread: registers `vk` (when initially_enabled) and pumps
// WM_HOTKEY forever, invoking `on_hotkey` on every press. `vk` is a parameter
// so tests can grab an unused key (VK_F24) instead of fighting over F6.
fn start_hotkey_thread(
    on_hotkey: impl Fn() + Send + 'static,
    initially_enabled: bool,
    vk: u32,
) {
    std::thread::spawn(move || {
        let mut msg = Win32Msg::default();
        unsafe {
            // PeekMessageW creates this thread's message queue. PostThreadMessageW
            // fails against a thread with no queue, so the id is published only
            // AFTER this call.
            PeekMessageW(&mut msg, 0, 0, 0, 0);
        }
        HOTKEY_THREAD_ID.store(unsafe { GetCurrentThreadId() }, Ordering::SeqCst);

        let mut registered = false;
        if initially_enabled {
            registered = unsafe { RegisterHotKey(0, HOTKEY_ID, HOTKEY_MOD_NOREPEAT, vk) } != 0;
            if !registered {
                eprintln!("hotkey: registration failed (key already taken by another app?)");
            }
        }

        while unsafe { GetMessageW(&mut msg, 0, 0, 0) } > 0 {
            if msg.message == WM_HOTKEY && msg.wParam == HOTKEY_ID as usize {
                on_hotkey();
            } else if msg.message == WM_HOTKEY_CMD {
                let want = msg.wParam != 0;
                let ok = if want == registered {
                    true // idempotent — nothing to do
                } else if want {
                    registered = unsafe { RegisterHotKey(0, HOTKEY_ID, HOTKEY_MOD_NOREPEAT, vk) } != 0;
                    registered
                } else {
                    unsafe { UnregisterHotKey(0, HOTKEY_ID) };
                    registered = false;
                    true
                };
                // Hand the result back to hotkey_set (None if it gave up waiting).
                if let Some(tx) = HOTKEY_ACK.lock().ok().and_then(|mut g| g.take()) {
                    let _ = tx.send(ok);
                }
            }
        }
    });
}

// Register/unregister F6 at runtime (设置 → 通用「快捷键」). Blocking wait on
// the hotkey thread's ack, but it normally answers in well under a millisecond;
// the timeout only bounds the pathological "thread not pumping" case.
#[tauri::command]
fn hotkey_set(enabled: bool) -> Result<(), String> {
    let tid = HOTKEY_THREAD_ID.load(Ordering::SeqCst);
    if tid == 0 {
        return Err("热键线程未就绪".into());
    }
    let (tx, rx) = std::sync::mpsc::channel();
    {
        let mut guard = HOTKEY_ACK.lock().map_err(|_| "热键状态锁不可用".to_string())?;
        *guard = Some(tx);
    }
    if unsafe { PostThreadMessageW(tid, WM_HOTKEY_CMD, enabled as usize, 0) } == 0 {
        if let Ok(mut guard) = HOTKEY_ACK.lock() {
            *guard = None;
        }
        return Err("热键设置消息投递失败".into());
    }
    match rx.recv_timeout(std::time::Duration::from_millis(1500)) {
        Ok(true) => Ok(()),
        Ok(false) => Err("F6 已被其他软件占用，快捷键注册失败".into()),
        Err(_) => {
            if let Ok(mut guard) = HOTKEY_ACK.lock() {
                *guard = None;
            }
            Err("热键线程未响应".into())
        }
    }
}

/* ── Memory usage (dashboard performance card) ─────────────────────── */
// 口径与任务管理器「内存」列一致：专用工作集（Private Working Set）。总工作集
// 会把共享 DLL 页在每个进程里重复计入，多进程相加后严重虚高。
// 应用段 = 主进程 + 其下所有 msedgewebview2 子进程（browser/渲染/GPU），
// 不含 helper 与内核；内核段 = state/mihomo.pid 指向的 mihomo 进程。
// 采样细节见 process_memory.rs：轻量进程发现 + 单进程专用工作集计数器。

#[derive(serde::Serialize)]
struct MemoryUsage {
    app: u64,
    kernel: u64,
}

#[cfg(windows)]
fn kernel_pid() -> Option<u32> {
    let exe = std::env::current_exe().ok()?;
    let raw = std::fs::read_to_string(exe.parent()?.join("state").join("mihomo.pid")).ok()?;
    raw.trim().parse::<u32>().ok()
}

#[cfg(windows)]
mod process_memory;

// `(async)` 让同步采样跑在 Tauri 的 async runtime 上而不是主线程；仪表盘
// 每 3 s 一次的刷新不再阻塞窗口事件循环。
#[tauri::command(async)]
fn get_memory_usage() -> MemoryUsage {
    #[cfg(windows)]
    {
        process_memory::sample(kernel_pid())
    }
    #[cfg(not(windows))]
    {
        MemoryUsage { app: 0, kernel: 0 }
    }
}

/* ── Window background (液态玻璃主题) ─────────────────────────────── */
// 应用/清除窗口级背景效果。mode ∈ { default, wallpaper, acrylic, mica }。
// default/wallpaper：清除 OS 模糊，由网页 CSS 绘制背景（不透明）；
// acrylic/mica：window-vibrancy 调用 Windows 合成 API 模糊真实桌面，
// 此时网页 html/body 背景为透明以透出效果。dark 决定云母/亚克力深浅。
// 返回实际生效的模式（mica 在 Win10 或新版 Win11 上不可见/不可用时降级）。
#[tauri::command]
fn set_background(app: tauri::AppHandle, mode: String, dark: Option<bool>) -> Result<String, String> {
    let window = app.get_webview_window("main").ok_or("主窗口未就绪")?;
    // 先清除既有效果（跨版本/系统差异导致的失败可忽略，最坏残留一次）。
    let _ = window_vibrancy::clear_acrylic(&window);
    let _ = window_vibrancy::clear_mica(&window);
    let _ = window_vibrancy::clear_blur(&window);

    // 亚克力 tint：alpha 压到 90，避免盖死背后桌面。Win11 22523+ 下该值被
    // 忽略（走 DWM 的 TRANSIENTWINDOW 实时模糊），仅 Win10 生效。
    let tint: window_vibrancy::Color = if dark.unwrap_or(true) {
        (24, 24, 28, 90)
    } else {
        (240, 240, 245, 90)
    };

    let applied = match mode.as_str() {
        // 用户诉求是「模糊背后桌面/其他窗口」，亚克力是实时模糊的正确效果；
        // 云母只是取壁纸的淡效果。云母失败/不可用时自动落到亚克力。
        "mica" => {
            if window_vibrancy::apply_mica(&window, dark).is_ok() {
                "mica"
            } else if window_vibrancy::apply_acrylic(&window, Some(tint)).is_ok() {
                "acrylic"
            } else {
                "default"
            }
        }
        // blur 同属「模糊背后内容」，样式并入亚克力，所以两个分支返回同一个值。
        // clippy 建议把它塌成 match guard，但那会把两个副作用调用写进 guard——
        // 可读性更差，显式 allow 更诚实。
        #[allow(clippy::if_same_then_else)]
        "acrylic" => {
            if window_vibrancy::apply_acrylic(&window, Some(tint)).is_ok() {
                "acrylic"
            } else if window_vibrancy::apply_blur(&window, Some(tint)).is_ok() {
                "acrylic" // blur 同属「模糊背后内容」，样式并入亚克力
            } else {
                "default"
            }
        }
        _ => "default",
    };
    Ok(applied.to_string())
}

/* ── Single instance ────────────────────────────────────────────── */

const ERROR_ALREADY_EXISTS: u32 = 183;

// Every launch spawns its own helper and mints its own bearer token, so a
// second copy can never share :13335: its helper dies on the bind error (the
// "FreeV6 组件异常" dialog) while its webview keeps hammering the first
// helper's API with the wrong token (`helper 不可用: unauthorized`). Users hit
// this by clicking the shortcut again while the window sits in the tray.
// A named mutex makes the second copy a no-op before anything is spawned.
//
// "Local\\" = per logon session, matching the install modes (another user on
// the same machine needs their own helper, not a busy dialog). The handle is
// deliberately never closed: it has to outlive everything else in the process
// and the kernel releases it on exit.
fn claim_single_instance() -> bool {
    let name: Vec<u16> = "Local\\freev6-desktop-single-instance\0"
        .encode_utf16()
        .collect();
    let handle = unsafe { CreateMutexW(std::ptr::null_mut(), 0, name.as_ptr()) };
    if handle.is_null() {
        return true; // 创建失败：宁可放行，也不能把用户关在门外
    }
    unsafe { GetLastError() != ERROR_ALREADY_EXISTS }
}

fn warn_already_running() {
    let title: Vec<u16> = "FreeV6 已在运行".encode_utf16().chain(std::iter::once(0)).collect();
    let body: Vec<u16> = "freev6 已经在运行，无需重复打开。\n\n\
        窗口可能收在系统托盘里：单击任务栏右下角的 freev6 图标即可打开。"
        .encode_utf16()
        .chain(std::iter::once(0))
        .collect();
    unsafe {
        MessageBoxW(
            0,
            body.as_ptr(),
            title.as_ptr(),
            MB_OK | MB_ICONWARNING | MB_SETFOREGROUND,
        );
    }
}

// Kill every remaining freev6-helper.exe by image name. Used right before the
// silent installer runs, when any live helper is by definition a leftover that
// would block the file replacement. Errors are ignored: if the process is gone
// taskkill reports "not found", which is the outcome we want anyway.
fn kill_stray_helpers() {
    use std::os::windows::process::CommandExt;
    let _ = std::process::Command::new("taskkill")
        .args(["/F", "/IM", "freev6-helper.exe"])
        .creation_flags(0x0800_0000) // CREATE_NO_WINDOW
        .stdout(std::process::Stdio::null())
        .stderr(std::process::Stdio::null())
        .status();
}

fn main() {
    let autostart = std::env::args().any(|arg| arg.as_str() == "--autostart");
    // Launched by the autostart logon task: honor Task Manager's Startup tab
    // toggle before any window or tray icon exists. Manual launches have no
    // --autostart flag and always run.
    if autostart && !task_manager_allows_autostart() {
        return;
    }
    // 第二个副本拿到什么 token 都对不上第一个实例的 helper：helper 抢不到
    // 13335 会直接退出（弹"组件异常"），前端则对着旧 helper 刷 unauthorized。
    // 在最小化启动、托盘驻留的场景下用户很容易重复点图标，所以这一步必须
    // 在任何窗口/子进程之前。开机自启撞上已在运行的实例时静默退出——登录
    // 瞬间弹一个"已在运行"的模态框纯属噪音。
    if !claim_single_instance() {
        if !autostart {
            warn_already_running();
        }
        return;
    }
    tauri::Builder::default()
        .plugin(tauri_plugin_opener::init())
        .plugin(tauri_plugin_shell::init())
        .setup(|app| {
            // Mint the API token BEFORE spawning the sidecar so the helper
            // and the webview always share the same value from first boot.
            let api_token = generate_api_token();
            app.manage(ApiToken(api_token.clone()));
            // 端口也随启动分配：固定 13335 时，任何残留进程都能让新 helper
            // 绑定失败（见 claim_single_instance / listenOrTakeOver）。
            let helper_port = reserve_helper_port();
            app.manage(HelperPort::new());
            // 启动前先清掉上一条命留下的 helper：单实例互斥成立时，任何还在
            // 跑的 freev6-helper.exe 都是孤儿。混合构建（新壳 + 旧 helper）
            // 正卡在这里——旧 helper 占着 :13335 且用的是上一任壳的 token，
            // 新壳连不上它，UI 直接显示"组件异常"，用户连更新按钮都点不到。
            // 杀掉之后本次会拉起与当前版本配套的 helper，无需重装即可自愈。
            // 先给上一任 3 秒自己退出（它会先还原网络），再强杀。
            reap_stray_helpers(Duration::from_secs(3));
            // Spawn 失败（helper 被杀软隔离/删除）→ 弹窗告知用户并退出。
            // 不能 `?`：那会一路传播成 panic（release panic=abort，用户只
            // 看到"打不开"）。return Ok(()) 跳过后续热键/托盘初始化。
            if let Err(err) = start_helper(app, &api_token, helper_port) {
                let log_hint = std::env::current_exe()
                    .ok()
                    .and_then(|p| p.parent().map(|d| d.join("state").join("helper.log")));
                warn_helper_blocked(&format!("启动 freev6-helper 失败: {err}"), log_hint.as_deref());
                app.handle().exit(1);
                return Ok(());
            }
            // F6 hotkey must work even when the window never shows (tray-only /
            // 静默启动), so it lives outside the webview: register per the
            // persisted setting before any UI exists.
            let handle = app.handle().clone();
            start_hotkey_thread(
                move || show_main_window(&handle),
                settings_flag("hotkeyEnabled"),
                HOTKEY_VK_F6,
            );
            let show = MenuItem::with_id(app, "show", "打开 FreeV6", true, None::<&str>)?;
            let quit = MenuItem::with_id(app, "quit", "退出", true, None::<&str>)?;
            let menu = Menu::with_items(app, &[&show, &quit])?;
            TrayIconBuilder::new()
                .menu(&menu)
                .icon(
                    app.default_window_icon()
                        .expect("default window icon")
                        .clone(),
                )
                .tooltip("FreeV6")
                // Left click opens the GUI directly; the context menu (打开/退出)
                // stays available on right click.
                .show_menu_on_left_click(false)
                .on_tray_icon_event(|tray, event| {
                    if let TrayIconEvent::Click {
                        button: MouseButton::Left,
                        button_state: MouseButtonState::Up,
                        ..
                    } = event
                    {
                        show_main_window(tray.app_handle());
                    }
                })
                .on_menu_event(|app, event| match event.id().as_ref() {
                    "show" => show_main_window(app),
                    // Hand off to the web UI: it confirms with the user when
                    // 免流 is still running — mihomo is an independent TUN
                    // process that would outlive the app — then invokes
                    // app_quit. If the webview isn't ready yet the eval is a
                    // no-op (quitting within ms of launch is a non-issue).
                    "quit" => {
                        if let Some(window) = app.get_webview_window("main") {
                            let _ = window.eval("window.handleTrayQuit && window.handleTrayQuit()");
                        } else {
                            app.exit(0);
                        }
                    }
                    _ => {}
                })
                .build(app)?;
            // Tray-only launch: 静默启动 on → show nothing but the tray
            // icon; otherwise the window starts hidden (tauri.conf
            // visible:false) and appears here — including boot autostart.
            if should_show_window() {
                show_main_window(app.handle());
            } else if app.get_webview_window("main").is_some() {
                // 静默启动/初始隐藏（tauri.conf visible:false）：WebView2 控制器
                // 默认仍是可见，不主动关掉会一直渲染/合成。
                reconcile_webview_active(app.handle());
            }
            Ok(())
        })
        .invoke_handler(tauri::generate_handler![
            window_minimize,
            window_is_active,
            window_toggle_maximize,
            window_maximized,
            window_close,
            window_start_dragging,
            window_show,
            app_quit,
            get_api_token,
            get_helper_port,
            hotkey_set,
            set_background,
            update_apply,
            get_memory_usage
        ])
        .build(tauri::generate_context!())
        .expect("error while building freev6")
        .run(|app, event| match event {
            // Closing the window hides it to the tray; quitting lives in the
            // tray menu (退出). Verified against tauri 2.11: CloseRequested
            // carries CloseRequestApi with prevent_close().
            tauri::RunEvent::WindowEvent {
                event: tauri::WindowEvent::CloseRequested { api, .. },
                ..
            } => {
                if !QUITTING.load(Ordering::Relaxed) {
                    api.prevent_close();
                    if let Some(window) = app.get_webview_window("main") {
                        let _ = window.hide();
                        reconcile_webview_active(app);
                    }
                }
            }
            // OS-driven window geometry changes (taskbar button, Win+Down,
            // Win+M, taskbar preview close, Alt+Tab) never go through our
            // commands and emit Resized. Minimize/restore no longer flips the
            // active state (minimized keeps collecting + drawing), but the
            // reconcile stays as a safety net: it re-derives from the live
            // window and dedupes to a no-op when nothing changed. Explicit
            // hide/show paths call reconcile_webview_active directly because
            // they do not emit Resized.
            tauri::RunEvent::WindowEvent {
                label,
                event: tauri::WindowEvent::Resized(_),
                ..
            } if label == "main" => {
                reconcile_webview_active(app);
            }
            // Programmatic exit (tray 退出) — let any late close through.
            tauri::RunEvent::ExitRequested { code: Some(_), .. } => {
                QUITTING.store(true, Ordering::Release);
            }
            tauri::RunEvent::Exit => {
                // 正常退出路径前端已经先停过免流，这里再发一次是"第二道保险"：
                // 有界等待，超时就强杀——用户不能看到窗口关不掉。
                mark_helper_stopping(app);
                let _ = request_helper_shutdown(app, Duration::from_millis(1500));
                wait_helper_terminated(Duration::from_secs(3));
                stop_helper(app);
            }
            _ => {}
        });
}

// Native message-box flags for warn_helper_blocked. MB_ICONWARNING reads as
// "something is wrong with your setup" rather than "the app crashed" — the
// right tone for an AV false-positive, where the user can actually fix it.
const MB_OK: u32 = 0x0000_0000;
const MB_OKCANCEL: u32 = 0x0000_0001;
const MB_ICONWARNING: u32 = 0x0000_0030;
const MB_SETFOREGROUND: u32 = 0x0001_0000;
const IDOK: i32 = 1;
const SW_SHOW: i32 = 5;

// The helper sidecar is either missing (quarantined/deleted by AV) or was
// killed at runtime (real-time protection removing the file behind us). A
// silent panic/exit here is exactly the "软件打不开" dead end the user hit;
// a native dialog explains the fix. Raw MessageBoxW — same no-extra-crate
// FFI rationale as the hotkey block.
fn warn_helper_blocked(detail: &str, log_path: Option<&std::path::Path>) {
    let to_wide = |s: &str| s.encode_utf16().chain(std::iter::once(0)).collect::<Vec<u16>>();
    let title: Vec<u16> = to_wide("FreeV6 组件异常");
    let mut body = "freev6 的核心组件（freev6-helper.exe）没有正常运行。\n\n\
        常见原因：\n\
        1. 已经有一个 freev6（或上次没退干净的 freev6-helper.exe）占着本地端口；\n\
        2. 杀毒软件把未签名的组件误判并隔离；\n\
        3. 安装目录被移动，组件文件缺失。\n\n\
        可以先试：任务管理器里结束所有 freev6-helper.exe，再重新打开软件。\n\
        仍不行就把下面的详细信息发给我们。"
        .to_string();
    // 日志位置按钮：弹窗已列 3 条原因，但用户不知道日志在哪。有路径时把
    // 「确定」变成“打开日志文件夹”，取消仍是关闭。
    let can_open_logs = log_path.is_some();
    if can_open_logs {
        body.push_str("\n\n点击「确定」打开日志文件夹（helper.log 在 state 子目录）。\n");
    }
    body.push_str(&format!("\n详细信息：{detail}"));
    let body: Vec<u16> = to_wide(&body);
    let flags = if can_open_logs {
        MB_OKCANCEL | MB_ICONWARNING | MB_SETFOREGROUND
    } else {
        MB_OK | MB_ICONWARNING | MB_SETFOREGROUND
    };
    let choice = unsafe { MessageBoxW(0, body.as_ptr(), title.as_ptr(), flags) };
    if can_open_logs && choice == IDOK {
        if let Some(dir) = log_path.and_then(|p| p.parent()) {
            let dir_w = to_wide(&dir.as_os_str().to_string_lossy());
            let open_w = to_wide("open");
            unsafe {
                ShellExecuteW(0, open_w.as_ptr(), dir_w.as_ptr(), std::ptr::null(), std::ptr::null(), SW_SHOW);
            }
        }
    }
}

/// 尽力删除上一轮 helper 留下的端口诊断文件。NotFound 是正常情况保持安静；
/// 其它删除错误（被目录占位/只读/ACL）返回日志文本而不阻断启动：该文件已不
/// 参与端口发现与鉴权，没理由因为删不掉旧诊断提示而让整个应用打不开。
fn remove_stale_helper_port(path: &std::path::Path) -> Option<String> {
    match std::fs::remove_file(path) {
        Ok(()) => None,
        Err(err) if err.kind() == std::io::ErrorKind::NotFound => None,
        Err(err) => Some(format!(
            "无法清理旧端口诊断文件 {}（继续启动）: {err}",
            path.display()
        )),
    }
}

fn start_helper(
    app: &mut tauri::App,
    api_token: &str,
    helper_port: u16,
) -> Result<(), Box<dyn std::error::Error>> {
    let root = std::env::current_exe()?
        .parent()
        .ok_or("freev6 executable has no parent directory")?
        .to_path_buf();
    // helper 的 stderr 落盘位置：<安装目录>\state\helper.log
    let log_path = root.join("state").join("helper.log");
    // 上一轮留下的 state/helper.port 只是人类可读诊断提示（壳的端口/鉴权
    // 不读它，只认子进程 stderr 自报）；尽力清掉避免误导排障，删不掉只记日志
    // 继续启动——诊断文件的可删性不得阻断完全健康的启动。
    let stale_port_hint = root.join("state").join("helper.port");
    if let Some(warning) = remove_stale_helper_port(&stale_port_hint) {
        append_helper_log(&log_path, &format!("shell: {warning}"));
        eprintln!("[freev6-shell] {warning}");
    }
    let mut command = app
        .shell()
        .sidecar("freev6-helper")?
        .env("FREEV6_ROOT", root.clone())
        .env("FREEV6_API_TOKEN", api_token)
        // 父进程监视：helper 发现这个 PID 消失后自己把会话停干净再退出。
        // 旧壳不传这个变量，新 helper 自动禁用监视（不影响旧版）。
        .env("FREEV6_PARENT_PID", std::process::id().to_string());
    // 0 = 预留失败，helper 自己回落到默认端口。
    if helper_port > 0 {
        command = command.env("FREEV6_API_PORT", helper_port.to_string());
    }
    HELPER_TERMINATED.store(false, Ordering::Release);
    let (mut events, child) = command.spawn()?;
    // 会话起点落盘：排障时能把 helper.log 里的会话与这次启动对应起来
    // （版本 + 端口 + root）。Go 侧随后还有一行 starting，两行都带时间戳。
    append_helper_log(
        &log_path,
        &format!(
            "shell: app version {} started helper (port {}, root {})",
            app.package_info().version,
            helper_port,
            root.display()
        ),
    );
    let stopping = Arc::new(AtomicBool::new(false));
    app.manage(HelperState {
        child: Mutex::new(Some(child)),
        stopping: stopping.clone(),
    });
    let app_handle = app.handle().clone();
    tauri::async_runtime::spawn(async move {
        // 只留最后 20 行给弹窗，足够看出 bind 失败 / 401 这类原因
        let mut recent: std::collections::VecDeque<String> = std::collections::VecDeque::new();
        while let Some(event) = events.recv().await {
            match event {
                CommandEvent::Stderr(line) => {
                    let text = String::from_utf8_lossy(&line).trim_end().to_string();
                    eprintln!("[freev6-helper] {text}");
                    // Trusted port handshake: only a line written by this
                    // spawned child on its stderr pipe is accepted.
                    if let Some(port) = parse_helper_start_port(&text) {
                        if let Some(handshake) = app_handle.try_state::<HelperPort>() {
                            handshake.report(port);
                        }
                    }
                    if !text.is_empty() {
                        append_helper_log(&log_path, &text);
                        if recent.len() == 20 {
                            recent.pop_front();
                        }
                        recent.push_back(text);
                    }
                }
                CommandEvent::Terminated(status) => {
                    // Publish the real exit before any dialog: update_apply
                    // waits on this to know freev6-helper.exe is unlocked.
                    HELPER_TERMINATED.store(true, Ordering::Release);
                    // The reported port dies with the child (or an exit before
                    // the handshake line ends Pending): never keep dialing it.
                    if let Some(handshake) = app_handle.try_state::<HelperPort>() {
                        handshake.mark_failed();
                    }
                    eprintln!("freev6-helper exited: {status:?}");
                    append_helper_log(
                        &log_path,
                        &format!("shell: helper exited ({status:?})"),
                    );
                    if !stopping.load(Ordering::Acquire) {
                        // 非主动停止：helper 自己退出了。端口被占、被 WFP/杀软
                        // 拦、组件缺失三种情况都落到这里，文案不再"一律归因
                        // 杀软"，并把 stderr 原样带出来。
                        let tail = if recent.is_empty() {
                            "（无输出）".to_string()
                        } else {
                            recent.iter().cloned().collect::<Vec<_>>().join("\n")
                        };
                        warn_helper_blocked(
                            &format!(
                                "freev6-helper 已退出（{status:?}）。\n最近输出：\n{tail}"
                            ),
                            Some(&log_path),
                        );
                        app_handle.exit(1);
                    }
                    break;
                }
                _ => {}
            }
        }
    });
    Ok(())
}

// helper 的 stderr 以前只进 eprintln，而 release 是 windows_subsystem =
// "windows"，根本没有控制台——等于整段丢弃。用户只剩"组件异常" + 前端日志
// 里一句 unauthorized，无法定位真正原因（bind 失败、端口被占、被拦截）。
// 这里追加到 <安装目录>\state\helper.log，每行带本地时间戳（此前整份日志无
// 任何时间，排障时对不上时间线），超过 256KB 只保留后半段。
fn append_helper_log(path: &std::path::Path, line: &str) {
    const MAX_LOG_BYTES: u64 = 256 * 1024;
    if let Some(dir) = path.parent() {
        let _ = std::fs::create_dir_all(dir);
    }
    if let Ok(meta) = std::fs::metadata(path) {
        if meta.len() > MAX_LOG_BYTES {
            if let Ok(body) = std::fs::read(path) {
                // R9-2：按行/UTF-8 边界截断，别让首行变成乱码。
                let keep = (body.len() / 2).max(1);
                let _ = std::fs::write(path, freev6_desktop::log_tail(&body, keep));
            }
        }
    }
    if let Ok(mut file) = std::fs::OpenOptions::new()
        .create(true)
        .append(true)
        .open(path)
    {
        use std::io::Write;
        let _ = writeln!(file, "[{}] {}", local_timestamp(), line);
    }
}

/// 标记"这是我们让它退出的"，避免 Terminated 事件走"异常退出"分支（弹窗 + exit(1)）。
fn mark_helper_stopping(app: &tauri::AppHandle) {
    if let Some(state) = app.try_state::<HelperState>() {
        state.stopping.store(true, Ordering::Release);
    }
}

/// helper 对退出请求的回应。
///
/// 三种结果必须分开：只有 `Accepted` 能让 `stopping` 保持置位。
#[derive(Debug, PartialEq)]
enum ShutdownRequest {
    /// 新 helper 的 /shutdown 返回 200：它会收尾并自己退出。
    Accepted,
    /// 旧 helper（404/405）：/proxy/stop 返回 200，会话已停、网络已还原，
    /// 但进程不会自己退。杀它是安全的。
    StoppedOnly,
    /// 明确没接受（409 / 连接失败 / 回落也失败）：helper 可能还在跑。
    Refused,
}

/// 请 helper 自己停止会话并退出。
///
/// 旧 helper 没有 /api/v1/shutdown（404/405）：回落到 /proxy/stop。它只能还原
/// 网络，进程不会退出——所以那是 `StoppedOnly`，不是"退出确认"。以前这里返回
/// true，门禁误以为它会退，等 6s 超时后把 stopping 永久留在置位状态。
fn request_helper_shutdown(app: &tauri::AppHandle, timeout: Duration) -> ShutdownRequest {
    // 只用本次 spawn 的 helper 在 stderr 事件流里自报的监听端口；用户可写的
    // state/helper.port 不再参与。Pending 时等到截止时间（冷启动可能 0.3–2.9s），
    // Failed/超时直接 Refused，绝不把 bearer token 发去猜测的 13335 或预留端口。
    let deadline = Instant::now() + timeout;
    let port = match app
        .try_state::<HelperPort>()
        .and_then(|state| state.wait_ready(deadline))
    {
        Some(port) if port > 0 => port,
        _ => return ShutdownRequest::Refused,
    };
    let remaining = deadline.saturating_duration_since(Instant::now());
    if remaining.is_zero() {
        return ShutdownRequest::Refused;
    }
    let token = app
        .try_state::<ApiToken>()
        .map(|state| state.0.clone())
        .unwrap_or_default();
    let client = helper_client::HelperClient::new(port, token, remaining);
    let shutdown = client.post("/api/v1/shutdown").ok().map(|reply| reply.status);
    // 只有"路由不存在"才值得回落；409 是在告诉你它正忙，再发一个 stop 只会
    // 在同一个互斥上空等一个超时。
    let fallback = if matches!(shutdown, Some(404) | Some(405)) {
        client.post("/api/v1/proxy/stop").ok().map(|reply| reply.status)
    } else {
        None
    };
    classify_shutdown(shutdown, fallback)
}

/// 把两次请求的状态码映射成结论。纯函数，单测覆盖全部分支：
/// 判定错了会让 stopping 永久置位（崩溃被当成主动退出）或过早复位。
fn classify_shutdown(shutdown: Option<u16>, fallback: Option<u16>) -> ShutdownRequest {
    match shutdown {
        Some(200) => ShutdownRequest::Accepted,
        Some(404) | Some(405) => match fallback {
            Some(200) => ShutdownRequest::StoppedOnly,
            _ => ShutdownRequest::Refused,
        },
        _ => ShutdownRequest::Refused,
    }
}

/// 更新被中止时复位 stopping：helper 还在跑，之后真的崩溃仍要按崩溃处理。
fn clear_helper_stopping(app: &tauri::AppHandle) {
    if let Some(state) = app.try_state::<HelperState>() {
        state.stopping.store(false, Ordering::Release);
    }
}

/// helper 进程枚举的三态结论。`Unknown`（枚举 API 失败、结果不完整，或某个
/// 存活 PID 的映像名查不到/无法确认）绝不能当成 `None`：那会让更新误以为
/// 没有 helper 占着 exe，或让残留清理跳过强杀。
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
enum HelperScan {
    None,
    Running,
    Unknown,
}

fn classify_helper_pids(
    result: Result<Vec<u32>, process_memory::EnumProcessesError>,
) -> HelperScan {
    match result {
        Ok(pids) if pids.is_empty() => HelperScan::None,
        Ok(_) => HelperScan::Running,
        Err(_) => HelperScan::Unknown,
    }
}

/// 先等残留 helper 自己退，等不到再强杀。
///
/// 单实例互斥成立时，任何还在跑的 freev6-helper.exe 都是上一任留下的孤儿。它
/// 现在有父进程监视，父一死就会先还原网络再退出——直接 taskkill 会把这次还原
/// 切成半截，热点客户端就此断网到下次启动。
/// 只有明确枚举并确认"没有 helper"才直接返回；枚举失败、结果不完整或任一
/// 存活 PID 的映像名查询失败都按未知处理，等完预算后照常强杀，不能因为读不到
/// 进程表或读不到映像名就跳过清理。
fn reap_stray_helpers(budget: Duration) {
    let deadline = Instant::now() + budget;
    let mut logged_unknown = false;
    loop {
        match classify_helper_pids(process_memory::helper_pids()) {
            HelperScan::None => return,
            HelperScan::Running => {}
            HelperScan::Unknown => {
                if !logged_unknown {
                    eprintln!(
                        "helper reap: process scan failed or incomplete; treating helper presence as unknown"
                    );
                    logged_unknown = true;
                }
            }
        }
        if Instant::now() >= deadline {
            break;
        }
        std::thread::sleep(Duration::from_millis(100));
    }
    kill_stray_helpers();
}

fn stop_helper(app: &tauri::AppHandle) {
    if let Some(state) = app.try_state::<HelperState>() {
        state.stopping.store(true, Ordering::Release);
        if let Ok(mut child) = state.child.lock() {
            if let Some(child) = child.take() {
                let _ = child.kill();
            }
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::sync::atomic::AtomicUsize;

    // update_apply must not hang when the helper never confirms termination,
    // and must return promptly once it does. Guards the bounded-wait contract
    // that keeps NSIS from copying over a still-running freev6-helper.exe.
    #[test]
    fn classifies_shutdown_outcomes() {
        assert_eq!(classify_shutdown(Some(200), None), ShutdownRequest::Accepted);
        assert_eq!(
            classify_shutdown(Some(404), Some(200)),
            ShutdownRequest::StoppedOnly,
            "an old helper restores the network but keeps running"
        );
        assert_eq!(
            classify_shutdown(Some(405), Some(200)),
            ShutdownRequest::StoppedOnly
        );
        assert_eq!(
            classify_shutdown(Some(404), Some(500)),
            ShutdownRequest::Refused,
            "a failed fallback means nothing was stopped"
        );
        assert_eq!(
            classify_shutdown(Some(409), None),
            ShutdownRequest::Refused,
            "busy is not a shutdown confirmation"
        );
        assert_eq!(classify_shutdown(None, None), ShutdownRequest::Refused);
    }

    #[test]
    fn wait_helper_terminated_is_bounded_and_reacts_to_flag() {
        HELPER_TERMINATED.store(false, Ordering::Release);
        let start = Instant::now();
        assert!(
            !wait_helper_terminated(Duration::from_millis(60)),
            "a timeout must report that the helper is still alive"
        );
        assert!(
            start.elapsed() < Duration::from_millis(300),
            "wait must respect its timeout"
        );

        HELPER_TERMINATED.store(true, Ordering::Release);
        let start = Instant::now();
        assert!(
            wait_helper_terminated(Duration::from_secs(2)),
            "a set flag must be reported as termination"
        );
        assert!(
            start.elapsed() < Duration::from_millis(100),
            "wait must return as soon as the flag is set"
        );
        HELPER_TERMINATED.store(false, Ordering::Release);
    }

    // 进程表枚举失败/不完整、或存活 PID 的映像名查询失败（ImageQuery）都必须
    // 归为 Unknown：更新前检查要中止、残留清理要继续保守强杀，都不能把
    // "读不到/不确定"当成"没有 helper"。只有完整的 Ok 列表才可能得出 None。
    #[test]
    fn helper_scan_distinguishes_empty_from_unknown() {
        use process_memory::EnumProcessesError;
        assert_eq!(classify_helper_pids(Ok(Vec::new())), HelperScan::None);
        assert_eq!(classify_helper_pids(Ok(vec![4242])), HelperScan::Running);
        assert_eq!(
            classify_helper_pids(Err(EnumProcessesError::Failed)),
            HelperScan::Unknown
        );
        assert_eq!(
            classify_helper_pids(Err(EnumProcessesError::Incomplete)),
            HelperScan::Unknown
        );
        assert_eq!(
            classify_helper_pids(Err(EnumProcessesError::ImageQuery)),
            HelperScan::Unknown
        );
    }

    // End-to-end over the real Win32 thread: enable → register, WM_HOTKEY →
    // callback, disable → unregister. Uses VK_F24 (0x87) instead of F6 so a
    // parallel test run — or any app that grabbed F6 — can't make this flaky.
    // One test only: the thread id / ack channel are process-wide statics.
    #[test]
    fn hotkey_thread_enable_press_disable() {
        const VK_F24: u32 = 0x87;
        let presses = Arc::new(AtomicUsize::new(0));
        let counter = presses.clone();
        start_hotkey_thread(move || { counter.fetch_add(1, Ordering::SeqCst); }, false, VK_F24);

        // The thread publishes its id only after PeekMessageW created its queue.
        let mut tid = 0u32;
        for _ in 0..200 {
            tid = HOTKEY_THREAD_ID.load(Ordering::SeqCst);
            if tid != 0 {
                break;
            }
            std::thread::sleep(std::time::Duration::from_millis(5));
        }
        assert_ne!(tid, 0, "hotkey thread never published its id");

        // Disabled at start → first enable must really call RegisterHotKey.
        hotkey_set(true).expect("VK_F24 registration should succeed");

        // Synthesize the WM_HOTKEY Windows sends on a press.
        unsafe {
            assert_ne!(
                PostThreadMessageW(tid, WM_HOTKEY, HOTKEY_ID as usize, 0),
                0,
                "PostThreadMessageW(WM_HOTKEY) failed"
            );
        }
        let mut got = 0;
        for _ in 0..200 {
            got = presses.load(Ordering::SeqCst);
            if got > 0 {
                break;
            }
            std::thread::sleep(std::time::Duration::from_millis(5));
        }
        assert_eq!(got, 1, "WM_HOTKEY must reach the callback exactly once");

        // Toggle off and back on — both are idempotent against live state.
        hotkey_set(false).expect("unregister should succeed");
        hotkey_set(true).expect("re-register should succeed");
        hotkey_set(true).expect("second enable is a no-op, still Ok");
        hotkey_set(false).expect("final unregister should succeed");
    }

    // 端口握手状态机：初始 Pending；只有子进程 stderr 自报才能变 Ready；
    // Pending 期间 /deadline 超时不给端口；子进程退出/握手失败后保持 Failed；
    // 重复或迟到行不能改端口。状态结构根本不含 state/helper.port 路径。
    #[test]
    fn helper_port_handshake_is_pending_until_child_reports() {
        let handshake = HelperPort::new();
        assert_eq!(handshake.reply(), HelperPortReply::Pending);
        assert_eq!(handshake.wait_ready(Instant::now()), None);
        handshake.report(0);
        assert_eq!(handshake.reply(), HelperPortReply::Pending);
        handshake.report(51234);
        assert_eq!(handshake.reply(), HelperPortReply::Ready { port: 51234 });
        handshake.report(60000);
        assert_eq!(handshake.reply(), HelperPortReply::Ready { port: 51234 });
        assert_eq!(
            handshake.wait_ready(Instant::now() + Duration::from_millis(5)),
            Some(51234)
        );

        let failed = HelperPort::new();
        failed.mark_failed();
        assert_eq!(failed.reply(), HelperPortReply::Failed);
        failed.report(12345);
        assert_eq!(failed.reply(), HelperPortReply::Failed);
        assert_eq!(failed.wait_ready(Instant::now()), None);

        let exited = HelperPort::new();
        exited.report(40000);
        exited.mark_failed();
        assert_eq!(exited.reply(), HelperPortReply::Failed);
    }

    // 诊断文件清理尽力而为：不存在/Tauri 正常删除都返回 None；被目录占位等
    // 删不掉时返回日志文本（只记日志继续），绝不阻断健康启动。
    #[test]
    fn stale_helper_port_removal_is_best_effort() {
        let dir = std::env::temp_dir().join(format!(
            "freev6-stale-port-{}-{:?}",
            std::process::id(),
            std::thread::current().id()
        ));
        std::fs::create_dir_all(&dir).expect("create temp dir");
        let path = dir.join("helper.port");

        // Missing → quiet ok (normal first launch / already cleaned).
        assert!(remove_stale_helper_port(&path).is_none());

        // Stale regular file → removed quietly.
        std::fs::write(&path, "51234\n").expect("write stale handshake");
        assert!(remove_stale_helper_port(&path).is_none());
        assert!(!path.exists(), "stale helper.port must be gone before spawn");

        // Unremovable path (a directory here) → log text, never an error that
        // aborts start_helper; the directory stays untouched.
        std::fs::create_dir_all(&path).expect("occupy helper.port with a directory");
        let warning = remove_stale_helper_port(&path).expect("unremovable hint should warn");
        assert!(
            warning.contains("helper.port") && warning.contains("继续启动"),
            "warning should name the path and continue: {warning}"
        );
        assert!(path.is_dir(), "failed removal must leave the path untouched");

        let _ = std::fs::remove_dir_all(&dir);
    }
}
