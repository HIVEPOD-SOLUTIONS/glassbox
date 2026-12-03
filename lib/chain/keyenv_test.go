package chain_test

import (
	"strings"
	"testing"

	"glassbox/lib/chain"
)

// A raw hex chain key is for a local stack and testnets; on the ME mainnet it is refused, and the
// error points at KMS without repeating the key.
func TestKeyFromEnvRefusesHexOnMainnet(t *testing.T) {
	const key = "0101010101010101010101010101010101010101010101010101010101010101"
	env := func(chainID string) func(string) string {
		return func(k string) string {
			switch k {
			case "ME_OPERATOR_KEY_HEX":
				return key
			case "ME_CHAIN_ID":
				return chainID
			}
			return ""
		}
	}
	if _, err := chain.KeyFromEnv(env("mechain_400-1"), "ME_OPERATOR_KMS_KEY", "ME_OPERATOR_KEY_HEX"); err != nil {
		t.Fatalf("hex key on a testnet: %v", err)
	}
	_, err := chain.KeyFromEnv(env("me-chain"), "ME_OPERATOR_KMS_KEY", "ME_OPERATOR_KEY_HEX")
	if err == nil || !strings.Contains(err.Error(), "aws-kms") || !strings.Contains(err.Error(), "ME_OPERATOR_KMS_KEY") || strings.Contains(err.Error(), key) {
		t.Fatalf("want a KMS refusal without the key, got %v", err)
	}
}
