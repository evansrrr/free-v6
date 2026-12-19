package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/yourname/freev6/internal/fsutil"
	"github.com/yourname/freev6/internal/usbshare"
)

// stubUSB swaps the adb resolver and runner for the duration of a test.
func stubUSB(t *testing.T, resolveErr error, run usbshare.Runner) {
	t.Helper()
	origResolve, origRun := usbResolveADB, usbRunner
	t.Cleanup(func() { usbResolveADB, usbRunner = origResolve, origRun })
	usbResolveADB = func(string) (string, error) {
		if resolveErr != nil {
			return "", resolveErr
		}
		return "adb.exe", nil
	}
	if run != nil {
		usbRunner = run
	}
}

func putSettingsJSON(t *testing.T, h *helper, body string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	h.settings(rec, httptest.NewRequest(http.MethodPut, "/api/v1/settings", bytes.NewReader([]byte(body))))
	return rec
}

// USB 共享默认关闭：升级/首次启动不能悄悄在 17891 上开一个入站。
func TestSettingsDefaultUSBShareOff(t *testing.T) {
	if (settings{}).USBShare || defaultSettings().USBShare {
		t.Fatal("usbShare must default to false")
	}
	if (settings{}).ADBPath != "" {
		t.Fatal("adbPath must default to empty")
	}
}

// 首次开启 USB 共享时生成并持久化 VLESS UUID；GET /settings 原样返回。
func TestSettingsUSBSharePersistsAndGeneratesUUID(t *testing.T) {
	root := t.TempDir()
	h := &helper{root: root}

	rec := putSettingsJSON(t, h, `{"mode":"rule","campusCidrs":["edu.cn"],"usbShare":true,"adbPath":"  C:\\platform-tools\\adb.exe  "}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT status = %d, body = %s", rec.Code, rec.Body.String())
	}
	loaded, err := h.loadSettings()
	if err != nil {
		t.Fatalf("loadSettings: %v", err)
	}
	if !loaded.USBShare {
		t.Fatal("usbShare must be persisted as true")
	}
	if loaded.ADBPath != `C:\platform-tools\adb.exe` {
		t.Fatalf("adbPath must be trimmed and stored, got %q", loaded.ADBPath)
	}
	if !usbshare.ValidUUID(loaded.USBShareUUID) {
		t.Fatalf("enabling usb share must generate a UUID, got %q", loaded.USBShareUUID)
	}
	raw, _ := os.ReadFile(filepath.Join(root, "config", "settings.json"))
	if !bytes.Contains(raw, []byte(`"usbShare": true`)) || !bytes.Contains(raw, []byte(loaded.USBShareUUID)) {
		t.Fatalf("settings.json must persist usbShare and uuid, got:\n%s", raw)
	}

	get := httptest.NewRecorder()
	h.settings(get, httptest.NewRequest(http.MethodGet, "/api/v1/settings", nil))
	var got settings
	if err := json.Unmarshal(get.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode GET: %v", err)
	}
	if !got.USBShare || got.USBShareUUID != loaded.USBShareUUID || got.ADBPath != loaded.ADBPath {
		t.Fatalf("GET must echo usb share fields, got %+v", got)
	}
}

// 省略 usbShare/adbPath/usbShareUuid 的 PUT 必须保留存储值（UUID 也不能被清空
// 重新生成——否则手机里导入的链接每次保存设置都会失效）。
func TestSettingsPutOmittedUSBShareKeepsStored(t *testing.T) {
	h := &helper{root: t.TempDir()}
	first := putSettingsJSON(t, h, `{"mode":"rule","campusCidrs":["edu.cn"],"usbShare":true,"adbPath":"C:\\adb.exe"}`)
	if first.Code != http.StatusOK {
		t.Fatalf("first PUT = %d: %s", first.Code, first.Body.String())
	}
	before, err := h.loadSettings()
	if err != nil {
		t.Fatal(err)
	}

	second := putSettingsJSON(t, h, `{"mode":"global","campusCidrs":["edu.cn"]}`)
	if second.Code != http.StatusOK {
		t.Fatalf("second PUT = %d: %s", second.Code, second.Body.String())
	}
	after, err := h.loadSettings()
	if err != nil {
		t.Fatal(err)
	}
	if !after.USBShare || after.ADBPath != before.ADBPath || after.USBShareUUID != before.USBShareUUID {
		t.Fatalf("omitted usb fields must keep stored values:\nbefore=%+v\nafter=%+v", before, after)
	}
}

// 关掉再打开：UUID 保持不变（已导入手机的链接不会因重启开关而失效）。
func TestSettingsUSBShareReEnableKeepsUUID(t *testing.T) {
	h := &helper{root: t.TempDir()}
	mustPut := func(body string) {
		t.Helper()
		rec := putSettingsJSON(t, h, body)
		if rec.Code != http.StatusOK {
			t.Fatalf("PUT %s -> %d: %s", body, rec.Code, rec.Body.String())
		}
	}
	mustLoad := func() settings {
		t.Helper()
		loaded, err := h.loadSettings()
		if err != nil {
			t.Fatalf("loadSettings: %v", err)
		}
		return loaded
	}
	mustPut(`{"mode":"rule","campusCidrs":["edu.cn"],"usbShare":true}`)
	first := mustLoad()
	if !first.USBShare || !usbshare.ValidUUID(first.USBShareUUID) {
		t.Fatalf("initial PUT must enable USB share with a valid UUID: %+v", first)
	}
	mustPut(`{"mode":"rule","campusCidrs":["edu.cn"],"usbShare":false}`)
	disabled := mustLoad()
	if disabled.USBShare || disabled.USBShareUUID != first.USBShareUUID {
		t.Fatalf("disabling must keep the UUID: %+v", disabled)
	}
	mustPut(`{"mode":"rule","campusCidrs":["edu.cn"],"usbShare":true}`)
	second := mustLoad()
	if !second.USBShare || second.USBShareUUID != first.USBShareUUID {
		t.Fatalf("uuid must stay stable across toggles: %q -> %q", first.USBShareUUID, second.USBShareUUID)
	}
}

func TestApplyUSBShareDisabled(t *testing.T) {
	h := &helper{root: t.TempDir()}
	result := h.applyUSBShare(settings{})
	if result["applied"] != false || result["reason"] != "disabled" {
		t.Fatalf("disabled result = %v", result)
	}
	info := h.usbShareInfo(settings{})
	if info["enabled"] != false || info["applied"] != false {
		t.Fatalf("info = %v", info)
	}
	if _, ok := info["vlessLink"]; ok {
		t.Fatal("disabled info must not expose a link")
	}
}

func TestApplyUSBShareNoDeviceIsNonBlocking(t *testing.T) {
	const uuid = "8f9c2f4e-1a2b-4c3d-9e8f-0a1b2c3d4e5f"
	var calls [][]string
	stubUSB(t, nil, func(_ context.Context, name string, args ...string) (string, error) {
		calls = append(calls, append([]string{name}, args...))
		return "List of devices attached\n\n", nil
	})
	h := &helper{root: t.TempDir()}
	result := h.applyUSBShare(settings{USBShare: true, USBShareUUID: uuid})
	if result["applied"] != false || result["reason"] != "no-device" {
		t.Fatalf("result = %v", result)
	}
	if result["vlessLink"] != usbshare.Link(uuid) {
		t.Fatalf("failed result should still carry the link so the app can be configured, got %v", result["vlessLink"])
	}
	for _, call := range calls {
		if len(call) < 2 || (call[1] != "devices" && call[1] != "start-server") {
			t.Fatalf("only adb devices/start-server may be called without a device, got %v", calls)
		}
	}
	if len(calls) < 2 || calls[0][1] != "devices" {
		t.Fatalf("expected a devices probe first, got %v", calls)
	}
	info := h.usbShareInfo(settings{USBShare: true, USBShareUUID: uuid})
	if info["reason"] != "no-device" || info["error"] == "" || info["vlessLink"] == "" {
		t.Fatalf("info must report the no-device reason, got %v", info)
	}
}

func TestApplyUSBShareSetsUpReverseTunnel(t *testing.T) {
	const uuid = "8f9c2f4e-1a2b-4c3d-9e8f-0a1b2c3d4e5f"
	var calls [][]string
	live := ""
	stubUSB(t, nil, func(_ context.Context, name string, args ...string) (string, error) {
		calls = append(calls, append([]string{name}, args...))
		switch {
		case len(args) > 0 && args[0] == "devices":
			return "List of devices attached\n3e6c7564\tdevice\n", nil
		case len(args) > 3 && args[3] == "--list":
			return live, nil
		case len(args) > 3 && args[3] == "--no-rebind":
			live = "tcp:17891 tcp:17891\n"
			return "", nil
		}
		return "", nil
	})
	h := &helper{root: t.TempDir()}
	result := h.applyUSBShare(settings{USBShare: true, USBShareUUID: uuid})
	if result["applied"] != true || result["port"] != usbshare.Port {
		t.Fatalf("result = %v", result)
	}
	if len(calls) != 3 {
		t.Fatalf("expected devices + reverse list + reverse calls, got %v", calls)
	}
	if got := strings.Join(calls[1], " "); got != "adb.exe -s 3e6c7564 reverse --list" {
		t.Fatalf("reverse list call = %q", got)
	}
	wantReverse := "adb.exe -s 3e6c7564 reverse --no-rebind tcp:17891 tcp:17891"
	if got := strings.Join(calls[2], " "); got != wantReverse {
		t.Fatalf("reverse call = %q, want %q", got, wantReverse)
	}
	info := h.usbShareInfo(settings{USBShare: true, USBShareUUID: uuid})
	if info["applied"] != true || info["vlessLink"] != usbshare.Link(uuid) {
		t.Fatalf("info = %v", info)
	}
	if _, ok := info["reason"]; ok {
		t.Fatalf("applied info must not carry a failure reason, got %v", info)
	}
}

func TestApplyUSBShareResolveFailure(t *testing.T) {
	stubUSB(t, errors.New("未找到 adb"), nil)
	h := &helper{root: t.TempDir()}
	result := h.applyUSBShare(settings{USBShare: true, USBShareUUID: "8f9c2f4e-1a2b-4c3d-9e8f-0a1b2c3d4e5f"})
	if result["applied"] != false || result["reason"] != "failed" || !strings.Contains(result["error"].(string), "未找到 adb") {
		t.Fatalf("result = %v", result)
	}
}

func TestClearUSBShareRemovesReverseMapping(t *testing.T) {
	const uuid = "8f9c2f4e-1a2b-4c3d-9e8f-0a1b2c3d4e5f"
	var calls [][]string
	live := ""
	stubUSB(t, nil, func(_ context.Context, name string, args ...string) (string, error) {
		calls = append(calls, append([]string{name}, args...))
		switch {
		case len(args) > 0 && args[0] == "devices":
			return "List of devices attached\n3e6c7564\tdevice\n", nil
		case len(args) > 3 && args[3] == "--list":
			return live, nil
		case len(args) > 3 && args[3] == "--no-rebind":
			live = "tcp:17891 tcp:17891\n"
			return "", nil
		case len(args) > 3 && args[3] == "--remove":
			live = ""
			return "", nil
		}
		return "", nil
	})
	h := &helper{root: t.TempDir()}
	if err := h.saveSettings(settings{Mode: "rule", CampusCIDRs: []string{"edu.cn"}, USBShare: true, USBShareUUID: uuid}); err != nil {
		t.Fatal(err)
	}
	if applied := h.applyUSBShare(settings{USBShare: true, USBShareUUID: uuid}); applied["applied"] != true {
		t.Fatalf("setup failed: %v", applied)
	}
	calls = nil
	h.clearUSBShare()
	if len(calls) != 2 || strings.Join(calls[0], " ") != "adb.exe -s 3e6c7564 reverse --list" {
		t.Fatalf("cleanup must verify the live mapping first, got %v", calls)
	}
	if got := strings.Join(calls[1], " "); got != "adb.exe -s 3e6c7564 reverse --remove tcp:17891" {
		t.Fatalf("remove call = %q", got)
	}
	if strings.Contains(strings.Join(calls[1], " "), "otherphone") {
		t.Fatalf("cleanup must not touch another device: %v", calls)
	}
	if info := h.usbShareInfo(settings{USBShare: true, USBShareUUID: uuid}); info["applied"] != false {
		t.Fatalf("state must be cleared after stop, got %v", info)
	}
}

func TestEnsureUSBShareUUIDPersistsOnce(t *testing.T) {
	h := &helper{root: t.TempDir()}
	first, err := h.ensureUSBShareUUID("")
	if err != nil {
		t.Fatalf("ensureUSBShareUUID: %v", err)
	}
	if !usbshare.ValidUUID(first) {
		t.Fatalf("generated %q is not a UUID", first)
	}
	second, err := h.ensureUSBShareUUID("")
	if err != nil {
		t.Fatal(err)
	}
	if second != first {
		t.Fatalf("UUID must be persisted across calls: %q vs %q", first, second)
	}
	kept, err := h.ensureUSBShareUUID(first)
	if err != nil || kept != first {
		t.Fatalf("existing UUID must be returned as-is, got %q err=%v", kept, err)
	}
	trimmed, err := h.ensureUSBShareUUID("\n  " + first + "  ")
	if err != nil || trimmed != first {
		t.Fatalf("existing padded UUID must be normalized, got %q err=%v", trimmed, err)
	}
}

func TestSettingsUSBShareTrimsIncomingUUID(t *testing.T) {
	const uuid = "8f9c2f4e-1a2b-4c3d-9e8f-0a1b2c3d4e5f"
	h := &helper{root: t.TempDir()}
	rec := putSettingsJSON(t, h, `{"mode":"rule","campusCidrs":["edu.cn"],"usbShare":true,"usbShareUuid":"  `+uuid+`\n"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT status = %d: %s", rec.Code, rec.Body.String())
	}
	loaded, err := h.loadSettings()
	if err != nil {
		t.Fatal(err)
	}
	if loaded.USBShareUUID != uuid {
		t.Fatalf("stored uuid must be trimmed, got %q", loaded.USBShareUUID)
	}
}

func TestSendUSBShareEndpoint(t *testing.T) {
	const uuid = "8f9c2f4e-1a2b-4c3d-9e8f-0a1b2c3d4e5f"

	// Disabled → 409, adb must not be touched.
	stubUSB(t, errors.New("must not be called"), nil)
	h := &helper{root: t.TempDir()}
	rec := httptest.NewRecorder()
	h.sendUSBShare(rec, httptest.NewRequest(http.MethodPost, "/api/v1/usb-share/send", nil))
	if rec.Code != http.StatusConflict {
		t.Fatalf("disabled status = %d: %s", rec.Code, rec.Body.String())
	}

	// Success path sends an ACTION_SEND intent carrying the vless link.
	var calls [][]string
	stubUSB(t, nil, func(_ context.Context, name string, args ...string) (string, error) {
		calls = append(calls, append([]string{name}, args...))
		if len(args) > 0 && args[0] == "devices" {
			return "List of devices attached\n3e6c7564\tdevice\n", nil
		}
		return "Starting: Intent { act=android.intent.action.SEND }\n", nil
	})
	h2 := &helper{root: t.TempDir()}
	if err := h2.saveSettings(settings{Mode: "rule", CampusCIDRs: []string{"edu.cn"}, USBShare: true, USBShareUUID: uuid}); err != nil {
		t.Fatal(err)
	}
	rec = httptest.NewRecorder()
	h2.sendUSBShare(rec, httptest.NewRequest(http.MethodPost, "/api/v1/usb-share/send", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"sent":true`) {
		t.Fatalf("send status = %d body=%s", rec.Code, rec.Body.String())
	}
	joined := ""
	for _, call := range calls {
		joined += strings.Join(call, " ") + "\n"
	}
	if !strings.Contains(joined, usbshare.Link(uuid)) || !strings.Contains(joined, "com.v2ray.ang") {
		t.Fatalf("adb calls must carry the link and target v2rayNG: %s", joined)
	}
	if !strings.Contains(joined, "-s 3e6c7564 shell") {
		t.Fatalf("send must target the selected device serial: %s", joined)
	}

	// Wrong method → 405.
	rec = httptest.NewRecorder()
	h2.sendUSBShare(rec, httptest.NewRequest(http.MethodGet, "/api/v1/usb-share/send", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET status = %d, want 405", rec.Code)
	}
}

func TestUSBShareInfoHidesLinkWhenDisabled(t *testing.T) {
	const uuid = "8f9c2f4e-1a2b-4c3d-9e8f-0a1b2c3d4e5f"
	h := &helper{root: t.TempDir()}
	disabled := h.usbShareInfo(settings{USBShare: false, USBShareUUID: uuid})
	if _, ok := disabled["vlessLink"]; ok {
		t.Fatalf("disabled info must not expose vlessLink, got %v", disabled)
	}
	enabled := h.usbShareInfo(settings{USBShare: true, USBShareUUID: uuid})
	if enabled["vlessLink"] != usbshare.Link(uuid) {
		t.Fatalf("enabled info must expose the link, got %v", enabled)
	}
}

func TestApplyUSBShareRejectsMultipleDevices(t *testing.T) {
	const uuid = "8f9c2f4e-1a2b-4c3d-9e8f-0a1b2c3d4e5f"
	var calls [][]string
	stubUSB(t, nil, func(_ context.Context, name string, args ...string) (string, error) {
		calls = append(calls, append([]string{name}, args...))
		if len(args) > 0 && args[0] == "devices" {
			return "List of devices attached\n3e6c7564\tdevice\nabc123\tdevice\n", nil
		}
		return "", nil
	})
	h := &helper{root: t.TempDir()}
	result := h.applyUSBShare(settings{USBShare: true, USBShareUUID: uuid})
	if result["applied"] != false || result["reason"] != "failed" {
		t.Fatalf("multiple devices must not be reported as applied: %v", result)
	}
	if msg, _ := result["error"].(string); !strings.Contains(msg, "多台") {
		t.Fatalf("error must explain the multiple-device case, got %v", result["error"])
	}
	for _, c := range calls {
		if strings.Contains(strings.Join(c, " "), " reverse ") {
			t.Fatalf("ambiguous reverse must not run with multiple devices: %v", calls)
		}
	}
}

func TestSendUSBShareRejectsMultipleDevices(t *testing.T) {
	var calls [][]string
	stubUSB(t, nil, func(_ context.Context, name string, args ...string) (string, error) {
		calls = append(calls, append([]string{name}, args...))
		if len(args) > 0 && args[0] == "devices" {
			return "List of devices attached\n3e6c7564\tdevice\nabc123\tdevice\n", nil
		}
		return "", nil
	})
	h := usbClashHelper(t, true)
	rec := httptest.NewRecorder()
	h.sendUSBShare(rec, httptest.NewRequest(http.MethodPost, "/api/v1/usb-share/send", bytes.NewReader([]byte(`{"client":"flclash"}`))))
	if rec.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "多台") {
		t.Fatalf("body must explain the multiple-device case: %s", rec.Body.String())
	}
	for _, c := range calls {
		joined := strings.Join(c, " ")
		if strings.Contains(joined, " reverse ") || strings.Contains(joined, "am start") {
			t.Fatalf("no reverse or intent may run with multiple devices: %v", calls)
		}
	}
}

func TestUSBClaimsPersistAcrossHelperRestarts(t *testing.T) {
	const uuid = "8f9c2f4e-1a2b-4c3d-9e8f-0a1b2c3d4e5f"
	dir := t.TempDir()
	var calls [][]string
	live := ""
	stubUSB(t, nil, func(_ context.Context, name string, args ...string) (string, error) {
		calls = append(calls, append([]string{name}, args...))
		switch {
		case len(args) > 0 && args[0] == "devices":
			return "List of devices attached\n3e6c7564\tdevice\n", nil
		case len(args) > 3 && args[3] == "--list":
			return live, nil
		case len(args) > 3 && args[3] == "--no-rebind":
			live = "tcp:17891 tcp:17891\n"
			return "", nil
		case len(args) > 3 && args[3] == "--remove":
			live = ""
			return "", nil
		}
		return "", nil
	})
	h1 := &helper{root: dir}
	if err := h1.saveSettings(settings{Mode: "rule", CampusCIDRs: []string{"edu.cn"}, USBShare: true, USBShareUUID: uuid}); err != nil {
		t.Fatal(err)
	}
	if res := h1.applyUSBShare(settings{USBShare: true, USBShareUUID: uuid}); res["applied"] != true {
		t.Fatalf("apply = %v", res)
	}
	claimsPath := filepath.Join(dir, "state", usbClaimsFilename)
	raw, err := os.ReadFile(claimsPath)
	if err != nil {
		t.Fatalf("ownership claim must be persisted after apply: %v", err)
	}
	if !strings.Contains(string(raw), `"3e6c7564"`) || !strings.Contains(string(raw), "17891") || !strings.Contains(string(raw), `"dest": 17891`) {
		t.Fatalf("claims file content = %s", raw)
	}
	// Simulate a restarted helper: same root, no in-memory state at all.
	h2 := &helper{root: dir}
	calls = nil
	h2.clearUSBShare()
	if len(calls) != 2 {
		t.Fatalf("restarted helper must verify then clean the persisted claim, got %v", calls)
	}
	if got := strings.Join(calls[1], " "); got != "adb.exe -s 3e6c7564 reverse --remove tcp:17891" {
		t.Fatalf("remove call = %q", got)
	}
	if _, err := os.Stat(claimsPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("claims file must be removed after successful cleanup, err=%v", err)
	}
}

func TestUSBClaimsRetainedWhenRemovalFails(t *testing.T) {
	const uuid = "8f9c2f4e-1a2b-4c3d-9e8f-0a1b2c3d4e5f"
	var removeCalls int
	live := ""
	stubUSB(t, nil, func(_ context.Context, name string, args ...string) (string, error) {
		switch {
		case len(args) > 0 && args[0] == "devices":
			return "List of devices attached\n3e6c7564\tdevice\n", nil
		case len(args) > 3 && args[3] == "--list":
			return live, nil
		case len(args) > 3 && args[3] == "--no-rebind":
			live = "tcp:17891 tcp:17891\n"
			return "", nil
		case len(args) > 3 && args[3] == "--remove":
			if removeCalls > 2 {
				live = ""
			}
			removeCalls++
			if removeCalls <= 2 {
				return "error: device offline\n", errors.New("exit status 1")
			}
			return "", nil
		default:
			return "", nil
		}
	})
	h := &helper{root: t.TempDir()}
	if err := h.saveSettings(settings{Mode: "rule", CampusCIDRs: []string{"edu.cn"}, USBShare: true, USBShareUUID: uuid}); err != nil {
		t.Fatal(err)
	}
	if res := h.applyUSBShare(settings{USBShare: true, USBShareUUID: uuid}); res["applied"] != true {
		t.Fatalf("apply = %v", res)
	}
	claimsPath := h.usbClaimsPath()
	h.clearUSBShare()
	if removeCalls != 2 {
		t.Fatalf("remove attempts = %d, want 2 (one retry)", removeCalls)
	}
	if _, err := os.Stat(claimsPath); err != nil {
		t.Fatalf("failed removal must keep the claim persisted for a retry: %v", err)
	}
	if info := h.usbShareInfo(settings{USBShare: true, USBShareUUID: uuid}); info["applied"] != false {
		t.Fatalf("display state must clear even when cleanup fails: %v", info)
	}
	// A later stop retries the retained claim and succeeds.
	h.clearUSBShare()
	if removeCalls != 3 {
		t.Fatalf("second cleanup must retry the failed claim, remove calls = %d", removeCalls)
	}
	if _, err := os.Stat(claimsPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("claims file must be removed after retry succeeds, err=%v", err)
	}
}

func TestUSBClaimsRetainedWhenADBUnavailable(t *testing.T) {
	const uuid = "8f9c2f4e-1a2b-4c3d-9e8f-0a1b2c3d4e5f"
	stubUSB(t, nil, func(_ context.Context, name string, args ...string) (string, error) {
		if len(args) > 0 && args[0] == "devices" {
			return "List of devices attached\n3e6c7564\tdevice\n", nil
		}
		return "", nil
	})
	h := &helper{root: t.TempDir()}
	if err := h.saveSettings(settings{Mode: "rule", CampusCIDRs: []string{"edu.cn"}, USBShare: true, USBShareUUID: uuid}); err != nil {
		t.Fatal(err)
	}
	if res := h.applyUSBShare(settings{USBShare: true, USBShareUUID: uuid}); res["applied"] != true {
		t.Fatalf("apply = %v", res)
	}
	claimsPath := h.usbClaimsPath()
	var calls [][]string
	stubUSB(t, errors.New("adb 未找到"), func(_ context.Context, name string, args ...string) (string, error) {
		calls = append(calls, append([]string{name}, args...))
		return "", nil
	})
	h.clearUSBShare()
	if _, err := os.Stat(claimsPath); err != nil {
		t.Fatalf("claims must survive adb resolution failure: %v", err)
	}
	if len(calls) != 0 {
		t.Fatalf("no adb call expected when resolver fails, got %v", calls)
	}
}

func TestApplyUSBShareRollsBackWhenClaimCannotBePersisted(t *testing.T) {
	const uuid = "8f9c2f4e-1a2b-4c3d-9e8f-0a1b2c3d4e5f"
	var calls [][]string
	stubUSB(t, nil, func(_ context.Context, name string, args ...string) (string, error) {
		calls = append(calls, append([]string{name}, args...))
		if len(args) > 0 && args[0] == "devices" {
			return "List of devices attached\n3e6c7564\tdevice\n", nil
		}
		return "", nil
	})
	h := &helper{root: t.TempDir()}
	if err := os.MkdirAll(filepath.Join(h.root, "state"), 0o755); err != nil {
		t.Fatal(err)
	}
	// A directory at the claims path makes persistence fail deterministically.
	if err := os.Mkdir(filepath.Join(h.root, "state", usbClaimsFilename), 0o755); err != nil {
		t.Fatal(err)
	}
	result := h.applyUSBShare(settings{USBShare: true, USBShareUUID: uuid})
	if result["applied"] != false || result["reason"] != "failed" {
		t.Fatalf("claim persistence failure must fail apply: %v", result)
	}
	if msg, _ := result["error"].(string); !strings.Contains(msg, "映射记录") {
		t.Fatalf("error must mention the claim persistence failure: %v", result["error"])
	}
	joined := ""
	for _, c := range calls {
		joined += strings.Join(c, " ") + "\n"
	}
	// Pending-claim order: persistence is attempted before adb reverse, so a
	// failure must leave no mapping and no rollback round-trip behind.
	for _, banned := range []string{"reverse --no-rebind", "reverse --remove"} {
		if strings.Contains(joined, banned) {
			t.Fatalf("no reverse call may happen when the claim cannot be persisted, got:\n%s", joined)
		}
	}
	if info := h.usbShareInfo(settings{USBShare: true, USBShareUUID: uuid}); info["applied"] != false {
		t.Fatalf("failed apply must not be reported as applied: %v", info)
	}
}

type failingBodyReader struct{}

func (failingBodyReader) Read([]byte) (int, error) { return 0, errors.New("request body aborted") }

func TestSendUSBShareBodyReadErrorReturnsBadRequest(t *testing.T) {
	var calls [][]string
	stubUSB(t, nil, func(_ context.Context, name string, args ...string) (string, error) {
		calls = append(calls, append([]string{name}, args...))
		return "", nil
	})
	h := usbClashHelper(t, true)
	rec := httptest.NewRecorder()
	h.sendUSBShare(rec, httptest.NewRequest(http.MethodPost, "/api/v1/usb-share/send", failingBodyReader{}))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "请求体读取失败") {
		t.Fatalf("body must explain read failure: %s", rec.Body.String())
	}
	if len(calls) != 0 {
		t.Fatalf("failed body read must not touch adb: %v", calls)
	}
}

func TestSendUSBShareParsesBodyBeforeLifecycleLock(t *testing.T) {
	stubUSB(t, nil, nil)
	h := usbClashHelper(t, true)
	// Hold the lifecycle lock: malformed JSON must still return 400 (body
	// parsed before TryLock), not 409 (lock checked first).
	h.mu.Lock()
	rec := httptest.NewRecorder()
	h.sendUSBShare(rec, httptest.NewRequest(http.MethodPost, "/api/v1/usb-share/send", strings.NewReader(`{bad`)))
	h.mu.Unlock()
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400 from body validation before lock: %s", rec.Code, rec.Body.String())
	}
}

func TestApplyUSBShareRefusesForeignReverseMapping(t *testing.T) {
	const uuid = "8f9c2f4e-1a2b-4c3d-9e8f-0a1b2c3d4e5f"
	var calls [][]string
	stubUSB(t, nil, func(_ context.Context, name string, args ...string) (string, error) {
		calls = append(calls, append([]string{name}, args...))
		switch {
		case len(args) > 0 && args[0] == "devices":
			return "List of devices attached\n3e6c7564\tdevice\n", nil
		case len(args) > 3 && args[3] == "--list":
			return "tcp:17891 tcp:17891\n", nil
		default:
			return "", nil
		}
	})
	h := &helper{root: t.TempDir()}
	result := h.applyUSBShare(settings{USBShare: true, USBShareUUID: uuid})
	if result["applied"] != false || result["reason"] != "failed" {
		t.Fatalf("existing mapping must block apply: %v", result)
	}
	if msg, _ := result["error"].(string); !strings.Contains(msg, "已有 adb reverse 映射") {
		t.Fatalf("error must explain the port conflict: %v", result["error"])
	}
	for _, c := range calls {
		joined := strings.Join(c, " ")
		if strings.Contains(joined, "reverse tcp:17891") {
			t.Fatalf("must not overwrite the existing mapping: %v", calls)
		}
	}
}

func TestClearUSBShareDropsStaleClaimWithoutRemoving(t *testing.T) {
	var calls [][]string
	stubUSB(t, nil, func(_ context.Context, name string, args ...string) (string, error) {
		calls = append(calls, append([]string{name}, args...))
		switch {
		case len(args) > 0 && args[0] == "devices":
			return "List of devices attached\n3e6c7564\tdevice\n", nil
		case len(args) > 3 && args[3] == "--list":
			// The phone port now forwards somewhere else: a foreign mapping.
			return "tcp:17891 tcp:54321\n", nil
		case len(args) > 3 && args[3] == "--remove":
			t.Fatal("a mapping with a different destination must never be removed")
		}
		return "", nil
	})
	h := &helper{root: t.TempDir()}
	if err := os.MkdirAll(filepath.Join(h.root, "state"), 0o755); err != nil {
		t.Fatal(err)
	}
	claimsPath := h.usbClaimsPath()
	claim := []usbClaim{{Serial: "3e6c7564", Port: usbshare.Port, Dest: usbshare.Port}}
	data, err := json.MarshalIndent(claim, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := fsutil.WriteFileAtomic(claimsPath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	h.clearUSBShare()
	for _, c := range calls {
		if strings.Contains(strings.Join(c, " "), "--remove") {
			t.Fatalf("stale claim must not trigger a removal: %v", calls)
		}
	}
	if _, err := os.Stat(claimsPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stale claim must be dropped: err=%v", err)
	}
}

func TestClearUSBShareLeavesLegacyClaimMappingUntouched(t *testing.T) {
	var calls [][]string
	stubUSB(t, nil, func(_ context.Context, name string, args ...string) (string, error) {
		calls = append(calls, append([]string{name}, args...))
		switch {
		case len(args) > 0 && args[0] == "devices":
			return "List of devices attached\n3e6c7564\tdevice\n", nil
		case len(args) > 3 && args[3] == "--list":
			return "tcp:17891 tcp:17891\n", nil
		case len(args) > 3 && args[3] == "--remove":
			t.Fatal("a legacy claim without a recorded destination must never remove a mapping")
		}
		return "", nil
	})
	h := &helper{root: t.TempDir()}
	if err := os.MkdirAll(filepath.Join(h.root, "state"), 0o755); err != nil {
		t.Fatal(err)
	}
	claimsPath := h.usbClaimsPath()
	legacy := []usbClaim{{Serial: "3e6c7564", Port: usbshare.Port}}
	data, err := json.MarshalIndent(legacy, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := fsutil.WriteFileAtomic(claimsPath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	h.clearUSBShare()
	for _, c := range calls {
		if strings.Contains(strings.Join(c, " "), "--remove") {
			t.Fatalf("legacy claim must not trigger a removal: %v", calls)
		}
	}
	if _, err := os.Stat(claimsPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("legacy claim must be dropped: err=%v", err)
	}
}

func TestSettingsPUTRejectsUSBUUIDSwapWhileCoreRunning(t *testing.T) {
	const uuid = "8f9c2f4e-1a2b-4c3d-9e8f-0a1b2c3d4e5f"
	const swapped = "a75c5575-00bd-452c-9fa6-590f149cb1c5"
	h := &helper{root: t.TempDir()}
	if err := h.saveSettings(settings{Mode: "rule", CampusCIDRs: []string{"edu.cn"}, USBShare: true, USBShareUUID: uuid}); err != nil {
		t.Fatal(err)
	}
	// Point the pid file at this very process: mihomo.Status then reports the
	// core as running.
	if err := os.MkdirAll(filepath.Join(h.root, "state"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(h.root, "state", "mihomo.pid"), []byte(strconv.Itoa(os.Getpid())), 0o600); err != nil {
		t.Fatal(err)
	}
	body := `{"usbShareUuid":"` + swapped + `"}`
	rec := httptest.NewRecorder()
	h.settings(rec, httptest.NewRequest(http.MethodPut, "/api/v1/settings", strings.NewReader(body)))
	if rec.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409 while the core runs: %s", rec.Code, rec.Body.String())
	}
	stored, err := h.loadSettings()
	if err != nil {
		t.Fatal(err)
	}
	if stored.USBShareUUID != uuid {
		t.Fatalf("UUID must stay untouched on rejection, got %q", stored.USBShareUUID)
	}
	// Without a live core the same swap is accepted.
	if err := os.Remove(filepath.Join(h.root, "state", "mihomo.pid")); err != nil {
		t.Fatal(err)
	}
	rec = httptest.NewRecorder()
	h.settings(rec, httptest.NewRequest(http.MethodPut, "/api/v1/settings", strings.NewReader(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 without a running core: %s", rec.Code, rec.Body.String())
	}
	stored, err = h.loadSettings()
	if err != nil {
		t.Fatal(err)
	}
	if stored.USBShareUUID != swapped {
		t.Fatalf("UUID swap must land without a running core, got %q", stored.USBShareUUID)
	}
}

func TestSettingsPUTRejectsUSBUUIDSwapWhileLifecycleBusy(t *testing.T) {
	const uuid = "8f9c2f4e-1a2b-4c3d-9e8f-0a1b2c3d4e5f"
	h := &helper{root: t.TempDir()}
	if err := h.saveSettings(settings{Mode: "rule", CampusCIDRs: []string{"edu.cn"}, USBShare: true, USBShareUUID: uuid}); err != nil {
		t.Fatal(err)
	}
	h.mu.Lock() // simulate an in-flight start/stop
	rec := httptest.NewRecorder()
	h.settings(rec, httptest.NewRequest(http.MethodPut, "/api/v1/settings", strings.NewReader(`{"usbShareUuid":"a75c5575-00bd-452c-9fa6-590f149cb1c5"}`)))
	h.mu.Unlock()
	if rec.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409 while lifecycle is busy: %s", rec.Code, rec.Body.String())
	}
}

func TestApplyUSBShareReverseFailureRemovesPendingClaim(t *testing.T) {
	const uuid = "8f9c2f4e-1a2b-4c3d-9e8f-0a1b2c3d4e5f"
	var calls [][]string
	stubUSB(t, nil, func(_ context.Context, name string, args ...string) (string, error) {
		calls = append(calls, append([]string{name}, args...))
		switch {
		case len(args) > 0 && args[0] == "devices":
			return "List of devices attached\n3e6c7564\tdevice\n", nil
		case len(args) > 3 && args[3] == "--list":
			// A foreign mapping holds the phone port.
			return "tcp:17891 tcp:54321\n", nil
		}
		return "", nil
	})
	h := &helper{root: t.TempDir()}
	result := h.applyUSBShare(settings{USBShare: true, USBShareUUID: uuid})
	if result["applied"] != false {
		t.Fatalf("foreign mapping must block apply: %v", result)
	}
	claimsPath := h.usbClaimsPath()
	if _, err := os.Stat(claimsPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("pending claim must be removed when reverse fails: err=%v", err)
	}
	for _, c := range calls {
		if strings.Contains(strings.Join(c, " "), "--remove") {
			t.Fatalf("a foreign mapping must never be removed: %v", calls)
		}
	}
}
