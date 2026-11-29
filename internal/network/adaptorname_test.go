package network

import "testing"

// 两种重名形态都要认，不相干的名字都要拒——这条判定同时决定"停止时要不要
// 等适配器消失"和"残留路由清不清得掉"，两边必须用同一套规则（R6-2）。
func TestMatchesAdapterName(t *testing.T) {
	cases := []struct {
		friendly string
		want     bool
	}{
		{"FreeV6TUN", true},
		{"FreeV6TUN 2", true},
		{"FreeV6TUN 12", true},
		{"FreeV6TUN (2)", true},
		{"FreeV6TUN (12)", true},
		// 不相干的适配器：宽前缀会把这些当成 TUN。
		{"FreeV6TUN-old", false},
		{"FreeV6TUN2", false},
		{"FreeV6TUNX 2", false},
		{"FreeV6TUN ", false},
		{"FreeV6TUN ()", false},
		{"FreeV6TUN (x)", false},
		{"FreeV6TUN 2 (3)", false},
		{"freev6tun", false}, // 大小写敏感：wintun 按配置原样命名
		{"", false},
	}
	for _, c := range cases {
		if got := matchesAdapterName(c.friendly, "FreeV6TUN"); got != c.want {
			t.Errorf("matchesAdapterName(%q) = %v, want %v", c.friendly, got, c.want)
		}
	}
}

// 空目标名不能匹配任何适配器（否则清理会去动随便一张网卡）。
func TestMatchesAdapterNameEmptyWant(t *testing.T) {
	for _, friendly := range []string{"", "FreeV6TUN", " 2"} {
		if matchesAdapterName(friendly, "") {
			t.Fatalf("empty want must not match %q", friendly)
		}
	}
}
