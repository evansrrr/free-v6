package main

import (
	"bytes"
	"context"
	"encoding/json"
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
		case len(args) > 1 && args[0] == "reverse":
			return "17892\n", nil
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
	if got := strings.Join(calls[1], " "); got != "adb.exe reverse tcp:17892 tcp:19999" {
		t.Fatalf("reverse call = %q", got)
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

func TestClearUSBShareAlsoRemovesProfileReverse(t *testing.T) {
	var calls [][]string
	stubUSB(t, nil, func(_ context.Context, name string, args ...string) (string, error) {
		calls = append(calls, append([]string{name}, args...))
		return "", nil
	})
	h := &helper{root: t.TempDir()}
	if err := h.saveSettings(settings{Mode: "rule", CampusCIDRs: []string{"edu.cn"}, USBShare: true, USBShareUUID: clashTestUUID}); err != nil {
		t.Fatal(err)
	}
	h.clearUSBShare()
	var removes []string
	for _, c := range calls {
		if len(c) > 2 && c[2] == "--remove" {
			removes = append(removes, strings.Join(c, " "))
		}
	}
	if len(removes) != 2 || !strings.Contains(removes[0], "tcp:17891") || !strings.Contains(removes[1], "tcp:17892") {
		t.Fatalf("clear must remove both reverse ports, got %v", calls)
	}
}
