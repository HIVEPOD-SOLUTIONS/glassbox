package main

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
)

// meEnv turns the ME ID check on against a fake ME REST endpoint whose answer the test controls
// (the exact live JSON shape, see liveShape).
func meEnv(t *testing.T, min string) (*env, *fakeME, func(code int, body string)) {
	t.Helper()
	f := &fakeME{}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	t.Setenv("ME_ID_REQUIRED", "1")
	t.Setenv("ME_REST_URL", srv.URL)
	t.Setenv("ME_ID_MIN_KYC", min)
	e := setup(t)
	if e.app.meID == nil {
		t.Fatal("the check should be on")
	}
	return e, f, f.set
}

// answer makes the fake say that address has an ME ID with this status and level.
func answer(f *fakeME, address, status, kyc string) { f.set(200, liveShape(address, status, kyc)) }

func TestMEIDAtApplicationCreationAndPut(t *testing.T) {
	e, f, _ := meEnv(t, "KYC_LEVEL_ONE")
	e.publishRent()
	apply := func(addr string) (int, map[string]any) {
		return e.call("POST", "/v1/applications", nil, map[string]any{"program": "emergency-rent", "phone": "+1", "name": "x", "payout_address": addr})
	}
	addr := testAddr

	answer(f, addr, "DID_STATUS_ACTIVE", "KYC_LEVEL_TWO")
	code, out := apply(addr)
	e.expect(201, code, out, "active ME ID accepted")

	// No ME ID, inactive, too low: plain 400s.
	f.set(404, `{"code":5,"message":"not found"}`)
	code, out = apply(addr)
	e.expect(400, code, out, "no ME ID")
	if msg, _ := out["error"].(string); !strings.Contains(msg, "no ME ID") {
		t.Fatalf("%v", out)
	}
	answer(f, addr, "DID_STATUS_FROZEN", "KYC_LEVEL_TWO")
	code, out = apply(addr)
	e.expect(400, code, out, "inactive ME ID")
	answer(f, addr, "DID_STATUS_ACTIVE", "KYC_LEVEL_NONE")
	code, out = apply(addr)
	e.expect(400, code, out, "KYC too low")
	answer(f, addr, "DID_STATUS_ACTIVE", "KYC_LEVEL_NINE")
	code, out = apply(addr)
	e.expect(400, code, out, "unknown KYC level fails closed")

	// Lookup cannot be made: 503, never accepted, and nothing was stored.
	f.set(500, `oops`)
	code, out = apply(addr)
	e.expect(503, code, out, "lookup failure")
	if msg, _ := out["error"].(string); !strings.Contains(msg, "try again later") {
		t.Fatalf("%v", out)
	}
	var n int
	e.app.db.QueryRow(context.Background(), `SELECT count(*) FROM recipients WHERE payout_address IS NOT NULL`).Scan(&n)
	if n != 1 {
		t.Fatalf("only the accepted application may have stored an address, found %d", n)
	}

	// Applications without an address are unaffected.
	f.set(500, `oops`)
	code, out = e.call("POST", "/v1/applications", nil, map[string]any{"program": "emergency-rent", "phone": "+1", "name": "x"})
	e.expect(201, code, out, "no address, no check")

	// PUT payout-address applies the same rules.
	answer(f, addr, "DID_STATUS_ACTIVE", "KYC_LEVEL_TWO")
	caseID, hdr := e.applyWith(nil)
	put := func(a string) (int, map[string]any) {
		return e.call("PUT", "/v1/applications/"+caseID+"/payout-address", hdr, map[string]any{"payout_address": a})
	}
	code, out = put(addr)
	e.expect(200, code, out, "put active")
	f.set(404, `{}`)
	code, out = put("me1zzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzz")
	e.expect(400, code, out, "put no ME ID")
	answer(f, "me1zzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzz", "DID_STATUS_ACTIVE", "KYC_LEVEL_NONE")
	code, out = put("me1zzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzz")
	e.expect(400, code, out, "put KYC too low")
	f.set(503, ``)
	code, out = put(addr)
	e.expect(503, code, out, "put lookup failure")
}

func TestMEIDRecheckedBeforePaying(t *testing.T) {
	e, f, _ := meEnv(t, "KYC_LEVEL_ONE")
	e.publishRent()
	addr := testAddr
	answer(f, addr, "DID_STATUS_ACTIVE", "KYC_LEVEL_TWO")
	caseID, hdr := e.applyWith(&addr)
	e.decide(caseID, hdr)
	code, don := e.call("POST", "/v1/donations", nil, map[string]any{"program": "emergency-rent", "amount": 500, "currency": "USD"})
	e.expect(201, code, don, "donation")
	path := "/internal/payouts/chain-recipient?case_id=" + caseID

	code, rec := e.call("GET", path, internalH, nil)
	e.expect(200, code, rec, "recipient while the ME ID is good")

	// Identity lapses between approval and payout: a distinct, machine-readable refusal.
	answer(f, addr, "DID_STATUS_SUSPENDED", "KYC_LEVEL_TWO")
	code, out := e.call("GET", path, internalH, nil)
	e.expect(403, code, out, "lapsed ME ID")
	if out["code"] != "me_id_refused" || out["recipient"] != nil || out["salt"] != nil {
		t.Fatalf("refusal must carry the code and reveal nothing: %v", out)
	}
	answer(f, addr, "DID_STATUS_ACTIVE", "KYC_LEVEL_NONE")
	code, out = e.call("GET", path, internalH, nil)
	e.expect(403, code, out, "KYC dropped")

	// Cannot check: fail closed, with a different code.
	f.set(500, `x`)
	code, out = e.call("GET", path, internalH, nil)
	e.expect(503, code, out, "lookup failure")
	if out["code"] != "me_id_unavailable" || out["recipient"] != nil {
		t.Fatalf("%v", out)
	}

	// Back to good: the payout can proceed.
	answer(f, addr, "DID_STATUS_ACTIVE", "KYC_LEVEL_TWO")
	code, rec = e.call("GET", path, internalH, nil)
	e.expect(200, code, rec, "recipient after recovery")

	// A failed payout keeps its reason.
	code, r1 := e.call("POST", "/internal/payouts/reserve", internalH, map[string]any{"case_id": caseID, "idempotency_key": "k", "rail": "me-treasury"})
	e.expect(200, code, r1, "reserve")
	code, out = e.call("POST", "/internal/payouts/"+r1["payout_id"].(string)+"/complete", internalH, map[string]any{"status": "failed", "reason": "the recipient's ME ID check failed: lapsed"})
	e.expect(200, code, out, "complete failed")
	var status string
	var reason *string
	if err := e.app.db.QueryRow(context.Background(), `SELECT status, failure_reason FROM payouts WHERE id=$1`, r1["payout_id"]).Scan(&status, &reason); err != nil {
		t.Fatal(err)
	}
	if status != "failed" || reason == nil || !strings.Contains(*reason, "ME ID") {
		t.Fatalf("status %s reason %v", status, reason)
	}
}

// Staff see where a case's wallet stands with ME ID, and never the address itself.
func TestStaffCaseListShowsWalletStateButNotTheAddress(t *testing.T) {
	e, f, _ := meEnv(t, "KYC_LEVEL_TWO")
	e.publishRent()
	answer(f, testAddr, "DID_STATUS_ACTIVE", "KYC_LEVEL_TWO")
	withWallet, _ := e.applyWith(&[]string{testAddr}[0])
	withoutWallet, _ := e.applyWith(nil)

	rows := e.list("/v1/cases", staffH("stf_rev"))
	byID := map[string]map[string]any{}
	for _, r := range rows {
		byID[r["case_id"].(string)] = r
	}
	w := byID[withWallet]
	if w["has_wallet"] != true {
		t.Fatalf("has_wallet: %v", w)
	}
	st, _ := w["wallet"].(map[string]any)
	if st["state"] != "active" || st["kyc_level"] != "KYC_LEVEL_TWO" || st["region_id"] != "me_earth" || st["qualifies"] != true {
		t.Fatalf("wallet state: %v", w["wallet"])
	}
	if n := byID[withoutWallet]; n["has_wallet"] != false || n["wallet"] != nil {
		t.Fatalf("a case with no wallet: %v", n)
	}
	// the address must not appear anywhere in the staff list
	raw, _ := json.Marshal(rows)
	if strings.Contains(string(raw), testAddr) {
		t.Fatal("the payout address leaked into the staff case list")
	}

	// A Hub outage on the next look (after the cache expires) is "unknown", never "none", and the list still loads.
	e.app.meCache = meIDCache{}
	f.set(500, `oops`)
	rows = e.list("/v1/cases", staffH("stf_rev"))
	for _, r := range rows {
		if r["case_id"] == withWallet {
			if s, _ := r["wallet"].(map[string]any); s["state"] != "unknown" {
				t.Fatalf("outage: %v", r["wallet"])
			}
		}
	}
}

func TestWalletStatesCacheAndKinds(t *testing.T) {
	f := &fakeME{}
	srv := httptest.NewServer(f)
	defer srv.Close()
	a := &App{meLookup: &MEIDChecker{RESTURL: srv.URL}}
	ctx := context.Background()
	if (&App{}).walletStates(ctx, []string{liveAddr}) != nil {
		t.Fatal("not configured: want nil")
	}

	f.set(200, liveShape(liveAddr, "DID_STATUS_ACTIVE", "KYC_LEVEL_TWO"))
	got := a.walletStates(ctx, []string{liveAddr, liveAddr, "cosmos1abcdefghijkl"})
	if got[liveAddr]["state"] != "active" || got["cosmos1abcdefghijkl"]["state"] != "other_chain" {
		t.Fatalf("%v", got)
	}
	if f.calls != 1 {
		t.Fatalf("the same address twice and a foreign one must cost one Hub call, got %d", f.calls)
	}
	// a second look inside the cache window does not ask again
	a.walletStates(ctx, []string{liveAddr})
	if f.calls != 1 {
		t.Fatalf("cached: want 1 call, got %d", f.calls)
	}
	// no ME ID (the live Hub's 500 body) and an outage
	a.meCache = meIDCache{}
	f.set(500, `{"code":2,"message":"codespace did code 111: DID not found","details":[]}`)
	if s := a.walletStates(ctx, []string{liveAddr})[liveAddr]["state"]; s != "none" {
		t.Fatalf("no ME ID: %v", s)
	}
	a.meCache = meIDCache{}
	f.set(500, `oops`)
	if s := a.walletStates(ctx, []string{liveAddr})[liveAddr]["state"]; s != "unknown" {
		t.Fatalf("outage: %v", s)
	}
	// failures are not cached
	f.set(200, liveShape(liveAddr, "DID_STATUS_ACTIVE", "KYC_LEVEL_TWO"))
	if s := a.walletStates(ctx, []string{liveAddr})[liveAddr]["state"]; s != "active" {
		t.Fatalf("recovery after an outage: %v", s)
	}
}
