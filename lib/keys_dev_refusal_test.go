package lib

import (
	"context"
	"strings"
	"testing"
)

// Dev keys are derived from the role name, so anyone can compute them. They are for a local stack
// and testnets, and are refused where real money or the mainnet is configured.
func TestDevKeysAreRefusedWhereRealMoneyIsConfigured(t *testing.T) {
	get := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	sign := func(env map[string]string) error {
		env["GLASSBOX_DEV_KEYS"] = "1"
		_, err := SignerFromConfig(context.Background(), RoleRules, get(env), nil)
		return err
	}

	// local development, a testnet, and provider sandboxes keep working
	for name, env := range map[string]map[string]string{
		"nothing configured": {},
		"the ME testnet":     {"ME_CHAIN_ID": "mechain_400-1"},
		"sandbox providers":  {"MPESA_ENV": "sandbox", "MTN_ENV": "sandbox", "FLW_ENV": "sandbox", "PAYSTACK_ENV": "sandbox"},
	} {
		if err := sign(env); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}

	// real money is refused, and the message says why
	for name, env := range map[string]map[string]string{
		"M-Pesa in production":      {"MPESA_ENV": "production"},
		"MTN in production":         {"MTN_ENV": "production"},
		"Flutterwave in production": {"FLW_ENV": "production"},
		"Paystack in production":    {"PAYSTACK_ENV": "production"},
		"the ME mainnet":            {"ME_CHAIN_ID": "me-chain"},
	} {
		err := sign(env)
		if err == nil || !strings.Contains(err.Error(), "dev keys are public") {
			t.Errorf("%s: want a refusal, got %v", name, err)
		}
	}

	// a real key is not a dev key: configuring production with a real key is fine
	env := map[string]string{"MPESA_ENV": "production", "GLASSBOX_RULES_KEY": "AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8="}
	if _, err := SignerFromConfig(context.Background(), RoleRules, get(env), nil); err != nil {
		t.Errorf("a real key must work in production: %v", err)
	}
}
