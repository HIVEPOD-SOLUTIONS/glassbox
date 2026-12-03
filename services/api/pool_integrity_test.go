package main

import (
	"context"
	"testing"
)

func (e *env) donationRows() int {
	e.t.Helper()
	var n int
	if err := e.app.db.QueryRow(context.Background(), `SELECT count(*) FROM donations`).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

// Anyone who can record a donation can make the pool say it holds money it does not. By default
// only the charity's own systems can: the internal token (a payment integration) or an administrator.
func TestDonationGate(t *testing.T) {
	e := setup(t)
	e.publishRent()
	e.app.donationDemo = false
	body := map[string]any{"program": "emergency-rent", "amount": 500, "currency": "USD"}

	for name, hdr := range map[string]map[string]string{
		"anonymous":          nil,
		"a wrong bearer":     {"Authorization": "Bearer nope"},
		"a reviewer":         staffH("stf_rev"),
		"a programme lead":   staffH("stf_lead"),
		"staff token, no id": {"Authorization": "Bearer stf"},
	} {
		code, out := e.call("POST", "/v1/donations", hdr, body)
		e.expect(403, code, out, name+" must not be able to record a donation")
	}
	if n := e.donationRows(); n != 0 {
		t.Fatalf("a refused donation was stored (%d rows)", n)
	}

	// A gift carries the payment provider's own reference, so the same payment is never recorded twice.
	withRef := func(ref string) map[string]any {
		m := map[string]any{}
		for k, v := range body {
			m[k] = v
		}
		m["payment_ref"] = ref
		return m
	}
	code, out := e.call("POST", "/v1/donations", internalH, withRef("pi_gate_000001"))
	e.expect(201, code, out, "the internal token (a payment integration) records a donation")
	code, out = e.call("POST", "/v1/donations", staffH("stf_admin"), withRef("pi_gate_000002"))
	e.expect(201, code, out, "an administrator records a received gift")
	if n := e.donationRows(); n != 2 {
		t.Fatalf("want 2 donations, have %d", n)
	}

	// and demo mode, which is for development only, still lets anyone
	e.app.donationDemo = true
	code, out = e.call("POST", "/v1/donations", nil, body)
	e.expect(201, code, out, "demo mode")
}

// The pool is in dollars: a donation in another currency is recorded for its donor but can never
// be paid out as dollars, and a huge one cannot unlock the "insufficient funds" check.
func TestPoolCountsOnlyDollars(t *testing.T) {
	e := setup(t)
	e.publishRent()
	caseID, _, _ := e.apply(facts(100, 1, 120)) // approved for $120
	reserve := func(key string) (int, map[string]any) {
		return e.call("POST", "/internal/payouts/reserve", internalH, map[string]any{"case_id": caseID, "idempotency_key": key, "rail": "r"})
	}

	code, out := e.call("POST", "/v1/donations", nil, map[string]any{"program": "emergency-rent", "amount": 900000000, "currency": "KES"})
	e.expect(201, code, out, "a KES gift is recorded")
	code, out = reserve("k1")
	e.expect(409, code, out, "KES must not fund a dollar payout")

	// the public figures do not count it either
	_, tr := e.call("GET", "/v1/treasury", nil, nil)
	if d, _ := tr["donated"].(float64); d != 0 {
		t.Fatalf("/v1/treasury counted a non-dollar gift: %v", tr)
	}

	code, out = e.call("POST", "/v1/donations", nil, map[string]any{"program": "emergency-rent", "amount": 120, "currency": "USD"})
	e.expect(201, code, out, "a dollar gift")
	code, out = reserve("k1")
	e.expect(200, code, out, "a dollar gift funds the payout")
}
