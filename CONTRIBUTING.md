# 参与开发

谢谢愿意动手。这一页只讲怎么把改动**安全地**提进来；设计背景见
`docs/plan.md` 与 `docs/agent/` 下的审查报告。

## 环境准备

- Windows 11 x64（网络相关代码大量使用 Windows 专属 API）
- Go 1.25.x、Node 20、Rust stable（`src-tauri`）
- 本仓库强制 LF（`.gitattributes`）；旧检出先
  `git checkout-index -f -a` 归一化行尾

## 开发循环

```powershell
# 壳 + 前端（自动先编译 Go 助手 sidecar）
cargo tauri dev

# 后端快速循环（-short 跳过 ~33s 的真实预算探测）
go test -short ./internal/mihomo
go test ./...                      # 完整门禁
go vet ./... && go run honnef.co/go/tools/cmd/staticcheck@v0.8.2 ./...

# Rust 测试（build.rs 会把清单换成 asInvoker，非提权可跑）
cd src-tauri; $env:FREEV6_TEST_MANIFEST='1'; cargo test --locked

# 前端
node --check web/app.js && node --test tests/*.test.js
python scripts/check-icons.py      # 新增图标名必须先进字体子集清单
powershell -File scripts/check-fmt.ps1
```

CI（push 即跑）要求上述全部为绿；`go-race` 在 ubuntu 上跑，Windows 专属
代码不在其覆盖内，真机矩阵（`docs/design/*-record.md`）负责补这块。

## 提交与 PR

- 提交信息用**英文** conventional commits（`fix(web): …`、`feat(mihomo): …`、
  `ci:`、`docs:`），正文说明动机与验证方式。
- 面向用户的变更必须在 `CHANGELOG.md` 的 `[Unreleased]` 里有一段中文说明。
- 行为改动配测试；重构类改动独立成提交，不与行为修复混在同一提交里。
- 大改动（拆文件、改锁序、动启动序列）先在 `docs/plan.md` 里立条目，
  逐项验收。

## 报告问题

普通 bug 走 [Issues](https://github.com/evansrrr/free-v6/issues)；
**安全漏洞走 SECURITY.md 的私下通道**，不要开公开 issue。

## 文档与设计

- `docs/plan.md`：改进计划与验收（§7 工作日志，最新在上）
- `docs/release.md`：发版清单（维护者）
- `docs/compose/spec/`：本地 API 鉴权、链式代理、安全加固的设计规格
