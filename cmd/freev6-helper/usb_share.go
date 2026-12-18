package main

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/yourname/freev6/internal/fsutil"
	"github.com/yourname/freev6/internal/usbshare"
)

// usbAdbTimeout bounds every adb invocation (start-server / devices / reverse
// / intent) so a wedged adb server can never hang proxy start or stop.
const usbAdbTimeout = 8 * time.Second

// Injectable for unit tests; production uses the real adb wrapper.
var (
	usbRunner     usbshare.Runner   = usbshare.Run
	usbResolveADB usbResolveADBFunc = usbshare.ResolveADB
)

type usbResolveADBFunc func(configured string) (string, error)

// usbShareState mirrors the latest USB tunnel outcome so /status can report it
// without spawning adb on every poll.
type usbShareState struct {
	applied bool
	reason  string
	message string
}

func (h *helper) setUSBShareState(state usbShareState) {
	h.usbMu.Lock()
	h.usbState = state
	h.usbMu.Unlock()
}

// usbClaim is one adb reverse mapping this feature created. Claims are
// persisted so ownership survives helper restarts/crashes and failures to
// remove a mapping can be retried by the next stop/shutdown.
type usbClaim struct {
	Serial string `json:"serial"`
	Port   int    `json:"port"`
}

const usbClaimsFilename = "usb-share-claims.json"

func (h *helper) usbClaimsPath() string {
	return filepath.Join(h.root, "state", usbClaimsFilename)
}

// readUSBClaimsLocked reads the owned reverse mappings. Caller holds h.usbMu.
func (h *helper) readUSBClaimsLocked() []usbClaim {
	raw, err := os.ReadFile(h.usbClaimsPath())
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			fmt.Fprintf(os.Stderr, "helper: usb share read claims failed: %v\n", err)
		}
		return nil
	}
	var claims []usbClaim
	if err := json.Unmarshal(raw, &claims); err != nil {
		fmt.Fprintf(os.Stderr, "helper: usb share claims file corrupt: %v\n", err)
		return nil
	}
	valid := make([]usbClaim, 0, len(claims))
	for _, c := range claims {
		c.Serial = strings.TrimSpace(c.Serial)
		if c.Serial == "" || (c.Port != usbshare.Port && c.Port != usbshare.ProfilePort) {
			continue
		}
		valid = append(valid, c)
	}
	return valid
}

// writeUSBClaimsLocked persists claims (or removes the file when empty).
// Caller holds h.usbMu.
func (h *helper) writeUSBClaimsLocked(claims []usbClaim) {
	path := h.usbClaimsPath()
	if len(claims) == 0 {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			fmt.Fprintf(os.Stderr, "helper: usb share remove claims file failed: %v\n", err)
		}
		return
	}
	sort.Slice(claims, func(i, j int) bool {
		if claims[i].Serial != claims[j].Serial {
			return claims[i].Serial < claims[j].Serial
		}
		return claims[i].Port < claims[j].Port
	})
	data, err := json.MarshalIndent(claims, "", "  ")
	if err != nil {
		fmt.Fprintf(os.Stderr, "helper: usb share encode claims failed: %v\n", err)
		return
	}
	if err := fsutil.WriteFileAtomic(path, append(data, '\n'), 0o600); err != nil {
		fmt.Fprintf(os.Stderr, "helper: usb share write claims failed: %v\n", err)
	}
}

func (h *helper) usbClaims() []usbClaim {
	h.usbMu.Lock()
	defer h.usbMu.Unlock()
	return h.readUSBClaimsLocked()
}

func (h *helper) addUSBClaim(serial string, port int) {
	serial = strings.TrimSpace(serial)
	if serial == "" || (port != usbshare.Port && port != usbshare.ProfilePort) {
		return
	}
	h.usbMu.Lock()
	defer h.usbMu.Unlock()
	claims := h.readUSBClaimsLocked()
	for _, c := range claims {
		if c.Serial == serial && c.Port == port {
			return
		}
	}
	h.writeUSBClaimsLocked(append(claims, usbClaim{Serial: serial, Port: port}))
}

func (h *helper) removeUSBClaim(serial string, port int) {
	serial = strings.TrimSpace(serial)
	h.usbMu.Lock()
	defer h.usbMu.Unlock()
	claims := h.readUSBClaimsLocked()
	kept := make([]usbClaim, 0, len(claims))
	for _, c := range claims {
		if c.Serial != serial || c.Port != port {
			kept = append(kept, c)
		}
	}
	if len(kept) != len(claims) {
		h.writeUSBClaimsLocked(kept)
	}
}

// usbShareInfo builds the /status payload: stored settings (enabled, link) plus
// the in-memory tunnel state.
func (h *helper) usbShareInfo(stored settings) map[string]any {
	info := map[string]any{
		"enabled": stored.USBShare,
		"port":    usbshare.Port,
	}
	if stored.USBShare && usbshare.ValidUUID(stored.USBShareUUID) {
		info["vlessLink"] = usbshare.Link(stored.USBShareUUID)
	}
	h.usbMu.Lock()
	state := h.usbState
	h.usbMu.Unlock()
	info["applied"] = state.applied
	if !state.applied && state.reason != "" {
		info["reason"] = state.reason
	}
	if state.message != "" {
		info["error"] = state.message
	}
	return info
}

// usbAdbAttempts 是设备检测对瞬时 adb 故障的重试次数：USB 重新枚举 / adb
// server 重启的窗口里，第一次 `adb devices` 会空返回或直接 exit 1（无输出）。
const usbAdbAttempts = 3

// detectUSBDevices 返回已授权的 adb 序列号，对瞬时失败重试：重试前先用
// `adb start-server` 兜底拉起/恢复 adb server（adb 客户端本身也会拉）。
func detectUSBDevices(ctx context.Context, adb string) ([]string, error) {
	var lastErr error
	for attempt := 0; attempt < usbAdbAttempts; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(500 * time.Millisecond):
			}
			_, _ = usbRunner(ctx, adb, "start-server")
		}
		devices, err := usbshare.Devices(ctx, adb, usbRunner)
		if err == nil && len(devices) > 0 {
			return devices, nil
		}
		lastErr = err
	}
	return nil, lastErr
}

// removeReverseRetry 移除反向端口，失败再试一次（停止时 adb 也可能正抖动）。
func removeReverseRetry(ctx context.Context, adb, serial string, port int) error {
	var err error
	for attempt := 0; attempt < 2; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(300 * time.Millisecond):
			}
		}
		if err = usbshare.RemoveReverse(ctx, adb, usbRunner, serial, port); err == nil {
			return nil
		}
	}
	return err
}

// selectUSBDevice picks the single authorized device to operate on. With two
// phones attached adb rejects unqualified reverse/shell commands as ambiguous,
// and guessing one could target the wrong phone, so ask for a single device.
func selectUSBDevice(devices []string) (string, error) {
	if len(devices) == 1 {
		return devices[0], nil
	}
	return "", fmt.Errorf("检测到多台已授权的 USB 设备（%s），请只保留一台手机连接后重试", strings.Join(devices, "、"))
}

// applyUSBShare sets up the USB sharing tunnel after the core is ready:
// resolve adb → require an authorized device → `adb reverse tcp:17891 tcp:17891`.
// Non-blocking by design: any failure is returned in the result map and logged,
// never failing the proxy start.
func (h *helper) applyUSBShare(stored settings) map[string]any {
	if !stored.USBShare {
		h.setUSBShareState(usbShareState{reason: "disabled"})
		return map[string]any{"applied": false, "reason": "disabled"}
	}
	link := ""
	if usbshare.ValidUUID(stored.USBShareUUID) {
		link = usbshare.Link(stored.USBShareUUID)
	}
	fail := func(reason, message string) map[string]any {
		h.setUSBShareState(usbShareState{reason: reason, message: message})
		fmt.Fprintf(os.Stderr, "helper: usb share %s: %s\n", reason, message)
		result := map[string]any{"applied": false, "reason": reason, "error": message}
		if link != "" {
			result["vlessLink"] = link
		}
		return result
	}
	adb, err := usbResolveADB(stored.ADBPath)
	if err != nil {
		return fail("failed", err.Error())
	}
	ctx, cancel := context.WithTimeout(context.Background(), usbAdbTimeout)
	defer cancel()
	devices, err := detectUSBDevices(ctx, adb)
	if err != nil {
		return fail("failed", "adb 设备检测失败（已重试 3 次）: "+err.Error()+"；可重新插拔 USB 线或在手机上重新允许 USB 调试")
	}
	if len(devices) == 0 {
		return fail("no-device", "未检测到已授权的 USB 调试设备，请检查数据线并确认手机上已允许 USB 调试")
	}
	serial, selectErr := selectUSBDevice(devices)
	if selectErr != nil {
		return fail("failed", selectErr.Error())
	}
	if err := usbshare.Reverse(ctx, adb, usbRunner, serial, usbshare.Port); err != nil {
		return fail("failed", "adb reverse 失败: "+err.Error())
	}
	h.addUSBClaim(serial, usbshare.Port)
	h.usbMu.Lock()
	h.usbState.applied = true
	h.usbState.reason = ""
	h.usbState.message = ""
	h.usbMu.Unlock()
	fmt.Fprintf(os.Stderr, "helper: usb share tunnel ready: adb reverse tcp:%d -> vless inbound\n", usbshare.Port)
	result := map[string]any{"applied": true, "port": usbshare.Port}
	if link != "" {
		result["vlessLink"] = link
	}
	return result
}

// clearUSBShare removes every reverse mapping this feature owns. Ownership is
// persisted under state/, so mappings left behind by a killed helper are still
// cleaned by the next stop/shutdown; failed removals stay persisted for a retry.
func (h *helper) clearUSBShare() {
	// Owned mappings live in a small state file, so a helper restarted after a
	// crash can still clean them up. Each claim is removed only after adb
	// confirms success; failures stay persisted for the next stop/shutdown.
	claims := h.usbClaims()
	if len(claims) > 0 {
		adbPath := ""
		if stored, err := h.loadSettings(); err == nil {
			adbPath = stored.ADBPath
		}
		if adb, resolveErr := usbResolveADB(adbPath); resolveErr == nil {
			ctx, cancel := context.WithTimeout(context.Background(), usbAdbTimeout)
			for _, c := range claims {
				if removeErr := removeReverseRetry(ctx, adb, c.Serial, c.Port); removeErr != nil {
					fmt.Fprintf(os.Stderr, "helper: usb share remove reverse tcp:%d on %s failed (kept for retry): %v\n", c.Port, c.Serial, removeErr)
				} else {
					fmt.Fprintf(os.Stderr, "helper: usb share reverse tcp:%d removed on %s\n", c.Port, c.Serial)
					h.removeUSBClaim(c.Serial, c.Port)
				}
			}
			cancel()
		} else {
			fmt.Fprintf(os.Stderr, "helper: usb share cleanup deferred (adb unavailable): %v\n", resolveErr)
		}
	}
	// Clear only the displayed tunnel state; pending claims stay on disk and
	// are retried by the next stop/shutdown.
	h.setUSBShareState(usbShareState{})
}

// ensureUSBShareUUID returns the persisted VLESS user UUID, generating and
// saving one on first use. A concurrent writer that stored a UUID first wins.
func (h *helper) ensureUSBShareUUID(existing string) (string, error) {
	if usbshare.ValidUUID(existing) {
		return strings.TrimSpace(existing), nil
	}
	generated, err := usbshare.NewUUID()
	if err != nil {
		return "", err
	}
	if err := h.updateSettings(func(s *settings) error {
		if usbshare.ValidUUID(s.USBShareUUID) {
			s.USBShareUUID = strings.TrimSpace(s.USBShareUUID)
		} else {
			s.USBShareUUID = generated
		}
		return nil
	}); err != nil {
		return "", err
	}
	stored, err := h.loadSettings()
	if err == nil && usbshare.ValidUUID(stored.USBShareUUID) {
		return strings.TrimSpace(stored.USBShareUUID), nil
	}
	return generated, nil
}

// helperAPIPort returns the helper's own API port (the adb reverse target for
// the Clash profile URL the phone fetches).
func helperAPIPort() int {
	_, port, err := net.SplitHostPort(listenAddress())
	if err == nil {
		if value, convErr := strconv.Atoi(port); convErr == nil && value > 0 {
			return value
		}
	}
	return 13335
}

// usbSendRequest is the optional body of POST /api/v1/usb-share/send:
// client selects the phone VPN app ("v2rayng" default, or "flclash").
type usbSendRequest struct {
	Client string `json:"client"`
}

// sendUSBShare pushes the USB share config to the connected phone:
//   - v2rayng: ACTION_SEND text/plain carrying the vless:// link (v2rayNG
//     opens its import dialog);
//   - flclash: adb reverse maps the phone's profile port to the helper API,
//     then a clash://install-config deep link lets FlClash fetch the generated
//     profile (MATCH → VLESS, no CN bypass).
func (h *helper) sendUSBShare(writer http.ResponseWriter, request *http.Request) {
	if !requireMethod(writer, request, http.MethodPost) {
		return
	}
	// Serialize with the session lifecycle (start/stop/shutdown hold h.mu):
	// a send racing stopProxy could create the 17892 mapping after
	// clearUSBShare already ran, leaving a stale tunnel behind. Fail fast
	// instead of blocking a start/stop that may take a long time.
	if !h.mu.TryLock() {
		writeJSON(writer, http.StatusConflict, map[string]string{"error": "免流正在启动或停止，请稍后再试"})
		return
	}
	defer h.mu.Unlock()
	if shutdownStarted() {
		writeJSON(writer, http.StatusConflict, map[string]string{"error": "程序正在退出，请稍后再试"})
		return
	}
	var input usbSendRequest
	if body, readErr := io.ReadAll(io.LimitReader(request.Body, 1<<10)); readErr == nil && strings.TrimSpace(string(body)) != "" {
		if err := json.Unmarshal(body, &input); err != nil {
			writeJSON(writer, http.StatusBadRequest, map[string]string{"error": "请求体不是合法 JSON"})
			return
		}
	}
	client := strings.ToLower(strings.TrimSpace(input.Client))
	if client == "" {
		client = "v2rayng"
	}
	if client != "v2rayng" && client != "flclash" {
		writeJSON(writer, http.StatusBadRequest, map[string]string{"error": "不支持的手机客户端: " + input.Client})
		return
	}
	stored, err := h.loadSettings()
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		writeJSON(writer, http.StatusInternalServerError, map[string]string{"error": "读取设置失败: " + err.Error()})
		return
	}
	if err != nil {
		stored = defaultSettings()
	}
	if !stored.USBShare {
		writeJSON(writer, http.StatusConflict, map[string]string{"error": "请先开启 USB 共享"})
		return
	}
	uuid := strings.TrimSpace(stored.USBShareUUID)
	if !usbshare.ValidUUID(uuid) {
		writeJSON(writer, http.StatusConflict, map[string]string{"error": "USB 共享凭据尚未生成，请先保存设置或启动一次免流"})
		return
	}
	adb, err := usbResolveADB(stored.ADBPath)
	if err != nil {
		writeJSON(writer, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), usbAdbTimeout)
	defer cancel()
	devices, err := detectUSBDevices(ctx, adb)
	if err != nil {
		writeJSON(writer, http.StatusBadGateway, map[string]string{"error": "adb 设备检测失败（已重试 3 次）: " + err.Error() + "；可重新插拔 USB 线或在手机上重新允许 USB 调试"})
		return
	}
	if len(devices) == 0 {
		writeJSON(writer, http.StatusConflict, map[string]string{"error": "未检测到已授权的 USB 调试设备，请检查数据线并确认手机上已允许 USB 调试"})
		return
	}
	serial, selectErr := selectUSBDevice(devices)
	if selectErr != nil {
		writeJSON(writer, http.StatusConflict, map[string]string{"error": selectErr.Error()})
		return
	}
	switch client {
	case "v2rayng":
		if err := usbshare.SendImport(ctx, adb, usbRunner, serial, usbshare.Link(uuid)); err != nil {
			writeJSON(writer, http.StatusBadGateway, map[string]string{"error": "发送到 v2rayNG 失败: " + err.Error()})
			return
		}
		writeJSON(writer, http.StatusOK, map[string]any{"sent": true, "client": client})
	case "flclash":
		if err := usbshare.ReverseTo(ctx, adb, usbRunner, serial, usbshare.ProfilePort, helperAPIPort()); err != nil {
			writeJSON(writer, http.StatusBadGateway, map[string]string{"error": "建立配置订阅端口失败: " + err.Error()})
			return
		}
		h.addUSBClaim(serial, usbshare.ProfilePort)
		profileURL := usbshare.ProfileURL(uuid)
		deepLink := usbshare.ClashDeepLink(profileURL)
		if err := usbshare.OpenDeepLink(ctx, adb, usbRunner, serial, "com.follow.clash", deepLink); err != nil {
			if removeErr := removeReverseRetry(ctx, adb, serial, usbshare.ProfilePort); removeErr != nil {
				fmt.Fprintf(os.Stderr, "helper: usb share rollback profile reverse failed: %v\n", removeErr)
			} else {
				h.removeUSBClaim(serial, usbshare.ProfilePort)
			}
			writeJSON(writer, http.StatusBadGateway, map[string]string{"error": "发送到 FlClash 失败: " + err.Error()})
			return
		}
		writeJSON(writer, http.StatusOK, map[string]any{"sent": true, "client": client, "profileUrl": profileURL})
	}
}

// usbClashProfile serves the FlClash profile for USB sharing. It is the only
// path exempt from the bearer-token check (the phone app cannot send the
// header): the caller must present ?key=<usbShareUuid>, and the profile is
// only served while USB share is enabled.
func (h *helper) usbClashProfile(writer http.ResponseWriter, request *http.Request) {
	if !requireMethod(writer, request, http.MethodGet) {
		return
	}
	stored, err := h.loadSettings()
	uuid := strings.TrimSpace(stored.USBShareUUID)
	if err != nil || !stored.USBShare || !usbshare.ValidUUID(uuid) {
		writeJSON(writer, http.StatusNotFound, map[string]string{"error": "USB 共享未启用"})
		return
	}
	key := strings.TrimSpace(request.URL.Query().Get("key"))
	if subtle.ConstantTimeCompare([]byte(key), []byte(uuid)) != 1 {
		writeJSON(writer, http.StatusNotFound, map[string]string{"error": "链接无效"})
		return
	}
	writer.Header().Set("Content-Type", "text/yaml; charset=utf-8")
	writer.Header().Set("Cache-Control", "no-store")
	writer.WriteHeader(http.StatusOK)
	_, _ = writer.Write([]byte(usbshare.ClashProfile(uuid)))
}
