# 安全政策

## 支持的版本

只受理**最新 release** 与 `main` 分支的报告；旧版本不 Backport。

## 如何报告

请使用 GitHub 的 **Private vulnerability reporting**（仓库 Security 标签页 →
Report a vulnerability）。开洞报告请勿公开 issue；我们会先私下确认、
修复并发布 advisory 后再公开。

请给出：影响（保密性/完整性/可用性）、复现步骤或 PoC、涉及的组件路径、
你评估的严重级别。

## 范围内（值得报告的）

- **本地 API 鉴权**：helper 只监听 127.0.0.1 且校验每请求 bearer token
  （每次启动随机生成）。任何绕过 token、跨源读取、DNS rebinding 到本地
  API 的路径。
- **更新信任链**：`version.json` 的签名校验（`internal/appupdate`）、
  beta 通道指针、内核清单的传输白名单（`internal/mirrors` +
  `internal/mihomo/transport.go`）。任何伪造清单、绕过签名、白名单逃逸
  （302 到任意主机、降级 http）的路径。
- **提权面**：helper 与桌面壳以管理员运行（TUN 需要）。任何从低权限进程、
  webview、本地文件写入到提权执行的路径。
- **凭据存储**：`state/warp.json`、`state/mihomo.yaml` 含私钥，权限 0600
  + 安装目录 ACL。可被同机其他账户读取的实际路径。
- **链式代理/备用配置导入**：YAML 解析、订阅拉取 SSRF 面。

## 范围外

- 「免流」功能本身的适用性、校园网合规问题（见 `docs/agreement.md`）。
- 需要已获管理员权限或本地代码执行的攻击（本地提权链不在模型内，但
  webview → 原生 的路径在）。
- 对 Cloudflare/GitHub/镜像站等服务本身的攻击。

## 安全设计速览（供报告者对照）

- 前端 ↔ helper：loopback + 每次启动随机的 32 字节 bearer token，CORS
  仅回显白名单 Origin。
- 更新清单 Ed25519 签名，公钥内置（`internal/appupdate/update_public.pem`）；
  未签名/验签失败一律拒绝执行下载的更新。
- 内核与应用更新的下载链路强制 https + 主机白名单 + 重定向跳数上限；
  下载的内核哈希必须与清单一致。
- 壳与助手同 Job 运行；停止序列在跨进程会话锁内完成（见
  `internal/mihomo/sessionlock_windows.go`）。
