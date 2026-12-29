# 安全政策

## 支持的版本

只受理**最新Release**及`main` 分支的报告；远古版本不处理。

## 如何报告

请使用GitHub **Private vulnerability reporting**（仓库Security标签页 ->
Report a vulnerability，或直接打开
https://github.com/evansrrr/free-v6/security/advisories/new ）。严重漏洞请勿公开issue，感谢。
我们会先私下确认、修复并发布advisory后再公开。

请给出：影响、复现步骤、涉及的组件路径、严重级别

## 合理范围

- **本地api鉴权**：helper只监听127.0.0.1且校验请求token。任何绕过token、跨源读取、DNS rebinding到本地api的路径。
- **更新信任链**：`version.json`的签名校验（`internal/appupdate`）、beta通道指针、内核清单白名单（`internal/mirrors`&`internal/mihomo/transport.go`）。任何伪造清单、绕过签名、绕过白名单（302其他主机、降级http）的路径。
- **提权面**：helper与桌面壳以管理员运行。任何从低权限进程、webview、本地文件写入到提权执行的路径。
- **凭据存储**：`state/warp.json`、`state/mihomo.yaml`含私钥，权限0600&安装目录ACL。可被同机其他账户读取的实际路径。
- **链式代理/备用配置导入**：yaml解析、订阅拉取SSRF面，以及其他文件读取权限问题。
- 以及任何可能破坏或影响用户使用、数据安全的问题。

## 范围外（不受理）

- 免流功能本身的适用性、校园网及运营商相关特性及管理条例、合规问题（见 `docs/agreement.md`）。
- 需要已获管理员权限或本地代码执行的攻击。
- 对Cloudflare/GitHub/镜像站等服务本身的攻击。
- 以及任何项目作者无法控制的不可抗力因素。

## 安全设计速览

- 前端&helper：loopback + 每次启动随机的32字节bearer token，CORS仅回显白名单Origin
- 更新清单Ed25519签名（`internal/appupdate/update_public.pem`）；
  未签名/校验失败一律拒绝执行更新
- 内核与应用更新的下载链路强制https+主机白名单+重定向跳数上限；
  下载的内核哈希必须与清单一致
- 壳与helper同job运行；停止序列在跨进程会话锁内完成（`internal/mihomo/sessionlock_windows.go`）

## Code scanning 告警处置说明

Code scanning会把“从可控url发起http请求”标记为SSRF（`go/request-forgery`）。本软件有三处设计使然，已标记为won't fix：

| 告警 | 功能 |
| --- | --- |
| #9 | 应用更新下载 |
| #8 | 备用配置拉取 |
| #7 | 链式订阅导入 |
