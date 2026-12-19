package mihomo

import (
	"encoding/json"
	"fmt"
	"net"
	"strings"

	"github.com/yourname/freev6/internal/usbshare"
	"github.com/yourname/freev6/internal/warp"
)

var endpoints = []struct {
	Server string
	Port   int
}{
	{"2606:4700:103::1", 443}, {"2606:4700:103::1", 500},
	{"2606:4700:103::1", 1701}, {"2606:4700:103::1", 4500},
	{"2606:4700:103::1", 4443}, {"2606:4700:103::1", 8443}, {"2606:4700:103::1", 8095},
	{"2606:4700:103::2", 443}, {"2606:4700:103::2", 500},
	{"2606:4700:103::2", 1701}, {"2606:4700:103::2", 4500},
	{"2606:4700:103::2", 4443}, {"2606:4700:103::2", 8443}, {"2606:4700:103::2", 8095},
	{"2606:4700:104::1", 443}, {"2606:4700:104::1", 500},
	{"2606:4700:104::1", 1701}, {"2606:4700:104::1", 4500},
	{"2606:4700:104::1", 4443}, {"2606:4700:104::1", 8443}, {"2606:4700:104::1", 8095},
	{"2606:4700:104::2", 443}, {"2606:4700:104::2", 500},
	{"2606:4700:104::2", 1701}, {"2606:4700:104::2", 4500},
	{"2606:4700:104::2", 4443}, {"2606:4700:104::2", 8443}, {"2606:4700:104::2", 8095},
}

// lanCIDRs / lanCIDRs6 是"内网直连"覆盖的地址段：RFC1918、环回、链路本地、
// CGNAT、组播，以及 IPv6 的 ULA / 链路本地 / 环回 / 组播。
var (
	lanCIDRs = []string{
		"10.0.0.0/8",
		"172.16.0.0/12",
		"192.168.0.0/16",
		"127.0.0.0/8",
		"169.254.0.0/16",
		"100.64.0.0/10",
		"224.0.0.0/4",
	}
	lanCIDRs6 = []string{
		"fc00::/7",
		"fe80::/10",
		"::1/128",
		"ff00::/8",
	}
)

// ruleSets 只保留真正会改变行为的规则集。
//
// 其余 9 张列表（ChinaDomain / GoogleCN / SteamCN / ProxyLite / CMBlog /
// UnBan / CFnat / LocalAreaNetwork / ChinaCompanyIp）的目标分组都是
// 「🚀 节点选择」，与末尾的 MATCH 完全同路——它们不改变任何一条连接的出口，
// 只负责在首次启动时下载 9 份列表、常驻十几万条域名规则（约 100 B/条）。
// 免流场景下国内国外流量都要过 WARP，这套分流本来就没有意义。
// Name 同时是 rule-provider 的名字和缓存文件名：用语义名而不是序号，
// 换列表时才不会读到上一次留下的同序号缓存（provider 只在文件过期时才
// 重新下载，序号复用会静默加载错误的列表）。
var ruleSets = []struct {
	Name  string
	Group string
	URL   string
}{
	// 唯一有实际效果的一张：广告域名直接 REJECT。
	{"banad", "🛑 全球拦截", "https://raw.githubusercontent.com/ACL4SSR/ACL4SSR/master/Clash/BanAD.list"},
}

// RuleSetFileNames 返回会写进 state/ruleset/ 的文件名，供启动清理使用。
func RuleSetFileNames() []string {
	names := make([]string, 0, len(ruleSets))
	for _, ruleSet := range ruleSets {
		names = append(names, ruleSet.Name+".list")
	}
	return names
}

const (
	ModeRule   = "rule"
	ModeGlobal = "global"
	// ModeDirect = mihomo "Global direct connection": every connection goes
	// DIRECT, no rules matched. Developer-mode-only option in the GUI.
	ModeDirect = "direct"
)

type RenderOptions struct {
	Mode        string
	CampusCIDRs []string
	Blacklist   []string
	DevMode     bool
	// ControllerSecret, when non-empty, becomes mihomo's external-controller
	// `secret` so only callers that know it can drive the API on 9090.
	// Empty leaves the rendered config byte-identical to pre-secret builds.
	ControllerSecret string
	// ChainProxies: imported user-owned outbounds appended to the config,
	// dialed through the selected MASQUE node and targeted by MATCH.
	// Empty keeps the rendered config byte-identical to non-chain builds.
	ChainProxies []ChainProxy
	// CloudNodes: 备用配置下发的出口节点。非空时不再渲染内置 28 个 WARP
	// 接入点，也不再要求 warp.Device（校园节点本身就是出口），分组全部由
	// 这些节点构成；规则、TUN、DNS、端口等骨架仍按本地生成。
	CloudNodes []ChainProxy
	// USBShare: 非空时渲染一个只监听 127.0.0.1 的 VLESS 入站，供 USB 连接
	// 的手机 VPN 客户端（v2rayNG/FlClash）经 adb reverse 接入本机内核。
	// nil 时渲染结果与未启用 USB 共享前逐字节一致。
	USBShare *USBShareInbound
}

// USBShareInbound 是 USB 共享 VLESS 入站的参数。
type USBShareInbound struct {
	Port int
	UUID string
}

const configHeader = `# Cloudflare WARP over MASQUE - mihomo config
# needs mihomo Alpha
#
# contains 28 nodes
# take care of your private-key

mixed-port: 7890
allow-lan: false
log-level: error
external-controller: 127.0.0.1:9090
ipv6: true
unified-delay: true
tcp-concurrent: true

profile:
  store-selected: true
  store-fake-ip: true

sniffer:
  enable: true
  sniff:
    HTTP:
      ports: [80, 8080-8880]
      override-destination: true
    TLS:
      ports: [443, 8443]
    QUIC:
      ports: [443, 8443]
  skip-domain:
    - '+.push.apple.com'
    - '+.apple.com'

dns:
  enable: true
  listen: 0.0.0.0:1053
  ipv6: true
  enhanced-mode: fake-ip
  fake-ip-range: 198.18.0.1/16
  fake-ip-filter:
    - '+.lan'
    - '+.local'
    - '*.msftconnecttest.com'
    - '*.msftncsi.com'
  # 全部 DNS 出口只走 IPv6：这个客户端在校园网里靠 IPv6 免流，DNS 一旦用
  # 223.5.5.5 / 1.12.12.12 这类 IPv4 端点，内核自己的解析请求就会变成公网
  # IPv4 流量（内核的 socket 绕过 TUN，直接走物理网卡）。Windows 的连通性
  # 探测（msftconnecttest）会持续触发这条路径，等于后台一直在跑计费 IPv4。
  # 2606:4700:4700::/32 的 443 正是 masque 自己用的那条路，最稳。
  default-nameserver:
    - 2606:4700:4700::1111
    - 2400:3200::1
  nameserver:
    - https://[2606:4700:4700::1111]/dns-query
    - https://[2606:4700:4700::1001]/dns-query
    - 2400:3200::1
    - 2400:3200:baba::1
  proxy-server-nameserver:
    - https://[2606:4700:4700::1111]/dns-query
    - 2400:3200::1
  # 只对真正需要"境外解析"的少数域名单独指定 DoH（规则集与内核发布
  # 都挂在 GitHub / gh-proxy 家族上）。其余域名一律走上面的 nameserver：
  # 被代理的域名由 masque 出站远端解析，本地结果用不到；直连域名基本都是
  # 校园网内的国内域名。所以这里不需要 geosite 全量分流。
  nameserver-policy:
    '+.github.com,+.githubusercontent.com,+.githubassets.com,+.gh-proxy.com,+.gh-proxy.org':
      - https://[2606:4700:4700::1111]/dns-query
      - 2606:4700:4700::1111

`

func Render(w warp.Device) (string, error) {
	return RenderWithOptions(w, RenderOptions{Mode: ModeRule})
}

func RenderWithOptions(w warp.Device, options RenderOptions) (string, error) {
	cloud := len(options.CloudNodes) > 0
	if options.Mode == "" {
		options.Mode = ModeRule
	}
	if err := validateRenderOptions(w, options, cloud); err != nil {
		return "", err
	}
	campusTargets, err := normalizeCampusTargets(options.CampusCIDRs)
	if err != nil {
		return "", err
	}
	blacklist, err := normalizeBlacklist(options.Blacklist)
	if err != nil {
		return "", err
	}

	var b strings.Builder
	b.WriteString(configHeader)
	writeRenderHeader(&b, options)
	names := writeRenderProxies(&b, w, options, cloud)
	writeRenderGroups(&b, options, names)
	writeRenderRules(&b, options, cloud, campusTargets, blacklist)
	writeRenderUSBShare(&b, options)
	return b.String(), nil
}

// validateRenderOptions 校验渲染入参。校园模式下设备凭据完全用不上：网关由
// 云端节点自己带，本地不需要 WARP 注册结果——空 Device 必须放行，否则学生
// 永远启不了。其余模式缺任何一项都直接失败。
func validateRenderOptions(w warp.Device, options RenderOptions, cloud bool) error {
	if !cloud {
		for name, value := range map[string]string{
			"private key":     w.PrivateKey,
			"peer public key": w.PeerPublicKey,
			"IPv4":            w.IPv4,
			"IPv6":            w.IPv6,
		} {
			if strings.TrimSpace(value) == "" {
				return fmt.Errorf("missing %s", name)
			}
		}
	}
	if options.Mode != ModeRule && options.Mode != ModeGlobal && options.Mode != ModeDirect {
		return fmt.Errorf("unsupported mihomo mode %q", options.Mode)
	}
	if options.USBShare != nil {
		if options.USBShare.Port <= 0 || options.USBShare.Port > 65535 {
			return fmt.Errorf("invalid usb share port %d", options.USBShare.Port)
		}
		if !usbshare.ValidUUID(options.USBShare.UUID) {
			return fmt.Errorf("invalid usb share uuid %q", options.USBShare.UUID)
		}
	}
	return nil
}

// writeRenderHeader 输出 secret 与 mode/tun 段。secret 是顶层键，位置对 mihomo
// 无意义，放在 external-controller 旁就得拆 const 模板，不划算。
//
// device 固定为 FreeV6TUN：供 ICS 热点共享（internal/network/ics）按名识别
// FreeV6 的虚拟网卡，不依赖 mihomo 默认名。TUN 用 system 栈：内核不再带
// with_gvisor，mixed/gvisor 起不来；system 由 sing-tun 自己的 gtcpip 实现，
// TCP 路径与原来的 mixed 完全一致。
//
// mtu 固定为 1500：mihomo 默认 9000，但共享移动热点时手机流量要经 Windows
// ICS NAT 在热点网卡（1500）和 TUN 之间转发；TUN 用 9000 会让两条链路 MTU
// 不一致，出现分片/PMTU 黑洞，手机下载被压到 1MB/s 以下（WSL2 镜像网络同源
// 问题，FlClash #1583）。1500 与 Wi-Fi/以太网对齐，避免热点场景的跨链路
// 巨型帧。
func writeRenderHeader(b *strings.Builder, options RenderOptions) {
	if options.ControllerSecret != "" {
		fmt.Fprintf(b, "secret: %q\n\n", options.ControllerSecret)
	}
	fmt.Fprintf(b, "mode: %s\n\ntun:\n  enable: true\n  device: FreeV6TUN\n  mtu: 1500\n  stack: system\n  auto-route: true\n  auto-detect-interface: true\n  strict-route: true\n  dns-hijack:\n    - any:53\n    - tcp://any:53\n\nproxies:\n", options.Mode)
}

// writeRenderProxies 输出 proxies 段并返回全部出口名。校园模式只渲染云端节点
// ——两种模式改的是同一个出口，叠加只会让"到底走的哪条"不可解释。
func writeRenderProxies(b *strings.Builder, w warp.Device, options RenderOptions, cloud bool) []string {
	var names []string
	if cloud {
		for _, node := range options.CloudNodes {
			names = append(names, node.Name)
			writeChainProxyBlock(b, node.YAML)
		}
		return names
	}
	for _, endpoint := range endpoints {
		name := endpointName(endpoint.Server, endpoint.Port)
		names = append(names, name)
		fmt.Fprintf(b, "  - name: %s\n    type: masque\n    server: \"%s\"\n    port: %d\n    private-key: %s\n    public-key: %s\n    ip: %s\n    ipv6: %s\n    mtu: 1280\n    udp: true\n    remote-dns-resolve: true\n    dns: [1.1.1.1, 2606:4700:4700::1111]\n", name, endpoint.Server, endpoint.Port, w.PrivateKey, w.PeerPublicKey, w.IPv4, w.IPv6)
	}
	// 链式代理：自带 dialer-proxy 的重发射块追加进同一 proxies 列表
	// （缩进对齐既有 2 空格项，混缩进是 YAML 解析错误）
	for _, chain := range options.ChainProxies {
		writeChainProxyBlock(b, chain.YAML)
	}
	return names
}

// writeRenderGroups 输出 proxy-groups 段。手动/自动/故障转移三组都指向同一批
// 出口名；链式启用时额外追加链式分组。
func writeRenderGroups(b *strings.Builder, options RenderOptions, names []string) {
	b.WriteString("\nproxy-groups:\n")
	b.WriteString("  - name: 🚀 节点选择\n    type: select\n    proxies:\n      - ♻️ 自动选择\n      - 🔄 故障转移\n      - ☑️ 手动切换\n\n")
	b.WriteString("  - name: GLOBAL\n    type: select\n    proxies:\n      - ♻️ 自动选择\n      - 🔄 故障转移\n      - ☑️ 手动切换\n\n")
	writeProxyGroup(b, "☑️ 手动切换", "select", "", names)
	writeProxyGroup(b, "♻️ 自动选择", "url-test", "    url: http://www.gstatic.com/generate_204\n    interval: 600\n    tolerance: 50\n    lazy: false\n", names)
	writeProxyGroup(b, "🔄 故障转移", "fallback", "    url: http://www.gstatic.com/generate_204\n    interval: 600\n", names)
	if len(options.ChainProxies) > 0 {
		writeChainGroup(b, options.ChainProxies)
	}
	b.WriteString("  - name: 🛑 全球拦截\n    type: select\n    proxies:\n      - REJECT\n\n")
	b.WriteString("  - name: 🐟 漏网之鱼\n    type: select\n    proxies:\n      - 🚀 节点选择\n      - ♻️ 自动选择\n\n")
}

// writeRenderRules 输出 rule-providers 与 rules 段。
//
// 链式模式 = 全流量经自有代理：国内规则集原来只通向接入点（WARP 出口），
// 与 MATCH→链式 形成"国内走 WARP、其他走自有代理"的出口分裂，且规则集后台
// 拉取还会绕链外联。链式启用时整体不渲染 providers 与 RULE-SET 规则，
// 非豁免流量统一 MATCH→🔗。
func writeRenderRules(b *strings.Builder, options RenderOptions, cloud bool, campusTargets, blacklist []string) {
	if len(options.ChainProxies) == 0 {
		b.WriteString("rule-providers:\n")
		for _, ruleSet := range ruleSets {
			fmt.Fprintf(b, "  %s:\n    type: http\n    behavior: classical\n    format: text\n    interval: 86400\n    url: %s\n    path: ./ruleset/%s.list\n", ruleSet.Name, ruleSet.URL, ruleSet.Name)
		}
	}
	b.WriteString("\nrules:\n")
	if !options.DevMode {
		// Blacklist wins: block external domains before any bypass/proxy rules
		for _, domain := range blacklist {
			fmt.Fprintf(b, "  - DOMAIN-SUFFIX,%s,REJECT\n", domain)
		}
	}
	for _, target := range campusTargets {
		if !strings.Contains(target, "/") {
			// Domain entry: bypass WARP for the domain and all of its subdomains
			fmt.Fprintf(b, "  - DOMAIN-SUFFIX,%s,DIRECT\n", target)
			continue
		}
		kind := "IP-CIDR"
		if strings.Contains(target, ":") {
			kind = "IP-CIDR6"
		}
		fmt.Fprintf(b, "  - %s,%s,DIRECT,no-resolve\n", kind, target)
	}
	if len(options.ChainProxies) == 0 {
		for _, ruleSet := range ruleSets {
			fmt.Fprintf(b, "  - RULE-SET,%s,%s\n", ruleSet.Name, ruleSet.Group)
		}
	}
	// 内网直连：以前是 GEOIP,LAN，为这一条规则要背一个 15.7MB 的 geoip.dat。
	// 私网就是这十几个段，写死更省事，也免得启动时还要准备地理数据。
	// 注意不要加入 198.18.0.0/15：那是本配置自己的 fake-ip 段。
	for _, cidr := range lanCIDRs {
		fmt.Fprintf(b, "  - IP-CIDR,%s,DIRECT,no-resolve\n", cidr)
	}
	for _, cidr := range lanCIDRs6 {
		fmt.Fprintf(b, "  - IP-CIDR6,%s,DIRECT,no-resolve\n", cidr)
	}
	// 链式启用时全部流量（白名单/黑名单除外）先过自有代理；未启用保持原状。
	matchTarget := "🚀 节点选择"
	if len(options.ChainProxies) > 0 {
		matchTarget = ChainGroup
	}
	fmt.Fprintf(b, "  - MATCH,%s\n", matchTarget)
	if len(options.ChainProxies) > 0 || cloud {
		// UDP 泄露兜底（能力自适应，依赖 mihomo match() 的 skip-continue 语义）：
		// 命中 MATCH 后，若所选节点不支持 UDP（如 VLESS+WS，备用配置下发的
		// CF Worker 节点正是这种），mihomo 会跳过该规则继续向后找，最终落到
		// DIRECT —— 这正是真实 IP 经 QUIC/WebRTC 泄露的路径。把本规则放在
		// MATCH 之后：
		//   · 节点支持 UDP → MATCH 直接返回，根本走不到这里 → UDP 照常转发
		//     （兼容 hysteria/tuic 等支持 UDP 的节点）；
		//   · 节点不支持 UDP → MATCH 被跳过 → 此处 REJECT 干净拒绝，浏览器
		//     QUIC 失败自动回落 TCP 走节点 —— 底线：绝不直连泄露。
		// 校园/备用配置同样需要这条：没有它，Chrome 对 CF 系站点的 HTTP/3
		// 请求会绕过节点直连，用户看到的就是"开了免流但出口还是本机 IP"。
		b.WriteString("  - NETWORK,UDP,REJECT\n")
	}
}

// ValidateCampusTarget accepts either an IP CIDR (10.0.0.0/8, 2001:db8::/48)
// or a bare domain (pku.edu.cn) whose subdomains are handled together with it.
func ValidateCampusTarget(value string) error {
	target := strings.TrimSpace(strings.ToLower(value))
	if target == "" {
		return fmt.Errorf("empty campus entry")
	}
	if strings.Contains(target, "/") {
		if _, _, err := net.ParseCIDR(target); err != nil {
			return fmt.Errorf("invalid campus CIDR %q: %w", target, err)
		}
		return nil
	}
	if !validDomain(target) {
		return fmt.Errorf("invalid campus domain %q", target)
	}
	return nil
}

func validDomain(domain string) bool {
	if len(domain) > 253 || !strings.Contains(domain, ".") ||
		strings.HasPrefix(domain, ".") || strings.HasSuffix(domain, ".") {
		return false
	}
	for _, label := range strings.Split(domain, ".") {
		if len(label) == 0 || len(label) > 63 {
			return false
		}
		for i := 0; i < len(label); i++ {
			char := label[i]
			if (char >= 'a' && char <= 'z') || (char >= '0' && char <= '9') {
				continue
			}
			if char == '-' && i > 0 && i < len(label)-1 {
				continue
			}
			return false
		}
	}
	return true
}

func normalizeCampusTargets(values []string) ([]string, error) {
	result := make([]string, 0, len(values))
	seen := make(map[string]bool, len(values))
	for _, value := range values {
		target := strings.TrimSpace(strings.ToLower(value))
		if target == "" {
			continue
		}
		if err := ValidateCampusTarget(target); err != nil {
			return nil, err
		}
		if seen[target] {
			continue
		}
		seen[target] = true
		result = append(result, target)
	}
	return result, nil
}

// ValidateDomain reports whether value is a bare domain such as pku.edu.cn.
// Blacklist entries are domain-only: each blocks the domain and its subdomains.
func ValidateDomain(value string) error {
	target := strings.TrimSpace(strings.ToLower(value))
	if target == "" {
		return fmt.Errorf("empty domain")
	}
	if !validDomain(target) {
		return fmt.Errorf("invalid domain %q", target)
	}
	return nil
}

func normalizeBlacklist(values []string) ([]string, error) {
	result := make([]string, 0, len(values))
	seen := make(map[string]bool, len(values))
	for _, value := range values {
		target := strings.TrimSpace(strings.ToLower(value))
		if target == "" {
			continue
		}
		if err := ValidateDomain(target); err != nil {
			return nil, err
		}
		if seen[target] {
			continue
		}
		seen[target] = true
		result = append(result, target)
	}
	return result, nil
}

func writeProxyGroup(b *strings.Builder, name, groupType, options string, names []string) {
	fmt.Fprintf(b, "  - name: %s\n    type: %s\n", name, groupType)
	b.WriteString(options)
	b.WriteString("    proxies:\n")
	for _, proxyName := range names {
		// Names come from user-controlled cloud nodes; quote them so a name
		// like "US: 洛杉矶", "123" or "- dash" can't break the YAML structure.
		quoted, _ := json.Marshal(proxyName)
		fmt.Fprintf(b, "      - %s\n", quoted)
	}
	b.WriteString("\n")
}

func endpointName(server string, port int) string {
	parts := strings.Split(server, ":")
	segment := parts[2]
	tail := parts[len(parts)-1]
	return fmt.Sprintf("%s-%s-%d", segment, tail, port)
}

// writeRenderUSBShare 输出 USB 共享的 VLESS 入站段。只监听 127.0.0.1：手机侧
// 靠 adb reverse 把手机本地同端口映射到本机这个端口，不对局域网/公网暴露；
// udp: true 让手机 UDP 流量也能封装进 VLESS/TCP 流过 USB。allow-insecure 是
// mihomo 对「无 TLS/无加密 VLESS 入站」的放行开关（内核默认拒绝启动这种
// 监听），链路本身是 USB 线内 adb 隧道，无需再加一层 TLS。
func writeRenderUSBShare(b *strings.Builder, options RenderOptions) {
	if options.USBShare == nil {
		return
	}
	// ValidUUID accepts a trimmed copy; interpolate the normalized value so
	// whitespace/newlines in a stored UUID can never break the YAML structure.
	uuid := strings.TrimSpace(options.USBShare.UUID)
	fmt.Fprintf(b, "\nlisteners:\n  - name: %s\n    type: vless\n    listen: 127.0.0.1\n    port: %d\n    udp: true\n    allow-insecure: true\n    users:\n      - username: %s\n        uuid: %s\n",
		usbshare.InboundName, options.USBShare.Port, usbshare.InboundUser, uuid)
}
