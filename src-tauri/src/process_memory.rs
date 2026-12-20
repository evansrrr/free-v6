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
use windows_sys::Win32::Foundation::{CloseHandle, HANDLE, UNICODE_STRING};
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
        let Some(kind) = image_kind(pid, &mut name_buf) else {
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
/// Err 表示进程表拿不到或不完整——调用方绝不能把它当成"没有 helper"。
pub fn helper_pids() -> Result<Vec<u32>, EnumProcessesError> {
    let pids = enum_processes()?;
    let mut name_buf = vec![0u16; IMAGE_NAME_CAPACITY];
    let rows: Vec<ProcessRow> = pids
        .into_iter()
        .filter(|&pid| pid != 0)
        .filter_map(|pid| {
            let kind = image_kind(pid, &mut name_buf)?;
            Some(ProcessRow {
                pid,
                parent_pid: 0,
                private_working_set: 0,
                kind,
            })
        })
        .collect();
    Ok(select_helper_pids(&rows))
}

/// 无法取得可信的完整进程表。调用方必须把它和"空表"区分开。
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum EnumProcessesError {
    /// EnumProcesses 调用失败或没有报告所需字节数。
    Failed,
    /// 缓冲扩到 Win32 接口能表示的上限仍装不下全部 PID。
    Incomplete,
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

fn image_kind(pid: u32, name_buf: &mut [u16]) -> Option<ProcessKind> {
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
    if status != 0 {
        return None;
    }
    let chars = (info.image_name.Length as usize / 2).min(name_buf.len());
    Some(classify_image_utf16(&name_buf[..chars]))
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
    let bytes = size_of::<usize>() + estimate * size_of::<PSAPI_WORKING_SET_BLOCK>();
    let mut buf: Vec<u64> = vec![0; bytes.div_ceil(8)];
    let info = buf.as_mut_ptr() as *mut PSAPI_WORKING_SET_INFORMATION;
    if QueryWorkingSet(handle, info as *mut c_void, bytes as u32) == 0 {
        // 缓冲区不足（期间工作集暴涨）→ 退回总工作集，宁可偏高也不报 0
        return counters.WorkingSetSize as u64;
    }
    let entries = (*info).NumberOfEntries;
    let pages = (*info).WorkingSetInfo.as_ptr();
    let mut private_pages = 0u64;
    for i in 0..entries {
        if (*pages.add(i)).Flags & SHARED_BIT == 0 {
            private_pages += 1;
        }
    }
    private_pages * PAGE_SIZE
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
        let kind = image_kind(me, &mut name_buf).expect("image name for current pid");
        assert_eq!(
            kind,
            ProcessKind::Other,
            "test binary is not a webview/helper"
        );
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
