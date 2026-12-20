//go:build windows

package main

import (
	"os"
	"testing"
)

// A live process must never be judged orphaned — this is the branch that used
// to mis-fire (powershell blocked → "unknown" → no takeover; recycled parent
// PID → "live" → no takeover). Both now resolve through Win32, so a plain
// self-check is enough to catch a regression in the plumbing.
func TestIsOrphanedFalseForLiveProcess(t *testing.T) {
	if isOrphaned(os.Getpid()) {
		t.Fatal("a running process must not be reported as orphaned")
	}
}

func TestProcessImagePathResolvesSelf(t *testing.T) {
	path, err := processImagePath(uint32(os.Getpid()))
	if err != nil {
		t.Fatalf("processImagePath(self): %v", err)
	}
	if path == "" {
		t.Fatal("processImagePath(self) returned an empty path")
	}
}

// Kernel identity lookups keep failures separate from "confirmed not a helper"
// so the bind probe can fail closed on an unreadable live process.
func TestLookupHelperPIDReportsLookupFailure(t *testing.T) {
	helper, err := lookupHelperPID(0)
	if err == nil {
		t.Fatalf("lookupHelperPID(0) = %v, nil; want a lookup error", helper)
	}
	if helper {
		t.Fatal("a failed identity lookup must not report a confirmed helper")
	}
	if _, err := lookupHelperPID(os.Getpid()); err != nil {
		t.Fatalf("lookupHelperPID(self): %v", err)
	}
}
