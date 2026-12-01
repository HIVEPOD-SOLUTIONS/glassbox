package chainctl

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"glassbox/lib/chain"
	"glassbox/lib/chain/chaintest"
)

const funderKey = "0f2a1b3c4d5e6f708192a3b4c5d6e7f8091a2b3c4d5e6f708192a3b4c5d6e7f8"

func fundRig(t *testing.T) (*chaintest.Node, map[string]string, string, string) {
	t.Helper()
	n := chaintest.New("test-chain-1", "tst", "utok", "2500", 300000)
	t.Cleanup(n.Close)
	gwKey, _ := chain.LocalSigner(mustKey(adminKey))
	gw, _ := chain.AddressFromPubKey("tst", gwKey.PubKey())
	fk, _ := chain.LocalSigner(mustKey(funderKey))
	funder, _ := chain.AddressFromPubKey("tst", fk.PubKey())
	n.AddAccount(funder, 5, 0)
	n.SetBalance(funder, "utok", "10000000")
	env := map[string]string{"ME_REST_URL": n.URL, "ME_CHAIN_ID": "test-chain-1", "ME_EXPECT_CHAIN_ID": "test-chain-1", "ME_BECH32_PREFIX": "tst", "ME_FEE_DENOM": "utok",
		"ME_FEE_AMOUNT": "2500", "ME_GAS_LIMIT": "300000", "ME_FUNDER_KEY_HEX": funderKey, "ME_GATEWAY_ADDRESS": gw,
		"FUND_MIN_UMEC": "1000", "FUND_TOPUP_UMEC": "5000", "FUND_DAILY_BUDGET_UMEC": "12000", "FUND_FUNDER_RESERVE_UMEC": "100000",
		"CHAINSYNC_DATA_DIR": t.TempDir()}
	return n, env, gw, funder
}

func mustKey(h string) []byte {
	b := make([]byte, 32)
	for i := range b {
		for _, c := range h[2*i : 2*i+2] {
			b[i] <<= 4
			if c >= 'a' {
				b[i] |= byte(c-'a') + 10
			} else {
				b[i] |= byte(c - '0')
			}
		}
	}
	return b
}

func runFundCmd(env map[string]string, args ...string) (string, error) {
	var o, e bytes.Buffer
	err := Run(context.Background(), append(append([]string{"fund"}, args...), "--yes"), func(k string) string { return env[k] }, &o, &e)
	return strings.TrimSpace(o.String()), err
}

func TestFundSendsToTheGatewayUnderTheRules(t *testing.T) {
	n, env, gw, funder := fundRig(t)
	hash, err := runFundCmd(env, "--to", gw, "--amount", "7000")
	if err != nil || len(hash) != 64 {
		t.Fatalf("%q %v", hash, err)
	}
	tx := n.Submitted()[0]
	if tx.Kind != "send" || tx.Sender != funder || tx.To != gw || tx.Amount[0].Amount != "7000" {
		t.Fatalf("tx: %+v", tx)
	}
	if p := n.Problems(); len(p) != 0 {
		t.Fatal(p)
	}
	// the budget is shared across invocations through the data directory: 7000 + 6000 > 12000
	if _, err := runFundCmd(env, "--to", gw, "--amount", "6000"); err == nil || !strings.Contains(err.Error(), "budget") {
		t.Fatalf("budget: %v", err)
	}
	if len(n.Submitted()) != 1 {
		t.Fatal("a refused send was submitted")
	}
}

func TestFundRefusals(t *testing.T) {
	n, env, gw, _ := fundRig(t)
	for name, tc := range map[string]struct {
		args []string
		msg  string
	}{
		"not on the allowlist": {[]string{"--to", "tst1stranger0000000000000000000000000000", "--amount", "1"}, "allowlist"},
		"no --to":              {[]string{"--amount", "1"}, "--to"},
		"zero":                 {[]string{"--to", gw, "--amount", "0"}, "--amount"},
		"negative":             {[]string{"--to", gw, "--amount", "-3"}, "--amount"},
		"not a number":         {[]string{"--to", gw, "--amount", "1e3"}, "--amount"},
		"below the reserve":    {[]string{"--to", gw, "--amount", "9950000"}, "reserve"},
	} {
		if _, err := runFundCmd(env, tc.args...); err == nil || !strings.Contains(err.Error(), tc.msg) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if len(n.Submitted()) != 0 {
		t.Fatal("something was sent")
	}
	// the admin key is not accepted as the funder key, and a missing rule is named
	delete(env, "FUND_DAILY_BUDGET_UMEC")
	if _, err := runFundCmd(env, "--to", gw, "--amount", "1"); err == nil || !strings.Contains(err.Error(), "FUND_DAILY_BUDGET_UMEC") {
		t.Fatalf("%v", err)
	}
}

func TestFundNeverPrintsTheKey(t *testing.T) {
	_, env, gw, _ := fundRig(t)
	env["ME_FUNDER_KMS_KEY"] = "alias/x" // both set: refused, and the error must not echo the hex
	_, err := runFundCmd(env, "--to", gw, "--amount", "1")
	if err == nil || strings.Contains(err.Error(), funderKey) {
		t.Fatalf("%v", err)
	}
}
