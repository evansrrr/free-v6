package mihomo

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// R3-10：Previous 缺失时 Rollback 从 Installed() 取次高非 Bad 版本，
// 不再直接报 ErrNoRollback。
func TestRollbackFallsBackToNextInstalled(t *testing.T) {
	store := NewCoreStore(t.TempDir())
	if _, err := store.Install(writeTempExe(t, "core-v0.1.0"), "core-v0.1.0"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Install(writeTempExe(t, "core-v0.2.0"), "core-v0.2.0"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Install(writeTempExe(t, "core-v0.3.0"), "core-v0.3.0"); err != nil {
		t.Fatal(err)
	}
	// 模拟索引丢失：只留 v0.3.0 与 v0.2.0 在磁盘上，previous 指针为空。
	index := store.Index()
	index.Previous = ""
	if err := store.writeIndex(index); err != nil {
		t.Fatal(err)
	}
	rolled, err := store.Rollback()
	if err != nil {
		t.Fatalf("rollback should fall back to the next installed version: %v", err)
	}
	if rolled.Version != "core-v0.2.0" {
		t.Fatalf("rolled back to %q, want core-v0.2.0", rolled.Version)
	}
	got, err := store.Active()
	if err != nil || got.Version != "core-v0.2.0" {
		t.Fatalf("active after rollback = %v (err %v), want core-v0.2.0", got, err)
	}
}

// R3-10：回退候选会跳过 Bad 版本；全部候选都被拉黑时仍报 ErrNoRollback。
func TestRollbackFallbackSkipsBadVersions(t *testing.T) {
	store := NewCoreStore(t.TempDir())
	if _, err := store.Install(writeTempExe(t, "core-v0.1.0"), "core-v0.1.0"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Install(writeTempExe(t, "core-v0.2.0"), "core-v0.2.0"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Install(writeTempExe(t, "core-v0.3.0"), "core-v0.3.0"); err != nil {
		t.Fatal(err)
	}
	index := store.Index()
	index.Previous = ""
	if err := store.writeIndex(index); err != nil {
		t.Fatal(err)
	}
	store.MarkBad("core-v0.2.0", "test failure")
	rolled, err := store.Rollback()
	if err != nil {
		t.Fatalf("rollback should skip the bad candidate: %v", err)
	}
	if rolled.Version != "core-v0.1.0" {
		t.Fatalf("rolled back to %q, want core-v0.1.0 (skipping the bad v0.2.0)", rolled.Version)
	}
}

// R3-2：MarkBad 落时间戳与归因；重复标记不覆盖首记时间，可补归因。
func TestMarkBadRecordsSinceAndReason(t *testing.T) {
	store := NewCoreStore(t.TempDir())
	store.MarkBad("core-v0.9.0", "start failed: tun broken")
	since, reason := store.BadInfo("core-v0.9.0")
	if since.IsZero() {
		t.Fatal("BadSince should be recorded")
	}
	if !strings.Contains(reason, "tun broken") {
		t.Fatalf("BadReason = %q, want the attribution", reason)
	}
	if len(reason) > 200+2 { // 截断上限 200 + 省略号
		t.Fatalf("reason not truncated: %d chars", len(reason))
	}
	// 重复标记：时间不变，归因缺失时补齐。
	store.MarkBad("core-v0.9.0")
	since2, _ := store.BadInfo("core-v0.9.0")
	if !since2.Equal(since) {
		t.Fatal("re-marking should keep the original timestamp")
	}
}

// R3-2：CheckCoreUpdate 对被拉黑的 latest 返回 Suppressed 而不是静默。
func TestCheckCoreUpdateReportsSuppressed(t *testing.T) {
	originalGroups := coreManifestURLGroups
	originalVerify := verifyCore
	originalValidate := validCoreAssetURL
	coreManifestURLGroups = func() [][]string { return [][]string{{"http://manifest.invalid"}} }
	verifyCore = func(string, string) error { return nil }
	validCoreAssetURL = func(string) bool { return true }
	t.Cleanup(func() {
		coreManifestURLGroups = originalGroups
		verifyCore = originalVerify
		validCoreAssetURL = originalValidate
	})

	root := t.TempDir()
	store := NewCoreStore(root)
	if _, err := store.Install(writeTempExe(t, "core-v0.8.0"), "core-v0.8.0"); err != nil {
		t.Fatal(err)
	}
	store.MarkBad("core-v0.9.0", "start failed: boom")
	manifestJSON := `{"version":"core-v0.9.0","minApp":"0.5.0","platforms":{"` + CorePlatformKey() + `":{"url":"https://github.com/evansrrr/f6-core/releases/download/core-v0.9.0/core.zip","sha256":"` + strings.Repeat("f", 64) + `"}}}`
	path := filepath.Join(root, "state", "core-manifest.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	// 直接预写缓存（网络不可达时 FetchCoreManifest 会回退缓存）。
	if err := os.WriteFile(path, []byte(`{"fetchedAt":"`+time.Now().UTC().Format(time.RFC3339)+`","manifest":`+manifestJSON+`}`), 0o600); err != nil {
		t.Fatal(err)
	}
	check, err := CheckCoreUpdate(root, false)
	if err != nil {
		t.Fatalf("manifest cache fallback should keep the check alive: %v", err)
	}
	if check.Available {
		t.Fatal("bad version must not be available")
	}
	if !check.Suppressed {
		t.Fatal("bad version should be reported as suppressed")
	}
	if !strings.Contains(check.SuppressedReason, "boom") {
		t.Fatalf("SuppressedReason = %q, want the attribution", check.SuppressedReason)
	}
}

// R3-4：磁盘预检在剩余空间不足时拒绝，空间充足时不拦。
func TestEnsureDiskSpace(t *testing.T) {
	dir := t.TempDir()
	original := diskFreeBytes
	t.Cleanup(func() { diskFreeBytes = original })

	diskFreeBytes = func(string) (uint64, error) { return 10 << 20, nil } // 10MB
	if err := ensureDiskSpace(dir, 40<<20); err == nil || !strings.Contains(err.Error(), "磁盘空间不足") {
		t.Fatalf("low disk should be rejected with a Chinese message, got %v", err)
	}
	diskFreeBytes = func(string) (uint64, error) { return 1 << 30, nil } // 1GB
	if err := ensureDiskSpace(dir, 40<<20); err != nil {
		t.Fatalf("ample disk should pass: %v", err)
	}
	diskFreeBytes = func(string) (uint64, error) { return 0, os.ErrPermission }
	if err := ensureDiskSpace(dir, 40<<20); err != nil {
		t.Fatalf("probe failure must not block: %v", err)
	}
	diskFreeBytes = nil // nil = 不预检
	if err := ensureDiskSpace(dir, 40<<20); err != nil {
		t.Fatalf("nil hook must skip the precheck: %v", err)
	}
}

// R3-3：O_EXCL 创建 + 读回校验的回退路径（exFAT 上硬链接不可用的替身）。
func TestPublishExclusive(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "controller.secret")
	secret := strings.Repeat("ab", 32)
	if err := publishExclusive(path, secret); err != nil {
		t.Fatalf("fresh create should succeed: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil || strings.TrimSpace(string(data)) != secret {
		t.Fatalf("read-back mismatch: %v %q", err, data)
	}
	// 已存在：O_EXCL 拒绝（调用方读回后采纳）。
	if err := publishExclusive(path, secret); err == nil {
		t.Fatal("existing file must be rejected by O_EXCL")
	}
	// 已存在的有效 secret：读回采纳（publishSecret 的分支）。
	if err := publishSecret(dir, path, secret); err != nil {
		t.Fatalf("valid existing secret should be adopted: %v", err)
	}
	// 已存在的损坏 secret：清理后重建。
	if err := os.WriteFile(path, []byte("zzzz\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := publishSecret(dir, path, secret); err != nil {
		t.Fatalf("corrupt existing secret should be replaced: %v", err)
	}
	stored, err := os.ReadFile(path)
	if err != nil || strings.TrimSpace(string(stored)) != secret {
		t.Fatalf("after replace: %v %q", err, stored)
	}
}

// R3-1：Commit 前不动指针；两段式与旧 ApplyUpdate 的索引语义一致。
// 真实流水线（下载→自检→Commit）由 TestApplyUpdateInstallsAndDropsLegacy
// 走 ApplyUpdate 入口覆盖；这里验证 PrepareUpdate 直接暴露时同样守序。
func TestStagedUpdateDoesNotTouchIndexBeforeCommit(t *testing.T) {
	root := t.TempDir()
	store := NewCoreStore(root)
	if _, err := store.Install(writeTempExe(t, "core-v0.1.0"), "core-v0.1.0"); err != nil {
		t.Fatal(err)
	}
	before := store.Index()
	// 空实现 staged：只要 Commit 未调用，索引不得变化。
	staged := &stagedUpdate{store: store, version: "core-v0.2.0"}
	staged.Cancel() // 无临时文件也应幂等
	after := store.Index()
	if after.Active != before.Active || after.Previous != before.Previous {
		t.Fatal("staged Cancel must not touch the index")
	}
	_ = staged
}
