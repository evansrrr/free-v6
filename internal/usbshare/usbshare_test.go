package usbshare

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestNewUUIDIsValidAndUnique(t *testing.T) {
	first, err := NewUUID()
	if err != nil {
		t.Fatalf("NewUUID: %v", err)
	}
	second, err := NewUUID()
	if err != nil {
		t.Fatalf("NewUUID: %v", err)
	}
	if !ValidUUID(first) {
		t.Fatalf("generated UUID %q is not valid", first)
	}
	if first == second {
		t.Fatal("two generated UUIDs must differ")
	}
	if ValidUUID("") || ValidUUID("not-a-uuid") || ValidUUID("8f9c2f4e-1a2b-4c3d-9e8f-0a1b2c3d4e5g") {
		t.Fatal("invalid UUIDs must be rejected")
	}
}

func TestLinkUsesLoopbackAndPort(t *testing.T) {
	const uuid = "8f9c2f4e-1a2b-4c3d-9e8f-0a1b2c3d4e5f"
	link := Link(uuid)
	want := "vless://" + uuid + "@127.0.0.1:17891?encryption=none&security=none&type=tcp#FreeV6-USB"
	if link != want {
		t.Fatalf("Link = %q, want %q", link, want)
	}
}

func TestResolveADBExplicitPath(t *testing.T) {
	dir := t.TempDir()
	adbPath := filepath.Join(dir, "adb.exe")
	if err := os.WriteFile(adbPath, []byte("stub"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := ResolveADB("  " + adbPath + "  ")
	if err != nil {
		t.Fatalf("ResolveADB: %v", err)
	}
	if got != adbPath {
		t.Fatalf("ResolveADB = %q, want %q", got, adbPath)
	}
}

func TestResolveADBRejectsNonADBExecutable(t *testing.T) {
	dir := t.TempDir()
	evil := filepath.Join(dir, "evil.exe")
	if err := os.WriteFile(evil, []byte("stub"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ResolveADB(evil); err == nil {
		t.Fatal("non-adb explicit path must be rejected")
	}
	if _, err := Run(context.Background(), evil); err == nil {
		t.Fatal("Run must refuse non-adb executables")
	}
	if _, err := Run(context.Background(), "cmd.exe"); err == nil {
		t.Fatal("Run must refuse cmd.exe")
	}
	// A renamed, unsigned binary called adb.exe must also be rejected by the
	// platform verifier (Authenticode + Google signer on Windows).
	fakeADB := filepath.Join(dir, "adb.exe")
	if err := os.WriteFile(fakeADB, []byte("MZ fake adb"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := verifyADBPath(fakeADB); err == nil {
		t.Fatal("unsigned fake adb.exe must fail verification")
	}
}

func TestResolveADBRejectsMissingExplicitPath(t *testing.T) {
	if _, err := ResolveADB(filepath.Join(t.TempDir(), "nope", "adb.exe")); err == nil {
		t.Fatal("missing explicit adb path must fail")
	}
	if _, err := ResolveADB(t.TempDir()); err == nil {
		t.Fatal("directory as adb path must fail")
	}
}

func TestDevicesOnlyCountsAuthorizedDevices(t *testing.T) {
	var gotArgs []string
	runner := func(_ context.Context, name string, args ...string) (string, error) {
		gotArgs = append([]string{name}, args...)
		return "List of devices attached\n3e6c7564\tdevice\nabc123\tunauthorized\nxyz\t offline \n\n", nil
	}
	devices, err := Devices(context.Background(), "adb", runner)
	if err != nil {
		t.Fatalf("Devices: %v", err)
	}
	if !reflect.DeepEqual(devices, []string{"3e6c7564"}) {
		t.Fatalf("devices = %v", devices)
	}
	if !reflect.DeepEqual(gotArgs, []string{"adb", "devices"}) {
		t.Fatalf("adb args = %v", gotArgs)
	}
}

func TestReverseBuildsPortMappingForSelectedDevice(t *testing.T) {
	var gotArgs []string
	runner := func(_ context.Context, name string, args ...string) (string, error) {
		gotArgs = append([]string{name}, args...)
		return "17891\n", nil
	}
	if err := Reverse(context.Background(), "adb.exe", runner, "3e6c7564", Port); err != nil {
		t.Fatalf("Reverse: %v", err)
	}
	want := []string{"adb.exe", "-s", "3e6c7564", "reverse", "--no-rebind", "tcp:17891", "tcp:17891"}
	if !reflect.DeepEqual(gotArgs, want) {
		t.Fatalf("args = %v, want %v", gotArgs, want)
	}
}

func TestReverseAcceptsEmptyOutputAndPropagatesError(t *testing.T) {
	// adb reports reverse success through the exit status only; empty stdout
	// is the normal successful result.
	empty := func(context.Context, string, ...string) (string, error) { return "", nil }
	if err := Reverse(context.Background(), "adb", empty, "3e6c7564", Port); err != nil {
		t.Fatalf("empty adb reverse output must be accepted: %v", err)
	}
	failing := func(context.Context, string, ...string) (string, error) {
		return "error: no devices/emulators found\n", errors.New("exit status 1")
	}
	if err := Reverse(context.Background(), "adb", failing, "3e6c7564", Port); err == nil {
		t.Fatal("adb reverse error must propagate")
	}
}

func TestRemoveReverseToleratesMissingMapping(t *testing.T) {
	missing := func(context.Context, string, ...string) (string, error) {
		return "error: listener 'tcp:17891' not found\n", errors.New("exit status 1")
	}
	if err := RemoveReverse(context.Background(), "adb", missing, "3e6c7564", Port); err != nil {
		t.Fatalf("missing mapping must be tolerated, got %v", err)
	}
	other := func(context.Context, string, ...string) (string, error) {
		return "error: device offline\n", errors.New("exit status 1")
	}
	if err := RemoveReverse(context.Background(), "adb", other, "3e6c7564", Port); err == nil {
		t.Fatal("unexpected failures must propagate")
	}
}

func TestShellQuoteEscapesSingleQuotes(t *testing.T) {
	if got := shellQuote("a&b#c d"); got != "'a&b#c d'" {
		t.Fatalf("shellQuote metacharacters = %q", got)
	}
	if got := shellQuote("it's"); got != `'it'\''s'` {
		t.Fatalf("shellQuote apostrophe = %q", got)
	}
}

func TestSendImportUsesV2rayNGShareIntent(t *testing.T) {
	var gotArgs []string
	runner := func(_ context.Context, name string, args ...string) (string, error) {
		gotArgs = append([]string{name}, args...)
		return "Starting: Intent { act=android.intent.action.SEND typ=text/plain }\n", nil
	}
	link := Link("8f9c2f4e-1a2b-4c3d-9e8f-0a1b2c3d4e5f")
	if err := SendImport(context.Background(), "adb", runner, "3e6c7564", link); err != nil {
		t.Fatalf("SendImport: %v", err)
	}
	// The device shell must see the whole vless:// link as one quoted word;
	// its `&` otherwise breaks the command line and v2rayNG's `-p` is lost.
	wantArgs := []string{
		"adb", "-s", "3e6c7564", "shell", "am", "start",
		"-a", "android.intent.action.SEND", "-t", "text/plain",
		"--es", "android.intent.extra.TEXT", "'" + link + "'",
		"-p", "com.v2ray.ang",
	}
	if strings.Join(gotArgs, "\x00") != strings.Join(wantArgs, "\x00") {
		t.Fatalf("SendImport args = %q, want %q", gotArgs, wantArgs)
	}
	if strings.Contains(link, "&") && !strings.Contains(strings.Join(gotArgs, " "), "'"+link+"'") {
		t.Fatalf("vless link with '&' must be shell-quoted: %v", gotArgs)
	}
	failing := func(context.Context, string, ...string) (string, error) {
		return "Error: Activity not started, unable to resolve Intent\n", nil
	}
	if err := SendImport(context.Background(), "adb", failing, "3e6c7564", link); err == nil {
		t.Fatal("error output from am start must be surfaced")
	}
}

func TestReverseToRefusesExistingPhonePortMapping(t *testing.T) {
	var calls [][]string
	runner := func(_ context.Context, name string, args ...string) (string, error) {
		calls = append(calls, append([]string{name}, args...))
		if len(args) > 3 && args[3] == "--list" {
			return "tcp:17892 tcp:17892\n", nil
		}
		return "", nil
	}
	err := ReverseTo(context.Background(), "adb", runner, "3e6c7564", ProfilePort, 19999)
	if err == nil || !strings.Contains(err.Error(), "已有 adb reverse 映射") {
		t.Fatalf("existing phone port must block reverse, got %v", err)
	}
	if len(calls) != 1 {
		t.Fatalf("must not create reverse after conflict, calls = %v", calls)
	}
}

func TestReverseToCreatesWhenListedPortsDiffer(t *testing.T) {
	var calls [][]string
	runner := func(_ context.Context, name string, args ...string) (string, error) {
		calls = append(calls, append([]string{name}, args...))
		if len(args) > 3 && args[3] == "--list" {
			return "UsbFfs tcp:9999 tcp:9999\n", nil
		}
		return "", nil
	}
	if err := ReverseTo(context.Background(), "adb", runner, "3e6c7564", ProfilePort, 19999); err != nil {
		t.Fatalf("ReverseTo: %v", err)
	}
	if len(calls) != 2 {
		t.Fatalf("expected list + create calls, got %v", calls)
	}
	wantCreate := "adb -s 3e6c7564 reverse --no-rebind tcp:17892 tcp:19999"
	if got := strings.Join(calls[1], " "); got != wantCreate {
		t.Fatalf("create call = %q, want %q", got, wantCreate)
	}
}

func TestParseReverseListKeepsNonTCPDestination(t *testing.T) {
	out := "tcp:17891 localfilesystem:/tmp/foreign.sock\ntcp:17892 tcp:19999\nlocalabstract:foo localabstract:bar\n"
	mappings := parseReverseList(out)
	if len(mappings) != 2 {
		t.Fatalf("mappings = %+v, want 2 (localabstract line occupies no TCP port)", mappings)
	}
	if mappings[0].PhonePort != 17891 || mappings[0].DestIsTCP {
		t.Fatalf("non-TCP destination must keep the phone port without a PcPort: %+v", mappings[0])
	}
	if mappings[1].PhonePort != 17892 || !mappings[1].DestIsTCP || mappings[1].PcPort != 19999 {
		t.Fatalf("TCP destination must be recorded: %+v", mappings[1])
	}
}

func TestReverseToRefusesNonTCPDestinationConflict(t *testing.T) {
	runner := func(_ context.Context, name string, args ...string) (string, error) {
		if len(args) > 3 && args[3] == "--list" {
			return "tcp:17892 localfilesystem:/tmp/foreign.sock\n", nil
		}
		return "", nil
	}
	err := ReverseTo(context.Background(), "adb", runner, "3e6c7564", ProfilePort, 19999)
	if err == nil || !strings.Contains(err.Error(), "非 TCP 目的地") {
		t.Fatalf("occupied phone port with non-TCP destination must block reverse, got %v", err)
	}
}

func TestRedactMasksVlessUserAndProfileKey(t *testing.T) {
	in := "adb.exe shell am start --es android.intent.extra.TEXT 'vless://8f9c2f4e-1a2b-4c3d-9e8f-0a1b2c3d4e5f@127.0.0.1:17891?encryption=none' " +
		"-d 'clash://install-config?url=http%3A%2F%2F127.0.0.1%3A17892%2Fapi%2Fv1%2Fusb-share%2Fclash.yaml%3Fkey%3D8f9c2f4e-1a2b-4c3d-9e8f-0a1b2c3d4e5f'"
	out := Redact(in)
	if strings.Contains(out, "8f9c2f4e-1a2b-4c3d-9e8f-0a1b2c3d4e5f@") {
		t.Fatalf("vless userinfo must be masked: %s", out)
	}
	if strings.Contains(out, "key%3D8f9c2f4e") || strings.Contains(out, "key=8f9c2f4e") {
		t.Fatalf("profile key must be masked: %s", out)
	}
	if !strings.Contains(out, "vless://***@") {
		t.Fatalf("masked prefix missing: %s", out)
	}
}
