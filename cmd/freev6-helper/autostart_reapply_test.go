package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// stubAutoStart swaps the side-effect injectables for one test so nothing can
// touch the real Task Scheduler entry, Run key or StartupApproved state.
func stubAutoStart(t *testing.T, apply func(string) error, remove func() error) {
	t.Helper()
	originalApply, originalRemove := applyAutoStart, removeAutoStart
	originalUpToDate := autoStartUpToDate
	applyAutoStart = apply
	removeAutoStart = remove
	// Deterministic: real autostart state on a developer machine must not make
	// the startup replay skip apply in unrelated tests.
	autoStartUpToDate = func(string) bool { return false }
	t.Cleanup(func() {
		applyAutoStart = originalApply
		removeAutoStart = originalRemove
		autoStartUpToDate = originalUpToDate
	})
}

// stubSettingsPutWaitHook replaces the wait-boundary hook for one test and
// restores it after the test's goroutines have been joined.
func stubSettingsPutWaitHook(t *testing.T, hook func()) {
	t.Helper()
	original := settingsPutWaitHook
	settingsPutWaitHook = hook
	t.Cleanup(func() { settingsPutWaitHook = original })
}

func writeAutoStartSettings(t *testing.T, h *helper, autoStart bool) {
	t.Helper()
	s := defaultSettings()
	s.AutoStart = autoStart
	if err := h.saveSettings(s); err != nil {
		t.Fatal(err)
	}
}

// waitReplayReleased waits until the background replay has left settingsPutMu
// (so a test never restores the injected functions while its goroutine runs).
func waitReplayReleased(t *testing.T, h *helper) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !h.settingsPutMu.TryLock() {
		if time.Now().After(deadline) {
			t.Fatal("background autostart replay did not release settingsPutMu")
		}
		time.Sleep(5 * time.Millisecond)
	}
	h.settingsPutMu.Unlock()
}

// The startup replay must be scheduled in the background: with schtasks taking
// seconds the caller (main, right before Serve) has to return immediately and
// the replay must still reach applyAutoStart with this helper's root.
func TestStartAutoStartReapplyReturnsImmediately(t *testing.T) {
	entered := make(chan string, 1)
	release := make(chan struct{})
	var removeCalls atomic.Int32
	stubAutoStart(t, func(root string) error {
		entered <- root
		<-release
		return nil
	}, func() error {
		removeCalls.Add(1)
		return nil
	})
	h := &helper{root: t.TempDir()}
	writeAutoStartSettings(t, h, true)

	started := time.Now()
	h.startAutoStartReapply()
	if elapsed := time.Since(started); elapsed > 200*time.Millisecond {
		t.Fatalf("startAutoStartReapply blocked for %v; schtasks must run in the background", elapsed)
	}
	select {
	case root := <-entered:
		if root != h.root {
			t.Fatalf("replay applied autostart for root %q, want %q", root, h.root)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("background replay never reached applyAutoStart")
	}
	close(release)
	waitReplayReleased(t, h)
	if got := removeCalls.Load(); got != 0 {
		t.Fatalf("replay called removeAutoStart %d times, want 0", got)
	}
}

// waitAutoStartReplay closes the gate for new replays and joins the in-flight
// one before returning, so shutdown cannot exit between task creation and the
// Run-marker write.
func TestWaitAutoStartReplayJoinsInFlightReplay(t *testing.T) {
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	var applyCalls atomic.Int32
	stubAutoStart(t, func(string) error {
		applyCalls.Add(1)
		entered <- struct{}{}
		<-release
		return nil
	}, func() error { return nil })
	h := &helper{root: t.TempDir()}
	writeAutoStartSettings(t, h, true)

	h.startAutoStartReapply()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("replay never entered applyAutoStart")
	}
	joined := make(chan struct{})
	go func() {
		h.waitAutoStartReplay(2 * time.Second)
		close(joined)
	}()
	select {
	case <-joined:
		t.Fatal("waitAutoStartReplay returned while the replay was still applying autostart")
	case <-time.After(100 * time.Millisecond):
	}
	close(release)
	select {
	case <-joined:
	case <-time.After(2 * time.Second):
		t.Fatal("waitAutoStartReplay did not return after the replay finished")
	}
	if got := applyCalls.Load(); got != 1 {
		t.Fatalf("applyAutoStart called %d times, want 1", got)
	}
	// Gate stays closed: a later scheduling attempt must not start a new replay.
	h.startAutoStartReapply()
	time.Sleep(50 * time.Millisecond)
	if got := applyCalls.Load(); got != 1 {
		t.Fatalf("replay restarted after waitAutoStartReplay closed the gate: calls=%d", got)
	}
}

// 任务与 Run 标记已经指向当前安装时，启动重放不应再拉起 schtasks/reg 子进程。
func TestStartupReplaySkipsWhenAutostartAlreadyCurrent(t *testing.T) {
	called := make(chan struct{}, 1)
	stubAutoStart(t, func(string) error {
		called <- struct{}{}
		return nil
	}, func() error { return nil })
	autoStartUpToDate = func(string) bool { return true }

	h := &helper{root: t.TempDir()}
	writeAutoStartSettings(t, h, true)
	h.reapplyAutoStartOnStartup()
	select {
	case <-called:
		t.Fatal("replay must not call applyAutoStart when autostart is already current")
	default:
	}
}

// Empty settings (first launch) or autoStart=false must not spawn schtasks work.
func TestStartupReplaySkipsWhenAutoStartOffOrMissing(t *testing.T) {
	called := make(chan struct{}, 1)
	stubAutoStart(t, func(string) error {
		called <- struct{}{}
		return nil
	}, func() error { return nil })

	for _, tc := range []struct {
		name  string
		write bool
	}{
		{"autoStart off", true},
		{"settings missing", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := &helper{root: t.TempDir()}
			if tc.write {
				writeAutoStartSettings(t, h, false)
			}
			h.reapplyAutoStartOnStartup()
			select {
			case <-called:
				t.Fatal("replay must not apply autostart when the switch is off")
			default:
			}
		})
	}
}

// main decides to schedule from a settings snapshot taken before listen; if the
// user turns autostart off before the replay acquires settingsPutMu, the replay
// must re-read the flag and skip instead of turning the task back on.
func TestStartupReplayRechecksAutoStartUnderLock(t *testing.T) {
	called := make(chan struct{}, 1)
	stubAutoStart(t, func(string) error {
		called <- struct{}{}
		return nil
	}, func() error { return nil })
	waiting := make(chan struct{}, 1)
	stubSettingsPutWaitHook(t, func() { waiting <- struct{}{} })
	h := &helper{root: t.TempDir()}
	writeAutoStartSettings(t, h, true)

	h.settingsPutMu.Lock()
	done := make(chan struct{})
	go func() {
		h.reapplyAutoStartOnStartup()
		close(done)
	}()
	// Wait until the replay has reached the settingsPutMu boundary; this test
	// still holds the lock, so it can only read settings after the switch below
	// is persisted and the lock is released.
	select {
	case <-waiting:
	case <-time.After(2 * time.Second):
		t.Fatal("replay did not reach the settingsPutMu wait boundary")
	}
	writeAutoStartSettings(t, h, false)
	h.settingsPutMu.Unlock()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("replay did not finish after settingsPutMu was released")
	}
	select {
	case <-called:
		t.Fatal("replay applied autostart although the switch was turned off before it got the lock")
	default:
	}
}

// PUT /settings writes autostart under settingsPutMu; the startup replay holds
// the same lock while running schtasks/reg, whose budget exceeds the frontend's
// 10s /settings deadline. Interactive saves must answer an explicit busy result
// promptly instead of queueing behind the replay and possibly committing after
// the client has already timed out; a retry after the replay finishes succeeds.
func TestSettingsPutReturnsBusyWhileStartupReplayHoldsLock(t *testing.T) {
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	var applyCalls atomic.Int32
	stubAutoStart(t, func(string) error {
		applyCalls.Add(1)
		entered <- struct{}{}
		<-release
		return nil
	}, func() error { return nil })
	h := &helper{root: t.TempDir()}
	writeAutoStartSettings(t, h, true)

	replayDone := make(chan struct{})
	go func() {
		h.reapplyAutoStartOnStartup()
		close(replayDone)
	}()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("replay never entered applyAutoStart")
	}

	body := `{"mode":"global","campusCidrs":["edu.cn"],"autoStart":true}`
	started := time.Now()
	rec := httptest.NewRecorder()
	h.settings(rec, httptest.NewRequest(http.MethodPut, "/api/v1/settings", strings.NewReader(body)))
	if elapsed := time.Since(started); elapsed > time.Second {
		t.Fatalf("settings PUT took %v behind the replay; it must answer busy before the client deadline", elapsed)
	}
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("settings PUT status = %d, want 503: %s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Retry-After"); got != "1" {
		t.Fatalf("Retry-After = %q, want 1", got)
	}
	var busy map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &busy); err != nil {
		t.Fatal(err)
	}
	if busy["code"] != "autostart-busy" || busy["error"] != "正在应用开机自启设置，请稍后重试" {
		t.Fatalf("busy payload = %v", busy)
	}
	if got := applyCalls.Load(); got != 1 {
		t.Fatalf("applyAutoStart called %d times while busy, want exactly the replay call", got)
	}
	if stored, err := h.loadSettings(); err != nil || stored.Mode != "rule" {
		t.Fatalf("busy PUT must not change settings: stored=%+v err=%v", stored, err)
	}

	close(release)
	<-replayDone
	// The replay is finished and settingsPutMu is released: the retry must
	// acquire the lock normally and persist the requested changes.
	rec = httptest.NewRecorder()
	h.settings(rec, httptest.NewRequest(http.MethodPut, "/api/v1/settings", strings.NewReader(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("retry status = %d: %s", rec.Code, rec.Body.String())
	}
	if got := applyCalls.Load(); got != 1 {
		t.Fatalf("applyAutoStart called %d times in total, want only the replay call", got)
	}
	loaded, err := h.loadSettings()
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Mode != "global" || !loaded.AutoStart {
		t.Fatalf("retry was lost: %+v", loaded)
	}
}

// resetSettings shares settingsPutMu with the startup replay so a reset cannot
// delete the task while the replay is still creating it. While the replay holds
// the lock (or is queued for it) reset must answer 503 autostart-busy promptly
// without removing autostart, and a later retry must perform the reset.
func TestResetReturnsBusyWhileStartupReplayHoldsLock(t *testing.T) {
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	var removeCalls atomic.Int32
	stubAutoStart(t, func(string) error {
		entered <- struct{}{}
		<-release
		return nil
	}, func() error {
		removeCalls.Add(1)
		return nil
	})
	h := &helper{root: t.TempDir()}
	writeAutoStartSettings(t, h, true)

	replayDone := make(chan struct{})
	go func() {
		h.reapplyAutoStartOnStartup()
		close(replayDone)
	}()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("replay never entered applyAutoStart")
	}

	started := time.Now()
	rec := httptest.NewRecorder()
	h.resetSettings(rec, httptest.NewRequest(http.MethodPost, "/api/v1/settings/reset", nil))
	if elapsed := time.Since(started); elapsed > time.Second {
		t.Fatalf("reset took %v behind the replay; it must answer busy before the client deadline", elapsed)
	}
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("reset status = %d, want 503: %s", rec.Code, rec.Body.String())
	}
	var busy map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &busy); err != nil {
		t.Fatal(err)
	}
	if busy["code"] != "autostart-busy" {
		t.Fatalf("busy payload = %v", busy)
	}
	if got := removeCalls.Load(); got != 0 {
		t.Fatalf("busy reset called removeAutoStart %d times, want 0", got)
	}
	if stored, err := h.loadSettings(); err != nil || !stored.AutoStart {
		t.Fatalf("busy reset must not change settings: stored=%+v err=%v", stored, err)
	}

	close(release)
	<-replayDone
	// Retry after the replay finishes must reset for real.
	rec = httptest.NewRecorder()
	h.resetSettings(rec, httptest.NewRequest(http.MethodPost, "/api/v1/settings/reset", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("reset retry status = %d: %s", rec.Code, rec.Body.String())
	}
	if got := removeCalls.Load(); got != 1 {
		t.Fatalf("removeAutoStart called %d times, want exactly 1 after the replay", got)
	}
	loaded, err := h.loadSettings()
	if err != nil {
		t.Fatal(err)
	}
	if loaded.AutoStart {
		t.Fatal("reset must persist autoStart=false")
	}
}

// A request whose context is already canceled must not write settings or touch
// autostart even if settingsPutMu happens to be free; the lock is released.
func TestCanceledSettingsRequestsDoNoSideEffects(t *testing.T) {
	var applyCalls, removeCalls atomic.Int32
	stubAutoStart(t, func(string) error {
		applyCalls.Add(1)
		return nil
	}, func() error {
		removeCalls.Add(1)
		return nil
	})
	h := &helper{root: t.TempDir()}
	writeAutoStartSettings(t, h, false)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPut, "/api/v1/settings", strings.NewReader(`{"mode":"global","autoStart":true}`)).WithContext(ctx)
	h.settings(rec, req)
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), `"code":"request-canceled"`) {
		t.Fatalf("canceled PUT = %d %s, want 503 request-canceled", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/v1/settings/reset", nil).WithContext(ctx)
	h.resetSettings(rec, req)
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), `"code":"request-canceled"`) {
		t.Fatalf("canceled reset = %d %s, want 503 request-canceled", rec.Code, rec.Body.String())
	}
	if applyCalls.Load() != 0 || removeCalls.Load() != 0 {
		t.Fatalf("canceled requests touched autostart: apply=%d remove=%d", applyCalls.Load(), removeCalls.Load())
	}
	loaded, err := h.loadSettings()
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Mode != "rule" || loaded.AutoStart {
		t.Fatalf("canceled requests changed settings: %+v", loaded)
	}
	if !h.settingsPutMu.TryLock() {
		t.Fatal("settingsPutMu was not released after canceled requests")
	}
	h.settingsPutMu.Unlock()
}

// A request waiting behind another ordinary save that gets canceled mid-wait
// must return promptly with request-canceled and never apply its own changes.
func TestSettingsPutCanceledWhileWaitingDoesNotSave(t *testing.T) {
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	waiting := make(chan struct{}, 1)
	stubSettingsPutWaitHook(t, func() { waiting <- struct{}{} })
	var applyCalls, removeCalls atomic.Int32
	stubAutoStart(t, func(string) error {
		applyCalls.Add(1)
		entered <- struct{}{}
		<-release
		return nil
	}, func() error {
		removeCalls.Add(1)
		return nil
	})
	h := &helper{root: t.TempDir()}
	writeAutoStartSettings(t, h, false)

	firstDone := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		rec := httptest.NewRecorder()
		h.settings(rec, httptest.NewRequest(http.MethodPut, "/api/v1/settings", strings.NewReader(`{"autoStart":true}`)))
		firstDone <- rec
	}()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("first PUT never reached applyAutoStart")
	}

	ctx, cancel := context.WithCancel(context.Background())
	secondDone := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPut, "/api/v1/settings", strings.NewReader(`{"mode":"global","autoStart":false}`)).WithContext(ctx)
		h.settings(rec, req)
		secondDone <- rec
	}()
	// Only cancel once the second request is positively inside the wait path:
	// canceling earlier would let the immediate ctx.Err() check return without
	// exercising cancellation while parked behind the first save.
	select {
	case <-waiting:
	case <-time.After(2 * time.Second):
		t.Fatal("second PUT did not enter the settingsPutMu wait loop")
	}
	cancel()
	select {
	case rec := <-secondDone:
		if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), `"code":"request-canceled"`) {
			t.Fatalf("canceled waiting PUT = %d %s, want 503 request-canceled", rec.Code, rec.Body.String())
		}
	case <-time.After(time.Second):
		t.Fatal("canceled waiting PUT did not return promptly")
	}
	if removeCalls.Load() != 0 {
		t.Fatal("a canceled PUT must not run its autostart side effect")
	}
	close(release)
	rec := <-firstDone
	if rec.Code != http.StatusOK {
		t.Fatalf("first PUT status = %d: %s", rec.Code, rec.Body.String())
	}
	if applyCalls.Load() != 1 {
		t.Fatalf("applyAutoStart called %d times, want 1", applyCalls.Load())
	}
	loaded, err := h.loadSettings()
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Mode != "rule" || !loaded.AutoStart {
		t.Fatalf("canceled second PUT was applied: %+v", loaded)
	}
}

// Waiting behind an ordinary save beyond settingsPutWaitBudget yields an
// explicit settings-busy error; the waiter must not run its own side effects or
// commit later when the lock is released.
func TestSettingsPutWaitBudgetReturnsExplicitBusy(t *testing.T) {
	originalBudget, originalPoll := settingsPutWaitBudget, settingsPutPollInterval
	settingsPutWaitBudget = 40 * time.Millisecond
	settingsPutPollInterval = 2 * time.Millisecond
	t.Cleanup(func() {
		settingsPutWaitBudget = originalBudget
		settingsPutPollInterval = originalPoll
	})
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	var applyCalls, removeCalls atomic.Int32
	stubAutoStart(t, func(string) error {
		applyCalls.Add(1)
		entered <- struct{}{}
		<-release
		return nil
	}, func() error {
		removeCalls.Add(1)
		return nil
	})
	h := &helper{root: t.TempDir()}
	writeAutoStartSettings(t, h, false)

	firstDone := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		rec := httptest.NewRecorder()
		h.settings(rec, httptest.NewRequest(http.MethodPut, "/api/v1/settings", strings.NewReader(`{"autoStart":true}`)))
		firstDone <- rec
	}()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("first PUT never reached applyAutoStart")
	}

	started := time.Now()
	rec := httptest.NewRecorder()
	h.settings(rec, httptest.NewRequest(http.MethodPut, "/api/v1/settings", strings.NewReader(`{"mode":"global","autoStart":false}`)))
	elapsed := time.Since(started)
	if elapsed < 40*time.Millisecond || elapsed > 500*time.Millisecond {
		t.Fatalf("waiting PUT returned after %v, want about the 40ms budget", elapsed)
	}
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("busy PUT status = %d, want 503: %s", rec.Code, rec.Body.String())
	}
	var busy map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &busy); err != nil {
		t.Fatal(err)
	}
	if busy["code"] != "settings-busy" || !strings.Contains(busy["error"], "其他设置正在保存") {
		t.Fatalf("busy payload = %v", busy)
	}
	if rec.Header().Get("Retry-After") != "1" {
		t.Fatalf("Retry-After = %q", rec.Header().Get("Retry-After"))
	}
	if removeCalls.Load() != 0 {
		t.Fatal("busy PUT must not run its autostart side effect")
	}
	close(release)
	if first := <-firstDone; first.Code != http.StatusOK {
		t.Fatalf("first PUT status = %d: %s", first.Code, first.Body.String())
	}
	if applyCalls.Load() != 1 {
		t.Fatalf("applyAutoStart called %d times, want 1", applyCalls.Load())
	}
	// Give any (incorrect) late continuation a chance to run before checking
	// that the timed-out waiter never committed its global mode.
	time.Sleep(30 * time.Millisecond)
	loaded, err := h.loadSettings()
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Mode != "rule" || !loaded.AutoStart {
		t.Fatalf("busy PUT committed late: %+v", loaded)
	}
}
