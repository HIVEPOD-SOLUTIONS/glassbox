package main

import (
	"strings"
	"testing"

	"glassbox/lib/chain"
	"glassbox/lib/kms"
	"glassbox/lib/kms/kmstest"
)

func TestMEAnchorerFromEnvKMS(t *testing.T) {
	f := kmstest.New()
	pub := f.AddSecp256k1("alias/glassbox-anchor-operator")
	kms.SetDefault(f)
	t.Cleanup(func() { kms.SetDefault(nil) })
	base := map[string]string{
		"ME_REST_URL": "http://node.example", "ME_CHAIN_ID": "c-1", "ME_BECH32_PREFIX": "tst", "ME_FEE_DENOM": "utok",
		"ME_FEE_AMOUNT": "2500", "ME_GAS_LIMIT": "300000", "ME_ANCHOR_CONTRACT": "tst1c",
		"ME_OPERATOR_KMS_KEY": "alias/glassbox-anchor-operator",
	}
	with := func(extra map[string]string) func(string) string {
		return func(k string) string {
			if v, ok := extra[k]; ok {
				return v
			}
			return base[k]
		}
	}
	a, err := meAnchorerFromEnv(with(nil))
	if err != nil {
		t.Fatal(err)
	}
	if want, _ := chain.AddressFromPubKey("tst", pub); a.Client.Address() != want {
		t.Fatal("operator address is not derived from the KMS key")
	}
	// One source of truth: the plaintext key must not also be set.
	hexKey := strings.Repeat("ab", 32)
	if _, err := meAnchorerFromEnv(with(map[string]string{"ME_OPERATOR_KEY_HEX": hexKey})); err == nil ||
		!strings.Contains(err.Error(), "ME_OPERATOR_KEY_HEX") || strings.Contains(err.Error(), hexKey) {
		t.Fatalf("both set: %v", err)
	}
	if _, err := meAnchorerFromEnv(with(map[string]string{"ME_OPERATOR_KMS_KEY": "alias/missing"})); err == nil {
		t.Fatal("unreadable KMS key accepted")
	}
	// With the provider selected the KMS variable is required and the hex key is refused.
	if _, err := meAnchorerFromEnv(with(map[string]string{kms.EnvProvider: "aws-kms", "ME_OPERATOR_KMS_KEY": "", "ME_OPERATOR_KEY_HEX": hexKey})); err == nil {
		t.Fatal("hex key accepted under aws-kms")
	}
}
