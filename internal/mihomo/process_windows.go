//go:build windows

package mihomo

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"golang.org/x/sys/windows"
)

// stillActive 是 Windows 的 STILL_ACTIVE 退出码：GetExitCodeProcess 对它
// 返回 259 表示进程仍在运行。
const stillActive = 259

// processRunning 用 OpenProcess + GetExitCodeProcess 判断进程是否存活。
// 不 spawn tasklist 子进程 —— 旧实现每次调用都要起一个进程（~50-100ms），
// 在停止免流路径上（IsRunning 校验）拖慢响应。纯句柄查询微秒级返回。
func processRunning(pid int) bool {
	if pid <= 0 {
		return false
	}
	handle, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		// 进程不存在，或无权限打开句柄（fail-closed 视为未运行）。
		return false
	}
	defer windows.CloseHandle(handle)
	var exitCode uint32
	if err := windows.GetExitCodeProcess(handle, &exitCode); err != nil {
		return false
	}
	return exitCode == stillActive
}

// processIsOurs reports whether the pid actually belongs to a FreeV6-managed
// core (f6-core or legacy mihomo). Windows recycles pids quickly, so a bare
// liveness check is not enough to decide "already running" or to kill a
// process: after a hard crash the pid file may point at an unrelated program.
//
// R3-10：不再用子串匹配（用户自装的 mihomo.exe 也会命中"mihomo"），改为
// 与本机受管内核路径集合做全路径精确比对（大小写不敏感）。pidPath 反推
// 安装根目录，集合 = cores/ 下全部受管 exe + 遗留内核候选。
func processIsOurs(pidPath string, pid int) bool {
	if pid <= 0 {
		return false
	}
	path, err := processImagePath(uint32(pid))
	if err != nil || path == "" {
		return false
	}
	name := strings.ToLower(path)
	for _, managed := range managedCorePaths(pidPath) {
		if name == strings.ToLower(managed) {
			return true
		}
	}
	return false
}

// managedCorePaths 枚举 pidPath 所属安装下所有受管内核可执行文件的路径。
// pidPath 形如 <root>\state\mihomo.pid；根目录取 state 的上级。
func managedCorePaths(pidPath string) []string {
	stateDir := filepath.Dir(pidPath)
	root := filepath.Dir(stateDir)
	var paths []string
	coresDir := filepath.Join(root, "runtime", "cores")
	if entries, err := os.ReadDir(coresDir); err == nil {
		for _, entry := range entries {
			if entry.IsDir() || !strings.HasSuffix(strings.ToLower(entry.Name()), ".exe") {
				continue
			}
			if strings.HasPrefix(entry.Name(), ".incoming-") {
				continue
			}
			paths = append(paths, filepath.Join(coresDir, entry.Name()))
		}
	}
	// 遗留内核的固定候选位置（与 CoreStore.legacyCoreCandidates 同口径）。
	names := []string{
		"mihomo-" + runtime.GOOS + "-" + runtime.GOARCH + "-v3.exe",
		"mihomo-" + runtime.GOOS + "-" + runtime.GOARCH + ".exe",
		"mihomo.exe",
	}
	for _, dir := range []string{"runtime", "state"} {
		for _, name := range names {
			paths = append(paths, filepath.Join(root, dir, name))
		}
	}
	return paths
}

// processImagePath returns the full executable path of pid from the kernel,
// independent of localized tool output. An empty result means the process is
// gone or unreadable — callers treat that as "not ours".
func processImagePath(pid uint32) (string, error) {
	handle, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return "", err
	}
	defer windows.CloseHandle(handle)
	buffer := make([]uint16, windows.MAX_LONG_PATH)
	size := uint32(len(buffer))
	if err := windows.QueryFullProcessImageName(handle, 0, &buffer[0], &size); err != nil {
		return "", err
	}
	return windows.UTF16ToString(buffer[:size]), nil
}

// processStartTime returns the process creation time (Unix epoch ns). It is
// the stable identity that survives pid reuse: after a crash, Windows can hand
// the same pid to a different core process, and the start time is what tells
// them apart.
func processStartTime(pid int) (int64, error) {
	handle, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return 0, err
	}
	defer windows.CloseHandle(handle)
	var creation, exit, kernel, user windows.Filetime
	if err := windows.GetProcessTimes(handle, &creation, &exit, &kernel, &user); err != nil {
		return 0, err
	}
	return creation.Nanoseconds(), nil
}
