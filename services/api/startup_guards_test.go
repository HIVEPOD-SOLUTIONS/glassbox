package main

import (
	"strings"
	"testing"
)

func TestDemoDonationsAreRefusedOutsideDevelopment(t *testing.T) {
	for _, tc := range []struct {
		mode    string
		dev     bool
		demo    bool
		wantErr string
	}{
		{"", false, false, ""}, {"verified", false, false, ""}, {" verified ", true, false, ""},
		{"demo", true, true, ""},
		{"demo", false, false, "development only"},
		{"Demo", true, false, "must be verified or demo"},
		{"open", false, false, "must be verified or demo"},
	} {
		demo, err := donationModeFromEnv(tc.mode, tc.dev)
		if demo != tc.demo || (tc.wantErr == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), tc.wantErr)) {
			t.Errorf("mode %q dev %v: demo=%v err=%v", tc.mode, tc.dev, demo, err)
		}
	}
}

func TestPayoutTokenIsRequiredOutsideDevelopment(t *testing.T) {
	if err := checkPayoutToken(false, ""); err == nil || !strings.Contains(err.Error(), "PAYOUT_TOKEN") {
		t.Fatalf("a deployment with only the shared internal token: %v", err)
	}
	if err := checkPayoutToken(false, "a-real-token"); err != nil {
		t.Fatal(err)
	}
	if err := checkPayoutToken(true, ""); err != nil {
		t.Fatalf("development may run without it: %v", err)
	}
}

// One administrator must not be able to become another by minting that person's enrollment link and registering their own
// authenticator under their staff id: that would make the two-person rules one person.
func TestAnAdminCannotEnrollThemselvesAsAnotherAdmin(t *testing.T) {
	e := setupPK(t, "both")
	e.addAdmin("stf_admin2")
	admin := staffH("stf_admin")

	// A new administrator with no passkey has to be enrolled by someone.
	a2 := e.enrolled(admin, "stf_admin2")
	// Now they have one: nobody else can add another under their name.
	code, out := e.call("POST", "/v1/staff/stf_admin2/passkey-enrollments", admin, nil)
	if code != 403 || !strings.Contains(out["error"].(string), "for themselves") {
		t.Fatalf("an administrator minting a link for another administrator who has a passkey: %d %v", code, out)
	}
	// They can add their own, signed in as themselves.
	sess := e.signIn(a2)
	code, out = e.call("POST", "/v1/staff/stf_admin2/passkey-enrollments", sessH(sess), nil)
	e.expect(201, code, out, "an administrator adding a passkey for themselves")
	// Other roles are unchanged: an administrator may enrol a reviewer, even one who has a passkey already.
	e.enrolled(admin, "stf_rev")
	code, out = e.call("POST", "/v1/staff/stf_rev/passkey-enrollments", admin, nil)
	e.expect(201, code, out, "a reviewer can still be given another passkey by an administrator")
}
