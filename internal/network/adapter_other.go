//go:build !windows

package network

import (
	"context"
	"time"
)

// AdapterPresent：非 Windows 平台没有 wintun 适配器这一层，恒为不存在。
func AdapterPresent(string) bool { return false }

// WaitAdapterGone：同上，立刻返回已消失。
func WaitAdapterGone(context.Context, string, time.Duration) bool { return true }

// ClearTunRoutes：非 Windows 没有 wintun 适配器与半段默认路由，无事可做。
func ClearTunRoutes(context.Context, string) int { return 0 }

// TunActive：非 Windows 没有 wintun 适配器/路由这一层，启动就绪校验在此平台
// 不适用，视作就绪（保持引入该校验之前的行为）。
func TunActive(string) bool { return true }
