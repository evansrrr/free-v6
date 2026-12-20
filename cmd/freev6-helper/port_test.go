package main

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"runtime"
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
	if pid, found := listeningOwnerPID("  TCP    127.0.0.1:13335    0.0.0.0:0    LISTENING    0\n", "127.0.0.1:13335"); pid != 0 || !found {
		t.Fatalf("unreadable listener pid: got (%d, %v), want (0, true)", pid, found)
	}
	if pid, found := listeningOwnerPID("  TCP    127.0.0.1:13335    0.0.0.0:0    LISTENING    notapid\n", "127.0.0.1:13335"); pid != 0 || !found {
		t.Fatalf("non-numeric listener pid: got (%d, %v), want (0, true)", pid, found)
	}
	if _, found := listeningOwnerPID("  TCP    127.0.0.1:13335    0.0.0.0:0    ESTABLISHED    7777\n", "127.0.0.1:13335"); found {
		t.Fatal("non-listening row must not count as an owner row")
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
	if runtime.GOOS != "windows" {
		// bindAPIListener only probes the port owner on Windows; elsewhere an
		// unexplained bind failure fails closed instead of falling back. The
		// recoverable-conflict fallback itself is covered on every platform by
		// TestListenWithFallbackRecoversFromRecoverableConflict (stubbed probe).
		t.Skip("real occupied-address fallback is Windows-only")
	}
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

// Only local conflicts may fall back to a fresh port. A live helper (another
// running instance / unreadable parent) legitimately owns the reserved port:
// falling back would start a second helper and defeat single-instance
// protection, so that bind error must surface unchanged.
func TestRecoverableBindConflict(t *testing.T) {
	owner := 4242
	self := os.Getpid()
	cases := []struct {
		name     string
		owner    int
		isHelper bool
		orphaned bool
		want     bool
	}{
		{"no owner in netstat", 0, false, false, false},
		{"negative owner", -1, false, false, false},
		{"owner is this process", self, true, false, true},
		{"foreign squatter", owner, false, false, true},
		{"proven orphaned helper", owner, true, true, true},
		{"live helper from another instance", owner, true, false, false},
	}
	for _, tc := range cases {
		if got := recoverableBindConflict(tc.owner, self, tc.isHelper, tc.orphaned); got != tc.want {
			t.Errorf("%s: recoverable=%v, want %v", tc.name, got, tc.want)
		}
	}
}

// A hard conflict from bindAPIListener must surface as-is: no fallback bind,
// no listener, fallback=false.
func TestListenWithFallbackNeverShadowsALiveHelper(t *testing.T) {
	original := bindAPIListener
	t.Cleanup(func() { bindAPIListener = original })
	hard := errors.New("bind: Only one usage of each socket address is normally permitted")
	calls := 0
	bindAPIListener = func(string) (net.Listener, bool, error) {
		calls++
		return nil, false, hard
	}
	listener, fallback, err := listenWithFallback("127.0.0.1:13335")
	if !errors.Is(err, hard) {
		t.Fatalf("err = %v, want original hard error", err)
	}
	if listener != nil || fallback {
		t.Fatalf("hard conflict must not yield a fallback listener (fallback=%v)", fallback)
	}
	if calls != 1 {
		t.Fatalf("bindAPIListener called %d times", calls)
	}
}

// A recoverable conflict (e.g. port reserved in an excluded range, owner gone)
// is the only case that binds a fresh loopback port.
func TestListenWithFallbackRecoversFromRecoverableConflict(t *testing.T) {
	original := bindAPIListener
	t.Cleanup(func() { bindAPIListener = original })
	bindAPIListener = func(string) (net.Listener, bool, error) {
		return nil, true, errors.New("bind: An attempt was made to access a socket in a way forbidden by its access permissions")
	}
	listener, fallback, err := listenWithFallback("127.0.0.1:13335")
	if err != nil {
		t.Fatalf("recoverable conflict should fall back: %v", err)
	}
	defer listener.Close()
	if !fallback {
		t.Fatal("fallback=true expected")
	}
	if listener.Addr().String() == "127.0.0.1:13335" {
		t.Fatal("fallback must bind a different port")
	}
}

// atomic publish: the target is replaced with the complete new port, the
// content is exactly "<port>\n", and no temp file is left behind.
func TestWriteHelperPortReplacesAtomicallyWithoutTempLeftovers(t *testing.T) {
	dir := t.TempDir()
	first, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	if err := writeHelperPort(dir, first); err != nil {
		t.Fatalf("first write: %v", err)
	}
	second, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	if err := writeHelperPort(dir, second); err != nil {
		t.Fatalf("overwrite: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, helperPortFileName))
	if err != nil {
		t.Fatal(err)
	}
	want := strconv.Itoa(second.Addr().(*net.TCPAddr).Port) + "\n"
	if string(raw) != want {
		t.Fatalf("helper.port = %q, want %q", raw, want)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != helperPortFileName {
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Fatalf("state dir contains leftovers: %v", names)
	}
}

// A failed owner probe (netstat unavailable or an unreadable PID column) must
// fail closed: no fallback allowed, original bind error preserved. Otherwise a
// transient netstat failure while a live helper holds the port would start a
// second helper behind its back. A probe that ran successfully and found no
// LISTENING row is different: that is the excluded-port-range/race case and
// must still be allowed to fall back.
func TestBindProbeFailsClosedWhenOwnerIsUnreadable(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("owner probing is Windows-only")
	}
	blocker, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer blocker.Close()
	reserved := blocker.Addr().String()

	originalNetstat, originalBind := netstatText, bindAPIListener
	t.Cleanup(func() {
		netstatText = originalNetstat
		bindAPIListener = originalBind
	})
	// Re-run the production probe body (captured before swapping) with a stub.
	probe := originalBind

	cases := []struct {
		name   string
		probe  func() (string, error)
		reason string
	}{
		{"netstat unavailable", func() (string, error) { return "", errors.New("netstat not found") }, "probe command failure"},
		{"unreadable pid", func() (string, error) {
			return "  TCP    " + reserved + "    0.0.0.0:0    LISTENING    0\n", nil
		}, "unreadable pid"},
		{"non-numeric pid", func() (string, error) {
			return "  TCP    " + reserved + "    0.0.0.0:0    LISTENING    ?????\n", nil
		}, "non-numeric pid"},
	}
	for _, tc := range cases {
		netstatText = tc.probe
		listener, fallbackAllowed, bindErr := probe(reserved)
		if bindErr == nil {
			t.Fatalf("%s: bind unexpectedly succeeded", tc.name)
		}
		if fallbackAllowed {
			t.Errorf("%s (%s): fallback allowed; must fail closed rather than shadow a possible live helper", tc.name, tc.reason)
		}
		if listener != nil {
			listener.Close()
			t.Errorf("%s: got a listener on an unknown-owner conflict", tc.name)
		}
		// listenWithFallback must surface that original error, no fresh listener.
		fallbackListener, fallback, fallbackErr := listenWithFallback(reserved)
		if fallbackErr == nil || fallback || fallbackListener != nil {
			if fallbackListener != nil {
				fallbackListener.Close()
			}
			t.Errorf("%s: listenWithFallback must surface the original error, got fallback=%v err=%v", tc.name, fallback, fallbackErr)
		}
		if fallbackErr.Error() != bindErr.Error() {
			t.Errorf("%s: surfaced error %q, want original %q", tc.name, fallbackErr, bindErr)
		}
	}
}

// A successful netstat probe with no LISTENING row for the address is the
// excluded-range / race case: no helper owns it, so fallback stays available.
func TestBindProbeAllowsFallbackWhenNoListenerRowExists(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("owner probing is Windows-only")
	}
	blocker, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer blocker.Close()
	reserved := blocker.Addr().String()

	originalNetstat, originalBind := netstatText, bindAPIListener
	t.Cleanup(func() {
		netstatText = originalNetstat
		bindAPIListener = originalBind
	})
	probe := originalBind
	netstatText = func() (string, error) {
		// A real netstat run succeeding with only an unrelated listening row.
		return "  TCP    127.0.0.2:1    0.0.0.0:0    LISTENING    4\n", nil
	}
	listener, fallbackAllowed, bindErr := probe(reserved)
	if bindErr == nil || listener != nil {
		t.Fatalf("occupied reserved address must still fail bind: listener=%v err=%v", listener, bindErr)
	}
	if !fallbackAllowed {
		t.Fatal("excluded-range/race fallback (probe ran, no listener row) must remain allowed")
	}
	fallbackListener, fallback, fallbackErr := listenWithFallback(reserved)
	if fallbackErr != nil || !fallback || fallbackListener == nil {
		t.Fatalf("listenWithFallback: listener=%v fallback=%v err=%v", fallbackListener, fallback, fallbackErr)
	}
	fallbackListener.Close()
}

// A holder whose image cannot be read is not a confirmed foreign squatter: the
// probe must fail closed with the original bind error instead of letting a
// second helper start and shadow a live helper whose identity lookup failed.
// Own-process and confirmed-foreign conflicts keep their fallback path.
func TestBindProbeIdentityLookupFailures(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("owner probing is Windows-only")
	}
	blocker, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer blocker.Close()
	reserved := blocker.Addr().String()

	originalNetstat, originalIdentity := netstatText, isHelperPID
	t.Cleanup(func() {
		netstatText = originalNetstat
		isHelperPID = originalIdentity
	})
	probe := bindAPIListener
	lookupErr := errors.New("OpenProcess: Access is denied.")

	t.Run("unreadable holder fails closed", func(t *testing.T) {
		netstatText = func() (string, error) {
			return "  TCP    " + reserved + "    0.0.0.0:0    LISTENING    4242\n", nil
		}
		isHelperPID = func(int) (bool, error) { return false, lookupErr }
		listener, fallbackAllowed, bindErr := probe(reserved)
		if bindErr == nil || listener != nil {
			t.Fatalf("unreadable holder: listener=%v err=%v, want original bind error", listener, bindErr)
		}
		if fallbackAllowed {
			t.Fatal("unreadable holder must not allow fallback: a live helper may hold the port")
		}
		fallbackListener, fallback, fallbackErr := listenWithFallback(reserved)
		if fallbackErr == nil || fallback || fallbackListener != nil {
			if fallbackListener != nil {
				fallbackListener.Close()
			}
			t.Fatalf("listenWithFallback: listener=%v fallback=%v err=%v, want original bind error only", fallbackListener, fallback, fallbackErr)
		}
		if fallbackErr.Error() != bindErr.Error() {
			t.Fatalf("surfaced error %q, want original %q", fallbackErr, bindErr)
		}
	})

	t.Run("confirmed foreign squatter still allows fallback", func(t *testing.T) {
		netstatText = func() (string, error) {
			return "  TCP    " + reserved + "    0.0.0.0:0    LISTENING    4242\n", nil
		}
		calls := 0
		isHelperPID = func(pid int) (bool, error) {
			calls++
			if pid != 4242 {
				t.Errorf("identity lookup pid = %d, want 4242", pid)
			}
			return false, nil
		}
		listener, fallbackAllowed, bindErr := probe(reserved)
		if bindErr == nil || listener != nil || !fallbackAllowed {
			t.Fatalf("foreign squatter: listener=%v fallbackAllowed=%v err=%v, want fallback allowed with original error", listener, fallbackAllowed, bindErr)
		}
		if calls != 1 {
			t.Fatalf("identity lookup calls = %d, want 1", calls)
		}
		fallbackListener, fallback, fallbackErr := listenWithFallback(reserved)
		if fallbackErr != nil || !fallback || fallbackListener == nil {
			t.Fatalf("foreign squatter fallback: listener=%v fallback=%v err=%v", fallbackListener, fallback, fallbackErr)
		}
		fallbackListener.Close()
	})

	t.Run("own process needs no identity lookup", func(t *testing.T) {
		self := os.Getpid()
		netstatText = func() (string, error) {
			return "  TCP    " + reserved + "    0.0.0.0:0    LISTENING    " + strconv.Itoa(self) + "\n", nil
		}
		calls := 0
		isHelperPID = func(int) (bool, error) {
			calls++
			return false, lookupErr
		}
		listener, fallbackAllowed, bindErr := probe(reserved)
		if bindErr == nil || listener != nil || !fallbackAllowed {
			t.Fatalf("own process: listener=%v fallbackAllowed=%v err=%v, want fallback allowed with original error", listener, fallbackAllowed, bindErr)
		}
		fallbackListener, fallback, fallbackErr := listenWithFallback(reserved)
		if fallbackErr != nil || !fallback || fallbackListener == nil {
			t.Fatalf("own process fallback: listener=%v fallback=%v err=%v", fallbackListener, fallback, fallbackErr)
		}
		fallbackListener.Close()
		if calls != 0 {
			t.Fatalf("own process identity lookup calls = %d, want 0", calls)
		}
	})
}

// A failed handshake after fallback must abort startup (error), while the same
// failure on the reserved port is only logged and stays non-fatal.
func TestPublishHelperPortIsFatalOnlyAfterFallback(t *testing.T) {
	dir := t.TempDir()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	// Occupy the target with a directory so rename cannot replace it.
	if err := os.Mkdir(filepath.Join(dir, helperPortFileName), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := publishHelperPort(dir, listener, false); err != nil {
		t.Fatalf("reserved-port publish failure must stay non-fatal: %v", err)
	}
	if err := publishHelperPort(dir, listener, true); err == nil {
		t.Fatal("fallback publish failure must be returned so startup aborts")
	}
}
