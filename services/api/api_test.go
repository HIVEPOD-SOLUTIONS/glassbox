package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"glassbox/lib"
	"glassbox/lib/delegation"
	"glassbox/services/api/migrations"
)

// fakeLog is a minimal stand-in for services/log that checks signatures like the real one.
type fakeLog struct {
	mu      sync.Mutex
	entries []lib.Entry
	signers map[string]bool
	bound   map[string][]string // types registered at runtime (POST /v1/signers), like the real log
}

// typeOK mirrors the real log's role-to-type binding: a dev role signs only its role's types, and a
// registered signer only what it registered for.
func (f *fakeLog) typeOK(did, typ string) bool {
	for role, types := range lib.RoleRecordTypes {
		if lib.DevSigner(role).DID == did {
			for _, t := range types {
				if t == typ {
					return true
				}
			}
		}
	}
	for _, t := range f.bound[did] {
		if t == typ {
			return true
		}
	}
	return false
}

func (f *fakeLog) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case r.Method == "POST" && r.URL.Path == "/v1/signers":
		var in struct {
			DID   string
			Types []string
		}
		json.NewDecoder(r.Body).Decode(&in)
		if len(in.Types) == 0 {
			http.Error(w, `{"error":"types is required"}`, 400)
			return
		}
		if f.bound == nil {
			f.bound = map[string][]string{}
		}
		f.bound[in.DID] = append(f.bound[in.DID], in.Types...)
		f.signers[in.DID] = true
		w.Write([]byte("{}"))
	case r.Method == "POST" && r.URL.Path == "/v1/entries":
		var rec lib.Record
		if err := json.NewDecoder(r.Body).Decode(&rec); err != nil || rec.Validate() != nil || rec.VerifySignature() != nil || !f.signers[rec.Signer] || !f.typeOK(rec.Signer, rec.Type) {
			http.Error(w, `{"error":"rejected"}`, 400)
			return
		}
		leaf, _ := rec.LeafHash()
		e := lib.Entry{Index: uint64(len(f.entries)), LeafHash: lib.HashString(leaf), Record: rec}
		f.entries = append(f.entries, e)
		lib.WriteJSON(w, 201, lib.AppendResult{Index: e.Index, LeafHash: e.LeafHash})
	case r.Method == "GET" && r.URL.Path == "/v1/entries":
		out := []lib.Entry{}
		for _, e := range f.entries {
			if (r.URL.Query().Get("subject") == "" || e.Record.Subject == r.URL.Query().Get("subject")) &&
				(r.URL.Query().Get("type") == "" || e.Record.Type == r.URL.Query().Get("type")) {
				out = append(out, e)
			}
		}
		lib.WriteJSON(w, 200, map[string]any{"entries": out})
	default:
		http.NotFound(w, r)
	}
}

func (f *fakeLog) types(subject string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, e := range f.entries {
		if e.Record.Subject == subject {
			out = append(out, e.Record.Type)
		}
	}
	return out
}

// body returns the body of the first record of a type about a subject.
func (f *fakeLog) body(subject, typ string) map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, e := range f.entries {
		if e.Record.Subject == subject && e.Record.Type == typ {
			return e.Record.Body
		}
	}
	return nil
}

type env struct {
	t    *testing.T
	srv  *httptest.Server
	log  *fakeLog
	app  *App
	lead *lib.Signer
}

func setup(t *testing.T) *env {
	t.Helper()
	// Most tests make several cases from one test phone number and expect each to be approved on its own. The repeat check (repeat.go) would hold the
	// later ones for a person, so it is off here; repeat_test.go turns it on.
	t.Setenv("REPEAT_APPLICANT_DAYS", "0")
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if _, err := pool.Exec(ctx, `DROP SCHEMA public CASCADE; CREATE SCHEMA public`); err != nil {
		t.Fatal(err)
	}
	if err := migrations.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GLASSBOX_DEV_KEYS", "1")
	t.Setenv("INTERNAL_TOKEN", "int")
	t.Setenv("STAFF_TOKEN", "stf")
	t.Setenv("DONATION_MODE", "demo") // most tests fund the pool through the public endpoint; see TestDonationGate
	t.Setenv("SPECS_DIR", "../../specs")
	fl := &fakeLog{signers: map[string]bool{}}
	for _, r := range []string{lib.RoleAPI, lib.RoleRules, lib.RoleCharity} {
		fl.signers[lib.DevSigner(r).DID] = true
	}
	ls := httptest.NewServer(fl)
	t.Cleanup(ls.Close)
	t.Setenv("LOG_URL", ls.URL)

	lead := lib.DevSigner(lib.RoleProgLead)
	for _, q := range []string{
		`INSERT INTO charities (id, name, root_did) VALUES ('charity_demo','Demo Charity','` + lib.DevSigner(lib.RoleCharity).DID + `')`,
		`INSERT INTO staff (id, charity_id, display_name, role, signing_did) VALUES
			('stf_lead','charity_demo','Programme Lead','program_lead','` + lead.DID + `'),
			('stf_admin','charity_demo','Admin','admin',NULL),
			('stf_rev','charity_demo','Reviewer','reviewer',NULL)`,
	} {
		if _, err := pool.Exec(ctx, `SELECT set_config('app.charity_id','charity_demo',false)`); err != nil {
			t.Fatal(err)
		}
		// Seed inserts bypass RLS as superuser in tests; production seeds set app.charity_id per transaction.
		if _, err := pool.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	app, err := NewApp(ctx, pool)
	if err != nil {
		t.Fatal(err)
	}
	fl.signers[lead.DID] = true
	srv := httptest.NewServer(app.Routes())
	t.Cleanup(srv.Close)
	return &env{t: t, srv: srv, log: fl, app: app, lead: lead}
}

func (e *env) call(method, path string, hdr map[string]string, body any) (int, map[string]any) {
	e.t.Helper()
	var rdr *bytes.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rdr = bytes.NewReader(b)
	} else {
		rdr = bytes.NewReader(nil)
	}
	req, _ := http.NewRequest(method, e.srv.URL+path, rdr)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

func (e *env) list(path string, hdr map[string]string) []map[string]any {
	e.t.Helper()
	req, _ := http.NewRequest("GET", e.srv.URL+path, nil)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	var out []map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		e.t.Fatalf("%s: %v", path, err)
	}
	return out
}

func staffH(id string) map[string]string {
	return map[string]string{"Authorization": "Bearer stf", "X-Staff-Id": id}
}

var internalH = map[string]string{"Authorization": "Bearer int"}

func (e *env) expect(want int, got int, body map[string]any, what string) {
	e.t.Helper()
	if got != want {
		e.t.Fatalf("%s: want %d got %d: %v", what, want, got, body)
	}
}

func (e *env) publishRent() { e.publishRentVersion(1, "2026-01-01T00:00:00Z") }

// publishRentVersion drafts, signs and publishes one version of the emergency-rent rule.
func (e *env) publishRentVersion(version int, effective string) {
	e.t.Helper()
	raw, _ := os.ReadFile("../../specs/rules/emergency-rent-v3.json")
	var rule map[string]any
	json.Unmarshal(raw, &rule)
	rule["version"] = version
	rule["effective_from"] = effective
	rule["approved_by"] = e.lead.DID
	rule["reason_texts"] = map[string]any{"income_too_high": "Monthly income is $300 or more."}
	code, out := e.call("POST", "/v1/rules", staffH("stf_lead"), rule)
	e.expect(201, code, out, "create rule")
	id := out["id"].(string)

	rec := lib.NewRecord("rule.publish", e.app.charityDID, "rule_emergency-rent", map[string]any{
		"rule_id": "emergency-rent", "version": version, "source_hash": out["source_hash"], "amount_expr": rule["amount"], "effective_from": rule["effective_from"]})
	// Signed by someone other than the approving staff member: refused.
	other := rec
	other.Sign(lib.DevSigner("stranger"))
	code, out = e.call("POST", "/v1/rules/"+id+"/publish", staffH("stf_lead"), other)
	e.expect(403, code, out, "publish signed by stranger")
	// Tampered body: refused.
	bad := rec
	bad.Body = map[string]any{"rule_id": "emergency-rent", "version": version, "source_hash": "sha256:" + string(bytes.Repeat([]byte("0"), 64)), "amount_expr": rule["amount"], "effective_from": rule["effective_from"]}
	bad.Sign(e.lead)
	code, out = e.call("POST", "/v1/rules/"+id+"/publish", staffH("stf_lead"), bad)
	e.expect(400, code, out, "publish with wrong source hash")
	// Reviewer role may not publish.
	code, out = e.call("POST", "/v1/rules/"+id+"/publish", staffH("stf_rev"), rec)
	e.expect(403, code, out, "reviewer publishing")
	rec.Sign(e.lead)
	code, out = e.call("POST", "/v1/rules/"+id+"/publish", staffH("stf_lead"), rec)
	e.expect(200, code, out, "publish")
}

func facts(income, months, arrears float64) map[string]any {
	return map[string]any{"monthly_income_usd": income, "arrears_months": months, "arrears_usd": arrears, "household_size": 3}
}

// apply makes an application and takes it through confirmation and evaluation.
func (e *env) apply(f map[string]any) (caseID string, hdr map[string]string, decision map[string]any) {
	e.t.Helper()
	code, out := e.call("POST", "/v1/applications", nil, map[string]any{"program": "emergency-rent", "channel": "web", "phone": "+254700000000", "name": "Test Person", "facts": f})
	e.expect(201, code, out, "create application")
	caseID = out["id"].(string)
	hdr = map[string]string{"X-Access-Token": out["access_token"].(string)}
	code, out = e.call("POST", "/v1/evaluate/"+caseID, hdr, nil)
	e.expect(409, code, out, "evaluate before confirm")
	code, out = e.call("POST", "/v1/applications/"+caseID+"/confirm", map[string]string{"X-Access-Token": "wrong"}, map[string]any{})
	e.expect(401, code, out, "confirm with wrong token")
	code, out = e.call("POST", "/v1/applications/"+caseID+"/confirm", hdr, map[string]any{})
	e.expect(200, code, out, "confirm")
	code, decision = e.call("POST", "/v1/evaluate/"+caseID, hdr, nil)
	e.expect(200, code, decision, "evaluate")
	return
}

func TestEndToEndCaseFlow(t *testing.T) {
	e := setup(t)
	e.publishRent()

	// Donation and tracking token.
	code, don := e.call("POST", "/v1/donations", nil, map[string]any{"program": "emergency-rent", "amount": 500, "currency": "USD"})
	e.expect(201, code, don, "donation")
	token := don["tracking_token"].(string)
	if code, out := e.call("POST", "/v1/donations", nil, map[string]any{"program": "nope", "amount": 5}); code != 422 {
		t.Fatalf("donation to unknown programme: %d %v", code, out)
	}
	if code, _ := e.call("POST", "/v1/donations", nil, map[string]any{"program": "emergency-rent", "amount": -5}); code != 400 {
		t.Fatalf("negative donation accepted: %d", code)
	}

	// Rule decides: approved 180, no human review needed.
	caseID, hdr, dec := e.apply(facts(150, 2, 180))
	if dec["outcome"] != "approved" || dec["amount"] != 180.0 || dec["needs_human"] != false {
		t.Fatalf("unexpected decision %v", dec)
	}
	// Idempotent re-evaluation returns the same decision and does not log twice.
	_, again := e.call("POST", "/v1/evaluate/"+caseID, hdr, nil)
	if again["id"] != dec["id"] || again["log_index"] != dec["log_index"] {
		t.Fatalf("evaluation not idempotent: %v vs %v", dec, again)
	}
	if got := e.log.types(caseID); len(got) != 1 || got[0] != "case.decision" {
		t.Fatalf("log records for case: %v", got)
	}
	// The decision record names the programme, so a later payout can be tied to its pool from the log alone.
	if b := e.log.body(caseID, "case.decision"); b["program"] != "emergency-rent" {
		t.Fatalf("decision record has no programme: %v", b)
	}

	// Payout: needs a delegation and a verified recipient.
	agent := lib.DevSigner("payout-agent")
	code, dlg := e.call("POST", "/v1/delegations", staffH("stf_admin"), map[string]any{
		"agent_did": agent.DID, "tools": []string{"treasury.pay"}, "per_tx_usd": 250, "per_period_usd": 5000, "period_secs": 604800})
	e.expect(201, code, dlg, "delegation")
	if code, out := e.call("POST", "/v1/delegations", staffH("stf_rev"), map[string]any{"agent_did": agent.DID, "tools": []string{"treasury.pay"}}); code != 403 {
		t.Fatalf("reviewer issued a delegation: %d %v", code, out)
	}
	th := dlg["token_hash"].(string)
	_, pc := e.call("POST", "/internal/payout-context", internalH, map[string]any{"case_id": caseID, "token_hash": th})
	if pc["approval_valid"] != true || pc["amount_cents"] != 18000.0 || pc["recipient_verified"] != false || pc["delegation_known"] != true {
		t.Fatalf("payout context: %v", pc)
	}
	// The token the API minted authorises exactly what its caps say.
	rawTok, _ := decodeToken(dlg["token"].(string))
	pubKey, _ := lib.PubFromDID(e.app.charityDID)
	cents180, period := int64(18000), int64(18000)
	if v := delegation.Authorize(pubKey, rawTok, delegation.Request{Tool: "treasury.pay", Now: timeNow(), AmountCents: &cents180, PeriodTotalCents: &period, ApprovalValid: true, RecipientVerified: false}); v.FailedCheck != "recipient_verified" {
		t.Fatalf("expected recipient_verified failure, got %+v", v)
	}
	code, out := e.call("POST", "/v1/applications/"+caseID+"/verify-identity", staffH("stf_rev"), nil)
	e.expect(200, code, out, "verify identity")
	_, pc = e.call("POST", "/internal/payout-context", internalH, map[string]any{"case_id": caseID, "token_hash": th})
	if pc["recipient_verified"] != true {
		t.Fatalf("payout context after verification: %v", pc)
	}

	reserve := map[string]any{"case_id": caseID, "idempotency_key": "k1", "rail": "me-treasury"}
	code, r1 := e.call("POST", "/internal/payouts/reserve", internalH, reserve)
	e.expect(200, code, r1, "reserve")
	_, r2 := e.call("POST", "/internal/payouts/reserve", internalH, reserve)
	if r1["payout_id"] != r2["payout_id"] || r2["existing"] != true {
		t.Fatalf("a retry created a second payout: %v %v", r1, r2)
	}
	code, out = e.call("POST", "/internal/payouts/"+r1["payout_id"].(string)+"/complete", internalH, map[string]any{"status": "sent", "tx_ref": "TX-1", "log_index": 5})
	e.expect(200, code, out, "complete")
	_, pc = e.call("POST", "/internal/payout-context", internalH, map[string]any{"case_id": caseID, "token_hash": th})
	if pc["approval_valid"] != false || pc["already_paid"] != true {
		t.Fatalf("approval must be spent after payout: %v", pc)
	}
	if code, out = e.call("POST", "/internal/payouts/reserve", internalH, map[string]any{"case_id": caseID, "idempotency_key": "k2", "rail": "me-treasury"}); code != 200 || out["existing"] != true || out["status"] != "sent" {
		t.Fatalf("second reserve after payment: %d %v", code, out)
	}

	// Donor tracking follows the money from the donation to the payout.
	code, tr := e.call("GET", "/track/"+token, nil, nil)
	e.expect(200, code, tr, "track")
	if tr["paid_out"] != 180.0 {
		t.Fatalf("tracking paid_out: %v", tr["paid_out"])
	}
	// The signed approval for the paid case comes back so the browser can check it.
	if aps, _ := tr["approvals"].([]any); len(aps) != 1 {
		t.Fatalf("tracking approvals: %v", tr["approvals"])
	} else if ap, _ := aps[0].(map[string]any)["approval"].(map[string]any); ap["sig"] == "" || ap["sig"] == nil {
		t.Fatalf("tracking approval has no signature: %v", ap)
	}
	if code, _ := e.call("GET", "/track/trk_wrong", nil, nil); code != 404 {
		t.Fatalf("unknown tracking token: %d", code)
	}
	_, tre := e.call("GET", "/v1/treasury", nil, nil)
	if tre["donated"] != 500.0 || tre["paid_out"] != 180.0 || tre["balance"] != 320.0 {
		t.Fatalf("treasury: %v", tre)
	}
	_, ap := e.call("GET", "/v1/applications/"+caseID, hdr, nil)
	if ap["status"] != "paid" || ap["payout"] == nil {
		t.Fatalf("application view: %v", ap)
	}

	// Revocation is immediate.
	code, out = e.call("POST", "/v1/delegations/"+dlg["id"].(string)+"/revoke", staffH("stf_admin"), nil)
	e.expect(200, code, out, "revoke")
	_, pc = e.call("POST", "/internal/payout-context", internalH, map[string]any{"case_id": caseID, "token_hash": th})
	if pc["revoked"] != true {
		t.Fatalf("revoked flag: %v", pc)
	}
}

func TestHumanReviewAndAppeal(t *testing.T) {
	e := setup(t)
	e.publishRent()
	e.call("POST", "/v1/donations", nil, map[string]any{"program": "emergency-rent", "amount": 1000})

	// 240 is over the $200 threshold: decided, but no approval until a named person signs off.
	caseID, _, dec := e.apply(facts(100, 3, 240))
	if dec["outcome"] != "approved" || dec["needs_human"] != true {
		t.Fatalf("decision: %v", dec)
	}
	_, pc := e.call("POST", "/internal/payout-context", internalH, map[string]any{"case_id": caseID, "token_hash": "x"})
	if pc["approval_valid"] == true || pc["approval"] != nil {
		t.Fatalf("approval issued before review: %v", pc)
	}
	if q := e.list("/v1/review-queue", staffH("stf_rev")); len(q) != 1 || q[0]["case_id"] != caseID {
		t.Fatalf("review queue: %v", q)
	}
	code, out := e.call("POST", "/v1/decisions/"+dec["id"].(string)+"/review", staffH("stf_rev"), map[string]any{"approve": true})
	e.expect(200, code, out, "review")
	_, pc = e.call("POST", "/internal/payout-context", internalH, map[string]any{"case_id": caseID, "token_hash": "x"})
	if pc["approval_valid"] != true {
		t.Fatalf("no approval after review: %v", pc)
	}
	if got := e.log.types(caseID); len(got) != 2 {
		t.Fatalf("expected decision + review records, got %v", got)
	}
	if code, _ = e.call("POST", "/v1/decisions/"+dec["id"].(string)+"/review", staffH("stf_rev"), map[string]any{"approve": true}); code != 409 {
		t.Fatalf("second review accepted: %d", code)
	}

	// A declined case can be appealed; an overturn needs a named reviewer and yields a normal approval.
	caseID2, hdr2, dec2 := e.apply(facts(400, 2, 100))
	if dec2["outcome"] != "denied" || dec2["reason_code"] != "income_too_high" || dec2["reason_text"] != "Monthly income is $300 or more." {
		t.Fatalf("denied decision: %v", dec2)
	}
	if code, _ = e.call("POST", "/v1/applications/"+caseID+"/appeal", hdrFor(e, caseID), map[string]any{"reason": "x"}); code == 200 {
		t.Fatal("approved case appealed")
	}
	code, ap := e.call("POST", "/v1/applications/"+caseID2+"/appeal", hdr2, map[string]any{"reason": "My income dropped last week"})
	e.expect(201, code, ap, "appeal")
	if code, out = e.call("POST", "/v1/appeals/"+ap["id"].(string)+"/resolve", staffH("stf_rev"), map[string]any{"outcome": "overturned"}); code != 400 {
		t.Fatalf("overturn without amount: %d %v", code, out)
	}
	code, out = e.call("POST", "/v1/appeals/"+ap["id"].(string)+"/resolve", staffH("stf_rev"), map[string]any{"outcome": "overturned", "amount_usd": 100, "reason": "income changed"})
	e.expect(200, code, out, "resolve")
	_, pc = e.call("POST", "/internal/payout-context", internalH, map[string]any{"case_id": caseID2, "token_hash": "x"})
	if pc["approval_valid"] != true || pc["amount_cents"] != 10000.0 {
		t.Fatalf("approval after overturn: %v", pc)
	}
	types := e.log.types(caseID2)
	if len(types) != 3 || types[1] != "appeal.opened" || types[2] != "appeal.resolved" {
		// order: case.decision, appeal.opened, appeal.resolved
		t.Fatalf("log trail: %v", types)
	}
	// No personal data on the public log.
	for _, e := range e.log.entries {
		b, _ := json.Marshal(e.Record)
		for _, pii := range []string{"+254700000000", "Test Person", "income dropped"} {
			if bytes.Contains(b, []byte(pii)) {
				t.Fatalf("personal data %q reached the public log: %s", pii, b)
			}
		}
	}
}

func TestInsufficientFundsAndAuth(t *testing.T) {
	e := setup(t)
	e.publishRent()
	caseID, _, _ := e.apply(facts(100, 1, 120))
	code, out := e.call("POST", "/internal/payouts/reserve", internalH, map[string]any{"case_id": caseID, "idempotency_key": "k", "rail": "r"})
	e.expect(409, code, out, "reserve with an empty pool")
	if code, _ = e.call("POST", "/internal/payouts/reserve", nil, map[string]any{}); code != 401 {
		t.Fatalf("internal endpoint open without token: %d", code)
	}
	if code, _ = e.call("GET", "/v1/cases", map[string]string{"Authorization": "Bearer stf"}, nil); code != 401 {
		t.Fatalf("staff endpoint open without X-Staff-Id: %d", code)
	}
	if code, _ = e.call("GET", "/v1/cases", map[string]string{"X-Staff-Id": "stf_admin"}, nil); code != 401 {
		t.Fatalf("staff endpoint open without bearer: %d", code)
	}
	// Facts outside the schema are rejected before they reach a rule.
	code, out = e.call("POST", "/v1/applications", nil, map[string]any{"program": "emergency-rent", "facts": map[string]any{"monthly_income_usd": 1, "is_admin": true}})
	e.expect(422, code, out, "unknown fact")
	_ = strconv.Itoa
}
