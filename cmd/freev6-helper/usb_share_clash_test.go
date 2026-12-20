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
	"strings"
	"testing"

	"github.com/yourname/freev6/internal/usbshare"
)

const clashTestUUID = "8f9c2f4e-1a2b-4c3d-9e8f-0a1b2c3d4e5f"

func usbClashHelper(t *testing.T, enabled bool) *helper {
	t.Helper()
	h := &helper{root: t.TempDir()}
	if enabled {
		if err := h.saveSettings(settings{Mode: "rule", CampusCIDRs: []string{"edu.cn"}, USBShare: true, USBShareUUID: clashTestUUID}); err != nil {
			t.Fatal(err)
		}
	}
	return h
}

func TestUSBClashProfileServesYAMLWithKey(t *testing.T) {
	h := usbClashHelper(t, true)
	rec := httptest.NewRecorder()
	h.usbClashProfile(rec, httptest.NewRequest(http.MethodGet, "/api/v1/usb-share/clash.yaml?key="+clashTestUUID, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "yaml") {
		t.Fatalf("Content-Type = %q", ct)
	}
	body := rec.Body.String()
	for _, want := range []string{"type: vless", "server: 127.0.0.1", "port: 17891", "uuid: " + clashTestUUID, "MATCH,FreeV6"} {
		if !strings.Contains(body, want) {
			t.Fatalf("profile body missing %q:\n%s", want, body)
		}
	}
}

func TestUSBClashProfileRejectsBadKeyOrDisabled(t *testing.T) {
	enabled := usbClashHelper(t, true)
	for _, target := range []string{
		"/api/v1/usb-share/clash.yaml",
		"/api/v1/usb-share/clash.yaml?key=wrong",
		"/api/v1/usb-share/clash.yaml?key=" + strings.ToUpper(clashTestUUID),
	} {
		rec := httptest.NewRecorder()
		enabled.usbClashProfile(rec, httptest.NewRequest(http.MethodGet, target, nil))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("%s: status = %d, want 404 (body %s)", target, rec.Code, rec.Body.String())
		}
	}
	disabled := usbClashHelper(t, false)
	rec := httptest.NewRecorder()
	disabled.usbClashProfile(rec, httptest.NewRequest(http.MethodGet, "/api/v1/usb-share/clash.yaml?key="+clashTestUUID, nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("disabled status = %d, want 404", rec.Code)
	}
	rec = httptest.NewRecorder()
	enabled.usbClashProfile(rec, httptest.NewRequest(http.MethodPost, "/api/v1/usb-share/clash.yaml?key="+clashTestUUID, nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST status = %d, want 405", rec.Code)
	}
}

func TestSendUSBShareFlClashDeepLink(t *testing.T) {
	t.Setenv("FREEV6_API_PORT", "19999")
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
			live = "tcp:17892 tcp:19999\n"
			return "", nil
		case len(args) > 3 && args[3] == "--remove":
			live = ""
			return "", nil
		default:
			return "Starting: Intent { act=android.intent.action.VIEW }\n", nil
		}
	})
	h := usbClashHelper(t, true)
	rec := httptest.NewRecorder()
	h.sendUSBShare(rec, httptest.NewRequest(http.MethodPost, "/api/v1/usb-share/send", bytes.NewReader([]byte(`{"client":"flclash"}`))))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body["sent"] != true || body["client"] != "flclash" {
		t.Fatalf("response = %v", body)
	}
	if body["profileUrl"] != usbshare.ProfileURL(clashTestUUID) {
		t.Fatalf("profileUrl = %v, want %s", body["profileUrl"], usbshare.ProfileURL(clashTestUUID))
	}
	if len(calls) != 4 {
		t.Fatalf("expected devices + reverse list + reverse + am start, got %v", calls)
	}
	if got := strings.Join(calls[1], " "); got != "adb.exe -s 3e6c7564 reverse --list" {
		t.Fatalf("reverse list call = %q", got)
	}
	if got := strings.Join(calls[2], " "); got != "adb.exe -s 3e6c7564 reverse --no-rebind tcp:17892 tcp:19999" {
		t.Fatalf("reverse call = %q", got)
	}
	if got := strings.Join(calls[3], " "); !strings.Contains(got, "-s 3e6c7564 shell") {
		t.Fatalf("deep link must target the selected device: %q", got)
	}
	joined := strings.Join(calls[3], " ")
	if !strings.Contains(joined, "clash://install-config?url=") || !strings.Contains(joined, "-p com.follow.clash") {
		t.Fatalf("am start call = %q", joined)
	}
	if !strings.Contains(joined, "17892") || !strings.Contains(joined, "clash.yaml") {
		t.Fatalf("deep link must carry the profile URL, got %q", joined)
	}
}

func TestSendUSBShareRejectsUnknownClient(t *testing.T) {
	stubUSB(t, nil, nil)
	h := usbClashHelper(t, true)
	rec := httptest.NewRecorder()
	h.sendUSBShare(rec, httptest.NewRequest(http.MethodPost, "/api/v1/usb-share/send", bytes.NewReader([]byte(`{"client":"other"}`))))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400: %s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	h.sendUSBShare(rec, httptest.NewRequest(http.MethodPost, "/api/v1/usb-share/send", bytes.NewReader([]byte(`{bad`))))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("bad JSON status = %d, want 400", rec.Code)
	}
}

// Official bearer gate: the profile path is GET-exempt (own key check), but
// POST to it and every other path still require the token.
func TestRequireAuthPublicProfilePathGetOnly(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/usb-share/clash.yaml", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("/api/v1/ping", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) })
	handler := guardLocalOnly(requireAuth("token", mux, "/api/v1/usb-share/clash.yaml"))

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, newLoopbackRequest(http.MethodGet, "/api/v1/usb-share/clash.yaml?key=x"))
	if rec.Code != http.StatusOK {
		t.Fatalf("public GET without token = %d, want 200", rec.Code)
	}
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, newLoopbackRequest(http.MethodPost, "/api/v1/usb-share/clash.yaml"))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("public path POST without token = %d, want 401", rec.Code)
	}
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, newLoopbackRequest(http.MethodGet, "/api/v1/ping"))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("other path without token = %d, want 401", rec.Code)
	}
}

// USB 重新枚举 / adb server 重启时第一次 `adb devices` 会 exit 1 且无输出：
// 必须重试（重试前 adb start-server），而不是直接报“adb 设备检测失败”。
func TestApplyUSBShareRetriesTransientADBFailure(t *testing.T) {
	var calls [][]string
	deviceAttempts := 0
	stubUSB(t, nil, func(_ context.Context, name string, args ...string) (string, error) {
		calls = append(calls, append([]string{name}, args...))
		switch {
		case len(args) > 0 && args[0] == "devices":
			deviceAttempts++
			if deviceAttempts == 1 {
				return "", errors.New("exit status 1")
			}
			return "List of devices attached\n3e6c7564\tdevice\n", nil
		case len(args) > 0 && args[0] == "start-server":
			return "* daemon not running; starting now at tcp:5037\n", nil
		default:
			return "17891\n", nil
		}
	})
	h := &helper{root: t.TempDir()}
	result := h.applyUSBShare(settings{USBShare: true, USBShareUUID: clashTestUUID})
	if result["applied"] != true {
		t.Fatalf("transient adb failure must be retried, got %v", result)
	}
	sawStartServer := false
	for _, c := range calls {
		if len(c) > 1 && c[1] == "start-server" {
			sawStartServer = true
		}
	}
	if !sawStartServer || deviceAttempts != 2 {
		t.Fatalf("expected start-server then a second devices attempt, got attempts=%d calls=%v", deviceAttempts, calls)
	}
}

// Without any mapping created by this helper there is nothing it owns, so
// stopping must not touch any phone (another phone may have its own 17891 /
// 17892 reverse mappings).
func TestClearUSBShareWithoutTrackedMappingsTouchesNoDevice(t *testing.T) {
	var calls [][]string
	stubUSB(t, nil, func(_ context.Context, name string, args ...string) (string, error) {
		calls = append(calls, append([]string{name}, args...))
		return "List of devices attached\n3e6c7564\tdevice\notherphone\tdevice\n", nil
	})
	h := &helper{root: t.TempDir()}
	if err := h.saveSettings(settings{Mode: "rule", CampusCIDRs: []string{"edu.cn"}, USBShare: true, USBShareUUID: clashTestUUID}); err != nil {
		t.Fatal(err)
	}
	h.clearUSBShare()
	if len(calls) != 0 {
		t.Fatalf("cleanup without tracked mappings must not run adb, got %v", calls)
	}
}

// Regression: FlClash send creates the 17892 reverse mapping even when the
// main tunnel was never applied (proxy not running / apply failed). Disabling
// USB share before stopping must still clean 17892 instead of returning early.
func TestClearUSBShareCleansProfileReverseWithoutAppliedTunnel(t *testing.T) {
	t.Setenv("FREEV6_API_PORT", "19999")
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
			if strings.Contains(strings.Join(args, " "), "tcp:17891") {
				live += "tcp:17891 tcp:17891\n"
			} else {
				live += "tcp:17892 tcp:19999\n"
			}
			return "", nil
		case len(args) > 3 && args[3] == "--remove":
			if strings.Contains(strings.Join(args, " "), "tcp:17891") {
				live = strings.Replace(live, "tcp:17891 tcp:17891\n", "", 1)
			} else {
				live = strings.Replace(live, "tcp:17892 tcp:19999\n", "", 1)
			}
			return "", nil
		default:
			return "Starting: Intent { act=android.intent.action.VIEW }\n", nil
		}
	})
	h := usbClashHelper(t, true)
	rec := httptest.NewRecorder()
	h.sendUSBShare(rec, httptest.NewRequest(http.MethodPost, "/api/v1/usb-share/send", bytes.NewReader([]byte(`{"client":"flclash"}`))))
	if rec.Code != http.StatusOK {
		t.Fatalf("flclash send = %d: %s", rec.Code, rec.Body.String())
	}
	// Proxy never started here: applied is false. User disables USB share
	// before stop, so clearUSBShare must still act on the tracked profile port.
	if err := h.saveSettings(settings{Mode: "rule", CampusCIDRs: []string{"edu.cn"}, USBShare: false, USBShareUUID: clashTestUUID}); err != nil {
		t.Fatal(err)
	}
	calls = nil
	h.clearUSBShare()
	foundProfileRemove := false
	for _, c := range calls {
		joined := strings.Join(c, " ")
		if strings.Contains(joined, "reverse --remove tcp:17891") {
			t.Fatalf("main tunnel was never applied; must not remove its port: %v", calls)
		}
		if strings.Contains(joined, "-s 3e6c7564 reverse --remove tcp:17892") {
			foundProfileRemove = true
		}
	}
	if !foundProfileRemove {
		t.Fatalf("profile reverse mapping must be removed even when the main tunnel was never applied and USB share is now disabled, got %v", calls)
	}
}

func TestSendUSBShareRejectsWhileLifecycleBusy(t *testing.T) {
	var calls [][]string
	stubUSB(t, nil, func(_ context.Context, name string, args ...string) (string, error) {
		calls = append(calls, append([]string{name}, args...))
		return "List of devices attached\n3e6c7564\tdevice\n", nil
	})
	h := usbClashHelper(t, true)
	// Simulate an in-flight start/stop holding the session lifecycle lock.
	h.mu.Lock()
	rec := httptest.NewRecorder()
	h.sendUSBShare(rec, httptest.NewRequest(http.MethodPost, "/api/v1/usb-share/send", bytes.NewReader([]byte(`{"client":"flclash"}`))))
	h.mu.Unlock()
	if rec.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409 while lifecycle is busy: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "正在启动或停止") {
		t.Fatalf("body must explain the busy lifecycle: %s", rec.Body.String())
	}
	if len(calls) != 0 {
		t.Fatalf("no adb call may run while lifecycle is busy, got %v", calls)
	}
}

// FlClash can be sent before the proxy starts; a later applyUSBShare must not
// forget the tracked 17892 mapping, and stop must clean both owned ports.
func TestProfileReverseSurvivesApplyAndCleansBothPorts(t *testing.T) {
	t.Setenv("FREEV6_API_PORT", "19999")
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
			if strings.Contains(strings.Join(args, " "), "tcp:17891") {
				live += "tcp:17891 tcp:17891\n"
			} else {
				live += "tcp:17892 tcp:19999\n"
			}
			return "", nil
		case len(args) > 3 && args[3] == "--remove":
			if strings.Contains(strings.Join(args, " "), "tcp:17891") {
				live = strings.Replace(live, "tcp:17891 tcp:17891\n", "", 1)
			} else {
				live = strings.Replace(live, "tcp:17892 tcp:19999\n", "", 1)
			}
			return "", nil
		}
		return "", nil
	})
	h := usbClashHelper(t, true)
	rec := httptest.NewRecorder()
	h.sendUSBShare(rec, httptest.NewRequest(http.MethodPost, "/api/v1/usb-share/send", bytes.NewReader([]byte(`{"client":"flclash"}`))))
	if rec.Code != http.StatusOK {
		t.Fatalf("flclash send = %d: %s", rec.Code, rec.Body.String())
	}
	result := h.applyUSBShare(settings{USBShare: true, USBShareUUID: clashTestUUID})
	if result["applied"] != true {
		t.Fatalf("apply = %v", result)
	}
	calls = nil
	h.clearUSBShare()
	var removed []string
	for _, c := range calls {
		removed = append(removed, strings.Join(c, " "))
	}
	joined := strings.Join(removed, "\n")
	for _, want := range []string{
		"adb.exe -s 3e6c7564 reverse --remove tcp:17891",
		"adb.exe -s 3e6c7564 reverse --remove tcp:17892",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("cleanup must remove %q, got:\n%s", want, joined)
		}
	}
}

func TestSendUSBShareRejectsAfterShutdownStarted(t *testing.T) {
	var calls [][]string
	stubUSB(t, nil, func(_ context.Context, name string, args ...string) (string, error) {
		calls = append(calls, append([]string{name}, args...))
		return "List of devices attached\n3e6c7564\tdevice\n", nil
	})
	h := usbClashHelper(t, true)
	shutdownState.mu.Lock()
	old := shutdownState.done
	shutdownState.done = true
	shutdownState.mu.Unlock()
	defer func() {
		shutdownState.mu.Lock()
		shutdownState.done = old
		shutdownState.mu.Unlock()
	}()
	rec := httptest.NewRecorder()
	h.sendUSBShare(rec, httptest.NewRequest(http.MethodPost, "/api/v1/usb-share/send", bytes.NewReader([]byte(`{"client":"flclash"}`))))
	if rec.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409 after shutdown began: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "退出") {
		t.Fatalf("body must explain the shutdown state: %s", rec.Body.String())
	}
	if len(calls) != 0 {
		t.Fatalf("no adb call may run after shutdown began, got %v", calls)
	}
}

func TestUSBClashProfileNormalizesPaddedUUID(t *testing.T) {
	h := &helper{root: t.TempDir()}
	if err := h.saveSettings(settings{Mode: "rule", CampusCIDRs: []string{"edu.cn"}, USBShare: true, USBShareUUID: "\n  " + clashTestUUID + "  "}); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	h.usbClashProfile(rec, httptest.NewRequest(http.MethodGet, "/api/v1/usb-share/clash.yaml?key="+clashTestUUID, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "uuid: "+clashTestUUID+"\n") {
		t.Fatalf("profile must use trimmed uuid:\n%s", rec.Body.String())
	}
}

func TestSendUSBShareFlClashRollsBackWhenClaimCannotBePersisted(t *testing.T) {
	t.Setenv("FREEV6_API_PORT", "19999")
	var calls [][]string
	stubUSB(t, nil, func(_ context.Context, name string, args ...string) (string, error) {
		calls = append(calls, append([]string{name}, args...))
		if len(args) > 0 && args[0] == "devices" {
			return "List of devices attached\n3e6c7564\tdevice\n", nil
		}
		return "", nil
	})
	h := usbClashHelper(t, true)
	if err := os.MkdirAll(filepath.Join(h.root, "state"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(h.root, "state", usbClaimsFilename), 0o755); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	h.sendUSBShare(rec, httptest.NewRequest(http.MethodPost, "/api/v1/usb-share/send", bytes.NewReader([]byte(`{"client":"flclash"}`))))
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "映射记录") {
		t.Fatalf("body must mention claim persistence failure: %s", rec.Body.String())
	}
	joined := ""
	for _, c := range calls {
		joined += strings.Join(c, " ") + "\n"
	}
	// Pending-claim order: persistence is attempted before adb reverse, so a
	// failure must leave no mapping and no rollback round-trip behind.
	for _, banned := range []string{"reverse --no-rebind", "reverse --remove", "am start"} {
		if strings.Contains(joined, banned) {
			t.Fatalf("no reverse/deep-link call may happen when the claim cannot be persisted, got:\n%s", joined)
		}
	}
}

// After the reserved API port could not be bound and the helper fell back to
// an OS-assigned port, FlClash's adb reverse must target that actual port, not
// the unavailable reserved port parsed from FREEV6_API_PORT.
func TestHelperAPIPortPrefersTheActualBoundPort(t *testing.T) {
	t.Setenv("FREEV6_API_PORT", "19999")
	h := &helper{}
	if got := h.helperAPIPort(); got != 19999 {
		t.Fatalf("without a bound listener, configured port expected: got %d", got)
	}
	h.apiPort = 54321
	if got := h.helperAPIPort(); got != 54321 {
		t.Fatalf("actual bound port must win over FREEV6_API_PORT: got %d", got)
	}
	t.Setenv("FREEV6_API_PORT", "not-a-port")
	unbound := &helper{}
	if got := unbound.helperAPIPort(); got != 13335 {
		t.Fatalf("invalid configured port must default to 13335: got %d", got)
	}
}

func TestSendUSBShareFlClashUsesActualFallbackPort(t *testing.T) {
	t.Setenv("FREEV6_API_PORT", "19999")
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
			live = "tcp:17892 tcp:54321\n"
			return "", nil
		case len(args) > 3 && args[3] == "--remove":
			live = ""
			return "", nil
		default:
			return "Starting: Intent { act=android.intent.action.VIEW }\n", nil
		}
	})
	h := usbClashHelper(t, true)
	h.apiPort = 54321 // what main sets from listener.Addr() after bind fallback
	rec := httptest.NewRecorder()
	h.sendUSBShare(rec, httptest.NewRequest(http.MethodPost, "/api/v1/usb-share/send", bytes.NewReader([]byte(`{"client":"flclash"}`))))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	if len(calls) < 3 {
		t.Fatalf("expected devices + reverse list + reverse, got %v", calls)
	}
	if got := strings.Join(calls[2], " "); got != "adb.exe -s 3e6c7564 reverse --no-rebind tcp:17892 tcp:54321" {
		t.Fatalf("reverse must target the actual bound port, got %q", got)
	}
	for _, call := range calls {
		if strings.Contains(strings.Join(call, " "), "19999") {
			t.Fatalf("reserved unavailable port leaked into adb call: %v", call)
		}
	}
	result := map[string]any{}
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result["sent"] != true {
		t.Fatalf("response = %v", result)
	}
}
