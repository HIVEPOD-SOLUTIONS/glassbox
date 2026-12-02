package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestCaseActivityShowsAttemptsAndMessagesWithoutPersonalData(t *testing.T) {
	e := setup(t)
	e.publishRent()
	e.donateUSD(1000)
	id, hdr := e.applyWithAmount(nil, 40)
	// before any decision there is no payout and no message
	code, out := e.call("GET", "/v1/cases/"+id+"/activity", staffH("stf_rev"), nil)
	e.expect(200, code, out, "activity before a payout")
	if out["payout"] != nil || len(out["attempts"].([]any)) != 0 {
		t.Fatalf("no payout yet: %v", out)
	}
	if m := out["messages"].(map[string]any); m["total"] != float64(0) || m["last_at"] != nil {
		t.Fatalf("no messages yet: %v", m)
	}

	e.decide(id, hdr)
	code, r1 := e.reserve(id, "k", "mobile-money")
	e.expect(200, code, r1, "reserve")
	pid := r1["payout_id"].(string)
	ctx := context.Background()
	// two provider attempts (the first failed, the second is unknown and contradicted) and three texts, one old
	for _, q := range []string{
		`INSERT INTO payout_provider_events (id, charity_id, payout_id, attempt, provider, state, raw_status, reason, amount_local_minor, currency, fx_rate, fx_as_of, poll_count)
		 VALUES ('ev1','charity_demo','` + pid + `',1,'mpesa','failed','insufficient_funds','the provider has no funds',518000,'KES','129.50','2026-12-01T00:00:00Z',2)`,
		`INSERT INTO payout_provider_events (id, charity_id, payout_id, attempt, provider, state, provider_ref, amount_local_minor, currency, fx_rate, conflict, poll_count)
		 VALUES ('ev2','charity_demo','` + pid + `',2,'mpesa','unknown','RCPT123',518000,'KES','129.50',true,5)`,
		`INSERT INTO sms_sends (id, charity_id, application_id) VALUES ('s1','charity_demo','` + id + `'), ('s2','charity_demo','` + id + `')`,
		`INSERT INTO sms_sends (id, charity_id, application_id, at) VALUES ('s3','charity_demo','` + id + `', now() - interval '3 days')`,
	} {
		if _, err := e.app.db.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	code, out = e.call("GET", "/v1/cases/"+id+"/activity", staffH("stf_rev"), nil)
	e.expect(200, code, out, "activity")
	p := out["payout"].(map[string]any)
	if p["id"] != pid || p["status"] != "pending" || p["rail"] != "mobile-money" || p["amount_usd"] != 40.0 {
		t.Fatalf("payout: %v", p)
	}
	at := out["attempts"].([]any)
	if len(at) != 2 {
		t.Fatalf("attempts: %v", at)
	}
	a1, a2 := at[0].(map[string]any), at[1].(map[string]any)
	if a1["attempt"] != float64(1) || a1["state"] != "failed" || a1["amount_local_minor"] != float64(518000) || a1["currency"] != "KES" || a1["fx_rate"] != "129.50" || a1["reason"] != "the provider has no funds" {
		t.Fatalf("first attempt: %v", a1)
	}
	if a2["state"] != "unknown" || a2["conflict"] != true || a2["provider_ref"] != "RCPT123" || a2["polls"] != float64(5) {
		t.Fatalf("second attempt: %v", a2)
	}
	if m := out["messages"].(map[string]any); m["total"] != float64(3) || m["last_24h"] != float64(2) || m["last_at"] == nil {
		t.Fatalf("messages: %v", m)
	}
	// nothing personal: the case was made with a phone and a name, and neither may appear
	body, _ := json.Marshal(out)
	for _, secret := range []string{"+254700000000", "Test Person"} {
		if strings.Contains(string(body), secret) {
			t.Fatalf("the activity leaked %q: %s", secret, body)
		}
	}

	code, out = e.call("GET", "/v1/cases/case_nonexistent/activity", staffH("stf_rev"), nil)
	e.expect(404, code, out, "unknown case")
	code, out = e.call("GET", "/v1/cases/"+id+"/activity", nil, nil)
	if code != 401 {
		t.Fatalf("staff only: %d %v", code, out)
	}
}
