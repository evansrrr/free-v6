package main

import (
	"context"
	"errors"
	"time"

	"github.com/yourname/freev6/internal/network"
)

const (
	// tunReadyBudget bounds how long a freshly started core may take to have
	// FreeV6TUN show up as a system adapter. The controller answering /version
	// normally means the TUN is already created; the wait only covers driver
	// lag / transient Wintun bind failures (seen once on 2026-12-21: the
	// controller was up with no adapter, yet start returned running=true).
	tunReadyBudget = 2500 * time.Millisecond
	tunReadyPoll   = 100 * time.Millisecond
)

// errTunNotReady is returned when the core process is alive and the controller
// answers but the TUN adapter never appears. It is deliberately a sentinel:
// startTunnel must not blacklist/roll back a healthy core for a host-side
// Wintun/port problem.
var errTunNotReady = errors.New("核心已启动但 TUN 网卡未就绪（可能端口被系统保留），已停止内核，请稍后重试")

// Indirection so tests can simulate adapter appearance without a real TUN.
var tunAdapterPresent = network.AdapterPresent

// waitForTunAdapter polls for the FreeV6TUN adapter until it appears, the
// budget expires, or ctx is done. The first check is immediate.
func waitForTunAdapter(ctx context.Context, name string, budget, poll time.Duration) bool {
	if tunAdapterPresent(name) {
		return true
	}
	if budget <= 0 {
		return false
	}
	if poll <= 0 {
		poll = 50 * time.Millisecond
	}
	deadline := time.Now().Add(budget)
	for {
		remain := time.Until(deadline)
		if remain <= 0 {
			return false
		}
		wait := poll
		if remain < wait {
			wait = remain
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return false
		case <-timer.C:
		}
		if tunAdapterPresent(name) {
			return true
		}
	}
}
