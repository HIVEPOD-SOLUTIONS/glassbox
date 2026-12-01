package main

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"glassbox/lib"
)

func provRig(t *testing.T, f fakeProv) *mrig {
	t.Helper()
	return newMRig(t, []Route{f.route()}, fxKES(), f.limits(), func(gw string, now func() time.Time) []Provider { return []Provider{f.newProvider(gw, now)} })
}

func forEachProvider(t *testing.T, fn func(t *testing.T, f fakeProv)) {
	for _, n := range fakeNames {
		n := n
		t.Run(n, func(t *testing.T) { fn(t, newFake(t, n)) })
	}
}

func (r *mrig) deliver(f fakeProv, o *forder, success bool, claim int64, valid bool) int {
	r.t.Helper()
	r.advance(10 * time.Second)
	path, hdr, body := f.callback(o, success, claim, valid)
	return r.post(path, hdr, body)
}

func mustPending(t *testing.T, out map[string]any, err error) {
	t.Helper()
	if err != nil || out["status"] != "pending" {
		t.Fatalf("want pending, got %v / %v", out, err)
	}
}

func (r *mrig) assertClean(f fakeProv) {
	r.t.Helper()
	digits := strings.TrimPrefix(phoneFor(f), "+")
	tail := digits[len(digits)-8:]
	all := r.logs.String()
	for _, secret := range []string{tail, mpesaSecret, mpesaPassword, mtnKey, flwHash, paystackKey, "tok-1", "mtn-tok", "key-1"} {
		if strings.Contains(all, secret) {
			r.t.Errorf("a phone number or secret reached the logs: %q", secret)
		}
	}
	for _, b := range r.api.sentBodies() {
		if strings.Contains(string(jsonBody(b)), tail) {
			r.t.Errorf("the phone number reached payout.sent")
		}
	}
}

// success: accepted, pending, no payout.sent until the provider confirms, then settled once.
func TestMobileSuccessCallbackAndPolling(t *testing.T) {
	for _, name := range fakeNames {
		for _, via := range []string{"callback", "polling"} {
			name, via := name, via
			t.Run(name+"/"+via, func(t *testing.T) {
				f := newFake(t, name)
				r := provRig(t, f)
				ap := r.newCase("case_1", 20, phoneFor(f))
				out, err := r.pay(ap)
				mustPending(t, out, err)
				b := f.base()
				o := b.last()
				if o == nil || b.submits() != 1 || !strings.HasSuffix(strings.TrimPrefix(phoneFor(f), "+"), strings.TrimLeft(o.phone, "0+")[max(0, len(strings.TrimLeft(o.phone, "0+"))-8):]) {
					t.Fatalf("one request to the resolved recipient expected: %+v submits=%d", o, b.submits())
				}
				if r.api.payoutSent() != 0 || r.api.status("case_1") != "pending" {
					t.Fatal("nothing may settle before the provider confirms")
				}
				if r.reconcile(); r.api.status("case_1") != "pending" {
					t.Fatal("still pending while the provider says pending")
				}
				b.finish(true)
				if via == "callback" {
					if code := r.deliver(f, o, true, o.minor, true); code != 200 {
						t.Fatalf("webhook answered %d", code)
					}
				} else {
					r.reconcile()
				}
				if r.api.status("case_1") != "sent" || r.api.payoutSent() != 1 {
					t.Fatalf("settled: status %s, payout.sent %d, event %+v", r.api.status("case_1"), r.api.payoutSent(), r.api.lastEvent("case_1"))
				}
				body := r.api.sentBodies()[0]
				if body["provider"] != f.name() || body["currency"] != f.route().Currency || body["local_amount_minor"] != float64(o.minor) || body["fx_rate"] == nil || body["recipient_commitment"] != ap.RecipientCommitment {
					t.Fatalf("payout.sent body: %v", body)
				}
				if b.submits() != 1 {
					t.Fatalf("submitted %d times", b.submits())
				}
				r.assertClean(f)
			})
		}
	}
}

func TestMobileRejectedRequestFailsAndApprovalIsSpendableAgain(t *testing.T) {
	forEachProvider(t, func(t *testing.T, f fakeProv) {
		r := provRig(t, f)
		ap := r.newCase("case_1", 20, phoneFor(f))
		f.base().setMode("reject")
		_, err := r.pay(ap)
		if err == nil || strings.Contains(err.Error(), strings.TrimPrefix(phoneFor(f), "+")) {
			t.Fatalf("want a refusal without the number: %v", err)
		}
		if r.api.status("case_1") != "failed" || r.api.lastEvent("case_1").State != StFailed {
			t.Fatalf("rejected request: %s / %+v", r.api.status("case_1"), r.api.lastEvent("case_1"))
		}
		f.base().setMode("ok")
		out, err := r.pay(ap)
		mustPending(t, out, err)
		if r.api.eventCount("case_1") != 2 || r.api.lastEvent("case_1").Attempt != 2 {
			t.Fatal("the second arming is a new attempt with its own reference")
		}
		w := f.base().orders
		if len(w) != 1 {
			t.Fatalf("exactly one request reached the provider, got %d", len(w))
		}
		r.assertClean(f)
	})
}

// If the API cannot record the provider request, nothing was sent to any provider. The payout must
// not be left pending with no attempt (nothing would ever resolve it): it is freed to be armed again.
func TestMobileBeginFailureFreesThePayout(t *testing.T) {
	forEachProvider(t, func(t *testing.T, f fakeProv) {
		r := provRig(t, f)
		ap := r.newCase("case_1", 20, phoneFor(f))
		r.api.beginFail = true
		if _, err := r.pay(ap); err == nil {
			t.Fatal("a payment whose request could not be recorded must be refused")
		}
		if got := r.api.status("case_1"); got != "failed" {
			t.Fatalf("the payout is %q: it must be freed (failed) so it can be armed again", got)
		}
		if n := len(f.base().orders); n != 0 {
			t.Fatalf("%d request(s) reached the provider although none was recorded", n)
		}
		// and once the API is back the same approval is paid, exactly once
		r.api.beginFail = false
		out, err := r.pay(ap)
		mustPending(t, out, err)
		if n := len(f.base().orders); n != 1 {
			t.Fatalf("exactly one request should reach the provider, got %d", n)
		}
	})
}

func TestMobileInsufficientFundsAtProvider(t *testing.T) {
	for _, f := range []fakeProv{newFakeFLW(t), newFakePaystack(t)} {
		f := f
		t.Run(f.name(), func(t *testing.T) {
			r := provRig(t, f)
			ap := r.newCase("case_1", 20, phoneFor(f))
			f.base().setMode("insufficient")
			if _, err := r.pay(ap); err == nil || !strings.Contains(err.Error(), "insufficient funds") {
				t.Fatalf("want insufficient funds, got %v", err)
			}
			if r.api.status("case_1") != "failed" {
				t.Fatal("must fail definitively, approval spendable again")
			}
		})
	}
}

// A provider-side failure after acceptance (the wallet was refused, the float ran out): failed, with the money known not to have moved.
func TestMobileProviderFailureAfterAcceptance(t *testing.T) {
	forEachProvider(t, func(t *testing.T, f fakeProv) {
		r := provRig(t, f)
		ap := r.newCase("case_1", 20, phoneFor(f))
		out, err := r.pay(ap)
		mustPending(t, out, err)
		f.base().finish(false)
		r.deliver(f, f.base().last(), false, f.base().last().minor, true)
		r.reconcile()
		if r.api.status("case_1") != "failed" || r.api.payoutSent() != 0 {
			t.Fatalf("status %s, %+v", r.api.status("case_1"), r.api.lastEvent("case_1"))
		}
		f.base().orders = nil
		out, err = r.pay(ap)
		mustPending(t, out, err)
		r.assertClean(f)
	})
}

// A timeout leaves the outcome unknown. It is never resent; a status query resolves it.
func TestMobileTimeoutThenResolutionByStatusQuery(t *testing.T) {
	forEachProvider(t, func(t *testing.T, f fakeProv) {
		r := provRig(t, f)
		ap := r.newCase("case_1", 20, phoneFor(f))
		f.base().setMode("timeout")
		out, err := r.pay(ap)
		if err != nil || out["status"] != "pending" || out["outcome"] != "unknown" {
			t.Fatalf("timeout: %v / %v", out, err)
		}
		if st := r.api.lastEvent("case_1").State; st != StUnknown {
			t.Fatalf("state %s", st)
		}
		f.base().setMode("ok")
		// A retry by the agent must not send a second request.
		out, err = r.pay(ap)
		mustPending(t, out, err)
		if out["already_in_flight"] != true || f.base().submits() != 1 {
			t.Fatalf("a request that may have been sent was sent again: %d", f.base().submits())
		}
		r.reconcile() // the provider has the order, still pending
		if st := r.api.lastEvent("case_1").State; st != StPending {
			t.Fatalf("after the status query: %s", st)
		}
		f.base().finish(true)
		r.reconcile()
		if r.api.status("case_1") != "sent" || r.api.payoutSent() != 1 || f.base().submits() != 1 {
			t.Fatalf("resolved: %s sent=%d submits=%d", r.api.status("case_1"), r.api.payoutSent(), f.base().submits())
		}
		r.assertClean(f)
	})
}

func TestMobileTimeoutWhereRequestNeverArrived(t *testing.T) {
	forEachProvider(t, func(t *testing.T, f fakeProv) {
		r := provRig(t, f)
		ap := r.newCase("case_1", 20, phoneFor(f))
		f.base().setMode("timeout-lost")
		if out, err := r.pay(ap); err != nil || out["outcome"] != "unknown" {
			t.Fatalf("%v %v", out, err)
		}
		f.base().setMode("ok")
		r.reconcile() // inside the grace period: not final
		if r.api.status("case_1") != "pending" {
			t.Fatal("not found inside the grace period must not fail the payout")
		}
		r.advance(11 * time.Minute)
		r.reconcile()
		final := f.base().submits() == 1
		if !final {
			t.Fatal("nothing may be resent")
		}
		if f.name() == "mpesa" || f.name() == "flutterwave" {
			// Daraja cannot say a reference never arrived, and Flutterwave's lookup by our reference is unconfirmed
			// against the live API: a miss proves nothing, so the payout stays unknown for a person to resolve.
			if r.api.status("case_1") != "pending" || r.api.lastEvent("case_1").State == StFailed {
				t.Fatalf("%s must stay unresolved, got %s", f.name(), r.api.lastEvent("case_1").State)
			}
			return
		}
		if r.api.status("case_1") != "failed" {
			t.Fatalf("provider has no record after the grace period: %s / %+v", r.api.status("case_1"), r.api.lastEvent("case_1"))
		}
		out, err := r.pay(ap)
		mustPending(t, out, err)
		if f.base().submits() != 2 {
			t.Fatalf("after a definitive failure the next attempt is sent: %d", f.base().submits())
		}
	})
}

func TestMobileDuplicateCallbackSettlesOnce(t *testing.T) {
	forEachProvider(t, func(t *testing.T, f fakeProv) {
		r := provRig(t, f)
		ap := r.newCase("case_1", 20, phoneFor(f))
		out, err := r.pay(ap)
		mustPending(t, out, err)
		f.base().finish(true)
		o := f.base().last()
		for i := 0; i < 3; i++ {
			r.deliver(f, o, true, o.minor, true)
		}
		r.reconcile()
		if r.api.payoutSent() != 1 || r.api.status("case_1") != "sent" {
			t.Fatalf("payout.sent %d", r.api.payoutSent())
		}
		sent := 0
		for _, c := range r.api.completes {
			if c["status"] == "sent" {
				sent++
			}
		}
		if sent != 1 {
			t.Fatalf("completed sent %d times", sent)
		}
	})
}

func TestMobileForgedCallbackIsRefusedAndChangesNothing(t *testing.T) {
	forEachProvider(t, func(t *testing.T, f fakeProv) {
		r := provRig(t, f)
		ap := r.newCase("case_1", 20, phoneFor(f))
		out, err := r.pay(ap)
		mustPending(t, out, err)
		f.base().finish(true) // the money really moved at the provider
		o := f.base().last()
		before := r.api.lastEvent("case_1")
		if code := r.deliver(f, o, true, o.minor, false); code < 400 {
			t.Fatalf("forged callback answered %d", code)
		}
		if r.api.status("case_1") != "pending" || r.api.payoutSent() != 0 {
			t.Fatal("a forged callback must do nothing")
		}
		if after := r.api.lastEvent("case_1"); after.PollCount != before.PollCount || after.State != before.State {
			t.Fatal("a forged callback must not even trigger a status query")
		}
		// The oversized body is bounded.
		path, hdr, _ := f.callback(o, true, o.minor, true)
		if code := r.post(path, hdr, []byte(strings.Repeat("x", 200<<10))); code < 400 {
			t.Fatalf("oversized body answered %d", code)
		}
	})
}

// A callback is only a prompt: what it claims (success, an amount, a recipient) is never believed.
func TestMobileCallbackClaimsAreIgnored(t *testing.T) {
	forEachProvider(t, func(t *testing.T, f fakeProv) {
		r := provRig(t, f)
		ap := r.newCase("case_1", 20, phoneFor(f))
		out, err := r.pay(ap)
		mustPending(t, out, err)
		o := f.base().last()
		// Authentic, but the provider's own record still says pending.
		r.deliver(f, o, true, o.minor, true)
		if r.api.status("case_1") != "pending" || r.api.payoutSent() != 0 {
			t.Fatal("a success claim must not settle while the provider says pending")
		}
		// The provider says success but for a different amount than we sent.
		f.base().finish(true)
		f.base().setReported(o.minor * 10)
		r.deliver(f, o, true, o.minor, true)
		r.reconcile()
		if r.api.status("case_1") != "pending" || r.api.payoutSent() != 0 {
			t.Fatalf("a confirmation for another amount must not settle: %+v", r.api.lastEvent("case_1"))
		}
		if !strings.Contains(r.logs.String(), "does not match the amount sent") {
			t.Error("the mismatch should raise an alert")
		}
		// And a callback that merely claims a different amount does not matter once the provider is right.
		f.base().setReported(0)
		r.deliver(f, o, true, o.minor*99, true)
		r.reconcile()
		if r.api.status("case_1") != "sent" || r.api.payoutSent() != 1 {
			t.Fatalf("the provider's own answer settles: %+v", r.api.lastEvent("case_1"))
		}
		if b := r.api.sentBodies()[0]; b["local_amount_minor"] != float64(o.minor) {
			t.Fatalf("the record carries what we sent: %v", b)
		}
	})
}

// A restart in the middle: after the provider request is recorded but before it is sent, and after
// confirmation but before settlement. Neither sends a second request or a second payout.sent.
func TestMobileCrashRecoveryDoesNotDoubleSubmitOrDoubleSettle(t *testing.T) {
	forEachProvider(t, func(t *testing.T, f fakeProv) {
		r := provRig(t, f)
		ap := r.newCase("case_1", 20, phoneFor(f))
		// Crash after begin, before the request left.
		r.api.mu2.Lock()
		r.api.reserveForTest("case_1")
		r.api.mu2.Unlock()
		var begin struct {
			Event evRow `json:"event"`
		}
		if err := r.g.post(context_(), "/internal/payouts/pay_case_1/provider/begin", map[string]any{"provider": f.name(), "amount_local_minor": 259000, "currency": f.route().Currency}, &begin); err != nil {
			t.Fatal(err)
		}
		out, err := r.pay(ap)
		mustPending(t, out, err)
		if out["already_in_flight"] != true || f.base().submits() != 0 {
			t.Fatalf("an attempt that may have been sent must not be sent again (submits %d)", f.base().submits())
		}
		// A fresh process (new MobileRail over the same API) reconciles: nothing to resend.
		r2 := newMobileRailLike(r, f)
		r.mr = r2
		r.reconcile()
		if f.base().submits() != 0 {
			t.Fatal("the worker never submits")
		}
		r.advance(11 * time.Minute)
		r.reconcile()
		if f.name() != "mpesa" && f.name() != "flutterwave" && r.api.status("case_1") != "failed" {
			t.Fatalf("an attempt the provider never saw is failed after the grace period: %s", r.api.status("case_1"))
		}
	})
}

func TestMobileConfirmedButNotSettledIsFinishedByRestartedWorkerOnce(t *testing.T) {
	forEachProvider(t, func(t *testing.T, f fakeProv) {
		r := provRig(t, f)
		ap := r.newCase("case_1", 20, phoneFor(f))
		out, err := r.pay(ap)
		mustPending(t, out, err)
		ev := r.api.lastEvent("case_1")
		// The previous process recorded "confirmed" and died before appending payout.sent.
		if _, err := r.mr.update(context_(), ev, map[string]any{"state": StConfirmed, "provider_ref": "REF1"}); err != nil {
			t.Fatal(err)
		}
		for i := 0; i < 3; i++ {
			r.mr = newMobileRailLike(r, f)
			r.reconcile()
		}
		if r.api.status("case_1") != "sent" || r.api.payoutSent() != 1 {
			t.Fatalf("status %s payout.sent %d", r.api.status("case_1"), r.api.payoutSent())
		}
		if got := r.api.lastEvent("case_1"); got.LogIndex == nil || got.ProviderRef != "REF1" {
			t.Fatalf("log index kept on the request: %+v", got)
		}
		// Died after appending payout.sent but before completing: the index is reused, not re-appended.
		if f.base().submits() != 1 {
			t.Fatal("never resubmitted")
		}
	})
}

func TestMobileReconcilerBackoffAndSlowPollAfterMaxAge(t *testing.T) {
	f := newFakeMTN(t)
	r := provRig(t, f)
	ap := r.newCase("case_1", 20, phoneFor(f))
	out, err := r.pay(ap)
	mustPending(t, out, err)
	r.mr.pollBase, r.mr.pollCap, r.mr.maxAge, r.mr.slowEvery = 10*time.Second, time.Minute, time.Hour, 30*time.Minute
	polls := func(d time.Duration, step time.Duration) int {
		n := 0
		for el := time.Duration(0); el < d; el += step {
			r.advance(step)
			n += r.mr.ReconcileOnce(context_())
		}
		return n
	}
	young := polls(10*time.Minute, 5*time.Second)
	if young < 5 || young > 40 {
		t.Fatalf("young requests are polled with backoff, got %d polls in 10 minutes", young)
	}
	r.advance(2 * time.Hour)
	r.mr.ReconcileOnce(context_()) // one poll marks it old
	old := polls(time.Hour, time.Minute)
	if old > 3 {
		t.Fatalf("past max age polling is slow: %d polls in an hour", old)
	}
	if !strings.Contains(r.logs.String(), "ALERT payout") {
		t.Fatal("a request past max age must alert")
	}
	f.base().finish(true)
	r.advance(time.Hour)
	r.mr.ReconcileOnce(context_())
	if r.api.status("case_1") != "sent" {
		t.Fatal("polling continues and still settles")
	}
}

// ---- refusals before any money moves ----

func TestMobileRefusals(t *testing.T) {
	f := newFakeMpesa(t)
	t.Run("unsupported prefix", func(t *testing.T) {
		r := provRig(t, f)
		ap := r.newCase("case_1", 20, "+447911123456")
		_, err := r.pay(ap)
		if err == nil || !strings.Contains(err.Error(), "no payout route") || r.api.row("case_1") != nil {
			t.Fatalf("%v", err)
		}
		if strings.Contains(err.Error(), "447911") {
			t.Fatal("the number is in the error")
		}
	})
	t.Run("not E.164", func(t *testing.T) {
		r := provRig(t, f)
		ap := r.newCase("case_1", 20, "0712345678")
		if _, err := r.pay(ap); err == nil || !strings.Contains(err.Error(), "E.164") {
			t.Fatalf("%v", err)
		}
	})
	t.Run("commitment mismatch", func(t *testing.T) {
		r := provRig(t, f)
		ap := r.newCase("case_1", 20, phoneFor(f))
		r.api.mu2.Lock()
		rc := r.api.rcpt["case_1"]
		rc.CommitmentInput = "rcp_someone_else"
		r.api.rcpt["case_1"] = rc
		r.api.mu2.Unlock()
		_, err := r.pay(ap)
		if err == nil || !strings.Contains(err.Error(), "commitment") || f.submits() != 0 || r.api.row("case_1") != nil {
			t.Fatalf("a recipient that does not match the approval must be refused before reserving: %v", err)
		}
	})
	t.Run("kill switch", func(t *testing.T) {
		r := provRig(t, f)
		ap := r.newCase("case_1", 20, phoneFor(f))
		r.g.pausedFile = filepath.Join(t.TempDir(), "paused")
		os.WriteFile(r.g.pausedFile, nil, 0o600)
		if _, err := r.pay(ap); err == nil || !strings.Contains(err.Error(), "paused") || f.submits() != 0 {
			t.Fatalf("%v", err)
		}
		os.Remove(r.g.pausedFile)
		out, err := r.pay(ap)
		mustPending(t, out, err)
	})
	t.Run("daily cap", func(t *testing.T) {
		r := provRig(t, f)
		r.g.dailyCapCents = 3000 // $30
		a1 := r.newCase("case_1", 20, phoneFor(f))
		a2 := r.newCase("case_2", 20, phoneFor(f))
		out, err := r.pay(a1)
		mustPending(t, out, err)
		before := f.submits()
		if _, err := r.pay(a2); err == nil || !strings.Contains(err.Error(), "daily payout cap") || f.submits() != before {
			t.Fatalf("second payout should hit the cap: %v", err)
		}
		// The cap counts pending payouts: the first has not settled.
		if r.api.status("case_1") != "pending" {
			t.Fatal("first still pending")
		}
	})
	t.Run("daily cap checked again before the provider is contacted", func(t *testing.T) {
		r := provRig(t, f)
		r.g.dailyCapCents = 3000
		a1 := r.newCase("case_1", 20, phoneFor(f))
		a2 := r.newCase("case_2", 20, phoneFor(f))
		// A row created some other way (another replica, an older reserve) that the reserve check did not see.
		r.api.mu2.Lock()
		r.api.rows["pay_case_1"] = &mrow{id: "pay_case_1", caseID: "case_1", status: "pending", usd: 20}
		r.api.byCase["case_1"] = "pay_case_1"
		r.api.mu2.Unlock()
		_ = a1
		before := f.submits()
		r.api.capCents = 0
		// Disable the fake API's reserve-time check by making the cap look unset there, then rely on the gateway's own.
		r.g.dailyCapCents = 3000
		_, err := r.pay(a2)
		if err == nil || f.submits() != before {
			t.Fatalf("%v", err)
		}
	})
}

func TestMobileFXMinMaxAndStale(t *testing.T) {
	f := newFakeMpesa(t)
	t.Run("rounds down to whole shillings and stores the rate", func(t *testing.T) {
		r := provRig(t, f)
		ap := r.newCase("case_1", 20.01, phoneFor(f)) // 20.01 * 129.50 = 2591.295 -> 2591 KES
		out, err := r.pay(ap)
		mustPending(t, out, err)
		if got := r.api.lastEvent("case_1"); got.AmountLocalMinor != 259100 || got.FXRate != "129.50" || got.Currency != "KES" {
			t.Fatalf("%+v", got)
		}
		if f.last().minor != 259100 {
			t.Fatalf("provider got %d", f.last().minor)
		}
	})
	t.Run("minimum", func(t *testing.T) {
		r := provRig(t, f)
		ap := r.newCase("case_1", 0.05, phoneFor(f)) // 6.475 KES -> 6 < 10
		if _, err := r.pay(ap); err == nil || !strings.Contains(err.Error(), "below") {
			t.Fatalf("%v", err)
		}
	})
	t.Run("maximum", func(t *testing.T) {
		r := provRig(t, f)
		ap := r.newCase("case_1", 2000, phoneFor(f)) // 259,000 KES > 150,000
		if _, err := r.pay(ap); err == nil || !strings.Contains(err.Error(), "above") {
			t.Fatalf("%v", err)
		}
		if f.submits() > 1 || r.api.row("case_1") != nil {
			t.Fatal("refused before a payout row exists")
		}
	})
	t.Run("stale rate refuses", func(t *testing.T) {
		r := provRig(t, f)
		ap := r.newCase("case_1", 20, phoneFor(f))
		r.advance(25 * time.Hour)
		if _, err := r.pay(ap); err == nil || !strings.Contains(err.Error(), "older than") {
			t.Fatalf("%v", err)
		}
	})
	t.Run("no rate for the currency", func(t *testing.T) {
		r := newMRig(t, []Route{{Prefix: "+254", Provider: "mpesa", Currency: "KES", Network: "x"}}, &FX{Rates: map[string]fxEntry{}, MaxAge: time.Hour}, f.limits(),
			func(gw string, now func() time.Time) []Provider { return []Provider{f.newProvider(gw, now)} })
		ap := r.newCase("case_1", 20, phoneFor(f))
		if _, err := r.pay(ap); err == nil || !strings.Contains(err.Error(), "no exchange rate") {
			t.Fatalf("%v", err)
		}
	})
}

func TestMobileSimulatedAsyncLifecycle(t *testing.T) {
	r := newMRig(t, nil, &FX{}, nil, func(gw string, now func() time.Time) []Provider {
		return []Provider{&SimulatedAsync{Delay: 0, CallbackURL: gw + "/webhooks/simulated-async", Secret: src("internal-token"), Now: now}}
	})
	ap := r.newCase("case_1", 20, "+10000000000")
	out, err := r.pay(ap)
	mustPending(t, out, err)
	// The simulator's own callback arrives (signed with the internal token) and settles it.
	time.Sleep(200 * time.Millisecond)
	r.mr.Wait()
	for i := 0; i < 20 && r.api.status("case_1") != "sent"; i++ {
		time.Sleep(50 * time.Millisecond)
		r.mr.Wait()
	}
	if r.api.status("case_1") != "sent" || r.api.payoutSent() != 1 {
		t.Fatalf("simulated-async: %s", r.api.status("case_1"))
	}
	if code := r.post("/webhooks/simulated-async", map[string]string{"X-Sim-Signature": "00"}, []byte(`{"ref":"x"}`)); code != http.StatusUnauthorized {
		t.Fatalf("unsigned simulator callback: %d", code)
	}
	_ = lib.Cents
}
