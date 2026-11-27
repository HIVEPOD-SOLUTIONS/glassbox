package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"strings"
	"testing"

	"glassbox/lib"
	"glassbox/lib/chain"
	"glassbox/lib/kms/kmstest"
)

func do(t *testing.T, f *kmstest.Fake, args ...string) (string, string, error) {
	t.Helper()
	var o, e bytes.Buffer
	err := run(context.Background(), args, &o, &e, f)
	return o.String(), e.String(), err
}

func TestDID(t *testing.T) {
	f := kmstest.New()
	pub := f.AddEd25519("log")
	out, _, err := do(t, f, "did", "--key", "log")
	if err != nil || strings.TrimSpace(out) != lib.DIDFromPub(pub) {
		t.Fatalf("%q %v", out, err)
	}
	// The printed DID is what the services derive for the same key.
	s, _ := lib.NewKMSSigner(context.Background(), f, "log")
	if strings.TrimSpace(out) != s.DID {
		t.Fatal("keyctl did differs from the signer's DID")
	}
	raw, _, err := do(t, f, "did", "--key", "log", "--raw-b64")
	if b, derr := base64.StdEncoding.DecodeString(strings.TrimSpace(raw)); err != nil || derr != nil || !bytes.Equal(b, pub) {
		t.Fatalf("--raw-b64: %q %v", raw, err)
	}
	f.AddSecp256k1("chain")
	if _, _, err := do(t, f, "did", "--key", "chain"); err == nil {
		t.Fatal("secp256k1 key accepted for did")
	}
}

func TestAddress(t *testing.T) {
	f := kmstest.New()
	pub := f.AddSecp256k1("chain")
	out, _, err := do(t, f, "address", "--key", "chain", "--prefix", "me")
	want, _ := chain.AddressFromPubKey("me", pub)
	if err != nil || strings.TrimSpace(out) != want || !strings.HasPrefix(out, "me1") {
		t.Fatalf("%q %v", out, err)
	}
	f.AddEd25519("ed")
	if _, _, err := do(t, f, "address", "--key", "ed", "--prefix", "me"); err == nil {
		t.Fatal("ed25519 key accepted for address")
	}
}

func TestWrapVaultKeyPrintsOnlyCiphertext(t *testing.T) {
	f := kmstest.New()
	f.AddSymmetric("vault")
	out, errOut, err := do(t, f, "wrap-vault-key", "--key", "vault")
	if err != nil || errOut != "" {
		t.Fatalf("%v %q", err, errOut)
	}
	ct, err := base64.StdEncoding.DecodeString(strings.TrimSpace(out))
	if err != nil || len(ct) == 0 {
		t.Fatalf("not base64: %q", out)
	}
	// It decrypts under the vault context (and only that one) to a 32-byte key, which was not printed.
	pt, err := f.Decrypt(context.Background(), "vault", ct, lib.VaultEncryptionContext())
	if err != nil || len(pt) != 32 {
		t.Fatalf("decrypt: %v", err)
	}
	if strings.Contains(out, base64.StdEncoding.EncodeToString(pt)) || strings.Contains(out, string(pt)) {
		t.Fatal("plaintext key printed")
	}
	if _, err := f.Decrypt(context.Background(), "vault", ct, lib.CharityEncryptionContext()); err == nil {
		t.Fatal("vault blob decrypts under the charity context")
	}
}

func TestWrapCharitySeed(t *testing.T) {
	f := kmstest.New()
	f.AddSymmetric("charity")
	out, errOut, err := do(t, f, "wrap-charity-seed", "--key", "charity")
	if err != nil {
		t.Fatal(err)
	}
	ct := strings.TrimSpace(out)
	// The service can unwrap what keyctl produced, and its DID matches the one keyctl reported.
	s, err := lib.CharitySignerFromKMS(context.Background(), f, "charity", ct)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(errOut, s.DID) {
		t.Fatalf("stderr %q lacks DID %s", errOut, s.DID)
	}
	if strings.Contains(out+errOut, base64.StdEncoding.EncodeToString(s.Priv.Seed())) {
		t.Fatal("seed printed")
	}
}

func TestUsageErrorsAndNoMutation(t *testing.T) {
	f := kmstest.New()
	f.AddEd25519("k")
	for name, args := range map[string][]string{
		"no args":        {},
		"unknown":        {"create-key", "--key", "k"},
		"no key":         {"did"},
		"extra arg":      {"did", "--key", "k", "x"},
		"address prefix": {"address", "--key", "k"},
		"prefix on did":  {"did", "--key", "k", "--prefix", "me"},
		"bad flag":       {"did", "--key", "k", "--delete"},
		"raw on address": {"address", "--key", "k", "--prefix", "me", "--raw-b64"},
	} {
		if _, _, err := do(t, f, args...); err == nil {
			t.Errorf("%s: want error", name)
		}
	}
	if f.Calls("Sign") != 0 {
		t.Fatal("keyctl must never sign")
	}
}
