package main

import (
	"strings"
	"testing"
)

// applyWithPhone is e.apply with a phone number of the caller's choosing.
func (e *env) applyWithPhone(phone string, f map[string]any) (caseID string, decision map[string]any) {
	e.t.Helper()
	code, out := e.call("POST", "/v1/applications", nil, map[string]any{"program": "emergency-rent", "channel": "web", "phone": phone, "name": "Test Person", "facts": f})
	e.expect(201, code, out, "create application")
	caseID = out["id"].(string)
	hdr := map[string]string{"X-Access-Token": out["access_token"].(string)}
	code, out = e.call("POST", "/v1/applications/"+caseID+"/confirm", hdr, map[string]any{})
	e.expect(200, code, out, "confirm")
	code, decision = e.call("POST", "/v1/evaluate/"+caseID, hdr, nil)
	e.expect(200, code, decision, "evaluate")
	return
}

func (e *env) repeatOf(caseID string) string {
	e.t.Helper()
	var s string
	e.queryRow(`SELECT COALESCE(repeat_of,'') FROM applications WHERE id='`+caseID+`'`, &s)
	return s
}

func TestSomeoneSupportedRecentlyWhoAppliesAgainIsCheckedByAPerson(t *testing.T) {
	e := setup(t)
	t.Setenv("REPEAT_APPLICANT_DAYS", "90")
	e.publishRent()

	first, d1 := e.applyWithPhone("+254700000000", facts(100, 1, 120))
	if d1["outcome"] != "approved" || d1["needs_human"] != false || e.repeatOf(first) != "" {
		t.Fatalf("a first application is not held back: %v", d1)
	}

	// The same number written differently is the same person.
	second, d2 := e.applyWithPhone("+254 700-000-000", facts(100, 1, 90))
	if d2["outcome"] != "approved" || d2["needs_human"] != true || !strings.Contains(d2["reason_text"].(string), "staff member will check") {
		t.Fatalf("a repeat applicant: %v", d2)
	}
	if e.repeatOf(second) != first {
		t.Fatalf("repeat_of is %q, want %q", e.repeatOf(second), first)
	}
	// Staff see it, in the case list and in the review queue; the applicant's reason does not say how it was noticed.
	found := false
	for _, c := range e.list("/v1/cases", staffH("stf_rev")) {
		if c["case_id"] == second && c["repeat_of"] == first {
			found = true
		}
	}
	if !found {
		t.Fatal("the case list does not show repeat_of")
	}
	queued := false
	for _, q := range e.list("/v1/review-queue", staffH("stf_rev")) {
		if q["case_id"] == second && q["repeat_of"] == first {
			queued = true
		}
	}
	if !queued {
		t.Fatal("the review queue does not show the repeat")
	}
	if strings.Contains(d2["reason_text"].(string), first) {
		t.Fatal("the applicant is told which earlier case matched")
	}

	// A different number is a different person as far as this check can tell.
	other, d3 := e.applyWithPhone("+254711111111", facts(100, 1, 80))
	if d3["needs_human"] != false || e.repeatOf(other) != "" {
		t.Fatalf("a different person: %v", d3)
	}
}

func TestOnlyApprovedRecentCasesCount(t *testing.T) {
	e := setup(t)
	t.Setenv("REPEAT_APPLICANT_DAYS", "90")
	e.publishRent()

	// A declined application is not support.
	_, d := e.applyWithPhone("+254700000000", facts(900, 1, 120))
	if d["outcome"] != "denied" {
		t.Fatalf("setup: %v", d)
	}
	_, d = e.applyWithPhone("+254700000000", facts(100, 1, 120))
	if d["needs_human"] != false {
		t.Fatalf("a declined case made the next one a repeat: %v", d)
	}

	// Support older than the window does not count either.
	e.sql(`UPDATE decisions SET decided_at = now() - interval '100 days'`)
	_, d = e.applyWithPhone("+254700000000", facts(100, 1, 120))
	if d["needs_human"] != false {
		t.Fatalf("an old case counted: %v", d)
	}
}

func TestTheRepeatCheckCanBeTurnedOff(t *testing.T) {
	e := setup(t)
	e.publishRent()
	t.Setenv("REPEAT_APPLICANT_DAYS", "0")
	e.applyWithPhone("+254700000000", facts(100, 1, 120))
	_, d := e.applyWithPhone("+254700000000", facts(100, 1, 120))
	if d["needs_human"] != false {
		t.Fatalf("the check ran while off: %v", d)
	}
}

func TestPhoneNumbersAreKeptOnlyAsAKeyedHash(t *testing.T) {
	e := setup(t)
	e.publishRent()
	id, _ := e.applyWithPhone("+254700000000", facts(100, 1, 120))
	var h string
	e.queryRow(`SELECT r.phone_hash FROM recipients r JOIN applications ap ON ap.recipient_id=r.id WHERE ap.id='`+id+`'`, &h)
	if len(h) != 64 || strings.Contains(h, "254700000000") {
		t.Fatalf("phone_hash %q", h)
	}
	if normalizePhone(" +254 (700) 000-000 ") != "+254700000000" || normalizePhone("0700 000 000") != "0700000000" {
		t.Fatal("phone normalisation")
	}
}
