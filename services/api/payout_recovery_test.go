package main

import (
	"context"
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
