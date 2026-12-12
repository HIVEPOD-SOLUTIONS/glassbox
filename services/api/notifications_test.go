package main

import (
	"context"
	"fmt"
	"strings"
	"testing"
)

// Naming a case is not enough: the agent must hold that case's access token. A wrong token (another
// case's, or a made-up one) gets exactly the answer an unknown case gets, and is not counted.
func TestSMSRecipientNeedsTheCasesOwnAccessToken(t *testing.T) {
	e := setup(t)
	e.publishRent()
	caseA, hdrA, _ := e.apply(facts(150, 2, 180))
	caseB, hdrB, _ := e.apply(facts(120, 2, 150))
	internal := map[string]string{"Authorization": "Bearer int"}
	ask := func(id, tok string) (int, map[string]any) {
		return e.call("POST", "/internal/notify-recipient", internal, map[string]string{"case_id": id, "access_token": tok})
	}
	if code, out := ask(caseA, hdrA["X-Access-Token"]); code != 200 {
		t.Fatalf("own token: %d %v", code, out)
	}
	_, missing := ask("case_NOPE", hdrA["X-Access-Token"])
	for name, tok := range map[string]string{"another case's token": hdrB["X-Access-Token"], "a made-up token": "nope"} {
		code, out := ask(caseA, tok)
		if code != 404 || out["error"] != missing["error"] {
			t.Fatalf("%s: got %d %v, want the same 404 as an unknown case (%v)", name, code, out, missing)
		}
	}
	if code, _ := ask(caseB, hdrB["X-Access-Token"]); code != 200 {
		t.Fatalf("case B with its own token: %d", code)
	}
}

// The gateway asks the API which number to text for a case: the agent never supplies one.
func TestSMSRecipientResolvesTheCasesOwnNumber(t *testing.T) {
	e := setup(t)
	t.Setenv("SMS_MAX_PER_CASE_PER_DAY", "3")
	e.publishRent()
	caseID, hdr, _ := e.apply(facts(150, 2, 180)) // the helper applies with phone +254700000000
	tok := hdr["X-Access-Token"]
	internal := map[string]string{"Authorization": "Bearer int"}

	code, out := e.call("POST", "/internal/notify-recipient", internal, map[string]string{"case_id": caseID, "access_token": tok})
	e.expect(200, code, out, "resolve")
	if out["phone"] != "+254700000000" || fmt.Sprint(out["channels"]) != "[sms]" {
		t.Fatalf("resolved %v, want the case's own number and only the sms channel", out)
	}
	if _, has := out["email"]; has {
		t.Fatalf("no email was given, none should be returned: %v", out)
	}

	// Without the internal token nobody can ask, and an unknown case is a plain 404.
	if code, _ := e.call("POST", "/internal/notify-recipient", nil, map[string]string{"case_id": caseID, "access_token": tok}); code != 401 {
		t.Fatalf("no token: %d", code)
	}
	if code, out := e.call("POST", "/internal/notify-recipient", internal, map[string]string{"case_id": "case_NOPE", "access_token": tok}); code != 404 {
		t.Fatalf("unknown case: %d %v", code, out)
	} else if s, _ := out["error"].(string); strings.Contains(s, "254") {
		t.Fatalf("error leaked a number: %q", s)
	}
	if code, _ := e.call("POST", "/internal/notify-recipient", internal, map[string]string{}); code != 400 {
		t.Fatalf("missing case_id: %d", code)
	}
	if code, _ := e.call("POST", "/internal/notify-recipient", internal, map[string]string{"case_id": caseID}); code != 400 {
		t.Fatalf("missing access_token: %d", code)
	}

	// A case can only be texted so often: the third lookup was allowed (two used so far), the fourth is not.
	e.call("POST", "/internal/notify-recipient", internal, map[string]string{"case_id": caseID, "access_token": tok})
	e.call("POST", "/internal/notify-recipient", internal, map[string]string{"case_id": caseID, "access_token": tok})
	if code, out := e.call("POST", "/internal/notify-recipient", internal, map[string]string{"case_id": caseID, "access_token": tok}); code != 429 {
		t.Fatalf("over the daily cap: %d %v", code, out)
	}
}

func TestSMSMaxPerCasePerDayDefaultsAndRejectsNonsense(t *testing.T) {
	t.Setenv("SMS_MAX_PER_CASE_PER_DAY", "")
	if smsMaxPerCasePerDay() != 5 {
		t.Fatal("default should be 5")
	}
	for _, bad := range []string{"0", "-2", "x", "1.5"} {
		t.Setenv("SMS_MAX_PER_CASE_PER_DAY", bad)
		if smsMaxPerCasePerDay() != 5 {
			t.Fatalf("%q should fall back to 5", bad)
		}
	}
	t.Setenv("SMS_MAX_PER_CASE_PER_DAY", "9")
	if smsMaxPerCasePerDay() != 9 {
		t.Fatal("explicit value ignored")
	}
}

// ---- email and the applicant's choice of channel ----

// applyContact creates a case like e.apply does, with extra request fields (contact details, preferences).
func (e *env) applyContact(extra map[string]any) (caseID string, hdr map[string]string) {
	e.t.Helper()
	body := map[string]any{"program": "emergency-rent", "channel": "web", "name": "Test Person", "facts": facts(150, 2, 180)}
	for k, v := range extra {
		body[k] = v
	}
	code, out := e.call("POST", "/v1/applications", nil, body)
	e.expect(201, code, out, "create application")
	return out["id"].(string), map[string]string{"X-Access-Token": out["access_token"].(string)}
}

func (e *env) notifyLookup(caseID string, hdr map[string]string) (int, map[string]any) {
	return e.call("POST", "/internal/notify-recipient", map[string]string{"Authorization": "Bearer int"}, map[string]string{"case_id": caseID, "access_token": hdr["X-Access-Token"]})
}

// Each channel the applicant gave is on by default, and the lookup returns only the channels that are on.
func TestChannelsFollowWhatTheApplicantGaveAndChose(t *testing.T) {
	e := setup(t)
	e.publishRent()
	for _, tc := range []struct {
		name  string
		extra map[string]any
		want  string
		phone bool
		email bool
	}{
		{"phone only (as before)", map[string]any{"phone": "+254700000000"}, "[sms]", true, false},
		{"email only", map[string]any{"email": "amina@example.org"}, "[email]", false, true},
		{"both given, both on", map[string]any{"phone": "+254700000000", "email": "amina@example.org"}, "[sms email]", true, true},
		{"both given, texts off", map[string]any{"phone": "+254700000000", "email": "amina@example.org", "notify_sms": false}, "[email]", false, true},
		{"both given, email off", map[string]any{"phone": "+254700000000", "email": "amina@example.org", "notify_email": false}, "[sms]", true, false},
	} {
		caseID, hdr := e.applyContact(tc.extra)
		code, out := e.notifyLookup(caseID, hdr)
		e.expect(200, code, out, tc.name)
		if fmt.Sprint(out["channels"]) != tc.want {
			t.Errorf("%s: channels %v, want %s", tc.name, out["channels"], tc.want)
		}
		if _, has := out["phone"]; has != tc.phone {
			t.Errorf("%s: phone present=%v, want %v", tc.name, has, tc.phone)
		}
		if _, has := out["email"]; has != tc.email {
			t.Errorf("%s: email present=%v, want %v", tc.name, has, tc.email)
		}
	}
	// Both off, or nothing given: there is nobody to message, so there is nothing to look up and nothing is counted.
	for name, extra := range map[string]map[string]any{
		"nothing given":  {},
		"everything off": {"phone": "+254700000000", "email": "amina@example.org", "notify_sms": false, "notify_email": false},
	} {
		caseID, hdr := e.applyContact(extra)
		if code, out := e.notifyLookup(caseID, hdr); code != 404 || !strings.Contains(out["error"].(string), "no way to contact") {
			t.Errorf("%s: %d %v", name, code, out)
		}
		var n int
		if err := e.app.db.QueryRow(context.Background(), `SELECT count(*) FROM sms_sends WHERE application_id=$1`, caseID).Scan(&n); err != nil || n != 0 {
			t.Errorf("%s: %d sends counted (%v)", name, n, err)
		}
	}
}

func TestApplyingRefusesContradictionsAndBadAddresses(t *testing.T) {
	e := setup(t)
	e.publishRent()
	for name, extra := range map[string]map[string]any{
		"texts on without a phone":    {"notify_sms": true},
		"email on without an address": {"notify_email": true},
		"not an address":              {"email": "nope"},
		"display name and a list":     {"email": "Amina <a@example.org>, b@example.org"},
		"header injection":            {"email": "a@example.org\r\nBcc: x@example.org"},
		"no dot in the domain":        {"email": "a@localhost"},
	} {
		body := map[string]any{"program": "emergency-rent", "channel": "web", "facts": facts(150, 2, 180)}
		for k, v := range extra {
			body[k] = v
		}
		if code, out := e.call("POST", "/v1/applications", nil, body); code != 400 {
			t.Errorf("%s: %d %v", name, code, out)
		}
	}
}

// The address is sealed like the phone number: the stored column does not contain it.
func TestEmailIsStoredSealed(t *testing.T) {
	e := setup(t)
	e.publishRent()
	caseID, _ := e.applyContact(map[string]any{"phone": "+254700000000", "email": "amina@example.org"})
	var enc []byte
	if err := e.app.db.QueryRow(context.Background(), `SELECT r.email_enc FROM applications ap JOIN recipients r ON r.id=ap.recipient_id WHERE ap.id=$1`, caseID).Scan(&enc); err != nil {
		t.Fatal(err)
	}
	if len(enc) == 0 || strings.Contains(string(enc), "amina") || strings.Contains(string(enc), "example.org") {
		t.Fatalf("email_enc is not sealed: %q", enc)
	}
}

func TestApplicantCanSeeAndChangeTheirChannels(t *testing.T) {
	e := setup(t)
	e.publishRent()
	caseID, hdr := e.applyContact(map[string]any{"phone": "+254700000000"})
	path := "/v1/applications/" + caseID + "/notifications"

	// Only the holder of the case's access token can read or change it.
	if code, _ := e.call("GET", path, nil, nil); code != 401 {
		t.Fatalf("no token: %d", code)
	}
	otherID, otherHdr := e.applyContact(map[string]any{"phone": "+254711111111"})
	_ = otherID
	if code, _ := e.call("GET", path, otherHdr, nil); code != 401 {
		t.Fatalf("another case's token: %d", code)
	}
	if code, _ := e.call("POST", path, otherHdr, map[string]any{"email_address": "x@example.org"}); code != 401 {
		t.Fatalf("another case's token must not change settings: %d", code)
	}

	code, out := e.call("GET", path, hdr, nil)
	e.expect(200, code, out, "get")
	if out["sms"] != true || out["email"] != false || out["has_phone"] != true || out["has_email"] != false {
		t.Fatalf("initial state %v", out)
	}
	if out["phone_hint"] != "••••00" || strings.Contains(fmt.Sprint(out), "254700000000") {
		t.Fatalf("the phone must be masked: %v", out)
	}

	// Email cannot be switched on before there is an address; adding one switches it on.
	if code, out := e.call("POST", path, hdr, map[string]any{"email": true}); code != 400 {
		t.Fatalf("email on with no address: %d %v", code, out)
	}
	if code, out := e.call("POST", path, hdr, map[string]any{"email_address": "not an address"}); code != 400 {
		t.Fatalf("bad address: %d %v", code, out)
	}
	code, out = e.call("POST", path, hdr, map[string]any{"email_address": "amina@example.org"})
	e.expect(200, code, out, "add email")
	if out["email"] != true || out["sms"] != true || out["email_hint"] != "a•••@example.org" || strings.Contains(fmt.Sprint(out), "amina@") {
		t.Fatalf("after adding an address %v", out)
	}
	code, lookup := e.notifyLookup(caseID, hdr)
	e.expect(200, code, lookup, "lookup")
	if fmt.Sprint(lookup["channels"]) != "[sms email]" || lookup["email"] != "amina@example.org" {
		t.Fatalf("lookup %v", lookup)
	}

	// Texts off: email only. The phone number stays on file (payouts use it) but is no longer messaged.
	code, out = e.call("POST", path, hdr, map[string]any{"sms": false})
	e.expect(200, code, out, "texts off")
	_, lookup = e.notifyLookup(caseID, hdr)
	if fmt.Sprint(lookup["channels"]) != "[email]" {
		t.Fatalf("lookup %v", lookup)
	}
	if _, has := lookup["phone"]; has {
		t.Fatalf("the phone must not be released while texts are off: %v", lookup)
	}

	// Both off is the applicant's right: nothing is sent.
	code, out = e.call("POST", path, hdr, map[string]any{"email": false})
	e.expect(200, code, out, "email off")
	if code, _ := e.notifyLookup(caseID, hdr); code != 404 {
		t.Fatalf("with both off the lookup should find nobody: %d", code)
	}

	// Removing the address turns email off and forgets it; the phone cannot be edited here.
	code, out = e.call("POST", path, hdr, map[string]any{"email_address": ""})
	e.expect(200, code, out, "remove email")
	if out["has_email"] != false || out["email"] != false {
		t.Fatalf("after removing %v", out)
	}
	if code, out := e.call("POST", path, hdr, map[string]any{"sms": true, "phone": "+254799999999"}); code != 400 {
		t.Fatalf("a phone in the request must be refused: %d %v", code, out)
	}
	if code, out := e.call("GET", path, hdr, nil); code != 200 || out["phone_hint"] != "••••00" {
		t.Fatalf("the phone must be unchanged: %d %v", code, out)
	}
	// Texts cannot be switched on for a case with no phone number.
	emailOnlyID, emailOnlyHdr := e.applyContact(map[string]any{"email": "amina@example.org"})
	if code, out := e.call("POST", "/v1/applications/"+emailOnlyID+"/notifications", emailOnlyHdr, map[string]any{"sms": true}); code != 400 {
		t.Fatalf("texts on with no phone: %d %v", code, out)
	}
}

func TestEmailNormalizationAndMasks(t *testing.T) {
	for _, bad := range []string{"", "x", "a@b", "a@b.", "@example.org", "a b@example.org", "a@example.org,b@example.org", "A <a@example.org>", "a@exam\nple.org", strings.Repeat("a", 250) + "@example.org"} {
		if _, err := normalizeEmail(bad); err == nil {
			t.Errorf("%q should be refused", bad)
		}
	}
	if got, err := normalizeEmail("  amina@example.org "); err != nil || got != "amina@example.org" {
		t.Errorf("trim: %q %v", got, err)
	}
	if maskEmail("amina@example.org") != "a•••@example.org" || maskPhone("+254700000000") != "••••00" || maskPhone("+1") != "••••" {
		t.Error("masks changed")
	}
}
