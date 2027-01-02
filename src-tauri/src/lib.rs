//! Pure helpers shared by the desktop shell (R4-3: main.rs keeps only tauri
//! glue; framework-free logic lives here so `cargo test` exercises it without
//! the requireAdministrator binary wiring):
//!
//! - per-launch API token minting (RtlGenRandom)
//! - local-time formatting for helper.log lines (GetLocalTime — std has UTC
//!   only, and one local timestamp doesn't justify a chrono dependency)
//! - the update-setup path lookup (mirrors updateSetupDest in the helper)
//! - process-table selection behind the dashboard memory card and the
//!   stale-helper reap (pure: the Windows sampler in main.rs feeds it rows)

// RtlGenRandom: one Advapi32 syscall for OS-grade randomness. Raw Win32 FFI
// per the hotkey block's rationale — no extra crate, Cargo.lock untouched.
#[link(name = "advapi32")]
extern "system" {
    fn SystemFunction036(buffer: *mut u8, length: u32) -> u8;
}

/// B1 (WebView active lifecycle): the WebView2 controller starts IsVisible=true
/// even when its Tauri window is created hidden (`visible:false` / 静默启动), and
/// wry never mirrors hide/minimize onto it. Track what was last applied so every
/// window path can call one idempotent setter without redundant COM calls or
/// duplicate JS eval. 0 = never applied yet (first call must always apply).
pub const ACTIVE_STATE_UNSET: u8 = 0;
pub const ACTIVE_STATE_OFF: u8 = 1;
pub const ACTIVE_STATE_ON: u8 = 2;

/// Returns `(next_encoded_state, changed)` for an active-state transition.
/// Kept framework-free so `cargo test` covers the dedupe without a window.
pub fn transition_active_state(current: u8, active: bool) -> (u8, bool) {
    let next = if active { ACTIVE_STATE_ON } else { ACTIVE_STATE_OFF };
    (next, current != next)
}

/// B1 active-state policy: which window states keep the WebView active
/// (rendering + JS polling).
///
/// - Tray-only (`visible == false`, incl. silent start): inactive —
///   `SetIsVisible(false)` + JS polling pause. This is the CPU/GPU saving
///   path (measured: minimized-visible CPU 4-7% -> hidden 0.1%).
/// - Minimized (`visible == true && minimized == true`): active — the user
///   wants traffic collection and chart drawing to continue in real time
///   while minimized, so the controller stays IsVisible=true (measured:
///   WebView2 keeps rendering and rAF is not throttled while minimized).
///
/// `minimized` stays in the signature so call sites read unambiguously;
/// only visibility drives the decision.
pub fn webview_active(visible: bool, _minimized: bool) -> bool {
    visible
}

#[cfg(test)]
mod active_state_tests {
    use super::*;

    #[test]
    fn first_apply_always_dispatches() {
        assert_eq!(transition_active_state(ACTIVE_STATE_UNSET, false), (ACTIVE_STATE_OFF, true));
        assert_eq!(transition_active_state(ACTIVE_STATE_UNSET, true), (ACTIVE_STATE_ON, true));
    }

    #[test]
    fn repeated_state_is_deduped_and_flips_apply_once() {
        assert_eq!(transition_active_state(ACTIVE_STATE_ON, true), (ACTIVE_STATE_ON, false));
        assert_eq!(transition_active_state(ACTIVE_STATE_OFF, false), (ACTIVE_STATE_OFF, false));
        assert_eq!(transition_active_state(ACTIVE_STATE_ON, false), (ACTIVE_STATE_OFF, true));
        assert_eq!(transition_active_state(ACTIVE_STATE_OFF, true), (ACTIVE_STATE_ON, true));
    }

    #[test]
    fn active_policy_keeps_minimized_live_and_pauses_tray_only() {
        assert!(webview_active(true, false)); // shown
        assert!(webview_active(true, true)); // minimized: keep collecting + drawing
        assert!(!webview_active(false, false)); // tray-only: pause
        assert!(!webview_active(false, true)); // hidden while minimized: pause
    }
}

/// 32 random bytes as a 64-char hex string; the value the helper checks on
/// every /api/v1 request. Panics only if the OS RNG itself fails.
pub fn generate_api_token() -> String {
    let mut bytes = [0u8; 32];
    let ok = unsafe { SystemFunction036(bytes.as_mut_ptr(), bytes.len() as u32) };
    if ok == 0 {
        panic!("SystemFunction036 (RtlGenRandom) failed");
    }
    bytes.iter().map(|b| format!("{b:02x}")).collect()
}

#[repr(C)]
#[derive(Default)]
#[allow(non_snake_case)]
struct LocalSystemTime {
    wYear: u16,
    wMonth: u16,
    wDayOfWeek: u16,
    wDay: u16,
    wHour: u16,
    wMinute: u16,
    wSecond: u16,
    wMilliseconds: u16,
}

#[link(name = "kernel32")]
extern "system" {
    fn GetLocalTime(system_time: *mut LocalSystemTime);
}

/// helper.log 的行前缀时间戳。std 只有 UTC，为一个本地时间引入 chrono 不划算
/// （与热键块同一条 "不新增 crate" 的 FFI 理由）。
pub fn local_timestamp() -> String {
    let mut st = LocalSystemTime::default();
    // SAFETY: 指向本结构体的可变引用，长度与 SDK 定义一致。
    unsafe { GetLocalTime(&mut st) };
    format!(
        "{:04}-{:02}-{:02} {:02}:{:02}:{:02}",
        st.wYear, st.wMonth, st.wDay, st.wHour, st.wMinute, st.wSecond
    )
}

/// Mirrors updateSetupDest in the helper: %LOCALAPPDATA%\FreeV6\... with a
/// temp fallback. Only an existing file is returned; the run is fail-closed.
pub fn update_setup_path() -> Option<std::path::PathBuf> {
    let cache = std::env::var_os("LOCALAPPDATA")
        .map(std::path::PathBuf::from)
        .map(|dir| dir.join("FreeV6").join("freev6-update-setup.exe"));
    if let Some(path) = cache {
        if path.is_file() {
            return Some(path);
        }
    }
    let temp = std::env::temp_dir().join("freev6-update-setup.exe");
    if temp.is_file() { Some(temp) } else { None }
}

/// log_tail 返回日志文件的后半段，切点对齐到 UTF-8 字符与行边界（R9-2）。
///
/// 直接按字节切会把多字节字符和行拦腰截断，日志抽屉首行就成了乱码，排障时
/// 会被误当成"日志损坏"。这里先退到字符边界，再跳到下一个换行之后；整段都
/// 没有换行（极端的长行）时保留对齐后的内容，至少不会是半个字符。
pub fn log_tail(body: &[u8], keep: usize) -> &[u8] {
    if keep == 0 || body.len() <= keep {
        return body;
    }
    let mut start = body.len() - keep;
    // UTF-8 续字节形如 10xxxxxx：往回退到字符起点。
    while start < body.len() && (body[start] & 0b1100_0000) == 0b1000_0000 {
        start += 1;
    }
    match body[start..].iter().position(|&byte| byte == b'\n') {
        Some(offset) => &body[start + offset + 1..],
        None => &body[start..],
    }
}

/// Parse the helper's own stderr handshake line
/// (`helper: starting root=... api=127.0.0.1:<port> pid=...`) emitted by the
/// sidecar this shell spawned. The shell treats this event-stream report as
/// the only authoritative source for the helper's bound port (the writable
/// state/helper.port file is a human diagnostic hint only): a same-user
/// process can rename a file, but it cannot inject a line into the child's
/// stderr pipe. Only loopback addresses and ports 1..=65535 are accepted.
pub fn parse_helper_start_port(line: &str) -> Option<u16> {
    let rest = line.trim().strip_prefix("helper: starting ")?;
    let (_, after_api) = rest.rsplit_once(" api=")?;
    let addr = after_api.split_whitespace().next()?;
    let (host, port) = addr.rsplit_once(':')?;
    if host != "127.0.0.1" && host != "[::1]" {
        return None;
    }
    port.parse::<u16>().ok().filter(|port| *port > 0)
}

/// Image names the desktop shell recognizes in the process table.
pub const WEBVIEW_EXE: &str = "msedgewebview2.exe";
pub const HELPER_EXE: &str = "freev6-helper.exe";

/// How a process image is classified for the shell's bookkeeping.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum ProcessKind {
    Other,
    /// WebView2 runtime process — part of the dashboard's app-memory tree.
    WebView,
    /// freev6-helper.exe — waited for / cleaned up around updates and exit.
    Helper,
}

/// One row of the process table, reduced to what the shell needs.
///
/// `parent_pid` and `private_working_set` are only filled for rows the Windows
/// sampler actually opened (WebView2 children, the desktop process, the
/// kernel); every other row only contributes its image classification.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct ProcessRow {
    pub pid: u32,
    pub parent_pid: u32,
    pub private_working_set: u64,
    pub kind: ProcessKind,
}

/// Classify a full NT image path (as returned by the kernel's
/// SystemProcessIdInformation class, e.g. `\Device\HarddiskVolume3\...\x.exe`)
/// by its file name, ASCII case-insensitively.
pub fn classify_image_utf16(path: &[u16]) -> ProcessKind {
    let name = path
        .rsplit(|&unit| unit == u16::from(b'\\') || unit == u16::from(b'/'))
        .next()
        .unwrap_or(path);
    if wide_eq_ascii(name, WEBVIEW_EXE) {
        ProcessKind::WebView
    } else if wide_eq_ascii(name, HELPER_EXE) {
        ProcessKind::Helper
    } else {
        ProcessKind::Other
    }
}

fn wide_eq_ascii(wide: &[u16], ascii: &str) -> bool {
    wide.len() == ascii.len()
        && wide
            .iter()
            .zip(ascii.bytes())
            .all(|(&unit, byte)| unit < 128 && (unit as u8).eq_ignore_ascii_case(&byte))
}

/// 应用段专用工作集：主进程 + 其下所有 msedgewebview2.exe 子孙进程的合计。
///
/// 只沿 WebView2 子进程向下展开（Chromium 的 browser → renderer/GPU 都是
/// msedgewebview2.exe）；壳自己拉起的非 WebView 子进程（helper 等）不计入。
/// kernel_pid 命中时跳过：内核段单独统计，避免重复计入。
pub fn app_private_working_set(rows: &[ProcessRow], root_pid: u32, kernel_pid: Option<u32>) -> u64 {
    use std::collections::{HashMap, HashSet, VecDeque};

    let mut by_pid: HashMap<u32, &ProcessRow> = HashMap::with_capacity(rows.len());
    let mut children: HashMap<u32, Vec<u32>> = HashMap::new();
    for row in rows {
        by_pid.insert(row.pid, row);
        children.entry(row.parent_pid).or_default().push(row.pid);
    }

    let Some(root_row) = by_pid.get(&root_pid) else {
        // 根进程不在本次采样表里（枚举不全/已退出）：不能把 PID 恰好匹配
        // 其旧 PID 的孤儿 WebView 当作应用内存。
        return 0;
    };
    let mut total = root_row.private_working_set;
    let mut seen: HashSet<u32> = HashSet::from([root_pid]);
    let mut queue: VecDeque<u32> = VecDeque::from([root_pid]);
    while let Some(parent) = queue.pop_front() {
        let Some(kids) = children.get(&parent) else {
            continue;
        };
        for &pid in kids {
            if pid == 0 || !seen.insert(pid) || Some(pid) == kernel_pid {
                continue;
            }
            let Some(row) = by_pid.get(&pid) else {
                continue;
            };
            if row.kind != ProcessKind::WebView {
                continue;
            }
            total = total.saturating_add(row.private_working_set);
            queue.push_back(pid);
        }
    }
    total
}

/// 所有 freev6-helper.exe 的 PID（保持扫描顺序）。
pub fn helper_pids(rows: &[ProcessRow]) -> Vec<u32> {
    rows.iter()
        .filter(|row| row.kind == ProcessKind::Helper)
        .map(|row| row.pid)
        .collect()
}

/// 指定 PID 的专用工作集；不在表中或未能采样时为 0。
pub fn private_working_set_of(rows: &[ProcessRow], pid: u32) -> u64 {
    rows.iter()
        .find(|row| row.pid == pid)
        .map(|row| row.private_working_set)
        .unwrap_or(0)
}

#[cfg(test)]
mod tests {
    use super::*;

    // The API token must be 64 hex chars (32 random bytes) and differ across
    // launches — a fixed or truncated value would defeat per-launch rotation.
    #[test]
    fn api_token_is_64_hex_and_unique() {
        let first = generate_api_token();
        let second = generate_api_token();
        assert_eq!(first.len(), 64);
        assert!(first.chars().all(|c| c.is_ascii_hexdigit()));
        assert_ne!(first, second, "consecutive tokens must differ");
    }

    // local_timestamp must call GetLocalTime without crashing and format a
    // sortable timestamp (helper.log lines depend on it).
    #[test]
    fn local_timestamp_is_well_formed() {
        let stamp = local_timestamp();
        // Avoid a regex dependency: validate the fixed shape by slicing.
        let bytes = stamp.as_bytes();
        assert_eq!(bytes.len(), 19, "timestamp must be YYYY-MM-DD HH:MM:SS, got {stamp}");
        assert_eq!(&bytes[4..5], b"-", "got {stamp}");
        assert_eq!(&bytes[7..8], b"-", "got {stamp}");
        assert_eq!(&bytes[10..11], b" ", "got {stamp}");
        assert_eq!(&bytes[13..14], b":", "got {stamp}");
        assert_eq!(&bytes[16..17], b":", "got {stamp}");
        assert!(stamp.chars().take(4).all(|c| c.is_ascii_digit()), "year must be numeric: {stamp}");
        let year: u32 = stamp[..4].parse().expect("year parses");
        assert!(year >= 2026, "implausible clock: {stamp}");
    }

    // 截断必须从完整行开始：否则日志抽屉第一行是半行，看起来像文件损坏。
    #[test]
    fn log_tail_starts_at_a_line_boundary() {
        let body = "line-1\nline-2\nline-3\n".as_bytes();
        let tail = log_tail(body, 8);
        assert_eq!(tail, b"line-3\n", "must drop the partial line");
    }

    // 切点落在多字节字符中间时要退到字符边界，结果必须仍是合法 UTF-8。
    #[test]
    fn log_tail_never_splits_a_utf8_char() {
        // 每行 4 个汉字 + 换行；keep 故意落在某个汉字的三字节中间。
        let body = "第一行内容\n第二行内容\n第三行内容\n".as_bytes();
        for keep in 1..body.len() {
            let tail = log_tail(body, keep);
            assert!(
                std::str::from_utf8(tail).is_ok(),
                "keep={keep} produced invalid UTF-8"
            );
            assert!(!tail.starts_with(b"\n"), "keep={keep} left a leading newline");
        }
    }

    // 没有换行的极端长行：保留对齐后的内容，至少不切半个字符。
    #[test]
    fn log_tail_handles_a_single_huge_line() {
        let body = "无换行的一整行".as_bytes();
        // keep=4 落在「整」的第三个字节上：退回字符边界后从「行」开始。
        let tail = log_tail(body, 4);
        assert_eq!(std::str::from_utf8(tail).unwrap(), "行");
        assert!(body.ends_with(tail), "tail must stay a suffix of the original");
    }

    // 文件还没超限时原样返回。
    #[test]
    fn log_tail_keeps_everything_when_under_the_limit() {
        let body = "short\n".as_bytes();
        assert_eq!(log_tail(body, 4096), body);
    }

    // 只信任子进程 stderr 的 starting 握手行：端口必须是回环 host + 1..=65535。
    // 其它行、坏端口、非回环地址一律忽略。
    #[test]
    fn parses_helper_start_handshake_line() {
        assert_eq!(
            parse_helper_start_port(
                "helper: starting root=D:\\app\\FreeV6 api=127.0.0.1:51234 pid=4242"
            ),
            Some(51234)
        );
        assert_eq!(
            parse_helper_start_port("helper: starting root=/tmp/a api=127.0.0.1:13335 pid=1"),
            Some(13335)
        );
        assert_eq!(
            parse_helper_start_port("helper: starting root=C:\\a b api=[::1]:51234 pid=7"),
            Some(51234)
        );
        assert_eq!(
            parse_helper_start_port("helper: starting root=/tmp api=127.0.0.1:0 pid=1"),
            None
        );
        assert_eq!(
            parse_helper_start_port("helper: starting root=/tmp api=127.0.0.1:70000 pid=1"),
            None
        );
        assert_eq!(
            parse_helper_start_port("helper: starting root=/tmp api=10.0.0.1:51234 pid=1"),
            None
        );
        assert_eq!(
            parse_helper_start_port("helper: starting root=/tmp api=127.0.0.1:abc pid=1"),
            None
        );
        assert_eq!(parse_helper_start_port("helper: startup stages total=1ms"), None);
        assert_eq!(parse_helper_start_port("api=127.0.0.1:51234"), None);
        assert_eq!(parse_helper_start_port(""), None);
    }

    fn wide(text: &str) -> Vec<u16> {
        text.encode_utf16().collect()
    }

    fn row(pid: u32, parent_pid: u32, kind: ProcessKind, megabytes: u64) -> ProcessRow {
        ProcessRow {
            pid,
            parent_pid,
            kind,
            private_working_set: megabytes * 1024 * 1024,
        }
    }

    // 内核给的映像名是完整 NT 路径；分类必须只看文件名，且大小写不敏感。
    #[test]
    fn classifies_image_paths_by_basename() {
        let webview = wide(
            r"\Device\HarddiskVolume3\Program Files (x86)\Microsoft\EdgeWebView\Application\159.0.4402.55\msedgewebview2.exe",
        );
        assert_eq!(classify_image_utf16(&webview), ProcessKind::WebView);
        assert_eq!(
            classify_image_utf16(&wide(r"C:\FreeV6\freev6-helper.exe")),
            ProcessKind::Helper
        );
        assert_eq!(
            classify_image_utf16(&wide(r"C:\x\MSEDGEWEBVIEW2.EXE")),
            ProcessKind::WebView
        );
        assert_eq!(
            classify_image_utf16(&wide(r"C:\x\msedgewebview2.exe.bak")),
            ProcessKind::Other
        );
        assert_eq!(
            classify_image_utf16(&wide(r"C:\x\freev6-desktop.exe")),
            ProcessKind::Other
        );
        assert_eq!(classify_image_utf16(&[]), ProcessKind::Other);
    }

    // 应用段只算 root 与沿 WebView2 链可达的子孙；非 WebView 子进程及其
    // 后代不计，别的应用的 WebView2 进程也不计。
    #[test]
    fn app_tree_sums_root_and_webview_descendants_only() {
        const MB: u64 = 1024 * 1024;
        let rows = vec![
            row(100, 1, ProcessKind::Other, 2),    // desktop root
            row(200, 100, ProcessKind::WebView, 50), // browser
            row(201, 200, ProcessKind::WebView, 30), // renderer
            row(202, 200, ProcessKind::WebView, 5),  // gpu
            row(300, 100, ProcessKind::Helper, 38),  // 壳的 helper：不算，也不向下走
            row(301, 300, ProcessKind::WebView, 99), // helper 的子进程不属于应用树
            row(400, 999, ProcessKind::WebView, 7),  // 另一个应用的 WebView2
        ];
        assert_eq!(app_private_working_set(&rows, 100, None), (2 + 50 + 30 + 5) * MB);
    }

    // 内核段单独统计：kernel_pid 命中时不并入应用段。未知 PID 取 0。
    #[test]
    fn app_tree_skips_kernel_and_unknown_pids() {
        const MB: u64 = 1024 * 1024;
        let rows = vec![
            row(100, 0, ProcessKind::Other, 2),
            row(200, 100, ProcessKind::WebView, 50),
            row(201, 200, ProcessKind::WebView, 30),
        ];
        assert_eq!(app_private_working_set(&rows, 100, Some(200)), 2 * MB);
        assert_eq!(private_working_set_of(&rows, 201), 30 * MB);
        assert_eq!(private_working_set_of(&rows, 999), 0);
    }

    // 自引用/环路不能把 BFS 拖死；root 不在表中时返回 0 而不是 panic。
    #[test]
    fn app_tree_survives_self_parent_and_missing_root() {
        const MB: u64 = 1024 * 1024;
        let rows = vec![row(101, 101, ProcessKind::WebView, 9)];
        assert_eq!(app_private_working_set(&rows, 101, None), 9 * MB);
        assert_eq!(app_private_working_set(&rows, 404, None), 0);
    }

    // 根进程缺失时，残留的 parent_pid 恰好等于它旧 PID 的 WebView 孤儿不能
    // 被计入（不完整进程表下应报 0，而不是凭空得出应用内存）。
    #[test]
    fn app_tree_requires_root_process_to_count_orphans() {
        let rows = vec![
            row(200, 404, ProcessKind::WebView, 50),
            row(201, 200, ProcessKind::WebView, 30),
        ];
        assert_eq!(app_private_working_set(&rows, 404, None), 0);
    }

    #[test]
    fn helper_pids_only_returns_helper_images() {
        let rows = vec![
            row(7, 1, ProcessKind::Helper, 0),
            row(8, 1, ProcessKind::WebView, 0),
            row(9, 1, ProcessKind::Helper, 0),
            row(10, 1, ProcessKind::Other, 0),
        ];
        assert_eq!(helper_pids(&rows), vec![7, 9]);
    }
}
