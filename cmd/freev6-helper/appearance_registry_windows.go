//go:build windows

package main

import (
	"fmt"
	"math"

	"golang.org/x/sys/windows/registry"
)

// Registry sources for the dynamic-color seed: the desktop wallpaper first,
// the Windows accent color as fallback. Read directly through the registry
// API (one HKCU key open + one value query each) instead of spawning reg.exe —
// two child processes cost ~25 ms on every /appearance call.
const (
	appearanceAccentKey   = `Software\Microsoft\Windows\CurrentVersion\Explorer\Accent`
	appearanceAccentValue = "AccentColorMenu"
	appearanceDeskKey     = `Control Panel\Desktop`
	appearanceWallValue   = "WallPaper"
)

// readAccentColor reads the accent DWORD (0xAABBGGRR, low byte = red).
func readAccentColor() (uint32, error) {
	key, err := registry.OpenKey(registry.CURRENT_USER, appearanceAccentKey, registry.QUERY_VALUE)
	if err != nil {
		return 0, fmt.Errorf("open %s: %w", appearanceAccentKey, err)
	}
	defer key.Close()
	value, _, err := key.GetIntegerValue(appearanceAccentValue)
	if err != nil {
		return 0, fmt.Errorf("read %s\\%s: %w", appearanceAccentKey, appearanceAccentValue, err)
	}
	if value > math.MaxUint32 {
		return 0, fmt.Errorf("%s\\%s: value %d does not fit in a DWORD", appearanceAccentKey, appearanceAccentValue, value)
	}
	return uint32(value), nil
}

// readWallpaperPath reads the desktop wallpaper path. Windows stores it as
// REG_SZ or REG_EXPAND_SZ; expand environment variables in the latter case so
// paths like %USERPROFILE%\... can be stat'ed.
func readWallpaperPath() (string, error) {
	key, err := registry.OpenKey(registry.CURRENT_USER, appearanceDeskKey, registry.QUERY_VALUE)
	if err != nil {
		return "", fmt.Errorf("open %s: %w", appearanceDeskKey, err)
	}
	defer key.Close()
	value, valueType, err := key.GetStringValue(appearanceWallValue)
	if err != nil {
		return "", fmt.Errorf("read %s\\%s: %w", appearanceDeskKey, appearanceWallValue, err)
	}
	if valueType == registry.EXPAND_SZ {
		if expanded, expandErr := registry.ExpandString(value); expandErr == nil {
			value = expanded
		}
	}
	return value, nil
}
