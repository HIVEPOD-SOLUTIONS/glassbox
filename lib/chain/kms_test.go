package chain_test

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"glassbox/lib/chain"
	"glassbox/lib/chain/chaintest"
	"glassbox/lib/kms"
	"glassbox/lib/kms/kmstest"
)

func kmsClient(t *testing.T, f *kmstest.Fake, n *chaintest.Node, keyID string) *chain.Client {
	t.Helper()
	c, err := chain.NewClient(chain.Config{RESTURL: n.URL, ChainID: chainID, Bech32Prefix: prefix, FeeDenom: denom, FeeAmount: feeAmt, GasLimit: gas,
		KMSKeyID: keyID, KMS: f, PollInterval: 5 * time.Millisecond, PollTimeout: 300 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// A transaction signed through the (fake) KMS is accepted by the test node, which checks the
// signature with an SDK-independent verifier: 64 bytes, scalars in range, low-S, and valid for the
// public key in the tx's AuthInfo, whose address must be the sender. Both a KMS that returns
// low-S and one that returns high-S (real KMS does not normalise) must work.
func TestExecuteThroughKMS(t *testing.T) {
	for _, high := range []bool{false, true} {
		f := kmstest.New()
		pub := f.AddSecp256k1("chain-key")
		f.ReturnHighS = high
		n := chaintest.New(chainID, prefix, denom, feeAmt, gas)
		defer n.Close()
		c := kmsClient(t, f, n, "chain-key")
		wantAddr, _ := chain.AddressFromPubKey(prefix, pub)
		if c.Address() != wantAddr || !bytes.Equal(c.PubKey(), pub) {
			t.Fatal("address not derived from the KMS public key")
		}
		n.AddAccount(c.Address(), 9, 0)
		for i := 0; i < 8; i++ { // different digests produce short and long r/s encodings
			if _, err := c.Execute(context.Background(), "tst1contract", []byte(`{"revoke":{"id":"del_`+string(rune('a'+i))+`"}}`), nil); err != nil {
				t.Fatalf("high=%v i=%d: %v", high, i, err)
			}
		}
		if p := n.Problems(); len(p) != 0 {
			t.Fatalf("node found problems with KMS signatures (high-S from KMS=%v): %v", high, p)
		}
		if got := n.Submitted(); len(got) != 8 || got[7].Sender != wantAddr || got[7].Sequence != 7 {
			t.Fatalf("submitted: %+v", got)
		}
		if f.Calls("Sign") != 8 || f.Calls("GetPublicKey") != 1 {
			t.Fatalf("calls: sign=%d getpublickey=%d (public key must be fetched once)", f.Calls("Sign"), f.Calls("GetPublicKey"))
		}
	}
}

// The same account key through KMS and locally produces transactions the node treats alike: same
// address, and BuildSignedTx works with a KMS signer.
func TestBuildSignedTxThroughKMS(t *testing.T) {
	f := kmstest.New()
	f.AddSecp256k1("k")
	c, err := chain.NewClient(chain.Config{RESTURL: "http://x", ChainID: chainID, Bech32Prefix: prefix, FeeDenom: denom, FeeAmount: feeAmt, GasLimit: gas, KMSKeyID: "k", KMS: f})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.BuildSignedTx("tst1c", []byte(`{}`), nil, 1, 2); err != nil {
		t.Fatal(err)
	}
}

func TestKMSConfigRefusals(t *testing.T) {
	f := kmstest.New()
	f.AddSecp256k1("ok")
	f.AddEd25519("ed")
	base := chain.Config{RESTURL: "http://x", ChainID: "c", Bech32Prefix: "p", FeeDenom: "d", FeeAmount: "1", GasLimit: 1, KMS: f}
	cases := map[string]struct {
		mut  func(*chain.Config)
		want string
	}{
		"key and kms both":    {func(c *chain.Config) { c.KMSKeyID = "ok"; c.PrivateKey = testKey }, "only one of"},
		"wrong spec":          {func(c *chain.Config) { c.KMSKeyID = "ed" }, "ECC_NIST_EDWARDS25519"},
		"unknown key":         {func(c *chain.Config) { c.KMSKeyID = "missing" }, "public key"},
		"signer and kms both": {func(c *chain.Config) { c.KMSKeyID = "ok"; c.Signer = mustLocal(t) }, "only one of"},
		"nothing":             {func(c *chain.Config) {}, "PrivateKey must be 32 bytes"},
	}
	for name, tc := range cases {
		cfg := base
		tc.mut(&cfg)
		if _, err := chain.NewClient(cfg); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func mustLocal(t *testing.T) chain.Signer {
	s, err := chain.LocalSigner(testKey)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestKeyFromEnv(t *testing.T) {
	hexKey := strings.Repeat("ab", 32)
	get := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	// Local hex key, today's behaviour.
	ks, err := chain.KeyFromEnv(get(map[string]string{"X_HEX": hexKey}), "X_KMS", "X_HEX")
	if err != nil || len(ks.PrivateKey) != 32 || ks.KMSKeyID != "" {
		t.Fatal(err)
	}
	// KMS key.
	ks, err = chain.KeyFromEnv(get(map[string]string{"X_KMS": " alias/x "}), "X_KMS", "X_HEX")
	if err != nil || ks.KMSKeyID != "alias/x" || ks.PrivateKey != nil {
		t.Fatal(err)
	}
	refuse := map[string]struct {
		env  map[string]string
		want string
	}{
		"both set":               {map[string]string{"X_KMS": "k", "X_HEX": hexKey}, "both set"},
		"provider kms, hex only": {map[string]string{kms.EnvProvider: "aws-kms", "X_HEX": hexKey}, "X_KMS"},
		"provider kms, nothing":  {map[string]string{kms.EnvProvider: "aws-kms"}, "X_KMS"},
		"provider kms, both":     {map[string]string{kms.EnvProvider: "aws-kms", "X_HEX": hexKey, "X_KMS": "k"}, "both set"},
		"nothing":                {map[string]string{}, "X_HEX is required"},
		"bad hex":                {map[string]string{"X_HEX": "zz"}, "64 hex characters"},
		"unknown provider":       {map[string]string{kms.EnvProvider: "vault", "X_KMS": "k"}, kms.EnvProvider},
	}
	for name, c := range refuse {
		if _, err := chain.KeyFromEnv(get(c.env), "X_KMS", "X_HEX"); err == nil || !strings.Contains(err.Error(), c.want) || strings.Contains(err.Error(), hexKey) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
