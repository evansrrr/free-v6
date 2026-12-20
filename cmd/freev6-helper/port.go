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

// bindAPIListener binds the helper API port, reclaiming it from an orphaned
// previous helper: killing the desktop via Task Manager leaves its helper
// child alive (Windows doesn't cascade-kill processes), and that orphan keeps
// holding 127.0.0.1:13335 — every relaunch then died on the bind error.
//
// Three outcomes:
//   - bound: the returned listener is ours (took over an orphan if needed).
//   - fallbackAllowed: the reserved address is unusable because of a
//     recoverable local conflict — an excluded port range (WSAEACCES), a
//     non-helper squatter, or our own process in unit tests. The caller may
//     bind a fresh loopback port instead.
//   - hard error: another live FreeV6 helper (or a holder whose parent state
//     cannot be read) owns the port. That is a real second instance or an
//     unprovable orphan; falling back would bypass the single-instance
//     protection and start a second helper. Surface the original bind error
//     (the caller exits, exactly like the pre-takeover behavior).
//
// The port-ownership probe is a package variable so unit tests can drive the
// three outcomes without spawning real Windows processes. isHelperPID is the
// matching seam for holder classification: its lookup error must stay an error
// (not collapse to false), so bindAPIListener can fail closed instead of
// mistaking an unreadable live helper for a foreign squatter. It is a variable
// so tests can also simulate unreadable holders without spawning processes.
var isHelperPID = lookupHelperPID

var bindAPIListener = func(addr string) (listener net.Listener, fallbackAllowed bool, err error) {
	listener, err = net.Listen("tcp", addr)
	if err == nil {
		return listener, false, nil
	}
	if runtime.GOOS != "windows" {
		return nil, false, err
	}
	// The owner probe is fail-closed: when netstat itself cannot run we do not
	// know whether a live helper holds the port, and falling back would start
	// a second helper behind its back. Surface the original bind error instead.
	output, probeErr := netstatText()
	if probeErr != nil {
		return nil, false, err
	}
	owner, ownerFound := listeningOwnerPID(output, addr)
	self := os.Getpid()
	if !ownerFound {
		// netstat ran and nobody is LISTENING on the requested address: the
		// bind failure is a local refusal (excluded port range) or a race
		// where the holder already released the port. No helper is there to
		// shadow, so falling back to a fresh port is safe.
		return nil, true, err
	}
	// A matching row with an unreadable PID column cannot prove the holder is
	// harmless; fail closed instead of shadowing a possible live helper.
	if owner <= 0 {
		return nil, false, err
	}
	if owner == self {
		// Our own process in unit tests (e.g. a second Server on the same
		// address): nothing to take over, and a fresh port is safe.
		return nil, true, err
	}
	// The identity probe is fail-closed too: if the holder's image cannot be
	// read, we cannot prove it is a harmless foreign squatter. Treat it like
	// an unreadable live helper and never shadow it with a second helper.
	helper, lookupErr := isHelperPID(owner)
	if lookupErr != nil {
		return nil, false, err
	}
	orphaned := helper && isOrphaned(owner)
	if !recoverableBindConflict(owner, self, helper, orphaned) {
		// A live helper (another instance) or an unreadable parent: never
		// start a second helper behind its back.
		return nil, false, err
	}
	if !helper {
		// A foreign (non-helper) squatter: nothing to take over, and a fresh
		// port is safe.
		return nil, true, err
	}
	// The holder is an orphaned helper — kill it and poll for the port.
	_ = killProcess(owner)
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		time.Sleep(150 * time.Millisecond)
		if retryListener, retryErr := net.Listen("tcp", addr); retryErr == nil {
			return retryListener, false, nil
		}
	}
	// Still unavailable after a successful orphan kill: a fresh port is safe.
	return nil, true, err
}

// recoverableBindConflict reports whether a failed bind may fall back to an
// OS-assigned port. It is deliberately conservative: a live helper process
// (isHelper && !orphaned) means another running instance legitimately owns
// the port (or we cannot prove its desktop parent is gone), so the original
// bind error must surface; only a positively identified conflict — our own
// process, a foreign process, or a proven orphan we could not dislodge — may
// fall back to a fresh port without defeating single-instance protection.
// owner==0 is NOT recoverable: an unknown holder must fail closed.
func recoverableBindConflict(owner, self int, isHelper, orphaned bool) bool {
	if owner <= 0 {
		return false
	}
	if owner == self || !isHelper {
		return true
	}
	return orphaned
}

// helperPortFileName is the per-launch port handshake between helper and shell:
// the shell removes any stale file before spawning, the helper writes the port
// it actually bound (which differs from the reserved one after a fallback), and
// get_helper_port / shutdown read it.
const helperPortFileName = "helper.port"

// listenWithFallback binds the reserved API address. When that fails for a
// recoverable reason (see bindAPIListener) — e.g. the OS added the reserved
// port to an excluded range after the shell picked it, or another process
// grabbed it in the TOCTOU window — ask the OS for a fresh loopback port
// instead of exiting the whole app. The caller publishes the chosen port to
// state/helper.port so the shell and web UI can reconnect. fallback is true
// only when the requested address could not be bound and the listener came
// from port 0. A live-helper conflict is returned unchanged and never falls
// back.
func listenWithFallback(addr string) (listener net.Listener, fallback bool, err error) {
	listener, fallbackAllowed, err := bindAPIListener(addr)
	if err == nil {
		return listener, false, nil
	}
	if !fallbackAllowed {
		return nil, false, err
	}
	fallbackListener, fallbackErr := net.Listen("tcp", "127.0.0.1:0")
	if fallbackErr != nil {
		return nil, false, fmt.Errorf("%w; fallback bind failed: %v", err, fallbackErr)
	}
	return fallbackListener, true, nil
}

// helperPortTempPattern is the per-write temp file used to publish
// state/helper.port atomically (same directory, renamed over the target).
const helperPortTempPattern = helperPortFileName + ".tmp-*"

// writeHelperPort publishes the actual listener port under state/helper.port.
// The file is written to a sibling temp file and renamed into place: rename
// is atomic on NTFS, so a shell reading state/helper.port concurrently sees
// either the previous complete port or the new complete port — never a torn
// prefix like "5" from a plain os.WriteFile (which would route the UI to a
// real but wrong loopback port). Deliberately no fsync of file or directory:
// the fsync in fsutil.WriteFileAtomic cost several ms on Windows in front of
// Serve (boot-measure p50) and is not needed for visibility ordering in the
// same OS instance — only process-crash durability would want it, and a lost
// handshake after a crash just means the shell falls back to the reserved port.
func writeHelperPort(stateDir string, listener net.Listener) (err error) {
	tcpAddr, ok := listener.Addr().(*net.TCPAddr)
	if !ok || tcpAddr.Port <= 0 || tcpAddr.Port > 65535 {
		return fmt.Errorf("unexpected listener address %q", listener.Addr())
	}
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		return err
	}
	temp, err := os.CreateTemp(stateDir, helperPortTempPattern)
	if err != nil {
		return err
	}
	tempName := temp.Name()
	cleanup := func() { _ = os.Remove(tempName) }
	if err := temp.Chmod(0o600); err != nil {
		_ = temp.Close()
		cleanup()
		return err
	}
	if _, err := temp.WriteString(strconv.Itoa(tcpAddr.Port) + "\n"); err != nil {
		_ = temp.Close()
		cleanup()
		return err
	}
	if err := temp.Close(); err != nil {
		cleanup()
		return err
	}
	if err := os.Rename(tempName, filepath.Join(stateDir, helperPortFileName)); err != nil {
		cleanup()
		return err
	}
	return nil
}

// publishHelperPort writes state/helper.port for the listener Serve is about
// to use. When the reserved port was bound the handshake is only an
// optimization: a write failure is logged and the shell still knows the
// reserved port it assigned. After a fallback the handshake is the only way
// the shell can learn the OS-assigned port, so a failure is returned to the
// caller and must abort startup instead of leaving a helper nobody can reach.
func publishHelperPort(stateDir string, listener net.Listener, fallbackUsed bool) error {
	err := writeHelperPort(stateDir, listener)
	if err == nil {
		return nil
	}
	if fallbackUsed {
		return fmt.Errorf("端口回退后发布实际端口失败（预留端口未在监听）: %w", err)
	}
	fmt.Fprintf(os.Stderr, "helper: publish helper.port: %v (reserved port remains usable)\n", err)
	return nil
}

// netstatText runs the Windows TCP table probe. A failure is returned to the
// caller (fail-closed) instead of collapsing to an empty string that looks
// like "nobody is listening".
var netstatText = func() (string, error) {
	out, err := exec.Command("netstat", "-ano").Output()
	if err != nil {
		return "", err
	}
	return string(out), nil
}

// listeningPID finds the PID listening on addr (e.g. "127.0.0.1:13335") in
// `netstat -ano` output. The column layout (proto, local, foreign, state,
// pid) is stable across locales; only TCP LISTENING rows count, so the
// server-side of an accepted connection on the same port is never picked.
func listeningPID(output, addr string) int {
	pid, _ := listeningOwnerPID(output, addr)
	return pid
}

// listeningOwnerPID is listeningPID with an explicit "row found" result. A
// matching LISTENING row whose PID column is non-numeric or non-positive is
// reported as found-but-unreadable (0, true), which callers must not confuse
// with "no row at all" (0, false).
func listeningOwnerPID(output, addr string) (pid int, found bool) {
	for _, line := range strings.Split(output, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 5 || !strings.EqualFold(fields[0], "TCP") || fields[1] != addr {
			continue
		}
		if !strings.EqualFold(fields[3], "LISTENING") {
			continue
		}
		found = true
		if parsed, err := strconv.Atoi(fields[4]); err == nil && parsed > 0 {
			return parsed, true
		}
		return 0, true
	}
	return 0, false
}

// isHelperPID / isOrphaned / killProcess are platform hooks implemented in
// port_windows.go (Win32) and port_other.go (stubs). They used to live here as
// `powershell Get-CimInstance` + `tasklist` calls, which failed closed — any
// policy, trimmed Windows image or security product that blocks those two
// binaries turned the takeover off, and the stale helper kept :13335 while the
// UI 401'd against it with a token from the previous launch.
