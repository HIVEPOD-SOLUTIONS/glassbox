package main

import (
	"context"
	"testing"
)

// A decision's amount is stored exactly. `NULLIF($6,0)` made Postgres read the parameter as an integer, so
// $225.75 was kept as a whole number: the dashboard showed the wrong amount, and a staff review (which
// reloads the decision from the database) logged and signed the truncated figure, paying the applicant
// something other than what the rule awarded.
func TestDecisionAmountsKeepTheirCents(t *testing.T) {
	e := setup(t)
	e.publishRent()
	e.donateUSD(5000)
	storedAmount := func(caseID string) string {
		var s string
		if err := e.app.db.QueryRow(context.Background(), `SELECT amount::text FROM decisions WHERE application_id=$1`, caseID).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}

	// under the review threshold: stored as decided
	id1, _, dec1 := e.apply(facts(100, 2, 180.5))
	if dec1["amount"] != 180.5 || storedAmount(id1) != "180.5" {
		t.Fatalf("decided %v, stored %s", dec1["amount"], storedAmount(id1))
	}
	id2, _, _ := e.apply(facts(100, 1, 1.01))
	if got := storedAmount(id2); got != "1.01" {
		t.Fatalf("stored %s, want 1.01", got)
	}

	// over the threshold: the review reloads the stored amount and signs it
	id3, _, dec3 := e.apply(facts(100, 3, 225.75))
	if dec3["amount"] != 225.75 || dec3["needs_human"] != true || storedAmount(id3) != "225.75" {
		t.Fatalf("decided %v, stored %s", dec3["amount"], storedAmount(id3))
	}
	code, out := e.call("POST", "/v1/decisions/"+dec3["id"].(string)+"/review", staffH("stf_rev"), map[string]any{"approve": true})
	e.expect(200, code, out, "review")
	ap, _ := e.storedApproval(id3)
	if ap.AmountUSD != 225.75 {
		t.Fatalf("the approval was signed for %v, not the awarded 225.75", ap.AmountUSD)
	}
	if got := storedAmount(id3); got != "225.75" {
		t.Fatalf("after review the stored amount is %s", got)
	}
	// the amount in the signed log record is the awarded one too
	if got := e.log.body(id3, "case.decision")["amount"]; got != 225.75 {
		t.Fatalf("the logged decision carries %v", got)
	}

	// a declined review stores no amount
	id4, _, dec4 := e.apply(facts(100, 3, 210.25))
	code, out = e.call("POST", "/v1/decisions/"+dec4["id"].(string)+"/review", staffH("stf_rev"), map[string]any{"approve": false})
	e.expect(200, code, out, "decline")
	var n int
	if err := e.app.db.QueryRow(context.Background(), `SELECT COUNT(*) FROM decisions WHERE application_id=$1 AND amount IS NULL`, id4).Scan(&n); err != nil || n != 1 {
		t.Fatalf("a declined decision keeps no amount: %d %v", n, err)
	}
}
