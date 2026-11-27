package syncer_test

import (
	"context"
	"strings"
	"testing"

	"glassbox/lib"
	"glassbox/lib/chain"
	"glassbox/lib/kms/kmstest"
	"glassbox/services/chainsync/syncer"
)

const (
	adminHex  = "c9afa9d845ba75166b5c215767b1d6934e50c3db36e89b127b8a622b120f6721"
	funderHex = "0f2a1b3c4d5e6f708192a3b4c5d6e7f8091a2b3c4d5e6f708192a3b4c5d6e7f8"
)

func goodEnv(t *testing.T) map[string]string {
	return map[string]string{
		"GLASSBOX_DEV_KEYS": "1", "CHAINSYNC_DATA_DIR": t.TempDir(), "CHAINSYNC_MAX_PER_TX_USD": "1000", "CHAINSYNC_MAX_PER_PERIOD_USD": "10000.50",
		"ME_REST_URL": "http://node", "ME_CHAIN_ID": "c-1", "ME_BECH32_PREFIX": prefix, "ME_FEE_DENOM": denom, "ME_FEE_AMOUNT": "2500", "ME_GAS_LIMIT": "300000",
		"ME_ADMIN_KEY_HEX": adminHex, "ME_FUNDER_KEY_HEX": funderHex,
		"ME_DELEGATIONS_CONTRACT": fakeContract("d"), "ME_TREASURY_CONTRACT": fakeContract("t"), "ME_ANCHOR_CONTRACT": fakeContract("a"),
		"ME_GATEWAY_ADDRESS": addrOf(t, keyFor(3)), "FUND_MIN_UMEC": "100", "FUND_TOPUP_UMEC": "500", "FUND_DAILY_BUDGET_UMEC": "1000", "FUND_FUNDER_RESERVE_UMEC": "0",
	}
}

func load(env map[string]string) (syncer.Config, error) {
	return syncer.LoadConfig(context.Background(), func(k string) string { return env[k] }, nil)
}

func TestLoadConfigDefaultsToDryRun(t *testing.T) {
	env := goodEnv(t)
	c, err := load(env)
	if err != nil {
		t.Fatal(err)
	}
	if !c.DryRun || c.Addr != ":8084" || c.MaxPerTxCents != 100000 || c.MaxPerPeriodCents != 1000050 || c.CharityDID != lib.DevSigner(lib.RoleCharity).DID {
		t.Fatalf("%+v", c)
	}
	if c.RecordSigner.DID != lib.DevSigner(lib.RoleChainSync).DID {
		t.Fatal("record signer is not the chainsync role")
	}
	if !strings.HasSuffix(c.PausedFile, "PAUSED") {
		t.Fatal(c.PausedFile)
	}
	// only an explicit 0 acts
	for v, dry := range map[string]bool{"0": false, "": true, "1": true, "false": true, "no": true, "off": true, "00": true, " 0 ": false} {
		env["CHAINSYNC_DRY_RUN"] = v
		c, err := load(env)
		if err != nil || c.DryRun != dry {
			t.Errorf("CHAINSYNC_DRY_RUN=%q: dry=%v err=%v", v, c.DryRun, err)
		}
	}
}

func TestLoadConfigNamesEveryMissingVariable(t *testing.T) {
	for _, name := range []string{"CHAINSYNC_DATA_DIR", "CHAINSYNC_MAX_PER_TX_USD", "CHAINSYNC_MAX_PER_PERIOD_USD", "ME_REST_URL", "ME_CHAIN_ID", "ME_BECH32_PREFIX",
		"ME_FEE_DENOM", "ME_FEE_AMOUNT", "ME_GAS_LIMIT", "ME_ADMIN_KEY_HEX", "ME_FUNDER_KEY_HEX", "ME_DELEGATIONS_CONTRACT", "ME_TREASURY_CONTRACT", "ME_ANCHOR_CONTRACT",
		"ME_GATEWAY_ADDRESS", "FUND_MIN_UMEC", "FUND_TOPUP_UMEC", "FUND_DAILY_BUDGET_UMEC", "FUND_FUNDER_RESERVE_UMEC"} {
		env := goodEnv(t)
		delete(env, name)
		if _, err := load(env); err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("without %s: %v", name, err)
		}
	}
	env := goodEnv(t)
	delete(env, "GLASSBOX_DEV_KEYS")
	if _, err := load(env); err == nil || !strings.Contains(err.Error(), "CHARITY_DID") {
		t.Errorf("without CHARITY_DID: %v", err)
	}
	env["CHARITY_DID"] = lib.DevSigner(lib.RoleCharity).DID
	if _, err := load(env); err == nil || !strings.Contains(err.Error(), "GLASSBOX_CHAINSYNC_KEY") {
		t.Errorf("without a record key: %v", err)
	}
}

func TestLoadConfigRefusesBadValues(t *testing.T) {
	for name, bad := range map[string]string{"CHAINSYNC_MAX_PER_TX_USD": "12.345", "CHAINSYNC_MAX_PER_PERIOD_USD": "0", "CHAINSYNC_INTERVAL_SECONDS": "0",
		"ME_DELEGATIONS_CONTRACT": "cosmos1abc", "ME_GAS_LIMIT": "0", "ME_ADMIN_KEY_HEX": "zz", "CHAINSYNC_MAX_PER_TX_USD ": "-1"} {
		env := goodEnv(t)
		env[strings.TrimSpace(name)] = bad
		_, err := load(env)
		if err == nil || !strings.Contains(err.Error(), strings.TrimSpace(name)) {
			t.Errorf("%s=%s: %v", name, bad, err)
		}
		if err != nil && (strings.Contains(err.Error(), adminHex) || strings.Contains(err.Error(), "zz")) {
			t.Errorf("error repeats a key value: %v", err)
		}
	}
	env := goodEnv(t)
	env["CHAINSYNC_MAX_PER_TX_USD"], env["CHAINSYNC_MAX_PER_PERIOD_USD"] = "500", "100"
	if _, err := load(env); err == nil {
		t.Error("a per-tx ceiling above the per-period ceiling was accepted")
	}
}

func TestSameKeyForAdminAndFunderIsRefused(t *testing.T) {
	env := goodEnv(t)
	env["ME_FUNDER_KEY_HEX"] = adminHex
	c, err := load(env)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := c.Clients(); err == nil || !strings.Contains(err.Error(), "same account") {
		t.Fatalf("%v", err)
	}
}

func TestLoadConfigWithKMSKeysNeedsNoSigningAndRefusesLocalKeys(t *testing.T) {
	f := kmstest.New()
	adminPub := f.AddSecp256k1("admin-key")
	f.AddSecp256k1("funder-key")
	f.AddSecp256k1("agent-key")
	f.AddEd25519("chainsync-key")
	env := goodEnv(t)
	for _, k := range []string{"ME_ADMIN_KEY_HEX", "ME_FUNDER_KEY_HEX", "ME_GATEWAY_ADDRESS", "GLASSBOX_DEV_KEYS"} {
		delete(env, k)
	}
	env["CHARITY_DID"] = lib.DevSigner(lib.RoleCharity).DID
	env["GLASSBOX_KEY_PROVIDER"] = "aws-kms"
	env["ME_ADMIN_KMS_KEY"], env["ME_FUNDER_KMS_KEY"], env["ME_AGENT_KMS_KEY"], env["GLASSBOX_CHAINSYNC_KMS_KEY"] = "admin-key", "funder-key", "agent-key", "chainsync-key"
	c, err := syncer.LoadConfig(context.Background(), func(k string) string { return env[k] }, f)
	if err != nil {
		t.Fatal(err)
	}
	if f.Calls("Sign") != 0 {
		t.Fatalf("loading the configuration signed %d times", f.Calls("Sign"))
	}
	want, _ := chain.AddressFromPubKey(prefix, adminPub)
	admin, _, err := c.Clients()
	if err != nil || admin.Address() != want {
		t.Fatalf("%v", err)
	}
	if c.GatewayAddress == "" || c.GatewayAddress == want {
		t.Fatal("gateway address not derived from the agent key")
	}
	// a private key next to a KMS key is refused
	env["ME_ADMIN_KEY_HEX"] = adminHex
	if _, err := syncer.LoadConfig(context.Background(), func(k string) string { return env[k] }, f); err == nil || strings.Contains(err.Error(), adminHex) {
		t.Fatalf("%v", err)
	}
}
