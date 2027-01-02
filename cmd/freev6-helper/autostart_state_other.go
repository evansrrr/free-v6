//go:build !windows

package main

// autoStartConfigured is Windows-only; elsewhere the replay always applies
// (the caller's applyAutoStart is a no-op error on non-Windows anyway).
func autoStartConfigured(string) bool {
	return false
}
