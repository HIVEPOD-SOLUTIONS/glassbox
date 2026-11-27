package syncer_test

import (
	"context"
	"errors"
	"math/big"
	"testing"
	"time"

	"glassbox/lib/chain"
	"glassbox/services/chainsync/syncer"
)

func (r *rig) sends() []string {
	var out []string
	for _, tx := range r.txs("send") {
		out = append(out, tx.To+":"+tx.Amount[0].Amount)
	}
	return out
}

func TestFundingTopsUpOnlyBelowTheMinimum(t *testing.T) {
	r := newRig(t, rigOpts{})
	r.node.SetBalance(r.gateway, denom, "999999") // just under FUND_MIN
	r.node.SetBalance(r.extra, denom, "1000000")  // exactly at it
	st := r.mustRun()
	if got := r.sends(); len(got) != 1 || got[0] != r.gateway+":5000000" {
		t.Fatalf("sends: %v", got)
	}
	if st.Counts.Funded != 1 || st.Funder.Used24h != "5000000" || st.Funder.DailyBudget != "12000000" {
		t.Fatalf("%+v %+v", st.Counts, st.Funder)
	}
	if tx := r.txs("send")[0]; tx.Sender != r.funderC.Address() {
		t.Fatalf("sent by %s, not the funder", tx.Sender)
	}
	r.noProblems()
	// the gateway now holds 5_999_999: nothing more
	r.mustRun()
	if len(r.sends()) != 1 {
		t.Fatalf("sent again: %v", r.sends())
	}
}

func TestFundingBudgetBoundsEverythingAndSurvivesARestart(t *testing.T) {
	r := newRig(t, rigOpts{})
	r.node.SetBalance(r.gateway, denom, "0")
	r.node.SetBalance(r.extra, denom, "0")
	st := r.mustRun() // 5M + 5M = 10M of 12M
	if len(r.sends()) != 2 || st.Funder.Used24h != "10000000" {
		t.Fatalf("%v %+v", r.sends(), st.Funder)
	}
	// both fall low again; the budget has room for 2M only
	r.node.SetBalance(r.gateway, denom, "0")
	r.node.SetBalance(r.extra, denom, "0")
	st = r.mustRun()
	if len(r.sends()) != 2 || st.Counts.FundingRefused != 2 || !hasAlert(st, "funding_budget", r.gateway) || !hasAlert(st, "funding_budget", r.extra) {
		t.Fatalf("sends=%v %+v %+v", r.sends(), st.Counts, st.Alerts)
	}
	// a restart cannot reset it: the ledger is on disk
	r.build()
	st = r.mustRun()
	if len(r.sends()) != 2 || st.Funder.Used24h != "10000000" {
		t.Fatalf("restart reset the budget: %v %+v", r.sends(), st.Funder)
	}
	// 24 hours later the window has rolled
	r.s.Now = func() time.Time { return time.Now().Add(25 * time.Hour) }
	r.funder.Now = r.s.Now
	st = r.mustRun()
	if len(r.sends()) != 4 {
		t.Fatalf("budget did not roll: %v", r.sends())
	}
}

func TestFunderNeverGoesBelowItsReserve(t *testing.T) {
	r := newRig(t, rigOpts{})
	r.node.SetBalance(r.gateway, denom, "0")
	r.node.SetBalance(r.extra, denom, "1000000000")
	// needs 5_000_000 + fee 2_500 + reserve 1_000_000 = 6_002_500
	r.node.SetBalance(r.funderC.Address(), denom, "6002499")
	st := r.mustRun()
	if len(r.sends()) != 0 || !hasAlert(st, "funder_reserve", r.gateway) {
		t.Fatalf("%v %+v", r.sends(), st.Alerts)
	}
	r.node.SetBalance(r.funderC.Address(), denom, "6002500")
	st = r.mustRun()
	if len(r.sends()) != 1 || len(st.Alerts) != 0 {
		t.Fatalf("%v %+v", r.sends(), st.Alerts)
	}
	if got, _ := r.funderC.Balance(context.Background(), r.funderC.Address(), denom); got.Cmp(big.NewInt(1_000_000)) < 0 {
		t.Fatalf("funder is below the reserve: %s", got)
	}
}

func TestFundingTargetsAreOnlyTheAllowlist(t *testing.T) {
	r := newRig(t, rigOpts{})
	// the log tries to point the funding somewhere: an address in a grant, and a record that names one
	r.grant(grantOpts{id: "dlg_a"})
	stranger := addrOf(t, keyFor(99))
	r.node.SetBalance(stranger, denom, "0")
	r.node.SetBalance(r.gateway, denom, "0")
	r.node.SetBalance(r.extra, denom, "0")
	r.mustRun()
	for _, tx := range r.txs("send") {
		if tx.To != r.gateway && tx.To != r.extra {
			t.Fatalf("sent to %s, which is not on the allowlist", tx.To)
		}
	}
	if _, err := r.funder.Fund(context.Background(), stranger, big.NewInt(1)); !errors.Is(err, chain.ErrNotAllowlisted) {
		t.Fatalf("%v", err)
	}
	if got := r.node.Balances[stranger+"/"+denom]; got != "0" {
		t.Fatalf("stranger holds %s", got)
	}
}

func TestDryRunSendsNothing(t *testing.T) {
	r := newRig(t, rigOpts{dryRun: true})
	exp := time.Now().Add(48 * time.Hour)
	r.grant(grantOpts{id: "dlg_1", expiry: exp})
	r.grant(grantOpts{id: "dlg_2", expiry: exp})
	r.revoke("dlg_2", nil)
	r.setOnChain("dlg_3", &onChainDel{Agent: r.gateway})
	r.grant(grantOpts{id: "dlg_3", expiry: exp})
	r.revoke("dlg_3", nil)
	r.node.SetBalance(r.gateway, denom, "0")
	r.node.SetBalance(r.extra, denom, "0")
	r.node.SetBalance(r.admin.Address(), denom, "0")
	// an admin event exists on chain
	if _, err := r.admin.Execute(context.Background(), r.treasury, []byte(`{"pause":{}}`), nil); err != nil {
		t.Fatal(err)
	}
	before := len(r.node.Submitted())
	var appended int
	st := r.mustRun()
	appended = len(r.log.ofType("treasury.admin"))
	if len(r.node.Submitted()) != before || appended != 0 || len(r.sends()) != 0 {
		t.Fatal("a dry run sent something")
	}
	if !st.DryRun || st.Counts.WouldRegister != 1 || st.Counts.WouldRevoke != 1 || st.Counts.WouldFund != 2 || st.Counts.WouldMirror != 1 {
		t.Fatalf("%+v", st.Counts)
	}
	if len(st.Pending) != 5 {
		t.Fatalf("pending: %v", st.Pending)
	}
	if st.Funder.Used24h != "0" {
		t.Fatalf("a dry run spent budget: %+v", st.Funder)
	}
	// the dry run did not advance any cursor: going live afterwards still mirrors the event
	r.cfg.DryRun = false
	r.build()
	st = r.mustRun()
	if st.Counts.Mirrored != 1 || st.Counts.Registered != 1 || st.Counts.RevokedOnChain != 1 || st.Counts.Funded != 2 {
		t.Fatalf("live after dry: %+v", st.Counts)
	}
}

func TestDryRunBudgetCountsPlannedSends(t *testing.T) {
	r := newRig(t, rigOpts{dryRun: true, mutate: func(c *syncer.Config) { c.Funding.DailyBudget = big.NewInt(7_000_000) }})
	r.node.SetBalance(r.gateway, denom, "0")
	r.node.SetBalance(r.extra, denom, "0")
	st := r.mustRun()
	if st.Counts.WouldFund != 1 || st.Counts.FundingRefused != 1 {
		t.Fatalf("a dry run must show what the live run would do, budget included: %+v", st.Counts)
	}
}

func TestPausedFileStopsAllTransactions(t *testing.T) {
	r := newRig(t, rigOpts{})
	r.grant(grantOpts{id: "dlg_1"})
	r.grant(grantOpts{id: "dlg_2"})
	r.node.SetBalance(r.gateway, denom, "0")
	r.mustRun() // registers both and funds, once
	r.revoke("dlg_1", nil)
	r.grant(grantOpts{id: "dlg_3"})
	r.node.SetBalance(r.gateway, denom, "0")
	r.pause()
	before := len(r.node.Submitted())
	st := r.mustRun()
	if len(r.node.Submitted()) != before || !st.Paused || st.Counts.WouldRegister != 1 || st.Counts.WouldRevoke != 1 || st.Counts.WouldFund != 1 {
		t.Fatalf("paused: txs %d->%d %+v", before, len(r.node.Submitted()), st.Counts)
	}
	r.unpause()
	st = r.mustRun()
	if st.Paused || st.Counts.Registered != 1 || st.Counts.RevokedOnChain != 1 || st.Counts.Funded != 1 {
		t.Fatalf("after unpausing: %+v", st.Counts)
	}
}

func TestBackoff(t *testing.T) {
	iv := time.Minute
	want := []time.Duration{iv, 2 * iv, 4 * iv, 8 * iv, 10 * time.Minute, 10 * time.Minute}
	for n, w := range want {
		if got := syncer.Backoff(iv, n); got != w {
			t.Errorf("failures=%d: %s, want %s", n, got, w)
		}
	}
	if got := syncer.Backoff(30*time.Minute, 5); got != 30*time.Minute {
		t.Errorf("an interval above the cap is the floor: %s", got)
	}
	if got := syncer.Backoff(time.Second, 1000); got != 10*time.Minute {
		t.Errorf("%s", got)
	}
}

func TestLoopBacksOffAfterErrorsAndNeverSpins(t *testing.T) {
	r := newRig(t, rigOpts{})
	r.log.readErr = errors.New("log is down")
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	r.s.Loop(ctx)
	// with a one minute interval and a failing log the loop ran once and is now waiting
	if r.log.reads > 4 {
		t.Fatalf("the loop spun: %d log reads in 300ms", r.log.reads)
	}
	st := r.s.Snapshot()
	if st.Runs != 1 || st.ConsecutiveFailures != 1 || st.LastError == "" || st.NextRunAt.Sub(time.Now()) < time.Minute {
		t.Fatalf("%+v", st)
	}
}

func TestStatusAndHealth(t *testing.T) {
	r := newRig(t, rigOpts{dryRun: true})
	r.mustRun()
	srv := newHTTP(t, r)
	if body := get(t, srv+"/healthz"); body != "ok" {
		t.Fatal(body)
	}
	body := get(t, srv+"/status")
	for _, want := range []string{`"dry_run": true`, `"alerts": []`, `"daily_budget": "12000000"`, `"last_run_at"`, `"gateway_address"`} {
		if !contains(body, want) {
			t.Errorf("status lacks %s:\n%s", want, body)
		}
	}
	if m := get(t, srv+"/metrics"); !contains(m, "chainsync_dry_run 1") {
		t.Fatal(m)
	}
}
