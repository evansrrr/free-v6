package mihomo

import (
	"path/filepath"

	"golang.org/x/sys/windows"
)

// init 把磁盘剩余空间查询接进 coreupdate 的预检钩子（nil = 不预检）。
// 仅 Windows 提供：go-race 的 ubuntu job 走 nil 分支跳过预检，行为不变。
func init() {
	diskFreeBytes = diskFreeBytesWindows
}

// diskFreeBytesWindows 返回 path 所在卷的剩余字节数。
func diskFreeBytesWindows(path string) (uint64, error) {
	abs, err := absPath(path)
	if err != nil {
		return 0, err
	}
	utf16Ptr, err := windows.UTF16PtrFromString(abs)
	if err != nil {
		return 0, err
	}
	var free, total, totalFree uint64
	if err := windows.GetDiskFreeSpaceEx(utf16Ptr, &free, &total, &totalFree); err != nil {
		return 0, err
	}
	return free, nil
}

// absPath 把任意路径规范化为绝对路径，供 GetDiskFreeSpaceEx 使用。
// 目录不存在时 fallback 到其父目录语义由调用方保证（CoresDir 在预检前
// 尚未创建是常态），所以这里只做最简单的进程相对路径展开。
func absPath(path string) (string, error) {
	if filepath.IsAbs(path) {
		return path, nil
	}
	return filepath.Abs(path)
}
