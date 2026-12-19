//go:build windows

package network

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// 自愈面对的是「上次进程死在停与启之间」留下的现场：热点是关的，但快照里
// 记着这次切换是我们做的。这时必须走会拉起热点的恢复路径 —— 走「热点关着
// 就什么都不做」的严格还原，用户的热点会一直关着，而他只知道设备上不了网。
// 停止路径必须保持严格（用户可能自己关了热点），两边的差别由这里守护。
func TestRestoreLeftoverSnapshotRecoversStoppedHotspot(t *testing.T) {
	origRecover, origICS := winRTRecover, restoreICSSharing
	defer func() { winRTRecover, restoreICSSharing = origRecover, origICS }()
	var recovered string
	winRTRecover = func(_ context.Context, profile string) error {
		recovered = profile
		return nil
	}
	restoreICSSharing = func(context.Context, Snapshot) error { return nil }

	snapshot := Snapshot{SavedAt: time.Now(), Hotspot: &HotspotMeta{Applied: true, Path: "winrt", OriginalProfile: "USTB-Student 2"}}
	if err := RestoreLeftoverSnapshot(context.Background(), snapshot); err != nil {
		t.Fatalf("leftover restore must succeed: %v", err)
	}
	if recovered != "USTB-Student 2" {
		t.Fatalf("leftover heal must recover the hotspot to its original upstream, got %q", recovered)
	}

	// 没有 Hotspot 元数据（没切过）或路径是 ics 时不碰 tethering。
	recovered = ""
	if err := RestoreLeftoverSnapshot(context.Background(), Snapshot{}); err != nil {
		t.Fatalf("empty snapshot must be a no-op: %v", err)
	}
	if recovered != "" {
		t.Fatalf("a snapshot without hotspot metadata must not touch tethering, got %q", recovered)
	}
}

// P0-2：winrt 路径的停止只还原 tethering。HNetShare 角色不是本路径改的
// （经典 ICS 尝试失败会先回滚，再由 WinRT 兜底；重启 tethering 时 Windows
// 自己收口），再起第二个 PowerShell + COM 枚举只是白等。经典 ics 路径必须
// 继续还原共享角色，不能被一起跳过。
func TestRestoreHotspotSkipsRedundantICSRestoreOnWinRTPath(t *testing.T) {
	origWinRT, origICS := winRTRestore, restoreICSSharing
	defer func() { winRTRestore, restoreICSSharing = origWinRT, origICS }()
	var restoredProfile string
	icsCalls := 0
	winRTRestore = func(_ context.Context, profile string) error {
		restoredProfile = profile
		return nil
	}
	restoreICSSharing = func(context.Context, Snapshot) error {
		icsCalls++
		return nil
	}

	snapshot := Snapshot{
		Sharing: []SharingSnapshot{{Name: "WLAN", Guid: "{AAA}", Enabled: true, Kind: "public"}},
		Hotspot: &HotspotMeta{Applied: true, Path: "winrt", OriginalProfile: "USTB-Student 2"},
	}
	if err := RestoreHotspot(context.Background(), snapshot); err != nil {
		t.Fatalf("RestoreHotspot: %v", err)
	}
	if restoredProfile != "USTB-Student 2" {
		t.Fatalf("winrt restore profile = %q, want USTB-Student 2", restoredProfile)
	}
	if icsCalls != 0 {
		t.Fatalf("winrt stop must skip the extra ICS PowerShell pass, got %d call(s)", icsCalls)
	}
}

func TestRestoreHotspotRestoresICSOnClassicPath(t *testing.T) {
	origWinRT, origICS := winRTRestore, restoreICSSharing
	defer func() { winRTRestore, restoreICSSharing = origWinRT, origICS }()
	winrtCalls, icsCalls := 0, 0
	winRTRestore = func(context.Context, string) error {
		winrtCalls++
		return nil
	}
	restoreICSSharing = func(context.Context, Snapshot) error {
		icsCalls++
		return nil
	}

	snapshot := Snapshot{
		Sharing: []SharingSnapshot{{Name: "WLAN", Guid: "{AAA}", Enabled: true, Kind: "public"}},
		Hotspot: &HotspotMeta{Applied: true, Path: "ics"},
	}
	if err := RestoreHotspot(context.Background(), snapshot); err != nil {
		t.Fatalf("RestoreHotspot: %v", err)
	}
	if winrtCalls != 0 || icsCalls != 1 {
		t.Fatalf("classic path calls: winrt=%d ics=%d, want 0 and 1", winrtCalls, icsCalls)
	}
}

// winrt 还原失败必须把错误带出来（调用方保留快照、下次启动自愈），且不能
// 转去跑一次与 tethering 无关的 ICS 脚本。
func TestRestoreHotspotReportsWinRTFailure(t *testing.T) {
	origWinRT, origICS := winRTRestore, restoreICSSharing
	defer func() { winRTRestore, restoreICSSharing = origWinRT, origICS }()
	icsCalls := 0
	winRTRestore = func(context.Context, string) error {
		return errors.New("restore hotspot tethering: start-failed")
	}
	restoreICSSharing = func(context.Context, Snapshot) error {
		icsCalls++
		return nil
	}

	snapshot := Snapshot{Hotspot: &HotspotMeta{Applied: true, Path: "winrt", OriginalProfile: "WLAN"}}
	err := RestoreHotspot(context.Background(), snapshot)
	if err == nil || !strings.Contains(err.Error(), "restore hotspot tethering") {
		t.Fatalf("err = %v, want the tethering failure", err)
	}
	if icsCalls != 0 {
		t.Fatalf("failed winrt restore must not fall through to ICS restore, got %d call(s)", icsCalls)
	}
}

// 未切换过热点（Applied=false / nil）时两条还原路径都不得触发。
func TestRestoreHotspotSkipsWhenNotApplied(t *testing.T) {
	origWinRT, origICS := winRTRestore, restoreICSSharing
	defer func() { winRTRestore, restoreICSSharing = origWinRT, origICS }()
	calls := 0
	winRTRestore = func(context.Context, string) error { calls++; return nil }
	restoreICSSharing = func(context.Context, Snapshot) error { calls++; return nil }

	for _, snapshot := range []Snapshot{
		{},
		{Hotspot: &HotspotMeta{Applied: false, Path: "winrt"}},
		{Sharing: []SharingSnapshot{{Name: "WLAN", Enabled: true, Kind: "public"}}},
	} {
		if err := RestoreHotspot(context.Background(), snapshot); err != nil {
			t.Fatalf("RestoreHotspot(%+v): %v", snapshot, err)
		}
	}
	if calls != 0 {
		t.Fatalf("not-applied snapshots must not restore anything, got %d call(s)", calls)
	}
}
