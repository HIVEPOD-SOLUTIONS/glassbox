package lib

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"strings"
	"testing"
	"time"

	"glassbox/lib/kms"
	"glassbox/lib/kms/kmstest"
)

func env(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func kmsEnv(extra map[string]string) func(string) string {
	m := map[string]string{"GLASSBOX_KEY_PROVIDER": "aws-kms"}
	for k, v := range extra {
		m[k] = v
	}
	return env(m)
}

func TestKMSSignerVerifiesWithVerifySig(t *testing.T) {
	f := kmstest.New()
	pub := f.AddEd25519("log-key")
	s, err := SignerFromConfig(context.Background(), RoleLog, kmsEnv(map[string]string{"GLASSBOX_LOG_KMS_KEY": "log-key"}), f)
	if err != nil {
		t.Fatal(err)
	}
	if !s.IsRemote() || s.Priv != nil {
		t.Fatal("KMS signer must hold no private key")
	}
	if s.DID != DIDFromPub(pub) {
		t.Fatal("DID not derived from the KMS public key")
	}
	// Record, approval and checkpoint all verify with the ordinary verifiers.
	rec := NewRecord("donation.received", s.DID, "don_1", map[string]any{"amount": 5})
	if err := rec.Sign(s); err != nil {
		t.Fatal(err)
	}
	if err := rec.VerifySignature(); err != nil {
		t.Fatalf("record: %v", err)
	}
	cp, err := SignCheckpointE(s, "glassbox", 3, EmptyRoot(), "2026-12-01T00:00:00Z")
	if err != nil || cp.Verify() != nil {
		t.Fatalf("checkpoint: %v %v", err, cp.Verify())
	}
	ap := Approval{CaseID: "c1", AmountUSD: 10, Expires: time.Now().Add(time.Hour).UTC().Format(time.RFC3339)}
	if err := ap.Sign(s); err != nil {
		t.Fatal(err)
	}
	if err := ap.Verify(s.DID, "c1", time.Now()); err != nil {
		t.Fatalf("approval: %v", err)
	}
	// DID is cached: one GetPublicKey at start, none per signature.
	if f.Calls("GetPublicKey") != 1 {
		t.Fatalf("GetPublicKey called %d times", f.Calls("GetPublicKey"))
	}
}

// Local keys sign byte-for-byte the same as before (Ed25519 is deterministic).
func TestLocalSignerUnchanged(t *testing.T) {
	s := DevSigner("x")
	msg := []byte("msg")
	got, err := s.SignE(msg)
	if err != nil || got != s.Sign(msg) {
		t.Fatal("SignE differs from Sign for a local key")
	}
	if s.IsRemote() {
		t.Fatal("local signer reports remote")
	}
	// The KMS (RAW Ed25519) signature equals the local one for the same key: same algorithm.
	f := kmstest.New()
	f.AddEd25519("k")
	rs, _ := NewKMSSigner(context.Background(), f, "k")
	sig, _ := rs.SignE(msg)
	if err := VerifySig(rs.DID, sig, msg); err != nil {
		t.Fatal(err)
	}
}

func TestSignPanicsOnlyForRemoteLegacyPath(t *testing.T) {
	f := kmstest.New()
	f.AddEd25519("k")
	rs, _ := NewKMSSigner(context.Background(), f, "k")
	defer func() {
		if recover() == nil {
			t.Fatal("legacy Sign on a KMS signer must not return a made-up signature")
		}
	}()
	rs.Sign([]byte("x"))
}

func TestKMSErrorsPropagate(t *testing.T) {
	f := kmstest.New()
	f.AddEd25519("k")
	s, _ := NewKMSSigner(context.Background(), f, "k")
	f.FailNext = errors.New("AccessDeniedException: no kms:Sign")
	rec := NewRecord("donation.received", s.DID, "d", map[string]any{"a": 1})
	err := rec.Sign(s)
	if err == nil || !strings.Contains(err.Error(), "AccessDenied") || rec.Sig != "" {
		t.Fatalf("got %v, sig %q", err, rec.Sig)
	}
	f.FailNext = errors.New("ThrottlingException")
	if _, err := SignCheckpointE(s, "l", 0, EmptyRoot(), "t"); err == nil {
		t.Fatal("checkpoint error swallowed")
	}
	f.FailNext = errors.New("KMSInternalException")
	ap := Approval{CaseID: "c"}
	if err := ap.Sign(s); err == nil || ap.Sig != "" {
		t.Fatal("approval error swallowed")
	}
}

func TestKMSMessageSizeLimit(t *testing.T) {
	f := kmstest.New()
	f.AddEd25519("k")
	s, _ := NewKMSSigner(context.Background(), f, "k")
	sizeOf := func(r Record) int { r.Signer = s.DID; b, _ := r.signingBytes(); return len(b) }

	// Typical records are far below the limit.
	small := NewRecord("case.decision", s.DID, "app_0123456789", map[string]any{
		"case_id": "app_0123456789", "outcome": "approved", "reason_code": "rule_match", "needs_human": false, "amount": 250,
		"rule": "emergency-rent@1", "rule_id": "emergency-rent", "rule_version": 1, "program": "emergency-rent", "facts_hash": SHA256Hex([]byte("f"))})
	if n := sizeOf(small); n > 1024 {
		t.Fatalf("typical decision is %d bytes", n)
	}
	t.Logf("typical case.decision signing message: %d bytes", sizeOf(small))

	// A model.manifest lists every change; the schema has no maxItems, and the log accepts 1 MiB.
	changes := func(n int) []any {
		out := make([]any, n)
		for i := range out {
			out[i] = map[string]any{"type": "quantize", "tool": "llama.cpp@b1234", "output_digest": SHA256Hex([]byte{byte(i)})}
		}
		return out
	}
	manifest := func(n int) Record {
		return NewRecord("model.manifest", s.DID, "model_x", map[string]any{
			"model": "m", "digest": SHA256Hex([]byte("m")), "source": "pub/repo@abc", "license": "apache-2.0", "parent": nil, "changes": changes(n), "signed_with": s.DID})
	}
	maxOK := 0
	for n := 0; n < 200; n++ {
		if sizeOf(manifest(n)) <= kms.MaxRawMessage {
			maxOK = n
		}
	}
	t.Logf("a model.manifest signs through KMS with at most %d change entries (4096-byte limit)", maxOK)

	big := manifest(maxOK + 1)
	err := big.Sign(s)
	if !errors.Is(err, kms.ErrMessageTooLarge) {
		t.Fatalf("oversize record must fail with ErrMessageTooLarge, got %v", err)
	}
	if !strings.Contains(err.Error(), "model.manifest") || big.Sig != "" {
		t.Fatalf("error should name the record type and leave no signature: %v", err)
	}
	if f.Calls("Sign") != 0 {
		t.Fatal("oversize message reached KMS")
	}
	ok := manifest(maxOK)
	if err := ok.Sign(s); err != nil || ok.VerifySignature() != nil {
		t.Fatalf("record at the limit: %v", err)
	}
	// Checkpoint notes are tiny (about 150 bytes) regardless of log size.
	note := checkpointNote("glassbox", 1<<40, HashString(make([]byte, 32)), "2026-12-01T00:00:00Z")
	if len(note) > 300 {
		t.Fatalf("checkpoint note %d bytes", len(note))
	}
}

func TestSignerFromConfigKMSRules(t *testing.T) {
	f := kmstest.New()
	f.AddEd25519("k")
	f.AddSecp256k1("chain")
	ctx := context.Background()
	seed := base64.StdEncoding.EncodeToString(make([]byte, 32))
	cases := []struct {
		name string
		env  func(string) string
		want string // substring of the error
	}{
		{"missing key names the variable", kmsEnv(nil), "GLASSBOX_LOG_KMS_KEY"},
		{"dev keys refused", kmsEnv(map[string]string{"GLASSBOX_DEV_KEYS": "1", "GLASSBOX_LOG_KMS_KEY": "k"}), "GLASSBOX_DEV_KEYS=1 is refused"},
		{"dev keys refused even with no kms key", kmsEnv(map[string]string{"GLASSBOX_DEV_KEYS": "1"}), "refused"},
		{"env seed refused", kmsEnv(map[string]string{"GLASSBOX_LOG_KEY": seed, "GLASSBOX_LOG_KMS_KEY": "k"}), "GLASSBOX_LOG_KEY is set"},
		{"unreadable key", kmsEnv(map[string]string{"GLASSBOX_LOG_KMS_KEY": "nope"}), "public key"},
		{"wrong spec", kmsEnv(map[string]string{"GLASSBOX_LOG_KMS_KEY": "chain"}), "ECC_SECG_P256K1"},
		{"bad provider", env(map[string]string{"GLASSBOX_KEY_PROVIDER": "kms", "GLASSBOX_DEV_KEYS": "1"}), "GLASSBOX_KEY_PROVIDER"},
		{"kms key without provider", env(map[string]string{"GLASSBOX_LOG_KMS_KEY": "k", "GLASSBOX_DEV_KEYS": "1"}), "GLASSBOX_LOG_KMS_KEY is set"},
	}
	for _, c := range cases {
		s, err := SignerFromConfig(ctx, RoleLog, c.env, f)
		if err == nil || s != nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: got %v, %v", c.name, s, err)
		}
		if err != nil && strings.Contains(err.Error(), seed) {
			t.Errorf("%s: error repeats key material", c.name)
		}
	}
	// Provider unset: today's behaviour.
	if s, err := SignerFromConfig(ctx, RoleLog, env(map[string]string{"GLASSBOX_DEV_KEYS": "1"}), nil); err != nil || s.DID != DevSigner(RoleLog).DID {
		t.Fatalf("dev keys: %v", err)
	}
	if s, err := SignerFromConfig(ctx, RoleLog, env(map[string]string{"GLASSBOX_LOG_KEY": seed}), nil); err != nil || s.DID != NewSignerFromSeed(make([]byte, 32)).DID {
		t.Fatalf("env seed: %v", err)
	}
	if _, err := SignerFromConfig(ctx, RoleLog, env(nil), nil); err == nil {
		t.Fatal("no key and no dev keys must fail")
	}
}

func TestCharitySeedEnvelope(t *testing.T) {
	f := kmstest.New()
	f.AddSymmetric("charity-wrap")
	f.AddSymmetric("other")
	ctx := context.Background()
	pt, ct, err := f.GenerateDataKey(ctx, "charity-wrap", 32, CharityEncryptionContext())
	if err != nil {
		t.Fatal(err)
	}
	ctB64 := base64.StdEncoding.EncodeToString(ct)
	e := kmsEnv(map[string]string{"GLASSBOX_CHARITY_KMS_KEY": "charity-wrap", EnvCharitySeedCiphertext: ctB64})
	s, err := SignerFromConfig(ctx, RoleCharity, e, f)
	if err != nil {
		t.Fatal(err)
	}
	want := NewSignerFromSeed(pt)
	if s.DID != want.DID || !ed25519.PrivateKey(s.Priv).Equal(want.Priv) || s.IsRemote() {
		t.Fatal("charity signer must be the seed's key, held locally (Biscuit needs it)")
	}
	// Missing ciphertext, wrong key, wrong context, env seed and dev keys are all refused.
	for name, c := range map[string]struct {
		env  func(string) string
		want string
	}{
		"no ciphertext": {kmsEnv(map[string]string{"GLASSBOX_CHARITY_KMS_KEY": "charity-wrap"}), EnvCharitySeedCiphertext},
		"no key":        {kmsEnv(map[string]string{EnvCharitySeedCiphertext: ctB64}), "GLASSBOX_CHARITY_KMS_KEY"},
		"wrong key":     {kmsEnv(map[string]string{"GLASSBOX_CHARITY_KMS_KEY": "other", EnvCharitySeedCiphertext: ctB64}), "unwrap"},
		"env seed":      {kmsEnv(map[string]string{"GLASSBOX_CHARITY_KMS_KEY": "charity-wrap", EnvCharitySeedCiphertext: ctB64, "GLASSBOX_CHARITY_KEY": "x"}), "GLASSBOX_CHARITY_KEY"},
		"dev keys":      {kmsEnv(map[string]string{"GLASSBOX_CHARITY_KMS_KEY": "charity-wrap", EnvCharitySeedCiphertext: ctB64, "GLASSBOX_DEV_KEYS": "1"}), "refused"},
		"not base64":    {kmsEnv(map[string]string{"GLASSBOX_CHARITY_KMS_KEY": "charity-wrap", EnvCharitySeedCiphertext: "!!"}), "base64"},
	} {
		if _, err := SignerFromConfig(ctx, RoleCharity, c.env, f); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// A blob wrapped for another purpose (the vault) does not unwrap as a charity seed.
	_, vct, _ := f.GenerateDataKey(ctx, "charity-wrap", 32, map[string]string{"app": "glassbox", "purpose": "vault"})
	e2 := kmsEnv(map[string]string{"GLASSBOX_CHARITY_KMS_KEY": "charity-wrap", EnvCharitySeedCiphertext: base64.StdEncoding.EncodeToString(vct)})
	if _, err := SignerFromConfig(ctx, RoleCharity, e2, f); err == nil {
		t.Fatal("vault blob accepted as charity seed")
	}
}
