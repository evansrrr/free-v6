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
	"strconv"
	"strings"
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

// Credentials appear inside adb arguments (v2rayNG import links, FlClash
// profile deep links). Combined adb output and the error text we build from
// it can echo them back, so every string that may carry arguments or raw adb
// output passes through Redact before it reaches logs or HTTP responses.
var (
	redactVlessUser     = regexp.MustCompile(`vless://[^@/\s]+@`)
	redactProfileKey    = regexp.MustCompile(`([?&]key=)[0-9a-fA-F-]{8,}`)
	redactProfileKeyEnc = regexp.MustCompile(`((?:[?&]|%3F)key(?:=|%3D|%3d))[0-9a-fA-F-]{8,}`)
)

// Redact masks the VLESS userinfo UUID and the FlClash profile key in free
// text (adb output, error messages). The key is masked both raw (key=…) and
// URL-encoded (key%3D… as it appears inside install-config deep links).
func Redact(s string) string {
	s = redactVlessUser.ReplaceAllString(s, "vless://***@")
	s = redactProfileKey.ReplaceAllString(s, "${1}***")
	return redactProfileKeyEnc.ReplaceAllString(s, "${1}***")
}

// isADBExecutable reports whether path names an adb binary. The helper runs
// elevated and takes the configured path from settings.json, so only adb /
// adb.exe may be executed (no arbitrary local binary).
func isADBExecutable(path string) bool {
	base := strings.ToLower(filepath.Base(strings.TrimSpace(path)))
	return base == "adb" || base == "adb.exe"
}

// verifyADBPath resolves symlinks/reparse points, requires an adb binary name
// and verifies the target executable itself (Authenticode + Google LLC signer
// on Windows). On Windows stageVerifiedADB copies the binary into a protected
// staging directory and verifies that copy, returning the staged path + a
// cleanup callback; the caller must execute the returned path, never the
// original user-writable path (which could be swapped after verification).
func verifyADBPath(path string) (string, func(), error) {
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", nil, fmt.Errorf("解析 adb 路径失败: %w", err)
	}
	if !isADBExecutable(resolved) {
		return "", nil, fmt.Errorf("adb 路径必须指向 adb 可执行文件: %s", filepath.Base(resolved))
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return "", nil, err
	}
	if !info.Mode().IsRegular() {
		return "", nil, fmt.Errorf("adb 路径不是可执行文件: %s", resolved)
	}
	return stageVerifiedADB(resolved)
}

// Run is the production Runner backed by os/exec.
func Run(ctx context.Context, name string, args ...string) (string, error) {
	if !isADBExecutable(name) {
		return "", fmt.Errorf("adb 路径必须指向 adb 可执行文件: %s", filepath.Base(name))
	}
	execPath, cleanup, err := verifyADBPath(name)
	if err != nil {
		return "", err
	}
	defer cleanup()
	// Execute the verified staged copy (Windows) / verified resolved path
	// (other platforms), never the user-writable original path.
	// nosemgrep: go.lang.security.audit.dangerous-exec-command -- execPath is the verified staged adb copy
	cmd := exec.CommandContext(ctx, execPath, args...)
	out, err := cmd.CombinedOutput()
	text := string(out)
	if err != nil {
		// args/output can carry the vless link or the profile key; never echo
		// them into the error that callers surface in logs and HTTP bodies.
		message := Redact(strings.TrimSpace(text))
		redactedArgs := Redact(strings.Join(args, " "))
		if message != "" {
			return text, fmt.Errorf("%s %s: %w: %s", filepath.Base(name), redactedArgs, err, message)
		}
		return text, fmt.Errorf("%s %s: %w", filepath.Base(name), redactedArgs, err)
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

// ReverseMapping is one phone-side reverse port mapping reported by
// `adb reverse --list`. DestIsTCP is false when the destination is not a
// tcp: endpoint (e.g. localfilesystem:); PcPort is only meaningful then, but
// the occupied phone port still blocks creation of our own mapping.
type ReverseMapping struct {
	PhonePort int
	PcPort    int
	DestIsTCP bool
}

// parseTCPEndpoint parses a `tcp:<port>` adb endpoint.
func parseTCPEndpoint(s string) (int, bool) {
	if !strings.HasPrefix(s, "tcp:") {
		return 0, false
	}
	port, err := strconv.Atoi(strings.TrimPrefix(s, "tcp:"))
	if err != nil || port <= 0 {
		return 0, false
	}
	return port, true
}

// ReverseMappings lists the phone's existing reverse mappings for serial.
func ReverseMappings(ctx context.Context, adb string, run Runner, serial string) ([]ReverseMapping, error) {
	out, err := run(ctx, adb, adbSerialArgs(serial, "reverse", "--list")...)
	if err != nil {
		return nil, err
	}
	return parseReverseList(out), nil
}

// parseReverseList parses `adb reverse --list` output. Each line is
// "<phone-endpoint> <dest-endpoint>". The phone endpoint decides whether the
// line occupies a TCP port we care about; the destination is recorded as TCP
// when parseable so callers can verify ownership before removing anything.
func parseReverseList(out string) []ReverseMapping {
	var mappings []ReverseMapping
	for _, line := range strings.Split(out, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		phone, ok := parseTCPEndpoint(fields[0])
		if !ok {
			// Not a tcp: phone endpoint (localabstract:, localfilesystem:, …):
			// it does not occupy a phone TCP port, so it cannot conflict.
			continue
		}
		mapping := ReverseMapping{PhonePort: phone}
		if dest, ok := parseTCPEndpoint(fields[1]); ok {
			mapping.DestIsTCP = true
			mapping.PcPort = dest
		}
		mappings = append(mappings, mapping)
	}
	return mappings
}

// ReverseTo maps phone-local tcp:phonePort to PC-local tcp:pcPort. Before
// creating the mapping it checks `adb reverse --list`: if the phone port is
// already forwarded (possibly by another app), overwriting it would make this
// feature later remove a mapping it does not own, so refuse instead. Success
// is reported solely by the exit status: `adb reverse` normally prints
// nothing on success, so empty stdout must not be treated as a failure.
func ReverseTo(ctx context.Context, adb string, run Runner, serial string, phonePort, pcPort int) error {
	existing, err := ReverseMappings(ctx, adb, run, serial)
	if err != nil {
		return fmt.Errorf("读取手机现有 adb reverse 映射失败: %w", err)
	}
	for _, m := range existing {
		if m.PhonePort == phonePort {
			dest := "非 TCP 目的地"
			if m.DestIsTCP {
				dest = fmt.Sprintf("→ tcp:%d", m.PcPort)
			}
			return fmt.Errorf("手机端口 tcp:%d 已有 adb reverse 映射（%s），未覆盖现有映射", phonePort, dest)
		}
	}
	// --no-rebind: a mapping created by another adb client between our --list
	// check and this create must make adb fail instead of silently replacing
	// the foreign mapping (the helper lock cannot stop other adb clients).
	_, err = run(ctx, adb, adbSerialArgs(serial, "reverse", "--no-rebind",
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
