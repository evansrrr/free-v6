# AGENTS.md — 在本仓库工作的 AI 代理须知

FreeV6 是教育网 IPv6 免流客户端：Tauri 2 壳（`src-tauri`）+ Go 本地助手
（`cmd/freev6-helper`，唯一本地 API）+ 定制 mihomo 内核（f6-core，独立仓库）+
原生 JS 前端（`web/`，无框架、经典脚本 + UMD lib）。

## 布局速查

| 路径 | 内容 |
| --- | --- |
| `cmd/freev6-helper` | 本地 API 服务端（127.0.0.1 随机端口 + bearer token）、settings/cloud/notice |
| `cmd/freev6` | CLI（启停复用 `internal/lifecycle`） |
| `internal/mihomo` | 配置渲染、内核存储/更新、会话锁、传输白名单、出口探测 |
| `internal/lifecycle` | 停止会话的唯一路径（GUI/CLI 共用，测试注入假实现） |
| `internal/network` | Windows 网络操作（TUN 路由、ICS 热点、DNS、快照） |
| `internal/mirrors` | 加速镜像族与 GitHub 主机的**唯一来源**（E5） |
| `src-tauri` | 壳：托盘/热键/更新应用/组件异常弹窗；`cargo test` 需 `FREEV6_TEST_MANIFEST=1` |
| `web/app.js` + `web/lib/*.js` | UI 主逻辑（经典脚本，顶层 const 不进 window；lib 是 UMD） |
| `docs/plan.md` | 改进计划唯一事实源（§7 工作日志最新在上） |
| `docs/design/*-record.md` | 每批改动的实测记录 |

## 命令

```powershell
# Go（GOCACHE 需要显式设置的环境下）
go build ./...; go test ./...; go vet ./...
go test -coverprofile=coverage.out ./...   # 覆盖率，CI 下限 60%
go run honnef.co/go/tools/cmd/staticcheck@v0.8.2 ./...
go test -short ./internal/mihomo     # 本地快速循环（37s → 5s）

# Rust（非提权跑测试必须换 asInvoker 清单）
$env:FREEV6_TEST_MANIFEST='1'; cargo test --locked   # 在 src-tauri/

# 前端
node --check web/app.js; node --test tests/*.test.js
python scripts/check-icons.py        # 图标子集门禁，新增 md-icon 名必查

# 格式（CRLF 免疫，与 CI 同语义）
powershell -File scripts/check-fmt.ps1
```

## 硬规则

1. **提交信息英文**（conventional commits：`fix(web)/feat(mihomo)/ci/docs`）；
   CHANGELOG、plan.md、docs 面向用户的文档用中文。
2. **不打版本 tag、不发版**，除非用户明确要求（发版流程见 `docs/release.md`）。
3. **绝不碰运行中的安装**（`D:\app\FreeV6`）：不启停、不杀进程、不改其文件。
   测试一律用隔离 root + 高位端口（`FREEV6_ROOT`/`FREEV6_API_PORT`/
   `FREEV6_API_TOKEN`），用完清理。
4. **行尾 LF**（`.gitattributes eol=lf`）；旧检出 CRLF 假脏时先
   `git checkout-index -f -a` 再改。gofmt 判断用 `scripts/check-fmt.ps1`。
5. **镜像清单只改 `internal/mirrors`**（E5 单一来源），两处消费方都从它初始化。
6. 错误文案面向用户的必须是中文；英文/系统原文放 `detail` 字段给日志排障。
7. 锁序固定 `settingsPutMu → configMu → settingsMu`；`settingsPutMu` 串行化
   整个「保存设置」请求（判断自启 → 副作用 → 写入），`h.mu` 保护启停关键段，
   内核更新的指针切换（staged commit）必须等在它后面。
8. 涉及网络/系统状态的真实机测试先征求用户同意（会短暂断网），用
   `docs/design/*-record.md` 记录。

## CI 门禁（push 即跑，全绿才算完）

gofmt（LF）· go test ./... · go vet · staticcheck · govulncheck · go-race（ubuntu，
Windows 专属代码不在内）· cargo check + cargo test · node --check 全部
脚本 · node --test 60+ · check-icons · 覆盖率 ≥60%。
