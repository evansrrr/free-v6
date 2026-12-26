//go:build windows

package network

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// swapRunPowerShell 临时替换脚本执行器，测试结束恢复真实实现。
// 本包测试均未 t.Parallel()，串行替换安全；桩不会启动 powershell.exe。
func swapRunPowerShell(t *testing.T, stub func(ctx context.Context, script string) ([]byte, error)) {
	t.Helper()
	orig := runPowerShell
	runPowerShell = stub
	t.Cleanup(func() { runPowerShell = orig })
}

// 隔离回归（CodeRabbit 第二轮 Finding 1）：还原脚本等待落定超时后输出
// reason=indeterminate，RestoreWinRT 必须返回错误，StopSession 的 cleanup
// 才会保留自愈快照；只有落定关闭（not-running）或确实重建（restarted）
// 才算成功。RecoverWinRT 只认 restarted，不能把 indeterminate/空原因当成功。
// 这里只替换脚本执行器、读取脚本文本，不运行也不触碰真实热点。
func TestRestoreWinRTOnlySucceedsOnSettledOffOrRestarted(t *testing.T) {
	cases := []struct {
		name    string
		profile string
		output  string
		execErr error
		wantErr []string // 全部需出现在错误里；nil 表示必须成功
	}{
		{name: "settled-off-is-not-an-error", profile: "WLAN", output: `{"restarted":false,"reason":"not-running"}`},
		{name: "restarted", profile: "WLAN", output: `{"restarted":true,"reason":""}`},
		{
			name:    "indeterminate-in-transition-is-an-error",
			profile: "WLAN",
			output:  `{"restarted":false,"reason":"indeterminate (final: InTransition)"}`,
			wantErr: []string{"restore hotspot tethering", "indeterminate", "InTransition"},
		},
		{
			name:    "indeterminate-unknown-is-an-error",
			profile: "WLAN",
			output:  `{"restarted":false,"reason":"indeterminate (final: Unknown)"}`,
			wantErr: []string{"restore hotspot tethering", "indeterminate", "Unknown"},
		},
		{
			name:    "start-failed-is-an-error",
			profile: "WLAN",
			output:  `{"restarted":false,"reason":"start-failed (final: Off/False)"}`,
			wantErr: []string{"restore hotspot tethering", "start-failed"},
		},
		{
			name:    "empty-reason-is-an-error",
			profile: "WLAN",
			output:  `{"restarted":false,"reason":""}`,
			wantErr: []string{"restore hotspot tethering"},
		},
		{
			name:    "powershell-failure-is-an-error",
			profile: "WLAN",
			execErr: errors.New("exit status 1"),
			wantErr: []string{"restore hotspot tethering", "exit status 1"},
		},
		{
			name:    "unparseable-output-is-an-error",
			profile: "WLAN",
			output:  "not json",
			wantErr: []string{"decode WinRT restore result"},
		},
		{
			name:    "json-null-is-not-success",
			profile: "WLAN",
			output:  `null`,
			wantErr: []string{"restore hotspot tethering"},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var gotScript string
			swapRunPowerShell(t, func(_ context.Context, script string) ([]byte, error) {
				gotScript = script
				return []byte(c.output), c.execErr
			})
			err := RestoreWinRT(context.Background(), c.profile)
			if gotScript != BuildWinRTRestoreScript(c.profile) {
				t.Fatal("RestoreWinRT must run the restore script (never the switch/recover variant)")
			}
			if c.wantErr == nil {
				if err != nil {
					t.Fatalf("RestoreWinRT() = %v, want nil", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("RestoreWinRT() = nil for %s, want an error", c.output)
			}
			for _, want := range c.wantErr {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("RestoreWinRT() error = %q, want it to mention %q", err, want)
				}
			}
		})
	}
	// 还原脚本必须把「等待落定超时」输出为非成功的 indeterminate，而不是
	// not-running；这是 RestoreWinRT 报错并保留快照的上游前提。
	restoreScript := BuildWinRTRestoreScript("WLAN")
	if !strings.Contains(restoreScript, "$reason = 'indeterminate (final: ' + (Get-HeatState) + ')'") {
		t.Fatal("restore script must report an unsettled state as indeterminate")
	}
}

func TestRecoverWinRTRequiresRestarted(t *testing.T) {
	cases := []struct {
		name    string
		output  string
		execErr error
		wantErr []string
	}{
		{name: "restarted", output: `{"restarted":true,"reason":""}`},
		{
			name:    "indeterminate-in-transition-is-an-error",
			output:  `{"restarted":false,"reason":"indeterminate (final: InTransition)"}`,
			wantErr: []string{"recover hotspot tethering", "indeterminate", "InTransition"},
		},
		{
			name:    "indeterminate-unknown-is-an-error",
			output:  `{"restarted":false,"reason":"indeterminate (final: Unknown)"}`,
			wantErr: []string{"recover hotspot tethering", "indeterminate", "Unknown"},
		},
		{
			name:    "start-failed-is-an-error",
			output:  `{"restarted":false,"reason":"start-failed (final: InTransition/False)"}`,
			wantErr: []string{"recover hotspot tethering", "start-failed"},
		},
		{
			name:    "empty-reason-is-an-error",
			output:  `{"restarted":false,"reason":""}`,
			wantErr: []string{"recover hotspot tethering", "unknown"},
		},
		{
			name:    "not-running-is-never-success-on-recover",
			output:  `{"restarted":false,"reason":"not-running"}`,
			wantErr: []string{"recover hotspot tethering", "not-running"},
		},
		{
			name:    "powershell-failure-is-an-error",
			execErr: errors.New("exit status 1"),
			wantErr: []string{"recover hotspot tethering", "exit status 1"},
		},
		{
			name:    "unparseable-output-is-an-error",
			output:  "not json",
			wantErr: []string{"decode WinRT recover result"},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var gotScript string
			swapRunPowerShell(t, func(_ context.Context, script string) ([]byte, error) {
				gotScript = script
				return []byte(c.output), c.execErr
			})
			err := RecoverWinRT(context.Background(), "WLAN")
			if gotScript != BuildWinRTRecoverScript("WLAN") {
				t.Fatal("RecoverWinRT must run the recover script")
			}
			if c.wantErr == nil {
				if err != nil {
					t.Fatalf("RecoverWinRT() = %v, want nil", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("RecoverWinRT() = nil for %s, want an error", c.output)
			}
			for _, want := range c.wantErr {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("RecoverWinRT() error = %q, want it to mention %q", err, want)
				}
			}
		})
	}
}
