package main

import (
	"os"
	"strings"
	"testing"
)

// De' Royale's member-loan rule, taken from the society's "Qualification for Obtained Loans", run on the cases its
// officers will see. Naira is converted at N1,500 = $1.
func TestCoopLoanRule(t *testing.T) {
	raw, err := os.ReadFile("../../specs/rules/deroyale-loan-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	c, err := ParseRule(raw)
	if err != nil {
		t.Fatal(err)
	}
	a := &App{specsDir: "../../specs", schemas: map[string]map[string]any{}}
	schema, err := a.factsSchema(c.def.FactsSchema)
	if err != nil {
		t.Fatalf("facts schema: %v", err)
	}
	facts := func(weeks, months, shares, guarantor, savings, requested float64) map[string]any {
		return map[string]any{
			"unbroken_weekly_savings_weeks": weeks, "unbroken_monthly_savings_months": months,
			"has_shares_account": shares, "guarantor_form_completed": guarantor,
			"savings_balance_naira": savings, "loan_requested_naira": requested,
		}
	}
	cases := []struct {
		name    string
		in      map[string]any
		outcome string
		amount  float64
		reason  string
	}{
		{"weekly member, N30,000 within 3x savings", facts(12, 0, 1, 1, 20000, 30000), "approved", 20, "eligible"},
		{"weekly member limited to 3x savings", facts(20, 0, 1, 1, 10000, 50000), "approved", 20, "eligible"},
		{"monthly member, N15,000 within 2x savings", facts(0, 6, 0, 1, 10000, 15000), "approved", 10, "eligible"},
		{"monthly member limited to 2x savings", facts(0, 8, 0, 1, 10000, 50000), "approved", 13.33, "eligible"},
		{"N100,000 loan is the programme maximum", facts(30, 0, 1, 1, 50000, 100000), "approved", 66.67, "eligible"},
		{"weekly member under 12 weeks", facts(11, 0, 1, 1, 20000, 30000), "denied", 0, "savings_too_short"},
		{"monthly member under 6 months", facts(0, 5, 0, 1, 20000, 30000), "denied", 0, "savings_too_short"},
		{"weekly member without a shares account", facts(12, 0, 0, 1, 20000, 30000), "denied", 0, "no_shares_account"},
		{"no guarantor form", facts(12, 0, 1, 0, 20000, 30000), "denied", 0, "no_guarantor"},
		{"no savings", facts(12, 0, 1, 1, 0, 30000), "denied", 0, "no_savings"},
		{"no amount asked for", facts(12, 0, 1, 1, 20000, 0), "denied", 0, "no_loan_amount"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := ValidateFacts(schema, tc.in); err != nil {
				t.Fatalf("facts: %v", err)
			}
			out, err := c.Evaluate(tc.in)
			if err != nil {
				t.Fatal(err)
			}
			if out.Outcome != tc.outcome || out.Amount != tc.amount || out.ReasonCode != tc.reason {
				t.Fatalf("got %+v", out)
			}
			// Every loan needs an officer to check the passbook and the guarantor form before payment.
			if out.Outcome == "approved" && !out.NeedsHuman {
				t.Fatal("an approved loan must go to an officer")
			}
			if strings.HasPrefix(out.ReasonText, "Not eligible under this programme's published rule") || out.ReasonText == "Eligible under this programme's published rule." {
				t.Fatalf("reason %q has no plain-language text", out.ReasonCode)
			}
		})
	}
	if err := ValidateFacts(schema, facts(12, 0, 2, 1, 20000, 30000)); err == nil {
		t.Fatal("has_shares_account must be 0 or 1")
	}
}

// Version 2 of the emergency rule closes that programme: every application is refused with a pointer to the loans.
func TestCoopEmergencyClosed(t *testing.T) {
	raw, err := os.ReadFile("../../specs/rules/deroyale-emergency-v2.json")
	if err != nil {
		t.Fatal(err)
	}
	c, err := ParseRule(raw)
	if err != nil {
		t.Fatal(err)
	}
	out, err := c.Evaluate(map[string]any{"months_as_member": 24.0, "missed_contributions": 0.0, "times_supported_last_6_months": 0.0, "emergency_cost_usd": 15.0})
	if err != nil {
		t.Fatal(err)
	}
	if out.Outcome != "denied" || out.ReasonCode != "closed" || !strings.Contains(out.ReasonText, "member loans") {
		t.Fatalf("got %+v", out)
	}
}
