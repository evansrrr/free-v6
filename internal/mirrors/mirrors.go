// Package mirrors 是加速镜像族与 GitHub 资产主机的唯一来源（E5，R4-5）。
//
// 此前同一份清单在 internal/mihomo（内核下载/传输白名单）与
// cmd/freev6-helper/update.go（应用更新/公告拉取）各存一份——历史上已经
// 漂移过一次（transport.go 白名单与 update.go 前缀差一台机器）。新增或
// 下线镜像只改本包；顺序按 2026-10 校园网实测延迟。
//
// 两处消费方都保留自己的可注入 var（初始化自本包）：测试替换某个 var 时
// 不会连带影响另一条链路，而生产语义永远同源。
package mirrors

// Prefixes 是有序的加速镜像族。每个条目必须以 / 结尾：资产 URL 的改写
// 是 prefix + githubURL 直接拼接。
var Prefixes = []string{
	"https://v6.gh-proxy.org/",
	"https://v4.gh-proxy.org/",
	"https://gh-proxy.com/",
	"https://axisnow.gh-proxy.org/",
	"https://cdn.gh-proxy.org/",
}

// GitHubHosts 是 release 资产可以落地的 github.com 主机集合（302 跳转链
// 的终点）。与镜像族一起构成内核下载的传输白名单，也是清单 URL 的合法
// 校验域。
var GitHubHosts = []string{
	"github.com",
	"objects.githubusercontent.com",
	"release-assets.githubusercontent.com",
}
