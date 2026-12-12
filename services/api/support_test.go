package main

import (
	"context"
	"fmt"
	"strings"
	"testing"
)

// The operator-wide switches turn a channel off for every applicant, whatever each one chose, and a case with
// nothing left to use is not counted against its daily cap.
func TestOperatorSwitchesTurnChannelsOffForEveryone(t *testing.T) {
	e := setup(t)
	e.publishRent()
	caseID, hdr := e.applyContact(map[string]any{"phone": "+254700000000", "email": "amina@example.org"})
	for _, tc := range []struct{ sms, email, want string }{
		{"", "", "[sms email]"},
		{"0", "", "[email]"},
		{"", "off", "[sms]"},
	} {
		t.Setenv("SMS_ENABLED", tc.sms)
		t.Setenv("EMAIL_ENABLED", tc.email)
		code, out := e.notifyLookup(caseID, hdr)
		e.expect(200, code, out, "lookup")
		if fmt.Sprint(out["channels"]) != tc.want {
			t.Fatalf("SMS_ENABLED=%q EMAIL_ENABLED=%q: channels %v, want %s", tc.sms, tc.email, out["channels"], tc.want)
		}
	}
	var before, after int
	e.queryRow(`SELECT count(*) FROM sms_sends`, &before)
	t.Setenv("SMS_ENABLED", "false")
	t.Setenv("EMAIL_ENABLED", "no")
	if code, out := e.notifyLookup(caseID, hdr); code != 404 {
		t.Fatalf("everything off: %d %v", code, out)
	}
	e.queryRow(`SELECT count(*) FROM sms_sends`, &after)
	if after != before {
		t.Fatalf("a refused lookup was counted against the daily cap (%d -> %d)", before, after)
	}
}

func TestStaffCanBeAddedOnlyByAnAdmin(t *testing.T) {
	e := setup(t)
	body := map[string]any{"display_name": "  Ada Obi ", "role": "reviewer"}
	for _, who := range []string{"stf_rev", "stf_lead"} {
		if code, _ := e.call("POST", "/v1/staff", staffH(who), body); code != 403 {
			t.Fatalf("%s added staff: %d", who, code)
		}
	}
	if code, _ := e.call("POST", "/v1/staff", nil, body); code != 401 {
		t.Fatalf("anonymous: %d", code)
	}
	code, out := e.call("POST", "/v1/staff", staffH("stf_admin"), body)
	e.expect(201, code, out, "add")
	id, _ := out["id"].(string)
	if !strings.HasPrefix(id, "stf_") || out["display_name"] != "Ada Obi" || out["role"] != "reviewer" {
		t.Fatalf("added %v", out)
	}
	for name, b := range map[string]map[string]any{
		"unknown role": {"display_name": "X", "role": "owner"},
		"no role":      {"display_name": "X"},
		"empty name":   {"display_name": "  ", "role": "admin"},
		"long name":    {"display_name": strings.Repeat("x", 81), "role": "admin"},
		"newline":      {"display_name": "a\nb", "role": "admin"},
		"extra field":  {"display_name": "X", "role": "admin", "id": "stf_admin"},
	} {
		if code, out := e.call("POST", "/v1/staff", staffH("stf_admin"), b); code != 400 {
			t.Errorf("%s: %d %v", name, code, out)
		}
	}
	// The new person exists, with no passkeys, and shows in the staff list.
	found := false
	for _, s := range e.list("/v1/staff", staffH("stf_admin")) {
		if s["id"] == id {
			found = s["role"] == "reviewer" && fmt.Sprint(s["passkeys"]) == "0"
		}
	}
	if !found {
		t.Fatal("added person not in the staff list")
	}
}

func TestSupportCanChangeHowAnApplicantIsReached(t *testing.T) {
	e := setup(t)
	e.publishRent()
	caseID, hdr := e.applyContact(map[string]any{"phone": "+254700000000"})
	path := "/v1/cases/" + caseID + "/contact"

	// A reviewer sees masked hints only.
	code, out := e.call("GET", path, staffH("stf_rev"), nil)
	e.expect(200, code, out, "view")
	if out["has_phone"] != true || out["has_email"] != false || strings.Contains(fmt.Sprint(out), "254700000000") {
		t.Fatalf("view %v", out)
	}
	if code, _ := e.call("GET", path, nil, nil); code != 401 {
		t.Fatalf("anonymous view: %d", code)
	}
	if code, _ := e.call("GET", "/v1/cases/case_NOPE/contact", staffH("stf_rev"), nil); code != 404 {
		t.Fatalf("unknown case: %d", code)
	}

	// A reviewer can set an email address and switch channels, but not the phone number.
	code, out = e.call("POST", path, staffH("stf_rev"), map[string]any{"email_address": "Amina@Example.org"})
	e.expect(200, code, out, "set email")
	if out["email"] != true || out["has_email"] != true || strings.Contains(fmt.Sprint(out), "example.org") && !strings.Contains(fmt.Sprint(out["email_hint"]), "•") {
		t.Fatalf("after email %v", out)
	}
	code, out = e.call("POST", path, staffH("stf_rev"), map[string]any{"sms": false})
	e.expect(200, code, out, "texts off")
	if lookup, _ := e.notifyLookup(caseID, hdr); lookup != 200 {
		t.Fatalf("email should still work: %d", lookup)
	}
	if code, _ := e.call("POST", path, staffH("stf_rev"), map[string]any{"phone": "+254711111111"}); code != 403 {
		t.Fatalf("reviewer changed a phone number: %d", code)
	}
	if code, _ := e.call("POST", path, staffH("stf_rev"), map[string]any{}); code != 400 {
		t.Fatalf("empty change: %d", code)
	}
	if code, _ := e.call("POST", path, staffH("stf_rev"), map[string]any{"email": true, "email_address": ""}); code != 400 {
		t.Fatalf("email on with no address: %d", code)
	}

	// An admin can change the phone number; it is checked, sealed, and what the gateway now texts.
	for _, bad := range []string{"0700000000", "+0123456789", "+25470", "abc", ""} {
		if code, _ := e.call("POST", path, staffH("stf_admin"), map[string]any{"phone": bad}); code != 400 {
			t.Errorf("phone %q accepted: %d", bad, code)
		}
	}
	code, out = e.call("POST", path, staffH("stf_admin"), map[string]any{"phone": "+254711111111", "sms": true})
	e.expect(200, code, out, "change phone")
	_, look := e.notifyLookup(caseID, hdr)
	if look["phone"] != "+254711111111" || fmt.Sprint(look["channels"]) != "[sms email]" {
		t.Fatalf("lookup after change: %v", look)
	}
	var raw []byte
	e.queryRow(`SELECT phone_enc FROM recipients ORDER BY created_at DESC LIMIT 1`, &raw)
	if strings.Contains(string(raw), "254711111111") {
		t.Fatal("phone stored in the clear")
	}

	// Every change was audited with who, which case and which fields, and without any value.
	var n int
	var detail string
	e.queryRow(`SELECT count(*), COALESCE(max(detail),'') FROM staff_auth_events WHERE kind='case_contact_changed' AND detail LIKE '`+caseID+`%'`, &n, &detail)
	if n < 3 || strings.Contains(detail, "254711111111") || strings.Contains(detail, "example.org") {
		t.Fatalf("audit: %d events, detail %q", n, detail)
	}
}

func TestSupportCanGiveANewAccessCode(t *testing.T) {
	e := setup(t)
	e.publishRent()
	caseID, hdr := e.applyContact(map[string]any{"phone": "+254700000000"})
	path := "/v1/cases/" + caseID + "/access-code"
	if code, _ := e.call("POST", path, nil, map[string]any{}); code != 401 {
		t.Fatalf("anonymous: %d", code)
	}
	if code, _ := e.call("POST", "/v1/cases/case_NOPE/access-code", staffH("stf_rev"), map[string]any{}); code != 404 {
		t.Fatalf("unknown case: %d", code)
	}
	code, out := e.call("POST", path, staffH("stf_rev"), map[string]any{})
	e.expect(200, code, out, "new code")
	tok, _ := out["access_token"].(string)
	if !strings.HasPrefix(tok, "acc_") || tok == hdr["X-Access-Token"] {
		t.Fatalf("token %q", tok)
	}
	if code, _ := e.notifyLookup(caseID, hdr); code != 404 {
		t.Fatalf("the old code must stop working: %d", code)
	}
	if code, out := e.notifyLookup(caseID, map[string]string{"X-Access-Token": tok}); code != 200 {
		t.Fatalf("the new code must work: %d %v", code, out)
	}
	var n int
	var detail string
	e.queryRow(`SELECT count(*), COALESCE(max(detail),'') FROM staff_auth_events WHERE kind='case_access_code_reset'`, &n, &detail)
	if n != 1 || detail != caseID || strings.Contains(detail, tok) {
		t.Fatalf("audit: %d %q", n, detail)
	}
}

func TestStaffCanSeePayoutsDonationsAndSettings(t *testing.T) {
	e := setup(t)
	for _, p := range []string{"/v1/payouts", "/v1/donations"} {
		if code, _ := e.call("GET", p, nil, nil); code != 401 {
			t.Fatalf("%s anonymous: %d", p, code)
		}
		if code, out := e.call("GET", p, staffH("stf_rev"), nil); code != 200 {
			t.Fatalf("%s: %d %v", p, code, out)
		}
	}
	if code, _ := e.call("GET", "/v1/settings", staffH("stf_rev"), nil); code != 403 {
		t.Fatalf("settings for a reviewer: %d", code)
	}
	t.Setenv("SMS_ENABLED", "0")
	t.Setenv("SMS_MAX_PER_CASE_PER_DAY", "7")
	code, out := e.call("GET", "/v1/settings", staffH("stf_admin"), nil)
	e.expect(200, code, out, "settings")
	if out["sms_enabled"] != false || out["email_enabled"] != true || fmt.Sprint(out["max_messages_per_case_per_day"]) != "7" {
		t.Fatalf("settings %v", out)
	}
}

// queryRow reads one row straight from the database, for checks on what is stored.
func (e *env) queryRow(q string, dest ...any) {
	e.t.Helper()
	if err := e.app.db.QueryRow(context.Background(), q).Scan(dest...); err != nil {
		e.t.Fatal(err)
	}
}
