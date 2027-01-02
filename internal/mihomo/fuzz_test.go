package mihomo

import (
	"strings"
	"testing"
)

// FuzzValidateTargets feeds arbitrary strings into the campus-target and
// blacklist-domain validators (user-supplied settings / cloud profile data).
// It only asserts invariants that must always hold; no valid seed should turn
// into a panic or become invalid after normalization.
func FuzzValidateTargets(f *testing.F) {
	seeds := []string{
		"pku.edu.cn",
		"10.0.0.0/8",
		"2001:db8::/32",
		"::1/128",
		"",
		".",
		"a..b",
		"-bad.example",
		"example.com.",
		strings.Repeat("a", 300),
		"例子.测试",
	}
	for _, seed := range seeds {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, value string) {
		if err := ValidateCampusTarget(value); err == nil {
			trimmed := strings.TrimSpace(value)
			if err := ValidateCampusTarget(trimmed); err != nil {
				t.Fatalf("ValidateCampusTarget(%q) == nil but trimmed %q failed: %v", value, trimmed, err)
			}
		}
		if err := ValidateDomain(value); err == nil {
			if err := ValidateDomain(strings.ToLower(strings.TrimSpace(value))); err != nil {
				t.Fatalf("ValidateDomain(%q) == nil but normalized form failed: %v", value, err)
			}
		}
	})
}
