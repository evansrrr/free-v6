//go:build windows

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows/registry"
)

// autostartRunSubkey is the HKCU subkey that holds the Task Manager marker.
const autostartRunSubkey = `Software\Microsoft\Windows\CurrentVersion\Run`

// autoStartConfigured reports whether both autostart pieces already point at
// this install:
//   - HKCU\...\Run\FreeV6 = "<helper>" --autostart (read via registry, no reg.exe)
//   - the stored task definition launches this exact desktop exe with
//     --minimized --autostart from a logon trigger.
//
// The task file lives under %SystemRoot%\System32\Tasks\<name>; if it cannot be
// read (ACL/encoding/unexpected content) return false so the caller rewrites
// both pieces through the existing applyAutoStart path.
func autoStartConfigured(root string) bool {
	exe := desktopExePath(root)
	helper := filepath.Join(root, "freev6-helper.exe")
	if _, err := os.Stat(exe); err != nil {
		return false
	}
	if _, err := os.Stat(helper); err != nil {
		return false
	}
	if !autoStartMarkerMatches(helper) {
		return false
	}
	definition, err := readRegisteredTaskDefinition()
	if err != nil {
		return false
	}
	return taskDefinitionMatches(definition, exe, currentWindowsUser())
}

func autoStartMarkerMatches(helper string) bool {
	key, err := registry.OpenKey(registry.CURRENT_USER, autostartRunSubkey, registry.QUERY_VALUE)
	if err != nil {
		return false
	}
	defer key.Close()
	value, _, err := key.GetStringValue(autostartValueName)
	if err != nil {
		return false
	}
	expected := fmt.Sprintf(`"%s" --autostart`, helper)
	return strings.EqualFold(strings.TrimSpace(value), expected)
}

func readRegisteredTaskDefinition() (string, error) {
	systemRoot := os.Getenv("SystemRoot")
	if systemRoot == "" {
		systemRoot = `C:\Windows`
	}
	path := filepath.Join(systemRoot, "System32", "Tasks", autostartTaskName)
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return decodeTaskFile(data), nil
}
