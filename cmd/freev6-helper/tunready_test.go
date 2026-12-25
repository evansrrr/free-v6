package main

import (
	"context"
	"testing"
	"time"
)

func TestWaitForTunAdapter(t *testing.T) {
	original := tunAdapterPresent
	t.Cleanup(func() { tunAdapterPresent = original })

	// Appears on the third probe: must succeed within the budget.
	calls := 0
	tunAdapterPresent = func(string) bool {
		calls++
		return calls >= 3
	}
	if !waitForTunAdapter(context.Background(), "FreeV6TUN", 500*time.Millisecond, 5*time.Millisecond) {
		t.Fatal("waitForTunAdapter must succeed once the adapter appears")
	}
	if calls < 3 {
		t.Fatalf("expected at least 3 probes, got %d", calls)
	}

	// Never appears: bounded failure, not an infinite loop.
	tunAdapterPresent = func(string) bool { return false }
	started := time.Now()
	if waitForTunAdapter(context.Background(), "FreeV6TUN", 40*time.Millisecond, 5*time.Millisecond) {
		t.Fatal("waitForTunAdapter must fail when the adapter never appears")
	}
	if elapsed := time.Since(started); elapsed < 30*time.Millisecond {
		t.Fatalf("waitForTunAdapter returned too early: %v", elapsed)
	}

	// Canceled context returns promptly instead of waiting out the budget.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	started = time.Now()
	if waitForTunAdapter(ctx, "FreeV6TUN", 5*time.Second, 100*time.Millisecond) {
		t.Fatal("waitForTunAdapter must not succeed after cancellation")
	}
	if elapsed := time.Since(started); elapsed > time.Second {
		t.Fatalf("canceled waitForTunAdapter took %v", elapsed)
	}
}

func TestWaitForTunAdapterImmediateAndZeroBudget(t *testing.T) {
	original := tunAdapterPresent
	t.Cleanup(func() { tunAdapterPresent = original })

	tunAdapterPresent = func(string) bool { return true }
	if !waitForTunAdapter(context.Background(), "FreeV6TUN", 0, 0) {
		t.Fatal("present adapter must succeed with zero budget")
	}
	tunAdapterPresent = func(string) bool { return false }
	if waitForTunAdapter(context.Background(), "FreeV6TUN", 0, 10*time.Millisecond) {
		t.Fatal("absent adapter with zero budget must fail")
	}
}
