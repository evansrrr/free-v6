package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// startupArtifactAge 是残留安装临时文件的保留窗口：比它新的文件可能是
// 另一个正在进行的下载（并发 ApplyUpdate），不能碰。
const startupArtifactAge = time.Hour

// cleanupStartupArtifacts 清理中断的内核更新留下的垃圾（R3-8）：
//
//   - cores/ 里的 .incoming-*.exe（解压/自检中途被杀）
//   - cores/ 里的 *.tmp（原子写索引/拷贝的残骸；sweep 只在 GC 时清）
//   - %TEMP%/freev6-core-*（下载包临时文件，被杀在 rename 前）
//
// 只清 mtime 早于 startupArtifactAge 的文件；返回删除数（进 helper.log）。
// 38MB 一份的残骸每次中断都会留一个，直到下次成功更新才被动清掉。
func cleanupStartupArtifacts(root string) int {
	deadline := time.Now().Add(-startupArtifactAge)
	removed := 0
	// cores/ 目录：.incoming-* 与 *.tmp。
	coresDir := filepath.Join(root, "runtime", "cores")
	if entries, err := os.ReadDir(coresDir); err == nil {
		for _, entry := range entries {
			if entry.IsDir() {
				continue
			}
			name := entry.Name()
			lower := strings.ToLower(name)
			if !strings.HasPrefix(name, ".incoming-") && !strings.HasSuffix(lower, ".tmp") {
				continue
			}
			path := filepath.Join(coresDir, name)
			if info, err := entry.Info(); err != nil || info.ModTime().After(deadline) {
				continue
			}
			if err := os.Remove(path); err == nil {
				removed++
			}
		}
	}
	// %TEMP%/freev6-core-*：下载包临时文件。
	if entries, err := os.ReadDir(os.TempDir()); err == nil {
		for _, entry := range entries {
			if entry.IsDir() || !strings.HasPrefix(entry.Name(), "freev6-core-") {
				continue
			}
			path := filepath.Join(os.TempDir(), entry.Name())
			if info, err := entry.Info(); err != nil || info.ModTime().After(deadline) {
				continue
			}
			if err := os.Remove(path); err == nil {
				removed++
			}
		}
	}
	if removed > 0 {
		fmt.Fprintf(os.Stderr, "helper: startup cleanup removed %d stale download artifact(s)\n", removed)
	}
	return removed
}
