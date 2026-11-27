package main

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

const testAddr = "me1qqqsyqcyq5rqwzqfpg9scrgwpugpzysnzs23v9"

// applyWith is apply() with a payout address (or none) and without the auth detours.
func (e *env) applyWith(addr *string) (caseID string, hdr map[string]string) {
	e.t.Helper()
	body := map[string]any{"program": "emergency-rent", "channel": "web", "phone": "+254700000000", "name": "Test Person", "facts": facts(150, 2, 180)}
	if addr != nil {
		body["payout_address"] = *addr
	}
	code, out := e.call("POST", "/v1/applications", nil, body)
	e.expect(201, code, out, "create application")
	caseID = out["id"].(string)
	hdr = map[string]string{"X-Access-Token": out["access_token"].(string)}
	return
}

func (e *env) decide(caseID string, hdr map[string]string) {
	e.t.Helper()
	code, out := e.call("POST", "/v1/applications/"+caseID+"/confirm", hdr, map[string]any{})
	e.expect(200, code, out, "confirm")
	code, out = e.call("POST", "/v1/evaluate/"+caseID, hdr, nil)
	e.expect(200, code, out, "evaluate")
}

func (e *env) approvalCommitment(caseID string) string {
	e.t.Helper()
	code, pc := e.call("POST", "/internal/payout-context", internalH, map[string]any{"case_id": caseID, "token_hash": "none"})
	e.expect(200, code, pc, "payout-context")
	ap, _ := pc["approval"].(map[string]any)
	if ap == nil {
		e.t.Fatalf("no approval: %v", pc)
	}
	return ap["recipient_commitment"].(string)
}

func sha(parts ...string) string {
	h := sha256.New()
	for _, p := range parts {
		h.Write([]byte(p))
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil))
}

func TestPayoutAddressValidation(t *testing.T) {
	// Pure checks first (no database needed).
	good := []string{testAddr, "cosmos1abcdef", strings.Repeat("a", 83) + "1" + strings.Repeat("b", 6)}
	for _, s := range good {
		if err := validatePayoutAddress(s); err != nil {
			t.Errorf("%q should be accepted: %v", s, err)
		}
	}
	bad := []string{"", " ", "me1abc", "ME1QQQSYQCYQ5RQWZQFPG9SCRGWPUGPZYSNZS23V9", "me1qqq syqcyq5", "me1qqqsyqcyq5\n", "me1qqqsyq\x00cyq5", "me-1qqqsyqcyq5", "meqqqsyqcyq5rqw",
		strings.Repeat("a", 129), "me1qqqsyqcyq5é", "1qqqsyqcyq5"}
	for _, s := range bad {
		if err := validatePayoutAddress(s); err == nil {
			t.Errorf("%q should be rejected", s)
		}
	}
}

func TestPayoutAddressRejectedAtApply(t *testing.T) {
	e := setup(t)
	e.publishRent()
	for _, bad := range []string{"", "has space1abcdefgh", "UPPER1abcdefgh", strings.Repeat("a", 130)} {
		code, out := e.call("POST", "/v1/applications", nil, map[string]any{"program": "emergency-rent", "phone": "+1", "name": "x", "payout_address": bad})
		e.expect(400, code, out, "bad address "+bad)
		if msg, _ := out["error"].(string); !strings.Contains(msg, "payout_address") {
			t.Fatalf("message should name the field in plain language: %v", out)
		}
	}
}

func TestCommitmentUsesAddressWhenSetAndRowIDOtherwise(t *testing.T) {
	e := setup(t)
	e.publishRent()

	// With an address: commitment == sha256(salt || address || case_id), the contract's rule.
	addr := testAddr
	withAddr, hdr := e.applyWith(&addr)
	e.decide(withAddr, hdr)
	com := e.approvalCommitment(withAddr)

	code, rec := e.call("GET", "/internal/payouts/chain-recipient?case_id="+withAddr, internalH, nil)
	e.expect(200, code, rec, "chain-recipient")
	if rec["recipient"] != addr {
		t.Fatalf("recipient: %v", rec)
	}
	salt, err := base64.StdEncoding.DecodeString(rec["salt"].(string))
	if err != nil || len(salt) != 32 {
		t.Fatalf("salt: %v %v", rec["salt"], err)
	}
	if got := sha(string(salt), addr, withAddr); got != com {
		t.Fatalf("commitment %s != sha256(salt||address||case) %s", com, got)
	}

	// Without an address: unchanged behaviour (salt || recipient row id || case id), and the
	// internal endpoint reveals nothing.
	without, hdr2 := e.applyWith(nil)
	e.decide(without, hdr2)
	com2 := e.approvalCommitment(without)
	if code, out := e.call("GET", "/internal/payouts/chain-recipient?case_id="+without, internalH, nil); code != 404 {
		t.Fatalf("no address: want 404 got %d %v", code, out)
	}
	var rcpID string
	var saltEnc []byte
	if err := e.app.tx(context.Background(), func(tx pgx.Tx) error {
		return tx.QueryRow(context.Background(), `SELECT r.id, r.salt_enc FROM applications ap JOIN recipients r ON r.id=ap.recipient_id WHERE ap.id=$1`, without).Scan(&rcpID, &saltEnc)
	}); err != nil {
		t.Fatal(err)
	}
	s2, err := e.app.vault.Open(saltEnc, rcpID)
	if err != nil {
		t.Fatal(err)
	}
	if got := sha(string(s2), rcpID, without); got != com2 {
		t.Fatalf("legacy commitment changed: %s vs %s", com2, got)
	}
}

func TestChainRecipientAuthAnd404s(t *testing.T) {
	e := setup(t)
	e.publishRent()
	addr := testAddr
	caseID, hdr := e.applyWith(&addr)
	path := "/internal/payouts/chain-recipient?case_id=" + caseID

	// 401 without the internal token (and with the staff or applicant credentials instead).
	for name, h := range map[string]map[string]string{"none": nil, "staff": staffH("stf_admin"), "applicant": hdr, "wrong": {"Authorization": "Bearer nope"}} {
		if code, out := e.call("GET", path, h, nil); code != 401 {
			t.Fatalf("%s credentials: want 401 got %d %v", name, code, out)
		}
	}
	// Address but no approval yet: 404.
	if code, out := e.call("GET", path, internalH, nil); code != 404 {
		t.Fatalf("before approval: want 404 got %d %v", code, out)
	}
	// Unknown case and missing case_id.
	if code, _ := e.call("GET", "/internal/payouts/chain-recipient?case_id=case_nope", internalH, nil); code != 404 {
		t.Fatalf("unknown case: %d", code)
	}
	if code, _ := e.call("GET", "/internal/payouts/chain-recipient", internalH, nil); code != 400 {
		t.Fatalf("missing case_id: %d", code)
	}

	e.decide(caseID, hdr)
	code, don := e.call("POST", "/v1/donations", nil, map[string]any{"program": "emergency-rent", "amount": 500, "currency": "USD"})
	e.expect(201, code, don, "donation")
	if code, out := e.call("GET", path, internalH, nil); code != 200 {
		t.Fatalf("after approval: %d %v", code, out)
	}
	// Once the payout is sent the endpoint closes again.
	code, r1 := e.call("POST", "/internal/payouts/reserve", internalH, map[string]any{"case_id": caseID, "idempotency_key": "k", "rail": "me-treasury"})
	e.expect(200, code, r1, "reserve")
	if code, out := e.call("GET", path, internalH, nil); code != 200 {
		t.Fatalf("pending payout must still allow the connector to read: %d %v", code, out)
	}
	code, out := e.call("POST", "/internal/payouts/"+r1["payout_id"].(string)+"/complete", internalH, map[string]any{"status": "sent", "tx_ref": "TX"})
	e.expect(200, code, out, "complete")
	if code, out := e.call("GET", path, internalH, nil); code != 404 {
		t.Fatalf("after sent: want 404 got %d %v", code, out)
	}
}

func TestPayoutAddressCannotChangeAfterApproval(t *testing.T) {
	e := setup(t)
	e.publishRent()
	addr := testAddr
	caseID, hdr := e.applyWith(&addr)
	put := func(h map[string]string, a string) (int, map[string]any) {
		return e.call("PUT", "/v1/applications/"+caseID+"/payout-address", h, map[string]any{"payout_address": a})
	}
	other := "me1zzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzz"

	// Before any approval the applicant may correct it; auth and validation apply.
	if code, out := put(map[string]string{"X-Access-Token": "wrong"}, other); code != 401 {
		t.Fatalf("wrong token: %d %v", code, out)
	}
	if code, out := put(hdr, "NOT AN ADDRESS"); code != 400 {
		t.Fatalf("invalid: %d %v", code, out)
	}
	if code, out := put(hdr, other); code != 200 {
		t.Fatalf("change before approval: %d %v", code, out)
	}
	e.decide(caseID, hdr)
	com := e.approvalCommitment(caseID)

	// After the approval exists: a different address is refused with 409, the same one is a no-op.
	if code, out := put(hdr, addr); code != 409 {
		t.Fatalf("change after approval: want 409 got %d %v", code, out)
	}
	if code, out := put(hdr, other); code != 200 {
		t.Fatalf("setting the same address again is a no-op: %d %v", code, out)
	}
	code, rec := e.call("GET", "/internal/payouts/chain-recipient?case_id="+caseID, internalH, nil)
	e.expect(200, code, rec, "chain-recipient")
	salt, _ := base64.StdEncoding.DecodeString(rec["salt"].(string))
	if rec["recipient"] != other || sha(string(salt), other, caseID) != com {
		t.Fatalf("approval no longer matches the stored address: %v", rec)
	}

	// A case approved WITHOUT an address cannot gain one afterwards either.
	c2, h2 := e.applyWith(nil)
	e.decide(c2, h2)
	code, out := e.call("PUT", "/v1/applications/"+c2+"/payout-address", h2, map[string]any{"payout_address": addr})
	e.expect(409, code, out, "add address after approval")
}
