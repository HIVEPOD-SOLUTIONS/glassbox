package main

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"glassbox/lib"
	"glassbox/lib/delegation"
	"glassbox/lib/kms/kmstest"
)

// AWS KMS Ed25519 signs at most 4096 bytes. These tests build the LARGEST legal body of every
// record type the API signs, with the real body builders and the real envelope, and check it is
// well under the limit (half of it) and signs through a KMS-backed signer.

const wellUnder = 4096 / 2

func fitsKMS(t *testing.T, name string, rec lib.Record) int {
	t.Helper()
	// Longest signer and charity DIDs there are: Ed25519 did:key values are all this long.
	rec.Signer = lib.DevSigner("api").DID
	n, err := rec.SigningSize()
	if err != nil {
		t.Fatal(err)
	}
	if n > wellUnder {
		t.Errorf("%s: largest legal body signs %d bytes, over %d (KMS limit is 4096)", name, n, wellUnder)
	}
	f := kmstest.New()
	f.AddEd25519("k")
	s, err := lib.NewKMSSigner(context.Background(), f, "k")
	if err != nil {
		t.Fatal(err)
	}
	if err := rec.Sign(s); err != nil {
		t.Errorf("%s: does not sign through KMS: %v", name, err)
	}
	t.Logf("%-18s %4d bytes", name, n)
	return n
}

func TestLargestRecordsFitKMSLimit(t *testing.T) {
	did := lib.DevSigner("charity").DID
	longRule := strings.Repeat("r", maxRuleIDLen)
	longCode := strings.Repeat("c", maxReasonCodeLen)
	hash := lib.SHA256Hex([]byte("x"))
	staff := Staff{ID: strings.Repeat("s", 64), Role: "program_lead"}
	appID, apl := lib.NewID("case"), lib.NewID("apl")

	// case.decision: the longest rule id and reason code, a human review, an amount, a previous leaf.
	d := decisionRow{AppID: appID, Outcome: "approved", Amount: 123456789.99, ReasonCode: longCode, NeedsHuman: true}
	merged := map[string]any{
		"rule": longRule + "@2147483647", "rule_id": longRule, "rule_version": 2147483647, "program": longRule, "facts_hash": hash,
		"human_review": map[string]any{"reviewer_role": "program_lead", "reviewer": staff.ID, "approved": true}}
	r := lib.NewRecord("case.decision", did, appID, decisionRecordBody(d, merged))
	r.Prev = hash
	fitsKMS(t, "case.decision", r)

	r = lib.NewRecord("appeal.opened", did, appID, appealOpenedBody(appID, apl, longCode))
	fitsKMS(t, "appeal.opened", r)

	r = lib.NewRecord("appeal.resolved", did, appID, appealResolvedBody(appID, apl, staff, "overturned", longCode, 123456789.99))
	r.Prev = hash
	fitsKMS(t, "appeal.resolved", r)

	// payout.resolution: every id at its longest, the evidence reference at its 120-character limit.
	r = lib.NewRecord("payout.resolution", did, appID, payoutResolutionBody(lib.NewID("prs"), lib.NewID("pay"), appID, "failed", "provider_support", strings.Repeat("e", 120), "flutterwave", 999999999.99, 99, lib.NewID("stf"), lib.NewID("stf")))
	fitsKMS(t, "payout.resolution", r)

	r = lib.NewRecord("donation.received", did, lib.NewID("don"), donationReceivedBody(lib.NewID("don"), 999999999.99, "ABCDE", longRule, strings.Repeat("a", 64)))
	fitsKMS(t, "donation.received", r)

	// delegation.grant: the most tools of the longest name, every cap at a large value.
	var tools []string
	for i := 0; i < maxDelegTools; i++ {
		tools = append(tools, fmt.Sprintf("%0*d", maxToolNameLen, i))
	}
	caps := delegation.Caps{Tools: tools}
	in := delegationIn{AgentDID: did, Tools: tools, PerTxUSD: 999999999.99, PerPeriod: 999999999.99, PeriodSecs: 604800}
	r = lib.NewRecord("delegation.grant", did, lib.NewID("dlg"), delegationGrantBody(lib.NewID("dlg"), did, hash, staff.ID, in, caps, time.Now()))
	fitsKMS(t, "delegation.grant", r)

	r = lib.NewRecord("delegation.revoke", did, lib.NewID("dlg"), delegationRevokeBody(lib.NewID("dlg"), hash, staff.ID))
	fitsKMS(t, "delegation.revoke", r)
}

// The limits are enforced where the values enter, not only assumed.
func TestRuleAndDelegationLimitsEnforced(t *testing.T) {
	rule := func(id, code string) []byte {
		return []byte(fmt.Sprintf(`{"rule_id":%q,"version":1,"facts_schema":"s.json","eligible":"true","amount":"1.0","reasons":{%q:"false"},"effective_from":"2026-01-01T00:00:00Z"}`, id, code))
	}
	if _, err := ParseRule(rule(strings.Repeat("r", maxRuleIDLen), strings.Repeat("c", maxReasonCodeLen))); err != nil {
		t.Fatalf("maximum sizes must be accepted: %v", err)
	}
	if _, err := ParseRule(rule(strings.Repeat("r", maxRuleIDLen+1), "c")); err == nil || !strings.Contains(err.Error(), "rule_id may be at most") {
		t.Fatalf("long rule_id: %v", err)
	}
	if _, err := ParseRule(rule("r", strings.Repeat("c", maxReasonCodeLen+1))); err == nil || !strings.Contains(err.Error(), "reason code") {
		t.Fatalf("long reason code: %v", err)
	}
}

func TestDelegationToolLimitsOverHTTP(t *testing.T) {
	e := setup(t)
	agent := lib.DevSigner("agent")
	post := func(tools []string) int {
		code, _ := e.call("POST", "/v1/delegations", staffH("stf_admin"), map[string]any{"agent_did": agent.DID, "tools": tools, "per_tx_usd": 10, "per_period_usd": 100, "period_secs": 3600})
		return code
	}
	many := make([]string, maxDelegTools+1)
	for i := range many {
		many[i] = fmt.Sprintf("tool.%d", i)
	}
	if c := post(many); c != 400 {
		t.Fatalf("too many tools: %d", c)
	}
	if c := post([]string{strings.Repeat("t", maxToolNameLen+1)}); c != 400 {
		t.Fatalf("long tool name: %d", c)
	}
	if c := post(many[:maxDelegTools]); c != 201 {
		t.Fatalf("the maximum must be accepted: %d", c)
	}
}
