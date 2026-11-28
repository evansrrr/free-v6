<div align="center">
<img alt="logo" height="100" width="100" src="src-tauri/icons/128x128.png" />
<h2> FreeV6 </h2>
<p> 教育网通用 IPv6 免流客户端 </p>

[下载](https://freev6.cc.cd/download) | [使用说明](https://freev6.cc.cd/guide/introduction) | [实现原理](https://ich.cc.cd/2026/05/11/mianliu/) | [官网](https://freev6.cc.cd)

<br />

<a href="https://github.com/evansrrr/free-v6/stargazers">
<img alt="Stargazers" src="https://img.shields.io/github/stars/evansrrr/free-v6?style=for-the-badge&logo=github&color=f9e2af&logoColor=D9E0EE&labelColor=302D41" /></a>
<a href="https://github.com/evansrrr/free-v6/releases/latest">
<img alt="Releases" src="https://img.shields.io/github/release/evansrrr/free-v6.svg?style=for-the-badge&logo=semantic-release&color=cba6f7&logoColor=D9E0EE&labelColor=302D41" /></a>
<a href="https://github.com/evansrrr/free-v6/releases">
<img alt="Downloads" src="https://img.shields.io/github/downloads/evansrrr/free-v6/total?style=for-the-badge&logo=github&color=a6e3a1&logoColor=D9E0EE&labelColor=302D41" /></a>
<a href="https://github.com/evansrrr/free-v6/blob/main/LICENSE">
<img alt="License" src="https://img.shields.io/github/license/evansrrr/free-v6?style=for-the-badge&logo=opensourceinitiative&color=94e2d5&logoColor=D9E0EE&labelColor=302D41" /></a>
<a href="https://github.com/evansrrr/free-v6/issues">
<img alt="Issues" src="https://img.shields.io/github/issues/evansrrr/free-v6?style=for-the-badge&logo=github&color=eba0ac&logoColor=D9E0EE&labelColor=302D41" /></a>
</div>

<br />

![freev6-preview.webp](https://imgs.ich.cc.cd/file/public/1792683632507_freev6-preview.webp)

## 简要说明

> [!TIP]
>
> 详细功能及使用说明请访问 [FreeV6 官网](https://freev6.cc.cd)

### 运行系统

- Windows 11 x64
- Windows 10 x64 部分支持（需安装Webview2）

macOS 与 Android 设备可以使用 [Flux6](https://github.com/study-233/flux6) ([@study-233](https://github.com/study-233))

## 快速开始

1. 从 [官网下载](https://freev6.cc.cd/download) 或 [GitHub Releases](https://github.com/evansrrr/free-v6/releases) 获取安装包
2. 安装时勾选同意《用户协议》与《隐私政策》；被 SmartScreen 拦截时选「更多信息 → 仍要继续」
3. 首次启动会自动下载定制内核（约 12 MB），并注册接入凭据；需要教育网 IPv6 网络
4. 关闭窗口会驻留托盘；托盘右键 → 退出 会停止免流并退出软件
5. 升级前请先退出软件（托盘右键 → 退出）；应用内更新会自动处理

**由于软件未签名，下载或首次运行如被拦截可选择 “更多信息” -> “仍要继续”**

### 功能特色

- 无需注册账户；首次使用会自动注册接入凭据并下载约 12 MB 定制内核，之后一键启动免流
- 自动测试延迟，28个接入点可选，根据实际情况随时调整线路
- 上下行流量的实时视图，本月及累计流量统计数据
- 应用及内核内存占用实时数据，了解性能开销
- 设置白名单网段和域名，开着免流也能访问校内资源
- 向连接 Windows 热点的设备共享免流，手机等设备无需配置，即连即用
- 支持启用链式代理，可导入自有订阅配置
- 开机自启、静默启动、自动运行、快捷键等多种功能设置
- GUI 图形化客户端，Material 3 及多种材质配色可选，具有简洁美观的 UI/UX
- f6-core 核心，专为 FreeV6 定制的精简版内核，以更小的体积实现出色的性能
- 软件内自动检查更新，一键自动下载安装更新，独立测试版更新通道
- 公告板展示最新公告消息，同步重要信息和通知，无主动打扰
- 隐私安全，不收集任何个人信息；命中免流规则的流量经加密隧道交由 Cloudflare WARP（启用备用配置时为该配置的节点），其余流量按规则直连
- 开源无广告，采用 MIT 授权，你可以随意修改发行，但需遵守第三方库许可

bug、问题和建议欢迎提 [issue](https://github.com/evansrrr/free-v6/issues)，再点点 **star** 喵

## 免责声明

本软件仅供学习和研究使用，请勿用于任何非法用途。使用本软件产生的一切后果由用户自行承担。

- 开发者不对本软件适用性、稳定性作任何明示或暗示的保证，亦不对任何直接、间接、特殊、偶然或后果性损害承担责任
- 部分功能依赖第三方 API 与服务，使用者须自行确保其使用符合相关法律法规及服务协议
- 用户应在遵守校园网及相关网络工具使用条款和规定的前提下使用本软件，开发者不对用户违规使用的行为及其后果负责
- 因使用本软件而导致的账号被限制、设备被隔离或其他损失，开发者不承担任何责任

完整条款见 [用户协议与免责声明](docs/agreement.md) 与 [隐私政策](docs/privacy.md)。使用本软件即表示你已充分理解并同意上述全部条款。

## 许可证

本项目采用 [MIT](LICENSE) 许可，第三方组件许可见 [THIRD-PARTY.txt](THIRD-PARTY.txt) 与 [src-tauri/LICENSES/](src-tauri/LICENSES/)

## 赞助

感谢支持！请我杯喝的QwQ

<img alt="reward" height="200" width="200" src="https://img.ich.cc.cd/file/ichblog/img/reward.jpg" />

<br />

**鸣谢：**

`仍需妙手` `别说了，困` `星汉灿烂` `匿名`

**BKNetwork赞助者：**

`Hikio` `匿名` `清风` `匿名` `SanchoTian` `Gordon` `·` `Debuci` `听枫`

## Star History

<a href="https://www.star-history.com/?repos=evansrrr%2Ffree-v6&type=date&legend=bottom-right">
 <picture>
   <source media="(prefers-color-scheme: dark)" srcset="https://api.star-history.com/chart?repos=evansrrr/free-v6&type=date&theme=dark&legend=top-left" />
   <source media="(prefers-color-scheme: light)" srcset="https://api.star-history.com/chart?repos=evansrrr/free-v6&type=date&legend=top-left" />
   <img alt="Star History Chart" src="https://api.star-history.com/chart?repos=evansrrr/free-v6&type=date&legend=top-left" />
 </picture>
</a>