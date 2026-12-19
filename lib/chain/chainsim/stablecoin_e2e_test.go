package chainsim

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	lib "glassbox/lib"
	"glassbox/lib/chain"
	"glassbox/lib/chain/chainctl"
)

// TestStablecoinTreasuryOnTheRealChain deploys a test stablecoin and a treasury that holds it, with chainctl, on
// the in-process Hub (the Hub's own wasmd and wasmvm), then deposits, pays and sweeps in the token. No stablecoin
// exists on the ME testnet, so this is what shows the whole path works on the real VM.
func TestStablecoinTreasuryOnTheRealChain(t *testing.T) {
	c := New(t, Options{Accounts: []string{"deployer", "operator", "agent", "admin", "funder", "stranger"}})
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
		"contracts": map[string]any{"anchor": art("glassbox_anchor.wasm"), "delegations": art("glassbox_delegations.wasm"),
			"treasury": art("glassbox_treasury.wasm"), "stablecoin": art("glassbox_stablecoin.wasm")},
		"anchor":      map[string]any{"operators": []string{acc["operator"].Addr}, "log_pubkey": lib.DevSigner(lib.RoleLog).DID},
		"delegations": map[string]any{"admins": []string{acc["admin"].Addr}},
		"stablecoin": map[string]any{"name": "Glassbox Test Dollar", "symbol": "tUSD", "minter": acc["admin"].Addr, "cap": "1000000000000000",
			"initial_balances": []map[string]string{{"address": acc["funder"].Addr, "amount": "300000000"}}},
		"treasury": map[string]any{"rules_pubkey": rules.DID, "units_per_cent": "10000", "admin": acc["admin"].Addr, "reserve": acc["stranger"].Addr,
			"delay_secs": 60, "sweep_delay_secs": 120},
		"label_prefix": "glassbox-sim-tusd",
		"admin":        acc["deployer"].Addr,
		"gas": map[string]any{"store_code": map[string]any{"gas_limit": storeGas, "fee": feeFor(storeGas)},
			"instantiate": map[string]any{"gas_limit": instGas, "fee": feeFor(instGas)}},
	}
	b, _ := json.MarshalIndent(cfg, "", " ")
	cfgPath := filepath.Join(e.dir, "deploy.json")
	if err := os.WriteFile(cfgPath, b, 0o644); err != nil {
		t.Fatal(err)
	}
	depPath := filepath.Join(e.dir, "deployment.json")
	if out, err := e.ctl("deploy", "--config", cfgPath, "--out", depPath, "--expect-chain-id", HubChainID, "--yes"); err != nil {
		t.Fatalf("deploy: %v\n%s", err, out)
	}
	var dep chainctl.Deployment
	raw, _ := os.ReadFile(depPath)
	if err := json.Unmarshal(raw, &dep); err != nil || !dep.Complete {
		t.Fatalf("deployment.json: %v %s", err, raw)
	}
	token, treasury, delAddr := dep.Contracts["stablecoin"].Address, dep.Contracts["treasury"].Address, dep.Contracts["delegations"].Address
	if dep.Env["ME_STABLECOIN_CONTRACT"] != token {
		t.Fatalf("env: %+v", dep.Env)
	}
	q := clientFor(t, c, "stranger", execGas)
	bal := func(who string) string {
		t.Helper()
		v, err := q.Cw20Balance(ctx(t), token, who)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}

	t.Run("the treasury reads back as holding the token", func(t *testing.T) {
		raw, err := q.SmartQuery(ctx(t), treasury, []byte(`{"config":{}}`))
		if err != nil {
			t.Fatal(err)
		}
		var cf struct {
			Denom string `json:"denom"`
			Cw20  string `json:"cw20"`
		}
		if err := json.Unmarshal(raw, &cf); err != nil || cf.Cw20 != token || cf.Denom != "tUSD" {
			t.Fatalf("config %s (%v)", raw, err)
		}
		in, err := q.Cw20TokenInfo(ctx(t), token)
		if err != nil || in.Symbol != "tUSD" || in.Decimals != 6 || in.TotalSupply != "300000000" {
			t.Fatalf("token info %+v %v", in, err)
		}
		if bal(acc["funder"].Addr) != "300000000" {
			t.Fatal("opening balance missing")
		}
	})

	e.env["ME_ADMIN_KEY_HEX"] = hexKey(acc["admin"])
	e.env["ME_FEE_AMOUNT"] = feeFor(execGas)
	e.env["ME_GAS_LIMIT"] = fmt.Sprint(execGas)
	e.env["ME_STABLECOIN_CONTRACT"] = token
	e.env["ME_TREASURY_CONTRACT"] = treasury
	e.env["ME_DELEGATIONS_CONTRACT"] = delAddr

	t.Run("only the minter mints, with chainctl", func(t *testing.T) {
		if out, err := e.ctl("stablecoin", "mint", "--to", acc["funder"].Addr, "--amount", "700000000"); err != nil {
			t.Fatalf("mint: %v\n%s", err, out)
		}
		if got := bal(acc["funder"].Addr); got != "1000000000" {
			t.Fatalf("funder holds %s", got)
		}
		e.env["ME_ADMIN_KEY_HEX"] = hexKey(acc["stranger"])
		if _, err := e.ctl("stablecoin", "mint", "--to", acc["stranger"].Addr, "--amount", "1"); err == nil || !strings.Contains(err.Error(), "Unauthorized") {
			t.Fatalf("a stranger minted: %v", err)
		}
		e.env["ME_ADMIN_KEY_HEX"] = hexKey(acc["admin"])
	})

	t.Run("deposit with chainctl uses the token's Send", func(t *testing.T) {
		e.env["ME_ADMIN_KEY_HEX"] = hexKey(acc["funder"])
		defer func() { e.env["ME_ADMIN_KEY_HEX"] = hexKey(acc["admin"]) }()
		out, err := e.ctl("treasury", "deposit", "--amount", "500000000", "--donation-ref", "don_1", "--program", "flood")
		if err != nil {
			t.Fatalf("deposit: %v\n%s", err, out)
		}
		if got := bal(treasury); got != "500000000" {
			t.Fatalf("treasury holds %s", got)
		}
		if got := bal(acc["funder"].Addr); got != "500000000" {
			t.Fatalf("funder holds %s", got)
		}
	})

	t.Run("a native deposit and a forged Receive are refused by the real contract", func(t *testing.T) {
		f := clientFor(t, c, "funder", execGas)
		res, err := f.ExecuteTx(ctx(t), treasury, []byte(`{"deposit":{"donation_ref":"x","program":"p"}}`), []chain.Coin{{Denom: HubFeeDenom, Amount: "5"}})
		wantFail(t, c, res, err, "deposit with that token's Send")
		hook := `{"receive":{"sender":"` + acc["funder"].Addr + `","amount":"1","msg":"eyJkZXBvc2l0Ijp7ImRvbmF0aW9uX3JlZiI6ImYiLCJwcm9ncmFtIjoicCJ9fQ=="}}`
		res, err = f.ExecuteTx(ctx(t), treasury, []byte(hook), nil)
		wantFail(t, c, res, err, "only the treasury's token contract")
	})

	// ---- pay a case in the token through the gateway's own message path ----
	e.env["ME_ADMIN_KEY_HEX"] = hexKey(acc["admin"])
	exp := c.Now().Add(30 * 24 * time.Hour).UTC().Format(time.RFC3339)
	tokenHash := "sha256:" + strings.Repeat("ab", 32)
	if out, err := e.ctl("register-delegation", "--id", "dlg_1", "--agent-address", acc["agent"].Addr, "--token-hash", tokenHash,
		"--per-tx-cents", "50000", "--per-period-cents", "100000", "--period-secs", "86400", "--expires", exp); err != nil {
		t.Fatalf("register: %v\n%s", err, out)
	}
	rk := sha256.Sum256([]byte("chainsim/tusd-recipient"))
	recipient, _ := chain.AddressFromPubKey(HubPrefix, pubOf(rk[:]))
	salt := bytes.Repeat([]byte{9}, 32)
	agent := clientFor(t, c, "agent", execGas)
	mk := func(caseID string, usd float64) lib.Approval {
		ap := lib.Approval{ChainID: c.ChainID, Treasury: treasury, CaseID: caseID, AmountUSD: usd, RecipientCommitment: chain.RecipientCommitment(salt, recipient, caseID),
			DecisionLeaf: "sha256:" + strings.Repeat("01", 32), Expires: c.Now().Add(time.Hour).UTC().Format(time.RFC3339)}
		if err := ap.Sign(rules); err != nil {
			t.Fatal(err)
		}
		return ap
	}

	t.Run("a payout is a token transfer to the recipient", func(t *testing.T) {
		res, err := chain.PayCase(ctx(t), agent, treasury, mk("case_tusd", 180.5), recipient, salt, "dlg_1")
		if err != nil || res.Adopted {
			t.Fatalf("pay: %+v %v", res, err)
		}
		// $180.50 is 18050 cents of 10000 units
		if got := bal(recipient); got != "180500000" {
			t.Fatalf("recipient holds %s, want 180500000", got)
		}
		if got := bal(treasury); got != "319500000" {
			t.Fatalf("treasury holds %s", got)
		}
		if got := c.Balance(recipient, HubFeeDenom); got != "0" && got != "" {
			t.Fatalf("the recipient was paid in the native coin too: %s", got)
		}
		p, err := chain.QueryPayout(ctx(t), q, treasury, "case_tusd")
		if err != nil || p == nil {
			t.Fatalf("payout record: %+v %v", p, err)
		}
		// the transfer is in the same transaction's events, from the token contract
		tx, err := q.FindContractTxs(ctx(t), treasury, chain.PayoutEvent, "case_id", "case_tusd")
		if err != nil || len(tx) != 1 {
			t.Fatalf("find: %d %v", len(tx), err)
		}
	})

	t.Run("a payout the token balance cannot cover fails whole", func(t *testing.T) {
		// Ask the treasury for more than it holds: first sweep most of it to the reserve.
		admin := clientFor(t, c, "admin", execGas)
		if _, err := admin.ExecuteTx(ctx(t), treasury, []byte(`{"propose_sweep":{"amount":"319000000"}}`), nil); err != nil {
			t.Fatal(err)
		}
		c.Advance(3 * time.Minute)
		if _, err := q.ExecuteTx(ctx(t), treasury, []byte(`{"execute_sweep":{}}`), nil); err != nil {
			t.Fatal(err)
		}
		if got := bal(acc["stranger"].Addr); got != "319000000" {
			t.Fatalf("reserve holds %s", got)
		}
		if got := bal(treasury); got != "500000" {
			t.Fatalf("treasury holds %s", got)
		}
		ap := mk("case_short", 100)
		msg, _ := chain.PayMsg(ap, recipient, salt, "case_short", "dlg_1")
		_, err := agent.ExecuteTx(ctx(t), treasury, msg, nil)
		if err == nil || !strings.Contains(err.Error(), "failed in block") {
			t.Fatalf("a short treasury paid: %v", err)
		}
		if p, _ := chain.QueryPayout(ctx(t), q, treasury, "case_short"); p != nil {
			t.Fatal("a failed transfer left a payout record")
		}
		if got := bal(recipient); got != "180500000" {
			t.Fatalf("recipient holds %s", got)
		}
	})

	t.Run("a wallet that holds only the token pays on the charity's fee grant", func(t *testing.T) {
		pk := sha256.Sum256([]byte("chainsim/pauper"))
		pauper, _ := chain.AddressFromPubKey(HubPrefix, pubOf(pk[:]))
		granter := clientFor(t, c, "operator", execGas)
		const limit = "200000"
		fee := feeFor(execGas)
		if _, err := granter.GrantFee(ctx(t), pauper, chain.Coin{Denom: HubFeeDenom, Amount: limit}, c.Now().Add(24*time.Hour)); err != nil {
			t.Fatalf("grant: %v", err)
		}
		if out, err := e.ctl("stablecoin", "mint", "--to", pauper, "--amount", "20000000"); err != nil {
			t.Fatalf("mint: %v\n%s", err, out)
		}
		if c.Balance(pauper, HubFeeDenom) != "0" || bal(pauper) != "20000000" {
			t.Fatalf("the wallet should hold only the token: %s umec, %s tUSD", c.Balance(pauper, HubFeeDenom), bal(pauper))
		}
		granterBefore, treasuryBefore := c.Balance(granter.Address(), HubFeeDenom), bal(treasury)
		pcl, err := chain.NewClient(chain.Config{RESTURL: c.URL, ChainID: c.ChainID, Bech32Prefix: HubPrefix, FeeDenom: HubFeeDenom, FeeAmount: fee, GasLimit: execGas,
			PrivateKey: pk[:], FeeGranter: granter.Address(), PollInterval: 20 * time.Millisecond, PollTimeout: 20 * time.Second})
		if err != nil {
			t.Fatal(err)
		}
		msg, err := chain.TreasuryTokenDepositMsg(treasury, "5000000", "don_pauper", "flood")
		if err != nil {
			t.Fatal(err)
		}
		res, err := pcl.ExecuteTx(ctx(t), token, msg, nil)
		if err != nil {
			t.Fatalf("a wallet with no fee coin could not pay on the grant: %v", err)
		}
		if v, _ := res.Attr("wasm-glassbox_deposit", "depositor"); v != pauper {
			t.Fatalf("deposit event: %+v", res.Events)
		}
		if c.Balance(pauper, HubFeeDenom) != "0" || bal(pauper) != "15000000" || bal(treasury) == treasuryBefore {
			t.Fatalf("after: wallet %s umec, %s tUSD; treasury %s (was %s)", c.Balance(pauper, HubFeeDenom), bal(pauper), bal(treasury), treasuryBefore)
		}
		if c.Balance(granter.Address(), HubFeeDenom) == granterBefore {
			t.Fatal("the granter did not pay the fee")
		}
		al, err := q.FeeAllowance(ctx(t), granter.Address(), pauper)
		if err != nil || al == nil || al.SpendLimit.Denom != HubFeeDenom {
			t.Fatalf("allowance %+v %v", al, err)
		}
		want := new(big.Int).Sub(mustBig(limit), mustBig(fee))
		if al.SpendLimit.Amount != want.String() {
			t.Fatalf("the grant has %s left, want %s (one fee spent)", al.SpendLimit.Amount, want)
		}
		// Without the grant the same wallet cannot send: a client that does not name a granter pays its own fee, which it does not have.
		own, err := chain.NewClient(chain.Config{RESTURL: c.URL, ChainID: c.ChainID, Bech32Prefix: HubPrefix, FeeDenom: HubFeeDenom, FeeAmount: fee, GasLimit: execGas,
			PrivateKey: pk[:], PollInterval: 20 * time.Millisecond, PollTimeout: 20 * time.Second})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := own.ExecuteTx(ctx(t), token, msg, nil); err == nil {
			t.Fatal("a wallet with no fee coin paid its own fee")
		}
		// A client that names the wrong granter (no grant from it) is refused.
		other, _ := own.WithFeeGranter(clientFor(t, c, "agent", execGas).Address())
		if _, err := other.ExecuteTx(ctx(t), token, msg, nil); err == nil {
			t.Fatal("a fee was charged to an account that made no grant")
		}
	})
}

func mustBig(s string) *big.Int {
	n, ok := new(big.Int).SetString(s, 10)
	if !ok {
		panic("not a number: " + s)
	}
	return n
}
