//go:build windows

package network

import (
	"context"
	"fmt"
	"net"
	"os/exec"
	"strconv"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// tunRoutePrefixes 是 TUN 抢占/残留的默认路由前缀：当前内核（v0.3 实测）
// 在 TUN 上装的是直接的 0.0.0.0/0 与 ::/0（metric 0）；旧版本/其它栈用
// 0.0.0.0/1 + 128.0.0.0/1、::/1 + 8000::/1 两个半段覆盖默认路由。清理
// 残留和就绪判定都要同时认两种形状，且只动 TUN 那张网卡 ifIndex 上的条目。
var tunRoutePrefixes = []string{
	"0.0.0.0/0", "0.0.0.0/1", "128.0.0.0/1",
	"::/0", "::/1", "8000::/1",
}

// adapterIndex 返回名字与 name 匹配的适配器 ifIndex。重名适配器（Windows 会
// 加 " 2" 或 " (2)" 后缀）也算——幽灵 FreeV6TUN 存在时新内核的适配器会被
// 改名。判定规则与 AdapterPresent 共用 matchesAdapterName：两边各写一套时，
// 一边认为"还在"、另一边找不到索引，残留路由就永远清不掉（R6-2）。
func adapterIndex(name string) (int, bool) {
	adapters, err := getAdaptersAddresses()
	if err != nil {
		return 0, false
	}
	for adapter := adapters; adapter != nil; adapter = adapter.Next {
		if matchesAdapterName(windows.UTF16PtrToString(adapter.FriendlyName), name) {
			return int(adapter.IfIndex), true
		}
	}
	return 0, false
}

// ClearTunRoutes 删掉残留 TUN 适配器上的 auto-route 路由，返回删掉的条数。
//
// 内核被强杀在"关 TUN 的中途"时会留下这种适配器：会话没了、半段默认路由
// 还在，所有出站流量被吸进一个没人接收的 TUN——现象是"本机有 IPv6 地址却
// 什么都连不上"，而且不会自愈。只有把这几条路由删掉，物理网卡的默认路由
// 才会重新生效。命令失败只影响计数，不返回错误：残留清理不该成为新的失败面。
//
// 适配器还在不代表路由还在：wintun 的适配器可能跨进程保留，干净的停止之后
// 它仍可能出现在设备列表里。先读一次路由表，只有确实存在这些路由才 spawn
// netsh，否则每次启动都要等必然失败的 netsh。
func ClearTunRoutes(ctx context.Context, name string) int {
	index, ok := adapterIndex(name)
	if !ok {
		return 0
	}
	targets := tunRoutePrefixes
	if present, known := tunRoutesOnAdapter(index); known {
		if len(present) == 0 {
			return 0
		}
		targets = nil
		for _, prefix := range tunRoutePrefixes {
			if present[prefix] {
				targets = append(targets, prefix)
			}
		}
	}
	removed := 0
	for _, prefix := range targets {
		family := "ipv4"
		if strings.Contains(prefix, ":") {
			family = "ipv6"
		}
		args := []string{
			"interface", family, "delete", "route",
			"prefix=" + prefix,
			"interface=" + strconv.Itoa(index),
			"store=active",
		}
		output, err := exec.CommandContext(ctx, "netsh", args...).CombinedOutput()
		if err == nil {
			removed++
			continue
		}
		detail := strings.TrimSpace(string(output))
		if detail == "" {
			detail = err.Error()
		}
		// A non-zero exit (typically access-denied when not elevated) must not
		// stay silent: it leaves the user with an address but no egress.
		fmt.Fprintf(RouteCleanupLog, "clear tun route %s failed: %s\n", prefix, detail)
	}
	return removed
}

// tunRoutesOnAdapter 返回该 ifIndex 上实际存在的 TUN 半段路由。known=false
// 表示路由表读不到，调用方退回逐条尝试（宁可多 spawn 几次，也不要漏清）。
func tunRoutesOnAdapter(index int) (present map[string]bool, known bool) {
	var table *windows.MibIpForwardTable2
	if err := windows.GetIpForwardTable2(windows.AF_UNSPEC, &table); err != nil || table == nil {
		return nil, false
	}
	defer windows.FreeMibTable(unsafe.Pointer(table))
	present = make(map[string]bool, len(tunRoutePrefixes))
	for _, row := range table.Rows() {
		if int(row.InterfaceIndex) != index {
			continue
		}
		prefix := ipPrefixString(row.DestinationPrefix)
		for _, want := range tunRoutePrefixes {
			if prefix == want {
				present[want] = true
			}
		}
	}
	return present, true
}

// ipPrefixString 把 MIB_IPFORWARD_ROW2 里的前缀格式化成 "addr/len"。
// RawSockaddrInet 是 union：IPv4 地址在 Data[0]（sockaddr_in 的 sin_addr），
// IPv6 地址在 Data[1] 起（Data[0] 是 sin6_flowinfo），按字节读即网络序。
func ipPrefixString(prefix windows.IpAddressPrefix) string {
	switch prefix.Prefix.Family {
	case windows.AF_INET:
		raw := (*[4]byte)(unsafe.Pointer(&prefix.Prefix.Data[0]))
		return fmt.Sprintf("%d.%d.%d.%d/%d", raw[0], raw[1], raw[2], raw[3], prefix.PrefixLength)
	case windows.AF_INET6:
		raw := (*[16]byte)(unsafe.Pointer(&prefix.Prefix.Data[1]))
		return net.IP(raw[:]).String() + "/" + strconv.Itoa(int(prefix.PrefixLength))
	default:
		return ""
	}
}

// tunRoutesReady 判定 TUN 是否已经装上覆盖默认路由的 IPv4 路由：当前内核
// 装的是整条 0.0.0.0/0（2026-12-26 活体实测），旧栈/兼容形状是 0.0.0.0/1 +
// 128.0.0.0/1 两半；两种都算就绪，只有一半不算。读不到路由表（known=false）
// 时不算就绪：调用方在启动预算内重试，宁可延迟确认也不把残留下注当成活跃隧道。
func tunRoutesReady(present map[string]bool, known bool) bool {
	if !known {
		return false
	}
	return present["0.0.0.0/0"] || (present["0.0.0.0/1"] && present["128.0.0.0/1"])
}

// TunActive 报告命名的 TUN 适配器处于 Up 且本内核的 auto-route 路由已经挂在
// 它上面。单看适配器存在不够：Wintun 适配器可能来自上次崩溃/强杀残留的幽灵
// 对象，此时新内核若 Wintun bind 失败（如端口被系统保留），只查适配器会把
// 「旧适配器还在」误判成启动就绪。
func TunActive(name string) bool {
	adapters, err := getAdaptersAddresses()
	if err != nil {
		return false
	}
	for adapter := adapters; adapter != nil; adapter = adapter.Next {
		if adapter.OperStatus != windows.IfOperStatusUp {
			continue
		}
		if !matchesAdapterName(windows.UTF16PtrToString(adapter.FriendlyName), name) {
			continue
		}
		if present, known := tunRoutesOnAdapter(int(adapter.IfIndex)); tunRoutesReady(present, known) {
			return true
		}
	}
	return false
}

// AdapterPresent 报告我们那张（或它的重名副本）网络适配器是否还在系统里。
// 内核被强杀过一次之后 Windows 可能留下 "FreeV6TUN 2" 这样的同名副本，两者
// 都要算"还在"；判定用 matchesAdapterName，与 adapterIndex 同一套规则。
func AdapterPresent(name string) bool {
	adapters, err := getAdaptersAddresses()
	if err != nil {
		// 枚举失败无法判定：当作已经消失，别让停止流程卡在一个查不动的状态上。
		return false
	}
	for adapter := adapters; adapter != nil; adapter = adapter.Next {
		if matchesAdapterName(windows.UTF16PtrToString(adapter.FriendlyName), name) {
			return true
		}
	}
	return false
}

// WaitAdapterGone 等待适配器真的从系统里消失，最多等到 ctx 结束。
//
// 关掉 TUN 之后必须确认这一点再返回：默认路由要等适配器没了才回到物理网卡，
// 提前返回就让紧接着的启动/检测又踩进那个"有地址但出不去"的黑洞。
// 纯 syscall 轮询，不起子进程。
func WaitAdapterGone(ctx context.Context, name string, poll time.Duration) bool {
	if poll <= 0 {
		poll = 10 * time.Millisecond
	}
	for {
		if !AdapterPresent(name) {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(poll):
		}
	}
}
