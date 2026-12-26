//go:build windows

package network

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// RestoreHotspot 还原热点上游（WinRT/ICS 角色）。必须在 TUN 适配器仍在时
// 完成：FreeV6TUN 连接存在才能显式禁用其共享角色。失败返回错误，调用方
// 保留快照、下次启动免流前自愈还原。
//
// winrt 路径只跑 RestoreWinRT：切换时没有直接改过 HNetShare 角色（经典 ICS
// 尝试失败会先就地回滚，之后才走 WinRT 兜底），重启 tethering 时 Windows
// 自己会收回 TUN 的共享并把热点角色恢复原样；以前无条件追加的
// RestoreICSSharing 是第二个 PowerShell + COM 枚举（~250ms 起步），属于
// 白跑的固定税。ics / pending 路径仍照旧还原 HNetShare 角色。
//
// 停止流程只用这个入口：网卡 DNS 全程没被改过，没有需要还原的东西。
func RestoreHotspot(ctx context.Context, snapshot Snapshot) error {
	if snapshot.Hotspot == nil || !snapshot.Hotspot.Applied {
		return nil
	}
	var issues []string
	if snapshot.Hotspot.Path == "winrt" {
		if err := winRTRestore(ctx, snapshot.Hotspot.OriginalProfile); err != nil {
			issues = append(issues, err.Error())
		}
	} else {
		if err := restoreICSSharing(ctx, snapshot); err != nil {
			issues = append(issues, err.Error())
		}
	}
	if len(issues) > 0 {
		return fmt.Errorf("%s", strings.Join(issues, "; "))
	}
	return nil
}

// RestoreLeftoverSnapshot 是启动前残留自愈用的还原入口：先按 Hotspot 元数据
// 还原，再补一种历史形状（见 needsSharingOnlyRestore）—— 上次进程死在
// 「ICS 已切完、元数据还没写回」的窗口里时，快照只有 Sharing，没有 Hotspot，
// RestoreHotspot 会直接跳过，角色就再没人还原。
//
// 与停止路径的唯一区别：winrt 记录在案而热点现在关着时，会按记录的原上游把
// 它重新拉起来。自愈面对的是「上次进程死在停与启之间」留下的现场 —— 这次切换
// 是我们发起的，热点本不该是关的；而停止免流必须尊重「用户自己关了热点」。
//
// 只给自愈用，不给停止用：正常停止时没有元数据就说明这次会话没切过，不该为
// 一个空操作多起一个进程（那是停止时延的主因之一）。
func RestoreLeftoverSnapshot(ctx context.Context, snapshot Snapshot) error {
	err := restoreLeftoverHotspot(ctx, snapshot)
	if !needsSharingOnlyRestore(snapshot) {
		return err
	}
	// 这个形状下 RestoreHotspot 本就空转（Hotspot 为 nil 直接返回），ICS 角色
	// 只会在这里还原一次。
	icsErr := RestoreICSSharing(ctx, snapshot)
	switch {
	case err == nil:
		return icsErr
	case icsErr == nil:
		return err
	default:
		return fmt.Errorf("%v; %w", err, icsErr)
	}
}

// 可替换的副作用入口：用例在不碰真实热点/COM 的前提下断言停止与自愈各走
// 哪条还原路径（winrt 只还原 tethering；经典/占位路径还原 ICS 角色）。
var (
	winRTRestore      = RestoreWinRT
	winRTRecover      = RecoverWinRT
	restoreICSSharing = RestoreICSSharing
)

// restoreLeftoverHotspot 与 RestoreHotspot 同构，只有 winrt 那一步换成
// RecoverWinRT（热点关着也拉起）。存在意义见 RestoreLeftoverSnapshot 的注释。
func restoreLeftoverHotspot(ctx context.Context, snapshot Snapshot) error {
	if snapshot.Hotspot == nil || !snapshot.Hotspot.Applied {
		return nil
	}
	var issues []string
	if snapshot.Hotspot.Path == "winrt" && shouldRecoverTethering(snapshot.Hotspot, snapshot.SavedAt, time.Now()) {
		if err := winRTRecover(ctx, snapshot.Hotspot.OriginalProfile); err != nil {
			issues = append(issues, err.Error())
		}
	}
	if err := restoreICSSharing(ctx, snapshot); err != nil {
		issues = append(issues, err.Error())
	}
	if len(issues) > 0 {
		return fmt.Errorf("%s", strings.Join(issues, "; "))
	}
	return nil
}
