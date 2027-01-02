//go:build !windows

package usbshare

import (
	"fmt"
	"os"
)

// stageVerifiedADB rejects non-regular / non-executable files on platforms
// without Authenticode and executes the resolved path directly. Windows
// stages a verified copy in a protected directory (adbverify_windows.go).
func stageVerifiedADB(path string) (string, func(), error) {
	info, err := os.Stat(path)
	if err != nil {
		return "", nil, err
	}
	if !info.Mode().IsRegular() {
		return "", nil, fmt.Errorf("adb 路径不是可执行文件: %s", path)
	}
	if info.Mode().Perm()&0o111 == 0 {
		return "", nil, fmt.Errorf("adb 文件不可执行: %s", path)
	}
	return path, func() {}, nil
}
