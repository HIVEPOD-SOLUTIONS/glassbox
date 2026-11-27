package main

import (
	"strings"
	"testing"
)

// The gateway asks the API which number to text for a case: the agent never supplies one.
func TestSMSRecipientResolvesTheCasesOwnNumber(t *testing.T) {
	e := setup(t)
	t.Setenv("SMS_MAX_PER_CASE_PER_DAY", "3")
	e.publishRent()
	caseID, _, _ := e.apply(facts(150, 2, 180)) // the helper applies with phone +254700000000
	internal := map[string]string{"Authorization": "Bearer int"}

	code, out := e.call("POST", "/internal/sms-recipient", internal, map[string]string{"case_id": caseID})
	e.expect(200, code, out, "resolve")
	if out["to"] != "+254700000000" {
		t.Fatalf("resolved %v, want the case's own number", out["to"])
	}

	// Without the internal token nobody can ask, and an unknown case is a plain 404.
	if code, _ := e.call("POST", "/internal/sms-recipient", nil, map[string]string{"case_id": caseID}); code != 401 {
		t.Fatalf("no token: %d", code)
	}
	if code, out := e.call("POST", "/internal/sms-recipient", internal, map[string]string{"case_id": "case_NOPE"}); code != 404 {
		t.Fatalf("unknown case: %d %v", code, out)
	} else if s, _ := out["error"].(string); strings.Contains(s, "254") {
		t.Fatalf("error leaked a number: %q", s)
	}
	if code, _ := e.call("POST", "/internal/sms-recipient", internal, map[string]string{}); code != 400 {
		t.Fatalf("missing case_id: %d", code)
	}

	// A case can only be texted so often: the third lookup was allowed (two used so far), the fourth is not.
	e.call("POST", "/internal/sms-recipient", internal, map[string]string{"case_id": caseID})
	e.call("POST", "/internal/sms-recipient", internal, map[string]string{"case_id": caseID})
	if code, out := e.call("POST", "/internal/sms-recipient", internal, map[string]string{"case_id": caseID}); code != 429 {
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
