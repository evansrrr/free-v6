package main

import (
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// listenOrTakeOver binds the helper API port, reclaiming it from an orphaned
// previous helper: killing the desktop via Task Manager leaves its helper
// child alive (Windows doesn't cascade-kill processes), and that orphan keeps
// holding 127.0.0.1:13335 — every relaunch then died on the bind error.
// A holder whose desktop parent is still alive means another running
// instance: leave it alone and surface the original error (the caller exits,
// exactly like the pre-takeover behavior).
func listenOrTakeOver(addr string) (net.Listener, error) {
	listener, err := net.Listen("tcp", addr)
	if err == nil {
		return listener, nil
	}
	if runtime.GOOS != "windows" {
		return nil, err
	}
	owner := listeningPID(netstatOutput(), addr)
	if owner == 0 || owner == os.Getpid() || !isHelperPID(owner) || !isOrphaned(owner) {
		return nil, err
	}
	// The holder is an orphaned helper — kill it and poll for the port.
	_ = killProcess(owner)
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		time.Sleep(150 * time.Millisecond)
		if listener, retryErr := net.Listen("tcp", addr); retryErr == nil {
			return listener, nil
		}
	}
	return nil, err
}

// helperPortFileName is the per-launch port handshake between helper and shell:
// the shell removes any stale file before spawning, the helper writes the port
// it actually bound (which differs from the reserved one after a fallback), and
// get_helper_port / shutdown read it.
const helperPortFileName = "helper.port"

// listenWithFallback binds the reserved API address. When that fails for a
// reason other than an orphaned helper — e.g. the OS added the reserved port to
// an excluded range after the shell picked it, or another process grabbed it in
// the TOCTOU window — ask the OS for a fresh loopback port instead of exiting
// the whole app. The caller publishes the chosen port to state/helper.port so
// the shell and web UI can reconnect. fallback is true only when the requested
// address could not be bound and the listener came from port 0.
func listenWithFallback(addr string) (listener net.Listener, fallback bool, err error) {
	listener, err = listenOrTakeOver(addr)
	if err == nil {
		return listener, false, nil
	}
	fallbackListener, fallbackErr := net.Listen("tcp", "127.0.0.1:0")
	if fallbackErr != nil {
		return nil, false, fmt.Errorf("%w; fallback bind failed: %v", err, fallbackErr)
	}
	return fallbackListener, true, nil
}

// writeHelperPort publishes the actual listener port under state/helper.port.
// Deliberately a plain small write, not fsutil.WriteFileAtomic: the fsync in
// the atomic helper costs several ms on Windows and sits in front of Serve
// (boot-measure p50 27ms → 46ms in an A/B run), while a torn read here only
// means the shell falls back to the reserved port it already knows. A failure
// is logged by the caller but never fatal.
func writeHelperPort(stateDir string, listener net.Listener) error {
	tcpAddr, ok := listener.Addr().(*net.TCPAddr)
	if !ok || tcpAddr.Port <= 0 || tcpAddr.Port > 65535 {
		return fmt.Errorf("unexpected listener address %q", listener.Addr())
	}
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(stateDir, helperPortFileName),
		[]byte(strconv.Itoa(tcpAddr.Port)+"\n"), 0o600)
}

func netstatOutput() string {
	out, err := exec.Command("netstat", "-ano").Output()
	if err != nil {
		return ""
	}
	return string(out)
}

// listeningPID finds the PID listening on addr (e.g. "127.0.0.1:13335") in
// `netstat -ano` output. The column layout (proto, local, foreign, state,
// pid) is stable across locales; only TCP LISTENING rows count, so the
// server-side of an accepted connection on the same port is never picked.
func listeningPID(output, addr string) int {
	for _, line := range strings.Split(output, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 5 || !strings.EqualFold(fields[0], "TCP") || fields[1] != addr {
			continue
		}
		if !strings.EqualFold(fields[3], "LISTENING") {
			continue
		}
		if pid, err := strconv.Atoi(fields[4]); err == nil && pid > 0 {
			return pid
		}
	}
	return 0
}

// isHelperPID / isOrphaned / killProcess are platform hooks implemented in
// port_windows.go (Win32) and port_other.go (stubs). They used to live here as
// `powershell Get-CimInstance` + `tasklist` calls, which failed closed — any
// policy, trimmed Windows image or security product that blocks those two
// binaries turned the takeover off, and the stale helper kept :13335 while the
// UI 401'd against it with a token from the previous launch.
