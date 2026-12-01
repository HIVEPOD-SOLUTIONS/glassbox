package main

import (
	"encoding/base64"
	"strings"
	"testing"
)

// approvedCase makes a funded, approved case (phone +254700000000) and returns its id and the
// amount of the approval in USD.
func (e *env) approvedCase() (string, float64) {
	e.t.Helper()
	e.publishRent()
	caseID, hdr := e.applyWith(nil)
	e.decide(caseID, hdr)
	code, don := e.call("POST", "/v1/donations", nil, map[string]any{"program": "emergency-rent", "amount": 5000, "currency": "USD"})
	e.expect(201, code, don, "donation")
	code, pc := e.call("POST", "/internal/payout-context", internalH, map[string]any{"case_id": caseID, "token_hash": "none"})
	e.expect(200, code, pc, "payout-context")
	return caseID, pc["approval"].(map[string]any)["amount_usd"].(float64)
}

func TestMobileRecipientRevealsOnlyToTheGatewayAndMatchesTheCommitment(t *testing.T) {
	e := setup(t)
	e.publishRent()
	caseID, hdr := e.applyWith(nil)
	path := "/internal/payouts/mobile-recipient?case_id=" + caseID
	for name, h := range map[string]map[string]string{"none": nil, "staff": staffH("stf_admin"), "applicant": hdr, "wrong": {"Authorization": "Bearer nope"}} {
		if code, out := e.call("GET", path, h, nil); code != 401 {
			t.Fatalf("%s: want 401 got %d %v", name, code, out)
		}
	}
	if code, out := e.call("GET", path, internalH, nil); code != 404 {
		t.Fatalf("before approval: want 404 got %d %v", code, out)
	}
	if code, _ := e.call("GET", "/internal/payouts/mobile-recipient", internalH, nil); code != 400 {
		t.Fatalf("missing case_id: %d", code)
	}
	e.decide(caseID, hdr)
	com := e.approvalCommitment(caseID)
	code, rec := e.call("GET", path, internalH, nil)
	e.expect(200, code, rec, "mobile-recipient")
	if rec["phone"] != "+254700000000" || rec["name"] != "Test Person" {
		t.Fatalf("recipient: %v", rec)
	}
	salt, err := base64.StdEncoding.DecodeString(rec["salt"].(string))
	if err != nil || len(salt) != 32 {
		t.Fatalf("salt: %v", err)
	}
	// The gateway recomputes sha256(salt || recipient || case_id) exactly as the ME rail does.
	if got := sha(string(salt), rec["commitment_input"].(string), caseID); got != com || rec["commitment_input"] != rec["recipient_id"] {
		t.Fatalf("commitment %s vs recomputed %s", com, got)
	}
}

func TestMobileRecipientUsesPayoutAddressWhenSetAndClosesAfterSent(t *testing.T) {
	e := setup(t)
	e.publishRent()
	addr := testAddr
	caseID, hdr := e.applyWith(&addr)
	e.decide(caseID, hdr)
	code, rec := e.call("GET", "/internal/payouts/mobile-recipient?case_id="+caseID, internalH, nil)
	e.expect(200, code, rec, "mobile-recipient")
	if rec["commitment_input"] != addr {
		t.Fatalf("a payout address is the commitment's middle input: %v", rec)
	}
	code, don := e.call("POST", "/v1/donations", nil, map[string]any{"program": "emergency-rent", "amount": 500, "currency": "USD"})
	e.expect(201, code, don, "donation")
	code, r1 := e.call("POST", "/internal/payouts/reserve", internalH, map[string]any{"case_id": caseID, "idempotency_key": "k", "rail": "mpesa"})
	e.expect(200, code, r1, "reserve")
	if code, out := e.call("GET", "/internal/payouts/mobile-recipient?case_id="+caseID, internalH, nil); code != 200 {
		t.Fatalf("a pending payout still needs the recipient: %d %v", code, out)
	}
	pid := r1["payout_id"].(string)
	code, out := e.call("POST", "/internal/payouts/"+pid+"/complete", internalH, map[string]any{"status": "sent", "tx_ref": "R1"})
	e.expect(409, code, out, "a mobile-money payout cannot be completed before the provider confirms it")
	code, out = e.call("POST", "/internal/payouts/"+pid+"/provider/begin", internalH, map[string]any{"provider": "mpesa", "amount_local_minor": 2590000, "currency": "KES", "fx_rate": "129.5"})
	e.expect(200, code, out, "begin")
	code, out = e.call("POST", "/internal/payouts/"+pid+"/provider/update", internalH, map[string]any{"attempt": 1, "state": "confirmed", "provider_ref": "R1"})
	e.expect(200, code, out, "the provider confirms")
	code, out = e.call("POST", "/internal/payouts/"+pid+"/complete", internalH, map[string]any{"status": "sent", "tx_ref": "R1"})
	e.expect(200, code, out, "complete")
	if code, out := e.call("GET", "/internal/payouts/mobile-recipient?case_id="+caseID, internalH, nil); code != 404 {
		t.Fatalf("after sent: want 404 got %d %v", code, out)
	}
}

func TestDailyCapIsEnforcedAtReserveAcrossRails(t *testing.T) {
	e := setup(t)
	caseID, usd := e.approvedCase()
	c := int64(usd * 100)
	// A cap below the approval refuses and leaves no row, so the approval is still spendable.
	code, out := e.call("POST", "/internal/payouts/reserve", internalH, map[string]any{"case_id": caseID, "idempotency_key": "k", "rail": "mpesa", "daily_cap_cents": c - 1})
	e.expect(409, code, out, "over the cap")
	if !strings.Contains(out["error"].(string), "daily payout cap") || e.count(`SELECT count(*) FROM payouts`) != 0 {
		t.Fatalf("%v", out)
	}
	code, out = e.call("POST", "/internal/payouts/reserve", internalH, map[string]any{"case_id": caseID, "idempotency_key": "k", "rail": "mpesa", "daily_cap_cents": c})
	e.expect(200, code, out, "at the cap")
	// A second case cannot fit under the same cap while the first is pending.
	e2, hdr2 := e.applyWith(nil)
	e.decide(e2, hdr2)
	code, out = e.call("POST", "/internal/payouts/reserve", internalH, map[string]any{"case_id": e2, "idempotency_key": "k2", "rail": "paystack", "daily_cap_cents": c})
	e.expect(409, code, out, "second payout over the cap")
	code, tot := e.call("GET", "/internal/payouts/daily-total", internalH, nil)
	e.expect(200, code, tot, "daily-total")
	if int64(tot["total_cents"].(float64)) != c {
		t.Fatalf("total: %v", tot)
	}
	code, tot = e.call("GET", "/internal/payouts/daily-total?exclude="+out0(e, caseID), internalH, nil)
	if int64(tot["total_cents"].(float64)) != 0 {
		t.Fatalf("excluding the payout: %v", tot)
	}
	// Without a cap nothing changes.
	code, out = e.call("POST", "/internal/payouts/reserve", internalH, map[string]any{"case_id": e2, "idempotency_key": "k2", "rail": "paystack"})
	e.expect(200, code, out, "no cap")
}

func out0(e *env, caseID string) string {
	var id string
	e.app.db.QueryRow(ctxBG(), `SELECT p.id FROM payouts p JOIN decisions d ON d.id=p.decision_id WHERE d.application_id=$1`, caseID).Scan(&id)
	return id
}

func TestProviderStateMachinePersistence(t *testing.T) {
	e := setup(t)
	caseID, usd := e.approvedCase()
	code, r1 := e.call("POST", "/internal/payouts/reserve", internalH, map[string]any{"case_id": caseID, "idempotency_key": "k", "rail": "mpesa"})
	e.expect(200, code, r1, "reserve")
	pid := r1["payout_id"].(string)
	begin := func() map[string]any {
		code, out := e.call("POST", "/internal/payouts/"+pid+"/provider/begin", internalH, map[string]any{"provider": "mpesa", "amount_local_minor": 259000, "currency": "KES", "fx_rate": "129.50", "fx_as_of": "2026-11-27T00:00:00Z"})
		e.expect(200, code, out, "begin")
		return out
	}
	update := func(attempt int, body map[string]any) (int, map[string]any) {
		body["attempt"] = attempt
		return e.call("POST", "/internal/payouts/"+pid+"/provider/update", internalH, body)
	}
	b1 := begin()
	if b1["existing"] != false || b1["event"].(map[string]any)["state"] != "initiated" || b1["event"].(map[string]any)["case_id"] != caseID {
		t.Fatalf("%v", b1)
	}
	// One request per payout: a second begin returns the open one.
	if b := begin(); b["existing"] != true || b["event"].(map[string]any)["attempt"].(float64) != 1 {
		t.Fatalf("second begin must not open another request: %v", b)
	}
	// Bad requests.
	if code, _ := e.call("POST", "/internal/payouts/"+pid+"/provider/begin", internalH, map[string]any{"provider": "mpesa"}); code != 400 {
		t.Fatalf("begin without an amount: %d", code)
	}
	if code, _ := update(1, map[string]any{"state": "bogus"}); code != 400 {
		t.Fatalf("bad state: %d", code)
	}
	if code, _ := update(9, map[string]any{"state": "pending"}); code != 404 {
		t.Fatalf("unknown attempt: %d", code)
	}
	code, u := update(1, map[string]any{"state": "initiated", "wire_ref": "gb-wire-1"})
	e.expect(200, code, u, "wire ref")
	code, u = update(1, map[string]any{"state": "pending", "provider_ref": "RCP1", "raw_status": "accepted", "polled": true})
	e.expect(200, code, u, "pending")
	ev := u["event"].(map[string]any)
	if u["changed"] != true || ev["state"] != "pending" || ev["poll_count"].(float64) != 1 || ev["last_polled_at"] == nil || ev["wire_ref"] != "gb-wire-1" {
		t.Fatalf("%v", u)
	}
	// Lookup by our reference and by the provider's; unknown references are 404.
	for _, q := range []string{"wire_ref=gb-wire-1", "provider_ref=RCP1"} {
		if code, out := e.call("GET", "/internal/payouts/provider-lookup?provider=mpesa&"+q, internalH, nil); code != 200 || out["payout_id"] != pid {
			t.Fatalf("lookup %s: %d %v", q, code, out)
		}
	}
	if code, _ := e.call("GET", "/internal/payouts/provider-lookup?provider=mpesa&wire_ref=nope", internalH, nil); code != 404 {
		t.Fatalf("unknown reference: %d", code)
	}
	if code, _ := e.call("GET", "/internal/payouts/provider-lookup?provider=paystack&wire_ref=gb-wire-1", internalH, nil); code != 404 {
		t.Fatalf("another provider's namespace: %d", code)
	}
	if open := e.list("/internal/payouts/provider-open", internalH); len(open) != 1 || open[0]["recipient_commitment"] == "" || open[0]["amount_usd"].(float64) != usd {
		t.Fatalf("open: %v", open)
	}
	// unknown -> pending is allowed (a status query resolves it); two confirmers race: exactly one changes it.
	code, u = update(1, map[string]any{"state": "unknown"})
	e.expect(200, code, u, "unknown")
	code, u = update(1, map[string]any{"state": "confirmed", "provider_ref": "RCP1"})
	if u["changed"] != true {
		t.Fatalf("first confirm: %v", u)
	}
	code, u = update(1, map[string]any{"state": "confirmed"})
	if u["changed"] != false || code != 200 {
		t.Fatalf("second confirm must report no change: %v", u)
	}
	// A terminal state is final: a contradicting answer sets the conflict flag and changes nothing else.
	code, u = update(1, map[string]any{"state": "failed", "reason": "late failure", "provider_ref": "OTHER"})
	ev = u["event"].(map[string]any)
	if ev["state"] != "confirmed" || ev["conflict"] != true || ev["provider_ref"] != "RCP1" || ev["reason"] != nil && ev["reason"] != "" {
		t.Fatalf("terminal state moved: %v", u)
	}
	// The log index can still be stored (a restart after appending payout.sent), and the row stays listed until the payout completes.
	code, u = update(1, map[string]any{"state": "confirmed", "log_index": 42})
	if u["event"].(map[string]any)["log_index"].(float64) != 42 {
		t.Fatalf("%v", u)
	}
	if open := e.list("/internal/payouts/provider-open", internalH); len(open) != 1 || open[0]["state"] != "confirmed" {
		t.Fatalf("a confirmed request whose payout is not complete stays on the worker's list: %v", open)
	}
	code, out := e.call("POST", "/internal/payouts/"+pid+"/complete", internalH, map[string]any{"status": "sent", "tx_ref": "RCP1", "log_index": 42})
	e.expect(200, code, out, "complete")
	if open := e.list("/internal/payouts/provider-open", internalH); len(open) != 0 {
		t.Fatalf("settled: %v", open)
	}
	if code, _ := e.call("POST", "/internal/payouts/"+pid+"/provider/begin", internalH, map[string]any{"provider": "mpesa", "amount_local_minor": 1, "currency": "KES"}); code != 409 {
		t.Fatalf("no request on a payout already sent: %d", code)
	}
}

func TestFailedAttemptOpensANewAttemptWithItsOwnReference(t *testing.T) {
	e := setup(t)
	caseID, _ := e.approvedCase()
	code, r1 := e.call("POST", "/internal/payouts/reserve", internalH, map[string]any{"case_id": caseID, "idempotency_key": "k", "rail": "paystack"})
	e.expect(200, code, r1, "reserve")
	pid := r1["payout_id"].(string)
	body := map[string]any{"provider": "paystack", "amount_local_minor": 30500, "currency": "GHS"}
	code, b1 := e.call("POST", "/internal/payouts/"+pid+"/provider/begin", internalH, body)
	e.expect(200, code, b1, "begin 1")
	code, u := e.call("POST", "/internal/payouts/"+pid+"/provider/update", internalH, map[string]any{"attempt": 1, "state": "initiated", "wire_ref": "ref-1"})
	e.expect(200, code, u, "wire")
	code, u = e.call("POST", "/internal/payouts/"+pid+"/provider/update", internalH, map[string]any{"attempt": 1, "state": "failed", "reason": "insufficient funds"})
	e.expect(200, code, u, "failed")
	code, out := e.call("POST", "/internal/payouts/"+pid+"/complete", internalH, map[string]any{"status": "failed", "reason": "insufficient funds"})
	e.expect(200, code, out, "complete failed")
	// reserve re-arms the failed payout; begin opens attempt 2.
	code, r2 := e.call("POST", "/internal/payouts/reserve", internalH, map[string]any{"case_id": caseID, "idempotency_key": "k", "rail": "paystack"})
	e.expect(200, code, r2, "re-arm")
	if r2["payout_id"] != pid || r2["status"] != "pending" {
		t.Fatalf("%v", r2)
	}
	code, b2 := e.call("POST", "/internal/payouts/"+pid+"/provider/begin", internalH, body)
	e.expect(200, code, b2, "begin 2")
	if b2["existing"] != false || b2["event"].(map[string]any)["attempt"].(float64) != 2 {
		t.Fatalf("%v", b2)
	}
	code, u = e.call("POST", "/internal/payouts/"+pid+"/provider/update", internalH, map[string]any{"attempt": 2, "state": "initiated", "wire_ref": "ref-2"})
	e.expect(200, code, u, "wire 2")
	// A reference is unique per provider.
	code, u = e.call("POST", "/internal/payouts/"+pid+"/provider/update", internalH, map[string]any{"attempt": 2, "state": "initiated", "wire_ref": "ref-1"})
	if code == 200 {
		t.Fatalf("a reference was reused: %v", u)
	}
}

func TestProviderEventsHoldNoPersonalData(t *testing.T) {
	e := setup(t)
	caseID, _ := e.approvedCase()
	code, r1 := e.call("POST", "/internal/payouts/reserve", internalH, map[string]any{"case_id": caseID, "idempotency_key": "k", "rail": "mpesa"})
	e.expect(200, code, r1, "reserve")
	pid := r1["payout_id"].(string)
	e.call("POST", "/internal/payouts/"+pid+"/provider/begin", internalH, map[string]any{"provider": "mpesa", "amount_local_minor": 259000, "currency": "KES"})
	e.call("POST", "/internal/payouts/"+pid+"/provider/update", internalH, map[string]any{"attempt": 1, "state": "pending", "provider_ref": "RCP1", "raw_status": "accepted"})
	var row string
	if err := e.app.db.QueryRow(ctxBG(), `SELECT t::text FROM payout_provider_events t`).Scan(&row); err != nil {
		t.Fatal(err)
	}
	for _, pii := range []string{"254700000000", "700000000", "Test Person"} {
		if strings.Contains(row, pii) {
			t.Fatalf("provider event holds personal data: %s", row)
		}
	}
}
