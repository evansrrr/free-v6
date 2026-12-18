//go:build windows

package usbshare

import "testing"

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
