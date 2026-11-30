package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/yourname/freev6/internal/lifecycle"
	"github.com/yourname/freev6/internal/mihomo"
)

// stubStopSessionResult 把共用停止流程换成固定结果：真实实现会调 netsh 删路由，
// 在开发者机器上会碰到正在使用的网络。
func stubStopSessionResult(t *testing.T, result lifecycle.Result, stopErr error) {
	t.Helper()
	original := runStopSession
	runStopSession = func(context.Context, string) (lifecycle.Result, error) {
		return result, stopErr
	}
	t.Cleanup(func() { runStopSession = original })
}

func decodeResponse(t *testing.T, recorder *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var body map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatalf("response is not JSON: %v (%s)", err, recorder.Body.String())
	}
	return body
}

// 停止接口是"失败就断网"的路径：无会话时必须是 200 + running:false，
// 不能因为没什么可停就报错——前端靠这个字段切回"启动免流"。
func TestStopProxyOnACleanRootReturnsOK(t *testing.T) {
	stubStopSessionResult(t, lifecycle.Result{CoreExited: true}, nil)
	h := &helper{root: t.TempDir()}

	recorder := httptest.NewRecorder()
	h.stopProxy(recorder, httptest.NewRequest(http.MethodPost, "/api/v1/proxy/stop", nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", recorder.Code, recorder.Body.String())
	}
	body := decodeResponse(t, recorder)
	if body["running"] != false {
		t.Fatalf("running = %v, want false", body["running"])
	}
	for _, key := range []string{"restoreError", "restoreSkipped"} {
		if _, ok := body[key]; ok {
			t.Fatalf("%s must be absent on a clean stop, got %v", key, body[key])
		}
	}
}

// 热点还原失败不能把状态码变成非 2xx：前端会把"已停止"读成"还在运行"。
// 失败信息通过结构化字段回传，快照留给下次启动自愈。
func TestStopProxyKeeps200WhenHotspotRestoreFails(t *testing.T) {
	stubStopSessionResult(t, lifecycle.Result{RestoreErr: errors.New("热点还原失败")}, nil)
	h := &helper{root: t.TempDir()}

	recorder := httptest.NewRecorder()
	h.stopProxy(recorder, httptest.NewRequest(http.MethodPost, "/api/v1/proxy/stop", nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 even when the hotspot restore failed", recorder.Code)
	}
	body := decodeResponse(t, recorder)
	if body["restoreError"] != "热点还原失败" {
		t.Fatalf("restoreError = %v", body["restoreError"])
	}
}

// 核心停不下来是致命失败：必须 500，前端据此提示"仍在运行"。
func TestStopProxyReturns500WhenTheCoreWillNotStop(t *testing.T) {
	stubStopSessionResult(t, lifecycle.Result{}, errors.New("停止内核超时"))
	h := &helper{root: t.TempDir()}

	recorder := httptest.NewRecorder()
	h.stopProxy(recorder, httptest.NewRequest(http.MethodPost, "/api/v1/proxy/stop", nil))
	if recorder.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", recorder.Code)
	}
	body := decodeResponse(t, recorder)
	if !strings.Contains(body["error"].(string), "停止内核超时") {
		t.Fatalf("error = %v", body["error"])
	}
}

func TestStopProxyRejectsNonPost(t *testing.T) {
	h := &helper{root: t.TempDir()}
	recorder := httptest.NewRecorder()
	h.stopProxy(recorder, httptest.NewRequest(http.MethodGet, "/api/v1/proxy/stop", nil))
	if recorder.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want 405", recorder.Code)
	}
	if body := decodeResponse(t, recorder); body["error"] != "不支持的请求方法" {
		t.Fatalf("error = %v", body["error"])
	}
}

func stubCoreUpdate(t *testing.T, check mihomo.UpdateCheck, err error) {
	t.Helper()
	original := checkCoreUpdate
	checkCoreUpdate = func(string, bool) (mihomo.UpdateCheck, error) { return check, err }
	t.Cleanup(func() { checkCoreUpdate = original })
}

// /runtime/check 的字段是前端内核行的输入：字段名或 ok 语义变了，UI 会静默
// 显示成"已是最新"。
func TestRuntimeCheckReportsAnAvailableUpdate(t *testing.T) {
	stubCoreUpdate(t, mihomo.UpdateCheck{
		Installed:  "core-v0.3.0",
		Latest:     "core-v0.4.0",
		Available:  true,
		MinApp:     "0.5.6",
		MaxApp:     "0.5.7",
		DownloadMB: 12,
	}, nil)
	h := &helper{root: t.TempDir()}

	recorder := httptest.NewRecorder()
	h.runtimeCheck(recorder, httptest.NewRequest(http.MethodGet, "/api/v1/runtime/check", nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d", recorder.Code)
	}
	body := decodeResponse(t, recorder)
	if body["ok"] != true || body["available"] != true || body["latest"] != "core-v0.4.0" {
		t.Fatalf("unexpected body: %v", body)
	}
	if body["maxApp"] != "0.5.7" {
		t.Fatalf("maxApp = %v", body["maxApp"])
	}
}

// 清单拉不到不是致命错误：接口仍要 200，前端据此显示"检查失败"而不是"已是最新"。
func TestRuntimeCheckSurvivesManifestFailure(t *testing.T) {
	stubCoreUpdate(t, mihomo.UpdateCheck{}, errors.New("获取内核清单失败: 镜像不可用"))
	h := &helper{root: t.TempDir()}

	recorder := httptest.NewRecorder()
	h.runtimeCheck(recorder, httptest.NewRequest(http.MethodGet, "/api/v1/runtime/check", nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", recorder.Code)
	}
	body := decodeResponse(t, recorder)
	if body["ok"] != false {
		t.Fatalf("ok = %v, want false", body["ok"])
	}
	if !strings.Contains(body["error"].(string), "镜像不可用") {
		t.Fatalf("error = %v", body["error"])
	}
}
