package mihomo

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o700); err != nil {
		t.Fatal(err)
	}
}

func TestActivePrefersIndexedCore(t *testing.T) {
	store := NewCoreStore(t.TempDir())
	core, err := store.Install(writeTempExe(t, "v1"), "core-v0.1.0")
	if err != nil {
		t.Fatal(err)
	}
	got, err := store.Active()
	if err != nil {
		t.Fatal(err)
	}
	if got.Path != core.Path || got.Version != "core-v0.1.0" || !got.Managed {
		t.Fatalf("unexpected active core: %+v", got)
	}
}

func TestActiveFallsBackToHighestInstalledWhenIndexMissing(t *testing.T) {
	root := t.TempDir()
	store := NewCoreStore(root)
	for _, version := range []string{"core-v0.1.0", "core-v0.2.0", "core-v0.1.9"} {
		if _, err := store.Install(writeTempExe(t, version), version); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Remove(store.IndexPath()); err != nil {
		t.Fatal(err)
	}
	got, err := store.Active()
	if err != nil {
		t.Fatal(err)
	}
	if got.Version != "core-v0.2.0" {
		t.Fatalf("expected highest installed version, got %q", got.Version)
	}
}

// 老用户机器上那个 58MB 上游内核必须仍然可用：迁移不是"删了重下"。
func TestActiveAdoptsLegacyCore(t *testing.T) {
	root := t.TempDir()
	legacy := filepath.Join(root, "runtime", "mihomo-"+runtime.GOOS+"-"+runtime.GOARCH+"-v3.exe")
	writeFile(t, legacy, "legacy upstream core")

	core, err := NewCoreStore(root).Active()
	if err != nil {
		t.Fatal(err)
	}
	if core.Managed {
		t.Fatal("legacy core must not be reported as managed")
	}
	if core.Path != legacy {
		t.Fatalf("expected legacy path %q, got %q", legacy, core.Path)
	}
}

func TestActiveWithoutAnyCoreReportsNotFound(t *testing.T) {
	_, err := NewCoreStore(t.TempDir()).Active()
	if !errors.Is(err, ErrBinaryNotFound) {
		t.Fatalf("expected ErrBinaryNotFound, got %v", err)
	}
}

func TestInstallKeepsPreviousAndRollbackSwaps(t *testing.T) {
	store := NewCoreStore(t.TempDir())
	first, err := store.Install(writeTempExe(t, "v1"), "core-v0.1.0")
	if err != nil {
		t.Fatal(err)
	}
	second, err := store.Install(writeTempExe(t, "v2"), "core-v0.2.0")
	if err != nil {
		t.Fatal(err)
	}
	index := store.Index()
	if index.Active != filepath.Base(second.Path) || index.Previous != filepath.Base(first.Path) {
		t.Fatalf("unexpected index after install: %+v", index)
	}
	if _, err := os.Stat(first.Path); err != nil {
		t.Fatalf("previous core must stay on disk for rollback: %v", err)
	}

	rolled, err := store.Rollback()
	if err != nil {
		t.Fatal(err)
	}
	if rolled.Path != first.Path {
		t.Fatalf("rollback should restore %q, got %q", first.Path, rolled.Path)
	}
	if store.Index().Active != filepath.Base(first.Path) {
		t.Fatalf("index not updated by rollback: %+v", store.Index())
	}
}

func TestRollbackWithoutPreviousFails(t *testing.T) {
	store := NewCoreStore(t.TempDir())
	if _, err := store.Install(writeTempExe(t, "v1"), "core-v0.1.0"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Rollback(); !errors.Is(err, ErrNoRollback) {
		t.Fatalf("expected ErrNoRollback, got %v", err)
	}
}

// 回退到 Bad 版本只会让每次启动在两个坏版本间空转，好版本被连带拉黑：
// 必须拒绝，指针保持不动，由用户重新下载修复。
func TestRollbackRefusesBadPrevious(t *testing.T) {
	store := NewCoreStore(t.TempDir())
	first, err := store.Install(writeTempExe(t, "v1"), "core-v0.1.0")
	if err != nil {
		t.Fatal(err)
	}
	second, err := store.Install(writeTempExe(t, "v2"), "core-v0.2.0")
	if err != nil {
		t.Fatal(err)
	}
	store.MarkBad("core-v0.1.0")
	if _, err := store.Rollback(); !errors.Is(err, ErrNoRollback) {
		t.Fatalf("expected ErrNoRollback for a bad previous, got %v", err)
	}
	if index := store.Index(); index.Active != filepath.Base(second.Path) || index.Previous != filepath.Base(first.Path) {
		t.Fatalf("index must stay untouched after refused rollback: %+v", index)
	}
}

func TestReinstallSameVersionKeepsPrevious(t *testing.T) {
	store := NewCoreStore(t.TempDir())
	if _, err := store.Install(writeTempExe(t, "v1"), "core-v0.1.0"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Install(writeTempExe(t, "v2"), "core-v0.2.0"); err != nil {
		t.Fatal(err)
	}
	// 重装修复当前版本（force）不应把回滚位顶掉。
	if _, err := store.Install(writeTempExe(t, "v2 again"), "core-v0.2.0"); err != nil {
		t.Fatal(err)
	}
	if previous := store.Index().Previous; previous != CoreFileName("core-v0.1.0") {
		t.Fatalf("rollback slot lost on reinstall: %q", previous)
	}
}

func TestGCKeepsActiveAndPrevious(t *testing.T) {
	store := NewCoreStore(t.TempDir())
	for _, version := range []string{"core-v0.0.1", "core-v0.1.0", "core-v0.2.0"} {
		if _, err := store.Install(writeTempExe(t, version), version); err != nil {
			t.Fatal(err)
		}
	}
	store.GC()
	for _, version := range []string{"core-v0.2.0", "core-v0.1.0"} {
		if _, ok := store.Has(version); !ok {
			t.Fatalf("%s should survive GC", version)
		}
	}
	if _, ok := store.Has("core-v0.0.1"); ok {
		t.Fatal("版本比 previous 更老的应该被回收")
	}
}

func TestDeleteLegacyRemovesOnlyLegacyFiles(t *testing.T) {
	root := t.TempDir()
	store := NewCoreStore(root)
	legacyRuntime := filepath.Join(root, "runtime", "mihomo-"+runtime.GOOS+"-"+runtime.GOARCH+"-v3.exe")
	legacyState := filepath.Join(root, "state", "mihomo.exe")
	writeFile(t, legacyRuntime, "old")
	writeFile(t, legacyState, "old")
	core, err := store.Install(writeTempExe(t, "new"), "core-v0.2.0")
	if err != nil {
		t.Fatal(err)
	}

	removed := store.DeleteLegacy()
	if len(removed) != 2 {
		t.Fatalf("expected 2 legacy files removed, got %v", removed)
	}
	if _, err := os.Stat(core.Path); err != nil {
		t.Fatalf("managed core must survive legacy cleanup: %v", err)
	}
}

func TestCorruptIndexFallsBackToDirectoryScan(t *testing.T) {
	root := t.TempDir()
	store := NewCoreStore(root)
	core, err := store.Install(writeTempExe(t, "v1"), "core-v0.1.0")
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, store.IndexPath(), "{not json")

	got, err := store.Active()
	if err != nil {
		t.Fatal(err)
	}
	if got.Path != core.Path {
		t.Fatalf("expected directory scan to recover %q, got %q", core.Path, got.Path)
	}
}

func TestMarkBadIsIdempotent(t *testing.T) {
	store := NewCoreStore(t.TempDir())
	store.MarkBad("core-v0.3.0")
	store.MarkBad("core-v0.3.0")
	if !store.IsBad("core-v0.3.0") {
		t.Fatal("version should be marked bad")
	}
	if len(store.Index().Bad) != 1 {
		t.Fatalf("bad list should not duplicate: %v", store.Index().Bad)
	}
}

// writeTempExe 造一个占位"内核"文件。真实可执行性由 VerifyCore 负责，
// CoreStore 只关心落盘与指针。
func writeTempExe(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "core.exe")
	if err := os.WriteFile(path, []byte(content), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

// 内核证明能跑之后，回滚位就该回收：磁盘上只留一份 38MB。
func TestPruneKeepsOnlyActiveCore(t *testing.T) {
	root := t.TempDir()
	store := NewCoreStore(root)
	legacy := filepath.Join(root, "runtime", "mihomo-"+runtime.GOOS+"-"+runtime.GOARCH+"-v3.exe")
	writeFile(t, legacy, "legacy core")
	if _, err := store.Install(writeTempExe(t, "v1"), "core-v0.1.0"); err != nil {
		t.Fatal(err)
	}
	active, err := store.Install(writeTempExe(t, "v2"), "core-v0.2.0")
	if err != nil {
		t.Fatal(err)
	}
	if !store.MarkVerified("core-v0.2.0") {
		t.Fatal("the active version must be markable")
	}

	removed := store.Prune()
	if len(removed) == 0 {
		t.Fatal("expected the rollback slot and the legacy core to be pruned")
	}
	installed := store.Installed()
	if len(installed) != 1 || installed[0].Path != active.Path {
		t.Fatalf("expected only the active core to remain, got %+v", installed)
	}
	if index := store.Index(); index.Previous != "" {
		t.Fatalf("previous pointer must be cleared after pruning: %+v", index)
	}
	if _, statErr := os.Stat(legacy); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatal("legacy core should be pruned together with the rollback slot")
	}
	if _, err := store.Active(); err != nil {
		t.Fatalf("active core must stay usable: %v", err)
	}
}

// 正在进行的运行时更新把自检产物暂存为 .incoming-*.exe；Prune/GC 不能把它
// 当残留删掉（否则后台启动维护/启动成功后的回收会让更新 Commit 找不到文件）。
func TestPruneKeepsStagedIncomingUpdate(t *testing.T) {
	root := t.TempDir()
	store := NewCoreStore(root)
	if _, err := store.Install(writeTempExe(t, "v1"), "core-v0.1.0"); err != nil {
		t.Fatal(err)
	}
	if !store.MarkVerified("core-v0.1.0") {
		t.Fatal("the active version must be markable")
	}
	coresDir := store.CoresDir()
	staged := filepath.Join(coresDir, ".incoming-staged.exe")
	staleOther := filepath.Join(coresDir, "core-v0.0.9.exe")
	staleTmp := filepath.Join(coresDir, "half-download.tmp")
	for _, path := range []string{staged, staleOther, staleTmp} {
		writeFile(t, path, "x")
	}
	store.Prune()
	if _, err := os.Stat(staged); err != nil {
		t.Fatalf("staged .incoming update must survive Prune: %v", err)
	}
	for _, path := range []string{staleOther, staleTmp} {
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s should still be pruned", filepath.Base(path))
		}
	}
}

// 超过保留窗口的 .incoming-* 是更新中途被杀留下的残骸：Prune/GC 必须能回收，
// 而不是要等到「下次 helper 重启再等满 1 小时」才有机会清掉；窗口内的暂存件
// （包括原子拷贝的 .incoming-copy-*.tmp）仍必须保留。
func TestPruneReclaimsAbandonedIncomingStage(t *testing.T) {
	root := t.TempDir()
	store := NewCoreStore(root)
	if _, err := store.Install(writeTempExe(t, "v1"), "core-v0.1.0"); err != nil {
		t.Fatal(err)
	}
	coresDir := store.CoresDir()
	abandoned := filepath.Join(coresDir, ".incoming-abandoned.exe")
	abandonedTmp := filepath.Join(coresDir, ".incoming-copy-abandoned.tmp")
	freshCopy := filepath.Join(coresDir, ".incoming-copy-fresh.tmp")
	for _, path := range []string{abandoned, abandonedTmp, freshCopy} {
		writeFile(t, path, "x")
	}
	old := time.Now().Add(-stagedCoreGrace - time.Minute)
	for _, path := range []string{abandoned, abandonedTmp} {
		if err := os.Chtimes(path, old, old); err != nil {
			t.Fatal(err)
		}
	}
	store.Prune()
	for _, path := range []string{abandoned, abandonedTmp} {
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("abandoned stage %s must be reclaimed by Prune", filepath.Base(path))
		}
	}
	if _, err := os.Stat(freshCopy); err != nil {
		t.Fatalf("fresh staged copy must survive Prune: %v", err)
	}
}

// 正在等待 Commit 的活阶段不能靠 mtime 判定：准备完成后可能等 h.mu 很久
// （startProxy 持锁）甚至跨休眠 >1h；Prune/GC 必须跳过已登记的 .incoming-*，
// 只有 Cancel/成功 Commit 后才允许按年龄回收。
func TestPrunePreservesLiveStagePastGraceUntilCancel(t *testing.T) {
	root := t.TempDir()
	store := NewCoreStore(root)
	if _, err := store.Install(writeTempExe(t, "v1"), "core-v0.1.0"); err != nil {
		t.Fatal(err)
	}
	live := filepath.Join(store.CoresDir(), ".incoming-live.exe")
	writeFile(t, live, "x")
	old := time.Now().Add(-stagedCoreGrace - time.Hour)
	if err := os.Chtimes(live, old, old); err != nil {
		t.Fatal(err)
	}
	markLiveStaged(live)
	t.Cleanup(func() { unmarkLiveStaged(live) })

	store.Prune()
	if _, err := os.Stat(live); err != nil {
		t.Fatalf("registered live stage must survive Prune regardless of mtime: %v", err)
	}
	store.GC()
	if _, err := os.Stat(live); err != nil {
		t.Fatalf("registered live stage must survive GC regardless of mtime: %v", err)
	}

	// Cancel 注销登记并删文件；成功 Commit 也走 Cancel，所以必须释放登记。
	st := &stagedUpdate{executablePath: live}
	st.Cancel()
	if isLiveStaged(live) {
		t.Fatal("Cancel must release the live-stage registration")
	}
	if _, err := os.Stat(live); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Cancel must remove the staged file: %v", err)
	}

	// 未登记的旧残骸仍按年龄由 Prune 回收。
	abandoned := filepath.Join(store.CoresDir(), ".incoming-abandoned.exe")
	writeFile(t, abandoned, "x")
	if err := os.Chtimes(abandoned, old, old); err != nil {
		t.Fatal(err)
	}
	store.Prune()
	if _, err := os.Stat(abandoned); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unregistered old stage must be reclaimed: %v", err)
	}
}

func TestVerifiedResetsOnEveryInstallAndRollback(t *testing.T) {
	store := NewCoreStore(t.TempDir())
	if _, err := store.Install(writeTempExe(t, "v1"), "core-v0.1.0"); err != nil {
		t.Fatal(err)
	}
	if store.Verified() {
		t.Fatal("a freshly installed core is not verified yet")
	}
	if !store.MarkVerified("core-v0.1.0") {
		t.Fatal("MarkVerified should accept the active version")
	}
	if !store.Verified() {
		t.Fatal("MarkVerified should mark the active core as verified")
	}

	if _, err := store.Install(writeTempExe(t, "v2"), "core-v0.2.0"); err != nil {
		t.Fatal(err)
	}
	if store.Verified() {
		t.Fatal("installing a new core must clear the verified flag")
	}

	if !store.MarkVerified("core-v0.2.0") {
		t.Fatal("MarkVerified should accept the newly installed version")
	}
	if _, err := store.Rollback(); err != nil {
		t.Fatal(err)
	}
	if store.Verified() {
		t.Fatal("rolling back must clear the verified flag")
	}
}

// 启动期间内核更新可能把 Active 换掉：此时不能把"没跑过的那个版本"标成已验证，
// 否则它的回滚位会被提前回收。
func TestMarkVerifiedOnlyAcceptsTheStartedVersion(t *testing.T) {
	store := NewCoreStore(t.TempDir())
	if _, err := store.Install(writeTempExe(t, "v1"), "core-v0.1.0"); err != nil {
		t.Fatal(err)
	}
	if store.MarkVerified("core-v9.9.9") {
		t.Fatal("a version that is not active must not be marked")
	}
	if store.Verified() {
		t.Fatal("the verified flag must stay clear")
	}
	if store.MarkVerified("") {
		t.Fatal("an empty version must be rejected")
	}
	if !store.MarkVerified("core-v0.1.0") {
		t.Fatal("the active version must be markable")
	}
	if !store.Verified() {
		t.Fatal("the active core should now be verified")
	}
}
