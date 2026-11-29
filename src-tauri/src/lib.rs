//! Pure helpers shared by the desktop shell (R4-3: main.rs keeps only tauri
//! glue; framework-free logic lives here so `cargo test` exercises it without
//! the requireAdministrator binary wiring):
//!
//! - per-launch API token minting (RtlGenRandom)
//! - local-time formatting for helper.log lines (GetLocalTime — std has UTC
//!   only, and one local timestamp doesn't justify a chrono dependency)
//! - the update-setup path lookup (mirrors updateSetupDest in the helper)

// RtlGenRandom: one Advapi32 syscall for OS-grade randomness. Raw Win32 FFI
// per the hotkey block's rationale — no extra crate, Cargo.lock untouched.
#[link(name = "advapi32")]
extern "system" {
    fn SystemFunction036(buffer: *mut u8, length: u32) -> u8;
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
}
