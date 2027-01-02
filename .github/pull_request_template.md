## 改动说明
<!-- 一句话说明改了什么、为什么。 -->

## 验证
- [ ] `go test -count=1 ./...`、`go vet ./...`、`go run honnef.co/go/tools/cmd/staticcheck@v0.8.2 ./...`
- [ ] 逐个检查前端脚本：`for f in web/*.js web/lib/*.js; do node --check "$f"; done`；`node --test tests/*.test.js`
- [ ] 涉及 `src-tauri` 时：`FREEV6_TEST_MANIFEST=1 cargo check --locked --manifest-path src-tauri/Cargo.toml && FREEV6_TEST_MANIFEST=1 cargo test --locked --manifest-path src-tauri/Cargo.toml`（PowerShell：`$env:FREEV6_TEST_MANIFEST='1'; cargo check --locked --manifest-path src-tauri/Cargo.toml; cargo test --locked --manifest-path src-tauri/Cargo.toml`）
- [ ] `powershell -File scripts/check-fmt.ps1`
- [ ] 涉及真实网络 / 启停 / 安装：已在隔离环境实测并在下方写明结果；不适用则说明原因
- [ ] 未包含本地/代理产物（`AGENTS.md`、`.workbuddy/`、未跟踪的 `docs/` 笔记等）；仓库已跟踪的 `docs/` 文件可正常修改

## 实测记录（涉及真机 / 网络时填写）
<!-- 环境、步骤、结果；不适用可留空 -->

## 关联 Issue
<!-- fix/feat/perf 必须关联：Fixes #123；确无 issue 时加 skip-changelog 标签并说明原因 -->

Fixes #
