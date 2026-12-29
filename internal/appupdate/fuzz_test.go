package appupdate

import (
	"crypto/ed25519"
	"testing"
)

// FuzzVerifyWith feeds arbitrary manifest / signature-envelope bytes to the
// update-manifest verifier (the trust boundary for self-update). It must
// never panic on malformed envelopes, and a successful verification must be
// deterministic and impossible without a key set.
func FuzzVerifyWith(f *testing.F) {
	seeds := [][2]string{
		{"", ""},
		{"{\"version\":\"1.0.0\"}", ""},
		{"{\"version\":\"1.0.0\"}", "garbage"},
		{"{\"version\":\"1.0.0\"}", "v1.key."},
		{"{\"version\":\"1.0.0\"}", "v1.key.AAAA"},
		{"{\"version\":\"1.0.0\"}", "v1.." + string(make([]byte, 88))},
		{"{}", "v2.key.c2ln"},
	}
	for _, seed := range seeds {
		f.Add([]byte(seed[0]), []byte(seed[1]))
	}
	f.Fuzz(func(t *testing.T, manifest, envelope []byte) {
		_ = EnvelopeKeyID(envelope)
		keySet := map[string]ed25519.PublicKey{
			"test": make(ed25519.PublicKey, ed25519.PublicKeySize),
		}
		err := VerifyWith(keySet, manifest, envelope)
		if err != nil {
			return
		}
		if err := VerifyWith(keySet, manifest, envelope); err != nil {
			t.Fatalf("verification not deterministic: %v", err)
		}
		if err := VerifyWith(nil, manifest, envelope); err == nil {
			t.Fatal("envelope verified with an empty key set")
		}
	})
}
