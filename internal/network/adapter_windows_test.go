//go:build windows

package network

import (
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

// TUN 就绪不能只看适配器存在：残留适配器 + 没有/不完整的路由必须在预算内
// 继续等；当前内核的直接默认路由 0.0.0.0/0 与旧栈的两半都算活跃，但只有
// 一半或读不到路由表都不算。
func TestTunRoutesReadyRequiresDefaultRoute(t *testing.T) {
	cases := []struct {
		name    string
		present map[string]bool
		known   bool
		want    bool
	}{
		{"current full default route", map[string]bool{"0.0.0.0/0": true, "::/0": true}, true, true},
		{"legacy two half routes", map[string]bool{"0.0.0.0/1": true, "128.0.0.0/1": true}, true, true},
		{"full default plus halves", map[string]bool{"0.0.0.0/0": true, "0.0.0.0/1": true, "128.0.0.0/1": true}, true, true},
		{"only low half", map[string]bool{"0.0.0.0/1": true}, true, false},
		{"only high half", map[string]bool{"128.0.0.0/1": true}, true, false},
		{"ipv6 only is not enough", map[string]bool{"::/0": true, "::/1": true, "8000::/1": true}, true, false},
		{"stale adapter without routes", map[string]bool{}, true, false},
		{"route table unreadable", map[string]bool{"0.0.0.0/0": true}, false, false},
		{"nil map", nil, true, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := tunRoutesReady(c.present, c.known); got != c.want {
				t.Fatalf("tunRoutesReady = %v, want %v", got, c.want)
			}
		})
	}
}

// ipPrefixString 直接按 sockaddr 的 union 布局读地址：IPv4 在 Data[0]，
// IPv6 从 Data[1] 起（Data[0] 是 flowinfo）。这里用四个真实存在的 TUN
// 半段前缀守住偏移，写错一位就会把 8000::/1 读成别的地址，残留路由永远
// 匹配不上。
func TestIPPrefixString(t *testing.T) {
	cases := []struct {
		name   string
		family uint16
		bytes  []byte
		length uint8
		want   string
	}{
		{"ipv4 default", windows.AF_INET, []byte{0, 0, 0, 0}, 0, "0.0.0.0/0"},
		{"ipv4 low half", windows.AF_INET, []byte{0, 0, 0, 0}, 1, "0.0.0.0/1"},
		{"ipv4 high half", windows.AF_INET, []byte{128, 0, 0, 0}, 1, "128.0.0.0/1"},
		{"ipv6 default", windows.AF_INET6, make([]byte, 16), 0, "::/0"},
		{"ipv6 low half", windows.AF_INET6, make([]byte, 16), 1, "::/1"},
		{"ipv6 high half", windows.AF_INET6, append([]byte{0x80}, make([]byte, 15)...), 1, "8000::/1"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			prefix := windows.IpAddressPrefix{PrefixLength: c.length}
			prefix.Prefix.Family = c.family
			base := unsafe.Pointer(&prefix.Prefix.Data[0])
			if c.family == windows.AF_INET6 {
				base = unsafe.Pointer(&prefix.Prefix.Data[1])
			}
			for i, b := range c.bytes {
				*(*byte)(unsafe.Add(base, i)) = b
			}
			if got := ipPrefixString(prefix); got != c.want {
				t.Fatalf("ipPrefixString = %q, want %q", got, c.want)
			}
		})
	}
}
