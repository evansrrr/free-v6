package mihomo

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

// stubManifestSignature 把候选 URL 指向本地服务器，并把验签换成可控桩。
// 返回一个指针：最后一次传给验签的清单字节（用来断言"先验签后解析"）。
func stubManifestSignature(t *testing.T, manifest []byte, signature []byte, verifyErr error) (*[]byte, *string) {
	t.Helper()
	var verified []byte
	var fetchedSigPath string
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		switch {
		case strings.HasSuffix(request.URL.Path, ".sig"):
			fetchedSigPath = request.URL.Path
			if signature == nil {
				http.NotFound(writer, request)
				return
			}
			_, _ = writer.Write(signature)
		case strings.HasSuffix(request.URL.Path, "core.json"):
			_, _ = writer.Write(manifest)
		default:
			http.NotFound(writer, request)
		}
	}))
	t.Cleanup(server.Close)

	originalGroups := coreManifestURLGroups
	coreManifestURLGroups = func() [][]string { return [][]string{{server.URL + "/core.json"}} }
	t.Cleanup(func() { coreManifestURLGroups = originalGroups })

	originalVerify := verifyCoreManifest
	verifyCoreManifest = func(data, envelope []byte) error {
		verified = append([]byte(nil), data...)
		return verifyErr
	}
	t.Cleanup(func() { verifyCoreManifest = originalVerify })

	return &verified, &fetchedSigPath
}

func TestCoreManifestFetchesAndVerifiesSignature(t *testing.T) {
	manifest := manifestJSON(t, "core-v0.3.0", "https://github.com/evansrrr/f6-core/releases/download/core-v0.3.0/core.zip", strings.Repeat("a", 64))
	verified, sigPath := stubManifestSignature(t, manifest, []byte("v1.2026-11.c2ln"), nil)

	got, err := FetchCoreManifest(t.TempDir(), true)
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}
	if got.Version != "core-v0.3.0" {
		t.Fatalf("version = %q", got.Version)
	}
	if *sigPath != "/core.json.sig" {
		t.Fatalf("signature fetched from %q, want /core.json.sig", *sigPath)
	}
	if string(*verified) != string(manifest) {
		t.Fatal("the verifier must receive the exact manifest bytes")
	}
}

// 签名存在但验不过：无论开关都必须拒绝，且不能落缓存。
func TestCoreManifestRejectsBadSignature(t *testing.T) {
	manifest := manifestJSON(t, "core-v0.3.0", "https://github.com/evansrrr/f6-core/releases/download/core-v0.3.0/core.zip", strings.Repeat("a", 64))
	stubManifestSignature(t, manifest, []byte("v1.2026-11.bad"), errors.New("签名校验失败"))

	root := t.TempDir()
	if _, err := FetchCoreManifest(root, true); err == nil {
		t.Fatal("a bad signature must fail the fetch")
	} else if !strings.Contains(err.Error(), "签名") {
		t.Fatalf("error should mention the signature, got %v", err)
	}
	if _, statErr := os.Stat(coreManifestCachePath(root)); statErr == nil {
		t.Fatal("a rejected manifest must not be cached")
	}
}

// 签名缺失：coreSignatureRequired=false 时放行（过渡期），true 时拒绝（A2 生效后）。
func TestCoreManifestMissingSignatureRespectsTheSwitch(t *testing.T) {
	manifest := manifestJSON(t, "core-v0.3.0", "https://github.com/evansrrr/f6-core/releases/download/core-v0.3.0/core.zip", strings.Repeat("a", 64))
	stubManifestSignature(t, manifest, nil, nil)

	original := coreSignatureRequired
	t.Cleanup(func() { coreSignatureRequired = original })

	coreSignatureRequired = false
	if _, err := FetchCoreManifest(t.TempDir(), true); err != nil {
		t.Fatalf("transitional mode must accept an unsigned manifest: %v", err)
	}

	coreSignatureRequired = true
	if _, err := FetchCoreManifest(t.TempDir(), true); err == nil {
		t.Fatal("strict mode must reject an unsigned manifest")
	} else if !strings.Contains(err.Error(), "缺少签名") {
		t.Fatalf("error should say the signature is missing, got %v", err)
	}
}

// 默认配置必须是严格模式：f6-core 的发布链从 core-v0.3.0 起就带 core.json.sig，
// 回退到过渡态会重新打开"镜像把 .sig 摘掉就绕过"的降级通道。
func TestCoreManifestRequiresSignatureByDefault(t *testing.T) {
	if !coreSignatureRequired {
		t.Fatal("coreSignatureRequired must stay true now that f6-core publishes core.json.sig")
	}
}
