package mihomo

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

// indexSnapshot 是"指针不动"承诺的完整快照：承诺的字段一个不落。
type indexSnapshot struct {
	Active, Previous, Version string
	VerifiedAtSet             bool
	Bad                       []string
}

func snapshotIndex(s *CoreStore) indexSnapshot {
	index := s.Index()
	return indexSnapshot{
		Active: index.Active, Previous: index.Previous, Version: index.Version,
		VerifiedAtSet: !index.VerifiedAt.IsZero(),
		Bad:           append([]string(nil), index.Bad...),
	}
}

func assertSameIndex(t *testing.T, before, after indexSnapshot) {
	t.Helper()
	if after.Active != before.Active || after.Previous != before.Previous || after.Version != before.Version {
		t.Fatalf("index pointer moved after a failed update: before %+v after %+v", before, after)
	}
	if after.VerifiedAtSet != before.VerifiedAtSet {
		t.Fatalf("verifiedAt changed after a failed update: before %v after %v", before.VerifiedAtSet, after.VerifiedAtSet)
	}
	if strings.Join(after.Bad, ",") != strings.Join(before.Bad, ",") {
		t.Fatalf("bad list changed after a failed update: before %v after %v", before.Bad, after.Bad)
	}
}

func incomingLeftovers(s *CoreStore) []string {
	var leftovers []string
	entries, err := os.ReadDir(s.CoresDir())
	if err != nil {
		return nil
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".incoming-") || strings.HasSuffix(strings.ToLower(entry.Name()), ".tmp") {
			leftovers = append(leftovers, entry.Name())
		}
	}
	return leftovers
}

// startServing 起一个返回固定字节的本地服务器，返回其 URL；测试结束时关闭。
func startServing(t *testing.T, payload []byte) string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(payload)
	}))
	t.Cleanup(server.Close)
	return server.URL
}

// startDeadServer 起一个立刻关闭的监听地址：对它的连接必然被拒。
func startDeadServer(t *testing.T) string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	server.Close()
	return server.URL
}

// R4-4(a)：更新流水线在任何一步失败都不能动现有内核——指针、回滚位、
// 验证时间、bad 列表全部保持原样。这是"装失败至少还能用旧版"的承诺。
//
// 下载失败路径：清单承诺 v0.2.0，资产地址不可达（服务已关闭 → 连接被拒）。
func TestApplyUpdateDownloadFailureLeavesIndexUntouched(t *testing.T) {
	root := t.TempDir()
	store := NewCoreStore(root)
	if _, err := store.Install(writeTempExe(t, "v1"), "core-v0.1.0"); err != nil {
		t.Fatal(err)
	}
	if !store.MarkVerified("core-v0.1.0") {
		t.Fatal("precondition: mark verified")
	}
	store.MarkBad("core-v0.0.9", "history")
	before := snapshotIndex(store)

	dead := startDeadServer(t)
	manifest, err := parseCoreManifest(manifestJSON(t, "core-v0.2.0", dead, strings.Repeat("a", 64)))
	if err != nil {
		t.Fatal(err)
	}
	originalValidate := validCoreAssetURL
	validCoreAssetURL = func(string) bool { return true }
	t.Cleanup(func() { validCoreAssetURL = originalValidate })

	if _, err := store.ApplyUpdate(context.Background(), manifest, false, nil); err == nil {
		t.Fatal("expected the update to fail on an unreachable asset")
	}
	after := snapshotIndex(store)
	assertSameIndex(t, before, after)
	if leftovers := incomingLeftovers(store); len(leftovers) != 0 {
		t.Fatalf("failed prepare must clean its temp files, left: %v", leftovers)
	}
}

// R4-4(a) 续：自检失败（假内核装上会跑不起来）同样不动指针，且不留残骸。
func TestApplyUpdateVerifyFailureLeavesIndexUntouched(t *testing.T) {
	root := t.TempDir()
	store := NewCoreStore(root)
	if _, err := store.Install(writeTempExe(t, "v1"), "core-v0.1.0"); err != nil {
		t.Fatal(err)
	}
	if !store.MarkVerified("core-v0.1.0") {
		t.Fatal("precondition: mark verified")
	}
	before := snapshotIndex(store)

	archive := coreZipBytes(t, "promising but broken core")
	server := startServing(t, archive)
	manifest, err := parseCoreManifest(manifestJSON(t, "core-v0.2.0", server, sha256Hex(archive)))
	if err != nil {
		t.Fatal(err)
	}
	originalVerify := verifyCore
	verifyCore = func(string, string) error { return errors.New("内核无法执行（注入的测试失败）") }
	t.Cleanup(func() { verifyCore = originalVerify })
	originalValidate := validCoreAssetURL
	validCoreAssetURL = func(string) bool { return true }
	t.Cleanup(func() { validCoreAssetURL = originalValidate })

	if _, err := store.ApplyUpdate(context.Background(), manifest, false, nil); err == nil {
		t.Fatal("expected the verify step to fail the update")
	}
	after := snapshotIndex(store)
	assertSameIndex(t, before, after)
	if leftovers := incomingLeftovers(store); len(leftovers) != 0 {
		t.Fatalf("failed verify must clean the extracted exe, left: %v", leftovers)
	}
}
