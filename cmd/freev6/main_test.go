package main

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// captureStdout 跑 fn 并把它写到 os.Stdout 的内容抓回来。CLI 的契约就是
// "打印什么"，不抓输出等于没测。
func captureStdout(t *testing.T, fn func() error) (string, error) {
	t.Helper()
	original := os.Stdout
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = writer
	runErr := fn()
	_ = writer.Close()
	os.Stdout = original
	data, readErr := io.ReadAll(reader)
	_ = reader.Close()
	if readErr != nil {
		t.Fatal(readErr)
	}
	return string(data), runErr
}

func TestRunWithoutArgumentsPrintsUsage(t *testing.T) {
	out, err := captureStdout(t, func() error { return run(nil) })
	if err != nil {
		t.Fatalf("usage must not fail: %v", err)
	}
	for _, command := range []string{"freev6 start", "freev6 stop", "freev6 status", "freev6 version"} {
		if !strings.Contains(out, command) {
			t.Fatalf("usage is missing %q:\n%s", command, out)
		}
	}
}

func TestRunVersion(t *testing.T) {
	out, err := captureStdout(t, func() error { return run([]string{"version"}) })
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out, "freev6 ") {
		t.Fatalf("version output = %q", out)
	}
}

func TestRunUnknownCommandIsChinese(t *testing.T) {
	_, err := captureStdout(t, func() error { return run([]string{"bogus"}) })
	if err == nil {
		t.Fatal("an unknown command must fail")
	}
	if !strings.Contains(err.Error(), "未知命令") || !strings.Contains(err.Error(), "help") {
		t.Fatalf("error should be actionable Chinese, got %q", err)
	}
}

func TestStatusOnACleanRoot(t *testing.T) {
	root := t.TempDir()
	out, err := captureStdout(t, func() error {
		return statusMihomo([]string{"-root", root})
	})
	if err != nil {
		t.Fatalf("status on a clean root must not fail: %v", err)
	}
	if strings.TrimSpace(out) != "mihomo stopped" {
		t.Fatalf("status output = %q", out)
	}
}

func TestStatusWithAStalePidFile(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "state"), 0o700); err != nil {
		t.Fatal(err)
	}
	// 一个几乎不可能存在的 PID：status 必须判"没在跑"，而不是报错。
	if err := os.WriteFile(filepath.Join(root, "state", "mihomo.pid"), []byte("999999\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := captureStdout(t, func() error {
		return statusMihomo([]string{"-root", root})
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(out) != "mihomo stopped" {
		t.Fatalf("stale pid must not look running, got %q", out)
	}
}

// 空目录上 stop 必须是 no-op 成功：它是"无 GUI 时唯一能停会话"的入口，
// 没有会话时报错会让脚本误判。
func TestStopOnACleanRoot(t *testing.T) {
	root := t.TempDir()
	out, err := captureStdout(t, func() error {
		return stopMihomo([]string{"-root", root})
	})
	if err != nil {
		t.Fatalf("stop on a clean root must not fail: %v", err)
	}
	if strings.TrimSpace(out) != "mihomo stopped" {
		t.Fatalf("stop output = %q", out)
	}
}

func TestSplitCommaList(t *testing.T) {
	cases := []struct {
		input string
		want  []string
	}{
		{"", nil},
		{"  ", nil},
		{"a", []string{"a"}},
		{" a , b ,,c ", []string{"a", "b", "c"}},
		{",,", nil},
	}
	for _, c := range cases {
		got := splitCommaList(c.input)
		if len(got) != len(c.want) {
			t.Fatalf("splitCommaList(%q) = %v, want %v", c.input, got, c.want)
		}
		for i := range got {
			if got[i] != c.want[i] {
				t.Fatalf("splitCommaList(%q) = %v, want %v", c.input, got, c.want)
			}
		}
	}
}

func TestResolveRootPath(t *testing.T) {
	root := filepath.Join("D:", "app", "FreeV6")
	if got := resolveRootPath(root, "state/warp.json"); got != filepath.Join(root, "state", "warp.json") {
		t.Fatalf("relative path = %q", got)
	}
	absolute := filepath.Join(os.TempDir(), "x.json")
	if got := resolveRootPath(root, absolute); got != absolute {
		t.Fatalf("absolute path must win, got %q", got)
	}
	if got := resolveRootPath("", "state/warp.json"); got != filepath.Join(".", "state", "warp.json") {
		t.Fatalf("empty root must resolve under ., got %q", got)
	}
}

func TestWriteJSONRejectsEmptyPath(t *testing.T) {
	err := writeJSON("", map[string]string{"a": "b"})
	if err == nil || !strings.Contains(err.Error(), "state 路径为空") {
		t.Fatalf("empty path must be rejected in Chinese, got %v", err)
	}
}

func TestWriteJSONWritesAtomically(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state", "warp.json")
	if err := writeJSON(path, map[string]string{"device": "abc"}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "\"device\": \"abc\"") {
		t.Fatalf("content = %q", data)
	}
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".tmp-") {
			t.Fatalf("leftover temp file: %s", entry.Name())
		}
	}
}

func TestReadDeviceRejectsGarbage(t *testing.T) {
	path := filepath.Join(t.TempDir(), "warp.json")
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readDevice(path); err == nil || !strings.Contains(err.Error(), "read WARP state") {
		t.Fatalf("garbage state must be reported, got %v", err)
	}
}
