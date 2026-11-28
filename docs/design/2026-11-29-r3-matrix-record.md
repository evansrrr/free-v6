# R3 真机矩阵记录表（R3-12）

- 日期：2026-11-29
- 构建：main @ R3 批完成后本地 `cargo tauri build`（含 R2 + R3 全部改动）
- 安装位置：`D:\app\FreeV6`（用户实际安装）
- 配合人：用户逐步操作；Agent 记录结果并核对 `state\helper.log`、`state\mihomo.log`、`runtime\cores\core.json`
- 已知约束：结果以日志证据 + 用户观察双通道记录；「曾启动失败」pill 的 UI 展示已由
  单测 + 隔离 API 冒烟覆盖（真机上被拉黑版本需要高于线上 latest 才会触发 pill，
  矩阵里只验证 MarkBad 元数据与回滚行为本身）

## 矩阵项

| # | 场景 | 预期 | 结果 | 证据 |
|---|---|---|---|---|
| M0 | 安装新构建（软件先退出） | 协议勾选页 → 安装成功，无 "Error opening file for writing" | ✅ | helper.exe 02:58 产出；会话行 `app version 0.5.7 started helper (port 63138)` |
| M1 | 正常启动免流 | 启动成功；helper.log 出口探测有结论；降级时 UI 红字日志 | ✅（×2） | 03:04 前两次启动成功，无 tunnel egress 失败日志（探测通过） |
| M2 | 正常停止免流 | 网络恢复；helper.log 停止耗时/路由清理行 | ✅（×2） | `tun teardown 78/104ms (adapter gone=true), exit 0s, cleared 0 route(s), total 102/123ms` |
| M3 | 热点共享启停（可选，无热点可跳过） | 启动时热点重启有预期日志；停止自动还原共享 | 🔵 用户自行执行 | |
| M4a | 免流运行中强杀 f6-core（任务管理器） | UI 回到未运行态；下次启动自愈（清残留路由） | ✅ | 03:06 两次 gate 探测 = 自愈重启；core.json verifiedAt 更新至 03:06:44 |
| M4b | 强杀 freev6-helper（任务管理器） | 弹「组件异常」框，「确定」打开日志文件夹（R2-9） | ✅ | `03:07:19 shell: helper exited (code: Some(1))`，用户确认弹窗与文件夹按钮均正常 |
| M5 | 休眠唤醒（免流运行中） | 唤醒后可停/可启，不残留死会话 | 🔵 用户自行执行 | |
| M6 | 内核自动回滚（注入假内核 v0.9.9） | 启动失败 → 自动回滚到真实内核 → 重试成功；core.json 写入 badSince/badReason | ✅ | 见下方 03:10:36 证据；假 exe 被 Prune 自动回收 |
| M7 | 回归：boot-measure p50 | 不劣化 >10ms（已在代码批完成：26ms vs 基线 22ms） | ✅ | |

## 操作与证据日志

（随矩阵执行追加，最新在上）

- **2026-11-29 03:10:36（M6 回滚注入实测）**：注入 64 字节假 v0.9.9 设为 active、真内核 v0.3.0
  退回滚位后，一次启动触发完整防御链：
  - `core core-v0.9.9 failed to start (fork/exec …), rolled back to core-v0.3.0` → 重试成功，mihomo RUNNING
  - core.json 写入 `bad: [core-v0.9.9]` + `badSince: 2026-11-28T19:10:36Z` + `badReason`
    （200 字符截断 + 省略号，R3-2 格式实测正确）
  - `pruned previous core: […v0.9.9.exe]` —— 假文件自动回收，目录收敛回单份内核
  - 备注：拉黑的 v0.9.9 元数据保留在 core.json（无害；运行中的内核不宜外部改写索引）。
    pill「曾启动失败」UI 需 latest==被拉黑版本才触发，已由单测 + API 冒烟覆盖。
- **2026-11-29 03:06–03:07（M4）**：强杀 f6-core 后自愈重启成功（verifiedAt 03:06:44）；
  强杀 helper 弹「组件异常」+ 日志文件夹按钮正常，`helper exited (code: Some(1))` 落日志。
- **2026-11-29 03:04（M0–M2）**：安装/启动 ×2/停止 ×2 全部正常；出口探测无失败日志；
  停止路径 adapter gone=true、零残留路由。
