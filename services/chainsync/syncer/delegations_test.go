package syncer_test

import (
	"math"
	"strings"
	"testing"
	"time"

	"glassbox/services/chainsync/syncer"
)

func TestUSDToCents(t *testing.T) {
	ok := map[float64]uint64{0.01: 1, 0.05: 5, 0.1: 10, 1: 100, 180: 18000, 180.5: 18050, 1234.56: 123456, 0.29: 29, 4.35: 435, 1e6: 100000000, 19.99: 1999}
	for f, want := range ok {
		if got, err := syncer.USDToCents(f); err != nil || got != want {
			t.Errorf("%v: got %d, %v; want %d", f, got, err, want)
		}
	}
	p1, p2 := 0.1, 0.2
	bad := []float64{p1 + p2, 12.345, 0.001, 1e-7, -1, -0.01, math.NaN(), math.Inf(1), math.Inf(-1), 1e21, 1e19, 0.30000000000000004, 100.005}
	for _, f := range bad {
		if got, err := syncer.USDToCents(f); err == nil {
			t.Errorf("%v accepted as %d cents", f, got)
		}
	}
}

func TestParseUSDCents(t *testing.T) {
	for in, want := range map[string]uint64{"0": 0, "500": 50000, "1250.50": 125050, "0.5": 50, ".5": 50, "7.": 700} {
		if got, err := syncer.ParseUSDCents(in); err != nil || got != want {
			t.Errorf("%q: %d %v", in, got, err)
		}
	}
	for _, in := range []string{"", "-1", "+1", "1e3", "1.234", "abc", "1,5", " 5", ".", "18446744073709551615", "99999999999999999999"} {
		if _, err := syncer.ParseUSDCents(in); err == nil {
			t.Errorf("%q accepted", in)
		}
	}
}

func TestRegistersAMoneyGrantExactlyOnce(t *testing.T) {
	r := newRig(t, rigOpts{})
	exp := time.Now().Add(48 * time.Hour).UTC().Truncate(time.Second)
	r.grant(grantOpts{id: "dlg_1", perTx: 250, perPer: 1000.5, period: 86400, expiry: exp})
	st := r.mustRun()
	if st.Counts.Registered != 1 || st.Counts.TxsSent != 1 || r.registers != 1 {
		t.Fatalf("counts: %+v registers=%d", st.Counts, r.registers)
	}
	d := r.onChain("dlg_1")
	if d == nil || d.Agent != r.gateway || d.Caps.PerTx != 25000 || d.Caps.PerPeriod != 100050 || d.Caps.PeriodSec != 86400 || d.Expires != expiresNanos(exp) || d.Revoked {
		t.Fatalf("on chain: %+v", d)
	}
	tx := r.txs("execute")[0]
	if tx.Sender != r.admin.Address() || tx.Contract != r.delAddr {
		t.Fatalf("tx: %+v", tx)
	}
	r.noProblems()

	// idempotent: a second run, and a restart, send nothing
	for i := 0; i < 2; i++ {
		st = r.mustRun()
		if st.Counts.TxsSent != 0 || st.Counts.AlreadyRegistered != 1 || len(r.txs("execute")) != 1 {
			t.Fatalf("run %d: %+v txs=%d", i, st.Counts, len(r.txs("execute")))
		}
		r.build()
	}
	if len(st.Alerts) != 0 {
		t.Fatalf("alerts: %+v", st.Alerts)
	}
}

func TestOnlyMoneyGrantsAreRegistered(t *testing.T) {
	r := newRig(t, rigOpts{})
	r.grant(grantOpts{id: "dlg_read", tools: []string{"cases.read"}})
	r.grant(grantOpts{id: "dlg_pay_no_cap", tools: []string{"treasury.pay"}, perTx: 0.0000001}) // per_tx_usd > 0 but not representable
	r.grant(grantOpts{id: "dlg_money", tools: []string{"cases.read", "treasury.pay"}})
	st := r.mustRun()
	if r.onChain("dlg_read") != nil || r.onChain("dlg_money") == nil {
		t.Fatal("wrong delegations registered")
	}
	if st.Counts.NonMoney != 1 || st.Counts.Registered != 1 || st.Counts.Refused != 1 || !hasAlert(st, "refused", "dlg_pay_no_cap") {
		t.Fatalf("%+v %+v", st.Counts, st.Alerts)
	}
}

func TestRecordsFromOtherSignersAreIgnoredAndCounted(t *testing.T) {
	r := newRig(t, rigOpts{})
	r.grant(grantOpts{id: "dlg_forged", signer: r.other}) // signed by the API key, not the charity
	r.grant(grantOpts{id: "dlg_real"})
	r.revoke("dlg_real_never", r.other)
	st := r.mustRun()
	if r.onChain("dlg_forged") != nil || r.onChain("dlg_real") == nil {
		t.Fatal("a grant by another signer was acted on")
	}
	if st.Counts.IgnoredForeign != 2 || st.Counts.GrantsSeen != 1 || st.Counts.RevokesSeen != 0 {
		t.Fatalf("%+v", st.Counts)
	}
	// a forged revoke of a registered delegation does nothing
	r.revoke("dlg_real", r.other)
	st = r.mustRun()
	if r.onChain("dlg_real").Revoked || st.Counts.IgnoredForeign != 3 || len(r.txs("execute")) != 1 {
		t.Fatalf("forged revoke acted on: %+v", st.Counts)
	}
}

func TestRecordWithABrokenSignatureIsIgnored(t *testing.T) {
	r := newRig(t, rigOpts{})
	r.grant(grantOpts{id: "dlg_a"})
	// tamper with the stored record after it was signed
	r.log.mu.Lock()
	r.log.entries[0].Record.Body["caps"].(map[string]any)["per_tx_usd"] = 99999.0
	r.log.mu.Unlock()
	st := r.mustRun()
	if r.onChain("dlg_a") != nil || st.Counts.IgnoredInvalid != 1 {
		t.Fatalf("%+v", st.Counts)
	}
}

func TestCeilingsAndCentsAreEnforced(t *testing.T) {
	r := newRig(t, rigOpts{}) // ceilings: 1000 USD per tx, 10000 per period
	p1, p2 := 0.1, 0.2
	r.grant(grantOpts{id: "dlg_tx_high", perTx: 1000.01, perPer: 2000})
	r.grant(grantOpts{id: "dlg_per_high", perTx: 100, perPer: 10000.01})
	r.grant(grantOpts{id: "dlg_at_ceiling", perTx: 1000, perPer: 10000})
	r.grant(grantOpts{id: "dlg_fraction", perTx: 12.345, perPer: 100})
	r.grant(grantOpts{id: "dlg_float_noise", perTx: p1 + p2, perPer: 100})
	r.grant(grantOpts{id: "dlg_tx_above_period", perTx: 500, perPer: 100})
	r.grant(grantOpts{id: "dlg_bad_hash", hash: "sha256:xyz"})
	r.grant(grantOpts{id: "dlg_ok_cents", perTx: 0.29, perPer: 4.35})
	st := r.mustRun()
	for _, id := range []string{"dlg_tx_high", "dlg_per_high", "dlg_fraction", "dlg_float_noise", "dlg_tx_above_period", "dlg_bad_hash"} {
		if r.onChain(id) != nil || !hasAlert(st, "refused", id) {
			t.Errorf("%s: onchain=%v alerts=%+v", id, r.onChain(id), st.Alerts)
		}
	}
	if d := r.onChain("dlg_at_ceiling"); d == nil || d.Caps.PerTx != 100000 || d.Caps.PerPeriod != 1000000 {
		t.Errorf("ceiling is inclusive: %+v", d)
	}
	if d := r.onChain("dlg_ok_cents"); d == nil || d.Caps.PerTx != 29 || d.Caps.PerPeriod != 435 {
		t.Errorf("0.29 and 4.35 are exact cents: %+v", d)
	}
	// each refusal says why, naming the variable for a ceiling
	for _, a := range st.Alerts {
		if a.ID == "dlg_tx_high" && !strings.Contains(a.Message, "CHAINSYNC_MAX_PER_TX_USD") {
			t.Errorf("message: %s", a.Message)
		}
	}
	// the refusals persist as alerts run after run, with nothing sent
	n := len(r.txs("execute"))
	st = r.mustRun()
	if len(r.txs("execute")) != n || !hasAlert(st, "refused", "dlg_fraction") {
		t.Fatal("refusal did not persist")
	}
}

func TestExpiredGrantIsSkipped(t *testing.T) {
	r := newRig(t, rigOpts{})
	r.grant(grantOpts{id: "dlg_old", expiry: time.Now().Add(-time.Minute)})
	st := r.mustRun()
	if r.onChain("dlg_old") != nil || st.Counts.ExpiredSkipped != 1 || len(r.node.Submitted()) != 0 && len(r.txs("execute")) != 0 {
		t.Fatalf("%+v", st.Counts)
	}
	// time passes: a grant that was valid becomes expired between runs and is not registered
	r2 := newRig(t, rigOpts{})
	r2.grant(grantOpts{id: "dlg_soon", expiry: time.Now().Add(2 * time.Hour)})
	r2.s.Now = func() time.Time { return time.Now().Add(3 * time.Hour) }
	if st := r2.mustRun(); st.Counts.ExpiredSkipped != 1 || r2.onChain("dlg_soon") != nil {
		t.Fatalf("%+v", st.Counts)
	}
}

func TestRevokeIsSentOnceAndANeverRegisteredOneIsNot(t *testing.T) {
	r := newRig(t, rigOpts{})
	r.grant(grantOpts{id: "dlg_1"})
	r.mustRun()
	r.revoke("dlg_1", nil)
	st := r.mustRun()
	if !r.onChain("dlg_1").Revoked || st.Counts.RevokedOnChain != 1 || r.revokes != 1 {
		t.Fatalf("%+v", st.Counts)
	}
	for i := 0; i < 2; i++ {
		st = r.mustRun()
		r.build()
		if st.Counts.TxsSent != 0 || r.revokes != 1 {
			t.Fatalf("run %d: %+v revokes=%d", i, st.Counts, r.revokes)
		}
	}
	// a delegation revoked before it was ever registered: nothing on chain, nothing sent
	r.grant(grantOpts{id: "dlg_2"})
	r.revoke("dlg_2", nil)
	n := len(r.txs("execute"))
	r.mustRun()
	if r.onChain("dlg_2") != nil || len(r.txs("execute")) != n {
		t.Fatal("registered or revoked something that was revoked in the log before it existed on chain")
	}
	// a revoked delegation with no grant (a non-money one) is not on chain: no transaction
	r.revoke("dlg_unknown", nil)
	r.mustRun()
	if len(r.txs("execute")) != n {
		t.Fatal("sent a revoke for an unknown delegation")
	}
}

func TestDifferingOnChainRecordRaisesAnAlertAndIsNeverOverwritten(t *testing.T) {
	r := newRig(t, rigOpts{})
	exp := time.Now().Add(48 * time.Hour).UTC().Truncate(time.Second)
	r.grant(grantOpts{id: "dlg_x", perTx: 250, perPer: 1000, period: 86400, expiry: exp})
	d := &onChainDel{Agent: r.gateway, TokenHash: "sha256:" + strings.Repeat("11", 32), Expires: expiresNanos(exp)}
	d.Caps.PerTx, d.Caps.PerPeriod, d.Caps.PeriodSec = 25000, 99999999, 86400 // a much larger period cap than the log says
	r.setOnChain("dlg_x", d)
	st := r.mustRun()
	if !hasAlert(st, "diverged", "dlg_x") || st.Counts.Diverged != 1 || len(r.txs("execute")) != 0 {
		t.Fatalf("%+v %+v", st.Counts, st.Alerts)
	}
	if got := r.onChain("dlg_x"); got.Caps.PerPeriod != 99999999 {
		t.Fatal("the on-chain record was overwritten")
	}
	for _, a := range st.Alerts {
		if !strings.Contains(a.Message, "caps") || !strings.Contains(a.Message, "token_hash") {
			t.Errorf("the alert does not name the fields: %s", a.Message)
		}
	}
	if m := r.s.Metrics(); !strings.Contains(m, `chainsync_alerts_by_kind{kind="diverged"} 1`) || !strings.Contains(m, "chainsync_alerts 1") {
		t.Fatalf("metrics:\n%s", m)
	}
	// the alert clears once the chain and the log agree again
	d.TokenHash = "sha256:" + hexOf("dlg_x")
	d.Caps.PerPeriod = 100000
	r.setOnChain("dlg_x", d)
	if st := r.mustRun(); len(st.Alerts) != 0 {
		t.Fatalf("alert did not clear: %+v", st.Alerts)
	}
	// an agent that is not the gateway's account is a difference too
	d.Agent = r.extra
	r.setOnChain("dlg_x", d)
	if st := r.mustRun(); !hasAlert(st, "diverged", "dlg_x") {
		t.Fatal("agent mismatch not reported")
	}
}

func TestRevokedOnChainButNotInLogIsAnAlert(t *testing.T) {
	r := newRig(t, rigOpts{})
	r.grant(grantOpts{id: "dlg_y"})
	r.mustRun()
	d := r.onChain("dlg_y")
	d.Revoked = true
	r.setOnChain("dlg_y", d)
	if st := r.mustRun(); !hasAlert(st, "diverged", "dlg_y") || len(r.txs("execute")) != 1 {
		t.Fatalf("%+v", st.Alerts)
	}
}

func TestLostConfirmationDoesNotRegisterTwice(t *testing.T) {
	r := newRig(t, rigOpts{})
	r.grant(grantOpts{id: "dlg_lost"})
	// the transaction is accepted and lands, but the node never reports it included in time
	r.node.SetNeverInclude(true)
	err := r.run()
	r.node.SetNeverInclude(false)
	// the chain holds it; the re-check after the error found it, so this is not a failure
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if r.onChain("dlg_lost") == nil || r.registers != 1 {
		t.Fatalf("registers=%d", r.registers)
	}
	st := r.mustRun()
	if r.registers != 1 || st.Counts.TxsSent != 0 || len(st.Alerts) != 0 {
		t.Fatalf("registered again: registers=%d %+v", r.registers, st.Counts)
	}
}

func TestRegisterThatRacedAnotherAdminIsAdoptedWhenIdentical(t *testing.T) {
	r := newRig(t, rigOpts{})
	exp := time.Now().Add(48 * time.Hour).UTC().Truncate(time.Second)
	r.grant(grantOpts{id: "dlg_race", perTx: 250, perPer: 1000, period: 86400, expiry: exp})
	// the first look says "not found", then another process registers exactly this delegation, so ours fails as a duplicate
	d := &onChainDel{Agent: r.gateway, TokenHash: "sha256:" + hexOf("dlg_race"), Expires: expiresNanos(exp)}
	d.Caps.PerTx, d.Caps.PerPeriod, d.Caps.PeriodSec = 25000, 100000, 86400
	r.setOnChain("dlg_race", d)
	r.getMissOnce["dlg_race"] = true
	r.node.DeliverCode, r.node.DeliverLog = 5, "delegation dlg_race already exists" // included but failed
	err := r.run()
	r.node.DeliverCode = 0
	if err != nil {
		t.Fatalf("a duplicate that matches must be treated as success: %v", err)
	}
	if st := r.s.Snapshot(); len(st.Alerts) != 0 || st.Counts.Diverged != 0 {
		t.Fatalf("%+v %+v", st.Counts, st.Alerts)
	}
	// and when the racing record DIFFERS, it is an alert, not a success
	r2 := newRig(t, rigOpts{})
	r2.grant(grantOpts{id: "dlg_race2", perTx: 250, perPer: 1000, period: 86400, expiry: exp})
	d2 := *d
	d2.Caps.PerTx = 1
	r2.setOnChain("dlg_race2", &d2)
	r2.getMissOnce["dlg_race2"] = true
	r2.node.DeliverCode, r2.node.DeliverLog = 5, "delegation dlg_race2 already exists"
	_ = r2.run()
	r2.node.DeliverCode = 0
	if st := r2.s.Snapshot(); !hasAlert(st, "diverged", "dlg_race2") {
		t.Fatalf("%+v", st.Alerts)
	}
}

func TestFailedRegisterIsRetriedNextRun(t *testing.T) {
	r := newRig(t, rigOpts{})
	r.grant(grantOpts{id: "dlg_retry"})
	r.node.BroadcastCode, r.node.BroadcastLog = 19, "mempool is full"
	if err := r.run(); err == nil || !strings.Contains(err.Error(), "dlg_retry") {
		t.Fatalf("expected an error naming the delegation: %v", err)
	}
	if st := r.s.Snapshot(); st.ConsecutiveFailures != 1 || st.LastError == "" {
		t.Fatalf("%+v", st)
	}
	r.node.BroadcastCode = 0
	st := r.mustRun()
	if r.onChain("dlg_retry") == nil || st.ConsecutiveFailures != 0 || st.LastError != "" {
		t.Fatalf("%+v", st)
	}
}

func hexOf(id string) string {
	b := append([]byte(id), make([]byte, 32-len(id))...)
	const h = "0123456789abcdef"
	out := make([]byte, 0, 64)
	for _, c := range b {
		out = append(out, h[c>>4], h[c&15])
	}
	return string(out)
}
