package main

import (
	"bytes"
	"encoding/json"
	"os"
	"testing"
)

func loadRent(t *testing.T) *compiled {
	t.Helper()
	raw, err := os.ReadFile("../../specs/rules/emergency-rent-v3.json")
	if err != nil {
		t.Fatal(err)
	}
	c, err := ParseRule(raw)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestRentRuleMatchesSpecExamples(t *testing.T) {
	c := loadRent(t)
	facts := func(income, months, arrears float64) map[string]any {
		return map[string]any{"monthly_income_usd": income, "arrears_months": months, "arrears_usd": arrears, "household_size": 3.0}
	}
	cases := []struct {
		name    string
		in      map[string]any
		outcome string
		amount  float64
		reason  string
		human   bool
	}{
		{"approved under review threshold", facts(150, 2, 180), "approved", 180, "eligible", false},
		{"capped at 250 and reviewed", facts(150, 3, 900), "approved", 250, "eligible", true},
		{"exactly 200 is not reviewed", facts(150, 1, 200), "approved", 200, "eligible", false},
		{"income too high", facts(300, 2, 180), "denied", 0, "income_too_high", false},
		{"no arrears", facts(100, 0, 0), "denied", 0, "no_arrears", false},
		{"first matching reason wins deterministically", facts(500, 0, 0), "denied", 0, "income_too_high", false},
	}
	for _, tc := range cases {
		got, err := c.Evaluate(tc.in)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if got.Outcome != tc.outcome || got.Amount != tc.amount || got.ReasonCode != tc.reason || got.NeedsHuman != tc.human {
			t.Errorf("%s: got %+v", tc.name, got)
		}
		if got.RuleVersion != "emergency-rent@3" || got.FactsHash == "" {
			t.Errorf("%s: bad provenance %+v", tc.name, got)
		}
	}
}

func TestEvaluateIsDeterministic(t *testing.T) {
	c := loadRent(t)
	f := map[string]any{"monthly_income_usd": 100.0, "arrears_months": 1.0, "arrears_usd": 120.5, "household_size": 2.0}
	a, _ := c.Evaluate(f)
	b, _ := c.Evaluate(f)
	if a != b {
		t.Fatalf("non-deterministic: %+v vs %+v", a, b)
	}
}

func TestParseRuleRejectsBadRules(t *testing.T) {
	good := map[string]any{
		"rule_id": "r", "version": 1, "facts_schema": "x", "eligible": "true", "amount": "10.0",
		"human_review_above_usd": 100, "effective_from": "2026-12-01T00:00:00Z",
	}
	with := func(k string, v any) []byte {
		m := map[string]any{}
		for a, b := range good {
			m[a] = b
		}
		m[k] = v
		raw, _ := json.Marshal(m)
		return raw
	}
	for name, raw := range map[string][]byte{
		"syntax error":       with("eligible", "facts.x <"),
		"wrong type":         with("eligible", "1 + 1"),
		"unknown field":      with("amout", "oops"),
		"bad reason":         with("reasons", map[string]string{"a": "1 + 1"}),
		"undeclared var":     with("amount", "secret + 1.0"),
		"bad effective_from": with("effective_from", "tomorrow"),
	} {
		if _, err := ParseRule(raw); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := ParseRule(with("version", 1)); err != nil {
		t.Errorf("good rule rejected: %v", err)
	}
}

func TestValidateFacts(t *testing.T) {
	raw, _ := os.ReadFile("../../specs/facts/rent-v1.json")
	var schema map[string]any
	json.Unmarshal(raw, &schema)
	ok := map[string]any{"monthly_income_usd": 100.0, "arrears_months": 2.0, "arrears_usd": 50.0, "household_size": 1.0}
	if err := ValidateFacts(schema, ok); err != nil {
		t.Fatal(err)
	}
	for name, mutate := range map[string]func(m map[string]any){
		"missing":      func(m map[string]any) { delete(m, "household_size") },
		"extra":        func(m map[string]any) { m["is_admin"] = true },
		"negative":     func(m map[string]any) { m["monthly_income_usd"] = -1.0 },
		"fractional":   func(m map[string]any) { m["arrears_months"] = 1.5 },
		"wrong type":   func(m map[string]any) { m["arrears_usd"] = "50" },
		"zero persons": func(m map[string]any) { m["household_size"] = 0.0 },
	} {
		m := map[string]any{}
		for k, v := range ok {
			m[k] = v
		}
		mutate(m)
		if ValidateFacts(schema, m) == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// An amount above what the system can pay would be signed into an approval that no payout path can
// ever honour; the rule evaluation refuses it up front.
func TestEvaluateRefusesAnAmountAboveTheMaximum(t *testing.T) {
	raw, err := os.ReadFile("../../specs/rules/emergency-rent-v3.json")
	if err != nil {
		t.Fatal(err)
	}
	raw = bytes.Replace(raw, []byte("facts.arrears_usd < 250.0 ? facts.arrears_usd : 250.0"), []byte("facts.arrears_usd * 1000000.0"), 1)
	// The rule's own ceiling (max_award_usd) would cap this amount; this test is about the system-wide maximum.
	raw = bytes.Replace(raw, []byte("  \"max_award_usd\": 250,\n"), nil, 1)
	c, err := ParseRule(raw)
	if err != nil {
		t.Fatal(err)
	}
	facts := map[string]any{"monthly_income_usd": 150.0, "arrears_months": 2.0, "arrears_usd": 5e6, "household_size": 3.0}
	if got, err := c.Evaluate(facts); err == nil {
		t.Fatalf("expected an error, got %+v", got)
	}
	facts["arrears_usd"] = 180.0
	if got, err := c.Evaluate(facts); err != nil || got.Amount != 180e6 {
		t.Fatalf("a large but payable amount must pass: %+v %v", got, err)
	}
}
