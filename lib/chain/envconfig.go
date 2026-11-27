package chain

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/btcsuite/btcd/btcutil/bech32"

	"glassbox/lib/kms"
)

// ConfigFromEnv reads the chain configuration (ME_REST_URL, ME_CHAIN_ID, ME_BECH32_PREFIX,
// ME_FEE_DENOM, ME_FEE_AMOUNT, ME_GAS_LIMIT) and the signing key named by the (kmsVar, hexVar)
// pair, with the KMS-or-env rules of KeyFromEnv. There are no defaults: each missing variable is
// named in the error, and no error repeats a value (the hex variable is a private key).
func ConfigFromEnv(getenv func(string) string, kmsVar, hexVar string) (Config, error) {
	need := func(name string) (string, error) {
		v := strings.TrimSpace(getenv(name))
		if v == "" {
			return "", fmt.Errorf("%s is required (no default: it depends on the chain)", name)
		}
		return v, nil
	}
	var v struct{ rest, id, prefix, denom, fee, gas string }
	for _, f := range []struct {
		name string
		dst  *string
	}{{"ME_REST_URL", &v.rest}, {"ME_CHAIN_ID", &v.id}, {"ME_BECH32_PREFIX", &v.prefix}, {"ME_FEE_DENOM", &v.denom},
		{"ME_FEE_AMOUNT", &v.fee}, {"ME_GAS_LIMIT", &v.gas}} {
		s, err := need(f.name)
		if err != nil {
			return Config{}, err
		}
		*f.dst = s
	}
	if !isDigits(v.fee) {
		return Config{}, errors.New("ME_FEE_AMOUNT must be a non-negative integer")
	}
	gas, err := strconv.ParseUint(v.gas, 10, 64)
	if err != nil || gas == 0 {
		return Config{}, errors.New("ME_GAS_LIMIT must be a positive integer")
	}
	ks, err := KeyFromEnv(getenv, kmsVar, hexVar)
	if err != nil {
		return Config{}, err
	}
	cfg := Config{RESTURL: v.rest, ChainID: v.id, Bech32Prefix: v.prefix, FeeDenom: v.denom, FeeAmount: v.fee, GasLimit: gas}
	ks.Apply(&cfg)
	return cfg, nil
}

// CheckBech32 makes sure addr is a bech32 address with the given prefix.
func CheckBech32(addr, prefix string) error {
	if addr == "" {
		return errors.New("is empty")
	}
	hrp, data, err := bech32.DecodeToBase256(addr)
	if err != nil || len(data) == 0 {
		return errors.New("is not a valid bech32 address")
	}
	if hrp != prefix {
		return fmt.Errorf("has prefix %q but ME_BECH32_PREFIX is %q", hrp, prefix)
	}
	return nil
}

// EnvGatewayAddress is the variable that names the gateway's chain account directly.
const EnvGatewayAddress = "ME_GATEWAY_ADDRESS"

// GatewayAddressFromEnv returns the gateway's chain address: ME_GATEWAY_ADDRESS, or the address
// derived from the PUBLIC key of ME_AGENT_KMS_KEY (kms:GetPublicKey only, no Sign permission is
// needed) or ME_AGENT_KEY_HEX. If both an address and a key are configured they must agree. kc is
// the KMS client for ME_AGENT_KMS_KEY; nil means the process-wide AWS client.
func GatewayAddressFromEnv(ctx context.Context, getenv func(string) string, prefix string, kc kms.Client) (string, error) {
	explicit := strings.TrimSpace(getenv(EnvGatewayAddress))
	if explicit != "" {
		if err := CheckBech32(explicit, prefix); err != nil {
			return "", fmt.Errorf("%s %w", EnvGatewayAddress, err)
		}
	}
	kmsVar, hexVar := "ME_AGENT_KMS_KEY", "ME_AGENT_KEY_HEX"
	haveKey := strings.TrimSpace(getenv(kmsVar)) != "" || strings.TrimSpace(getenv(hexVar)) != ""
	if explicit != "" && !haveKey {
		return explicit, nil
	}
	if explicit == "" && !haveKey {
		return "", fmt.Errorf("%s is required (or %s to derive it from the gateway agent's public key)", EnvGatewayAddress, kmsVar)
	}
	ks, err := KeyFromEnv(getenv, kmsVar, hexVar)
	if err != nil {
		return "", err
	}
	var pub []byte
	if ks.KMSKeyID != "" {
		cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		if kc == nil {
			if kc, err = kms.Default(cctx); err != nil {
				return "", err
			}
		}
		k, err := kms.NewSecp256k1Key(cctx, kc, ks.KMSKeyID)
		if err != nil {
			return "", fmt.Errorf("%s: %w", kmsVar, err)
		}
		pub = k.PubKey()
	} else {
		s, err := LocalSigner(ks.PrivateKey)
		if err != nil {
			return "", fmt.Errorf("%s: %w", hexVar, err)
		}
		pub = s.PubKey()
	}
	derived, err := AddressFromPubKey(prefix, pub)
	if err != nil {
		return "", err
	}
	if explicit != "" && explicit != derived {
		return "", fmt.Errorf("%s does not match the address of the %s key: refusing to guess which one is the gateway", EnvGatewayAddress, kmsVar)
	}
	return derived, nil
}
