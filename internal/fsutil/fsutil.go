// Package fsutil 是三处共用的原子写实现（R4-3）：helper 的
// settings/state/config 写入、freev6-update-sign 的公钥/签名落盘、freev6
// CLI 的 warp.json 写入。
//
// 语义（与 helper 的原实现一致）：唯一临时文件 → 写入 → fsync → chmod →
// rename（Windows 上被杀软/备份软件短暂占用句柄时重试 3×20ms）。失败时
// 返回面向用户的中文错误，原始错误经 %w 保留。
package fsutil

import (
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// WriteFileAtomic 原子地把 data 写到 path。崩溃或并发读者永远不会观察到
// 半截文件。
func WriteFileAtomic(path string, data []byte, perm os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("写入 %s 失败（无法创建目录）: %w", filepath.Base(path), err)
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return fmt.Errorf("写入 %s 失败（无法创建临时文件，磁盘可能已满）: %w", filepath.Base(path), err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("写入 %s 失败（磁盘已满或被占用）: %w", filepath.Base(path), err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("写入 %s 失败（刷盘出错，磁盘可能已满）: %w", filepath.Base(path), err)
	}
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("写入 %s 失败（设置权限出错）: %w", filepath.Base(path), err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("写入 %s 失败（关闭临时文件出错）: %w", filepath.Base(path), err)
	}
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		if err := os.Rename(tmpName, path); err == nil {
			return nil
		} else {
			lastErr = err
			time.Sleep(20 * time.Millisecond)
		}
	}
	return fmt.Errorf("写入 %s 失败（文件被占用，可能是杀毒软件正在扫描）: %w", filepath.Base(path), lastErr)
}
