package network

import "strings"

// matchesAdapterName 判断 Windows 适配器显示名是否就是我们那个（或它的重名
// 变体）。
//
// Windows 给重名连接加 " 2"（"FreeV6TUN 2"），某些设备类加 " (2)"。残留的
// TUN 适配器一旦被重命名，宽前缀匹配会误伤 "FreeV6TUN-old" 这类不相干的网卡，
// 精确匹配又完全找不到它——两种都会让残留路由清理失效。这里只接受"数字后缀"
// 这一种变体，既覆盖重名，又不会碰到别的适配器。
//
// 单独放在无 build tag 的文件里：Windows 专属实现调用它，表驱动单测在
// Linux 的 go-race job 里也能跑。
func matchesAdapterName(friendly, want string) bool {
	if want == "" {
		return false
	}
	if friendly == want {
		return true
	}
	if !strings.HasPrefix(friendly, want) {
		return false
	}
	suffix := friendly[len(want):]
	if strings.HasPrefix(suffix, " (") && strings.HasSuffix(suffix, ")") {
		return allDigits(suffix[2 : len(suffix)-1])
	}
	if strings.HasPrefix(suffix, " ") {
		return allDigits(suffix[1:])
	}
	return false
}

func allDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}
