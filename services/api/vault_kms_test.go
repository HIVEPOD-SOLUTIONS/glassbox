package main

import (
	"context"
	"encoding/base64"
	"strings"
	"testing"

	"glassbox/lib/kms/kmstest"
)

func vaultEnv(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func TestVaultFromKMS(t *testing.T) {
	f := kmstest.New()
	f.AddSymmetric("alias/glassbox-vault")
	pt, ct, err := f.GenerateDataKey(context.Background(), "alias/glassbox-vault", 32, VaultEncryptionContext())
	if err != nil {
		t.Fatal(err)
	}
	ctB64 := base64.StdEncoding.EncodeToString(ct)
	good := map[string]string{"GLASSBOX_KEY_PROVIDER": "aws-kms", "GLASSBOX_VAULT_KMS_KEY": "alias/glassbox-vault", "GLASSBOX_VAULT_KEY_CIPHERTEXT": ctB64}
	v, err := NewVaultFrom(context.Background(), vaultEnv(good), f)
	if err != nil {
		t.Fatal(err)
	}
	sealed := v.Seal([]byte("0801234567"), "rcp_1")
	// The vault really uses the KMS-generated key: an env vault built from the same plaintext opens it.
	same, err := NewVaultFrom(context.Background(), vaultEnv(map[string]string{"DATA_KEY": base64.StdEncoding.EncodeToString(pt)}), nil)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := same.Open(sealed, "rcp_1"); err != nil || string(got) != "0801234567" {
		t.Fatalf("open: %v", err)
	}
	if _, err := v.Open(sealed, "rcp_2"); err == nil {
		t.Fatal("aad not bound")
	}

	// Setting the vault key alone (no provider) also selects KMS.
	only := map[string]string{"GLASSBOX_VAULT_KMS_KEY": "alias/glassbox-vault", "GLASSBOX_VAULT_KEY_CIPHERTEXT": ctB64}
	if _, err := NewVaultFrom(context.Background(), vaultEnv(only), f); err != nil {
		t.Fatalf("vault key without provider: %v", err)
	}

	f.AddSymmetric("other")
	_, otherCT, _ := f.GenerateDataKey(context.Background(), "alias/glassbox-vault", 32, map[string]string{"app": "glassbox", "purpose": "charity-root-seed"})
	with := func(extra map[string]string) map[string]string {
		m := map[string]string{}
		for k, v := range good {
			m[k] = v
		}
		for k, v := range extra {
			m[k] = v
		}
		return m
	}
	plain := base64.StdEncoding.EncodeToString(pt)
	cases := map[string]struct {
		env  map[string]string
		want string
	}{
		"plaintext key alongside KMS": {with(map[string]string{"DATA_KEY": plain}), "DATA_KEY"},
		"dev keys alongside KMS":      {with(map[string]string{"GLASSBOX_DEV_KEYS": "1"}), "refused"},
		"missing ciphertext":          {with(map[string]string{"GLASSBOX_VAULT_KEY_CIPHERTEXT": ""}), "GLASSBOX_VAULT_KEY_CIPHERTEXT"},
		"missing key id":              {with(map[string]string{"GLASSBOX_VAULT_KMS_KEY": ""}), "GLASSBOX_VAULT_KMS_KEY"},
		"wrong purpose blob":          {with(map[string]string{"GLASSBOX_VAULT_KEY_CIPHERTEXT": base64.StdEncoding.EncodeToString(otherCT)}), "unwrap"},
		"wrong key":                   {with(map[string]string{"GLASSBOX_VAULT_KMS_KEY": "other"}), "unwrap"},
		"not base64":                  {with(map[string]string{"GLASSBOX_VAULT_KEY_CIPHERTEXT": "%%"}), "base64"},
		"provider only, no config":    {map[string]string{"GLASSBOX_KEY_PROVIDER": "aws-kms", "GLASSBOX_DEV_KEYS": "1"}, "refused"},
	}
	for name, c := range cases {
		if _, err := NewVaultFrom(context.Background(), vaultEnv(c.env), f); err == nil || !strings.Contains(err.Error(), c.want) || strings.Contains(err.Error(), plain) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestVaultLocalUnchanged(t *testing.T) {
	if _, err := NewVaultFrom(context.Background(), vaultEnv(nil), nil); err == nil {
		t.Fatal("no key and no dev keys must fail")
	}
	a, err := NewVaultFrom(context.Background(), vaultEnv(map[string]string{"GLASSBOX_DEV_KEYS": "1"}), nil)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := NewVaultFrom(context.Background(), vaultEnv(map[string]string{"GLASSBOX_DEV_KEYS": "1"}), nil)
	if got, err := b.Open(a.Seal([]byte("x"), "a"), "a"); err != nil || string(got) != "x" {
		t.Fatal("dev vault not stable")
	}
	if _, err := NewVaultFrom(context.Background(), vaultEnv(map[string]string{"DATA_KEY": "short"}), nil); err == nil {
		t.Fatal("bad DATA_KEY accepted")
	}
}
