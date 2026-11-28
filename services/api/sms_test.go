package main

import (
	"strings"
	"testing"
)

// Naming a case is not enough: the agent must hold that case's access token. A wrong token (another
// case's, or a made-up one) gets exactly the answer an unknown case gets, and is not counted.
func TestSMSRecipientNeedsTheCasesOwnAccessToken(t *testing.T) {
	e := setup(t)
	e.publishRent()
	caseA, hdrA, _ := e.apply(facts(150, 2, 180))
	caseB, hdrB, _ := e.apply(facts(120, 2, 150))
	internal := map[string]string{"Authorization": "Bearer int"}
	ask := func(id, tok string) (int, map[string]any) {
		return e.call("POST", "/internal/sms-recipient", internal, map[string]string{"case_id": id, "access_token": tok})
	}
	if code, out := ask(caseA, hdrA["X-Access-Token"]); code != 200 {
		t.Fatalf("own token: %d %v", code, out)
	}
	_, missing := ask("case_NOPE", hdrA["X-Access-Token"])
	for name, tok := range map[string]string{"another case's token": hdrB["X-Access-Token"], "a made-up token": "nope"} {
		code, out := ask(caseA, tok)
		if code != 404 || out["error"] != missing["error"] {
			t.Fatalf("%s: got %d %v, want the same 404 as an unknown case (%v)", name, code, out, missing)
		}
	}
	if code, _ := ask(caseB, hdrB["X-Access-Token"]); code != 200 {
		t.Fatalf("case B with its own token: %d", code)
	}
}

// The gateway asks the API which number to text for a case: the agent never supplies one.
func TestSMSRecipientResolvesTheCasesOwnNumber(t *testing.T) {
	e := setup(t)
	t.Setenv("SMS_MAX_PER_CASE_PER_DAY", "3")
	e.publishRent()
	caseID, hdr, _ := e.apply(facts(150, 2, 180)) // the helper applies with phone +254700000000
	tok := hdr["X-Access-Token"]
	internal := map[string]string{"Authorization": "Bearer int"}

	code, out := e.call("POST", "/internal/sms-recipient", internal, map[string]string{"case_id": caseID, "access_token": tok})
	e.expect(200, code, out, "resolve")
	if out["to"] != "+254700000000" {
		t.Fatalf("resolved %v, want the case's own number", out["to"])
	}

	// Without the internal token nobody can ask, and an unknown case is a plain 404.
	if code, _ := e.call("POST", "/internal/sms-recipient", nil, map[string]string{"case_id": caseID, "access_token": tok}); code != 401 {
		t.Fatalf("no token: %d", code)
	}
	if code, out := e.call("POST", "/internal/sms-recipient", internal, map[string]string{"case_id": "case_NOPE", "access_token": tok}); code != 404 {
		t.Fatalf("unknown case: %d %v", code, out)
	} else if s, _ := out["error"].(string); strings.Contains(s, "254") {
		t.Fatalf("error leaked a number: %q", s)
	}
	if code, _ := e.call("POST", "/internal/sms-recipient", internal, map[string]string{}); code != 400 {
		t.Fatalf("missing case_id: %d", code)
	}
	if code, _ := e.call("POST", "/internal/sms-recipient", internal, map[string]string{"case_id": caseID}); code != 400 {
		t.Fatalf("missing access_token: %d", code)
	}

	// A case can only be texted so often: the third lookup was allowed (two used so far), the fourth is not.
	e.call("POST", "/internal/sms-recipient", internal, map[string]string{"case_id": caseID, "access_token": tok})
	e.call("POST", "/internal/sms-recipient", internal, map[string]string{"case_id": caseID, "access_token": tok})
	if code, out := e.call("POST", "/internal/sms-recipient", internal, map[string]string{"case_id": caseID, "access_token": tok}); code != 429 {
		t.Fatalf("over the daily cap: %d %v", code, out)
	}
}

func TestSMSMaxPerCasePerDayDefaultsAndRejectsNonsense(t *testing.T) {
	t.Setenv("SMS_MAX_PER_CASE_PER_DAY", "")
	if smsMaxPerCasePerDay() != 5 {
		t.Fatal("default should be 5")
	}
	for _, bad := range []string{"0", "-2", "x", "1.5"} {
		t.Setenv("SMS_MAX_PER_CASE_PER_DAY", bad)
		if smsMaxPerCasePerDay() != 5 {
			t.Fatalf("%q should fall back to 5", bad)
		}
	}
	t.Setenv("SMS_MAX_PER_CASE_PER_DAY", "9")
	if smsMaxPerCasePerDay() != 9 {
		t.Fatal("explicit value ignored")
	}
}
