//go:build windows

package usbshare

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestIsGoogleSigner(t *testing.T) {
	for _, signer := range []string{
		"Google LLC",
		"CN=Google LLC, O=Google LLC, L=Mountain View, S=California, C=US",
	} {
		if !isGoogleSigner(signer) {
			t.Errorf("isGoogleSigner(%q) = false, want true", signer)
		}
	}
	for _, signer := range []string{
		"",
		"Microsoft Corporation",
		"CN=Microsoft Windows, O=Microsoft Corporation, C=US",
		"O=Google LLC2",
		"Evil Google LLC",
	} {
		if isGoogleSigner(signer) {
			t.Errorf("isGoogleSigner(%q) = true, want false", signer)
		}
	}
}

func withStageBase(t *testing.T, base string) {
	t.Helper()
	old := adbStageBase
	adbStageBase = func() string { return base }
	t.Cleanup(func() { adbStageBase = old })
}

func TestStageVerifiedADBRejectsUnsignedAndCleansTemp(t *testing.T) {
	base := filepath.Join(t.TempDir(), "stage")
	withStageBase(t, base)
	fake := filepath.Join(t.TempDir(), "adb.exe")
	if err := os.WriteFile(fake, []byte("MZ fake adb"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := stageVerifiedADB(fake); err == nil {
		t.Fatal("unsigned adb copy must be rejected")
	}
	entries, err := os.ReadDir(base)
	if err != nil {
		t.Fatalf("stage dir should still exist: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("failed verification must not leave staged files: %v", entries)
	}
}

func TestStageVerifiedADBRealADB(t *testing.T) {
	src := os.Getenv("FREEV6_TEST_ADB")
	if src == "" {
		t.Skip("set FREEV6_TEST_ADB to a real platform-tools adb.exe")
	}
	base := filepath.Join(t.TempDir(), "stage")
	withStageBase(t, base)
	staged, cleanup, err := stageVerifiedADB(src)
	if err != nil {
		t.Fatalf("stageVerifiedADB: %v", err)
	}
	cleanup()
	if filepath.Dir(staged) != base {
		t.Fatalf("staged path %s is not inside protected stage dir %s", staged, base)
	}
	srcInfo, err := os.Stat(src)
	if err != nil {
		t.Fatal(err)
	}
	stagedInfo, err := os.Stat(staged)
	if err != nil {
		t.Fatalf("staged file missing: %v", err)
	}
	if srcInfo.Size() != stagedInfo.Size() {
		t.Fatalf("staged size %d != source size %d", stagedInfo.Size(), srcInfo.Size())
	}
	again, cleanup2, err := stageVerifiedADB(src)
	if err != nil {
		t.Fatalf("second stageVerifiedADB: %v", err)
	}
	cleanup2()
	if again != staged {
		t.Fatalf("same content should reuse staged copy: %s vs %s", again, staged)
	}
	out, err := Run(context.Background(), src, "version")
	if err != nil {
		t.Fatalf("Run staged adb: %v", err)
	}
	if !strings.Contains(out, "Android Debug Bridge") {
		t.Fatalf("unexpected adb version output: %q", out)
	}
}
