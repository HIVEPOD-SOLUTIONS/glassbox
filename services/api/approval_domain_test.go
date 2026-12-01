package main

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"glassbox/lib"
)

// storedApproval reads the case's approval as the payout path sees it.
func (e *env) storedApproval(caseID string) (ap lib.Approval, usedAt *time.Time) {
	e.t.Helper()
	var payload []byte
	if err := e.app.db.QueryRow(context.Background(), `SELECT a.payload, a.used_at FROM approvals a JOIN decisions d ON d.id=a.decision_id
		WHERE d.application_id=$1 ORDER BY a.expires_at DESC LIMIT 1`, caseID).Scan(&payload, &usedAt); err != nil {
		e.t.Fatal(err)
	}
	if err := json.Unmarshal(payload, &ap); err != nil {
		e.t.Fatal(err)
	}
	return ap, usedAt
}

// setApprovalExpiry re-signs the stored approval with another expiry (a stand-in for time passing).
func (e *env) setApprovalExpiry(caseID string, exp time.Time) {
	e.t.Helper()
	ap, _ := e.storedApproval(caseID)
	ap.Expires = exp.UTC().Format(time.RFC3339)
	if err := ap.Sign(e.app.rulesKey); err != nil {
		e.t.Fatal(err)
	}
	payload, _ := json.Marshal(ap)
	if _, err := e.app.db.Exec(context.Background(), `UPDATE approvals SET payload=$2, sig=$3, expires_at=$4
		WHERE decision_id IN (SELECT id FROM decisions WHERE application_id=$1)`, caseID, payload, ap.Sig, exp); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) payoutContextOf(caseID string) map[string]any {
	e.t.Helper()
	code, out := e.call("POST", "/internal/payout-context", internalH, map[string]any{"case_id": caseID, "token_hash": "sha256:none"})
	e.expect(200, code, out, "payout context")
	return out
}

func TestApprovalsAreSignedForTheConfiguredChainAndTreasury(t *testing.T) {
	e := setup(t)
	e.publishRent()
	e.app.approvalChainID, e.app.approvalTreasury = "mechain_400-1", "me1treasuryaddress"
	id, _, _ := e.apply(facts(100, 1, 120))
	ap, _ := e.storedApproval(id)
	if ap.ChainID != "mechain_400-1" || ap.Treasury != "me1treasuryaddress" {
		t.Fatalf("approval domain: %+v", ap)
	}
	if err := ap.Verify(e.app.rulesKey.DID, id, time.Now()); err != nil {
		t.Fatalf("the signature must cover the domain: %v", err)
	}
	// changing the domain after signing breaks the signature: it is part of what was signed
	ap.Treasury = "me1anothertreasury"
	if err := ap.Verify(e.app.rulesKey.DID, id, time.Now()); err == nil {
		t.Fatal("an approval re-pointed at another treasury must not verify")
	}
}

func TestADomainlessApprovalGetsTheDomainWhenFirstUsedAndKeepsItsExpiry(t *testing.T) {
	e := setup(t)
	e.publishRent()
	id, _, _ := e.apply(facts(100, 1, 120)) // issued with no chain configured
	before, _ := e.storedApproval(id)
	if before.Treasury != "" || before.ChainID != "" {
		t.Fatalf("no chain is configured: %+v", before)
	}
	e.app.approvalChainID, e.app.approvalTreasury = "mechain_400-1", "me1treasuryaddress"
	out := e.payoutContextOf(id)
	if out["approval_valid"] != true {
		t.Fatalf("a legacy approval is refreshed, not refused: %v", out)
	}
	after, _ := e.storedApproval(id)
	if after.Treasury != "me1treasuryaddress" || after.ChainID != "mechain_400-1" {
		t.Fatalf("not refreshed: %+v", after)
	}
	if after.Expires != before.Expires || after.AmountUSD != before.AmountUSD || after.RecipientCommitment != before.RecipientCommitment || after.DecisionLeaf != before.DecisionLeaf {
		t.Fatalf("only the domain and signature may change:\n %+v\n %+v", before, after)
	}
	if err := after.Verify(e.app.rulesKey.DID, id, time.Now()); err != nil {
		t.Fatal(err)
	}
}

func TestAnExpiredApprovalIsRefreshedOnlyWhileAPayoutIsInFlight(t *testing.T) {
	e := setup(t)
	e.publishRent()
	e.donateUSD(1000)
	idle, _, _ := e.apply(facts(100, 1, 120))
	flying, _, _ := e.apply(facts(100, 1, 130))
	code, out := e.reserve(flying, "k-flying", "me-treasury")
	e.expect(200, code, out, "reserve")

	past := time.Now().Add(-2 * time.Hour)
	e.setApprovalExpiry(idle, past)
	e.setApprovalExpiry(flying, past)

	// no payout in flight: the expiry is the control, and it stays
	out = e.payoutContextOf(idle)
	if out["approval_valid"] == true {
		t.Fatalf("an expired approval with no payout in flight must stay expired: %v", out)
	}
	if ap, _ := e.storedApproval(idle); ap.Expires != past.UTC().Format(time.RFC3339) {
		t.Fatalf("expiry changed: %s", ap.Expires)
	}

	// a payout in flight: the approval is renewed so the payment can be resumed and adopted
	before, _ := e.storedApproval(flying)
	out = e.payoutContextOf(flying)
	if out["approval_valid"] != true {
		t.Fatalf("an in-flight payout's approval must be renewed: %v", out)
	}
	after, _ := e.storedApproval(flying)
	if after.Expires == before.Expires || after.AmountUSD != 130 || after.RecipientCommitment != before.RecipientCommitment || after.DecisionLeaf != before.DecisionLeaf {
		t.Fatalf("only the expiry and signature may change:\n %+v\n %+v", before, after)
	}
	if err := after.Verify(e.app.rulesKey.DID, flying, time.Now()); err != nil {
		t.Fatal(err)
	}

	// once the payout is no longer pending (failed or sent) an expired approval is not renewed again
	if _, err := e.app.db.Exec(context.Background(), `UPDATE payouts SET status='failed' WHERE decision_id IN (SELECT id FROM decisions WHERE application_id=$1)`, flying); err != nil {
		t.Fatal(err)
	}
	e.setApprovalExpiry(flying, past)
	if out = e.payoutContextOf(flying); out["approval_valid"] == true {
		t.Fatalf("a failed payout must not keep an approval alive: %v", out)
	}
}

func TestApprovalDomainFromEnv(t *testing.T) {
	get := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	if c, tr, err := approvalDomainFromEnv(get(map[string]string{})); c != "" || tr != "" || err != nil {
		t.Fatalf("no chain: %q %q %v", c, tr, err)
	}
	if _, _, err := approvalDomainFromEnv(get(map[string]string{"ME_TREASURY_CONTRACT": "me1x"})); err == nil {
		t.Fatal("a treasury without a chain id must be an error")
	}
	if c, tr, err := approvalDomainFromEnv(get(map[string]string{"ME_TREASURY_CONTRACT": " me1x ", "ME_CHAIN_ID": " mechain_400-1 "})); c != "mechain_400-1" || tr != "me1x" || err != nil {
		t.Fatalf("%q %q %v", c, tr, err)
	}
}
