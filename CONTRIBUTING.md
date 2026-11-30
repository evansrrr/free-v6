# 参与开发

ok啊

## 环境

- Windows 11 x64（最好）
- Go 1.25.x、Node 20、Rust stable
- 本仓库强制 LF（`.gitattributes`）

## 编译与构建

```powershell
# 壳 + 前端（自动编译go helper sidecar）
cargo tauri dev

# 后端快速测试（-short跳过~30s的探测）
go test -short ./internal/mihomo
go test ./...
go vet ./... && go run honnef.co/go/tools/cmd/staticcheck@v0.8.2 ./...

# rust测试
cd src-tauri; $env:FREEV6_TEST_MANIFEST='1'; cargo test --locked

# 前端
node --check web/app.js && node --test tests/*.test.js
python scripts/check-icons.py      # 新增图标名必须收入字体子集
powershell -File scripts/check-fmt.ps1
```

ci要求上述全部为绿。

## 提交与PR

- 提交信息请使用英文conventional commits（`fix(web):`、`feat(mihomo):`、`ci:`、`docs:`）
- 正文说明目标与验证方式（最好手写，看ai报告很头疼的）
- 请不要改动tags

## 报告问题

普通bug和功能请求请提[issue](https://github.com/evansrrr/free-v6/issues)
**安全漏洞参见SECURITY.md私下提出**，尽量不要公开issue

## 文档与设计

视情况可改动
