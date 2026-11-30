# FreeV6 全面审查与改进计划（2026-11-28 起）

> **本文件是活文档**：规划、执行、复核的每一轮都回写到这里（见 §7 工作日志）。
> 代码基线：`main` @ `321e400`（2026-11-28）。发布指针：`beta-channel` → `v0.5.7-beta.2`。
> 详细证据在 `docs/agent/review-2026-11-28/`（4 份子报告，gitignore 内，本机可读）。
> 前序计划 `docs/design/2026-11-28-improvement-plan-v2.md` 的批次 1–3.1 已完成并验证，其「批次 4/5/A2 待做」已并入本计划的 R4/R5。

---

## 0. 使用约定（用户与 Agent 的协作方式）

1. **分批推进**：每批开工前，Agent 在本文件 §5 更新该批的最终范围与验收标准，**等用户批准**后才改代码。
2. **每批完成即复核**：跑全部门禁（§1 的命令矩阵）+ 与该批相关的实机冒烟，结果记入 §7 工作日志；未过不结批。
3. **不做的事**：不打 tag、不动发布指针（用户明确要求时除外）；不改动正在运行实例的安装目录（实机测试一律用隔离 root + 高位端口，见 §3.2）。
4. 每个改进点都必须能回答四件事：**为什么推荐做、兼容性影响、稳定性风险、收益/成本比**。批次表（§5）里逐条给出，细节见子报告。
5. **git 提交信息一律英文**（用户 2026-11-28 明确要求）；CHANGELOG/plan.md 等面向用户的文档用中文。

---

## 1. 本轮审查方法与基线

### 1.1 审查覆盖（2026-11-28）

| 视角 | 方式 | 产出 |
|---|---|---|
| Go 助手层（cmd/） | 通读全部非测试源码 + 锁/ctx/文案交叉核对 | `docs/agent/review-2026-11-28/go-helper.md`（26 条） |
| Go internal 层 + CI/工程 | 通读 mihomo/network/lifecycle/warp/appupdate + workflows + 许可 | `go-internal-ci.md`（18 条） |
| 文档/打包/新用户旅程 | 新用户视角走查 + 官网/Release 实拉 | `docs-ux-journey.md`（23 条） |
| 前端（web/） | Agent 本人：代码走查 + **隔离 helper + 浏览器实机交互测试**（见 §3.2） | 本章 §3 + 各批条目 |
| Rust 壳层（src-tauri/） | Agent 本人：main.rs/helper_client.rs/nsis-hooks 通读 | §3.3 |
| 门禁实测 | 全量跑 | §1.2 |

未覆盖（后续批次安排）：需要管理员权限的 `/proxy/start`、`/proxy/stop`、热点共享真机矩阵（会打断本机正在运行的免流会话，见 §6 备注）；系统休眠/唤醒；exFAT 安装。

### 1.2 门禁基线（本轮实测，全部通过）

| 检查 | 结果 |
|---|---|
| `go test -count=1 ./...` | ✅ 全绿，墙钟 39s（mihomo 36.5s 占大头） |
| `go vet ./...` | ✅ |
| `staticcheck v0.8.2` | ✅ |
| `node --test tests/*.test.js` | ✅ 38/38（187ms） |
| `node --check`（全部 web js） | ✅ |
| `scripts/boot-measure`（HEAD 构建，n=8） | ✅ **p50=22ms**（min 19 / max 29），优于 v2 计划 34ms 基线 |
| 空闲 CPU（10s 采样，真实实例） | desktop 0.08% / helper 0.01% / webview 0.03% —— 无后台空转 |
| 空闲内存（真实实例） | desktop 33.8MB + webview 120MB + helper 22.6MB + core 99.3MB |

### 1.3 既有改进批次（1–3.1）复核结论

更新信任链、生命周期（Job/shutdown/父监视/会话锁）、配置事务、前端分层超时**全部落地且有效**；本轮实机验证了其中关键链路：内核下载（0→100% 约 6s，含镜像与哈希校验）、端口冲突提示、开关持久化、公告/更新检查轮询。**不建议重做这些区域**。

---

## 2. 实机实测记录（2026-11-28，Agent 第一手）

### 2.1 本机运行实例观察（只读，未打扰）

- 实例安装于 `D:\app\FreeV6`，17:03 更新至 0.5.7-beta.2 后运行至今。
- **helper.log 每行无时间戳、无启动事件**（只有 stop/自愈/探测行），排障时无法对齐时间线；256KB 截断逻辑正常。
- 历史日志出现过 2 次「FreeV6TUN 未在 4s 内消失」、1 次「上次会话网络基线还原失败（no-original-profile）」、3 次「ipv6 probe 4 个地址全部超时」——均属已知边界，但**用户侧无任何对应提示**（只在 helper.log）。
- 安装目录残留 `freev6-helper.exe.old`（8.5MB，11/26）——代码库无任何 `.old` 引用，来源不明（疑为人工调试遗留）；无害但应清理。
- `notice.json` 公告停在「v0.5.6-Beta.3 已发布」（已过时）；`cloudProfile:false` → 备用配置全局锁定中。

### 2.2 隔离实例 + 浏览器 UI 实测（构建 HEAD helper，独立 root:38911，静态服务 web/）

| 流程 | 结果 |
|---|---|
| 首次引导（2 页） | ✅ 正常；但信息量低（见 R2-3） |
| 点「启动免流」无内核 | ✅ 弹「未检测到运行核心，请先下载」 |
| 真实内核下载 | ✅ 6s 完成 0→22→86→100%，日志「内核就绪: v0.3.0」 |
| 端口被占时启动 | ✅ toast「请关闭并退出其他代理软件」；❌ 日志落一条**英文原始错误**（R2-1） |
| IPv6 门禁 | ✅「IPv6 检测通过: 2001:da8:…（WiFi · 出站 4ms）」 |
| WARP 自动注册 | ✅ 首连后自动完成（设计如此） |
| 设置开关读写 | ✅ hotkey 开关 PUT /settings 往返一致 |
| 备用配置页（锁定态） | ✅「开发者已关闭备用配置，或未能获取到公告」 |
| 更新弹窗 | ✅ 标题/当前版本/说明渲染正确；❌ 文案「停止**兔流**」错别字（R1-1） |
| helper 离线时点 FAB | ❌ **无任何可见反馈**（只写日志抽屉）（R1-6） |
| 内核更新被 maxApp 阻断 | ❌ 每次启动日志「这版内核只验证到 FreeV6 0.5.6，请更新客户端后再安装」——对 0.5.7-beta.2 用户语义颠倒（R1-7） |
| 浅色主题 / 日志抽屉 / 复制日志 | ✅ |
| 720×480 最小窗口三个视图 + CIDR 子页 | ✅ 无横向溢出、无裁切 |
| innerHTML 注入面审计 | ✅ 全部经 escapeHTML 或为内部常量 |

### 2.3 打包与资源

- `web/vendor` 混入 188 个 development/node 构建 + 6 个 package.json（约 **0.6MB / 409 文件中的 188 个**），Tauri 按 `frontendDist: ../web` 全量打进 exe——纯死重（R1-14）。
- 安装包/体积健康：desktop 5.4MB、helper 12.4MB、core zip 11.8MB（UI 写「~14MB」过时，R1-15）。

### 2.4 Rust 壳层走查结论（main.rs 1167 行 + helper_client.rs）

生命周期/单实例/托盘/热键/update_apply 三态门禁实现正确且注释充分；`helper_client` 有完整单测。发现的问题：壳自身诊断只进 `eprintln!`（release 无控制台=丢弃，R1-9 一并解决）；`get_memory_usage` 每 3s 做一次全进程快照（开销小，窗口隐藏时停轮询，接受）；Win11 Snap Layouts 悬停面板在无边框窗口上不可用（装饰性，P3 不排期）。

---

### 2.5 R1–R4 验收（2026-11-29，Agent 第一手）

门禁复跑：`go build/test/vet`、`staticcheck v0.8.2`、`node --check` + `node --test`
**59/59**、`cargo check` + `cargo test` **9/9**、`check-fmt.ps1`（124 文件）、
`check-icons`（45）、boot-measure **p50=24ms**。CI 在 `43cac7c`（R4 收尾）与
`1398c8e`（当前）均为绿；中间的 `6c6d993` 红是 dependabot 的 setup-go v7
（强制 `GOTOOLCHAIN=local`）撞上 x/sys 把 `go.mod` 抬到 1.26，与 R1–R4 无关。

实测（隔离 helper :39011 + 临时 root，未碰运行实例）：

| 项 | 证据 |
|---|---|
| 日志时间戳/banner | 运行实例 `helper.log` 每条带 `[YYYY-MM-DD HH:MM:SS]`；`helper: starting root=… api=… pid=…` 与进程 StartTime 03:10:32/33 逐秒对齐 |
| 端口冲突文案 | `409` + 中文 `error` + 英文 `detail` |
| 内核下载（R1-2/R3-4 后） | 12,417,380 字节、`core-v0.3.0`、SHA `c6d0b070…`，落盘正确 |
| 应用更新（E5 镜像单源后） | `beta 0.5.7-beta.2` 正常 |
| `/runtime/check` | `suppressed/minApp/maxApp` 字段齐备；`/status` 带 `tunnelDegraded/admin` |
| 官网 P0（R5-1） | `/download`、`/about/agreement`、`/` 均 **200 且有内容** |
| startProxy 拆分 | 98 行 + 5 个阶段函数（resolve/preflight/render/baseline/tunnel） |

验收发现（编号 F1–F9，后续批次引用）：

| # | 严重度 | 问题 | 位置 |
|---|---|---|---|
| F1 | P2（回归，R2-6 引入） | `PUT /settings` 把合并结果在第二次事务里整体覆盖写：T1 读到 `merged` → 释放锁 → 跑 schtasks（≤15s）→ `*s = merged`。窗口内的链式/备用导入会被静默回滚（旧实现是在写入事务内 `mergeSettingsOnto`） | `cmd/freev6-helper/main.go` settings PUT 分支 |
| F2 | P2（待确认，R3-10 引入） | `adapterIndex` 收紧为"精确或 `name + " ("`"，但 `AdapterPresent/WaitAdapterGone` 仍是宽前缀；Windows 重名连接是 `FreeV6TUN 2` 形式，残留重名适配器会"等到超时却清不掉" | `internal/network/adapter_windows.go` |
| F3 | P3 | api-client 的兜底档位仍是 180s，表里已是 start 425s / stop 200s（仅表加载失败时生效） | `web/lib/api-client.js` |
| F4 | P3 | 新抽出的 `internal/fsutil`、`internal/backgroundjob` 无测试文件 | 两个包 |
| F5 | P3 | `PUT /settings` 非法 mode 仍回英文 `mode must be rule, global or direct`（违反 AGENTS §6） | `main.go:598` |
| F6 | 文档 | `docs/handover.md` 已被 R1–R4 抛下：main.go 1457→1676、app.js 4079→4084、lib 列表缺 3 个模块、start 420→425s、Go 1.25→1.26、批次表仍写"4/5 待做" | `docs/handover.md` |
| F7 | 口径 | 计划里"app.js 减重"不成立（4079→4084 行）；拆分收益是 21 个行为测试 | 本文件 §5 R4-2 |
| F8 | 提示 | dependabot 合并 actions 大版本会改变工具链语义（setup-go v7），需一次一个、看 CI | — |
| F9 | 外部 | `core.json` 的 `maxApp=0.5.6`，0.5.7 客户端永不提示内核更新；发正式版前要 f6-core 清单更新 | 跨仓库 |

未覆盖：`/proxy/start|stop` 全路径、热点共享、`tunnelDegraded` 实触发、NSIS 安装
（需提权或会断网，留给 R3-12 那类真机矩阵）。

---

### 2.6 第二轮全面审查（2026-11-29 晚，Agent）

触发：R1–R7 收尾后按用户要求"全面 review 与提升"。方法：门禁复跑、覆盖率、
`govulncheck`、`deadcode`、定长函数扫描、只读采样；**未改动任何产品代码**。

| 维度 | 实测 | 结论 |
|---|---|---|
| 覆盖率 | helper 59.1% · mihomo 74.0% · network 56.6% · fsutil 64.0% · lifecycle 76.9% · appupdate 73.7% · warp 73.2% · backgroundjob 100% · **cmd/freev6 0%** · **stallhttp 0%** | CLI 与停滞检测是两块空白 |
| 依赖漏洞 | `govulncheck`：**19 个可达的标准库 CVE**（net/http、crypto/x509、crypto/tls、net/url、encoding/asn1、net/textproto），修复版本 1.26.6–**1.26.11**；本机 1.26.3，CI 按 `go.mod` 装的是 **1.26.0** | 工具链落后最多 11 个补丁版本 |
| 死代码 | `deadcode -test`：6 个不可达函数（`appupdate.PublicKey`/`KeyIDs`、`mihomo.WaitHealthy`/`JobActive`、`Job.Close`、`RuntimeDir`） | 可清理 |
| CI | 最近三次 109s / 124s / 125s；Dependabot 开放告警 **0** | 健康 |
| 启动 | boot-measure p50 **30ms**（n=8；上轮 24ms，同量级） | 无回归 |
| 前端轮询 | `fetchTraffic` / `fetchProxies` 都有单飞标志，**`pollStatus` 没有**：helper 半死时每 3s 再叠一次 `/status`+`/runtime`（各 10s 超时），旧响应还可能把 `helperOnline` 拨回去 | 请求可叠加 |
| 日志截断 | `append_helper_log` 超过 256KB 时按**字节**保留后半段，可能切在多字节字符/行中间 | 首行可能乱码 |
| 文案 | `method not allowed` / `unauthorized` / `forbidden` / `invalid body` 仍是英文（API 层，GUI 一般不触发） | 与 AGENTS §6 有出入 |

发现编号（G1–G6，供批次引用）：

| # | 严重度 | 问题 |
|---|---|---|
| G1 | **P1** | 19 个可达的标准库 CVE；构建工具链 1.26.3（本地）/1.26.0（CI），修复需 1.26.11 —— **R8 已修** |
| G2 | P2 | `pollStatus` 无单飞，helper 挂死时请求叠加、状态可能被旧响应覆盖 —— **R9 已修** |
| G3 | P2 | 日志截断按字节切，可能产生半个 UTF-8 字符或半行 —— **R9 已修** |
| G4 | P2 | `cmd/freev6`（CLI）与 `internal/stallhttp` 零测试 —— **R10 已补（CLI 28.4% / stallhttp 100%）** |
| G5 | P3 | 6 个不可达函数 —— **R10 已删，deadcode 为空** |
| G6 | P3 | 4 类英文 API 错误文案 —— **R10 已中文化（附 code）** |

---

## 3. 问题总览（按主题，详证见子报告）

严重度：P0=用户主路径中断/安全；P1=真实缺陷有复现路径；P2=工程债/明显困惑；P3=顺手。

| # | 主题 | 条目数（P0/P1/P2/P3） | 代表项 |
|---|---|---|---|
| A | 供应链/安全 | 1/3/2/1 | **官网全部子页面直链 404**（新用户主路径断）；内核下载无重定向守卫；内核清单未签名（A2）；state/ ACL；CI 基线 |
| B | 稳定性/正确性 | 0/6/6/6 | 内核重装与启动无互斥；MarkBad 永久屏蔽；非 NTFS 无法启动；慢链路装不上内核；回滚可指向 Bad 版 |
| C | UX/文案 | 0/5/9/9 | 兔流错别字；FAB 离线静默；maxApp 误导日志；英文错误透传；引导页无信息量 |
| D | 工程质量/CI/测试 | 0/0/8/9 | 无 timeout/permissions/concurrency；Actions 浮动 tag；startProxy 560 行；CLI 零测试；cargo test 未进 CI |
| E | 文档/合规/发布 | 0/5/4/4 | 官方下载停留在 v0.5.4；协议未如实描述提权/TUN/ICS；第三方许可漏 x/sys 与 Rust 侧；CHANGELOG [Unreleased] 是开发者语言 |

> 唯一 P0：`freev6.cc.cd` 所有 clean URL（/download、/about/agreement…）直链 404 且空响应体（Vercel 未开 `cleanUrls`），README 与应用内引导页的链接全部落空。修复在官网仓库（5 分钟），列为 R5-1 **但建议用户今天就顺手修**。

---

## 4. 批次总览

| 批次 | 主题 | 预估 | 风险 | 前置 |
|---|---|---|---|---|
| **R1 快赢批** | 文案/死链/卫生/低成本防御 | 1 天 | 极低（无行为变更） | 无 |
| **R2 体验批** | 错误文案中文化 + 交互反馈 | 1–1.5 天 | 低 | R1 |
| **R3 稳定批** | 内核链路/生命周期强化 | 2–3 天 + 真机 | 中（需设计+测试） | R2 |
| **R4 工程批** | CI 门禁 + 代码结构 + 测试债（吸收原批次 4/5） | 2 天 | 低-中 | 任意 |
| **R5 跨仓/发布批** | 官网、A2 签名、协议、发 0.5.7 | 视协调 | 需拍板 | 建议 R1–R2 后 |
| **R6 正确性批** | 验收发现 F1/F2/F3/F5（数据不丢、自愈可靠、文案） | 0.5 天 | 低-中（涉及 settings PUT 锁序） | 无 |
| **R7 工程质量批** | F4 共用件单测 + F6 交接文档同步 + F7 口径 | 0.5–1 天 | 低 | 无 |

排序理由：R1 全部是「当天可做、当天可验、不可能破坏现有行为」的项，先把性价比最高的落袋；R2 聚焦用户每次使用都会碰到的报错与反馈；R3 涉及锁序/超时预算设计，必须在前两批的绿基线上做；R4 与 R3 无依赖可穿插；R5 需要用户决策与外部仓库协调。

---

## 5. 批次明细（开工前逐批回填「状态」；每条：原因 / 兼容 / 风险 / 性价比）

### R1 · 快赢批（状态：**已完成 2026-11-28，待发版验证 CI**）

| # | 改进点 | 原因（用户可感知） | 兼容性 | 风险 | 性价比 |
|---|---|---|---|---|---|
| R1-1 | 「兔流」→「免流」（`index.html` updateStopHint、`app.js` 注释） | 更新弹窗唯一硬伤错别字，一眼暴露未校对 | 无 | 无 | ★★★★★（1 行） |
| R1-2 | 内核下载 client 加 `redirectGuard`（复用 `update.go` 的实现，下沉 internal 共用） | 唯一在应用更新有、内核更新没有的供应链防线；镜像 302 到任意地址会被跟随 | 现有 5 镜像均 https 直跳，经验同 update 链路 | 极低 | ★★★★★（P1，半天内） |
| R1-3 | `Rollback()` 拒绝已标 Bad 的版本 | 防止「好版本被永久拉黑 + 每次启动 30s 双重失败」的恶性循环 | 只加防御分支 | 低（有单测兜底） | ★★★★☆ |
| R1-4 | `downloadRuntime` force 重装的 running 检查：改 `h.mu.TryLock` + `statusErr` 返 500 | 消除与 startProxy 的竞态窗口与英文 `Access is denied` | 前端仅多一种 409 语义（可按 busy 处理） | 低 | ★★★★☆ |
| R1-5 | `/proxy/start` 内核缺失 404 → 中文 + `code:"core-missing"`，前端直接弹下载框 | 现在用户看到 `no managed core found: ...The system cannot find...` | 前端加 code 分支，旧文案仍兜底 | 无 | ★★★★☆ |
| R1-6 | FAB 离线点击加 toast「组件未就绪，请稍候」 | 主按钮静默失败=最大 UX 反模式（helper 启动头几秒/异常时必现） | 无 | 无 | ★★★★★（1 行） |
| R1-7 | maxApp 阻断日志语义修正：tooNew 文案改为「内核 vX 仅验证到 FreeV6 0.5.6，当前客户端更新，暂不提示该更新」且不再用 error 级 | 现在**每个 0.5.7 用户每次启动都误以为自己该降级**（manifest maxApp=0.5.6 < 客户端 0.5.7-beta.2） | 无 | 无 | ★★★★★ |
| R1-8 | helper.log 每行加本地时间戳（Go 侧统一 `log.Printf` 风格或 Rust 侧前缀） | 排障刚需：现在整份日志无任何时间 | 日志格式变化仅影响人工阅读与 `readFileTail` 展示 | 无 | ★★★★☆ |
| R1-9 | helper 启动 banner（version/root/port/admin）+ 壳侧 eprintln 同步落 helper.log | 每个会话在日志里可辨认起点；壳的诊断不再无声丢弃 | 无 | 无 | ★★★★☆ |
| R1-10 | 仓库卫生：删根目录遗留 `mihomo.yaml`（**含 28 组真实私钥**，9 月调试遗留）与 `freev6-helper.exe.old`；`.gitignore` 加 `.zwork/` | 防泄露；两者均未入库（历史已核清白），纯本机清理 | 无 | 无 | ★★★★★ |
| R1-11 | `notice.json` 公告更新（0.5.7-beta.2 或「正式版筹备中」）；公告 id 日期与 published 对齐 | 用户首屏看到的第一条公告是 2 个版本前的旧闻 | 线上 notice 与仓库同步 | 无 | ★★★★☆ |
| R1-12 | `THIRD-PARTY.txt` 补 `golang.org/x/sys`（BSD-3）等；把 `src-tauri/LICENSES/` 的旧副本同步（去掉 GeoSite/mihomo 旧引用）；README 的 `LICENSES/` 链接指向真实路径 | MIT 项目分发 BSD 代码未附声明=合规缺口；随包清单还在讲已删除的 GeoSite | 纯文档 | 无 | ★★★★☆ |
| R1-13 | 四个 workflow 加 `timeout-minutes`；`ci.yml` 加 `permissions: contents: read` 与 `concurrency` | 挂死的 job 会烧 6 小时 runner；权限最小化 | `cancel-in-progress` 只影响 CI 不影响发布 | 无 | ★★★★☆ |
| R1-14 | 删除 `web/vendor` 的 development/node 构建（188 文件/0.6MB） | 安装包死重；缩小 exe | importmap 只引用生产路径，已核实无引用 | 极低（跑一遍 UI 冒烟） | ★★★☆☆ |
| R1-15 | 核心下载提示「~14MB」→「约 12 MB」（或读 manifest size） | 文案与事实对齐（实际 11.8MB） | 无 | 无 | ★★★☆☆ |

**R1 验收**：§1.2 门禁全绿；`node --check`+38 测试；UI 冒烟（引导→下载内核→端口冲突→更新弹窗文案→toast）；CHANGELOG 记一条；helper.log 实机确认带时间戳与 banner。
**R1 回滚**：全部为独立小提交，可逐条 revert。

### R2 · 体验批（状态：已完成 2026-11-28，用户批准整批）

| # | 改进点 | 原因 | 兼容性 | 风险 | 性价比 |
|---|---|---|---|---|---|
| R2-1 | 错误文案中文化合集：port-conflict 的 `error`→中文+`detail` 英文原文；admin 403；`writeFileAtomic` 包装（磁盘满）；WARP 注册错误分类（网络/TLS 时间/4xx）；notice `error`；`settings.json 无法解析` 已好，保持 | 用户日志面板里现在混着 5 类英文系统原文 | 前端不解析 error 文本，向后兼容 | 低 | ★★★★★ |
| R2-2 | 内核下载失败 toast 带原因（镜像数/超时/磁盘），失败 3s 后自动展开日志抽屉 | 首次使用最大挫败点（校外网/认证网关下装不上，原因藏日志里） | 无 | 无 | ★★★★☆ |
| R2-3 | 首次引导第 1 页加 3 条前置条件（教育网 IPv6 / 首次下载约 12MB / 关窗口=驻托盘） | 现在两页引导零信息量，点完仍不知道自己学校能不能用 | 文案级 | 无 | ★★★★☆ |
| R2-4 | README 加「快速开始」；修正「所有流量均加密交由 Cloudflare」为与 privacy §四.3 一致的口径 | 新用户预期管理（一键→实际先下内核+UAC+可能网络不支持） | 文档 | 无 | ★★★★☆ |
| R2-5 | 版本行加「检查更新」入口（或刷新按钮 tooltip 说明会重查更新） | 现在唯一的手动路径是整页 reload，用户不知道 | 无 | 无 | ★★★☆☆ |
| R2-6 | `settings` PUT 的自启副作用（schtasks/reg）移出 `settingsMu` + 全部子进程加超时（schtasks 15s / reg 5s）+ 失败中文文案 | 域控/受限机上保存设置卡死并连锁阻塞导入与启动（持锁子进程无超时） | 需保证「副作用成功但写文件失败」时回滚 schtasks | 中（锁序需评审+测试） | ★★★★☆ |
| R2-7 | 备用配置锁定态：入口加「维护者未开放」副标题/灰显（helper 已回 `locked` 字段） | 避免用户以为功能坏了 | 无 | 无 | ★★★☆☆ |
| R2-8 | 术语统一（「核心/内核」二选一）；「注册接入凭据」加说明文案；窗口/托盘标题统一「FreeV6」大小写 | 降低新生认知负担 | 纯文案 | 无 | ★★★☆☆ |
| R2-9 | 启动被杀软/系统拦截类失败（helper Terminated 弹窗）增加「查看日志文件位置」按钮 | 弹窗已带 3 条原因，但用户不知道日志在哪 | 无 | 无 | ★★★☆☆ |

**R2 验收**：门禁全绿 + 用隔离实例重放每条错误路径（端口占用/无内核/磁盘满模拟/离线）核对中文文案与 toast；保存设置与导入并发用例（R2-6 的回归测试）。

### R3 · 稳定批（状态：代码项已完成 2026-11-29；R3-12 真机矩阵待用户配合）

| # | 改进点 | 原因 | 兼容性 | 风险 | 性价比 |
|---|---|---|---|---|---|
| R3-1 | 内核重装/更新与 startProxy 完整互斥（CoreStore 写入串行化确认 + `h.mu` 语义收口） | R1-4 的完整版：版本指针/回滚位不被并发写坏 | 磁盘格式不变 | 中 | ★★★★☆ |
| R3-2 | `MarkBad` 带时间戳与失败归因；被抑制的更新在 UI 显式提示「该版本曾启动失败，可强制重试」 | 一次环境性失败（杀软首扫>15s）= 该内核永久沉默 | `bad []string` 保留、新增 `badSince`，旧索引可读 | 中 | ★★★★☆ |
| R3-3 | `publishSecret` 补非 NTFS 回退（`O_EXCL` + 读回校验，按注释本意） | 装到 exFAT/U 盘的用户的「永远无法启动」 | NTFS 行为不变 | 低 | ★★★☆☆ |
| R3-4 | 内核下载：60s 单镜像硬上限→「最低吞吐阈值 + 总预算」；磁盘剩余空间预检；ENOSPC/截断分类文案 | 校园网限速 250–640KB/s 以下用户永远装不上；磁盘满提示「检查网络」 | 放宽上限会让蠕动镜像占满 4 分钟——用首 N 秒吞吐阈值规避 | 中 | ★★★★☆ |
| R3-5 | ~~启动成功后隧道出口探测~~（**2026-11-30 已移除，见 R11**：`api6.ipify.org` 在部分网络不可达，误报"免流可能无法访问公网"） | 现在「启动成功」只证明 9090 应答；WARP 凭据失效=静默假成功 | 前端 start 超时预算 +5s（api-timeouts 同步） | 中 | ★★★★☆ |
| R3-6 | `core.json` 12 候选串行→并发（对齐应用更新的做法） | 前 2 个镜像黑洞时检查从 1.1s→13s | 并发压力可用「latest 组先行」缓解 | 低 | ★★★☆☆ |
| R3-7 | `StopSession` 读快照/删快照进会话锁（或 CAS） | 跨进程（GUI+CLI）并发停止可能删掉新会话基线 | 锁持有仅 +几 ms | 低 | ★★★☆☆ |
| R3-8 | 启动清理 `.incoming-*` 与 `%TEMP%/freev6-core-*`（按 mtime>1h） | 中断的更新各留 ~38MB 直到下次成功 | 与并发 ApplyUpdate 用 mtime 条件规避 | 低 | ★★★☆☆ |
| R3-9 | `startProxy` ctx 入口统一 `WithoutCancel`（快照/管理员/注册与就绪等待态度一致） | 同一 handler 三种 cancel 态度=维护雷 | 无 | 低 | ★★★☆☆ |
| R3-10 | `Rollback` 在 Previous 为空时从 Installed() 取次高版本；`processIsOurs`/`adapterIndex` 精确匹配 | 索引丢失时明明有可用内核却直接报错；残留路由偶发清不净 | 无 | 低 | ★★★☆☆ |
| R3-11 | `/status` 的 `admin/adminError/settingsError` 死字段：利用（非管理员时禁用启动按钮+提示）或删除（省每 3s 一次的提权探测） | 现在字段白算、UI 不读 | 删字段需同步前端 | 低 | ★★★☆☆ |
| R3-12 | 真机矩阵（需要用户配合，会短暂断网）：start/stop 各路径、热点共享、强杀壳/助手、休眠唤醒 | §1.1 未覆盖项全部收口 | — | 排期协商 | ★★★★☆ |

**R3 验收**：新增单测（见 R4-5 的 a/b/d/g 四项先行）；真机矩阵记录表；boot-measure p50 不劣化 >10ms。

### R4 · 工程批（吸收原计划批次 4/5；状态：已完成 2026-11-29）

| # | 改进点 | 原因 | 兼容性 | 风险 | 性价比 |
|---|---|---|---|---|---|
| R4-1 | CI 补全：`cargo test` 接入（FREEV6_TEST_MANIFEST=1，8 用例）；Actions 全部固定 SHA + dependabot（actions/cargo/go/go-modules）；E4 CRLF 免疫格式脚本 | 悬浮 tag 供应链面；Rust 测试从不跑；本机 gofmt 门禁失效（28/96 文件假脏） | CI-only | 无 | ★★★★☆ |
| R4-2 | 前端拆分（原 D3/D4）：`app.js` 4079 行分阶段拆 UMD（更新流程→api 客户端→设置渲染），配 `node --test` 行为测试 | 可维护性；同名顶层 const 冲突风险；回归保护 | 每步独立提交+全量门禁 | 中（经典脚本全局词法环境） | ★★★☆☆ |
| R4-3 | Rust `main.rs` lib 化（纯函数入 lib.rs）；`startProxy` 按阶段拆函数；两个后台下载状态机抽 `backgroundJob`；`writeFileAtomic` 抽 `internal/fsutil` 三处共用 | 可读性与可测性 | 纯重构 | 中 | ★★★☆☆ |
| R4-4 | 测试补齐优先四项：ApplyUpdate 失败不动现有内核 / Rollback 拒 Bad / StopSession 停核超时语义 / WithSessionLock 超时返回 | 守住四条已文档化的承诺 | 无 | 低 | ★★★★☆ |
| R4-5 | `AGENTS.md`/`SECURITY.md`/`CONTRIBUTING.md`；E5 镜像前缀单一来源；E6 慢测试 `-short` 分组 | 新会话上下文成本；`internal/mihomo` 36s 拖慢本地循环 | 无 | 低 | ★★★☆☆ |
| R4-6 | `visibilitychange` 轮询节流（≥500ms） | 防御性：WebView2 可见性抖动时避免请求风暴（本轮实测到的环境行为） | 无 | 无 | ★★★☆☆ |

### R5 · 跨仓库与发布批（状态：待拍板）

| # | 改进点 | 说明 | 谁来做 | 状态（2026-11-29） |
|---|---|---|---|---|
| R5-1 | **官网 `cleanUrls` 修复**（P0） | 唯一 P0：所有子页面直链 404 空体；含协议/隐私/下载/说明 | 用户（官网仓库推送）；本仓库侧已改完 | **已完成**：三条路径实测 200 且有内容 |
| R5-2 | A2 内核清单 Ed25519 签名（复用应用更新密钥） | 内核以管理员执行，信任模型必须与应用更新对齐 | 跨仓库协调 | **已完成（2026-11-29）**：`core.yml` 发布链签名（缺 secret 失败）、`compat.json` maxApp → 0.5.7（`a2fa257`）；`core-v0.3.0` 已上传 `core.json` + `.sig` 并用内置公钥验签通过；客户端 `coreSignatureRequired = true`，缺签名即拒绝，新增默认严格模式守卫用例 |
| R5-3 | 协议/隐私补「系统级变更」 | 同意的是「本地配置工具」，实际是系统级网络工具 | 用户审措辞 | **已完成**：协议 v1.3 §2.6（a–e），隐私 v1.4 §四.4 补出口探测；措辞沿用原文风格 |
| R5-4 | 发 `v0.5.7-beta.3`（原计划正式版，按用户 2026-11-29 决定改为 beta.3） | 官方下载路径的用户拿不到批次 1–3 的全部修复 | 用户打 tag（约定：仅用户明确要求时） | **已准备**：`index.html` = v0.5.7-beta.3、CHANGELOG 改为 `[0.5.7-beta.3]`（安全/性能/变更/修复四段，风格与 beta.1/2 一致）。**未打 tag** |
| R5-5 | 卸载体验：清计划任务与更新缓存 | 卸载后任务计划程序残留死任务；`%LOCALAPPDATA%` 留 8MB 安装包 | Agent | **已完成**：POSTUNINSTALL 无条件删 `FreeV6 Autostart` 与更新包（nsExec 静默，失败忽略）；被锁内核仍由 `/REBOOTOK` 兜底 |
| R5-6 | `state/` ACL 收紧或 DPAPI | 实机 `D:\app\FreeV6\state` = `Authenticated Users:(M)`，同机其他账户可读私钥 | 需拍板 | **暂不做（用户 2026-11-29 决定），列为待办** |

---

### R6 · 正确性批（状态：**已完成** 2026-11-29）

来自 §2.5 的验收发现。目标是"用户不会莫名丢配置、自愈路径真的自愈、错误文案不
再透传英文"，全部是小面积改动 + 单测，不碰发布链路。

| # | 改进点 | 原因（用户可感知） | 兼容性 | 风险 | 性价比 |
|---|---|---|---|---|---|
| R6-1 | 设置保存改回"写入事务内合并"（F1）：把 `mergeSettingsOnto(&current, *s, body)` 放回最终 `updateSettings` 闭包；`PUT /settings` 与 `reset` 共用一把 `settingsPutMu` 串行化（副作用仍在锁外，保留 15s 超时） | 现在导入链式/备用后，若在"保存设置且切换开机自启"的窗口（≤15s）内发生并发，导入会被整体回滚，表现为"出口自己变回裸 WARP"。旧实现没有这个问题 | API 与 `settings.json` 格式不变；两个设置写入串行（GUI 是唯一写入方，导入走 `configMu` 不受影响） | 低-中：新增一把锁，锁序固定 `settingsPutMu → configMu → settingsMu`（reset）与 `settingsPutMu → settingsMu`（PUT），需写进注释与 AGENTS | ★★★★★ |
| R6-2 | 适配器名匹配统一（F2）：抽出纯函数 `matchesAdapterName(friendly, want)`，接受"精确 / `名字 2` / `名字 (2)`"，`adapterIndex` 与 `AdapterPresent` 共用 | 崩溃残留的重名适配器（`FreeV6TUN 2`）现在会被"等到超时"却永远找不到索引，`ClearTunRoutes` 返回 0——正好卡在"有 IPv6 地址但什么都连不上"的自愈路径上 | 只放宽到"名字+空格数字 / 名字+(数字)"，不回到会误伤 `FreeV6TUN-old` 的宽前缀 | 低：纯函数 + 表驱动单测，不改调用方语义 | ★★★★☆ |
| R6-3 | `PUT /settings` 非法 mode 文案中文化（F5）：`mode 只能是 rule、global 或 direct` | 唯一还在透传英文的 API 错误；违反 AGENTS §6 | 无（GUI 不会发送非法 mode） | 无 | ★★★☆☆ |
| R6-4 | api-client 兜底档位 180s → 425s（F3），并在 `api-client.test.js` 断言 | `lib/api-timeouts.js` 加载失败时，一次正常的长启动会被误判超时 | 无（仅兜底路径） | 无 | ★★★☆☆ |

**R6 验收**：
1. 新增单测：写入时合并（并发导入不被回滚）、适配器名表驱动（含 `FreeV6TUN-old` 必须为 false）、兜底档位断言。
2. 门禁全绿：`go test ./...`、`go vet`、`staticcheck`、`node --check` + `node --test`、`check-fmt.ps1`、`cargo check`（未改 Rust，回归）。
3. 隔离实例真机复跑：导入链式 → 触发一次带 `autoStart` 翻转的设置保存 → `GET /settings` 仍 `chainEnabled=true`；非法 mode 返回中文；改完 `PUT` 两次并发不再互相覆盖。
4. 只读观察运行实例 `helper.log`，不应出现新告警。

**R6 回滚**：四个独立提交，逐条可 revert；无数据格式迁移。

### R7 · 工程质量批（状态：**已完成** 2026-11-29）

| # | 改进点 | 原因 | 兼容性 | 风险 | 性价比 |
|---|---|---|---|---|---|
| R7-1 | `internal/fsutil`、`internal/backgroundjob` 补单测（F4） | 前者承载全部原子写（settings/config/CLI warp.json），后者是两台下载状态机的骨架，目前只有 handler 的间接覆盖 | 无 | 无 | ★★★☆☆ |
| R7-2 | `docs/handover.md` 同步 R1–R4（F6）：代码地图/行数、lib 模块清单、start 425s、Go 1.26、批次表并入 R1–R7 | 交接文档已与仓库脱节，接手人按它读会找错文件 | 纯文档 | 无 | ★★★★☆ |
| R7-3 | 修正本文件 §5 R4-2 的"app.js 减重"口径（F7） | 实际 4079→4084 行；收益是 21 个行为测试，不纠正会误导后续判断 | 纯文档 | 无 | ★★☆☆☆ |

**R7 验收**：`go test ./...` 全绿且新增用例覆盖 Begin 重入/Finish/Snapshot、原子写失败路径；
handover 的每条数字与命令重新核对；`check-fmt.ps1` 绿；CI 绿。

---

### R8 · 安全基线批（状态：**已完成** 2026-11-29）

| # | 改进点 | 原因 | 兼容性 | 风险 | 性价比 |
|---|---|---|---|---|---|
| R8-1 | Go 工具链 1.26.0/1.26.3 → **1.26.11**（改 `go.mod` 的 `go` 指令；CI 的 `go-version-file` 自动跟随） | govulncheck 报 19 个**可达**的标准库 CVE（net/http 解析、x509 校验、tls、url、asn1、textproto）。内核/更新下载全部走 net/http，镜像返回畸形响应即可触发 | 代码无需改动；本机能取到 1.26.11（已实测 `GOTOOLCHAIN=go1.26.11 go version`）。**注意**：CN 环境默认 `GOPROXY=proxy.golang.org` 取不到工具链，需要换 `goproxy.cn` 或预装 | 低：只升补丁版本；回归靠全量门禁 | ★★★★★ |
| R8-2 | CI 增加 `govulncheck`（上传 SARIF 或直接失败） | 本轮之前没人跑过它，19 个 CVE 是"沉默"的；工具链再漂移会立刻红 | CI-only | 低：扫描 ~40s；误报可用 `#nosec`/allowlist 处理（本项目暂无） | ★★★★★ |

**R8 验收**：`govulncheck ./...` 输出 0 个可达漏洞；全量门禁绿；CI 绿；`go version` 在 CI 日志里为 1.26.11。

### R9 · 前端与日志健壮性批（状态：**已完成** 2026-11-29）

| # | 改进点 | 原因 | 兼容性 | 风险 | 性价比 |
|---|---|---|---|---|---|
| R9-1 | `pollStatus` 加单飞标志（与 `fetchTraffic`/`fetchProxies` 同款），并丢弃过期响应 | helper 挂死/半死时每 3s 叠一次 `/status`+`/runtime`；旧响应回来后还可能把 `helperOnline`、`proxy.running` 拨回旧值 | 无 | 低：改 10 行，配一条 node 行为测试 | ★★★★☆ |
| R9-2 | `append_helper_log` 按**行边界**截断（并保证 UTF-8 边界） | 现在 `body[len-keep..]` 可能切在多字节字符中间，日志抽屉首行是乱码，排障时容易被当成"日志坏了" | 日志格式不变 | 低：Rust 纯函数 + 单测 | ★★★☆☆ |

**R9 验收**：node 测试覆盖"慢响应期间的第二次 tick 被跳过"；Rust 单测覆盖"截断点落在多字节字符/行中间"；隔离实例里制造一次慢响应（`/status` 挂起）确认不叠加。

### R10 · 工程补齐批（状态：**已完成** 2026-11-29）

| # | 改进点 | 原因 | 兼容性 | 风险 | 性价比 |
|---|---|---|---|---|---|
| R10-1 | `cmd/freev6`（CLI）补测试：参数解析、`status` 输出、`stop` 走 `lifecycle` | 0% 覆盖，但它是无 GUI 环境下唯一能停掉会话的入口；改错就是"停不掉" | 无 | 低：注入假 lifecycle（已有 `runStopSession` 模式） | ★★★★☆ |
| R10-2 | `internal/stallhttp` 补表驱动测试（停滞判定、进度重置、取消） | 所有下载都靠它换线，0% 覆盖 | 无 | 低 | ★★★☆☆ |
| R10-3 | 删除 6 个不可达函数；英文 API 文案中文化（`method not allowed` 等） | 减少误读面；AGENTS §6 的一致性 | 删除的是未引用符号；文案仅 API 层 | 低 | ★★☆☆☆ |
| R10-4 | CI 增加覆盖率报告与下限（先设 55%，只防跌不追高） | 覆盖率目前只能人工跑；加下限防止新代码把整体拉低 | CI-only | 低：首次统计≈65%，55% 有余量 | ★★★☆☆ |

**R10 验收**：`go test -cover ./...` 中 CLI 与 stallhttp 非 0；`deadcode -test` 输出为空；`go test -cover` 汇总 ≥55%；门禁绿。

### R11 · 移除启动后的出口探测（状态：**已完成** 2026-11-30，用户要求）

| # | 改动 | 原因 | 兼容性 | 风险 |
|---|---|---|---|---|
| R11-1 | 删除启动成功后的 `ProbeIPv6Egress` 探测：`/proxy/start` 不再返回 `egress`，`/status` 不再返回 `tunnelDegraded`/`tunnelError`，前端不再记红色日志；`internal/mihomo` 的 `ProbeIPv6Egress`/`EgressStatus` 一并删除 | 探测目标 `api6.ipify.org` 在部分网络（校园网/被墙/仅 v4 出口）不可达，5s 超时后必报"隧道出口探测失败，免流可能无法访问公网"——用户看到的是误报，反而以为软件坏了 | 前端对缺失字段用可选链，旧 UI + 新 helper 也不会报错；`/proxy/start` 只少一个字段 | 低（纯删除，保留 `/ipv6/probe` 的独立探测） |
| R11-2 | start 超时档位 425s → **420s**（`api-timeouts`、`api-client` 兜底、测试断言同步） | 425s 是"最坏 405s + 5s 探测"；探测移除后 420s 仍有 15s 余量 | 无 | 无 |

**R11 验收**：`go test ./...`、`node --test`、`go vet`、`staticcheck` 全绿；隔离实例启动后 `/proxy/start` 响应不含 `egress`、`/status` 不含 `tunnelDegraded`。

## 6. 待拍板决策（批内已含推荐，开工前确认）

| # | 决策 | 推荐 |
|---|---|---|
| D1 | R1 是否按上表 15 项整批做（半天–1 天） | **整批做**：全部零行为风险 |
| D2 | `state/` ACL/DPAPI（R5-6）做不做、何时做 | 延后到 R5，先确认是否有「装在共享目录」的真实用户 |
| D3 | 官网修复（R5-1）由谁何时做 | 用户尽快（5 分钟）；不阻塞本仓库各批 |
| D4 | 发版节奏：R1+R2 后发 beta.3，还是攒到 R3 后发 0.5.7 正式 | R1+R2 后发一版 beta 验证文案类改动，R3 后发正式 |
| D5 | `/status` 的 admin 字段：利用 or 删除（R3-11） | 利用（非管理员前置提示比删除多一点价值） |
| D6 | R6 是否按 F1+F2+F3+F5 整批做（0.5 天） | **整批做**：F1 影响数据不丢，其余三项都是同一轮顺手可验的小修 |
| D7 | F1 的锁方案 | **PUT 串行 + 写入时合并**（推荐）：既消除导入被回滚，又保证"自启副作用"与文件里的值一致；备选"只做写入时合并"仍留两个 PUT 互相覆盖 |
| D8 | F2 的适配器匹配规则 | **精确 + `名字 <数字>` + `名字 (<数字>)`**，拒绝宽前缀（会误伤 `FreeV6TUN-old`） |
| D9 | R8 范围 | **整批做**：G1 是唯一 P1，且修复只是改版本号 + 加一条 CI |
| D10 | R9 是否一起做 | 建议一起：两项都小，且都在"异常路径"上（helper 半死 / 日志截断） |
| D11 | R10 的覆盖率下限 | 先 55%（当前≈65%），只防跌；不设"必须上涨" |

## 7. 工作日志（随做随记，最新在上）

- **2026-11-30（R11，用户要求）**：去掉启动成功后的出口探测。起因是实机日志
  反复出现「隧道出口探测失败，免流可能无法访问公网（IPv6 egress probe timed
  out … api6.ipify.org）」——目标是 IPv6-only 回显服务，校园网/仅 v4 出口下
  必然超时，属误报。改动：`/proxy/start` 去掉 `egress`、`/status` 去掉
  `tunnelDegraded`/`tunnelError`、前端删掉那条红色日志、`ProbeIPv6Egress` 与
  `EgressStatus` 随之删除（`/ipv6/probe` 的独立探测保留）；start 档位
  425s → 420s（探测那 5s 不再需要）。隐私 §四.4 的 ipify 说明与协议 2.6(e)
  的"出口地址探测"同步撤掉，隐私版本回 v1.3（v1.4 的唯一改动就是这句）。

- **2026-11-30（R10）**：`cmd/freev6` 新增 12 个用例（用法/版本/未知命令、干净
  root 的 status 与 stop、脏 pid、路径解析、原子写、坏 WARP 状态），覆盖率
  **0% → 28.4%**；`internal/stallhttp` 6 个用例（计数、错误透传、零进展取消、
  持续进展不误杀、停止幂等、外部取消），**0% → 100%**。删除 6 个不可达函数后
  `deadcode -test` 输出为空。API 层 8 类英文错误改中文，401/403 补 `code`，
  前端改用 `error.code` 判别（不再匹配英文串）。CI 的 go job 一次跑出
  `coverage.out`，新增 **60% 覆盖率下限**（CI 实测 64.8%）。验证：go test/vet/
  staticcheck 全绿、node 66/66、check-fmt 129 文件、cargo check 通过。

- **2026-11-29（R8+R9）**：R8：`go.mod` → `go 1.26.11`（CI 的 `go-version-file`
  自动跟随），`govulncheck@v1.10.0` 复核 **No vulnerabilities found**（此前 19 个
  可达标准库 CVE）；CI 增加 Govulncheck 步骤（固定版本，失败即红）。R9：新增
  `web/lib/single-flight.js` 并给 `pollStatus` 包一层单飞（6 个用例，含 UMD
  全局路径）；`log_tail` 移入 Rust lib 并按行/UTF-8 边界截断（4 个用例）。
  验证：go test/vet/staticcheck（Go 1.26.11）全绿、node **66/66**、cargo 13/13、
  check-fmt 绿；待推送后看 CI。

- **2026-11-29（第二轮全面审查，未改代码）**：门禁复跑全绿（go test/vet/
  staticcheck、node 60/60、check-fmt、cargo check）；测得覆盖率（CLI 0%、
  stallhttp 0%、network 56.6%、helper 59.1%、mihomo 74.0%）；`govulncheck`
  发现 **19 个可达的标准库 CVE**（修复到 Go 1.26.11，本机 1.26.3、CI 1.26.0）；
  `deadcode` 找到 6 个不可达函数；CI 时长 109–125s；Dependabot 开放告警 0；
  boot p50 30ms。前端走读确认 `pollStatus` 缺少单飞保护、日志截断按字节切。
  产出 G1–G6 与 R8/R9/R10 三批（§5），等用户批准。运行实例已被用户关闭，
  未做启停类实测。

- **2026-11-29（R5-2 收尾：严格验签生效）**：用户手动上传了 `core-v0.3.0` 的
  `core.json`（maxApp 0.5.7）与 `core.json.sig`，并给 f6-core 加了
  `FREEV6_UPDATE_SIGNING_KEY`。我复核：直接下载两个资产 → `freev6-update-sign
  -verify` **signature OK (key id 2026-11)**。随后把 `coreSignatureRequired`
  改为 `true`，新增"默认必须严格"守卫用例。隔离实例（:39311）实测：
  `/runtime/check` 返回 `latest=core-v0.3.0, available=true, maxApp=0.5.7`，
  helper.log **没有** unsigned 提示；缓存清单同步到 maxApp 0.5.7。测试环境已清理。

- **2026-11-29（R5-2 跨仓库落地）**：f6-core 仓库（`D:\Project WB\f6-core`）
  `core.yml` 的 release job 增加 `Sign core manifest`：生成 `core.json` 后立刻
  `openssl pkeyutl -sign`（Ed25519，与应用更新同一把钥匙），用导出的公钥回验，
  再写 `v1.2026-11.<base64>` 信封；`FREEV6_UPDATE_SIGNING_KEY` 缺失时直接失败，
  绝不发未签名清单。`compat.json` 的 `maxApp` 0.5.6 → **0.5.7**（0.5.7 客户端
  从 beta.2 起就在跑 0.3.0，旧的 ceiling 让它们永远看不到内核更新）。已推送
  `a2fa257`，CI 的 compile check 通过（同时证明工作流 YAML 合法）。
  **openssl 与 Go 工具的签名逐字节一致**（同为 99 字节信封，仅行尾空白差），
  所以流水线里不引 Go 工具也能对上客户端。`v0.3.0` 的签名资产已生成到
  `D:\Project WB\f6-core-sign-out\`，用内置公钥 `-verify` 通过；**上传被
  当前 PAT 的仓库范围挡住（403）**，需用户上传或用带 f6-core Contents:write 的
  token。上传后我才把 `coreSignatureRequired` 改 true。

- **2026-11-29（R5 实施批）**：按用户决定落地 R5-1/2/3/4/5，R5-6 延期。
  R5-2：`internal/mihomo` 拉 `core.json.sig` 并调 `appupdate.Verify`（复用应用更新
  公钥），**先验签后解析**；`coreSignatureRequired=false` 为过渡（f6-core 尚未发布
  签名），签名存在时坏签名一律拒绝。新增 3 个用例（验签收到原始字节 / 坏签名拒绝
  且不落缓存 / 缺失时开关语义）。R5-3：协议 v1.3 §2.6 系统级变更 a–e、隐私 v1.4
  §四.4 补 `api6.ipify.org` 出口探测，沿用原文风格。R5-4：`index.html` 升到
  v0.5.7-beta.3，CHANGELOG 重整为 beta.3 段（安全/性能/变更/修复），补上 R6 的
  两条修复与内核签名说明；**未打 tag**。R5-5：POSTUNINSTALL 无条件删除
  `FreeV6 Autostart` 计划任务与 `%LOCALAPPDATA%\FreeV6\freev6-update-setup.exe`
  （nsExec 静默、失败忽略），被锁文件继续由 `/REBOOTOK` 兜底。
  验证：go test/vet/staticcheck ✓、node 60/60 ✓、check-fmt ✓、`cargo tauri build`
  全量出包（makensis 编译钩子无错）；真机卸载/安装待用户配合执行。

- **2026-11-29（R7 工程质量批）**：F4/F6/F7 落地。新增 `internal/fsutil` 与
  `internal/backgroundjob` 单测（原子写的父目录创建/覆盖/中文错误包装/无残留临时
  文件/读写并发不撕裂；状态机的 idle→downloading→done|error、重入拒绝、计数器
  重置、并发进度与快照）。**两条关键用例都做了负向验证**：把 `WriteFileAtomic`
  改成直接 `os.WriteFile` 后并发用例必红；`settings` 回归用例去掉写入时合并后
  必红。`docs/handover.md` 按 R1–R6 全面同步（代码地图/行数/lib 清单/425s 档位/
  Go 1.26/CI 已跑 cargo test/新增 dependabot 陷阱/批次表并入 R6/R7）。修正 R4 的
  "app.js 减重"口径。验证：go test 全量 ✓、vet/staticcheck ✓、node 60/60 ✓、
  check-fmt ✓；CI 待推送后确认。

- **2026-11-29（R6 正确性批）**：F1/F2/F3/F5 四项落地，三个提交（helper /
  network / web）。F1：`PUT /settings` 与 `reset` 共用 `settingsPutMu`，最终合并
  回到写入事务内（`mergeSettingsOnto(&current, *s, body)`），自启副作用仍在锁外；
  新增回归用例 `TestSettingsPutKeepsImportLandedDuringSideEffect`——用可注入的
  `applyAutoStart` 在副作用阶段插入一次链式导入，**把写入时合并去掉该用例必红**
  （已实测 FAIL），恢复后 PASS。F2：`matchesAdapterName`（精确 / `名字 N` /
  `名字 (N)`）成为唯一判定，`adapterIndex` 与 `AdapterPresent` 共用，表驱动 14 例
  （含 `FreeV6TUN-old`、`FreeV6TUN2` 必须为 false）。F3：api-client 兜底
  180s→425s 并加断言。F5：非法 mode 文案中文化。
  验证：`go test` 全量 ✓、vet/staticcheck ✓、`node --test` **60/60** ✓、
  `check-fmt` ✓、`cargo check` ✓；隔离实例（:39111）导入链式 → 保存设置（body
  省略链式字段）→ `chainEnabled` 仍 true、非法 mode 返回中文；8 个并发 PUT 全
  200、终态一致、`settings.json` 可解析。运行实例未动。

- **2026-11-29（R1–R4 验收 + R6/R7 规划）**：复跑全部门禁（go test/vet/staticcheck、
  node 59/59、cargo 9/9、check-fmt 124 文件、check-icons 45、boot p50=24ms），
  隔离实例实测内核下载（12,417,380 字节 / v0.3.0 / SHA 一致）、端口冲突中文+detail、
  更新检查、`/runtime/check` 与 `/status` 新字段；只读核对运行实例日志的时间戳与
  banner（与进程 StartTime 逐秒对齐）；官网三条子路径均 200。**结论：R1–R4 通过**，
  另记 9 条发现（F1–F9，见 §2.5）。其中 F1 是 R2-6 引入的真实回归（设置保存把
  并发导入整体回滚），F2 是 R3-10 收紧匹配后与 `AdapterPresent` 不一致。
  已把 R6（F1/F2/F3/F5）与 R7（F4/F6/F7）写入 §5，**等用户批准后开工**。
  CI 在 `43cac7c` 与 `1398c8e` 为绿；中途 `6c6d993` 红是 setup-go v7 的
  `GOTOOLCHAIN=local` 撞上 go.mod 1.26，已由用户修复（F8 记录为经验）。

- **2026-11-29（R4 工程批）**：R4-1..R4-6 全部落地。R4-1：rust job 接入 cargo test
  （FREEV6_TEST_MANIFEST=1，旧注释的 740 不可跑前提已被 build.rs 逃逸门推翻）；
  8 个 action 全部固定 SHA（API 解析当前版本）+ dependabot 三生态；CRLF 免疫
  格式脚本 scripts/check-fmt.ps1 + 工作树归一化（49 文件假脏根治）。R4-4：更新
  失败不动指针（下载/自检两路径）、WithSessionLock 超时——实测抓到 x/sys
  CreateMutex 对已存在互斥量报错致**跨进程锁从未生效**的生产 bug 并修复；回滚
  拒 Bad / 停止失败不清路由确认已有覆盖。R4-6：前台回切刷新节流 500ms。R4-5：
  AGENTS/SECURITY/CONTRIBUTING 三文档；E5 internal/mirrors 单源（transport
  白名单曾与 update 前缀差一台主机）；E6 -short 快速循环 37s→5s。R4-3：
  internal/fsutil（三处原子写合一，CLI 的 warp.json 改原子写）、
  internal/backgroundjob（两台下载状态机骨架合一）、startProxy 五阶段拆分
  （错误形状逐字节不变，chain/shutdown 测试护航）、Rust lib.rs 纯函数迁出
  （token/本地时间戳/setup 路径，测试随迁）。R4-2 三阶段：lib/api-client.js
  （token/回落/超时/401，会话状态私有化）、lib/update-decision.js（更新决策）、
  lib/settings-decisions.js（内核行决策）+ 21 个行为测试；app.js 仍是 4084 行
  （拆分后略有增长：纯逻辑搬走约 260 行，UI 编排与注释补回同量），真正的收益是
  这 21 个用例把决策与 DOM 解耦，而不是体积。验证：go test 全量 ✓、vet/staticcheck ✓、node 59/59 ✓、cargo 9/9
  ✓、浏览器冒烟（三模块加载 + 设置页离线渲染）✓。每阶段独立提交并推送，CI
  逐段验证。- **2026-11-29（R3-12 真机矩阵）**：用户新构建（含 R2+R3）实装 `D:\app\FreeV6` 后逐项实测：
  M0 安装 ✓（无写文件错误）、M1 启动 ×2 ✓（出口探测通过，无降级日志）、M2 停止 ×2 ✓
  （adapter gone=true、零残留路由）、M4a 强杀 f6-core 自愈 ✓、M4b 强杀 helper → 组件异常
  弹窗 + 日志文件夹按钮 ✓、M6 注入假内核 v0.9.9 → 自动回滚 v0.3.0 重试成功 + badSince/
  badReason 落盘（200 字符截断实测）+ 假文件被 Prune 自动回收 ✓；M3/M5 由用户自行执行。
  记录表：`docs/design/2026-11-29-r3-matrix-record.md`。boot-measure p50=26ms（验收内）。
  R3 批至此全部完成（R3-12 含真机项）。
- **2026-11-29（R3 稳定批代码项）**：R3-1..R3-11 全部落地。R3-1 内核更新拆 prepare/commit：下载自检不占启动锁，切指针在 h.mu 内与 startProxy 互斥，总预算按包大小/最低吞吐动态算（4–15 分钟）；R3-2 MarkBad 落 badSince/badReason（旧索引兼容），/runtime/check 回传 suppressed 字段，前端 pill 附「曾启动失败」+ 日志说明 + 手动更新自动带 force；R3-3 publishSecret 链接失败后走 O_EXCL+读回校验回退（exFAT/U 盘可用）；R3-4 磁盘预检（GetDiskFreeSpaceEx，仅 Windows，查询失败不阻断）+ 吞吐闸（128KB/s 平均，宽限期 20s）+ ENOSPC 分类中文文案；R3-5 启动成功后 ProbeIPv6Egress ≤5s 探测隧道出口，/status 回传 tunnelDegraded，前端 api-timeouts start 档 420s→425s；R3-6 清单候选两波并发（latest 组 6 条并发 → 兜底组）；R3-7 StopSession 快照 CAS（加载时记存在性+mtime，删除前复验，变了跳过）；R3-8 启动清 .incoming-*/​*.tmp/%TEMP% freev6-core-*（mtime>1h）；R3-9 管理员检查与快照 ctx 统一 WithoutCancel；R3-10 Rollback 回退到次高非 Bad 版本 + processIsOurs/adapterIndex 全路径精确匹配；R3-11 非管理员时 FAB 提前禁用+说明。验证：go test 全量 ✓（新增 8 个用例）、vet/staticcheck ✓、node 38/38 ✓（api-timeouts start 425s 断言同步）、cargo 9/9 ✓；隔离冒烟：启动清理残骸 ✓、/status tunnelDegraded 字段 ✓、/runtime/check suppressed ✓、端口冲突中文不变 ✓；测试环境已清理，用户实例未动。R3-12 真机矩阵待用户配合（会短暂断网）。
- **2026-11-28（R2 体验批 + 官网 P0）**：用户批准 R2 整批，并确认官网仓库在 `D:\Project\freev6 docs`。R2-1..R2-9 全部落地：错误文案中文化（端口占用/管理员/写文件/WARP 分类/公告，原文入 `detail`）；内核下载失败 toast 带原因短语 + 3s 自动展开日志抽屉；引导页前置条件×3；README 快速开始 + 流量口径对齐；版本行「检查更新」（无更新/失败分支分开）；settings PUT 自启副作用移出 settingsMu + schtasks 15s/reg 5s 超时 + 失败回滚计划任务 + 中文文案；备用配置锁定入口灰显「维护者未开放」；术语统一「内核」+ 凭据说明 + 窗口/托盘标题 FreeV6；「组件异常」弹窗加「打开日志文件夹」（ShellExecuteW）。官网仓库 vercel.json 加 cleanUrls（R5-1）。验证：go build/vet/staticcheck 全绿，go test 全绿（含新增 describeWarpError/writeFileAtomic 中文包装测试 + 更新端口冲突用例断言中文+detail）；node --check + 38/38；cargo test 9/9。隔离实例冒烟：端口占用 → 409 中文+detail+code ✓、自启失败 → 500 中文+code ✓、cloud-config locked:true ✓；测试环境已清理，用户运行实例未受影响。- **2026-11-28（安装器热修，用户实测反馈）**：用户编译后手动安装报“Error opening file for writing: freev6-desktop.exe”。根因：PREINSTALL 钩子用 nsis_tauri_utils::FindProcessCurrentUser 枚举进程，上游 #59（get_sid 悬垂指针）可把“运行中”误判为“未运行”，叠加非提权安装器无法可靠识别提权实例；而正在运行的 FreeV6 锁住了 exe。修复：钩子改为用 System::Call CreateFileW(GENERIC_WRITE, share 0) 直接探测安装目标是否可写（运行中 → 共享冲突 32/33 → 弹「请先退出软件」重试；权限不足 → 指导管理员运行；缺失 → 视为可写）；静默/被动模式改为有界等待（15s）后沿用 stock 行为，避免应用内更新的退出竞态。PREUNINSTALL 同款修复（顺带清除过时的 mihomo-windows-amd64-v3.exe 枚举项）。已验证：PowerShell 实测运行中 exe 独占写打开 → 共享冲突、空闲文件 → 成功；cargo tauri build 全量构建通过（makensis 编译钩子无错），产出 FreeV6_0.5.7_x64-setup.exe。用户操作：先退出软件再运行新安装包；上次失败安装可能留下混合文件，重跑新安装包会全部覆盖修复。
- **2026-11-28（R1 实施轮）**：用户批准 R1 整批后实施，15/15 项全部落地：
  - 文案：兔流→免流、核心弹窗约 12MB、maxApp 误导日志改为「暂不提示」语义、FAB 离线 toast、core-missing 中文+code+前端下载框引导。
  - Go：`internal/mihomo/transport.go` 新增内核下载/清单重定向守卫（镜像+GitHub 白名单、https、loopback http 仅测试）；`Rollback()` 拒绝 Bad 版本；`downloadRuntime` force 检查持 `h.mu.TryLock` + `statusErr` 返 500；helper 启动 banner。
  - Rust：helper.log 每行带本地时间戳（GetLocalTime FFI，不引 chrono）；壳侧记录会话起点（版本/端口/root）与 helper 退出事件。
  - 工程：删除 web/vendor 的 8 个 development/node 目录 + 6 个 package.json（409→215 文件，-0.6MB）；CI 四个 workflow 加 timeout-minutes，ci.yml 加 permissions+concurrency；THIRD-PARTY 两份同步补 x/sys 与 Rust 直接依赖，新增 BSD-3-Clause.txt；README LICENSES 链接修正；.gitignore 加 .zwork/；删除根目录含私钥的遗留 mihomo.yaml 与安装目录 .exe.old；notice.json 更新 v0.5.7-beta.2 公告。
  - 测试：新增 4 个用例（Rollback 拒 Bad / 重定向守卫×2 / force 互斥 409）+ Rust local_timestamp 格式测试。
  - **复核结果**：go test 全绿（EXIT=0）、go vet EXIT=0、staticcheck EXIT=0、cargo check/test 9/9、node --test 38/38、check-icons ok；浏览器冒烟（隔离 helper+web）：页面加载、FAB 离线 toast、更新弹窗「停止免流」、核心弹窗「约 12 MB」、内核下载 0→100%→就绪、端口冲突、浅色主题、日志抽屉、接入点空态全部通过。已知遗留：端口冲突日志仍是英文原文（R2-1）；gofmt 本地 CRLF 假阳性照旧（CI 为准）。
- **2026-11-28（审查轮）**：完成全面审查（§1–§5）。门禁基线全绿；boot p50=22ms；实机 UI 测试 17 项（§2.2）；产出 4 份子报告（`docs/agent/review-2026-11-28/`）。测试环境（隔离 helper :38911 / 静态服务 :38912 / 临时 root）已清理，本机运行实例未受影响。**未改任何产品代码**；仅新增本文件。R1 待批准。
