package main

import (
	"context"
	"errors"
	"time"

	"github.com/yourname/freev6/internal/network"
)

const (
	// tunReadyBudget bounds how long a freshly started core may take to show
	// an *active* FreeV6TUN: the adapter must exist and auto-route must have
	// installed its IPv4 half-default routes on it. Adapter presence alone is
	// not proof — a leftover adapter from a crashed/forced stop can remain
	// listed, and a Wintun bind failure would then still be reported as ready.
	tunReadyBudget = 2500 * time.Millisecond
	tunReadyPoll   = 100 * time.Millisecond
)

// errTunNotReady is returned when the core process is alive and the controller
// answers but the TUN adapter/routes never become active. It is deliberately a
// sentinel: startTunnel must not blacklist/roll back a healthy core for a
// host-side Wintun/port problem.
var errTunNotReady = errors.New("核心已启动但 TUN 未就绪（网卡未建立或路由未生效，可能端口被系统保留），已停止内核，请稍后重试")

// Indirection so tests can simulate an active TUN without touching the host.
var tunActiveProbe = network.TunActive

// waitForTunReady polls for an active FreeV6TUN until it is ready, the budget
// expires, or ctx is done. The first check is immediate.
func waitForTunReady(ctx context.Context, name string, budget, poll time.Duration) bool {
	if tunActiveProbe(name) {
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
		if tunActiveProbe(name) {
			return true
		}
	}
}
