// Package usbshare implements the PC side of FreeV6's USB sharing feature.
//
// A phone VPN client (v2rayNG / FlClash) connects to a VLESS inbound that the
// rendered mihomo config exposes on 127.0.0.1:Port. `adb reverse tcp:Port
// tcp:Port` forwards the phone's loopback port over the USB cable to that
// inbound, so all phone traffic reaches the local core (and its WARP exit)
// without hotspot, root or a new phone app.
package usbshare

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
)

// Port is the loopback port shared between the phone VPN client and the local
// VLESS inbound via `adb reverse`.
const Port = 17891

// ProfilePort is the phone-side loopback port that serves the Clash/FlClash
// profile (adb reverse → helper API port) while importing on the phone.
const ProfilePort = 17892

// InboundName / InboundUser label the VLESS inbound rendered into mihomo.yaml.
const (
	InboundName = "usb-vless"
	InboundUser = "freev6"
)

var uuidPattern = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// ValidUUID reports whether value is a canonical 8-4-4-4-12 UUID string.
func ValidUUID(value string) bool {
	return uuidPattern.MatchString(strings.TrimSpace(value))
}

// NewUUID returns a random RFC 4122 version 4 UUID.
func NewUUID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16]), nil
}

// ProfileURL returns the phone-loopback URL FlClash fetches through adb
// reverse. key carries the shared UUID so the helper can serve the profile
// without the per-launch bearer token.
func ProfileURL(uuid string) string {
	return fmt.Sprintf("http://127.0.0.1:%d/api/v1/usb-share/clash.yaml?key=%s",
		ProfilePort, strings.TrimSpace(uuid))
}

// ClashDeepLink wraps the profile URL in the install-config URI that FlClash's
// MainActivity accepts (manifest declares clash / clashmeta / flclash).
func ClashDeepLink(profileURL string) string {
	return "clash://install-config?url=" + url.QueryEscape(profileURL)
}

// ClashProfile renders a minimal Clash Meta profile (for FlClash) that sends
// every connection to the local VLESS inbound. The rules are a plain MATCH on
// purpose: no CN bypass, so app stores / game updaters stay inside the tunnel.
func ClashProfile(uuid string) string {
	if !ValidUUID(uuid) {
		return ""
	}
	return fmt.Sprintf(`# FreeV6 USB share profile (FlClash / Clash Meta)
mixed-port: 7890
allow-lan: false
mode: rule
log-level: warning
proxies:
  - name: FreeV6-USB
    type: vless
    server: 127.0.0.1
    port: %d
    uuid: %s
    network: tcp
    udp: true
    tls: false
proxy-groups:
  - name: FreeV6
    type: select
    proxies:
      - FreeV6-USB
rules:
  - MATCH,FreeV6
`, Port, strings.TrimSpace(uuid))
}

// Link returns the vless:// URL v2rayNG / FlClash can import. The address is
// the phone's own loopback, which adb reverse maps to the PC inbound.
func Link(uuid string) string {
	return fmt.Sprintf("vless://%s@127.0.0.1:%d?encryption=none&security=none&type=tcp#FreeV6-USB", strings.TrimSpace(uuid), Port)
}

// Runner abstracts adb execution so unit tests never spawn a real process.
// It returns the combined output (stdout+stderr) and an error on non-zero exit.
type Runner func(ctx context.Context, name string, args ...string) (string, error)

// isADBExecutable reports whether path names an adb binary. The helper runs
// elevated and takes the configured path from settings.json, so only adb /
// adb.exe may be executed (no arbitrary local binary).
func isADBExecutable(path string) bool {
	base := strings.ToLower(filepath.Base(strings.TrimSpace(path)))
	return base == "adb" || base == "adb.exe"
}

type adbVerifyStamp struct {
	size    int64
	modTime int64
}

// adbVerifyCache remembers the last verified (size, mtime) per resolved path
// so repeated adb calls in one session do not re-run signature verification
// while a replaced/modified binary is always re-checked.
var adbVerifyCache sync.Map // string -> adbVerifyStamp

// verifyADBPath resolves symlinks, requires an adb binary name, and verifies
// the executable itself (Authenticode + Google LLC signer on Windows).
func verifyADBPath(path string) error {
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return fmt.Errorf("解析 adb 路径失败: %w", err)
	}
	if !isADBExecutable(resolved) {
		return fmt.Errorf("adb 路径必须指向 adb 可执行文件: %s", filepath.Base(resolved))
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("adb 路径不是可执行文件: %s", resolved)
	}
	stamp := adbVerifyStamp{size: info.Size(), modTime: info.ModTime().UnixNano()}
	if cached, ok := adbVerifyCache.Load(resolved); ok && cached == stamp {
		return nil
	}
	if err := verifyADBExecutable(resolved); err != nil {
		return err
	}
	adbVerifyCache.Store(resolved, stamp)
	return nil
}

// Run is the production Runner backed by os/exec.
func Run(ctx context.Context, name string, args ...string) (string, error) {
	if !isADBExecutable(name) {
		return "", fmt.Errorf("adb 路径必须指向 adb 可执行文件: %s", filepath.Base(name))
	}
	if err := verifyADBPath(name); err != nil {
		return "", err
	}
	// nosemgrep: go.lang.security.audit.dangerous-exec-command -- name is verified as an adb binary above
	cmd := exec.CommandContext(ctx, name, args...)
	out, err := cmd.CombinedOutput()
	text := string(out)
	if err != nil {
		message := strings.TrimSpace(text)
		if message != "" {
			return text, fmt.Errorf("%s %s: %w: %s", filepath.Base(name), strings.Join(args, " "), err, message)
		}
		return text, fmt.Errorf("%s %s: %w", filepath.Base(name), strings.Join(args, " "), err)
	}
	return text, nil
}

// ResolveADB locates the adb executable: an explicit path wins, then PATH,
// then the usual platform-tools install locations.
func ResolveADB(configured string) (string, error) {
	if p := strings.TrimSpace(configured); p != "" {
		info, err := os.Stat(p)
		if err != nil || info.IsDir() {
			return "", fmt.Errorf("adb 路径不存在: %s", p)
		}
		if !isADBExecutable(p) {
			return "", fmt.Errorf("adb 路径必须指向 adb 可执行文件: %s", filepath.Base(p))
		}
		return p, nil
	}
	if p, err := exec.LookPath("adb"); err == nil {
		return p, nil
	}
	var candidates []string
	if local := os.Getenv("LOCALAPPDATA"); local != "" {
		candidates = append(candidates, filepath.Join(local, "Android", "Sdk", "platform-tools", "adb.exe"))
	}
	if home, err := os.UserHomeDir(); err == nil {
		candidates = append(candidates, filepath.Join(home, "platform-tools", "adb.exe"))
	}
	if programFiles := os.Getenv("ProgramFiles"); programFiles != "" {
		candidates = append(candidates, filepath.Join(programFiles, "platform-tools", "adb.exe"))
	}
	for _, candidate := range candidates {
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
			return candidate, nil
		}
	}
	return "", errors.New("未找到 adb：请安装 Android platform-tools，或在设置中填写 adb.exe 的完整路径")
}

// Devices returns the serials of connected and authorized adb devices.
// Unauthorized or offline entries are not counted.
func Devices(ctx context.Context, adb string, run Runner) ([]string, error) {
	out, err := run(ctx, adb, "devices")
	if err != nil {
		return nil, err
	}
	var serials []string
	for _, line := range strings.Split(out, "\n") {
		fields := strings.Fields(strings.TrimSpace(line))
		if len(fields) == 2 && fields[1] == "device" {
			serials = append(serials, fields[0])
		}
	}
	return serials, nil
}

// adbSerialArgs prefixes `-s <serial>` when a device serial is given. Every
// adb invocation tied to a chosen phone must carry it: with two authorized
// devices connected adb rejects unqualified reverse/shell commands as
// ambiguous.
func adbSerialArgs(serial string, args ...string) []string {
	if strings.TrimSpace(serial) == "" {
		return args
	}
	return append([]string{"-s", serial}, args...)
}

// Reverse creates `adb -s serial reverse tcp:port tcp:port`, mapping the
// phone's loopback port onto the PC's VLESS inbound port.
func Reverse(ctx context.Context, adb string, run Runner, serial string, port int) error {
	return ReverseTo(ctx, adb, run, serial, port, port)
}

// ReverseTo maps phone-local tcp:phonePort to PC-local tcp:pcPort. Success is
// reported solely by the exit status: `adb reverse` normally prints nothing on
// success, so empty stdout must not be treated as a failure.
func ReverseTo(ctx context.Context, adb string, run Runner, serial string, phonePort, pcPort int) error {
	_, err := run(ctx, adb, adbSerialArgs(serial, "reverse",
		fmt.Sprintf("tcp:%d", phonePort), fmt.Sprintf("tcp:%d", pcPort))...)
	return err
}

// RemoveReverse removes the reverse mapping for serial. A missing mapping is
// not an error.
func RemoveReverse(ctx context.Context, adb string, run Runner, serial string, port int) error {
	out, err := run(ctx, adb, adbSerialArgs(serial, "reverse", "--remove", fmt.Sprintf("tcp:%d", port))...)
	if err != nil {
		lower := strings.ToLower(out + " " + err.Error())
		if strings.Contains(lower, "not found") || strings.Contains(lower, "no devices") {
			return nil
		}
		return err
	}
	return nil
}

// shellQuote renders s as a single-quoted POSIX shell word. `adb shell`
// concatenates its arguments into one command line that the device's sh
// parses again; without quoting, the `&` in the vless:// link's query string
// splits the command, drops `-p <pkg>` and leaves Android showing its share
// chooser instead of opening the target app.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// SendImport opens v2rayNG directly on the phone (package-scoped ACTION_SEND,
// so no chooser appears) with the vless:// link as shared text. v2rayNG's
// UrlSchemeActivity imports the profile and brings its main list to front.
func SendImport(ctx context.Context, adb string, run Runner, serial string, link string) error {
	args := adbSerialArgs(serial, "shell", "am", "start",
		"-a", "android.intent.action.SEND", "-t", "text/plain",
		"--es", "android.intent.extra.TEXT", shellQuote(link), "-p", "com.v2ray.ang")
	out, err := run(ctx, adb, args...)
	if err != nil {
		return err
	}
	lower := strings.ToLower(out)
	if strings.Contains(lower, "error") || strings.Contains(lower, "exception") {
		return fmt.Errorf("手机端未能打开导入界面: %s", strings.TrimSpace(out))
	}
	return nil
}

// OpenDeepLink starts an implicit VIEW intent for uri restricted to pkg (used
// for FlClash's clash://install-config import flow).
func OpenDeepLink(ctx context.Context, adb string, run Runner, serial string, pkg, uri string) error {
	args := adbSerialArgs(serial, "shell", "am", "start", "-a", "android.intent.action.VIEW", "-d", shellQuote(uri), "-p", pkg)
	out, err := run(ctx, adb, args...)
	if err != nil {
		return err
	}
	lower := strings.ToLower(out)
	if strings.Contains(lower, "error") || strings.Contains(lower, "exception") {
		return fmt.Errorf("手机端未能打开 %s: %s", pkg, strings.TrimSpace(out))
	}
	return nil
}
