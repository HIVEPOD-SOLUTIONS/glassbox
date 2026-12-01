package main

import (
	"context"
	"fmt"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func (e *env) reserve(caseID, key, rail string) (int, map[string]any) {
	e.t.Helper()
	return e.call("POST", "/internal/payouts/reserve", internalH, map[string]any{"case_id": caseID, "idempotency_key": key, "rail": rail})
}

func (e *env) donateUSD(amount float64) {
	e.t.Helper()
	code, out := e.call("POST", "/v1/donations", nil, map[string]any{"program": "emergency-rent", "amount": amount, "currency": "USD"})
	e.expect(201, code, out, "donate")
}

func (e *env) payoutStatus(id string) string {
	e.t.Helper()
	var st string
	if err := e.app.db.QueryRow(context.Background(), `SELECT status FROM payouts WHERE id=$1`, id).Scan(&st); err != nil {
		e.t.Fatal(err)
	}
	return st
}

func (e *env) pendingIDs() map[string]bool {
	e.t.Helper()
	got := map[string]bool{}
	for _, row := range e.list("/internal/approvals/pending", internalH) {
		if ap, ok := row["approval"].(map[string]any); ok {
			got[ap["case_id"].(string)] = true
		}
	}
	return got
}

// Two payouts reserved at the same moment must not both draw on the same dollars. Without a lock
// both read the pool before either wrote, and both passed.
func TestConcurrentReservationsCannotOverdrawThePool(t *testing.T) {
	e := setup(t)
	e.publishRent()
	e.donateUSD(150) // holds one $120 payout, not two
	var ids []string
	for i := 0; i < 6; i++ {
		id, _, _ := e.apply(facts(100, 1, 120))
		ids = append(ids, id)
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	won := 0
	for i, id := range ids {
		wg.Add(1)
		go func() {
			defer wg.Done()
			code, _ := e.reserve(id, "k"+string(rune('a'+i)), "simulated")
			mu.Lock()
			defer mu.Unlock()
			if code == 200 {
				won++
			}
		}()
	}
	wg.Wait()
	if won != 1 {
		t.Fatalf("a $150 pool can hold one $120 payout; %d reservations succeeded", won)
	}
}

// A failed payout holds no money, so another payout can take it; re-arming the failed one has to
// check the pool again, or the pool is overdrawn with nothing to flag it.
func TestRearmingAFailedPayoutChecksThePool(t *testing.T) {
	e := setup(t)
	e.publishRent()
	e.donateUSD(120)
	a, _, _ := e.apply(facts(100, 1, 120))
	b, _, _ := e.apply(facts(100, 1, 120))

	code, out := e.reserve(a, "ka", "simulated")
	e.expect(200, code, out, "reserve A")
	payA := out["payout_id"].(string)
	code, out = e.call("POST", "/internal/payouts/"+payA+"/complete", internalH, map[string]any{"status": "failed", "reason": "test"})
	e.expect(200, code, out, "A fails")

	code, out = e.reserve(b, "kb", "simulated")
	e.expect(200, code, out, "B takes the freed money")

	code, out = e.reserve(a, "ka", "simulated")
	e.expect(409, code, out, "re-arming A would overdraw the pool")
	var status string
	if err := e.app.db.QueryRow(context.Background(), `SELECT status FROM payouts WHERE id=$1`, payA).Scan(&status); err != nil || status != "failed" {
		t.Fatalf("a refused re-arm must leave the payout failed, got %q %v", status, err)
	}

	// once there is money again, the same call re-arms it
	e.donateUSD(120)
	code, out = e.reserve(a, "ka", "simulated")
	e.expect(200, code, out, "re-arm with funds")
	if out["status"] != "pending" || out["existing"] != false {
		t.Fatalf("%v", out)
	}
}

// A pending payout whose payment call died has to be resumed. One that is still in flight, or on a
// rail with its own reconciler, must not be offered again.
func TestStalePendingPayoutsAreOfferedAgainOnlyOnResumableRails(t *testing.T) {
	e := setup(t)
	e.publishRent()
	e.donateUSD(1000)
	mk := func(key, rail string) (caseID, payoutID string) {
		caseID, _, _ = e.apply(facts(100, 1, 120))
		code, out := e.reserve(caseID, key, rail)
		e.expect(200, code, out, "reserve "+rail)
		return caseID, out["payout_id"].(string)
	}
	chainCase, chainPay := mk("k1", "me-treasury")
	simCase, simPay := mk("k2", "simulated")
	mobCase, mobPay := mk("k3", "mobile-money")

	got := e.pendingIDs()
	for _, c := range []string{chainCase, simCase, mobCase} {
		if got[c] {
			t.Fatalf("a fresh pending payout (in flight) was offered again: %s", c)
		}
	}
	// the existing-pending answer says how long it has been pending
	code, out := e.reserve(chainCase, "k1", "me-treasury")
	e.expect(200, code, out, "reserve again")
	if out["existing"] != true || out["status"] != "pending" {
		t.Fatalf("%v", out)
	}
	if age, _ := out["pending_age_secs"].(float64); age < 0 || age > 60 {
		t.Fatalf("pending_age_secs: %v", out["pending_age_secs"])
	}

	for _, id := range []string{chainPay, simPay, mobPay} {
		if _, err := e.app.db.Exec(context.Background(), `UPDATE payouts SET pending_at = now() - interval '10 minutes' WHERE id=$1`, id); err != nil {
			t.Fatal(err)
		}
	}
	got = e.pendingIDs()
	if !got[chainCase] || !got[simCase] {
		t.Fatalf("a payout stuck pending on the chain or simulated rail must be offered again: %v", got)
	}
	if got[mobCase] {
		t.Fatal("a mobile-money payout is reconciled with the provider, never re-offered by age")
	}
	code, out = e.reserve(chainCase, "k1", "me-treasury")
	e.expect(200, code, out, "reserve a stale one")
	if age, _ := out["pending_age_secs"].(float64); age < 590 {
		t.Fatalf("pending_age_secs should reflect the 10 minutes: %v", out["pending_age_secs"])
	}
}

// The race above is too narrow to hit reliably, so this pins the mechanism: a reservation takes the
// programme's pool lock, and waits while someone else holds it.
func TestReservationWaitsForThePoolLock(t *testing.T) {
	e := setup(t)
	e.publishRent()
	e.donateUSD(1000)
	id, _, _ := e.apply(facts(100, 1, 120))

	ctx := context.Background()
	conn, err := e.app.db.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock(hashtextextended('pool:emergency-rent', 0))`); err != nil {
		t.Fatal(err)
	}

	done := make(chan int, 1)
	go func() {
		code, _ := e.reserve(id, "k1", "simulated")
		done <- code
	}()
	select {
	case code := <-done:
		t.Fatalf("the reservation went ahead (%d) while the pool lock was held", code)
	case <-time.After(400 * time.Millisecond):
	}
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_unlock(hashtextextended('pool:emergency-rent', 0))`); err != nil {
		t.Fatal(err)
	}
	select {
	case code := <-done:
		if code != 200 {
			t.Fatalf("after the lock was released: %d", code)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the reservation never finished after the lock was released")
	}
}

// Only one caller wins the right to resume a stale pending payout per window; everyone else sees a
// payout in flight. Without this two resumers (the loop and a manual call, or two gateways) run the
// same payment at once.
func TestOnlyOneCallerResumesAStalePayoutPerWindow(t *testing.T) {
	e := setup(t)
	e.publishRent()
	e.donateUSD(1000)
	caseID, _, _ := e.apply(facts(100, 1, 120))
	code, out := e.reserve(caseID, "k", "me-treasury")
	e.expect(200, code, out, "reserve")
	pid := out["payout_id"].(string)
	if _, err := e.app.db.Exec(context.Background(), `UPDATE payouts SET pending_at = now() - interval '10 minutes' WHERE id=$1`, pid); err != nil {
		t.Fatal(err)
	}

	code, first := e.reserve(caseID, "k", "me-treasury")
	e.expect(200, code, first, "first resumer")
	if age, _ := first["pending_age_secs"].(float64); age < payoutResumeAfterSecs {
		t.Fatalf("the first caller must see a stale payout and resume it: %v", first)
	}
	code, second := e.reserve(caseID, "k", "me-treasury")
	e.expect(200, code, second, "second caller")
	if age, _ := second["pending_age_secs"].(float64); age >= payoutResumeAfterSecs {
		t.Fatalf("the second caller must see the payout in flight, not stale: %v", second)
	}
	if total, _ := second["pending_total_secs"].(float64); total < 590 {
		t.Fatalf("the total pending time must survive the lease (it is what a give-up is measured from): %v", second)
	}
	if e.pendingIDs()[caseID] {
		t.Fatal("a payout that has just been handed to a resumer must not be offered to the loop again")
	}
	// the lease runs out: it is resumable again
	if _, err := e.app.db.Exec(context.Background(), `UPDATE payouts SET lease_at = now() - interval '5 minutes' WHERE id=$1`, pid); err != nil {
		t.Fatal(err)
	}
	if !e.pendingIDs()[caseID] {
		t.Fatal("an expired lease must make the payout resumable again")
	}
}

// The rail comes from the caller, and the simulated rail is not checked when completed: outside
// development it cannot be chosen to get a payout marked sent with nothing moving.
func TestSimulatedRailIsDevelopmentOnly(t *testing.T) {
	e := setup(t)
	e.publishRent()
	e.donateUSD(1000)
	caseID, _, _ := e.apply(facts(100, 1, 120))
	e.app.dev = false
	code, out := e.reserve(caseID, "k", "simulated")
	e.expect(400, code, out, "the simulated rail outside development")
	code, out = e.reserve(caseID, "k", "me-treasury")
	e.expect(200, code, out, "a real rail is unaffected")
	e.app.dev = true
	code, out = e.reserve(caseID, "k", "simulated")
	if code != 200 && code != 409 { // 409: the case already has its payout
		t.Fatalf("development: %d %v", code, out)
	}
}

// Without a way to ask the treasury, an ME payout is not accepted on the caller's word outside
// development.
func TestMESettlementIsNotTrustedWithoutAVerifierOutsideDevelopment(t *testing.T) {
	e := setup(t)
	e.publishRent()
	e.donateUSD(1000)
	caseID, _, _ := e.apply(facts(100, 1, 120))
	code, out := e.reserve(caseID, "k", "me-treasury")
	e.expect(200, code, out, "reserve")
	pid := out["payout_id"].(string)
	complete := func() (int, map[string]any) {
		return e.call("POST", "/internal/payouts/"+pid+"/complete", internalH, map[string]any{"status": "sent", "tx_ref": "TX"})
	}
	e.app.dev, e.app.chainVerify = false, nil
	code, out = complete()
	e.expect(503, code, out, "an unverifiable ME payout outside development")
	if st := e.payoutStatus(pid); st != "pending" {
		t.Fatalf("a refused completion leaves the payout as it was: %q", st)
	}
	e.app.dev = true
	code, out = complete()
	e.expect(200, code, out, "development accepts it")
}

// A payment recorded as failed that the treasury already shows must be recordable again even when
// other payouts have used the pool in the meantime: that is the old draw being recorded, not a new one.
func TestARearmedPayoutThatTheChainShowsAsPaidNeedsNoPoolRoom(t *testing.T) {
	e := setup(t)
	e.publishRent()
	e.donateUSD(180) // room for A ($180) or for B ($120), not both
	addr := testAddr
	a, ha := e.applyWith(&addr)
	e.decide(a, ha)
	b, _, _ := e.apply(facts(100, 1, 120))

	ft := &fakeTreasuryQuery{}
	srv := httptest.NewServer(ft)
	defer srv.Close()
	v, _ := chainVerifierFromEnv(func(k string) string {
		return map[string]string{"ME_REST_URL": srv.URL, "ME_TREASURY_CONTRACT": "me1treasury"}[k]
	})
	e.app.chainVerify = v

	code, out := e.reserve(a, "ka", "me-treasury")
	e.expect(200, code, out, "reserve A")
	payA := out["payout_id"].(string)
	code, out = e.call("POST", "/internal/payouts/"+payA+"/complete", internalH, map[string]any{"status": "failed", "reason": "wrongly recorded"})
	e.expect(200, code, out, "A is (wrongly) recorded as failed")
	code, out = e.reserve(b, "kb", "me-treasury")
	e.expect(200, code, out, "B takes the freed money")

	ft.say(200, "null") // the treasury shows nothing for A: a re-arm really needs the pool
	code, out = e.reserve(a, "ka", "me-treasury")
	e.expect(409, code, out, "no payment on chain and no pool room")

	var amountCents int64
	e.app.db.QueryRow(context.Background(), `SELECT (amount*100)::bigint FROM payouts WHERE id=$1`, payA).Scan(&amountCents)
	ft.say(200, fmt.Sprintf(`{"amount_cents":%d,"amount":"x","recipient":%q,"delegation_id":"d","time":"1"}`, amountCents, addr))
	code, out = e.reserve(a, "ka", "me-treasury")
	e.expect(200, code, out, "the treasury shows A paid: re-arming it draws nothing new")

	ft.say(200, fmt.Sprintf(`{"amount_cents":%d,"amount":"x","recipient":"me1someoneelse","delegation_id":"d","time":"1"}`, amountCents+5))
	if _, err := e.app.db.Exec(context.Background(), `UPDATE payouts SET status='failed' WHERE id=$1`, payA); err != nil {
		t.Fatal(err)
	}
	code, out = e.reserve(a, "ka", "me-treasury")
	e.expect(409, code, out, "a different payout on chain does not count as this one")
}

// The gateway records the wire reference before it contacts the provider. An attempt that has none a
// minute after it began never reached the provider, so it is failed and the payout gets a new attempt
// instead of waiting on something nothing will ever settle.
func TestAnAttemptThatNeverReachedTheProviderIsFailedAndReplaced(t *testing.T) {
	e := setup(t)
	e.publishRent()
	e.donateUSD(1000)
	caseID, _, _ := e.apply(facts(100, 1, 120))
	code, out := e.reserve(caseID, "k", "mpesa")
	e.expect(200, code, out, "reserve")
	pid := out["payout_id"].(string)
	begin := func() (int, map[string]any) {
		return e.call("POST", "/internal/payouts/"+pid+"/provider/begin", internalH, map[string]any{"provider": "mpesa", "amount_local_minor": 1554000, "currency": "KES", "fx_rate": "129.5"})
	}
	code, out = begin()
	e.expect(200, code, out, "begin")
	if out["existing"] != false {
		t.Fatalf("%v", out)
	}
	// a minute has not passed: it may be in progress
	code, out = begin()
	e.expect(200, code, out, "begin again, at once")
	if out["existing"] != true {
		t.Fatalf("a fresh attempt is open: %v", out)
	}
	// it never got a wire reference and is old: abandoned
	if _, err := e.app.db.Exec(context.Background(), `UPDATE payout_provider_events SET created_at = now() - interval '5 minutes' WHERE payout_id=$1`, pid); err != nil {
		t.Fatal(err)
	}
	code, out = begin()
	e.expect(200, code, out, "begin after the attempt was abandoned")
	ev, _ := out["event"].(map[string]any)
	if out["existing"] != false || ev["attempt"] != float64(2) {
		t.Fatalf("an abandoned attempt must be replaced by attempt 2: %v", out)
	}
	var st1 string
	e.app.db.QueryRow(context.Background(), `SELECT state FROM payout_provider_events WHERE payout_id=$1 AND attempt=1`, pid).Scan(&st1)
	if st1 != "failed" {
		t.Fatalf("the abandoned attempt must be failed, it is %q", st1)
	}
	// one that did get a wire reference is NOT abandoned: it may have been sent
	if _, err := e.app.db.Exec(context.Background(), `UPDATE payout_provider_events SET wire_ref='W1', created_at = now() - interval '5 minutes' WHERE payout_id=$1 AND attempt=2`, pid); err != nil {
		t.Fatal(err)
	}
	code, out = begin()
	e.expect(200, code, out, "begin while attempt 2 may be with the provider")
	if out["existing"] != true {
		t.Fatalf("an attempt with a wire reference may have been sent and stays open: %v", out)
	}
}

// The period total the gateway checks a payout against must not include the payout itself: the
// gateway adds it, so a resumed pending payout was counted twice and could be refused near the cap.
func TestPeriodTotalExcludesThePayoutBeingChecked(t *testing.T) {
	e := setup(t)
	e.publishRent()
	e.donateUSD(1000)
	a, _, _ := e.apply(facts(100, 1, 120))
	b, _, _ := e.apply(facts(100, 1, 120))
	code, out := e.reserve(a, "ka", "me-treasury")
	e.expect(200, code, out, "reserve A")
	code, out = e.reserve(b, "kb", "me-treasury")
	e.expect(200, code, out, "reserve B")
	code, dlg := e.call("POST", "/v1/delegations", staffH("stf_admin"), map[string]any{
		"agent_did": "did:key:z6MkhaXgBZDvotDkL5257faiztiGiC2QtKLGpbnnEGta2doK", "tools": []string{"treasury.pay"}, "per_tx_usd": 250, "per_period_usd": 5000, "period_secs": 604800})
	e.expect(201, code, dlg, "delegation")
	ctx := func(caseID string) map[string]any {
		code, pc := e.call("POST", "/internal/payout-context", internalH, map[string]any{"case_id": caseID, "token_hash": dlg["token_hash"]})
		e.expect(200, code, pc, "payout-context")
		return pc
	}
	// Both are pending. For A the period total is B's $120 only; for B it is A's only.
	if got := ctx(a)["period_total_cents"]; got != float64(12000) {
		t.Fatalf("A's period total must be B alone (12000), got %v", got)
	}
	if got := ctx(b)["period_total_cents"]; got != float64(12000) {
		t.Fatalf("B's period total must be A alone (12000), got %v", got)
	}
}

func TestStartupRefusesADatabaseWithDonationsThePoolDoesNotCount(t *testing.T) {
	e := setup(t)
	e.publishRent()
	e.donateUSD(100)
	get := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	if err := e.app.checkPoolCurrency(context.Background(), get(nil)); err != nil {
		t.Fatalf("only USD gifts: %v", err)
	}
	code, out := e.call("POST", "/v1/donations", nil, map[string]any{"program": "emergency-rent", "amount": 40, "currency": "EUR"})
	e.expect(201, code, out, "a EUR gift is recorded")
	err := e.app.checkPoolCurrency(context.Background(), get(nil))
	if err == nil || !strings.Contains(err.Error(), "EUR") || !strings.Contains(err.Error(), "ACK_NON_USD_DONATIONS") {
		t.Fatalf("must refuse and say how to acknowledge: %v", err)
	}
	if err := e.app.checkPoolCurrency(context.Background(), get(map[string]string{"ACK_NON_USD_DONATIONS": "1"})); err != nil {
		t.Fatalf("acknowledged: %v", err)
	}
}
