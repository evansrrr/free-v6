package main

import (
	"errors"
	"strings"
	"testing"

	"github.com/yourname/freev6/internal/mihomo"
)

// 设置里的校园网段/黑名单归一化：只做「转小写 + 去空格 + 逐项校验」，不丢空项
// （空项在这里要报错，而不是被悄悄忽略——去重去空是渲染阶段的事）。
func TestNormalizeValidatedEntries(t *testing.T) {
	t.Run("lowercases and trims", func(t *testing.T) {
		got, err := normalizeValidatedEntries(
			[]string{"  Pku.Edu.CN ", "TSINGHUA.EDU.CN"},
			mihomo.ValidateCampusTarget,
		)
		if err != nil {
			t.Fatal(err)
		}
		want := []string{"pku.edu.cn", "tsinghua.edu.cn"}
		if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
			t.Fatalf("got %v, want %v", got, want)
		}
	})

	t.Run("propagates the validation error", func(t *testing.T) {
		boom := errors.New("bad entry")
		_, err := normalizeValidatedEntries([]string{"x"}, func(string) error { return boom })
		if !errors.Is(err, boom) {
			t.Fatalf("err = %v, want the validator's error", err)
		}
	})

	t.Run("keeps empties for the validator to reject", func(t *testing.T) {
		_, err := normalizeValidatedEntries([]string{""}, mihomo.ValidateDomain)
		if err == nil || !strings.Contains(err.Error(), "empty") {
			t.Fatalf("an empty entry must reach the validator, got %v", err)
		}
	})

	t.Run("empty input stays empty", func(t *testing.T) {
		got, err := normalizeValidatedEntries(nil, mihomo.ValidateDomain)
		if err != nil || len(got) != 0 {
			t.Fatalf("got %v / %v, want empty / nil", got, err)
		}
	})
}
