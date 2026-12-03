package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"glassbox/lib"
	"glassbox/lib/events"
)

// stuckPayout makes an approved case, reserves an M-Pesa payout for it, and leaves its provider request
// "unknown" and two hours old: the state a timeout leaves behind.
func (e *env) stuckPayout() (caseID, payoutID string) {
	e.t.Helper()
	caseID, _ = e.approvedCase()
	code, r1 := e.reserve(caseID, "k1", "mpesa")
	e.expect(200, code, r1, "reserve")
	payoutID = r1["payout_id"].(string)
	code, out := e.call("POST", "/internal/payouts/"+payoutID+"/provider/begin", internalH, map[string]any{"provider": "mpesa", "amount_local_minor": 2590000, "currency": "KES", "fx_rate": "129.5"})
	e.expect(200, code, out, "begin")
	code, out = e.call("POST", "/internal/payouts/"+payoutID+"/provider/update", internalH, map[string]any{"attempt": 1, "state": "unknown", "raw_status": "timeout"})
	e.expect(200, code, out, "unknown")
	e.backdateRequest(payoutID, 2*time.Hour)
	return caseID, payoutID
}

func (e *env) backdateRequest(payoutID string, by time.Duration) {
	e.t.Helper()
	if _, err := e.app.db.Exec(context.Background(), `UPDATE payout_provider_events SET created_at = now() - make_interval(secs => $2) WHERE payout_id=$1`, payoutID, by.Seconds()); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) addAdmin(id string) {
	e.t.Helper()
	if _, err := e.app.db.Exec(context.Background(), `INSERT INTO staff (id, charity_id, display_name, role) VALUES ($1,'charity_demo',$2,'admin')`, id, "Admin "+id); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) propose(h map[string]string, payoutID, outcome, with, ref string) (int, map[string]any) {
	e.t.Helper()
	return e.call("POST", "/v1/payouts/"+payoutID+"/resolutions", h, map[string]any{"outcome": outcome, "checked_with": with, "evidence_ref": ref, "note": "checked"})
}

func (e *env) eventState(payoutID string) string {
	e.t.Helper()
	var st string
	if err := e.app.db.QueryRow(context.Background(), `SELECT state FROM payout_provider_events WHERE payout_id=$1 ORDER BY attempt DESC LIMIT 1`, payoutID).Scan(&st); err != nil {
		e.t.Fatal(err)
	}
	return st
}

func TestAStuckPayoutResolvedFailedByTwoPeopleFreesItsMoney(t *testing.T) {
	e := setup(t)
	ev, mem := events.NewMemory("api")
	t.Cleanup(ev.Close)
	e.app.events = ev
	caseID, pid := e.stuckPayout()
	if e.pendingIDs()[caseID] {
		t.Fatal("an unknown payout is in flight: its approval must not be offered again")
	}
	// It is listed, and may be resolved (two hours old).
	stuck := e.list("/v1/payouts/stuck", staffH("stf_rev"))
	if len(stuck) != 1 || stuck[0]["payout_id"] != pid || stuck[0]["eligible"] != true || stuck[0]["state"] != "unknown" {
		t.Fatalf("stuck list: %v", stuck)
	}

	// The programme lead proposes; the same person cannot approve (and a lead is not an approver at all).
	code, prop := e.propose(staffH("stf_lead"), pid, "failed", "provider_portal", "Daraja org portal: no txn for ref")
	e.expect(201, code, prop, "propose")
	if prop["status"] != "pending" || prop["case_id"] != caseID {
		t.Fatalf("%v", prop)
	}
	if code, out := e.call("POST", "/v1/payout-resolutions/"+prop["id"].(string)+"/approve", staffH("stf_lead"), nil); code != 403 {
		t.Fatalf("a lead approving: %d %v", code, out)
	}
	if e.payoutStatus(pid) != "pending" || e.eventState(pid) != "unknown" {
		t.Fatal("nothing may change before the second person approves")
	}
	if n := len(mem.Settle()); n != 1 { // only the "proposed" notification
		t.Fatalf("%d events before approval", n)
	}

	code, done := e.call("POST", "/v1/payout-resolutions/"+prop["id"].(string)+"/approve", staffH("stf_admin"), nil)
	e.expect(200, code, done, "approve")
	if done["status"] != "applied" || done["log_index"] == nil || done["decided_by"].(map[string]any)["id"] != "stf_admin" {
		t.Fatalf("%v", done)
	}
	if e.payoutStatus(pid) != "failed" || e.eventState(pid) != "failed" {
		t.Fatalf("payout %s, request %s", e.payoutStatus(pid), e.eventState(pid))
	}
	if !e.pendingIDs()[caseID] {
		t.Fatal("a payout resolved as failed must free its approval, so the agent can pay it")
	}
	// The pool is free again: the payout can be armed anew, with a new provider reference.
	code, r2 := e.reserve(caseID, "k1", "mpesa")
	e.expect(200, code, r2, "re-arm after a resolved failure")

	// The log holds one payout.resolution with ids and the evidence reference, and nothing personal.
	body := e.log.body(caseID, "payout.resolution")
	if body == nil || body["outcome"] != "failed" || body["proposed_by"] != "stf_lead" || body["approved_by"] != "stf_admin" || body["payout_id"] != pid || body["evidence_ref"] != "Daraja org portal: no txn for ref" {
		t.Fatalf("record: %v", body)
	}
	raw, _ := json.Marshal(body)
	if body["amount_usd"] != 180.0 {
		t.Fatalf("the record must carry the payout's amount so the public audit can count it: %v", body)
	}
	for _, bad := range []string{"254", "phone"} {
		if strings.Contains(string(raw), bad) {
			t.Fatalf("the record holds %q: %s", bad, raw)
		}
	}
	got := mem.Wait(3)
	if events.Subjects(got) != "glassbox.alert.payout_resolution,glassbox.payout.failed,glassbox.alert.payout_resolution" {
		t.Fatalf("events: %s", events.Subjects(got))
	}
	for _, g := range got {
		if strings.Contains(string(g.Data), "Daraja") {
			t.Fatalf("the evidence reference reached an event: %s", g.Data)
		}
	}
}

func TestAStuckPayoutResolvedSentSettlesItLikeANormalCompletion(t *testing.T) {
	e := setup(t)
	caseID, pid := e.stuckPayout()
	code, prop := e.propose(staffH("stf_lead"), pid, "sent", "bank_statement", "UL3030GN88")
	e.expect(201, code, prop, "propose")
	code, done := e.call("POST", "/v1/payout-resolutions/"+prop["id"].(string)+"/approve", staffH("stf_admin"), nil)
	e.expect(200, code, done, "approve")
	if e.payoutStatus(pid) != "sent" || e.eventState(pid) != "confirmed" {
		t.Fatalf("payout %s, request %s", e.payoutStatus(pid), e.eventState(pid))
	}
	var txRef, appStatus string
	var allocated float64
	var logIdx *int64
	if err := e.app.db.QueryRow(context.Background(), `SELECT p.tx_ref, ap.status, p.log_index, COALESCE((SELECT SUM(amount) FROM allocations WHERE payout_id=p.id),0)::float8
		FROM payouts p JOIN decisions d ON d.id=p.decision_id JOIN applications ap ON ap.id=d.application_id WHERE p.id=$1`, pid).Scan(&txRef, &appStatus, &logIdx, &allocated); err != nil {
		t.Fatal(err)
	}
	if txRef != "UL3030GN88" || appStatus != "paid" || allocated <= 0 || logIdx == nil {
		t.Fatalf("tx_ref %q, application %q, allocated %v, log index %v", txRef, appStatus, allocated, logIdx)
	}
	if e.pendingIDs()[caseID] {
		t.Fatal("a sent payout must not be offered again")
	}
	if b := e.log.body(caseID, "payout.resolution"); b == nil || b["outcome"] != "sent" {
		t.Fatalf("record: %v", b)
	}
}

func TestResolutionRules(t *testing.T) {
	e := setup(t)
	_, pid := e.stuckPayout()
	lead := staffH("stf_lead")

	for name, c := range map[string]struct {
		h                  map[string]string
		outcome, with, ref string
		want               int
	}{
		"a reviewer cannot propose":      {staffH("stf_rev"), "failed", "provider_portal", "ref-123456", 403},
		"no credentials":                 {nil, "failed", "provider_portal", "ref-123456", 401},
		"an unknown outcome":             {lead, "maybe", "provider_portal", "ref-123456", 400},
		"an unknown way of checking":     {lead, "failed", "gut_feeling", "ref-123456", 400},
		"no evidence":                    {lead, "failed", "provider_portal", "", 400},
		"evidence too short":             {lead, "failed", "provider_portal", "abc", 400},
		"evidence with a line break":     {lead, "failed", "provider_portal", "ref-123\nrest", 400},
		"failed on the recipient's word": {lead, "failed", "recipient_confirmed", "recipient said so", 400},
	} {
		if code, out := e.propose(c.h, pid, c.outcome, c.with, c.ref); code != c.want {
			t.Errorf("%s: want %d got %d %v", name, c.want, code, out)
		}
	}
	// The recipient's word is enough to say the money DID arrive.
	if code, out := e.propose(lead, pid, "sent", "recipient_confirmed", "recipient confirmed receipt"); code != 201 {
		t.Fatalf("sent on the recipient's word: %d %v", code, out)
	}
	// One proposal waits per payout.
	if code, out := e.propose(staffH("stf_admin"), pid, "failed", "provider_portal", "another-ref-1"); code != 409 {
		t.Fatalf("a second proposal: %d %v", code, out)
	}
	if code, _ := e.propose(lead, "pay_nope", "failed", "provider_portal", "ref-123456"); code != 404 {
		t.Fatalf("a payout that does not exist: %d", code)
	}
}

func TestSelfApprovalIsRefusedAndOnlyDevelopmentCanAllowIt(t *testing.T) {
	e := setup(t)
	_, pid := e.stuckPayout()
	code, prop := e.propose(staffH("stf_admin"), pid, "failed", "provider_support", "ticket 4471")
	e.expect(201, code, prop, "propose")
	if code, out := e.call("POST", "/v1/payout-resolutions/"+prop["id"].(string)+"/approve", staffH("stf_admin"), nil); code != 403 {
		t.Fatalf("an administrator approving their own proposal: %d %v", code, out)
	}
	// A second administrator may.
	e.addAdmin("stf_admin2")
	code, out := e.call("POST", "/v1/payout-resolutions/"+prop["id"].(string)+"/approve", staffH("stf_admin2"), nil)
	e.expect(200, code, out, "a different administrator")

	// Only a development run can switch self-approval on.
	if _, err := resolveSettingsFromEnv(func(k string) string {
		if k == "PAYOUT_RESOLVE_ALLOW_SELF_APPROVAL" {
			return "1"
		}
		return ""
	}, false); err == nil {
		t.Fatal("self-approval outside development must be refused at start")
	}
	c, err := resolveSettingsFromEnv(func(k string) string {
		if k == "PAYOUT_RESOLVE_ALLOW_SELF_APPROVAL" {
			return "1"
		}
		return ""
	}, true)
	if err != nil || !c.selfOK {
		t.Fatalf("development: %v %v", c, err)
	}
}

func TestResolutionWaitsForTheSettlementWorker(t *testing.T) {
	e := setup(t)
	_, pid := e.stuckPayout()
	e.backdateRequest(pid, 10*time.Minute) // too recent
	code, out := e.propose(staffH("stf_lead"), pid, "failed", "provider_portal", "ref-123456")
	if code != 409 || !strings.Contains(out["error"].(string), "still asking the provider") {
		t.Fatalf("too early: %d %v", code, out)
	}
	rows := e.list("/v1/payouts/stuck", staffH("stf_rev"))
	if len(rows) != 1 || rows[0]["eligible"] != false || rows[0]["blocker"] == "" {
		t.Fatalf("the list must say it is not yet eligible: %v", rows)
	}
	// A request the provider still calls pending waits much longer than one that is unknown.
	code, upd := e.call("POST", "/internal/payouts/"+pid+"/provider/update", internalH, map[string]any{"attempt": 1, "state": "pending", "raw_status": "accepted"})
	e.expect(200, code, upd, "pending")
	e.backdateRequest(pid, 3*time.Hour)
	if code, out := e.propose(staffH("stf_lead"), pid, "failed", "provider_portal", "ref-123456"); code != 409 {
		t.Fatalf("a pending request after 3 hours: %d %v", code, out)
	}
	e.backdateRequest(pid, 25*time.Hour)
	if code, out := e.propose(staffH("stf_lead"), pid, "failed", "provider_portal", "ref-123456"); code != 201 {
		t.Fatalf("a pending request after 25 hours: %d %v", code, out)
	}
}

func TestApprovalIsRefusedWhenTheProviderRequestChanged(t *testing.T) {
	e := setup(t)
	_, pid := e.stuckPayout()
	code, prop := e.propose(staffH("stf_lead"), pid, "failed", "provider_portal", "ref-123456")
	e.expect(201, code, prop, "propose")
	// The provider answers (late) before the second person approves.
	code, upd := e.call("POST", "/internal/payouts/"+pid+"/provider/update", internalH, map[string]any{"attempt": 1, "state": "pending", "raw_status": "accepted"})
	e.expect(200, code, upd, "late answer")
	code, out := e.call("POST", "/v1/payout-resolutions/"+prop["id"].(string)+"/approve", staffH("stf_admin"), nil)
	if code != 409 || !strings.Contains(out["error"].(string), "changed since this was proposed") {
		t.Fatalf("%d %v", code, out)
	}
	if e.payoutStatus(pid) != "pending" {
		t.Fatal("the payout must be untouched")
	}
	// And a provider that confirms it makes the proposal moot.
	code, upd = e.call("POST", "/internal/payouts/"+pid+"/provider/update", internalH, map[string]any{"attempt": 1, "state": "confirmed", "provider_ref": "R1"})
	e.expect(200, code, upd, "confirmed")
	e.call("POST", "/internal/payouts/"+pid+"/complete", internalH, map[string]any{"status": "sent", "tx_ref": "R1"})
	if code, out := e.call("POST", "/v1/payout-resolutions/"+prop["id"].(string)+"/approve", staffH("stf_admin"), nil); code != 409 {
		t.Fatalf("a payout that is already sent: %d %v", code, out)
	}
	if code, out := e.propose(staffH("stf_lead"), pid, "failed", "provider_portal", "ref-123456"); code != 409 {
		t.Fatalf("proposing for a sent payout: %d %v", code, out)
	}
}

func TestAnUnapprovedProposalExpiresAndCanBeRedone(t *testing.T) {
	e := setup(t)
	_, pid := e.stuckPayout()
	code, prop := e.propose(staffH("stf_lead"), pid, "failed", "provider_portal", "ref-123456")
	e.expect(201, code, prop, "propose")
	if _, err := e.app.db.Exec(context.Background(), `UPDATE payout_resolutions SET requested_at = now() - interval '2 days' WHERE id=$1`, prop["id"]); err != nil {
		t.Fatal(err)
	}
	code, out := e.call("POST", "/v1/payout-resolutions/"+prop["id"].(string)+"/approve", staffH("stf_admin"), nil)
	if code != 409 || !strings.Contains(out["error"].(string), "expired") {
		t.Fatalf("%d %v", code, out)
	}
	if e.payoutStatus(pid) != "pending" {
		t.Fatal("an expired proposal changes nothing")
	}
	hist := e.list("/v1/payout-resolutions?payout_id="+pid, staffH("stf_rev"))
	if len(hist) != 1 || hist[0]["status"] != "expired" {
		t.Fatalf("history: %v", hist)
	}
	if code, out := e.propose(staffH("stf_lead"), pid, "failed", "provider_portal", "fresh-ref-9"); code != 201 {
		t.Fatalf("a fresh proposal after expiry: %d %v", code, out)
	}
}

func TestRejectingAndWithdrawing(t *testing.T) {
	e := setup(t)
	_, pid := e.stuckPayout()
	code, prop := e.propose(staffH("stf_lead"), pid, "failed", "provider_portal", "ref-123456")
	e.expect(201, code, prop, "propose")
	if code, out := e.call("POST", "/v1/payout-resolutions/"+prop["id"].(string)+"/reject", staffH("stf_rev"), nil); code != 403 {
		t.Fatalf("a reviewer rejecting: %d %v", code, out)
	}
	code, out := e.call("POST", "/v1/payout-resolutions/"+prop["id"].(string)+"/reject", staffH("stf_admin"), nil)
	e.expect(200, code, out, "an administrator declines")
	if out["status"] != "rejected" || e.payoutStatus(pid) != "pending" {
		t.Fatalf("%v", out)
	}
	if code, _ := e.call("POST", "/v1/payout-resolutions/"+prop["id"].(string)+"/approve", staffH("stf_admin"), nil); code != 409 {
		t.Fatalf("approving a rejected proposal: %d", code)
	}
	// The person who proposed may withdraw.
	code, again := e.propose(staffH("stf_lead"), pid, "failed", "provider_portal", "ref-654321")
	e.expect(201, code, again, "propose again")
	code, out = e.call("POST", "/v1/payout-resolutions/"+again["id"].(string)+"/reject", staffH("stf_lead"), nil)
	e.expect(200, code, out, "withdrawn")
}

// No record on the log, no resolution: a log that is down must leave everything as it was.
func TestAResolutionNeedsItsRecord(t *testing.T) {
	e := setup(t)
	_, pid := e.stuckPayout()
	code, prop := e.propose(staffH("stf_lead"), pid, "failed", "provider_portal", "ref-123456")
	e.expect(201, code, prop, "propose")
	good := e.app.ledger
	e.app.ledger = lib.NewLogClient("http://127.0.0.1:1", "")
	code, out := e.call("POST", "/v1/payout-resolutions/"+prop["id"].(string)+"/approve", staffH("stf_admin"), nil)
	e.app.ledger = good
	if code < 500 {
		t.Fatalf("with the log down: %d %v", code, out)
	}
	if e.payoutStatus(pid) != "pending" || e.eventState(pid) != "unknown" {
		t.Fatal("a resolution without its log record must not be applied")
	}
	code, out = e.call("POST", "/v1/payout-resolutions/"+prop["id"].(string)+"/approve", staffH("stf_admin"), nil)
	e.expect(200, code, out, "approve once the log is back")
}

func TestAConflictedOrSimulatedPayoutCannotBeResolved(t *testing.T) {
	e := setup(t)
	_, pid := e.stuckPayout()
	if _, err := e.app.db.Exec(context.Background(), `UPDATE payout_provider_events SET conflict=true WHERE payout_id=$1`, pid); err != nil {
		t.Fatal(err)
	}
	if code, out := e.propose(staffH("stf_lead"), pid, "failed", "provider_portal", "ref-123456"); code != 409 || !strings.Contains(out["error"].(string), "contradicted") {
		t.Fatalf("a conflicted request: %d %v", code, out)
	}
	// A payout with no provider request (a chain or simulated rail) is not this tool's business.
	e2 := setup(t)
	caseID, _ := e2.approvedCase()
	code, r1 := e2.reserve(caseID, "k", "simulated")
	e2.expect(200, code, r1, "reserve")
	if code, out := e2.propose(staffH("stf_lead"), r1["payout_id"].(string), "failed", "provider_portal", "ref-123456"); code != 409 {
		t.Fatalf("a payout with no provider request: %d %v", code, out)
	}
}

func TestResolveSettingsFromEnv(t *testing.T) {
	get := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	c, err := resolveSettingsFromEnv(get(nil), false)
	if err != nil || c.minAge != time.Hour || c.pendingAfter != 24*time.Hour || c.ttl != 24*time.Hour || c.selfOK {
		t.Fatalf("defaults: %+v %v", c, err)
	}
	c, err = resolveSettingsFromEnv(get(map[string]string{"PAYOUT_RESOLVE_MIN_AGE_MINUTES": "5", "PAYOUT_RESOLVE_PENDING_AFTER_HOURS": "48", "PAYOUT_RESOLVE_TTL_HOURS": "6"}), false)
	if err != nil || c.minAge != 5*time.Minute || c.pendingAfter != 48*time.Hour || c.ttl != 6*time.Hour {
		t.Fatalf("set: %+v %v", c, err)
	}
	for k, v := range map[string]string{"PAYOUT_RESOLVE_MIN_AGE_MINUTES": "-1", "PAYOUT_RESOLVE_TTL_HOURS": "0", "PAYOUT_RESOLVE_PENDING_AFTER_HOURS": "soon", "PAYOUT_RESOLVE_TTL_HOURS_X": "ignored"} {
		if _, err := resolveSettingsFromEnv(get(map[string]string{k: v}), false); err == nil && k != "PAYOUT_RESOLVE_TTL_HOURS_X" {
			t.Errorf("%s=%s should be refused", k, v)
		}
	}
}

// ---- the shared token cannot be two people ----

func TestResolutionNeedsPasskeySessionsOutsideDevelopment(t *testing.T) {
	e := setupPK(t, "both")
	_, pid := e.stuckPayout()
	lead := e.signIn(e.enrolled(staffH("stf_admin"), "stf_lead"))
	admin := e.signIn(e.enrolled(staffH("stf_admin"), "stf_admin"))
	e.app.dev = false // a real deployment

	// Whoever holds the shared token can claim any staff id, so the token path is refused for every step.
	code, out := e.propose(staffH("stf_lead"), pid, "failed", "provider_portal", "ref-123456")
	if code != 403 || !strings.Contains(out["error"].(string), "passkey") {
		t.Fatalf("a token proposing: %d %v", code, out)
	}
	code, prop := e.propose(sessH(lead), pid, "failed", "provider_portal", "ref-123456")
	e.expect(201, code, prop, "propose by passkey session")
	for _, path := range []string{"approve", "reject"} {
		if code, out := e.call("POST", "/v1/payout-resolutions/"+prop["id"].(string)+"/"+path, staffH("stf_admin"), nil); code != 403 {
			t.Fatalf("%s by token: %d %v", path, code, out)
		}
	}
	if e.payoutStatus(pid) != "pending" {
		t.Fatal("nothing may change through the token")
	}
	code, done := e.call("POST", "/v1/payout-resolutions/"+prop["id"].(string)+"/approve", sessH(admin), nil)
	e.expect(200, code, done, "approve by a different person's passkey session")
	if e.payoutStatus(pid) != "failed" {
		t.Fatalf("payout %s", e.payoutStatus(pid))
	}
}

// ---- a provider that says "paid" after the payout was called failed ----

// lateSuccess makes the provider contradict a failed request, as a delayed M-Pesa callback would.
func (e *env) lateSuccess(payoutID string) {
	e.t.Helper()
	code, out := e.call("POST", "/internal/payouts/"+payoutID+"/provider/update", internalH, map[string]any{"attempt": 1, "state": "confirmed", "provider_ref": "R9LATE"})
	e.expect(200, code, out, "the provider contradicts the failure")
	var conflict bool
	if err := e.app.db.QueryRow(context.Background(), `SELECT conflict FROM payout_provider_events WHERE payout_id=$1 AND attempt=1`, payoutID).Scan(&conflict); err != nil || !conflict {
		e.t.Fatalf("the contradiction must set the conflict flag: %v %v", conflict, err)
	}
}

// resolveFailed runs a stuck payout through propose and approve as failed.
func (e *env) resolve(payoutID, outcome, with, ref string) {
	e.t.Helper()
	code, prop := e.propose(staffH("stf_lead"), payoutID, outcome, with, ref)
	e.expect(201, code, prop, "propose "+outcome)
	code, done := e.call("POST", "/v1/payout-resolutions/"+prop["id"].(string)+"/approve", staffH("stf_admin"), nil)
	e.expect(200, code, done, "approve "+outcome)
}

func TestALateProviderSuccessBlocksPayingAgain(t *testing.T) {
	e := setup(t)
	caseID, pid := e.stuckPayout()
	e.resolve(pid, "failed", "provider_portal", "portal-says-no-txn")
	e.lateSuccess(pid)

	// The payout agent would now re-arm it and pay a second time. It must be refused.
	code, out := e.reserve(caseID, "k1", "mpesa")
	if code != 409 || !strings.Contains(out["error"].(string), "may already have been paid") {
		t.Fatalf("re-arming a payout the provider says was paid: %d %v", code, out)
	}
	if e.payoutStatus(pid) != "failed" {
		t.Fatal("the payout stays failed until two people record what happened")
	}
	// And it is in front of a person, not buried.
	rows := e.list("/v1/payouts/stuck", staffH("stf_rev"))
	if len(rows) != 1 || rows[0]["payout_id"] != pid || rows[0]["payout_status"] != "failed" || rows[0]["eligible"] != true || rows[0]["conflict"] != true {
		t.Fatalf("stuck list: %v", rows)
	}
}

func TestALatePaymentIsRecordedAsSentByTwoPeople(t *testing.T) {
	e := setup(t)
	caseID, pid := e.stuckPayout()
	e.resolve(pid, "failed", "provider_portal", "portal-says-no-txn")
	e.lateSuccess(pid)
	e.resolve(pid, "sent", "bank_statement", "UL3030GN88")

	if e.payoutStatus(pid) != "sent" || e.eventState(pid) != "confirmed" {
		t.Fatalf("payout %s, request %s", e.payoutStatus(pid), e.eventState(pid))
	}
	var ref string
	var conflict bool
	if err := e.app.db.QueryRow(context.Background(), `SELECT provider_ref, conflict FROM payout_provider_events WHERE payout_id=$1 AND attempt=1`, pid).Scan(&ref, &conflict); err != nil {
		t.Fatal(err)
	}
	if ref != "staff:UL3030GN88" || conflict {
		t.Fatalf("provider ref %q conflict %v: the typed reference must be marked as staff-entered so it never collides with a real receipt", ref, conflict)
	}
	if e.pendingIDs()[caseID] {
		t.Fatal("a sent payout must not be offered again")
	}
	if rows := e.list("/v1/payouts/stuck", staffH("stf_rev")); len(rows) != 0 {
		t.Fatalf("it is settled: %v", rows)
	}
}

func TestALateSuccessThatDidNotReachTheRecipientClearsTheBlock(t *testing.T) {
	e := setup(t)
	caseID, pid := e.stuckPayout()
	e.resolve(pid, "failed", "provider_portal", "portal-says-no-txn")
	e.lateSuccess(pid)
	e.resolve(pid, "failed", "provider_support", "ticket-9001-no-money-moved")
	if e.payoutStatus(pid) != "failed" {
		t.Fatalf("payout %s", e.payoutStatus(pid))
	}
	code, out := e.reserve(caseID, "k1", "mpesa")
	e.expect(200, code, out, "it may be paid again once two people say the money never moved")
}

// ---- other ways a payout must not be called failed or paid past a cap ----

func TestAPayoutCannotBeCalledFailedWhileItsRequestIsOpen(t *testing.T) {
	e := setup(t)
	_, pid := e.stuckPayout() // the provider request is unknown: money may have moved
	code, out := e.call("POST", "/internal/payouts/"+pid+"/complete", internalH, map[string]any{"status": "failed", "reason": "caller says so"})
	if code != 409 || !strings.Contains(out["error"].(string), "not failed") {
		t.Fatalf("%d %v", code, out)
	}
	if e.payoutStatus(pid) != "pending" {
		t.Fatal("still pending")
	}
	// Once the provider request itself is failed, completing the payout failed is fine.
	code, out = e.call("POST", "/internal/payouts/"+pid+"/provider/update", internalH, map[string]any{"attempt": 1, "state": "failed", "reason": "refused"})
	e.expect(200, code, out, "the provider failed it")
	code, out = e.call("POST", "/internal/payouts/"+pid+"/complete", internalH, map[string]any{"status": "failed", "reason": "refused"})
	e.expect(200, code, out, "complete failed")
}

func approvedAgain(e *env) string {
	e.t.Helper()
	caseID, hdr := e.applyWith(nil)
	e.decide(caseID, hdr)
	return caseID
}

func TestTheDelegationPeriodCapHoldsUnderTheReserveLock(t *testing.T) {
	e := setup(t)
	c1, _ := e.approvedCase() // $180 approved
	c2 := approvedAgain(e)
	reserve := func(caseID, key string, capCents, secs int64) (int, map[string]any) {
		return e.call("POST", "/internal/payouts/reserve", internalH, map[string]any{"case_id": caseID, "idempotency_key": key, "rail": "mpesa", "period_cap_cents": capCents, "period_secs": secs})
	}
	if code, out := reserve(c1, "k1", 30000, 3600); code != 200 {
		t.Fatalf("the first fits under $300: %d %v", code, out)
	}
	// The gateway read the same running total for both calls; the API now checks it under the lock.
	if code, out := reserve(c2, "k2", 30000, 3600); code != 409 || !strings.Contains(out["error"].(string), "period cap") {
		t.Fatalf("a second $180 payout breaks a $300 period cap: %d %v", code, out)
	}
	if code, out := reserve(c2, "k2", 40000, 3600); code != 200 {
		t.Fatalf("under a $400 cap it fits: %d %v", code, out)
	}
}

func TestMoneyTokensNeedARealPeriod(t *testing.T) {
	e := setup(t)
	agent := lib.DevSigner("payout-agent")
	for secs, want := range map[int]int{0: 400, 1: 400, 3599: 400, 3600: 201, 31622400: 201, 31622401: 400} {
		code, out := e.call("POST", "/v1/delegations", staffH("stf_admin"), map[string]any{"agent_did": agent.DID, "tools": []string{"treasury.pay"}, "per_tx_usd": 100, "per_period_usd": 500, "period_secs": secs})
		if code != want {
			t.Errorf("period_secs %d: want %d got %d %v", secs, want, code, out)
		}
	}
}

func TestTheSimulatedRailsAreDevelopmentOnly(t *testing.T) {
	e := setup(t)
	caseID, _ := e.approvedCase()
	e.app.dev = false
	for _, rail := range []string{"simulated", "simulated-async"} {
		if code, out := e.reserve(caseID, "k-"+rail, rail); code != 400 {
			t.Errorf("%s outside development: %d %v", rail, code, out)
		}
	}
	e.app.dev = true
	if code, out := e.reserve(caseID, "k1", "simulated-async"); code != 200 {
		t.Fatalf("in development: %d %v", code, out)
	}
}
