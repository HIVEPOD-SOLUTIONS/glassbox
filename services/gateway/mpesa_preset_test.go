package main

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"glassbox/lib/secrets"
)

// presetCredential is a stand-in for what the portal's Generate Security Credential tool makes: an
// RSA-2048 ciphertext, base64 encoded (344 characters).
func presetCredential(t *testing.T) string {
	t.Helper()
	ct := make([]byte, 256)
	rand.Read(ct)
	return base64.StdEncoding.EncodeToString(ct)
}

func buildMpesa(t *testing.T, env map[string]string) (*MPesa, error) {
	t.Helper()
	base := map[string]string{
		"MPESA_ENV": "sandbox", "MPESA_CONSUMER_KEY": "k", "MPESA_CONSUMER_SECRET": "s", "MPESA_SHORTCODE": "600996", "MPESA_INITIATOR_NAME": "testapi",
		"MPESA_CALLBACK_BASE_URL": "https://gw.example.com", "MPESA_CALLBACK_SECRET": mpesaSecret,
	}
	for k, v := range env {
		base[k] = v
	}
	get := func(k string) string { return base[k] }
	res, _ := secrets.NewResolver(context.Background(), get, nil)
	p, err := mpesaFromEnv(railEnv{ctx: context.Background(), getenv: get, res: res, rail: "mpesa"})
	if err != nil {
		return nil, err
	}
	return p.(*MPesa), nil
}

func TestSandboxSecurityCredentialIsUsedAsItIs(t *testing.T) {
	cred := presetCredential(t)
	p, err := buildMpesa(t, map[string]string{"MPESA_SECURITY_CREDENTIAL": cred})
	if err != nil {
		t.Fatalf("a sandbox credential with no certificate and no password: %v", err)
	}
	got, err := p.securityCredential()
	if err != nil || got != cred {
		t.Fatalf("the credential sent is not the one configured: %v", err)
	}
	if p.Cert != nil {
		t.Fatal("no certificate was configured")
	}
}

func TestSecurityCredentialRefusals(t *testing.T) {
	cred := presetCredential(t)
	cert := filepath.Join(t.TempDir(), "cert.pem")
	os.WriteFile(cert, []byte("x"), 0o600)
	for name, c := range map[string]struct {
		env  map[string]string
		want string
	}{
		"production":         {map[string]string{"MPESA_ENV": "production", "MPESA_CALLBACK_IPS": "196.201.214.0/24", "MPESA_SECURITY_CREDENTIAL": cred}, "only for MPESA_ENV=sandbox"},
		"with a certificate": {map[string]string{"MPESA_SECURITY_CREDENTIAL": cred, "MPESA_CERT_PATH": cert}, "not both"},
		"not base64":         {map[string]string{"MPESA_SECURITY_CREDENTIAL": "Safaricom123!!"}, "not an encrypted credential"},
		"too short":          {map[string]string{"MPESA_SECURITY_CREDENTIAL": base64.StdEncoding.EncodeToString([]byte("short"))}, "not an encrypted credential"},
	} {
		if _, err := buildMpesa(t, c.env); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: want an error naming %q, got %v", name, c.want, err)
		} else if strings.Contains(err.Error(), cred) || strings.Contains(err.Error(), "Safaricom123") {
			t.Errorf("%s: the error repeats the credential", name)
		}
	}
}

// Without it nothing changes: the certificate and the password are still required, and used.
func TestWithoutAPresetTheCertificateAndPasswordAreStillRequired(t *testing.T) {
	if _, err := buildMpesa(t, map[string]string{}); err == nil || !strings.Contains(err.Error(), "MPESA_INITIATOR_PASSWORD") {
		t.Fatalf("no password: %v", err)
	}
	if _, err := buildMpesa(t, map[string]string{"MPESA_INITIATOR_PASSWORD": "pw"}); err == nil || !strings.Contains(err.Error(), "MPESA_CERT") {
		t.Fatalf("no certificate: %v", err)
	}
	f := newFakeMpesa(t)
	cert := filepath.Join(t.TempDir(), "cert.pem")
	os.WriteFile(cert, []byte(f.cert), 0o600)
	p, err := buildMpesa(t, map[string]string{"MPESA_INITIATOR_PASSWORD": "pw", "MPESA_CERT_PATH": cert})
	if err != nil {
		t.Fatal(err)
	}
	a, _ := p.securityCredential()
	b, _ := p.securityCredential()
	raw, _ := base64.StdEncoding.DecodeString(a)
	if _, err := rsa.DecryptPKCS1v15(nil, f.key, raw); err != nil || a == b {
		t.Fatalf("the certificate path must encrypt the password afresh each time (%v)", err)
	}
}
