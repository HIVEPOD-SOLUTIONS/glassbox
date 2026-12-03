package chain

import (
	"encoding/hex"
	"fmt"
	"strings"

	"glassbox/lib"
	"glassbox/lib/kms"
)

// KeySource is where a chain account's signing key comes from.
type KeySource struct {
	PrivateKey []byte // from the *_KEY_HEX variable (local/test only)
	KMSKeyID   string // from the *_KMS_KEY variable
}

// Apply copies the source into cfg.
func (k KeySource) Apply(cfg *Config) {
	cfg.PrivateKey, cfg.KMSKeyID = k.PrivateKey, k.KMSKeyID
}

// KeyFromEnv reads one account's key configuration from a pair of variables, for example
// (ME_OPERATOR_KMS_KEY, ME_OPERATOR_KEY_HEX).
//
// The KMS variable is the production setting. When it is set the hex variable is refused if it
// is set too: there is one source of truth. When GLASSBOX_KEY_PROVIDER is aws-kms the KMS
// variable is required and the hex variable is refused. Errors name variables and never repeat
// a value. A raw hex key is also refused when ME_CHAIN_ID is the ME mainnet: mainnet keys live in KMS.
func KeyFromEnv(getenv func(string) string, kmsVar, hexVar string) (KeySource, error) {
	selected, err := kms.Selected(getenv)
	if err != nil {
		return KeySource{}, err
	}
	kmsKey, hexKey := strings.TrimSpace(getenv(kmsVar)), strings.TrimSpace(getenv(hexVar))
	if kmsKey != "" || selected {
		if hexKey != "" {
			return KeySource{}, fmt.Errorf("%s and %s are both set: use only %s (private keys must not be in the environment when a KMS key is configured)", kmsVar, hexVar, kmsVar)
		}
		if kmsKey == "" {
			return KeySource{}, fmt.Errorf("%s=%s requires %s", kms.EnvProvider, kms.ProviderAWSKMS, kmsVar)
		}
		return KeySource{KMSKeyID: kmsKey}, nil
	}
	if hexKey == "" {
		return KeySource{}, fmt.Errorf("%s is required (or %s to sign through AWS KMS)", hexVar, kmsVar)
	}
	if lib.OnMainnet(getenv) {
		return KeySource{}, fmt.Errorf("%s is refused when ME_CHAIN_ID is the ME mainnet (%s): use AWS KMS (%s=%s and %s)", hexVar, lib.MainnetChainID, kms.EnvProvider, kms.ProviderAWSKMS, kmsVar)
	}
	key, err := hex.DecodeString(hexKey)
	if err != nil || len(key) != 32 {
		return KeySource{}, fmt.Errorf("%s must be 64 hex characters (a 32-byte secp256k1 key)", hexVar)
	}
	return KeySource{PrivateKey: key}, nil
}
