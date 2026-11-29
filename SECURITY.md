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

## 按设计的抓取面（Code scanning 告警处置说明）

Code scanning 会把"从用户可控 URL 发起 HTTP 请求"标记为 SSRF
（`go/request-forgery`）。本软件有三处这样的设计使然功能，2026-11-29 经
维护者确认后 dismiss（won't fix）：

| 告警 | 功能 | 为什么是按设计 |
| --- | --- | --- |
| #9 | 应用更新下载 | URL 只能落在 GitHub/镜像白名单（`validateUpdateURL` + `redirectGuard`），内容必须匹配官方签发 SHA256 才会被执行；loopback http 豁免仅服务测试环境 |
| #8 | 备用配置拉取 | 从用户提供的校园门户地址拉取：限校园网可达、专用直连 client、响应只进解析器不回显、上限 2MB |
| #7 | 链式订阅导入 | 用户从自己的提供方导入任意 https 订阅：token 门禁 + 上限 1MB + 响应只进解析器 |

三处的共同点：请求发起者与数据消费者是同一人（配置者本人），不存在
"诱骗服务器访问内部地址再回读"的跨边界面。若未来新增类似功能，请在
实现时保留上述缓解并在本节登记。
