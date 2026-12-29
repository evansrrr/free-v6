package appupdate

import (
	"crypto/ed25519"
	"encoding/base64"
	"testing"
)

// FuzzVerifyWith feeds arbitrary manifest / signature-envelope bytes to the
// update-manifest verifier (the trust boundary for self-update). It must
// never panic on malformed envelopes; a valid envelope must verify
// deterministically and must never verify with an empty key set.
func FuzzVerifyWith(f *testing.F) {
	// Deterministic test-only key (all-zero seed) so the seeded valid envelope
	// below exercises the success path; production keys come from keys.go.
	priv := ed25519.NewKeyFromSeed(make([]byte, ed25519.SeedSize))
	pub := priv.Public().(ed25519.PublicKey)
	keySet := map[string]ed25519.PublicKey{"test": pub}
	manifest := []byte(`{"version":"1.0.0"}`)
	validEnvelope := "v1.test." + base64.StdEncoding.EncodeToString(ed25519.Sign(priv, manifest))

	seeds := [][2]string{
		{string(manifest), validEnvelope},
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
		if err := VerifyWith(keySet, manifest, envelope); err != nil {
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
