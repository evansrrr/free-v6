package main

import (
	"context"
	"testing"
	"time"
)

func TestWaitForTunReady(t *testing.T) {
	original := tunActiveProbe
	t.Cleanup(func() { tunActiveProbe = original })

	// Becomes active on the third probe: must succeed within the budget.
	calls := 0
	tunActiveProbe = func(string) bool {
		calls++
		return calls >= 3
	}
	if !waitForTunReady(context.Background(), "FreeV6TUN", 500*time.Millisecond, 5*time.Millisecond) {
		t.Fatal("waitForTunReady must succeed once the TUN is active")
	}
	if calls < 3 {
		t.Fatalf("expected at least 3 probes, got %d", calls)
	}

	// Never ready: bounded failure, not an infinite loop.
	tunActiveProbe = func(string) bool { return false }
	started := time.Now()
	if waitForTunReady(context.Background(), "FreeV6TUN", 40*time.Millisecond, 5*time.Millisecond) {
		t.Fatal("waitForTunReady must fail when the TUN never becomes active")
	}
	if elapsed := time.Since(started); elapsed < 30*time.Millisecond {
		t.Fatalf("waitForTunReady returned too early: %v", elapsed)
	}

	// Canceled context returns promptly instead of waiting out the budget.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	started = time.Now()
	if waitForTunReady(ctx, "FreeV6TUN", 5*time.Second, 100*time.Millisecond) {
		t.Fatal("waitForTunReady must not succeed after cancellation")
	}
	if elapsed := time.Since(started); elapsed > time.Second {
		t.Fatalf("canceled waitForTunReady took %v", elapsed)
	}
}

func TestWaitForTunReadyImmediateAndZeroBudget(t *testing.T) {
	original := tunActiveProbe
	t.Cleanup(func() { tunActiveProbe = original })

	tunActiveProbe = func(string) bool { return true }
	if !waitForTunReady(context.Background(), "FreeV6TUN", 0, 0) {
		t.Fatal("ready TUN must succeed with zero budget")
	}
	tunActiveProbe = func(string) bool { return false }
	if waitForTunReady(context.Background(), "FreeV6TUN", 0, 10*time.Millisecond) {
		t.Fatal("inactive TUN with zero budget must fail")
	}
}
