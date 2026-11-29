package fsutil

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestWriteFileAtomicCreatesParentsAndLeavesNoTemp(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "a", "b", "state.json")
	if err := WriteFileAtomic(path, []byte("hello"), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read back: %v", err)
	}
	if string(got) != "hello" {
		t.Fatalf("content = %q", got)
	}
	assertNoTempFiles(t, filepath.Dir(path))
}

func TestWriteFileAtomicOverwrites(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "settings.json")
	if err := WriteFileAtomic(path, []byte("first"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := WriteFileAtomic(path, []byte("second"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "second" {
		t.Fatalf("content = %q, want the second write", got)
	}
	assertNoTempFiles(t, dir)
}

// 目标目录建不出来时必须返回**中文**包装错误（AGENTS §6），原始错误经 %w 保留。
func TestWriteFileAtomicWrapsDirectoryFailureInChinese(t *testing.T) {
	dir := t.TempDir()
	blocker := filepath.Join(dir, "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := WriteFileAtomic(filepath.Join(blocker, "out.json"), []byte("y"), 0o600)
	if err == nil {
		t.Fatal("writing under a regular file must fail")
	}
	if !strings.HasPrefix(err.Error(), "写入 ") || !strings.Contains(err.Error(), "无法创建目录") {
		t.Fatalf("error must be the Chinese wrapper, got %q", err)
	}
}

// 读写并发：读者要么看到旧版本、要么看到新版本，绝不能看到半截。
//
// 节奏是刻意放慢的（读者 1ms 一次、写者失败重试）：Windows 上 MoveFileEx
// 需要目标没有打开中的句柄，而 Go 的 os.Open 不共享 DELETE，所以"读者正在
// 读"与"写者替换"天然会撞——生产里的读都是一次性的，这里的目的是守住
// "不出现半截文件"，不是证明并发写者永不互相打扰。
func TestWriteFileAtomicConcurrentReadersNeverTear(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "chain-proxy.yaml")
	payloads := []string{
		strings.Repeat("A", 4096) + "-tail-a",
		strings.Repeat("B", 4096) + "-tail-b",
		strings.Repeat("C", 4096) + "-tail-c",
	}
	valid := make(map[string]bool, len(payloads))
	for _, payload := range payloads {
		valid[payload] = true
	}
	if err := WriteFileAtomic(path, []byte(payloads[0]), 0o600); err != nil {
		t.Fatal(err)
	}

	stop := make(chan struct{})
	problems := make(chan error, 1)
	go func() {
		for {
			select {
			case <-stop:
				return
			case <-time.After(500 * time.Microsecond):
			}
			data, err := os.ReadFile(path)
			if err != nil {
				if os.IsNotExist(err) {
					continue
				}
				// 打开被拒绝是读者侧的瞬时错误（replace 正在进行），不是
				// "读到半截"——下一轮再看。
				continue
			}
			if !valid[string(data)] {
				problems <- fmt.Errorf("read a partial file of %d bytes", len(data))
				return
			}
		}
	}()

	for i := 0; i < 20; i++ {
		payload := []byte(payloads[i%len(payloads)])
		var err error
		for attempt := 0; attempt < 5; attempt++ {
			if err = WriteFileAtomic(path, payload, 0o600); err == nil {
				break
			}
			time.Sleep(2 * time.Millisecond)
		}
		if err != nil {
			t.Fatalf("write %d: %v", i, err)
		}
	}
	close(stop)
	select {
	case err := <-problems:
		t.Fatalf("reader saw a torn write: %v", err)
	default:
	}

	final, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !valid[string(final)] {
		t.Fatalf("final content is not one of the payloads (%d bytes)", len(final))
	}
	assertNoTempFiles(t, dir)
}

func assertNoTempFiles(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".tmp-") {
			t.Fatalf("temporary file left behind: %s", entry.Name())
		}
	}
}
