package main

import (
	"os"
	"strings"
	"testing"
)

// The De' Royale cooperative's emergency rule, run on the cases its officers will see.
func TestCoopEmergencyRule(t *testing.T) {
	raw, err := os.ReadFile("../../specs/rules/deroyale-emergency-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	c, err := ParseRule(raw)
	if err != nil {
		t.Fatal(err)
	}
	a := &App{specsDir: "../../specs", schemas: map[string]map[string]any{}}
	if _, err := a.factsSchema(c.def.FactsSchema); err != nil {
		t.Fatalf("facts schema: %v", err)
	}
	facts := func(months, missed float64, supported bool, cost float64) map[string]any {
		times := 0.0
		if supported {
			times = 1
		}
		return map[string]any{"months_as_member": months, "missed_contributions": missed, "times_supported_last_6_months": times, "emergency_cost_usd": cost}
	}
	cases := []struct {
		name    string
		in      map[string]any
		outcome string
		amount  float64
		reason  string
		human   bool
	}{
		{"member in good standing, small cost", facts(12, 0, false, 15), "approved", 15, "eligible", false},
		{"one missed contribution is allowed", facts(6, 1, false, 20), "approved", 20, "eligible", false},
		{"above the review line goes to an officer", facts(24, 0, false, 25), "approved", 25, "eligible", true},
		{"capped at the programme maximum", facts(24, 0, false, 200), "approved", 30, "eligible", true},
		{"new member", facts(5, 0, false, 15), "denied", 0, "new_member", false},
		{"contributions behind", facts(12, 2, false, 15), "denied", 0, "contributions_behind", false},
		{"supported recently", facts(12, 0, true, 15), "denied", 0, "recently_supported", false},
		{"no cost given", facts(12, 0, false, 0), "denied", 0, "no_cost", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, err := c.Evaluate(tc.in)
			if err != nil {
				t.Fatal(err)
			}
			if out.Outcome != tc.outcome || out.Amount != tc.amount || out.ReasonCode != tc.reason || out.NeedsHuman != tc.human {
				t.Fatalf("got %+v", out)
			}
			if strings.HasPrefix(out.ReasonText, "Not eligible under this programme's published rule") || out.ReasonText == "Eligible under this programme's published rule." {
				t.Fatalf("reason %q has no plain-language text", out.ReasonCode)
			}
		})
	}
}
