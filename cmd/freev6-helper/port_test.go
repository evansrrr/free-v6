package main

import (
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// netstat rows: only the LISTENING row of the exact address may match — not
// the server side of an accepted connection on the same port (different pid
// here to prove the state filter), not other ports, not IPv6.
func TestListeningPIDPicksOnlyTheListener(t *testing.T) {
	out := "  TCP    127.0.0.1:13335        127.0.0.1:52345        ESTABLISHED     7777\n" +
		"  TCP    127.0.0.1:52344        127.0.0.1:13335        ESTABLISHED     8888\n" +
		"  TCP    127.0.0.1:13335        0.0.0.0:0              LISTENING       95096\n" +
		"  TCP    [::]:13335             [::]:0                 LISTENING       4242\n"
	if pid := listeningPID(out, "127.0.0.1:13335"); pid != 95096 {
		t.Fatalf("want listener pid 95096, got %d", pid)
	}
	if pid := listeningPID(out, "127.0.0.1:9999"); pid != 0 {
		t.Fatalf("no listener on a different port, got %d", pid)
	}
	if pid := listeningPID("", "127.0.0.1:13335"); pid != 0 {
		t.Fatalf("empty netstat output must yield 0, got %d", pid)
	}
}

// The shell reserves a free port per launch; anything unusable must fall back
// to the historical fixed address instead of binding port 0 or a bad port.
func TestListenAddressHonoursEnvPort(t *testing.T) {
	t.Setenv("FREEV6_API_PORT", "23456")
	if got := listenAddress(); got != "127.0.0.1:23456" {
		t.Fatalf("valid port: got %q", got)
	}
	for _, raw := range []string{"", "0", "-1", "65536", "nope", "  "} {
		t.Setenv("FREEV6_API_PORT", raw)
		if got := listenAddress(); got != defaultListenAddress {
			t.Fatalf("port %q: want fallback %q, got %q", raw, defaultListenAddress, got)
		}
	}
}

// 预留端口在 shell 选中之后、helper 绑定之前被占用/被系统排除时，不再
// os.Exit(1)：退回系统新分配的另一个回环端口，并把真实端口写进
// state/helper.port，让壳与前端能重连。
func TestListenWithFallbackEscapesAnUnavailableReservedPort(t *testing.T) {
	blocker, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("occupy port: %v", err)
	}
	defer blocker.Close()
	reserved := blocker.Addr().String()

	listener, fallback, err := listenWithFallback(reserved)
	if err != nil {
		t.Fatalf("listenWithFallback(%q): %v", reserved, err)
	}
	defer listener.Close()
	if !fallback {
		t.Fatalf("listenWithFallback(%q) must report fallback", reserved)
	}
	if listener.Addr().String() == reserved {
		t.Fatalf("fallback reused the unavailable address %q", reserved)
	}

	stateDir := t.TempDir()
	if err := writeHelperPort(stateDir, listener); err != nil {
		t.Fatalf("writeHelperPort: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(stateDir, helperPortFileName))
	if err != nil {
		t.Fatalf("read helper.port: %v", err)
	}
	actual := listener.Addr().(*net.TCPAddr).Port
	if got := strings.TrimSpace(string(raw)); got != strconv.Itoa(actual) {
		t.Fatalf("helper.port = %q, want %d", got, actual)
	}
}

// 端口正常时不走回退，监听地址保持为预留的那个。
func TestListenWithFallbackKeepsFreeReservedPort(t *testing.T) {
	probe, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	reserved := probe.Addr().String()
	probe.Close() // 复现 shell reserve → 立即释放的 TOCTOU 窗口

	listener, fallback, err := listenWithFallback(reserved)
	if err != nil {
		t.Fatalf("listenWithFallback(%q): %v", reserved, err)
	}
	defer listener.Close()
	if fallback {
		t.Fatalf("a free reserved port must not use fallback (got %q)", listener.Addr())
	}
	if listener.Addr().String() != reserved {
		t.Fatalf("bound %q, want reserved %q", listener.Addr(), reserved)
	}
}
