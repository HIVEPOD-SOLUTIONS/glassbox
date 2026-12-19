package chainsim

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	lib "glassbox/lib"
	"glassbox/lib/chain"
	"glassbox/lib/chain/chainctl"
)

// TestNativeBankDenomStablecoinTreasuryOnTheRealChain runs a treasury over a bank denom that is not the fee coin ("uusd", as an IBC stablecoin would
// be), on the Hub's own VM. Deposits carry uusd as funds, payouts are bank sends of uusd, and every fee is still paid in umec. It needs nothing new in
// the contract: the denom is plain configuration.
func TestNativeBankDenomStablecoinTreasuryOnTheRealChain(t *testing.T) {
	const usd = "uusd"
	c := New(t, Options{Accounts: []string{"deployer", "operator", "agent", "admin", "funder", "stranger"}, ExtraDenom: usd})
	acc := c.Accounts
	e := &env{t: t, c: c, dir: t.TempDir(), env: map[string]string{
		"ME_REST_URL": c.URL, "ME_CHAIN_ID": c.ChainID, "ME_EXPECT_CHAIN_ID": c.ChainID, "ME_BECH32_PREFIX": HubPrefix, "ME_FEE_DENOM": HubFeeDenom,
		"ME_DEPLOYER_KEY_HEX": hexKey(acc["deployer"]),
	}}
	rules := lib.DevSigner(lib.RoleRules)
	sums := checksums(t)
	art := func(n string) map[string]any {
		abs, _ := filepath.Abs(filepath.Join(workingArtifacts(t), n))
		return map[string]any{"wasm": abs, "sha256": sums[n]}
	}
	cfg := map[string]any{
		"contracts":    map[string]any{"anchor": art("glassbox_anchor.wasm"), "delegations": art("glassbox_delegations.wasm"), "treasury": art("glassbox_treasury.wasm")},
		"anchor":       map[string]any{"operators": []string{acc["operator"].Addr}, "log_pubkey": lib.DevSigner(lib.RoleLog).DID},
		"delegations":  map[string]any{"admins": []string{acc["admin"].Addr}},
		"treasury":     map[string]any{"denom": usd, "rules_pubkey": rules.DID, "units_per_cent": "10000"},
		"label_prefix": "glassbox-sim-uusd",
		"admin":        acc["deployer"].Addr,
		"gas": map[string]any{"store_code": map[string]any{"gas_limit": storeGas, "fee": feeFor(storeGas)},
			"instantiate": map[string]any{"gas_limit": instGas, "fee": feeFor(instGas)}},
	}
	b, _ := json.MarshalIndent(cfg, "", " ")
	cfgPath, depPath := filepath.Join(e.dir, "deploy.json"), filepath.Join(e.dir, "deployment.json")
	if err := os.WriteFile(cfgPath, b, 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := e.ctl("deploy", "--config", cfgPath, "--out", depPath, "--expect-chain-id", HubChainID, "--yes"); err != nil {
		t.Fatalf("deploy: %v\n%s", err, out)
	}
	var dep chainctl.Deployment
	raw, _ := os.ReadFile(depPath)
	if err := json.Unmarshal(raw, &dep); err != nil || !dep.Complete {
		t.Fatalf("deployment.json: %v %s", err, raw)
	}
	treasury, delAddr := dep.Contracts["treasury"].Address, dep.Contracts["delegations"].Address
	e.env["ME_ADMIN_KEY_HEX"] = hexKey(acc["admin"])
	e.env["ME_FEE_AMOUNT"] = feeFor(execGas)
	e.env["ME_GAS_LIMIT"] = fmt.Sprint(execGas)
	e.env["ME_TREASURY_CONTRACT"] = treasury
	e.env["ME_DELEGATIONS_CONTRACT"] = delAddr

	t.Run("chainctl deposits the treasury's own denom, not the fee coin", func(t *testing.T) {
		e.env["ME_ADMIN_KEY_HEX"] = hexKey(acc["funder"])
		defer func() { e.env["ME_ADMIN_KEY_HEX"] = hexKey(acc["admin"]) }()
		umecBefore := c.Balance(acc["funder"].Addr, HubFeeDenom)
		if out, err := e.ctl("treasury", "deposit", "--amount", "500000000", "--donation-ref", "don_1", "--program", "flood"); err != nil {
			t.Fatalf("deposit: %v\n%s", err, out)
		}
		if got := c.Balance(treasury, usd); got != "500000000" {
			t.Fatalf("treasury holds %s %s", got, usd)
		}
		if c.Balance(treasury, HubFeeDenom) != "0" {
			t.Fatal("the treasury received the fee coin")
		}
		if umecBefore == c.Balance(acc["funder"].Addr, HubFeeDenom) {
			t.Fatal("the fee was not paid in the fee coin")
		}
	})

	exp := c.Now().Add(30 * 24 * time.Hour).UTC().Format(time.RFC3339)
	if out, err := e.ctl("register-delegation", "--id", "dlg_1", "--agent-address", acc["agent"].Addr, "--token-hash", "sha256:"+strings.Repeat("ab", 32),
		"--per-tx-cents", "50000", "--per-period-cents", "100000", "--period-secs", "86400", "--expires", exp); err != nil {
		t.Fatalf("register: %v\n%s", err, out)
	}
	rk := sha256.Sum256([]byte("chainsim/uusd-recipient"))
	recipient, _ := chain.AddressFromPubKey(HubPrefix, pubOf(rk[:]))
	salt := bytes.Repeat([]byte{4}, 32)
	agent := clientFor(t, c, "agent", execGas)
	ap := lib.Approval{ChainID: c.ChainID, Treasury: treasury, CaseID: "case_uusd", AmountUSD: 180.5, RecipientCommitment: chain.RecipientCommitment(salt, recipient, "case_uusd"),
		DecisionLeaf: "sha256:" + strings.Repeat("01", 32), Expires: c.Now().Add(time.Hour).UTC().Format(time.RFC3339)}
	if err := ap.Sign(rules); err != nil {
		t.Fatal(err)
	}

	t.Run("a payout is a bank send of the stablecoin denom", func(t *testing.T) {
		agentUmec := c.Balance(acc["agent"].Addr, HubFeeDenom)
		res, err := chain.PayCase(ctx(t), agent, treasury, ap, recipient, salt, "dlg_1")
		if err != nil || res.Adopted {
			t.Fatalf("pay: %+v %v", res, err)
		}
		if got := c.Balance(recipient, usd); got != "180500000" {
			t.Fatalf("the recipient holds %s %s, want 180500000", got, usd)
		}
		if got := c.Balance(treasury, usd); got != "319500000" {
			t.Fatalf("the treasury holds %s %s", got, usd)
		}
		if c.Balance(recipient, HubFeeDenom) != "0" {
			t.Fatal("the recipient was paid in the fee coin")
		}
		if c.Balance(acc["agent"].Addr, HubFeeDenom) == agentUmec {
			t.Fatal("the agent's fee was not paid in the fee coin")
		}
		var cf struct {
			Denom string  `json:"denom"`
			Cw20  *string `json:"cw20"`
		}
		raw, err := agent.SmartQuery(ctx(t), treasury, []byte(`{"config":{}}`))
		if err != nil || json.Unmarshal(raw, &cf) != nil || cf.Denom != usd || cf.Cw20 != nil {
			t.Fatalf("config %s (%v)", raw, err)
		}
	})

	t.Run("the fee coin offered as a deposit is refused", func(t *testing.T) {
		f := clientFor(t, c, "funder", execGas)
		res, err := f.ExecuteTx(ctx(t), treasury, []byte(`{"deposit":{"donation_ref":"x","program":"p"}}`), []chain.Coin{{Denom: HubFeeDenom, Amount: "5"}})
		wantFail(t, c, res, err, "send exactly one coin of denom "+usd)
	})
}
