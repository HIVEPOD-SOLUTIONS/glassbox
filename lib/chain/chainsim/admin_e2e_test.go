package chainsim

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"math/big"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"glassbox/lib"
	"glassbox/lib/chain"
	"glassbox/lib/chain/chainctl"
)

// recorder remembers every URL a client requests, so a test can say which searches PayCase ran.
type recorder struct {
	mu   sync.Mutex
	urls []string
}

func (r *recorder) RoundTrip(req *http.Request) (*http.Response, error) {
	r.mu.Lock()
	r.urls = append(r.urls, req.URL.RequestURI())
	r.mu.Unlock()
	return http.DefaultTransport.RoundTrip(req)
}

func (r *recorder) reset() { r.mu.Lock(); r.urls = nil; r.mu.Unlock() }

func (r *recorder) searches() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []string
	for _, u := range r.urls {
		if strings.HasPrefix(u, "/cosmos/tx/v1beta1/txs?") {
			q, _ := url.ParseQuery(strings.TrimPrefix(u, "/cosmos/tx/v1beta1/txs?"))
			out = append(out, q.Get("events"))
		}
	}
	return out
}

// TestAdminControlsOnTheRealChain deploys the treasury, anchor and delegations with the admin
// configuration and drives every admin mechanism through chainctl on the real wasmvm 1.4.1.
func TestAdminControlsOnTheRealChain(t *testing.T) {
	const (
		delay      = 3600 // delay_secs for key, rate and cap-raising changes (and the anchor's)
		sweepDelay = 7200 // sweep_delay_secs
		capCents   = 120000
		window     = 86400
	)
	names := []string{"deployer", "operator", "operator2", "agent", "admin", "tadmin", "aadmin", "newadmin", "pauser", "reserve", "funder", "stranger", "dadmin2"}
	c := New(t, Options{Accounts: names})
	acc := c.Accounts
	gas := &gasLog{}
	defer func() {
		t.Log("GAS USED PER NEW OPERATION (limit in brackets)")
		for _, r := range gas.rows {
			t.Logf("  %-46s %9s  [%s]", r[0], r[1], r[2])
		}
	}()

	e := &env{t: t, c: c, dir: t.TempDir(), env: map[string]string{
		"ME_REST_URL": c.URL, "ME_CHAIN_ID": c.ChainID, "ME_EXPECT_CHAIN_ID": c.ChainID, "ME_BECH32_PREFIX": HubPrefix, "ME_FEE_DENOM": HubFeeDenom,
		"ME_DEPLOYER_KEY_HEX": hexKey(acc["deployer"]),
	}}
	rulesOld := lib.DevSigner(lib.RoleRules)
	rulesNew := lib.NewSignerFromSeed(bytes.Repeat([]byte{0x42}, 32))
	logOld := lib.DevSigner(lib.RoleLog)
	logNew := lib.NewSignerFromSeed(bytes.Repeat([]byte{0x43}, 32))

	// ---- deploy with the admin configuration, through deploy.json ----
	sums := checksums(t)
	art := func(n string) map[string]any {
		abs, _ := filepath.Abs(filepath.Join(workingArtifacts(t), n))
		return map[string]any{"wasm": abs, "sha256": sums[n]}
	}
	cfg := map[string]any{
		"contracts":   map[string]any{"anchor": art("glassbox_anchor.wasm"), "delegations": art("glassbox_delegations.wasm"), "treasury": art("glassbox_treasury.wasm")},
		"anchor":      map[string]any{"operators": []string{acc["operator"].Addr}, "log_pubkey": logOld.DID, "admin": acc["aadmin"].Addr, "delay_secs": delay},
		"delegations": map[string]any{"admins": []string{acc["admin"].Addr}},
		"treasury": map[string]any{"denom": HubFeeDenom, "rules_pubkey": rulesOld.DID, "units_per_cent": centsUnit,
			"admin": acc["tadmin"].Addr, "pausers": []string{acc["pauser"].Addr}, "reserve": acc["reserve"].Addr,
			"delay_secs": delay, "sweep_delay_secs": sweepDelay, "global_cap_cents": capCents, "global_window_secs": window, "max_rate_change_bps": 500},
		"label_prefix": "glassbox-admin-sim",
		"admin":        acc["deployer"].Addr,
		"gas": map[string]any{"store_code": map[string]any{"gas_limit": storeGas, "fee": feeFor(storeGas)},
			"instantiate": map[string]any{"gas_limit": instGas, "fee": feeFor(instGas)}},
	}
	raw, _ := json.MarshalIndent(cfg, "", " ")
	cfgPath := filepath.Join(e.dir, "deploy.json")
	if err := os.WriteFile(cfgPath, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	depPath := filepath.Join(e.dir, "deployment.json")
	if out, err := e.ctl("deploy", "--config", cfgPath, "--out", depPath, "--expect-chain-id", HubChainID, "--yes"); err != nil {
		t.Fatalf("deploy: %v\n%s", err, out)
	}
	var dep chainctl.Deployment
	rawDep, _ := os.ReadFile(depPath)
	if err := json.Unmarshal(rawDep, &dep); err != nil || !dep.Complete {
		t.Fatalf("deployment.json: %v %s", err, rawDep)
	}
	anchorAddr, delAddr, treasury := dep.Contracts["anchor"].Address, dep.Contracts["delegations"].Address, dep.Contracts["treasury"].Address
	gas.add("instantiate treasury with admin config", c.GasUsed(dep.Contracts["treasury"].InstantiateTx), instGas)
	gas.add("instantiate anchor with admin config", c.GasUsed(dep.Contracts["anchor"].InstantiateTx), instGas)

	e.env["ME_FEE_AMOUNT"] = feeFor(execGas)
	e.env["ME_GAS_LIMIT"] = fmt.Sprint(execGas)
	e.env["ME_DELEGATIONS_CONTRACT"], e.env["ME_TREASURY_CONTRACT"], e.env["ME_ANCHOR_CONTRACT"] = delAddr, treasury, anchorAddr

	// ctlAs runs a chainctl command signing as the named account.
	ctlAs := func(who string, args ...string) (string, error) {
		e.env["ME_ADMIN_KEY_HEX"] = hexKey(acc[who])
		defer delete(e.env, "ME_ADMIN_KEY_HEX")
		return e.ctl(args...)
	}
	// ok runs it, requires success, and records the gas under label.
	ok := func(label, who string, args ...string) string {
		t.Helper()
		out, err := ctlAs(who, args...)
		if err != nil {
			t.Fatalf("%s as %s: %v", strings.Join(args, " "), who, err)
		}
		h := strings.TrimSpace(out)
		if label != "" {
			gas.add(label, c.GasUsed(h), execGas)
		}
		return h
	}
	// refused requires the chain to include the transaction and fail it with the contract's message.
	refused := func(who, want string, args ...string) {
		t.Helper()
		_, err := ctlAs(who, args...)
		if err == nil || !strings.Contains(err.Error(), "failed in block") || !strings.Contains(err.Error(), want) {
			t.Fatalf("%s as %s: want a chain error containing %q, got: %v", strings.Join(args, " "), who, want, err)
		}
	}
	status := func() (cfgJSON map[string]json.RawMessage) {
		t.Helper()
		out, err := e.ctl("treasury", "status")
		if err != nil {
			t.Fatalf("status: %v", err)
		}
		if err := json.Unmarshal([]byte(out), &cfgJSON); err != nil {
			t.Fatal(err)
		}
		return
	}
	cfgField := func(name string) json.RawMessage {
		var m map[string]json.RawMessage
		json.Unmarshal(status()["config"], &m)
		return m[name]
	}

	// ---- fixtures: delegations, funds, approvals ----
	exp := func() string { return c.Now().Add(30 * 24 * time.Hour).UTC().Format(time.RFC3339) }
	tokenHash := "sha256:" + strings.Repeat("ab", 32)
	e.env["ME_ADMIN_KEY_HEX"] = hexKey(acc["admin"])
	for _, id := range []string{"dlg_1", "dlg_2"} {
		if out, err := e.ctl("register-delegation", "--id", id, "--agent-address", acc["agent"].Addr, "--token-hash", tokenHash,
			"--per-tx-cents", "50000", "--per-period-cents", "100000", "--period-secs", "86400", "--expires", exp()); err != nil {
			t.Fatalf("register %s: %v\n%s", id, err, out)
		}
	}
	delete(e.env, "ME_ADMIN_KEY_HEX")
	if _, err := clientFor(t, c, "funder", execGas).ExecuteTx(ctx(t), treasury, []byte(`{"deposit":{"donation_ref":"don_1","program":"flood"}}`),
		[]chain.Coin{{Denom: HubFeeDenom, Amount: "5000000000"}}); err != nil {
		t.Fatal(err)
	}

	recipient := func() string {
		k := sha256.Sum256([]byte("chainsim/recipient"))
		a, _ := chain.AddressFromPubKey(HubPrefix, pubOf(k[:]))
		return a
	}()
	salt := bytes.Repeat([]byte{7}, 32)
	signer := rulesOld
	mkApproval := func(caseID string, usd float64, s *lib.Signer) lib.Approval {
		ap := lib.Approval{ChainID: c.ChainID, Treasury: treasury, CaseID: caseID, AmountUSD: usd, RecipientCommitment: chain.RecipientCommitment(salt, recipient, caseID),
			DecisionLeaf: "sha256:" + strings.Repeat("01", 32), Expires: c.Now().Add(72 * time.Hour).UTC().Format(time.RFC3339)}
		if err := ap.Sign(s); err != nil {
			t.Fatal(err)
		}
		return ap
	}
	rec := &recorder{}
	agentCfg := chain.Config{RESTURL: c.URL, ChainID: c.ChainID, Bech32Prefix: HubPrefix, FeeDenom: HubFeeDenom, FeeAmount: feeFor(execGas), GasLimit: execGas,
		PrivateKey: acc["agent"].Key, PollInterval: 20 * time.Millisecond, PollTimeout: 20 * time.Second, HTTPClient: &http.Client{Transport: rec, Timeout: 30 * time.Second}}
	agent, err := chain.NewClient(agentCfg)
	if err != nil {
		t.Fatal(err)
	}
	// payRaw sends a Pay without PayCase's pre-checks, so a refusal reaches the chain.
	payRaw := func(caseID string, usd float64, s *lib.Signer, dlg string) (*chain.TxResult, error) {
		msg, err := chain.PayMsg(mkApproval(caseID, usd, s), recipient, salt, caseID, dlg)
		if err != nil {
			t.Fatal(err)
		}
		return agent.ExecuteTx(ctx(t), treasury, msg, nil)
	}
	payOK := func(label, caseID string, usd float64, dlg string) *chain.TxResult {
		t.Helper()
		res, err := payRaw(caseID, usd, signer, dlg)
		if err != nil {
			t.Fatalf("pay %s: %v", caseID, err)
		}
		if label != "" {
			gas.add(label, int64(res.GasUsed), execGas)
		}
		return res
	}
	payRefused := func(caseID string, usd float64, s *lib.Signer, dlg, want string) {
		t.Helper()
		res, err := payRaw(caseID, usd, s, dlg)
		wantFail(t, c, res, err, want)
		if p, _ := chain.QueryPayout(ctx(t), agent, treasury, caseID); p != nil {
			t.Fatalf("a refused payment shows as paid: %s", caseID)
		}
	}

	t.Run("status reads the deployed admin configuration", func(t *testing.T) {
		var cfgm struct {
			Admin            string   `json:"admin"`
			Pausers          []string `json:"pausers"`
			Reserve          string   `json:"reserve"`
			DelaySecs        uint64   `json:"delay_secs"`
			SweepDelaySecs   uint64   `json:"sweep_delay_secs"`
			GlobalCapCents   uint64   `json:"global_cap_cents"`
			GlobalWindowSecs uint64   `json:"global_window_secs"`
			MaxRateChangeBps uint32   `json:"max_rate_change_bps"`
			Paused           bool     `json:"paused"`
			UnitsPerCent     string   `json:"units_per_cent"`
		}
		if err := json.Unmarshal(status()["config"], &cfgm); err != nil {
			t.Fatal(err)
		}
		if cfgm.Admin != acc["tadmin"].Addr || len(cfgm.Pausers) != 1 || cfgm.Pausers[0] != acc["pauser"].Addr || cfgm.Reserve != acc["reserve"].Addr ||
			cfgm.DelaySecs != delay || cfgm.SweepDelaySecs != sweepDelay || cfgm.GlobalCapCents != capCents || cfgm.GlobalWindowSecs != window ||
			cfgm.MaxRateChangeBps != 500 || cfgm.Paused || cfgm.UnitsPerCent != centsUnit {
			t.Fatalf("config: %+v", cfgm)
		}
		for _, k := range []string{"global_spent", "balance"} {
			if _, ok := status()[k]; !ok {
				t.Fatalf("status lacks %s", k)
			}
		}
	})

	t.Run("pause blocks Pay and unpause restores it; only the admin may unpause", func(t *testing.T) {
		refused("stranger", "only the admin or a pauser may do this", "treasury", "pause")
		refused("stranger", "only the admin may do this", "treasury", "unpause")
		h := ok("treasury pause (by a pauser)", "pauser", "treasury", "pause")
		if string(cfgField("paused")) != "true" {
			t.Fatal("not paused")
		}
		res, err := payRaw("case_paused", 10, signer, "dlg_1")
		wantFail(t, c, res, err, "payments are paused")
		// PayCase reports the refusal and leaves the case unpaid
		if _, err := chain.PayCase(ctx(t), agent, treasury, mkApproval("case_paused", 10, signer), recipient, salt, "dlg_1"); err == nil || !strings.Contains(err.Error(), "paused") {
			t.Fatalf("PayCase while paused: %v", err)
		}
		// deposits and queries still work
		if _, err := clientFor(t, c, "funder", execGas).ExecuteTx(ctx(t), treasury, []byte(`{"deposit":{"donation_ref":"d2","program":"p"}}`), []chain.Coin{{Denom: HubFeeDenom, Amount: "1000"}}); err != nil {
			t.Fatalf("deposit while paused: %v", err)
		}
		refused("pauser", "only the admin may do this", "treasury", "unpause")
		refused("stranger", "only the admin may do this", "treasury", "unpause")
		ok("treasury unpause (by the admin)", "tadmin", "treasury", "unpause")
		if string(cfgField("paused")) != "false" {
			t.Fatal("still paused")
		}
		payOK("treasury pay (with the admin checks in place)", "case_p1", 10, "dlg_1")
		// the admin event is on chain
		tx := getTx(t, c, h)
		if v, _ := tx.Attr("wasm-glassbox_admin", "action"); v != "pause" {
			t.Fatalf("admin event: %+v", tx.Events)
		}
		if v, _ := tx.Attr("wasm-glassbox_admin", "by"); v != acc["pauser"].Addr {
			t.Fatalf("admin event by: %q", v)
		}
	})

	bal := func(addr string) *big.Int {
		v, _ := new(big.Int).SetString(c.Balance(addr, HubFeeDenom), 10)
		return v
	}
	fee := func() *big.Int { v, _ := new(big.Int).SetString(feeFor(execGas), 10); return v }
	int64s := func(v int64) *big.Int { return big.NewInt(v) }
	needEq := func(what string, got, want *big.Int) {
		t.Helper()
		if got.Cmp(want) != 0 {
			t.Fatalf("%s = %s, want %s", what, got, want)
		}
	}
	pending := func(field string) (effectiveAt uint64, present bool) {
		var p struct {
			EffectiveAt uint64 `json:"effective_at"`
		}
		raw := cfgField(field)
		if string(raw) == "null" || raw == nil {
			return 0, false
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			t.Fatal(err)
		}
		return p.EffectiveAt, true
	}
	secs := func(n int) time.Duration { return time.Duration(n) * time.Second }

	t.Run("rules key rotation: the delay, one pending change, the old key refused after apply", func(t *testing.T) {
		refused("stranger", "only the admin may do this", "treasury", "propose-rules-key", "--pubkey", rulesNew.DID)
		ok("treasury propose-rules-key", "tadmin", "treasury", "propose-rules-key", "--pubkey", rulesNew.DID)
		if at, present := pending("pending_rules_key"); !present || at != uint64(c.Now().Unix())+delay {
			t.Fatalf("pending_rules_key effective_at %d, want %d", at, c.Now().Unix()+delay)
		}
		refused("tadmin", "already pending", "treasury", "propose-rules-key", "--pubkey", rulesNew.DID)
		ok("treasury cancel-rules-key", "tadmin", "treasury", "cancel-rules-key")
		if _, present := pending("pending_rules_key"); present {
			t.Fatal("still pending after cancel")
		}
		refused("tadmin", "no rules key change is pending", "treasury", "cancel-rules-key")
		ok("", "tadmin", "treasury", "propose-rules-key", "--pubkey", rulesNew.DID)
		refused("stranger", "not effective until", "treasury", "apply-rules-key")
		payOK("", "case_k0", 10, "dlg_1") // the old key still works until the change is applied
		held := mkApproval("case_old_key", 10, rulesOld)

		c.Advance(secs(delay))
		ok("treasury apply-rules-key (by anyone)", "stranger", "treasury", "apply-rules-key")
		if _, present := pending("pending_rules_key"); present {
			t.Fatal("still pending after apply")
		}
		// the approval the OLD key signed before the rotation is now refused by the real contract
		msg, _ := chain.PayMsg(held, recipient, salt, "case_old_key", "dlg_1")
		res, err := agent.ExecuteTx(ctx(t), treasury, msg, nil)
		wantFail(t, c, res, err, "approval signature is not valid for the rules key")
		signer = rulesNew
		payOK("", "case_k1", 10, "dlg_1")
		refused("tadmin", "no rules key change is pending", "treasury", "apply-rules-key")
	})

	t.Run("sweep reaches the reserve only after the delay, and only the reserve", func(t *testing.T) {
		refused("stranger", "only the admin may do this", "treasury", "propose-sweep", "--amount", "1000000")
		ok("treasury propose-sweep", "tadmin", "treasury", "propose-sweep", "--amount", "1000000")
		refused("tadmin", "already pending", "treasury", "propose-sweep", "--amount", "5")
		refused("stranger", "not effective until", "treasury", "execute-sweep")
		c.Advance(secs(sweepDelay))
		tBefore, rBefore, sBefore := bal(treasury), bal(acc["reserve"].Addr), bal(acc["stranger"].Addr)
		h := ok("treasury execute-sweep (by anyone)", "stranger", "treasury", "execute-sweep")
		needEq("reserve balance change", new(big.Int).Sub(bal(acc["reserve"].Addr), rBefore), int64s(1_000_000))
		needEq("treasury balance change", new(big.Int).Sub(tBefore, bal(treasury)), int64s(1_000_000))
		// the caller paid only the fee: the sweep did not touch the caller's own balance
		needEq("caller's balance change", new(big.Int).Sub(sBefore, bal(acc["stranger"].Addr)), fee())
		if v, _ := getTx(t, c, h).Attr("wasm-glassbox_admin", "reserve"); v != acc["reserve"].Addr {
			t.Fatalf("event reserve %q", v)
		}
		refused("stranger", "no sweep change is pending", "treasury", "execute-sweep")
		// cancel, and a sweep larger than the balance is refused at execution
		ok("", "tadmin", "treasury", "propose-sweep", "--amount", "99999999999999999")
		ok("treasury cancel-sweep", "tadmin", "treasury", "cancel-sweep")
		ok("", "tadmin", "treasury", "propose-sweep", "--amount", "99999999999999999")
		c.Advance(secs(sweepDelay))
		refused("stranger", "exceeds the balance", "treasury", "execute-sweep")
		ok("", "tadmin", "treasury", "cancel-sweep")
		refused("tadmin", "no sweep change is pending", "treasury", "cancel-sweep")
	})

	t.Run("treasury-wide cap spans delegations, then the rolling window releases it", func(t *testing.T) {
		// everything paid so far leaves the window (spend times round up to the next hour: SPEND_BUCKET_SECS)
		c.Advance(secs(window + 3600 + 60))
		payOK("", "g1", 500, "dlg_1")
		payOK("", "g2", 500, "dlg_2") // 100000 cents in the window
		// dlg_2 has room under its own caps (50000 of 100000 used), but the treasury would reach 130000
		payRefused("g3", 300, signer, "dlg_2", "amount would exceed the treasury-wide cap")
		payOK("treasury pay reaching the global cap exactly", "g3", 200, "dlg_2")
		payRefused("g4", 1, signer, "dlg_1", "amount would exceed the treasury-wide cap")
		var gs struct {
			Spent uint64 `json:"spent_cents"`
		}
		json.Unmarshal(status()["global_spent"], &gs)
		if gs.Spent != capCents {
			t.Fatalf("global_spent %d", gs.Spent)
		}
		// plus the contract's one-hour spend bucket
		c.Advance(secs(window + 3600 + 60))
		payOK("", "g4", 300, "dlg_2") // the window rolled
		json.Unmarshal(status()["global_spent"], &gs)
		if gs.Spent != 30000 {
			t.Fatalf("global_spent after the window rolled: %d", gs.Spent)
		}

		// immediate changes may only tighten; raising goes through the delay
		refused("stranger", "only the admin may do this", "treasury", "set-global-cap", "--cap-cents", "1000", "--window-secs", "86400")
		refused("tadmin", "propose it with a delay", "treasury", "set-global-cap", "--cap-cents", "200000", "--window-secs", "86400")
		ok("treasury set-global-cap (tightening)", "tadmin", "treasury", "set-global-cap", "--cap-cents", "100000", "--window-secs", "86400")
		if string(cfgField("global_cap_cents")) != "100000" {
			t.Fatalf("cap %s", cfgField("global_cap_cents"))
		}
		ok("treasury propose-global-cap", "tadmin", "treasury", "propose-global-cap", "--cap-cents", "500000", "--window-secs", "172800")
		refused("tadmin", "already pending", "treasury", "propose-global-cap", "--cap-cents", "1", "--window-secs", "1")
		refused("stranger", "not effective until", "treasury", "apply-global-cap")
		ok("treasury cancel-global-cap", "tadmin", "treasury", "cancel-global-cap")
		ok("", "tadmin", "treasury", "propose-global-cap", "--cap-cents", "500000", "--window-secs", "172800")
		c.Advance(secs(delay))
		ok("treasury apply-global-cap (by anyone)", "stranger", "treasury", "apply-global-cap")
		if string(cfgField("global_cap_cents")) != "500000" || string(cfgField("global_window_secs")) != "172800" {
			t.Fatalf("cap now %s over %s", cfgField("global_cap_cents"), cfgField("global_window_secs"))
		}
	})

	t.Run("rate: bounded per change, delayed, and applied to later payouts", func(t *testing.T) {
		refused("stranger", "only the admin may do this", "treasury", "propose-rate", "--units-per-cent", "10500")
		refused("tadmin", "exceeds the allowed 500 basis points", "treasury", "propose-rate", "--units-per-cent", "10501")
		refused("tadmin", "exceeds the allowed 500 basis points", "treasury", "propose-rate", "--units-per-cent", "9499")
		ok("treasury propose-rate", "tadmin", "treasury", "propose-rate", "--units-per-cent", "10500") // exactly +5%
		refused("tadmin", "already pending", "treasury", "propose-rate", "--units-per-cent", "10000")
		refused("stranger", "not effective until", "treasury", "apply-rate")
		ok("treasury cancel-rate", "tadmin", "treasury", "cancel-rate")
		ok("", "tadmin", "treasury", "propose-rate", "--units-per-cent", "10500")
		before := bal(recipient)
		payOK("", "r_old", 10, "dlg_1")
		needEq("payout at the old rate", new(big.Int).Sub(bal(recipient), before), int64s(1000*10000))
		c.Advance(secs(delay))
		ok("treasury apply-rate (by anyone)", "stranger", "treasury", "apply-rate")
		if string(cfgField("units_per_cent")) != `"10500"` {
			t.Fatalf("rate %s", cfgField("units_per_cent"))
		}
		before = bal(recipient)
		payOK("", "r_new", 10, "dlg_1")
		needEq("payout at the new rate", new(big.Int).Sub(bal(recipient), before), int64s(1000*10500))
	})

	t.Run("admin handover is two steps: a typo cannot take authority", func(t *testing.T) {
		refused("stranger", "only the admin may do this", "treasury", "propose-admin", "--new-admin", acc["newadmin"].Addr)
		// proposed to an address nobody can sign for: the admin keeps every power
		ok("treasury propose-admin", "tadmin", "treasury", "propose-admin", "--new-admin", recipient)
		refused("stranger", "only the proposed admin may accept", "treasury", "accept-admin")
		refused("tadmin", "only the proposed admin may accept", "treasury", "accept-admin")
		ok("", "tadmin", "treasury", "pause")
		ok("", "tadmin", "treasury", "unpause")
		// propose the right address (this replaces the typo) and accept from it
		ok("", "tadmin", "treasury", "propose-admin", "--new-admin", acc["newadmin"].Addr)
		h := ok("treasury accept-admin", "newadmin", "treasury", "accept-admin")
		if v, _ := getTx(t, c, h).Attr("wasm-glassbox_admin", "previous_admin"); v != acc["tadmin"].Addr {
			t.Fatalf("previous_admin %q", v)
		}
		refused("tadmin", "only the admin or a pauser may do this", "treasury", "pause")
		refused("tadmin", "only the admin may do this", "treasury", "unpause")
		ok("", "newadmin", "treasury", "pause")
		ok("", "newadmin", "treasury", "unpause")
		var admin string
		json.Unmarshal(cfgField("admin"), &admin)
		if admin != acc["newadmin"].Addr {
			t.Fatalf("admin %s", admin)
		}
	})

	t.Run("anchor: operator update and log key rotation", func(t *testing.T) {
		root := sha256.Sum256([]byte("admin e2e root"))
		anchorAs := func(who string, s *lib.Signer, size uint64) (*chain.TxResult, error) {
			cp := lib.SignCheckpoint(s, "glassbox", size, root[:], c.Now().UTC().Format(time.RFC3339))
			msg, err := chain.AnchorMsg(cp)
			if err != nil {
				t.Fatal(err)
			}
			return clientFor(t, c, who, execGas).ExecuteTx(ctx(t), anchorAddr, msg, nil)
		}
		mustAnchor := func(who string, s *lib.Signer, size uint64) {
			t.Helper()
			if _, err := anchorAs(who, s, size); err != nil {
				t.Fatalf("anchor %d as %s: %v", size, who, err)
			}
		}
		failAnchor := func(who string, s *lib.Signer, size uint64, want string) {
			t.Helper()
			res, err := anchorAs(who, s, size)
			wantFail(t, c, res, err, want)
		}
		mustAnchor("operator", logOld, 13)
		failAnchor("operator2", logOld, 14, "unauthorized: sender is not an operator")
		refused("operator", "only the admin may do this", "anchor", "update-operators", "--add", acc["operator2"].Addr)
		refused("stranger", "only the admin may do this", "anchor", "update-operators", "--add", acc["stranger"].Addr)
		ok("anchor update-operators (add)", "aadmin", "anchor", "update-operators", "--add", acc["operator2"].Addr)
		mustAnchor("operator2", logOld, 14)

		refused("operator", "only the admin may do this", "anchor", "propose-log-key", "--pubkey", logNew.DID)
		ok("anchor propose-log-key", "aadmin", "anchor", "propose-log-key", "--pubkey", logNew.DID)
		refused("aadmin", "already pending", "anchor", "propose-log-key", "--pubkey", logNew.DID)
		refused("stranger", "not effective until", "anchor", "apply-log-key")
		mustAnchor("operator", logOld, 15) // the old key still anchors until the change is applied
		ok("anchor cancel-log-key", "aadmin", "anchor", "cancel-log-key")
		refused("aadmin", "no log key change is pending", "anchor", "cancel-log-key")
		ok("", "aadmin", "anchor", "propose-log-key", "--pubkey", logNew.DID)
		c.Advance(secs(delay))
		ok("anchor apply-log-key (by anyone)", "stranger", "anchor", "apply-log-key")
		failAnchor("operator", logOld, 16, "log signature is not valid")
		mustAnchor("operator", logNew, 17)

		ok("anchor update-operators (remove)", "aadmin", "anchor", "update-operators", "--remove", acc["operator"].Addr)
		failAnchor("operator", logNew, 18, "unauthorized: sender is not an operator")
		refused("aadmin", "no operators", "anchor", "update-operators", "--remove", acc["operator2"].Addr)
		mustAnchor("operator2", logNew, 18)
		raw, err := e.ctl("anchor", "status")
		if err != nil || !strings.Contains(raw, acc["aadmin"].Addr) {
			t.Fatalf("anchor status: %v %s", err, raw)
		}
	})

	t.Run("delegations: admins can be updated, never down to none", func(t *testing.T) {
		refused("stranger", "only a charity admin may do this", "delegations", "update-admins", "--add", acc["stranger"].Addr)
		ok("delegations update-admins (add)", "admin", "delegations", "update-admins", "--add", acc["dadmin2"].Addr)
		// the new admin can register a delegation
		e.env["ME_ADMIN_KEY_HEX"] = hexKey(acc["dadmin2"])
		if out, err := e.ctl("register-delegation", "--id", "dlg_3", "--agent-address", acc["agent"].Addr, "--token-hash", tokenHash,
			"--per-tx-cents", "1000", "--per-period-cents", "2000", "--period-secs", "86400", "--expires", exp()); err != nil {
			t.Fatalf("register as the new admin: %v\n%s", err, out)
		}
		delete(e.env, "ME_ADMIN_KEY_HEX")
		refused("admin", "the admin list cannot become empty", "delegations", "update-admins", "--remove", acc["admin"].Addr+","+acc["dadmin2"].Addr)
		refused("admin", "is not an admin", "delegations", "update-admins", "--remove", acc["stranger"].Addr)
		ok("delegations update-admins (remove)", "dadmin2", "delegations", "update-admins", "--remove", acc["admin"].Addr)
		refused("admin", "only a charity admin may do this", "delegations", "update-admins", "--add", acc["admin"].Addr)
	})

	t.Run("PayCase finds the payout through wasm.case_id", func(t *testing.T) {
		pcAgent := agent
		ap := mkApproval("case_wasm", 20, signer)
		res, err := chain.PayCase(ctx(t), pcAgent, treasury, ap, recipient, salt, "dlg_1")
		if err != nil || res.Adopted {
			t.Fatalf("first PayCase: %+v %v", res, err)
		}
		gas.add("treasury pay (PayCase, with case_id attribute)", c.GasUsed(res.TxRef), execGas)
		// the real REST gateway accepts the unquoted wasm.case_id query and returns exactly that transaction
		var found struct {
			TxResponses []struct {
				TxHash string `json:"txhash"`
			} `json:"tx_responses"`
		}
		getJSON(t, c.URL+"/cosmos/tx/v1beta1/txs?events="+url.QueryEscape("wasm.case_id=case_wasm"), &found)
		if len(found.TxResponses) != 1 || !strings.EqualFold(found.TxResponses[0].TxHash, res.TxRef) {
			t.Fatalf("wasm.case_id search: %+v (want %s)", found, res.TxRef)
		}
		// a second PayCase adopts it with one indexed search and no scan of the treasury's executions
		rec.reset()
		res2, err := chain.PayCase(ctx(t), pcAgent, treasury, ap, recipient, salt, "dlg_1")
		if err != nil || !res2.Adopted || !strings.EqualFold(res2.TxRef, res.TxRef) {
			t.Fatalf("second PayCase: %+v %v", res2, err)
		}
		if got := rec.searches(); len(got) != 1 || got[0] != "wasm.case_id=case_wasm" {
			t.Fatalf("searches: %v", got)
		}
		// a case id the REST search cannot express (a space) is found by the fallback scan
		ap3 := mkApproval("case with space", 20, signer)
		res3, err := chain.PayCase(ctx(t), pcAgent, treasury, ap3, recipient, salt, "dlg_1")
		if err != nil || res3.Adopted {
			t.Fatalf("PayCase with a space in the case id: %+v %v", res3, err)
		}
		rec.reset()
		res4, err := chain.PayCase(ctx(t), pcAgent, treasury, ap3, recipient, salt, "dlg_1")
		if err != nil || !res4.Adopted || !strings.EqualFold(res4.TxRef, res3.TxRef) {
			t.Fatalf("adopting the spaced case: %+v %v", res4, err)
		}
		if got := rec.searches(); len(got) != 1 || got[0] != "execute._contract_address="+treasury {
			t.Fatalf("searches for the spaced case: %v", got)
		}
	})
}

// getTx fetches a transaction's events from the real REST API.
func getTx(t *testing.T, c *Chain, hash string) *chain.TxResult {
	t.Helper()
	var r struct {
		TxResponse struct {
			Events []struct {
				Type       string `json:"type"`
				Attributes []struct {
					Key   string `json:"key"`
					Value string `json:"value"`
				} `json:"attributes"`
			} `json:"events"`
		} `json:"tx_response"`
	}
	getJSON(t, c.URL+"/cosmos/tx/v1beta1/txs/"+hash, &r)
	res := &chain.TxResult{Hash: hash}
	for _, ev := range r.TxResponse.Events {
		e := chain.Event{Type: ev.Type}
		for _, a := range ev.Attributes {
			e.Attributes = append(e.Attributes, chain.Attribute{Key: a.Key, Value: a.Value})
		}
		res.Events = append(res.Events, e)
	}
	return res
}
