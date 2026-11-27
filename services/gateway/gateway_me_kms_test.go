package main

import (
	"strings"
	"testing"

	"glassbox/lib/chain"
	"glassbox/lib/kms"
	"glassbox/lib/kms/kmstest"
)

func TestMEConnectorFromEnvKMS(t *testing.T) {
	f := kmstest.New()
	pub := f.AddSecp256k1("alias/glassbox-gateway-agent")
	kms.SetDefault(f)
	t.Cleanup(func() { kms.SetDefault(nil) })
	base := map[string]string{
		"ME_REST_URL": "http://node.invalid", "ME_CHAIN_ID": meChainID, "ME_BECH32_PREFIX": mePrefix, "ME_FEE_DENOM": meDenom,
		"ME_FEE_AMOUNT": meFee, "ME_GAS_LIMIT": "300000", "ME_TREASURY_CONTRACT": meContract, "ME_AGENT_KMS_KEY": "alias/glassbox-gateway-agent",
	}
	with := func(extra map[string]string) func(string) string {
		return func(k string) string {
			if v, ok := extra[k]; ok {
				return v
			}
			return base[k]
		}
	}
	c, err := meConnectorFromEnv(with(nil), "http://api", meToken)
	if err != nil {
		t.Fatal(err)
	}
	if want, _ := chain.AddressFromPubKey(mePrefix, pub); c.Chain.Address() != want {
		t.Fatal("agent address is not derived from the KMS key")
	}
	hexKey := strings.Repeat("ab", 32)
	if _, err := meConnectorFromEnv(with(map[string]string{"ME_AGENT_KEY_HEX": hexKey}), "http://api", meToken); err == nil ||
		!strings.Contains(err.Error(), "ME_AGENT_KEY_HEX") || strings.Contains(err.Error(), hexKey) {
		t.Fatalf("both set: %v", err)
	}
	if _, err := meConnectorFromEnv(with(map[string]string{kms.EnvProvider: "aws-kms", "ME_AGENT_KMS_KEY": "", "ME_AGENT_KEY_HEX": hexKey}), "http://api", meToken); err == nil {
		t.Fatal("hex key accepted under aws-kms")
	}
}
