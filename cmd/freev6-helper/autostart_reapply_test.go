package main

import (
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
	applyAutoStart = apply
	removeAutoStart = remove
	t.Cleanup(func() {
		applyAutoStart = originalApply
		removeAutoStart = originalRemove
	})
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
	h := &helper{root: t.TempDir()}
	writeAutoStartSettings(t, h, true)

	h.settingsPutMu.Lock()
	done := make(chan struct{})
	go func() {
		h.reapplyAutoStartOnStartup()
		close(done)
	}()
	// Let the goroutine reach the lock (if it is slower, it will simply read
	// the new value after we unlock — either way the switch must win).
	time.Sleep(30 * time.Millisecond)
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

// PUT /settings writes autostart under settingsPutMu; the startup replay must
// hold the same lock so the two cannot interleave their schtasks/reg calls.
func TestStartupReplaySerializedWithSettingsPut(t *testing.T) {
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

	putDone := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPut, "/api/v1/settings",
			strings.NewReader(`{"mode":"global","campusCidrs":["edu.cn"],"autoStart":true}`))
		h.settings(rec, req)
		putDone <- rec
	}()
	select {
	case rec := <-putDone:
		t.Fatalf("settings PUT returned (status %d) while the startup replay still held settingsPutMu", rec.Code)
	case <-time.After(120 * time.Millisecond):
	}
	close(release)
	<-replayDone
	rec := <-putDone
	if rec.Code != http.StatusOK {
		t.Fatalf("settings PUT status = %d: %s", rec.Code, rec.Body.String())
	}
	if got := applyCalls.Load(); got != 1 {
		t.Fatalf("applyAutoStart called %d times, want exactly the replay call", got)
	}
	loaded, err := h.loadSettings()
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Mode != "global" || !loaded.AutoStart {
		t.Fatalf("PUT was lost: %+v", loaded)
	}
}

// resetSettings must take settingsPutMu before touching the autostart state:
// otherwise a reset could delete the task while a startup replay is still
// creating it (or remove it before the replay re-creates it with stale data).
func TestResetWaitsForStartupReplayBeforeRemovingAutoStart(t *testing.T) {
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	removeCalled := make(chan struct{}, 1)
	stubAutoStart(t, func(string) error {
		entered <- struct{}{}
		<-release
		return nil
	}, func() error {
		removeCalled <- struct{}{}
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

	resetDone := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		rec := httptest.NewRecorder()
		h.resetSettings(rec, httptest.NewRequest(http.MethodPost, "/api/v1/settings/reset", nil))
		resetDone <- rec
	}()
	select {
	case <-removeCalled:
		t.Fatal("reset removed autostart while the startup replay still held settingsPutMu")
	case <-time.After(120 * time.Millisecond):
	}
	close(release)
	<-replayDone
	rec := <-resetDone
	if rec.Code != http.StatusOK {
		t.Fatalf("reset status = %d: %s", rec.Code, rec.Body.String())
	}
	select {
	case <-removeCalled:
	default:
		t.Fatal("reset never removed autostart after the replay finished")
	}
	loaded, err := h.loadSettings()
	if err != nil {
		t.Fatal(err)
	}
	if loaded.AutoStart {
		t.Fatal("reset must persist autoStart=false")
	}
}
