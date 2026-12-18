package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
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
	stubUSB(t, nil, func(_ context.Context, name string, args ...string) (string, error) {
		calls = append(calls, append([]string{name}, args...))
		switch {
		case len(args) > 0 && args[0] == "devices":
			return "List of devices attached\n3e6c7564\tdevice\n", nil
		case len(args) > 3 && args[0] == "-s" && args[2] == "reverse":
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
	if len(calls) != 3 {
		t.Fatalf("expected devices + reverse + am start, got %v", calls)
	}
	if got := strings.Join(calls[1], " "); got != "adb.exe -s 3e6c7564 reverse tcp:17892 tcp:19999" {
		t.Fatalf("reverse call = %q", got)
	}
	if got := strings.Join(calls[2], " "); !strings.Contains(got, "-s 3e6c7564 shell") {
		t.Fatalf("deep link must target the selected device: %q", got)
	}
	joined := strings.Join(calls[2], " ")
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

func TestClearUSBShareAlsoRemovesProfileReverse(t *testing.T) {
	var calls [][]string
	stubUSB(t, nil, func(_ context.Context, name string, args ...string) (string, error) {
		calls = append(calls, append([]string{name}, args...))
		if len(args) > 0 && args[0] == "devices" {
			return "List of devices attached\n3e6c7564\tdevice\n", nil
		}
		return "", nil
	})
	h := &helper{root: t.TempDir()}
	if err := h.saveSettings(settings{Mode: "rule", CampusCIDRs: []string{"edu.cn"}, USBShare: true, USBShareUUID: clashTestUUID}); err != nil {
		t.Fatal(err)
	}
	h.clearUSBShare()
	var removes []string
	for _, c := range calls {
		if len(c) > 4 && c[4] == "--remove" {
			removes = append(removes, strings.Join(c, " "))
		}
	}
	if len(removes) != 2 || !strings.Contains(removes[0], "tcp:17891") || !strings.Contains(removes[1], "tcp:17892") {
		t.Fatalf("clear must remove both reverse ports, got %v", calls)
	}
	for _, r := range removes {
		if !strings.Contains(r, "-s 3e6c7564") {
			t.Fatalf("cleanup must target the device serial, got %q", r)
		}
	}
}

// Regression: FlClash send creates the 17892 reverse mapping even when the
// main tunnel was never applied (proxy not running / apply failed). Disabling
// USB share before stopping must still clean 17892 instead of returning early.
func TestClearUSBShareCleansProfileReverseWithoutAppliedTunnel(t *testing.T) {
	t.Setenv("FREEV6_API_PORT", "19999")
	var calls [][]string
	stubUSB(t, nil, func(_ context.Context, name string, args ...string) (string, error) {
		calls = append(calls, append([]string{name}, args...))
		switch {
		case len(args) > 0 && args[0] == "devices":
			return "List of devices attached\n3e6c7564\tdevice\n", nil
		case len(args) > 3 && args[0] == "-s" && args[2] == "reverse":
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
		if strings.Contains(joined, "-s 3e6c7564 reverse --remove tcp:17892") {
			foundProfileRemove = true
		}
	}
	if !foundProfileRemove {
		t.Fatalf("profile reverse mapping must be removed even when the main tunnel was never applied and USB share is now disabled, got %v", calls)
	}
}
