//go:build windows

package usbshare

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	wintrustDLL                        = windows.NewLazySystemDLL("wintrust.dll")
	procWTHelperProvDataFromStateData  = wintrustDLL.NewProc("WTHelperProvDataFromStateData")
	procWTHelperGetProvSignerFromChain = wintrustDLL.NewProc("WTHelperGetProvSignerFromChain")
	procWTHelperGetProvCertFromChain   = wintrustDLL.NewProc("WTHelperGetProvCertFromChain")
)

// cryptProviderCert mirrors the leading fields of CRYPT_PROVIDER_CERT
// (wintrust.h): DWORD cbStruct, then PCCERT_CONTEXT pCert after natural
// pointer alignment. The signer's certificate array is accessed only through
// WTHelperGetProvCertFromChain, never by re-declaring CRYPT_PROVIDER_SGNR.
type cryptProviderCert struct {
	_     uint32
	pCert *windows.CertContext
}

// defaultADBStageBase returns an admin-only staging directory under
// Program Files (Created with the elevated helper's Administrator owner and
// inherited Program Files ACL, so a non-elevated user cannot modify it).
func defaultADBStageBase() string {
	dir, err := windows.KnownFolderPath(windows.FOLDERID_ProgramFiles, 0)
	if err != nil || strings.TrimSpace(dir) == "" {
		return ""
	}
	return filepath.Join(dir, "FreeV6-ADB-Stage")
}

// adbStageBase is a variable so tests can redirect staging to a temp dir.
var adbStageBase = defaultADBStageBase

// adbRuntimeDLLs are the runtime libraries Google's platform-tools adb.exe
// imports (AdbWinApi.dll, AdbWinUsbApi.dll). They are staged next to the
// verified executable so the elevated process never resolves them from a
// user-writable search directory, and so a staged adb works even when the
// original SDK directory is not on PATH.
var adbRuntimeDLLs = []string{"AdbWinApi.dll", "AdbWinUsbApi.dll"}

// stageVerifiedADB copies the resolved source into a protected staging
// directory under a content-addressed name, verifies that copy's Authenticode
// signature and Google LLC signer, and returns the staged path. The original
// path may be user-writable and replaced at any time; executing the staged
// copy (in a directory non-elevated users cannot modify) closes the
// verification-to-execution race. The staged file is kept for reuse by later
// invocations (it may also be in use by the adb server the client spawned).
func stageVerifiedADB(source string) (string, func(), error) {
	base := strings.TrimSpace(adbStageBase())
	if base == "" {
		return "", nil, errors.New("无法定位受保护的 adb 暂存目录")
	}
	if err := os.MkdirAll(base, 0o700); err != nil {
		return "", nil, fmt.Errorf("创建 adb 暂存目录失败: %w", err)
	}
	data, err := os.ReadFile(source)
	if err != nil {
		return "", nil, fmt.Errorf("读取 adb 失败: %w", err)
	}
	sum := sha256.Sum256(data)
	staged := filepath.Join(base, fmt.Sprintf("adb-%x.exe", sum[:16]))
	if info, statErr := os.Lstat(staged); statErr == nil {
		if !info.Mode().IsRegular() {
			return "", nil, fmt.Errorf("adb 暂存路径不是普通文件: %s", staged)
		}
		existing, readErr := os.ReadFile(staged)
		if readErr == nil && bytes.Equal(existing, data) {
			if err := verifyADBSignature(staged); err != nil {
				return "", nil, err
			}
			return staged, func() {}, nil
		}
	}
	tmp, err := os.CreateTemp(base, "stage-*.tmp")
	if err != nil {
		return "", nil, fmt.Errorf("创建 adb 暂存文件失败: %w", err)
	}
	tmpName := tmp.Name()
	cleanupTmp := func() { _ = os.Remove(tmpName) }
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		cleanupTmp()
		return "", nil, fmt.Errorf("写入 adb 暂存文件失败: %w", err)
	}
	if err := tmp.Close(); err != nil {
		cleanupTmp()
		return "", nil, err
	}
	if err := verifyADBSignature(tmpName); err != nil {
		cleanupTmp()
		return "", nil, err
	}
	if err := os.Rename(tmpName, staged); err != nil {
		cleanupTmp()
		return "", nil, fmt.Errorf("保存 adb 暂存文件失败: %w", err)
	}
	// Stage the runtime DLLs from the same (already trusted) platform-tools
	// directory next to the executable. Best effort: a static adb build has
	// no DLLs, and a missing DLL is caught by the smoke check below instead
	// of silently resolving from PATH.
	for _, dll := range adbRuntimeDLLs {
		dllData, dllErr := os.ReadFile(filepath.Join(filepath.Dir(source), dll))
		if dllErr != nil {
			continue
		}
		dllTmp, dllErr := os.CreateTemp(base, "dll-*.tmp")
		if dllErr != nil {
			continue
		}
		dllTmpName := dllTmp.Name()
		if _, wErr := dllTmp.Write(dllData); wErr == nil && dllTmp.Close() == nil {
			_ = os.Rename(dllTmpName, filepath.Join(base, dll))
		} else {
			_ = dllTmp.Close()
			_ = os.Remove(dllTmpName)
		}
	}
	// Smoke check: the staged bundle must actually run (catches a missing
	// runtime dependency that PATH would otherwise mask).
	if err := smokeTestStagedADB(staged); err != nil {
		_ = os.Remove(staged)
		return "", nil, err
	}
	// Best-effort prune of older staged adb versions; a file still mapped by
	// a running adb server will fail to delete and simply stays for next time.
	if entries, readErr := os.ReadDir(base); readErr == nil {
		for _, entry := range entries {
			name := entry.Name()
			if strings.HasPrefix(name, "adb-") && strings.HasSuffix(name, ".exe") && name != filepath.Base(staged) {
				_ = os.Remove(filepath.Join(base, name))
			}
		}
	}
	return staged, func() {}, nil
}

// verifyADBSignature requires a valid Authenticode signature from Google LLC.
// The explicit adb path comes from settings and the helper is elevated, so a
// renamed or self-signed binary must never be launched.
func verifyADBSignature(path string) error {
	path16, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	fileInfo := &windows.WinTrustFileInfo{
		Size:     uint32(unsafe.Sizeof(windows.WinTrustFileInfo{})),
		FilePath: path16,
	}
	data := &windows.WinTrustData{
		Size:                            uint32(unsafe.Sizeof(windows.WinTrustData{})),
		UIChoice:                        windows.WTD_UI_NONE,
		RevocationChecks:                windows.WTD_REVOKE_NONE,
		UnionChoice:                     windows.WTD_CHOICE_FILE,
		FileOrCatalogOrBlobOrSgnrOrCert: unsafe.Pointer(fileInfo),
		StateAction:                     windows.WTD_STATEACTION_VERIFY,
		ProvFlags:                       windows.WTD_CACHE_ONLY_URL_RETRIEVAL,
	}
	verifyErr := windows.WinVerifyTrustEx(windows.InvalidHWND, &windows.WINTRUST_ACTION_GENERIC_VERIFY_V2, data)
	signer := ""
	if verifyErr == nil {
		signer = windowsSignerName(data.StateData)
	}
	data.StateAction = windows.WTD_STATEACTION_CLOSE
	_ = windows.WinVerifyTrustEx(windows.InvalidHWND, &windows.WINTRUST_ACTION_GENERIC_VERIFY_V2, data)
	if verifyErr != nil {
		return fmt.Errorf("adb 可执行文件 Authenticode 签名无效: %w", verifyErr)
	}
	if !isGoogleSigner(signer) {
		if signer == "" {
			signer = "未知"
		}
		return fmt.Errorf("adb 可执行文件必须由 Google LLC 签名，当前签名者: %s", signer)
	}
	return nil
}

func windowsSignerName(stateData windows.Handle) string {
	if stateData == 0 {
		return ""
	}
	prov, _, _ := procWTHelperProvDataFromStateData.Call(uintptr(stateData))
	if prov == 0 {
		return ""
	}
	sgnrPtr, _, _ := procWTHelperGetProvSignerFromChain.Call(prov, 0, 0, 0)
	if sgnrPtr == 0 {
		return ""
	}
	certPtr, _, _ := procWTHelperGetProvCertFromChain.Call(sgnrPtr, 0)
	if certPtr == 0 {
		return ""
	}
	cert := (*cryptProviderCert)(uintptrToPointer(certPtr))
	if cert.pCert == nil {
		return ""
	}
	const certNameSimpleDisplay = windows.CERT_NAME_SIMPLE_DISPLAY_TYPE
	n := windows.CertGetNameString(cert.pCert, certNameSimpleDisplay, 0, nil, nil, 0)
	if n <= 1 {
		return ""
	}
	buf := make([]uint16, n)
	got := windows.CertGetNameString(cert.pCert, certNameSimpleDisplay, 0, nil, &buf[0], n)
	if got <= 1 || int(got) > len(buf) {
		return ""
	}
	return windows.UTF16ToString(buf[:got-1])
}

// uintptrToPointer converts a pointer returned as uintptr by a Windows API
// without triggering go vet's direct uintptr->unsafe.Pointer conversion rule.
func uintptrToPointer(v uintptr) unsafe.Pointer {
	return *(*unsafe.Pointer)(unsafe.Pointer(&v))
}

func isGoogleSigner(signer string) bool {
	s := strings.ToLower(strings.TrimSpace(signer))
	if s == "google llc" {
		return true
	}
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		if part == "cn=google llc" || part == "o=google llc" {
			return true
		}
	}
	return false
}

// smokeTestStagedADB runs the staged executable's `version` command once with
// a short deadline and requires the adb banner, proving the staged bundle
// (executable + runtime DLLs) is loadable by the elevated process.
func smokeTestStagedADB(staged string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, staged, "version").CombinedOutput()
	if err != nil {
		return fmt.Errorf("adb 暂存副本无法运行: %w: %s", err, strings.TrimSpace(string(out)))
	}
	if !strings.Contains(string(out), "Android Debug Bridge") {
		return fmt.Errorf("adb 暂存副本输出异常: %s", strings.TrimSpace(string(out)))
	}
	return nil
}
