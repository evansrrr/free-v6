package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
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
	reason  string
	message string
}

func (h *helper) setUSBShareState(state usbShareState) {
	h.usbMu.Lock()
	h.usbState = state
	h.usbMu.Unlock()
}

// usbShareInfo builds the /status payload: stored settings (enabled, link) plus
// the in-memory tunnel state.
func (h *helper) usbShareInfo(stored settings) map[string]any {
	info := map[string]any{
		"enabled": stored.USBShare,
		"port":    usbshare.Port,
	}
	if usbshare.ValidUUID(stored.USBShareUUID) {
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
	devices, err := usbshare.Devices(ctx, adb, usbRunner)
	if err != nil {
		return fail("failed", "adb 设备检测失败: "+err.Error())
	}
	if len(devices) == 0 {
		return fail("no-device", "未检测到已授权的 USB 调试设备，请在手机上允许 USB 调试后重试")
	}
	if err := usbshare.Reverse(ctx, adb, usbRunner, usbshare.Port); err != nil {
		return fail("failed", "adb reverse 失败: "+err.Error())
	}
	h.setUSBShareState(usbShareState{applied: true})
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
	stored, err := h.loadSettings()
	h.usbMu.Lock()
	applied := h.usbState.applied
	h.usbMu.Unlock()
	if !applied && (err != nil || !stored.USBShare) {
		h.setUSBShareState(usbShareState{})
		return
	}
	adbPath := ""
	if err == nil {
		adbPath = stored.ADBPath
	}
	if adb, resolveErr := usbResolveADB(adbPath); resolveErr == nil {
		ctx, cancel := context.WithTimeout(context.Background(), usbAdbTimeout)
		if removeErr := usbshare.RemoveReverse(ctx, adb, usbRunner, usbshare.Port); removeErr != nil {
			fmt.Fprintf(os.Stderr, "helper: usb share remove reverse failed: %v\n", removeErr)
		} else {
			fmt.Fprintf(os.Stderr, "helper: usb share tunnel removed\n")
		}
		cancel()
	}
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

// sendUSBShare pushes the VLESS import link to v2rayNG on the connected phone
// (ACTION_SEND text/plain; v2rayNG opens its import dialog).
func (h *helper) sendUSBShare(writer http.ResponseWriter, request *http.Request) {
	if !requireMethod(writer, request, http.MethodPost) {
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
	devices, err := usbshare.Devices(ctx, adb, usbRunner)
	if err != nil {
		writeJSON(writer, http.StatusBadGateway, map[string]string{"error": "adb 设备检测失败: " + err.Error()})
		return
	}
	if len(devices) == 0 {
		writeJSON(writer, http.StatusConflict, map[string]string{"error": "未检测到已授权的 USB 调试设备"})
		return
	}
	if err := usbshare.SendImport(ctx, adb, usbRunner, usbshare.Link(stored.USBShareUUID)); err != nil {
		writeJSON(writer, http.StatusBadGateway, map[string]string{"error": "发送到手机失败: " + err.Error()})
		return
	}
	writeJSON(writer, http.StatusOK, map[string]any{"sent": true})
}
