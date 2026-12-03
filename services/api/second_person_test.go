package main

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"sync"
	"testing"

	"glassbox/lib"
	"glassbox/lib/secrets"
)

// ---- a rule's ceiling ----

func TestARulesCeilingCapsEveryAward(t *testing.T) {
	rule := func(extra map[string]any) []byte {
		m := map[string]any{"rule_id": "r", "version": 1, "facts_schema": "x", "eligible": "true", "amount": "facts.owed",
			"human_review_above_usd": 100, "effective_from": "2026-12-01T00:00:00Z"}
		for k, v := range extra {
			m[k] = v
		}
		raw, _ := json.Marshal(m)
		return raw
	}
	c, err := ParseRule(rule(map[string]any{"max_award_usd": 150}))
	if err != nil {
		t.Fatal(err)
	}
	out, err := c.Evaluate(map[string]any{"owed": 900.0})
	if err != nil || out.Amount != 150 || out.Outcome != "approved" || !out.NeedsHuman || !strings.Contains(out.ReasonText, "limited to") {
		t.Fatalf("the amount expression asks for $900 but the rule's ceiling is $150: %+v %v", out, err)
	}
	if out, _ := c.Evaluate(map[string]any{"owed": 80.0}); out.Amount != 80 || strings.Contains(out.ReasonText, "limited") {
		t.Fatalf("under the ceiling nothing changes: %+v", out)
	}
	// A rule published before the ceiling existed has none and is still evaluated.
	old, err := ParseRule(rule(nil))
	if err != nil {
		t.Fatal(err)
	}
	if out, _ := old.Evaluate(map[string]any{"owed": 900.0}); out.Amount != 900 {
		t.Fatalf("a legacy rule: %+v", out)
	}
	for _, bad := range []any{-1, 1e12, 10.005} {
		if _, err := ParseRule(rule(map[string]any{"max_award_usd": bad})); err == nil {
			t.Errorf("max_award_usd %v should be refused", bad)
		}
	}
}

func rentRule(t *testing.T, version int, drop ...string) map[string]any {
	t.Helper()
	raw, err := os.ReadFile("../../specs/rules/emergency-rent-v3.json")
	if err != nil {
		t.Fatal(err)
	}
	var rule map[string]any
	json.Unmarshal(raw, &rule)
	rule["version"] = version
	rule["effective_from"] = "2026-01-01T00:00:00Z"
	for _, k := range drop {
		delete(rule, k)
	}
	return rule
}

func TestANewRuleMustSetACeiling(t *testing.T) {
	e := setup(t)
	code, out := e.call("POST", "/v1/rules", staffH("stf_lead"), rentRule(t, 1, "max_award_usd"))
	if code != 422 || !strings.Contains(out["error"].(string), "max_award_usd is required") {
		t.Fatalf("%d %v", code, out)
	}
	code, out = e.call("POST", "/v1/rules", staffH("stf_lead"), rentRule(t, 1))
	e.expect(201, code, out, "with the ceiling")
}

// ---- a rule needs a second person to publish ----

func (e *env) addLead(id string, signer *lib.Signer) {
	e.t.Helper()
	e.sql(`INSERT INTO staff (id, charity_id, display_name, role, signing_did) VALUES ($1,'charity_demo',$2,'program_lead',$3)`, id, "Lead "+id, signer.DID)
	// The API registers each staff member's signing key with the log at start; this one was added after.
	e.log.mu.Lock()
	defer e.log.mu.Unlock()
	if e.log.bound == nil {
		e.log.bound = map[string][]string{}
	}
	e.log.bound[signer.DID] = []string{"rule.publish"}
	e.log.signers[signer.DID] = true
}

func (e *env) publishAs(sess map[string]string, ruleDBID string, rule map[string]any, source any, signer *lib.Signer) (int, map[string]any) {
	e.t.Helper()
	rec := lib.NewRecord("rule.publish", e.app.charityDID, "rule_emergency-rent", map[string]any{
		"rule_id": "emergency-rent", "version": rule["version"], "source_hash": source, "amount_expr": rule["amount"], "effective_from": rule["effective_from"]})
	if err := rec.Sign(signer); err != nil {
		e.t.Fatal(err)
	}
	return e.call("POST", "/v1/rules/"+ruleDBID+"/publish", sess, rec)
}

func TestARuleNeedsADifferentPublisherThanItsAuthor(t *testing.T) {
	e := setupPK(t, "both")
	second := lib.DevSigner("lead2")
	e.addLead("stf_lead2", second)
	admin := staffH("stf_admin")
	author := sessH(e.signIn(e.enrolled(admin, "stf_lead")))
	publisher := sessH(e.signIn(e.enrolled(admin, "stf_lead2")))
	e.app.dev = false

	// The shared token cannot tell who is drafting or publishing.
	if code, out := e.call("POST", "/v1/rules", staffH("stf_lead"), rentRule(t, 1)); code != 403 || !strings.Contains(out["error"].(string), "passkey") {
		t.Fatalf("a token drafting: %d %v", code, out)
	}
	rule := rentRule(t, 1)
	code, out := e.call("POST", "/v1/rules", author, rule)
	e.expect(201, code, out, "draft by the author")
	id, hash := out["id"].(string), out["source_hash"]

	code, out = e.publishAs(author, id, rule, hash, e.lead)
	if code != 403 || !strings.Contains(out["error"].(string), "different person") {
		t.Fatalf("the author publishing their own draft: %d %v", code, out)
	}
	code, out = e.publishAs(publisher, id, rule, hash, second)
	e.expect(200, code, out, "a different person publishes")
}

// ---- an appeal overturn is bounded, and above the review threshold takes a second person ----

func (e *env) deniedWithAppeal() (caseID string, appealID string) {
	e.t.Helper()
	e.publishRent()
	id, hdr, dec := e.apply(facts(400, 2, 100))
	if dec["outcome"] != "denied" {
		e.t.Fatalf("decision: %v", dec)
	}
	code, ap := e.call("POST", "/v1/applications/"+id+"/appeal", hdr, map[string]any{"reason": "My income dropped last week"})
	e.expect(201, code, ap, "appeal")
	return id, ap["id"].(string)
}

func (e *env) hasApproval(caseID string) bool {
	_, pc := e.call("POST", "/internal/payout-context", internalH, map[string]any{"case_id": caseID, "token_hash": "x"})
	return pc["approval_valid"] == true
}

func TestAnOverturnCannotExceedTheRulesMaximumAward(t *testing.T) {
	e := setup(t)
	_, appeal := e.deniedWithAppeal()
	code, out := e.call("POST", "/v1/appeals/"+appeal+"/resolve", staffH("stf_rev"), map[string]any{"outcome": "overturned", "amount_usd": 250.01})
	if code != 400 || !strings.Contains(out["error"].(string), "maximum award of $250.00") {
		t.Fatalf("a reviewer overturning for more than the rule can ever award: %d %v", code, out)
	}
	code, out = e.call("POST", "/v1/appeals/"+appeal+"/resolve", staffH("stf_rev"), map[string]any{"outcome": "overturned", "amount_usd": 1e9})
	if code != 400 {
		t.Fatalf("$1,000,000,000: %d %v", code, out)
	}
}

func TestAnOverturnAboveTheReviewThresholdNeedsADifferentPersonToApprove(t *testing.T) {
	e := setupPK(t, "both")
	caseID, appeal := e.deniedWithAppeal()
	admin := staffH("stf_admin")
	rev := sessH(e.signIn(e.enrolled(admin, "stf_rev")))
	lead := sessH(e.signIn(e.enrolled(admin, "stf_lead")))
	e.app.dev = false

	// The shared token cannot be the person who overturns above the threshold ($200), nor the second person.
	if code, out := e.call("POST", "/v1/appeals/"+appeal+"/resolve", staffH("stf_rev"), map[string]any{"outcome": "overturned", "amount_usd": 240}); code != 403 {
		t.Fatalf("a token overturning $240: %d %v", code, out)
	}
	code, out := e.call("POST", "/v1/appeals/"+appeal+"/resolve", rev, map[string]any{"outcome": "overturned", "amount_usd": 240, "reason": "income changed"})
	e.expect(200, code, out, "the reviewer overturns")
	if e.hasApproval(caseID) {
		t.Fatal("no approval may exist on one person's word above the review threshold")
	}
	queue := e.list("/v1/review-queue", rev)
	if len(queue) != 1 || queue[0]["case_id"] != caseID {
		t.Fatalf("it waits in the review queue: %v", queue)
	}
	var decision string
	if err := e.app.db.QueryRow(context.Background(), `SELECT id FROM decisions WHERE application_id=$1`, caseID).Scan(&decision); err != nil {
		t.Fatal(err)
	}
	if code, out := e.call("POST", "/v1/decisions/"+decision+"/review", rev, map[string]any{"approve": true}); code != 403 || !strings.Contains(out["error"].(string), "another staff member") {
		t.Fatalf("the person who overturned it approving the payment: %d %v", code, out)
	}
	if code, out := e.call("POST", "/v1/decisions/"+decision+"/review", staffH("stf_lead"), map[string]any{"approve": true}); code != 403 {
		t.Fatalf("the shared token as the second person: %d %v", code, out)
	}
	code, out = e.call("POST", "/v1/decisions/"+decision+"/review", lead, map[string]any{"approve": true})
	e.expect(200, code, out, "a different person approves")
	_, pc := e.call("POST", "/internal/payout-context", internalH, map[string]any{"case_id": caseID, "token_hash": "x"})
	if pc["approval_valid"] != true || pc["amount_cents"] != 24000.0 {
		t.Fatalf("the approval after the second person: %v", pc)
	}
}

func TestASmallOverturnIsUnchanged(t *testing.T) {
	e := setupPK(t, "both")
	caseID, appeal := e.deniedWithAppeal()
	e.app.dev = false
	code, out := e.call("POST", "/v1/appeals/"+appeal+"/resolve", staffH("stf_rev"), map[string]any{"outcome": "overturned", "amount_usd": 150, "reason": "income changed"})
	e.expect(200, code, out, "at or under the review threshold one reviewer decides, as before")
	if !e.hasApproval(caseID) {
		t.Fatal("approved at once")
	}
}

// ---- a donation is recorded once per payment reference ----

func (e *env) donate(h map[string]string, ref string, amount float64) (int, map[string]any) {
	e.t.Helper()
	body := map[string]any{"program": "emergency-rent", "amount": amount, "currency": "USD"}
	if ref != "" {
		body["payment_ref"] = ref
	}
	return e.call("POST", "/v1/donations", h, body)
}

func TestADonationIsRecordedOncePerPaymentReference(t *testing.T) {
	e := setup(t)
	e.publishRent()
	e.app.donationDemo = false
	if code, out := e.donate(internalH, "", 50); code != 400 || !strings.Contains(out["error"].(string), "payment_ref") {
		t.Fatalf("a gift with no payment reference: %d %v", code, out)
	}
	code, first := e.donate(internalH, "pi_3Nabc123", 50)
	e.expect(201, code, first, "recorded")
	if first["tracking_token"] == "" || first["tracking_token"] == nil {
		t.Fatal("the first record returns the tracking token")
	}
	// The provider delivers the same webhook again.
	code, again := e.donate(internalH, "pi_3Nabc123", 50)
	e.expect(200, code, again, "a repeat")
	if again["duplicate"] != true || again["donation_id"] != first["donation_id"] || again["tracking_token"] != nil {
		t.Fatalf("a repeat returns the gift already recorded: %v vs %v", again, first)
	}
	if code, out := e.donate(internalH, "pi_3Nabc123", 60); code != 409 {
		t.Fatalf("the same reference for a different amount: %d %v", code, out)
	}
	_, tre := e.call("GET", "/v1/treasury", nil, nil)
	if tre["donated"] != 50.0 {
		t.Fatalf("the money was counted once: %v", tre)
	}
	if n := e.count(`SELECT count(*) FROM donations WHERE payment_ref='pi_3Nabc123'`); n != 1 {
		t.Fatalf("%d rows", n)
	}
}

func TestTheSamePaymentArrivingTwiceAtOnceIsCountedOnce(t *testing.T) {
	e := setup(t)
	e.publishRent()
	e.app.donationDemo = false
	var wg sync.WaitGroup
	var mu sync.Mutex
	codes := map[int]int{}
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			code, _ := e.donate(internalH, "pi_concurrent_1", 25)
			mu.Lock()
			codes[code]++
			mu.Unlock()
		}()
	}
	wg.Wait()
	if codes[201] != 1 || codes[200] != 7 {
		t.Fatalf("one created, the rest repeats: %v", codes)
	}
	_, tre := e.call("GET", "/v1/treasury", nil, nil)
	if tre["donated"] != 25.0 {
		t.Fatalf("%v", tre)
	}
}

func TestADedicatedDonationTokenReplacesTheSharedOne(t *testing.T) {
	e := setup(t)
	e.publishRent()
	e.app.donationDemo = false
	// Before: any holder of the shared internal token may record a gift.
	if code, out := e.donate(internalH, "pi_shared_1", 10); code != 201 {
		t.Fatalf("%d %v", code, out)
	}
	e.app.donationSrc = secrets.Static("donation-token-0123456789")
	if code, out := e.donate(internalH, "pi_shared_2", 10); code != 403 {
		t.Fatalf("with a donation token set the internal token may no longer record a gift: %d %v", code, out)
	}
	if code, out := e.donate(map[string]string{"Authorization": "Bearer donation-token-0123456789"}, "pi_token_1", 10); code != 201 {
		t.Fatalf("the donation token: %d %v", code, out)
	}
	if code, out := e.donate(map[string]string{"Authorization": "Bearer wrong"}, "pi_token_2", 10); code != 403 {
		t.Fatalf("a wrong token: %d %v", code, out)
	}
	// An administrator can still record a gift that was received, with its reference.
	if code, out := e.donate(staffH("stf_admin"), "bank-transfer-8842", 10); code != 201 {
		t.Fatalf("an administrator: %d %v", code, out)
	}
	if code, out := e.donate(staffH("stf_rev"), "bank-transfer-8843", 10); code != 403 {
		t.Fatalf("a reviewer: %d %v", code, out)
	}
}
