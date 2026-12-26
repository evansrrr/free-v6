//! Windows 进程表采样（仪表盘内存卡 + 旧 helper 清理）。
//!
//! 口径与任务管理器「内存」列一致：专用工作集（Private Working Set）。总工作集
//! 会把共享 DLL 页在每个进程里重复计入，多进程相加后严重虚高。
//! 应用段 = 主进程 + 其下所有 msedgewebview2.exe 子孙进程（browser/渲染/GPU），
//! 不含 helper 与内核；内核段 = state/mihomo.pid 指向的 mihomo 进程。
//!
//! 旧实现每 3 s 做一次 Toolhelp 全量快照（~9–12 ms），再对每个 WebView 用
//! QueryWorkingSet 逐页扫描 4 万多个驻留页（~0.7 ms/个）。现在改为：
//! 1. `EnumProcesses` 取全机 PID（~0.02 ms）；
//! 2. `SystemProcessIdInformation` 按 PID 查映像名，不打开句柄（~0.5 ms）；
//! 3. 只对 WebView2 进程与 root/kernel 打开句柄，读
//!    `PROCESS_MEMORY_COUNTERS_EX2.PrivateWorkingSetSize`（Win11 / 已装
//!    2023-09 更新的 Win10 22H2）；老系统退回逐页 Shared 位统计。
//!
//! 实测整轮采样 ~0.3 ms（317 进程 / 12 个 WebView2）。进程归属（父 PID）与
//! 树选择由 [`freev6_desktop::app_private_working_set`] 的纯逻辑完成。

use std::ffi::c_void;
use std::mem::{size_of, zeroed};

use freev6_desktop::{
    app_private_working_set, classify_image_utf16, helper_pids as select_helper_pids,
    private_working_set_of as row_private_working_set, ProcessKind, ProcessRow,
};
use windows_sys::Wdk::System::SystemInformation::NtQuerySystemInformation;
use windows_sys::Wdk::System::Threading::{NtQueryInformationProcess, ProcessBasicInformation};
use windows_sys::Win32::Foundation::{
    CloseHandle, HANDLE, STATUS_INFO_LENGTH_MISMATCH, STATUS_INVALID_CID, STATUS_SUCCESS,
    UNICODE_STRING,
};
use windows_sys::Win32::System::ProcessStatus::{
    EnumProcesses, K32GetProcessMemoryInfo, QueryWorkingSet, PROCESS_MEMORY_COUNTERS,
    PROCESS_MEMORY_COUNTERS_EX2, PSAPI_WORKING_SET_BLOCK, PSAPI_WORKING_SET_INFORMATION,
};
use windows_sys::Win32::System::Threading::{
    OpenProcess, PROCESS_BASIC_INFORMATION, PROCESS_QUERY_INFORMATION, PROCESS_VM_READ,
};

use super::MemoryUsage;

const PAGE_SIZE: u64 = 4096;
// PSAPI_WORKING_SET_BLOCK 位域：Protection:5, ShareCount:3, Shared:1
// → Shared = bit8；置位表示该页与其它进程共享，不计入专用工作集
const SHARED_BIT: usize = 1 << 8;

// ntdll 的 SystemProcessIdInformation（class 88）：按 PID 查完整映像路径。
// windows-sys 未导出该 class 与结构体，这里按稳定布局声明：调用方填
// ImageName.Buffer / MaximumLength，内核写 Length 并把路径写进缓冲区。
const SYSTEM_PROCESS_ID_INFORMATION: i32 = 88;
const IMAGE_NAME_CAPACITY: usize = 1024;
// UNICODE_STRING.MaximumLength 是 u16 字节数，缓冲最多能表达 32767 个
// u16 单元（65534 字节）。超过这个长度内核无法通过该结构体返回路径。
const MAX_IMAGE_NAME_UNITS: usize = (u16::MAX as usize) / 2;

#[repr(C)]
struct SystemProcessIdInformation {
    process_id: usize,
    image_name: UNICODE_STRING,
}

/// 采样一次仪表盘内存：应用树（主进程 + WebView2 子孙）与内核的专用工作集。
pub fn sample(kernel_pid: Option<u32>) -> MemoryUsage {
    let root_pid = std::process::id();
    let Ok(pids) = enum_processes() else {
        // 仪表盘内存只是展示值：枚举失败时显示 0，不参与安全判定。
        return MemoryUsage { app: 0, kernel: 0 };
    };
    let mut rows = Vec::with_capacity(pids.len());
    let mut name_buf = vec![0u16; IMAGE_NAME_CAPACITY];
    for pid in pids {
        if pid == 0 {
            continue; // Idle 进程没有可查询的映像
        }
        // 仪表盘只是展示值：查不到（进程已退出、映像名读不到或无法扩容）
        // 的进程直接不计入，不把它当"不是 WebView/helper"的安全结论。
        let Ok(Some(kind)) = image_kind(pid, &mut name_buf) else {
            continue;
        };
        rows.push(ProcessRow {
            pid,
            parent_pid: 0,
            private_working_set: 0,
            kind,
        });
    }

    for row in &mut rows {
        let wanted =
            row.kind == ProcessKind::WebView || row.pid == root_pid || Some(row.pid) == kernel_pid;
        if !wanted {
            continue;
        }
        let handle = open_process(row.pid);
        if handle.is_null() {
            continue;
        }
        if row.kind == ProcessKind::WebView {
            row.parent_pid = unsafe { parent_pid(handle) }.unwrap_or(0);
        }
        row.private_working_set = unsafe { private_working_set(handle) };
        unsafe { CloseHandle(handle) };
    }

    let app = app_private_working_set(&rows, root_pid, kernel_pid);
    let kernel = kernel_pid
        .map(|pid| row_private_working_set(&rows, pid))
        .unwrap_or(0);
    MemoryUsage { app, kernel }
}

/// 当前所有 freev6-helper.exe 的 PID（只查映像名，不打开句柄）。
///
/// Err 表示结论不可信：进程表拿不到/不完整，或者某个存活 PID 的映像名
/// 查询失败（无法确认它是不是 helper）。调用方绝不能把它当成"没有 helper"。
/// 只有内核明确报告 PID 无效（查询时进程已退出）才跳过该 PID。
pub fn helper_pids() -> Result<Vec<u32>, EnumProcessesError> {
    let pids = enum_processes()?;
    let mut name_buf = vec![0u16; IMAGE_NAME_CAPACITY];
    let rows = classify_processes(pids, &mut name_buf, image_kind)?;
    Ok(select_helper_pids(&rows))
}

/// 逐 PID 查询映像名并生成进程行（不打开句柄）。
///
/// * `Ok(Some(kind))`：存活进程，已分类；
/// * `Ok(None)`：内核明确报告 PID 无效/已退出，它不可能是存活 helper，跳过；
/// * `Err(_)`：无法确认这个 PID 是什么，立即把错误交给调用方，不能静默丢弃
///   —— 否则读不到长路径的 helper 会让结果看起来像"没有 helper"。
fn classify_processes<I, F>(
    pids: I,
    name_buf: &mut Vec<u16>,
    mut query: F,
) -> Result<Vec<ProcessRow>, EnumProcessesError>
where
    I: IntoIterator<Item = u32>,
    F: FnMut(u32, &mut Vec<u16>) -> Result<Option<ProcessKind>, EnumProcessesError>,
{
    let mut rows = Vec::new();
    for pid in pids {
        if pid == 0 {
            continue; // Idle 进程没有可查询的映像
        }
        match query(pid, name_buf) {
            Ok(Some(kind)) => rows.push(ProcessRow {
                pid,
                parent_pid: 0,
                private_working_set: 0,
                kind,
            }),
            Ok(None) => continue,
            Err(err) => return Err(err),
        }
    }
    Ok(rows)
}

/// 无法取得可信的进程表或无法确认某个存活进程的身份。调用方必须把它和
/// "空表/没有 helper"区分开。
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum EnumProcessesError {
    /// EnumProcesses 调用失败或没有报告所需字节数。
    Failed,
    /// 缓冲扩到 Win32 接口能表示的上限仍装不下全部 PID。
    Incomplete,
    /// 进程表已拿到，但某个存活 PID 的映像名查询失败，或内核报告的所需
    /// 缓冲无法用 UNICODE_STRING 表示/扩不出进展。该 PID 是不是 helper
    /// 未知，整次扫描必须按未知处理。
    ImageQuery,
}

/// Win32 EnumProcesses 的 cbNeeded 是 32 位，可表示的最大 PID 缓冲。
const MAX_ENUM_PIDS: usize = (u32::MAX as usize) / size_of::<u32>();

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
enum EnumStep {
    /// 已完整枚举，保留前 count 个 PID。
    Complete(usize),
    /// 缓冲装不下：下一次按该容量重试。
    Grow(usize),
    /// 调用失败或没有报告任何字节：没有可信的 PID 集合。
    Failed,
    /// 已达到 API 可表示的最大容量仍装不下：结果不完整。
    Incomplete,
}

fn enum_step(capacity: usize, ok: bool, needed_bytes: u32) -> EnumStep {
    if !ok || needed_bytes == 0 {
        return EnumStep::Failed;
    }
    let count = needed_bytes as usize / size_of::<u32>();
    if count < capacity {
        return EnumStep::Complete(count);
    }
    if capacity >= MAX_ENUM_PIDS {
        return EnumStep::Incomplete;
    }
    // 至少翻倍、至少比报告的 count 多一个槽位，但不超过 API 可表示的
    // 最大容量：翻倍会越过上限时，先用最大容量再试一次，而不是提前放弃。
    let next = capacity
        .saturating_mul(2)
        .max(count.saturating_add(1))
        .min(MAX_ENUM_PIDS);
    if next <= capacity {
        EnumStep::Incomplete
    } else {
        EnumStep::Grow(next)
    }
}

/// EnumProcesses 的缓冲可能比进程数小（进程表在两次调用之间变大），
/// 装不下时按返回的所需大小扩容重试，直到一趟枚举完整返回为止。
/// 不能把调用失败或达到上限后悄悄当成空表：空表会让内存采样报 0，更糟的是
/// `helper_pids()` 变空，`reap_stray_helpers` 与更新前检查都会误判
/// "没有 helper 在跑"。失败/不完整一律返回 Err，由调用方决定如何降级。
fn enum_processes() -> Result<Vec<u32>, EnumProcessesError> {
    let mut capacity = 1024usize;
    loop {
        debug_assert!(capacity <= MAX_ENUM_PIDS);
        let mut pids = vec![0u32; capacity];
        let mut needed: u32 = 0;
        let ok = unsafe {
            EnumProcesses(
                pids.as_mut_ptr(),
                (capacity * size_of::<u32>()) as u32,
                &mut needed,
            )
        };
        match enum_step(capacity, ok != 0, needed) {
            EnumStep::Complete(count) => {
                pids.truncate(count);
                return Ok(pids);
            }
            EnumStep::Grow(next) => capacity = next,
            EnumStep::Failed => return Err(EnumProcessesError::Failed),
            EnumStep::Incomplete => return Err(EnumProcessesError::Incomplete),
        }
    }
}

/// 内核报告 STATUS_INFO_LENGTH_MISMATCH 后，根据它写回的所需字节数决定
/// 新的缓冲容量（u16 单元）。
///
/// 只有「所需长度严格大于当前容量」才有进展；所需长度为 0、超过 u16 能
/// 表达的上限、或并不比当前容量大（重查只会原样失败/死循环）都归为无法
/// 确认的 ImageQuery，而不是当作没有 helper。
fn image_growth_target(
    current_units: usize,
    needed_bytes: usize,
) -> Result<usize, EnumProcessesError> {
    if current_units == 0 || current_units > MAX_IMAGE_NAME_UNITS {
        return Err(EnumProcessesError::ImageQuery);
    }
    if needed_bytes == 0 || needed_bytes > u16::MAX as usize {
        return Err(EnumProcessesError::ImageQuery);
    }
    let needed_units = needed_bytes.div_ceil(2);
    if needed_units <= current_units || needed_units > MAX_IMAGE_NAME_UNITS {
        return Err(EnumProcessesError::ImageQuery);
    }
    Ok(needed_units)
}

/// 一次 SystemProcessIdInformation 原始查询的结果（已翻译成不依赖内核的形态，
/// 重查/扩容策略见 `query_image_kind`）。
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
enum ImageQueryOutcome {
    /// STATUS_SUCCESS：路径已写入缓冲，`Length`（字节）换算成 u16 单元数。
    Found(usize),
    /// STATUS_INVALID_CID：PID 无效或查询时进程已消失。
    Gone,
    /// STATUS_INFO_LENGTH_MISMATCH：内核写回的所需字节数（MaximumLength）。
    NeedBytes(usize),
    /// 其它任何非成功状态。
    Failed,
}

/// 直接调用 NtQuerySystemInformation(SystemProcessIdInformation) 查一次映像名。
/// 不打开进程句柄，只需要 PID。
fn raw_image_query(pid: u32, name_buf: &mut [u16]) -> ImageQueryOutcome {
    let mut info = SystemProcessIdInformation {
        process_id: pid as usize,
        image_name: UNICODE_STRING {
            Length: 0,
            MaximumLength: (name_buf.len() * 2) as u16,
            Buffer: name_buf.as_mut_ptr(),
        },
    };
    let mut return_length = 0u32;
    let status = unsafe {
        NtQuerySystemInformation(
            SYSTEM_PROCESS_ID_INFORMATION,
            &mut info as *mut _ as *mut c_void,
            size_of::<SystemProcessIdInformation>() as u32,
            &mut return_length,
        )
    };
    match status {
        STATUS_SUCCESS => ImageQueryOutcome::Found(info.image_name.Length as usize / 2),
        STATUS_INVALID_CID => ImageQueryOutcome::Gone,
        STATUS_INFO_LENGTH_MISMATCH => {
            ImageQueryOutcome::NeedBytes(info.image_name.MaximumLength as usize)
        }
        _ => ImageQueryOutcome::Failed,
    }
}

/// 按 PID 查映像名并分类，不打开句柄。
///
/// * `Ok(Some(kind))`：查到并分类成功（含内核返回空路径的 System 等 → Other）；
/// * `Ok(None)`：内核明确报告 PID 无效（STATUS_INVALID_CID：查询时进程已
///   不存在），它不可能是存活 helper，调用方跳过即可；
/// * `Err(EnumProcessesError::ImageQuery)`：其余任何失败。绝不能当作"不是
///   helper"静默跳过——否则映像路径超过初始缓冲的长路径 helper 会变成"没有
///   helper"，更新就会放行。
///
/// 缓冲不足时按内核写回的所需大小扩容后重查；`name_buf` 至少在
/// IMAGE_NAME_CAPACITY 以上，扩容后由后续 PID 复用，不缩容。
fn image_kind(
    pid: u32,
    name_buf: &mut Vec<u16>,
) -> Result<Option<ProcessKind>, EnumProcessesError> {
    query_image_kind(pid, name_buf, raw_image_query)
}

/// `image_kind` 的扩容重查逻辑；`raw` 可替换，便于在单测里复现内核的
/// STATUS_INFO_LENGTH_MISMATCH/无进展/其它失败等返回，而不依赖系统里真有一个
/// 超长路径的 helper。
fn query_image_kind<F>(
    pid: u32,
    name_buf: &mut Vec<u16>,
    mut raw: F,
) -> Result<Option<ProcessKind>, EnumProcessesError>
where
    F: FnMut(u32, &mut [u16]) -> ImageQueryOutcome,
{
    if name_buf.len() < IMAGE_NAME_CAPACITY {
        name_buf.resize(IMAGE_NAME_CAPACITY, 0);
    }
    if name_buf.len() > MAX_IMAGE_NAME_UNITS {
        // 超出 MaximumLength 能表达的范围，不能截断后查询。
        return Err(EnumProcessesError::ImageQuery);
    }
    loop {
        // 每次把当前缓冲的真实容量交给 raw（raw 每次新建 info 并填
        // MaximumLength）：STATUS_INFO_LENGTH_MISMATCH 时内核会把所需大小
        // 写回 MaximumLength，重查前必须恢复，不能复用被改写的值。
        // ReturnLength 实测恒为结构体大小，不能拿它扩容。
        match raw(pid, name_buf.as_mut_slice()) {
            ImageQueryOutcome::Found(chars) => {
                let chars = chars.min(name_buf.len());
                return Ok(Some(classify_image_utf16(&name_buf[..chars])));
            }
            ImageQueryOutcome::Gone => return Ok(None),
            ImageQueryOutcome::NeedBytes(needed_bytes) => {
                let target = image_growth_target(name_buf.len(), needed_bytes)?;
                // 零初始化新尾部；已写过的旧内容在成功路径只读到 Length 为止。
                name_buf.resize(target, 0);
            }
            ImageQueryOutcome::Failed => return Err(EnumProcessesError::ImageQuery),
        }
    }
}

fn open_process(pid: u32) -> HANDLE {
    unsafe { OpenProcess(PROCESS_QUERY_INFORMATION | PROCESS_VM_READ, 0, pid) }
}

/// EX2 的 `PrivateWorkingSetSize`，仅当调用成功且字段 > 0 时返回 Some。
/// 与回退包装分开，测试才能确认 EX2 路径本身真的被系统支持，而不是拿
/// 逐页扫描的结果和它自己比。
unsafe fn private_working_set_ex2(handle: HANDLE) -> Option<u64> {
    let mut counters: PROCESS_MEMORY_COUNTERS_EX2 = zeroed();
    counters.cb = size_of::<PROCESS_MEMORY_COUNTERS_EX2>() as u32;
    let ok = K32GetProcessMemoryInfo(
        handle,
        &mut counters as *mut PROCESS_MEMORY_COUNTERS_EX2 as *mut PROCESS_MEMORY_COUNTERS,
        counters.cb,
    );
    if ok != 0 && counters.PrivateWorkingSetSize > 0 {
        Some(counters.PrivateWorkingSetSize as u64)
    } else {
        None
    }
}

/// 进程的专用工作集。优先 EX2 的 `PrivateWorkingSetSize`（单次调用、与
/// 「Working Set - Private」perf counter 同口径）；老系统上该调用失败或
/// 未填写字段时退回逐页统计，保证仍能给出正确数值。
unsafe fn private_working_set(handle: HANDLE) -> u64 {
    match private_working_set_ex2(handle) {
        Some(bytes) => bytes,
        None => private_working_set_by_pages(handle),
    }
}

/// 旧口径的回退路径：QueryWorkingSet 枚举驻留页并按 Shared 位统计专用页。
unsafe fn private_working_set_by_pages(handle: HANDLE) -> u64 {
    let mut counters: PROCESS_MEMORY_COUNTERS = zeroed();
    counters.cb = size_of::<PROCESS_MEMORY_COUNTERS>() as u32;
    if K32GetProcessMemoryInfo(handle, &mut counters, counters.cb) == 0 {
        return 0;
    }
    let estimate = counters.WorkingSetSize / PAGE_SIZE as usize + 8192;
    let mut bytes = size_of::<usize>() + estimate * size_of::<PSAPI_WORKING_SET_BLOCK>();
    // A process can grow its working set between GetProcessMemoryInfo and
    // QueryWorkingSet; retry with a larger buffer instead of falling back to
    // total working set (which would silently overcount shared pages).
    for _ in 0..4 {
        let mut buf: Vec<u64> = vec![0; bytes.div_ceil(8)];
        let info = buf.as_mut_ptr() as *mut PSAPI_WORKING_SET_INFORMATION;
        if QueryWorkingSet(handle, info as *mut c_void, bytes as u32) != 0 {
            let entries = (*info).NumberOfEntries;
            let pages = (*info).WorkingSetInfo.as_ptr();
            let mut private_pages = 0u64;
            for i in 0..entries {
                if (*pages.add(i)).Flags & SHARED_BIT == 0 {
                    private_pages += 1;
                }
            }
            return private_pages * PAGE_SIZE;
        }
        let next = bytes.saturating_mul(2);
        if next <= bytes || next > (1usize << 30) {
            break;
        }
        bytes = next;
    }
    // Unavailable after retries: report 0 (the sampler's existing "unknown"
    // convention) rather than passing shared pages off as private.
    0
}

unsafe fn parent_pid(handle: HANDLE) -> Option<u32> {
    let mut info: PROCESS_BASIC_INFORMATION = zeroed();
    let mut return_length = 0u32;
    let status = NtQueryInformationProcess(
        handle,
        ProcessBasicInformation,
        &mut info as *mut _ as *mut c_void,
        size_of::<PROCESS_BASIC_INFORMATION>() as u32,
        &mut return_length,
    );
    if status != 0 {
        return None;
    }
    Some(info.InheritedFromUniqueProcessId as u32)
}

#[cfg(test)]
mod tests {
    use super::*;

    // 真实内核调用链路：当前测试进程必须能被发现、取到映像名并读到 >0 的
    // 专用工作集；kernel PID 不存在时内核段为 0。
    #[test]
    fn sample_reports_current_process() {
        let usage = sample(None);
        assert!(
            usage.app > 0,
            "own private working set must be sampled, got {}",
            usage.app
        );
        assert_eq!(usage.kernel, 0);

        let me = std::process::id();
        let mut name_buf = vec![0u16; IMAGE_NAME_CAPACITY];
        let kind = image_kind(me, &mut name_buf)
            .expect("querying the current pid must not fail")
            .expect("current pid must be alive");
        assert_eq!(
            kind,
            ProcessKind::Other,
            "test binary is not a webview/helper"
        );
    }

    // 回归（CodeRabbit 第二轮 Finding 3）：真实内核调用链上，缓冲小于所需
    // 路径长度时必须按内核写回的所需大小扩容重查，而不是返回未知/空。
    // 这里传空 Vec 和 1 单元缓冲：入口补到初始容量，若测试二进制路径更长
    // 会真实触发 STATUS_INFO_LENGTH_MISMATCH → 扩容 → 重查成功。
    #[test]
    fn image_kind_grows_buffer_when_kernel_reports_length_mismatch() {
        let me = std::process::id();
        for mut buf in [Vec::new(), vec![0u16; 1]] {
            let kind = image_kind(me, &mut buf)
                .expect("growing the image buffer must yield a definite answer")
                .expect("current pid must be alive");
            assert_eq!(kind, ProcessKind::Other);
            assert!(buf.len() >= IMAGE_NAME_CAPACITY);
            assert!(buf.len() <= MAX_IMAGE_NAME_UNITS);
        }
        // 扩容后的缓冲给下一个 PID 复用：再次查询同一进程答案不变。
        let mut buf = vec![0u16; IMAGE_NAME_CAPACITY];
        assert_eq!(image_kind(me, &mut buf), Ok(Some(ProcessKind::Other)));
        assert_eq!(image_kind(me, &mut buf), Ok(Some(ProcessKind::Other)));
    }

    // 不存在的 PID 内核报告 STATUS_INVALID_CID：应归为"已消失"（Ok(None)），
    // 而不是让 helper 扫描因一个枚举后被回收的 PID 整体失败。
    #[test]
    fn image_kind_reports_gone_pid_as_none_not_error() {
        let mut buf = vec![0u16; IMAGE_NAME_CAPACITY];
        assert_eq!(image_kind(0xFFFF_FFF0, &mut buf), Ok(None));
        assert_eq!(image_kind(0, &mut buf), Ok(None));
    }

    // 容量规划：只按内核写回的所需字节数增长，且必须严格增长、可用 u16 的
    // MaximumLength 表达；任何无法取得进展的情况都是 Err(ImageQuery)。
    #[test]
    fn image_growth_target_requires_strict_progress_within_unicode_string_limit() {
        // 实测：158 字节（79 单元）> 当前 8/1 单元。
        assert_eq!(image_growth_target(8, 158), Ok(79));
        assert_eq!(image_growth_target(1, 158), Ok(79));
        // 奇数所需字节向上取整到 u16 单元；1024 单元 = 2048 字节刚好够。
        assert_eq!(image_growth_target(1024, 2049), Ok(1025));
        assert_eq!(image_growth_target(1024, 2050), Ok(1025));
        assert_eq!(image_growth_target(1024, 2051), Ok(1026));
        // MaximumLength 是 u16，最大可表达 65534 字节 = 32767 单元。
        assert_eq!(image_growth_target(1024, 65534), Ok(MAX_IMAGE_NAME_UNITS));
        assert_eq!(
            image_growth_target(MAX_IMAGE_NAME_UNITS - 1, 65534),
            Ok(MAX_IMAGE_NAME_UNITS)
        );

        // 所需大小 0 / 超过 u16 / 取整后超上限 / 不比当前大：都无法取得进展。
        assert_eq!(
            image_growth_target(1024, 0),
            Err(EnumProcessesError::ImageQuery)
        );
        assert_eq!(
            image_growth_target(1024, 65535),
            Err(EnumProcessesError::ImageQuery)
        );
        assert_eq!(
            image_growth_target(1024, 65536),
            Err(EnumProcessesError::ImageQuery)
        );
        assert_eq!(
            image_growth_target(1024, u16::MAX as usize + 1),
            Err(EnumProcessesError::ImageQuery)
        );
        assert_eq!(
            image_growth_target(1024, 2048),
            Err(EnumProcessesError::ImageQuery)
        );
        assert_eq!(
            image_growth_target(1024, 1024),
            Err(EnumProcessesError::ImageQuery)
        );
        assert_eq!(
            image_growth_target(1024, 1),
            Err(EnumProcessesError::ImageQuery)
        );
        assert_eq!(
            image_growth_target(MAX_IMAGE_NAME_UNITS, 65534),
            Err(EnumProcessesError::ImageQuery)
        );
        // 当前容量本身非法（0 或超过 MaximumLength 可表达范围）。
        assert_eq!(
            image_growth_target(0, 158),
            Err(EnumProcessesError::ImageQuery)
        );
        assert_eq!(
            image_growth_target(MAX_IMAGE_NAME_UNITS + 1, 65534),
            Err(EnumProcessesError::ImageQuery)
        );
    }

    // 模拟内核的查询：第一次记录收到的缓冲容量，路径装不下就按真实内核的
    // 约定把所需字节数写回并报 NeedBytes，足够时写入路径并报 Found。
    fn fake_kernel(
        path: &'static [u16],
        seen: std::rc::Rc<std::cell::RefCell<Vec<usize>>>,
    ) -> impl FnMut(u32, &mut [u16]) -> ImageQueryOutcome {
        move |_pid, buf: &mut [u16]| {
            seen.borrow_mut().push(buf.len());
            let needed_bytes = path.len() * 2;
            if buf.len() * 2 < needed_bytes {
                return ImageQueryOutcome::NeedBytes(needed_bytes);
            }
            buf[..path.len()].copy_from_slice(path);
            ImageQueryOutcome::Found(path.len())
        }
    }

    fn wide(s: &str) -> Vec<u16> {
        s.encode_utf16().collect()
    }

    // 回归（CodeRabbit 第二轮 Finding 3）：超过初始 1024 单元的映像路径触发
    // STATUS_INFO_LENGTH_MISMATCH 时，按内核写回的所需字节数扩容重查，第二次
    // 必须把新的真实容量交给内核；最终分类为 Helper，而不是被静默丢弃。
    #[test]
    fn query_image_kind_grows_and_retries_after_length_mismatch() {
        // 路径长度 1500 单元（3000 字节）> 1024 单元的初始缓冲。
        let long_path: &'static [u16] = Box::leak(
            wide(&format!(
                "\\Device\\HarddiskVolume3\\{}\\freev6-helper.exe",
                "x".repeat(1427)
            ))
            .into_boxed_slice(),
        );
        assert!(long_path.len() > IMAGE_NAME_CAPACITY);
        assert_eq!(classify_image_utf16(long_path), ProcessKind::Helper);

        let seen = std::rc::Rc::new(std::cell::RefCell::new(Vec::new()));
        let mut buf = vec![0u16; IMAGE_NAME_CAPACITY];
        let kind = query_image_kind(4242, &mut buf, fake_kernel(long_path, seen.clone()))
            .expect("length mismatch must be handled by growing, not treated as unknown");
        assert_eq!(kind, Some(ProcessKind::Helper));
        assert_eq!(
            buf.len(),
            long_path.len(),
            "buffer grows to the exact needed size"
        );
        assert_eq!(
            *seen.borrow(),
            vec![IMAGE_NAME_CAPACITY, long_path.len()],
            "second query must advertise the grown capacity, not the stale/rewritten MaximumLength"
        );

        // 扩容后的缓冲复用给下一个 PID：足够长，一次查询直接成功。
        let other: &'static [u16] =
            Box::leak(wide("\\Device\\HarddiskVolume3\\Windows\\explorer.exe").into_boxed_slice());
        let seen2 = std::rc::Rc::new(std::cell::RefCell::new(Vec::new()));
        let kind =
            query_image_kind(7, &mut buf, fake_kernel(other, seen2.clone())).expect("short path");
        assert_eq!(kind, Some(ProcessKind::Other));
        assert_eq!(
            *seen2.borrow(),
            vec![long_path.len()],
            "grown buffer is reused without shrinking"
        );
    }

    // 映像名恰好等于初始容量 / 比初始容量多一个单元都应成功；空路径
    // （System 等内核返回 Length=0）分类为 Other，不算失败。
    #[test]
    fn query_image_kind_handles_fitting_boundary_and_empty_paths() {
        let exact: &'static [u16] =
            Box::leak(wide(&"y".repeat(IMAGE_NAME_CAPACITY)).into_boxed_slice());
        let seen = std::rc::Rc::new(std::cell::RefCell::new(Vec::new()));
        let mut buf = vec![0u16; IMAGE_NAME_CAPACITY];
        assert_eq!(
            query_image_kind(1, &mut buf, fake_kernel(exact, seen.clone())).unwrap(),
            Some(ProcessKind::Other)
        );
        assert_eq!(*seen.borrow(), vec![IMAGE_NAME_CAPACITY]);

        // 比初始容量多出 "\\freev6-helper.exe" 的长度，必然超过 1024 单元。
        let over_by_one: &'static [u16] = Box::leak(
            wide(&format!(
                "\\{}\\freev6-helper.exe",
                "z".repeat(IMAGE_NAME_CAPACITY)
            ))
            .into_boxed_slice(),
        );
        assert!(over_by_one.len() > IMAGE_NAME_CAPACITY);
        let seen = std::rc::Rc::new(std::cell::RefCell::new(Vec::new()));
        assert_eq!(
            query_image_kind(1, &mut buf, fake_kernel(over_by_one, seen.clone())).unwrap(),
            Some(ProcessKind::Helper)
        );
        assert_eq!(*seen.borrow(), vec![IMAGE_NAME_CAPACITY, over_by_one.len()]);
        assert!(buf.len() > IMAGE_NAME_CAPACITY);

        // 内核返回空路径（Length=0）→ classify_image_utf16(&[]) = Other，Ok。
        let mut buf = vec![0u16; IMAGE_NAME_CAPACITY];
        assert_eq!(
            query_image_kind(4, &mut buf, |_, _| ImageQueryOutcome::Found(0)).unwrap(),
            Some(ProcessKind::Other)
        );
        // 防御：内核写回的长度超过缓冲时截断到缓冲内，不越界读。
        assert_eq!(
            query_image_kind(4, &mut buf, |_, _| ImageQueryOutcome::Found(usize::MAX)).unwrap(),
            Some(ProcessKind::Other)
        );
    }

    // 扩容路径上的各种异常都必须返回 Err(ImageQuery) 而不是 Ok(None)/空结果：
    // 无进展（所需大小不大于当前容量）、所需大小 0、超过 u16 上限、无法表示、
    // 其它 NTSTATUS 失败；只有明确 Gone 才是 Ok(None)。
    #[test]
    fn query_image_kind_reports_unknown_on_any_non_gone_failure() {
        let mut buf = vec![0u16; IMAGE_NAME_CAPACITY];
        let cases: Vec<(&str, ImageQueryOutcome)> = vec![
            (
                "needed equals current capacity",
                ImageQueryOutcome::NeedBytes(IMAGE_NAME_CAPACITY * 2),
            ),
            (
                "needed smaller than current",
                ImageQueryOutcome::NeedBytes(158),
            ),
            ("needed zero", ImageQueryOutcome::NeedBytes(0)),
            ("needed beyond u16 max", ImageQueryOutcome::NeedBytes(65535)),
            (
                "needed beyond u16 max by a lot",
                ImageQueryOutcome::NeedBytes(usize::MAX),
            ),
            ("generic failure", ImageQueryOutcome::Failed),
        ];
        for (name, outcome) in cases {
            let mut b = buf.clone();
            let mut calls = 0;
            let got = query_image_kind(99, &mut b, |_, _| {
                calls += 1;
                outcome
            });
            assert_eq!(got, Err(EnumProcessesError::ImageQuery), "{name}");
            assert_eq!(calls, 1, "{name}: must not retry without a growth target");
            assert_eq!(
                b.len(),
                IMAGE_NAME_CAPACITY,
                "{name}: buffer must not change"
            );
        }
        // 内核写了充足大小后仍报长度不足（无进展/死循环风险）：只允许再查
        // 一次确认，不能无限重试；最终必须是 Err(ImageQuery) 而不是挂住。
        let mut b = buf.clone();
        let mut calls = 0;
        assert_eq!(
            query_image_kind(99, &mut b, |_, _| {
                calls += 1;
                ImageQueryOutcome::NeedBytes(IMAGE_NAME_CAPACITY * 2 + 1)
            }),
            Err(EnumProcessesError::ImageQuery)
        );
        assert_eq!(
            calls, 2,
            "one growth, then the second identical need is fatal"
        );
        assert_eq!(b.len(), 1025, "2049 bytes rounds up to 1025 u16 units");

        // 奇数所需字节（2051 > 2048）上取整到 1026 单元，重查一次后成功。
        let seen = std::rc::Rc::new(std::cell::RefCell::new(Vec::new()));
        let seen_inner = seen.clone();
        let kind = query_image_kind(99, &mut buf, move |_, b: &mut [u16]| {
            seen_inner.borrow_mut().push(b.len());
            if b.len() * 2 < 2051 {
                ImageQueryOutcome::NeedBytes(2051)
            } else {
                ImageQueryOutcome::Found(0)
            }
        });
        assert_eq!(kind, Ok(Some(ProcessKind::Other)));
        assert_eq!(*seen.borrow(), vec![1024, 1026]);

        // 明确 Gone：Ok(None)，不扩容、不重试、不是错误。
        let mut calls = 0;
        assert_eq!(
            query_image_kind(99, &mut buf, |_, _| {
                calls += 1;
                ImageQueryOutcome::Gone
            }),
            Ok(None)
        );
        assert_eq!(calls, 1);

        // 调用前缓冲异常大（非 u16 MaximumLength 可表达）：直接未知，不截断查询。
        let mut oversized = vec![0u16; MAX_IMAGE_NAME_UNITS + 1];
        let mut called = false;
        assert_eq!(
            query_image_kind(99, &mut oversized, |_, _| {
                called = true;
                ImageQueryOutcome::Found(0)
            }),
            Err(EnumProcessesError::ImageQuery)
        );
        assert!(!called);
    }

    // 真实内核路径：当前进程各次查询都必须是确定结果；系统 PID 4 可查且不报错。
    #[test]
    fn image_kind_never_returns_an_error_for_a_live_system_process() {
        let mut buf = vec![0u16; IMAGE_NAME_CAPACITY];
        assert!(image_kind(4, &mut buf).is_ok());
        assert!(image_kind(std::process::id(), &mut buf).is_ok());
    }

    // helper 扫描的三态：分类成功→保留；明确已消失（Ok(None)）→跳过；
    // 任何其他失败→立即整次返回 Err，绝不能当成"没有 helper"。
    #[test]
    fn helper_scan_propagates_image_query_failure_and_skips_only_gone_pids() {
        let mut buf = Vec::new();
        let mut seen = Vec::new();
        let rows = classify_processes([0u32, 10, 20, 30, 40], &mut buf, |pid, _| {
            seen.push(pid);
            match pid {
                10 => Ok(Some(ProcessKind::Helper)),
                20 => Ok(None), // 已退出
                30 => Ok(Some(ProcessKind::Other)),
                40 => Ok(Some(ProcessKind::Helper)),
                other => panic!("unexpected pid {other}"),
            }
        })
        .expect("only gone pids were skipped");
        assert_eq!(seen, vec![10, 20, 30, 40], "pid 0 must never be queried");
        assert_eq!(select_helper_pids(&rows), vec![10, 40]);

        for failing in [10u32, 20, 30, 40] {
            let mut buf = Vec::new();
            let mut queried = Vec::new();
            let result = classify_processes([0u32, 10, 20, 30, 40], &mut buf, |pid, _| {
                queried.push(pid);
                if pid == failing {
                    return Err(EnumProcessesError::ImageQuery);
                }
                match pid {
                    10 | 40 => Ok(Some(ProcessKind::Helper)),
                    _ => Ok(Some(ProcessKind::Other)),
                }
            });
            assert_eq!(
                result,
                Err(EnumProcessesError::ImageQuery),
                "a failed image query for pid {failing} must abort the scan as unknown"
            );
            assert_eq!(
                queried.last().copied(),
                Some(failing),
                "must stop at the first unknown pid"
            );
        }

        // 只有"已消失"的空结果才是真正没有 helper。
        let mut buf = Vec::new();
        let rows = classify_processes([11u32, 12], &mut buf, |_, _| Ok(None))
            .expect("gone pids are not errors");
        assert!(select_helper_pids(&rows).is_empty());
        assert!(rows.is_empty());
    }

    // EX2 的 PrivateWorkingSetSize 必须与旧的逐页 Shared 位统计同口径，
    // 否则换 API 会悄悄改变仪表盘显示的数值。直接调 EX2：不能经过带回退的
    // private_working_set，否则在 EX2 不可用的系统上会把逐页扫描和自己比。
    #[test]
    fn ex2_and_page_scan_agree_for_self() {
        let handle = open_process(std::process::id());
        assert!(
            !handle.is_null(),
            "opening the current process must succeed"
        );
        let ex2 = unsafe { private_working_set_ex2(handle) };
        let pages = unsafe { private_working_set_by_pages(handle) };
        unsafe { CloseHandle(handle) };

        let Some(ex2) = ex2 else {
            // 老系统（Win10 22H2 未装 2023-09 更新及更早）不支持 EX2 字段：
            // 生产路径会退回逐页统计。这里只确认回退本身有值，EX2 路径由
            // sample_reports_current_process 间接覆盖。
            eprintln!("EX2 PrivateWorkingSetSize unsupported here; skipping agreement check");
            assert!(pages > 0, "page-scan fallback must still report bytes");
            return;
        };
        assert!(pages > 0, "page scan must report bytes");
        let diff = ex2.abs_diff(pages);
        let limit = (pages / 5).max(2 * 1024 * 1024);
        assert!(
            diff <= limit,
            "EX2 ({ex2}) and page scan ({pages}) diverged by {diff} bytes (limit {limit})"
        );
    }

    // helper_pids 是纯映像名筛选；测试进程本身不是 helper。
    #[test]
    fn helper_pids_does_not_include_self() {
        let pids = helper_pids().expect("enumerating processes must succeed");
        assert!(!pids.contains(&std::process::id()));
    }

    // 缓冲规划：装得下就完成；装不下就扩容；连 API 可表示的最大容量都装
    // 不下时必须是 Incomplete，调用失败必须是 Failed，绝不能悄悄变成空表。
    #[test]
    fn enum_step_plans_growth_up_to_api_limit_and_reports_incomplete() {
        assert_eq!(enum_step(1024, true, 317 * 4), EnumStep::Complete(317));
        assert_eq!(enum_step(1024, true, 1024 * 4), EnumStep::Grow(2048));
        assert_eq!(enum_step(1024, true, 5000 * 4), EnumStep::Grow(5001));
        assert_eq!(
            enum_step(600_000_000, true, u32::MAX - 3),
            EnumStep::Grow(MAX_ENUM_PIDS)
        );

        // 536,870,912 个 PID（2 GiB 缓冲）填满时，翻倍会超出 32 位 cbNeeded，
        // 但更大的缓冲仍然可表示：应重试最大可表示容量，而不是提前报错。
        let half = 1usize << 29;
        assert_eq!(
            enum_step(half, true, (half * 4) as u32),
            EnumStep::Grow(MAX_ENUM_PIDS)
        );
        // 最大容量仍装满：结果不完整，返回错误而不是空表。
        assert_eq!(
            enum_step(MAX_ENUM_PIDS, true, (MAX_ENUM_PIDS * 4) as u32),
            EnumStep::Incomplete
        );

        assert_eq!(enum_step(1024, false, 4096), EnumStep::Failed);
        assert_eq!(enum_step(1024, true, 0), EnumStep::Failed);
    }
}
