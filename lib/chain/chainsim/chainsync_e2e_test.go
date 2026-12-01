package chainsim

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"glassbox/lib"
	"glassbox/lib/chain"
	"glassbox/lib/chain/chainctl"
	"glassbox/services/chainsync/syncer"
)

// memLog is the fake public log chainsync reads and appends to.
type memLog struct {
	mu      sync.Mutex
	entries []lib.Entry
	byLeaf  map[string]bool
}

func (l *memLog) Entries(_ context.Context, from uint64, limit int, subject, typ string) ([]lib.Entry, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := []lib.Entry{}
	for i := from; i < uint64(len(l.entries)) && len(out) < limit; i++ {
		e := l.entries[i]
		if (subject == "" || e.Record.Subject == subject) && (typ == "" || e.Record.Type == typ) {
			out = append(out, e)
		}
	}
	return out, nil
}

func (l *memLog) Append(_ context.Context, rec lib.Record) (lib.AppendResult, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := rec.Validate(); err != nil {
		return lib.AppendResult{}, err
	}
	if err := rec.VerifySignature(); err != nil {
		return lib.AppendResult{}, err
	}
	leaf, _ := rec.LeafHash()
	lh := lib.HashString(leaf)
	if l.byLeaf == nil {
		l.byLeaf = map[string]bool{}
	}
	if !l.byLeaf[lh] {
		raw, _ := json.Marshal(rec)
		var back lib.Record
		_ = json.Unmarshal(raw, &back)
		l.entries = append(l.entries, lib.Entry{Index: uint64(len(l.entries)), LeafHash: lh, Record: back})
		l.byLeaf[lh] = true
	}
	return lib.AppendResult{LeafHash: lh}, nil
}

func (l *memLog) put(t *testing.T, rec lib.Record, by *lib.Signer) {
	t.Helper()
	if err := rec.Sign(by); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Append(context.Background(), rec); err != nil {
		t.Fatal(err)
	}
}

func (l *memLog) ofType(typ string) []lib.Entry {
	e, _ := l.Entries(context.Background(), 0, 1000, "", typ)
	return e
}

// TestChainsyncOnTheRealChain runs chainsync's reconciler against the real in-process chain
// (wasmd 0.43 / cosmos-sdk 0.47 / wasmvm 1.4.1) with the real contracts, a fake log, and the real
// signing keys of each role, and reports gas and transaction counts.
func TestChainsyncOnTheRealChain(t *testing.T) {
	names := []string{"deployer", "operator", "agent", "admin", "tadmin", "aadmin", "pauser", "reserve", "funder", "sink"}
	c := New(t, Options{Accounts: names})
	acc := c.Accounts
	e := &env{t: t, c: c, dir: t.TempDir(), env: map[string]string{
		"ME_REST_URL": c.URL, "ME_CHAIN_ID": c.ChainID, "ME_EXPECT_CHAIN_ID": c.ChainID, "ME_BECH32_PREFIX": HubPrefix, "ME_FEE_DENOM": HubFeeDenom,
		"ME_DEPLOYER_KEY_HEX": hexKey(acc["deployer"]),
	}}

	// ---- deploy the three contracts with chainctl, as in the other end-to-end tests ----
	sums := checksums(t)
	art := func(n string) map[string]any {
		abs, _ := filepath.Abs(filepath.Join(workingArtifacts(t), n))
		return map[string]any{"wasm": abs, "sha256": sums[n]}
	}
	cfg := map[string]any{
		"contracts":   map[string]any{"anchor": art("glassbox_anchor.wasm"), "delegations": art("glassbox_delegations.wasm"), "treasury": art("glassbox_treasury.wasm")},
		"anchor":      map[string]any{"operators": []string{acc["operator"].Addr}, "log_pubkey": lib.DevSigner(lib.RoleLog).DID, "admin": acc["aadmin"].Addr, "delay_secs": 3600},
		"delegations": map[string]any{"admins": []string{acc["admin"].Addr}},
		"treasury": map[string]any{"denom": HubFeeDenom, "rules_pubkey": lib.DevSigner(lib.RoleRules).DID, "units_per_cent": centsUnit,
			"admin": acc["tadmin"].Addr, "pausers": []string{acc["pauser"].Addr}, "reserve": acc["reserve"].Addr,
			"delay_secs": 3600, "sweep_delay_secs": 7200, "global_cap_cents": 120000, "global_window_secs": 86400, "max_rate_change_bps": 500},
		"label_prefix": "glassbox-chainsync-sim",
		"admin":        acc["deployer"].Addr,
		"gas": map[string]any{"store_code": map[string]any{"gas_limit": syncStoreGas, "fee": feeFor(syncStoreGas)},
			"instantiate": map[string]any{"gas_limit": instGas, "fee": feeFor(instGas)}},
	}
	raw, _ := json.MarshalIndent(cfg, "", " ")
	cfgPath, depPath := filepath.Join(e.dir, "deploy.json"), filepath.Join(e.dir, "deployment.json")
	if err := os.WriteFile(cfgPath, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := e.ctl("deploy", "--config", cfgPath, "--out", depPath, "--expect-chain-id", HubChainID, "--yes"); err != nil {
		t.Fatalf("deploy: %v\n%s", err, out)
	}
	var dep chainctl.Deployment
	rawDep, _ := os.ReadFile(depPath)
	if err := json.Unmarshal(rawDep, &dep); err != nil || !dep.Complete {
		t.Fatalf("deployment.json: %v", err)
	}
	delAddr, treasury, anchorAddr := dep.Contracts["delegations"].Address, dep.Contracts["treasury"].Address, dep.Contracts["anchor"].Address
	e.env["ME_FEE_AMOUNT"], e.env["ME_GAS_LIMIT"] = feeFor(execGas), fmt.Sprint(execGas)
	e.env["ME_DELEGATIONS_CONTRACT"], e.env["ME_TREASURY_CONTRACT"], e.env["ME_ANCHOR_CONTRACT"] = delAddr, treasury, anchorAddr

	// ---- chainsync's configuration, loaded exactly as in production (only the keys are local) ----
	const (
		minBal  = 10_000_000
		topUp   = 20_000_000
		budget  = 50_000_000
		reserve = 1_000_000
	)
	senv := map[string]string{
		"GLASSBOX_DEV_KEYS": "1", "CHAINSYNC_DATA_DIR": t.TempDir(), "CHAINSYNC_MAX_PER_TX_USD": "1000", "CHAINSYNC_MAX_PER_PERIOD_USD": "10000",
		"ME_REST_URL": c.URL, "ME_CHAIN_ID": c.ChainID, "ME_EXPECT_CHAIN_ID": c.ChainID, "ME_BECH32_PREFIX": HubPrefix, "ME_FEE_DENOM": HubFeeDenom,
		"ME_FEE_AMOUNT": feeFor(execGas), "ME_GAS_LIMIT": fmt.Sprint(execGas),
		"ME_DELEGATIONS_CONTRACT": delAddr, "ME_TREASURY_CONTRACT": treasury, "ME_ANCHOR_CONTRACT": anchorAddr,
		"ME_ADMIN_KEY_HEX": hexKey(acc["admin"]), "ME_FUNDER_KEY_HEX": hexKey(acc["funder"]), "ME_GATEWAY_ADDRESS": acc["agent"].Addr,
		"FUND_ADDRESSES": acc["operator"].Addr, "FUND_MIN_UMEC": fmt.Sprint(minBal), "FUND_TOPUP_UMEC": fmt.Sprint(topUp),
		"FUND_DAILY_BUDGET_UMEC": fmt.Sprint(budget), "FUND_FUNDER_RESERVE_UMEC": fmt.Sprint(reserve), "CHAINSYNC_DRY_RUN": "0",
	}
	load := func() syncer.Config {
		t.Helper()
		cf, err := syncer.LoadConfig(context.Background(), func(k string) string { return senv[k] }, nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, cc := range []*chain.Config{&cf.AdminCfg, &cf.FunderCfg} {
			cc.PollInterval, cc.PollTimeout = 20*time.Millisecond, 20*time.Second
		}
		return cf
	}
	l := &memLog{}
	// start builds a Syncer over the shared log and chain, as a (re)start of the service would.
	start := func(cf syncer.Config) *syncer.Syncer {
		t.Helper()
		admin, funderC, err := cf.Clients()
		if err != nil {
			t.Fatal(err)
		}
		led, err := chain.OpenLedger(cf.DataDir)
		if err != nil {
			t.Fatal(err)
		}
		s, err := syncer.New(cf, l, admin, &chain.Funder{Client: funderC, Policy: cf.Funding, Ledger: led})
		if err != nil {
			t.Fatal(err)
		}
		s.Now = c.Now // the chain's clock decides what is expired
		return s
	}
	cf := load()
	s := start(cf)
	if cf.DryRun || cf.GatewayAddress != acc["agent"].Addr {
		t.Fatalf("config: dry=%v gateway=%s", cf.DryRun, cf.GatewayAddress)
	}

	charity := lib.DevSigner(lib.RoleCharity)
	stranger := lib.DevSigner(lib.RoleAPI)
	grant := func(id string, signer *lib.Signer, tools []string, perTx, perPer float64, expiry time.Time) {
		t.Helper()
		body := map[string]any{"delegation_id": id, "agent": "did:key:zagent", "token_hash": "sha256:" + hex.EncodeToString(bytes.Repeat([]byte(id[len(id)-1:]), 32)),
			"granted_by": "staff_1", "expiry": expiry.UTC().Truncate(time.Second).Format(time.RFC3339),
			"caps": map[string]any{"tools": tools, "per_tx_usd": perTx, "per_period_usd": perPer, "period_secs": 86400}}
		l.put(t, lib.NewRecord("delegation.grant", charity.DID, id, body), signer)
	}
	pay := []string{"treasury.pay"}
	type onChain struct {
		Agent   string `json:"agent"`
		Revoked bool   `json:"revoked"`
		Expires string `json:"expires"`
		Caps    struct {
			PerTx     uint64 `json:"per_tx_cents"`
			PerPeriod uint64 `json:"per_period_cents"`
			PeriodSec uint64 `json:"period_secs"`
		} `json:"caps"`
	}
	reader := clientFor(t, c, "deployer", execGas)
	get := func(id string) *onChain {
		t.Helper()
		q, _ := json.Marshal(map[string]any{"get": map[string]string{"id": id}})
		raw, err := reader.SmartQuery(ctx(t), delAddr, q)
		if err != nil {
			if strings.Contains(err.Error(), "not found") {
				return nil
			}
			t.Fatal(err)
		}
		var d onChain
		if err := json.Unmarshal(raw, &d); err != nil {
			t.Fatal(err)
		}
		return &d
	}
	run := func(s *syncer.Syncer) syncer.Status {
		t.Helper()
		if err := s.Run(ctx(t)); err != nil {
			t.Fatalf("run: %v", err)
		}
		return s.Snapshot()
	}
	var totalTxs int
	var totalGas uint64
	gasRow := func(what string, st syncer.Status) {
		totalTxs += st.Counts.TxsSent
		totalGas += st.Counts.GasUsed
		t.Logf("%-52s txs=%d gas=%d", what, st.Counts.TxsSent, st.Counts.GasUsed)
	}

	exp := func() time.Time { return c.Now().Add(48 * time.Hour) }

	t.Run("a charity-signed money grant is registered on the real chain", func(t *testing.T) {
		grant("dlg_a1", charity, pay, 250, 1000.5, exp())
		h0 := c.Height()
		st := run(s)
		gasRow("register dlg_a1", st)
		if st.Counts.Registered != 1 || st.Counts.TxsSent != 1 || c.Height() <= h0 {
			t.Fatalf("%+v", st.Counts)
		}
		d := get("dlg_a1")
		if d == nil || d.Agent != acc["agent"].Addr || d.Caps.PerTx != 25000 || d.Caps.PerPeriod != 100050 || d.Caps.PeriodSec != 86400 || d.Revoked {
			t.Fatalf("on chain: %+v", d)
		}
		if want := fmt.Sprint(exp().UTC().Truncate(time.Second).UnixNano()); len(d.Expires) != len(want) {
			t.Fatalf("expires %s", d.Expires)
		}
		for _, a := range st.Alerts {
			t.Errorf("alert: %+v", a)
		}
	})

	t.Run("running again, and restarting, sends nothing", func(t *testing.T) {
		h0 := c.Height()
		for i := 0; i < 2; i++ {
			st := run(s)
			if st.Counts.TxsSent != 0 || st.Counts.AlreadyRegistered != 1 {
				t.Fatalf("run %d: %+v", i, st.Counts)
			}
			s = start(load())
		}
		if c.Height() != h0 {
			t.Fatalf("a block was produced: %d -> %d", h0, c.Height())
		}
	})

	t.Run("a grant signed by someone other than the charity is ignored, an expired one is skipped", func(t *testing.T) {
		grant("dlg_forged", stranger, pay, 250, 1000, exp())
		grant("dlg_expired", charity, pay, 250, 1000, c.Now().Add(-time.Hour))
		grant("dlg_readonly", charity, []string{"cases.read"}, 0, 0, exp())
		h0 := c.Height()
		st := run(s)
		if get("dlg_forged") != nil || get("dlg_expired") != nil || get("dlg_readonly") != nil || c.Height() != h0 {
			t.Fatal("one of them reached the chain")
		}
		if st.Counts.IgnoredForeign != 1 || st.Counts.ExpiredSkipped != 1 || st.Counts.NonMoney != 1 {
			t.Fatalf("%+v", st.Counts)
		}
	})

	t.Run("a revoke record revokes it on chain, once", func(t *testing.T) {
		l.put(t, lib.NewRecord("delegation.revoke", charity.DID, "dlg_a1", map[string]any{"delegation_id": "dlg_a1", "revoked_by": "staff_1"}), charity)
		l.put(t, lib.NewRecord("delegation.revoke", charity.DID, "dlg_forged", map[string]any{"delegation_id": "dlg_forged"}), stranger)
		st := run(s)
		gasRow("revoke dlg_a1", st)
		if d := get("dlg_a1"); d == nil || !d.Revoked || st.Counts.RevokedOnChain != 1 || st.Counts.TxsSent != 1 {
			t.Fatalf("%+v %+v", d, st.Counts)
		}
		h0 := c.Height()
		if st := run(s); st.Counts.TxsSent != 0 || c.Height() != h0 {
			t.Fatalf("revoked twice: %+v", st.Counts)
		}
	})

	t.Run("an on-chain record that differs from the log is reported, not overwritten", func(t *testing.T) {
		// register dlg_d1 by hand with other caps (as an admin could), then publish a grant that disagrees
		out, err := func() (string, error) {
			e.env["ME_ADMIN_KEY_HEX"] = hexKey(acc["admin"])
			defer delete(e.env, "ME_ADMIN_KEY_HEX")
			return e.ctl("register-delegation", "--id", "dlg_d1", "--agent-address", acc["agent"].Addr, "--token-hash", "sha256:"+strings.Repeat("dd", 32),
				"--per-tx-cents", "1", "--per-period-cents", "2", "--period-secs", "86400", "--expires", exp().UTC().Format(time.RFC3339))
		}()
		if err != nil {
			t.Fatalf("%v %s", err, out)
		}
		grant("dlg_d1", charity, pay, 250, 1000, exp())
		h0 := c.Height()
		st := run(s)
		if c.Height() != h0 || len(st.Alerts) != 1 || st.Alerts[0].Kind != "diverged" || st.Alerts[0].ID != "dlg_d1" {
			t.Fatalf("%+v %+v", st.Counts, st.Alerts)
		}
		if d := get("dlg_d1"); d.Caps.PerTx != 1 {
			t.Fatal("overwritten")
		}
	})

	// ---- funding ----
	bal := func(addr string) *big.Int { v, _ := new(big.Int).SetString(c.Balance(addr, HubFeeDenom), 10); return v }
	// drain the gateway's and the operator's accounts to well below the minimum (their own sends, which also exercise MsgSend on the real chain)
	drain := func(who string) {
		t.Helper()
		cl := clientFor(t, c, who, execGas)
		have := bal(acc[who].Addr)
		keep := big.NewInt(2_000_000)
		send := new(big.Int).Sub(have, keep)
		fee, _ := new(big.Int).SetString(feeFor(execGas), 10)
		send.Sub(send, fee)
		if _, err := cl.Send(ctx(t), acc["sink"].Addr, []chain.Coin{{Denom: HubFeeDenom, Amount: send.String()}}); err != nil {
			t.Fatal(err)
		}
		if got := bal(acc[who].Addr); got.Cmp(keep) != 0 {
			t.Fatalf("%s holds %s", who, got)
		}
	}
	drain("agent")
	drain("operator")
	funderBefore, reserveBefore := bal(acc["funder"].Addr), bal(acc["reserve"].Addr)

	t.Run("a low gateway account is topped up, within the budget, and the budget is enforced", func(t *testing.T) {
		st := run(s)
		gasRow("fund gateway and operator (2 sends)", st)
		if st.Counts.Funded != 2 || bal(acc["agent"].Addr).Cmp(big.NewInt(2_000_000+topUp)) != 0 || bal(acc["operator"].Addr).Cmp(big.NewInt(2_000_000+topUp)) != 0 {
			t.Fatalf("%+v agent=%s operator=%s", st.Counts, bal(acc["agent"].Addr), bal(acc["operator"].Addr))
		}
		fee, _ := new(big.Int).SetString(feeFor(execGas), 10)
		spent := new(big.Int).Sub(funderBefore, bal(acc["funder"].Addr))
		if want := new(big.Int).Add(big.NewInt(2*topUp), new(big.Int).Mul(fee, big.NewInt(2))); spent.Cmp(want) != 0 {
			t.Fatalf("funder spent %s, want %s", spent, want)
		}
		if st.Funder.Used24h != fmt.Sprint(2*topUp) {
			t.Fatalf("%+v", st.Funder)
		}
		// nothing more while both are above the minimum
		h0 := c.Height()
		if st := run(s); st.Counts.TxsSent != 0 || c.Height() != h0 {
			t.Fatalf("%+v", st.Counts)
		}
		// both run low again: 40M used, 10M left, a 20M top-up is refused for both
		drain("agent")
		drain("operator")
		h1 := c.Height()
		st = run(s)
		refusals := 0
		for _, a := range st.Alerts {
			if a.Kind == "funding_budget" {
				refusals++
			}
		}
		if st.Counts.Funded != 0 || st.Counts.FundingRefused != 2 || c.Height() != h1 || refusals != 2 {
			t.Fatalf("beyond the budget: %+v %+v", st.Counts, st.Alerts)
		}
		// a restart does not reset it
		s = start(load())
		if st := run(s); st.Counts.Funded != 0 || st.Funder.Used24h != fmt.Sprint(2*topUp) {
			t.Fatalf("restart reset the budget: %+v %+v", st.Counts, st.Funder)
		}
		// the allowlist is the only target: the reserve account (not on it) received nothing
		if got := bal(acc["reserve"].Addr); got.Cmp(reserveBefore) != 0 {
			t.Fatalf("a non-allowlisted account's balance moved: %s -> %s", reserveBefore, got)
		}
	})

	// ---- admin events ----
	t.Run("an admin action on the treasury is mirrored into the log exactly once", func(t *testing.T) {
		e.env["ME_ADMIN_KEY_HEX"] = hexKey(acc["pauser"])
		out, err := e.ctl("treasury", "pause")
		delete(e.env, "ME_ADMIN_KEY_HEX")
		if err != nil {
			t.Fatalf("pause: %v", err)
		}
		pauseTx := strings.TrimSpace(out)
		before := len(l.ofType("treasury.admin"))
		st := run(s)
		recs := l.ofType("treasury.admin")
		if st.Counts.Mirrored != 1 || len(recs)-before != 1 {
			t.Fatalf("%+v, %d records", st.Counts, len(recs))
		}
		rec := recs[len(recs)-1].Record
		if rec.Signer != cf.RecordSigner.DID || rec.VerifySignature() != nil {
			t.Fatal("bad signature or signer")
		}
		if rec.Body["contract"] != "treasury" || rec.Body["contract_address"] != treasury || rec.Body["action"] != "pause" || !strings.EqualFold(rec.Body["tx_hash"].(string), pauseTx) {
			t.Fatalf("record body: %+v", rec.Body)
		}
		var by string
		for _, a := range rec.Body["attributes"].([]any) {
			if m := a.(map[string]any); m["key"] == "by" {
				by = m["value"].(string)
			}
		}
		if by != acc["pauser"].Addr {
			t.Fatalf("by %q", by)
		}
		tx := getTx(t, c, pauseTx)
		wantIdx := -1
		for i, ev := range tx.Events {
			if ev.Type == "wasm-glassbox_admin" {
				wantIdx = i
			}
		}
		if int(rec.Body["event_index"].(float64)) != wantIdx || rec.Subject != syncer.SubjectFor(pauseTx, wantIdx) {
			t.Fatalf("event index %v, want %d (subject %s)", rec.Body["event_index"], wantIdx, rec.Subject)
		}
		t.Logf("mirrored record: %s %s by %s, tx %s block %v, %d bytes signed", rec.Body["contract"], rec.Body["action"], by, pauseTx, rec.Body["height"], func() int { n, _ := rec.SigningSize(); return n }())
		// a second run, a restart and a second instance with its own data directory add nothing
		run(s)
		s = start(load())
		run(s)
		senv2 := map[string]string{}
		for k, v := range senv {
			senv2[k] = v
		}
		senv2["CHAINSYNC_DATA_DIR"] = t.TempDir()
		cf2, err := syncer.LoadConfig(context.Background(), func(k string) string { return senv2[k] }, nil)
		if err != nil {
			t.Fatal(err)
		}
		cf2.AdminCfg.PollInterval, cf2.FunderCfg.PollInterval = 20*time.Millisecond, 20*time.Millisecond
		if st := run(start(cf2)); st.Counts.Mirrored != 0 {
			t.Fatalf("a second instance duplicated: %+v", st.Counts)
		}
		if n := len(l.ofType("treasury.admin")); n != before+1 {
			t.Fatalf("%d admin records", n)
		}
		// the delegations contract's own register and revoke are not admin events: only the pause was mirrored
		if before != 0 {
			t.Fatalf("unexpected admin records before the pause: %d", before)
		}
	})

	t.Run("a dry run on the real chain sends nothing", func(t *testing.T) {
		senv3 := map[string]string{}
		for k, v := range senv {
			senv3[k] = v
		}
		delete(senv3, "CHAINSYNC_DRY_RUN")
		senv3["CHAINSYNC_DATA_DIR"] = t.TempDir()
		cf3, err := syncer.LoadConfig(context.Background(), func(k string) string { return senv3[k] }, nil)
		if err != nil || !cf3.DryRun {
			t.Fatalf("default is not a dry run: %v %v", cf3.DryRun, err)
		}
		cf3.AdminCfg.PollInterval, cf3.FunderCfg.PollInterval = 20*time.Millisecond, 20*time.Millisecond
		grant("dlg_dry", charity, pay, 100, 200, exp())
		drain("agent")
		h0 := c.Height()
		st := run(start(cf3))
		if c.Height() != h0 || st.Counts.WouldRegister != 1 || st.Counts.WouldFund < 1 || get("dlg_dry") != nil {
			t.Fatalf("dry run: height %d->%d %+v", h0, c.Height(), st.Counts)
		}
		t.Logf("dry run pending: %v", st.Pending)
	})

	t.Logf("TOTAL chainsync: %d transactions, %d gas", totalTxs, totalGas)
}

// syncStoreGas is this test's own store-code gas limit: the compiled treasury has grown past
// what the shared storeGas (6M) pays for on the real VM ("out of gas in location: Compiling wasm
// bytecode"), so it does not depend on that constant.
const syncStoreGas = uint64(12_000_000)
