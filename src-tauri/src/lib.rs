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
}
