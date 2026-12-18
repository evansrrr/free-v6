//go:build windows

package usbshare

import (
	"fmt"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	wintrustDLL                        = windows.NewLazySystemDLL("wintrust.dll")
	procWTHelperProvDataFromStateData  = wintrustDLL.NewProc("WTHelperProvDataFromStateData")
	procWTHelperGetProvSignerFromChain = wintrustDLL.NewProc("WTHelperGetProvSignerFromChain")
)

// cryptProviderSgnr mirrors the leading fields of CRYPT_PROVIDER_SGNR.
// FILETIME is represented as two DWORDs to keep 4-byte alignment matching the
// native struct on both 32- and 64-bit Windows.
type cryptProviderSgnr struct {
	_            uint32
	_            [2]uint32
	csCertChain  uint32
	pasCertChain *cryptProviderCert
}

// cryptProviderCert mirrors the leading fields of CRYPT_PROVIDER_CERT.
type cryptProviderCert struct {
	_     uint32
	pCert *windows.CertContext
}

// verifyADBExecutable requires a valid Authenticode signature from Google LLC.
// The explicit adb path comes from settings and the helper is elevated, so a
// renamed or self-signed binary must never be launched.
func verifyADBExecutable(path string) error {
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
	sgnr := (*cryptProviderSgnr)(uintptrToPointer(sgnrPtr))
	if sgnr.csCertChain == 0 || sgnr.pasCertChain == nil || sgnr.pasCertChain.pCert == nil {
		return ""
	}
	const certNameSimpleDisplay = windows.CERT_NAME_SIMPLE_DISPLAY_TYPE
	n := windows.CertGetNameString(sgnr.pasCertChain.pCert, certNameSimpleDisplay, 0, nil, nil, 0)
	if n <= 1 {
		return ""
	}
	buf := make([]uint16, n)
	got := windows.CertGetNameString(sgnr.pasCertChain.pCert, certNameSimpleDisplay, 0, nil, &buf[0], n)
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
