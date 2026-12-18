//go:build !windows

package usbshare

import (
	"fmt"
	"os"
)

// verifyADBExecutable rejects non-regular / non-executable files on platforms
// without Authenticode. Windows additionally pins the Authenticode signer to
// Google LLC in adbverify_windows.go.
func verifyADBExecutable(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("adb 路径不是可执行文件: %s", path)
	}
	if info.Mode().Perm()&0o111 == 0 {
		return fmt.Errorf("adb 文件不可执行: %s", path)
	}
	return nil
}
