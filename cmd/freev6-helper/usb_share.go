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
	"strconv"
	"strings"
	"time"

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
	// serial records which phone owns the 17891 reverse mapping created for
	// the VLESS tunnel. Cleanup removes only this serial+port pair (plus the
	// profile mappings tracked in usbProfileSerials) so a second phone
	// attached later never loses its own adb reverse mappings.
	serial  string
	reason  string
	message string
}

func (h *helper) setUSBShareState(state usbShareState) {
	h.usbMu.Lock()
	h.usbState = state
	h.usbMu.Unlock()
}

// trackUSBProfileSerial / untrackUSBProfileSerial record the phone serials
// that own a 17892 reverse mapping created by sendUSBShare. Kept separately
// from usbShareState so apply/fail state updates never lose profile mappings.
func (h *helper) trackUSBProfileSerial(serial string) {
	h.usbMu.Lock()
	if h.usbProfileSerials == nil {
		h.usbProfileSerials = make(map[string]bool)
	}
	h.usbProfileSerials[serial] = true
	h.usbMu.Unlock()
}

func (h *helper) untrackUSBProfileSerial(serial string) {
	h.usbMu.Lock()
	delete(h.usbProfileSerials, serial)
	h.usbMu.Unlock()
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
	h.usbMu.Lock()
	h.usbState.applied = true
	h.usbState.serial = serial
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

// clearUSBShare removes the reverse mapping when the session stops. It runs on
// every stop while USB share is stored-on (not only when this process applied
// it) so a mapping left behind by a killed helper is cleaned up too.
func (h *helper) clearUSBShare() {
	h.usbMu.Lock()
	state := h.usbState
	profileTargets := make([]string, 0, len(h.usbProfileSerials))
	for serial := range h.usbProfileSerials {
		profileTargets = append(profileTargets, serial)
	}
	h.usbMu.Unlock()
	if state.serial == "" && len(profileTargets) == 0 {
		h.setUSBShareState(usbShareState{})
		return
	}
	adbPath := ""
	if stored, err := h.loadSettings(); err == nil {
		adbPath = stored.ADBPath
	}
	if adb, resolveErr := usbResolveADB(adbPath); resolveErr == nil {
		ctx, cancel := context.WithTimeout(context.Background(), usbAdbTimeout)
		// Remove only the mappings this feature created (serial + port pair).
		// Scanning every attached device and deleting 17891/17892 there could
		// destroy another phone's unrelated adb reverse mapping.
		if state.serial != "" {
			if removeErr := removeReverseRetry(ctx, adb, state.serial, usbshare.Port); removeErr != nil {
				fmt.Fprintf(os.Stderr, "helper: usb share remove reverse tcp:%d on %s failed: %v\n", usbshare.Port, state.serial, removeErr)
			} else {
				fmt.Fprintf(os.Stderr, "helper: usb share reverse tcp:%d removed on %s\n", usbshare.Port, state.serial)
			}
		}
		for _, serial := range profileTargets {
			if removeErr := removeReverseRetry(ctx, adb, serial, usbshare.ProfilePort); removeErr != nil {
				fmt.Fprintf(os.Stderr, "helper: usb share remove reverse tcp:%d on %s failed: %v\n", usbshare.ProfilePort, serial, removeErr)
			} else {
				fmt.Fprintf(os.Stderr, "helper: usb share reverse tcp:%d removed on %s\n", usbshare.ProfilePort, serial)
			}
		}
		cancel()
	}
	h.usbMu.Lock()
	h.usbProfileSerials = nil
	h.usbMu.Unlock()
	h.setUSBShareState(usbShareState{})
}

// ensureUSBShareUUID returns the persisted VLESS user UUID, generating and
// saving one on first use. A concurrent writer that stored a UUID first wins.
func (h *helper) ensureUSBShareUUID(existing string) (string, error) {
	if usbshare.ValidUUID(existing) {
		return existing, nil
	}
	generated, err := usbshare.NewUUID()
	if err != nil {
		return "", err
	}
	if err := h.updateSettings(func(s *settings) error {
		if !usbshare.ValidUUID(s.USBShareUUID) {
			s.USBShareUUID = generated
		}
		return nil
	}); err != nil {
		return "", err
	}
	stored, err := h.loadSettings()
	if err == nil && usbshare.ValidUUID(stored.USBShareUUID) {
		return stored.USBShareUUID, nil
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
	if !usbshare.ValidUUID(stored.USBShareUUID) {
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
		if err := usbshare.SendImport(ctx, adb, usbRunner, serial, usbshare.Link(stored.USBShareUUID)); err != nil {
			writeJSON(writer, http.StatusBadGateway, map[string]string{"error": "发送到 v2rayNG 失败: " + err.Error()})
			return
		}
		writeJSON(writer, http.StatusOK, map[string]any{"sent": true, "client": client})
	case "flclash":
		if err := usbshare.ReverseTo(ctx, adb, usbRunner, serial, usbshare.ProfilePort, helperAPIPort()); err != nil {
			writeJSON(writer, http.StatusBadGateway, map[string]string{"error": "建立配置订阅端口失败: " + err.Error()})
			return
		}
		h.trackUSBProfileSerial(serial)
		profileURL := usbshare.ProfileURL(stored.USBShareUUID)
		deepLink := usbshare.ClashDeepLink(profileURL)
		if err := usbshare.OpenDeepLink(ctx, adb, usbRunner, serial, "com.follow.clash", deepLink); err != nil {
			if removeErr := removeReverseRetry(ctx, adb, serial, usbshare.ProfilePort); removeErr != nil {
				fmt.Fprintf(os.Stderr, "helper: usb share rollback profile reverse failed: %v\n", removeErr)
			} else {
				h.untrackUSBProfileSerial(serial)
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
	if err != nil || !stored.USBShare || !usbshare.ValidUUID(stored.USBShareUUID) {
		writeJSON(writer, http.StatusNotFound, map[string]string{"error": "USB 共享未启用"})
		return
	}
	key := strings.TrimSpace(request.URL.Query().Get("key"))
	if subtle.ConstantTimeCompare([]byte(key), []byte(stored.USBShareUUID)) != 1 {
		writeJSON(writer, http.StatusNotFound, map[string]string{"error": "链接无效"})
		return
	}
	writer.Header().Set("Content-Type", "text/yaml; charset=utf-8")
	writer.Header().Set("Cache-Control", "no-store")
	writer.WriteHeader(http.StatusOK)
	_, _ = writer.Write([]byte(usbshare.ClashProfile(stored.USBShareUUID)))
}
