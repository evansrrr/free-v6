package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// R3-8：启动清理只碰超过保留窗口的安装残骸，新鲜的（进行中的下载）不动。
func TestCleanupStartupArtifacts(t *testing.T) {
	root := t.TempDir()
	coresDir := filepath.Join(root, "runtime", "cores")
	if err := os.MkdirAll(coresDir, 0o700); err != nil {
		t.Fatal(err)
	}
	stale := filepath.Join(coresDir, ".incoming-123.exe")
	fresh := filepath.Join(coresDir, ".incoming-456.exe")
	temp := filepath.Join(os.TempDir(), "freev6-core-r3test-1")
	keep := filepath.Join(coresDir, "f6-core-keep.exe")
	stateDir := filepath.Join(root, "state")
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	staleGeodata := filepath.Join(stateDir, "geodata-3131367653.tmp")
	freshGeodata := filepath.Join(stateDir, "geodata-999.tmp")
	otherTmp := filepath.Join(stateDir, "something-else.tmp")
	for _, path := range []string{stale, fresh, temp, keep, staleGeodata, freshGeodata, otherTmp} {
		if err := os.WriteFile(path, []byte("x"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	old := time.Now().Add(-2 * time.Hour)
	for _, path := range []string{stale, temp, staleGeodata} {
		if err := os.Chtimes(path, old, old); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { _ = os.Remove(temp) })
	removed := cleanupStartupArtifacts(root)
	if removed != 3 {
		t.Fatalf("removed %d artifacts, want 3", removed)
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Fatal("stale .incoming should be removed")
	}
	if _, err := os.Stat(temp); !os.IsNotExist(err) {
		t.Fatal("stale temp download should be removed")
	}
	if _, err := os.Stat(staleGeodata); !os.IsNotExist(err) {
		t.Fatal("stale geodata temp should be removed")
	}
	for _, path := range []string{fresh, keep, freshGeodata, otherTmp} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("%s must survive cleanup: %v", filepath.Base(path), err)
		}
	}
}
