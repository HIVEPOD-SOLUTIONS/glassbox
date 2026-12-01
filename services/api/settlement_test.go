package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// fakeTreasuryQuery answers the treasury's `payout` smart query the way the chain does.
type fakeTreasuryQuery struct {
	mu     sync.Mutex
	answer string // the JSON of "data"
	status int
}

func (f *fakeTreasuryQuery) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !strings.Contains(r.URL.Path, "/cosmwasm/wasm/v1/contract/") || !strings.Contains(r.URL.Path, "/smart/") {
		http.NotFound(w, r)
		return
	}
	if f.status != 0 && f.status != 200 {
		w.WriteHeader(f.status)
		return
	}
	w.Write([]byte(`{"data":` + f.answer + `}`))
}

func (f *fakeTreasuryQuery) say(status int, answer string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.status, f.answer = status, answer
}

// Completing a payout is what spends the approval and marks the case paid. For the chain rail the
// API checks the treasury itself, so a caller holding only the internal token cannot claim a payment
// that never happened.
func TestCompletingAChainPayoutIsCheckedAgainstTheTreasury(t *testing.T) {
	e := setup(t)
	e.publishRent()
	ft := &fakeTreasuryQuery{}
	srv := httptest.NewServer(ft)
	defer srv.Close()
	v, err := chainVerifierFromEnv(func(k string) string {
		return map[string]string{"ME_REST_URL": srv.URL, "ME_TREASURY_CONTRACT": "me1treasury"}[k]
	})
	if err != nil || v == nil {
		t.Fatalf("%v %v", v, err)
	}
	e.app.chainVerify = v

	e.donateUSD(1000)
	addr := testAddr
	caseID, hdr := e.applyWith(&addr)
	e.decide(caseID, hdr)
	code, r1 := e.reserve(caseID, "k", "me-treasury")
	e.expect(200, code, r1, "reserve")
	pid := r1["payout_id"].(string)
	complete := func() (int, map[string]any) {
		return e.call("POST", "/internal/payouts/"+pid+"/complete", internalH, map[string]any{"status": "sent", "tx_ref": "TX"})
	}
	var amountCents int64
	e.app.db.QueryRow(context.Background(), `SELECT (amount*100)::bigint FROM payouts WHERE id=$1`, pid).Scan(&amountCents)

	paid := func(cents int64, to string) string {
		b, _ := json.Marshal(map[string]any{"amount_cents": cents, "amount": "x", "recipient": to, "delegation_id": "d", "time": "1"})
		return string(b)
	}
	ft.say(200, "null")
	code, out := complete()
	e.expect(409, code, out, "the treasury shows no payout: cannot be completed")
	ft.say(200, paid(amountCents+1, addr))
	code, out = complete()
	e.expect(409, code, out, "a different amount")
	ft.say(200, paid(amountCents, "me1attackerattackerattacker000000000000000"))
	code, out = complete()
	e.expect(409, code, out, "a different recipient")
	ft.say(500, "")
	code, out = complete()
	e.expect(503, code, out, "the chain cannot be asked: not completed, and not failed either")
	if st := e.payoutStatus(pid); st != "pending" {
		t.Fatalf("a refused completion must leave the payout as it was, it is %q", st)
	}

	ft.say(200, paid(amountCents, addr))
	code, out = complete()
	e.expect(200, code, out, "the treasury shows exactly this payout")
	if st := e.payoutStatus(pid); st != "sent" {
		t.Fatalf("%q", st)
	}
}

// Failing a payout is never held back by the check (nothing is claimed), and without the chain
// configured the simulated and unverified paths behave as before.
func TestSettlementCheckOnlyAppliesToClaimsOfPayment(t *testing.T) {
	e := setup(t)
	e.publishRent()
	e.donateUSD(1000)
	caseID, _, _ := e.apply(facts(100, 1, 120))
	code, r1 := e.reserve(caseID, "k", "me-treasury")
	e.expect(200, code, r1, "reserve")
	pid := r1["payout_id"].(string)
	// no chain verifier configured: a claim is accepted as before (development)
	code, out := e.call("POST", "/internal/payouts/"+pid+"/complete", internalH, map[string]any{"status": "failed", "reason": "x"})
	e.expect(200, code, out, "failing needs no proof")
}

// With PAYOUT_TOKEN set, the internal token (held by many services) can read but no longer change
// payout state.
func TestPayoutTokenSeparatesWritesFromTheInternalToken(t *testing.T) {
	e := setup(t)
	e.publishRent()
	e.donateUSD(1000)
	caseID, _, _ := e.apply(facts(100, 1, 120))
	e.app.payoutToken = "pay-secret"
	payH := map[string]string{"Authorization": "Bearer pay-secret"}
	body := map[string]any{"case_id": caseID, "idempotency_key": "k", "rail": "simulated"}

	code, out := e.call("POST", "/internal/payouts/reserve", internalH, body)
	e.expect(401, code, out, "the internal token must not reserve a payout once PAYOUT_TOKEN is set")
	code, out = e.call("POST", "/internal/payouts/reserve", map[string]string{"Authorization": "Bearer wrong"}, body)
	e.expect(401, code, out, "a wrong token")
	code, out = e.call("POST", "/internal/payouts/reserve", nil, body)
	e.expect(401, code, out, "no token")
	code, out = e.call("POST", "/internal/payouts/reserve", payH, body)
	e.expect(200, code, out, "the payout token reserves")
	pid := out["payout_id"].(string)

	code, out = e.call("POST", "/internal/payouts/"+pid+"/complete", internalH, map[string]any{"status": "sent", "tx_ref": "X"})
	e.expect(401, code, out, "the internal token must not complete a payout")
	code, out = e.call("POST", "/internal/payouts/"+pid+"/complete", payH, map[string]any{"status": "sent", "tx_ref": "X"})
	e.expect(200, code, out, "the payout token completes")

	// reads keep working with the internal token
	if code, _ := e.call("GET", "/internal/approvals/pending", internalH, nil); code == 401 {
		t.Fatal("the internal token must still read")
	}
}
