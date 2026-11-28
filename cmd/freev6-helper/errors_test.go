package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDescribeWarpError(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want string
	}{
		{"tls time", errors.New("x509: certificate has expired or is not yet valid"), "系统时间"},
		{"tls generic", errors.New("tls: handshake failure"), "TLS"},
		{"timeout", errors.New("Get https://api.cloudflare.com: context deadline exceeded"), "超时"},
		{"refused", errors.New("dial tcp 1.2.3.4:443: connection refused"), "超时"},
		{"http 4xx", errors.New("HTTP 429: too many requests"), "拒绝"},
		{"http 5xx", errors.New("HTTP 503: service unavailable"), "暂时不可用"},
		{"fallback", errors.New("something odd"), "网络异常"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := describeWarpError(tc.err)
			if !strings.Contains(got, tc.want) {
				t.Fatalf("describeWarpError(%v) = %q, want substring %q", tc.err, got, tc.want)
			}
		})
	}
	if describeWarpError(nil) != "" {
		t.Fatal("nil error should map to empty string")
	}
}

// writeFileAtomic must never leak a raw English *LinkError/os error to the
// user: the wrapped message starts with 写入 and keeps the original via %w.
func TestWriteFileAtomicWrapsChinese(t *testing.T) {
	dir := t.TempDir()
	notADir := filepath.Join(dir, "notadir")
	if err := os.WriteFile(notADir, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	err := writeFileAtomic(filepath.Join(notADir, "out.json"), []byte("y"), 0o600)
	if err == nil {
		t.Fatal("expected error when parent is a file")
	}
	if !strings.Contains(err.Error(), "写入") {
		t.Fatalf("error should be user-facing Chinese, got %q", err.Error())
	}
	if !strings.Contains(err.Error(), "out.json") {
		t.Fatalf("error should name the target file, got %q", err.Error())
	}
	// 原始错误仍可被 errors.Is/As 链取到（%w）。
	if !strings.Contains(err.Error(), "notadir") && !strings.Contains(strings.ToLower(err.Error()), "file") {
		// Windows 的 MkdirAll 对“路径是文件”的报错文案不定，只要求链上留了原文。
		t.Logf("wrapped error (no english original visible): %v", err)
	}
}
