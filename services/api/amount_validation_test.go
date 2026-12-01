package main

import "testing"

// A delegation that names treasury.pay with a zero, sub-cent or oversized cap used to turn into 0
// cents (or a wrapped number) and be minted as a token with no limits and no approval or recipient
// checks. Every money amount that enters the system now has to be whole cents in range.
func TestDelegationCapsMustBeRealMoney(t *testing.T) {
	e := setup(t)
	e.publishRent()
	agent := "did:key:z6MkhaXgBZDvotDkL5257faiztiGiC2QtKLGpbnnEGta2doK"
	issue := func(body map[string]any) (int, map[string]any) {
		body["agent_did"] = agent
		return e.call("POST", "/v1/delegations", staffH("stf_admin"), body)
	}
	pay := func(perTx, perPeriod any) map[string]any {
		return map[string]any{"tools": []string{"treasury.pay"}, "per_tx_usd": perTx, "per_period_usd": perPeriod, "period_secs": 604800}
	}

	for name, body := range map[string]map[string]any{
		"no caps at all":          {"tools": []string{"treasury.pay"}},
		"zero per-tx":             pay(0, 5000),
		"zero per-period":         pay(250, 0),
		"sub-cent per-tx":         pay(0.004, 5000),
		"a fraction of a cent":    pay(250.005, 5000),
		"a huge cap":              pay(1e17, 1e17),
		"a cap above the maximum": pay(2e9, 3e9),
		"per-tx above per-period": pay(500, 100),
		"negative":                pay(-5, 5000),
		"treasury.other, no caps": {"tools": []string{"treasury.other"}},
		"mixed with a safe tool":  {"tools": []string{"sms.send", "treasury.pay"}},
	} {
		code, out := issue(body)
		if code != 400 {
			t.Errorf("%s: want 400, got %d %v", name, code, out)
		}
	}

	code, out := issue(pay(250, 5000))
	e.expect(201, code, out, "a proper money delegation")
	code, out = issue(pay(0.01, 0.01))
	e.expect(201, code, out, "the smallest money delegation")
	code, out = issue(map[string]any{"tools": []string{"sms.send"}})
	e.expect(201, code, out, "a tool that moves no money needs no caps")
}

func TestDonationsAndAppealOutcomesMustBeWholeCents(t *testing.T) {
	e := setup(t)
	e.publishRent()
	for _, a := range []float64{1.005, 0.001, 100.005, 1e9 + 1, 1e17} {
		code, out := e.call("POST", "/v1/donations", nil, map[string]any{"program": "emergency-rent", "amount": a, "currency": "USD"})
		if code != 400 {
			t.Errorf("donation of %v: want 400, got %d %v", a, code, out)
		}
	}
	for _, a := range []float64{0.01, 1.01, 19.99, 1e9} {
		code, out := e.call("POST", "/v1/donations", nil, map[string]any{"program": "emergency-rent", "amount": a, "currency": "USD"})
		if code != 201 {
			t.Errorf("donation of %v: want 201, got %d %v", a, code, out)
		}
	}

	// an overturned appeal becomes a signed approval, so the same rule applies
	caseID, hdr, dec := e.apply(facts(400, 2, 100))
	if dec["outcome"] != "denied" {
		t.Fatalf("%v", dec)
	}
	code, ap := e.call("POST", "/v1/applications/"+caseID+"/appeal", hdr, map[string]any{"reason": "My income dropped last week"})
	e.expect(201, code, ap, "appeal")
	for _, a := range []float64{100.005, 0.004, 1e17, -5} {
		code, out := e.call("POST", "/v1/appeals/"+ap["id"].(string)+"/resolve", staffH("stf_rev"), map[string]any{"outcome": "overturned", "amount_usd": a, "reason": "x"})
		if code != 400 {
			t.Errorf("an overturn for %v: want 400, got %d %v", a, code, out)
		}
	}
	code, out := e.call("POST", "/v1/appeals/"+ap["id"].(string)+"/resolve", staffH("stf_rev"), map[string]any{"outcome": "overturned", "amount_usd": 100.01, "reason": "income changed"})
	e.expect(200, code, out, "a whole-cent overturn")
}
