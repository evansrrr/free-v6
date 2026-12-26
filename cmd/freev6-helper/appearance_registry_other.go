//go:build !windows

package main

import "errors"

// Non-Windows builds (the Linux race job) have no registry; /appearance then
// simply reports an empty accent and no wallpaper, exactly as the old
// `reg query` path did when the command was missing.
var errAppearanceRegistryUnsupported = errors.New("Windows registry is unavailable on this platform")

func readAccentColor() (uint32, error) { return 0, errAppearanceRegistryUnsupported }

func readWallpaperPath() (string, error) { return "", errAppearanceRegistryUnsupported }
