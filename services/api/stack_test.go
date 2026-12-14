package main

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func envMap(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

// The label tells the truth about this deployment: a bare demo stack lists everything simulated, a real one lists nothing.
func TestStackStatus(t *testing.T) {
	live := map[string]string{
		"PAYOUT_RAIL": "me", "ANCHOR_CHAIN": "me", "DONATION_MODE": "verified",
		"SMS_PROVIDER": "aws-sns", "EMAIL_PROVIDER": "aws-ses",
	}
	with := func(over map[string]string) map[string]string {
		m := map[string]string{}
		for k, v := range live {
			m[k] = v
		}
		for k, v := range over {
			m[k] = v
		}
		return m
	}
	for _, tc := range []struct {
		name string
		env  map[string]string
		want []string
	}{
		{"nothing set is all simulated", map[string]string{}, []string{"payouts", "anchoring", "text messages", "email"}},
		{"demo stack", map[string]string{"GLASSBOX_DEV_KEYS": "1", "DONATION_MODE": "demo", "PAYOUT_RAIL": "simulated", "ANCHOR_CHAIN": "mock"},
			[]string{"signing keys", "payouts", "anchoring", "donations", "text messages", "email"}},
		{"fully live", live, []string{}},
		{"mobile money rail list is live", with(map[string]string{"PAYOUT_RAIL": "mpesa,mtn-momo"}), []string{}},
		{"simulated-async payouts", with(map[string]string{"PAYOUT_RAIL": "simulated-async"}), []string{"payouts"}},
		{"mock anchor", with(map[string]string{"ANCHOR_CHAIN": "mock"}), []string{"anchoring"}},
		{"email simulated", with(map[string]string{"EMAIL_PROVIDER": "simulator"}), []string{"email"}},
		{"texts simulated", with(map[string]string{"SMS_PROVIDER": ""}), []string{"text messages"}},
		{"verified donations are live", with(map[string]string{"DONATION_MODE": ""}), []string{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("SMS_ENABLED", "")
			t.Setenv("EMAIL_ENABLED", "")
			if got := stackStatus(envMap(tc.env)); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}

// A channel the operator switched off sends nothing, so a simulator behind it is not worth a warning.
func TestStackStatusIgnoresSwitchedOffChannels(t *testing.T) {
	t.Setenv("SMS_ENABLED", "0")
	t.Setenv("EMAIL_ENABLED", "off")
	got := stackStatus(envMap(map[string]string{"PAYOUT_RAIL": "me", "ANCHOR_CHAIN": "me"}))
	if len(got) != 0 {
		t.Fatalf("got %v, want nothing", got)
	}
}

// The answer is a JSON array even when empty (the web app maps over it), and it names parts, never values.
func TestStackStatusIsAlwaysAList(t *testing.T) {
	t.Setenv("SMS_ENABLED", "0")
	t.Setenv("EMAIL_ENABLED", "0")
	got := stackStatus(envMap(map[string]string{"PAYOUT_RAIL": "me", "ANCHOR_CHAIN": "me"}))
	if got == nil {
		t.Fatal("nil slice would encode as null")
	}
}

// GET /v1/charity is public and carries the list the web app labels the deployment with. It must be a JSON array
// (never null), name parts only, and follow the settings in force when asked.
func TestCharityEndpointReportsSimulatedParts(t *testing.T) {
	e := setup(t) // dev keys, demo donations: a development stack
	code, out := e.call("GET", "/v1/charity", nil, nil)
	e.expect(200, code, out, "charity")
	got, ok := out["simulated"].([]any)
	if !ok {
		t.Fatalf("simulated is %T (%v), want a list", out["simulated"], out["simulated"])
	}
	for _, want := range []string{"signing keys", "donations"} {
		found := false
		for _, g := range got {
			found = found || g == want
		}
		if !found {
			t.Fatalf("simulated %v is missing %q on a dev stack", got, want)
		}
	}

	// The same handler once the settings describe a real deployment: an empty list, not null.
	t.Setenv("GLASSBOX_DEV_KEYS", "")
	t.Setenv("DONATION_MODE", "verified")
	t.Setenv("PAYOUT_RAIL", "me")
	t.Setenv("ANCHOR_CHAIN", "me")
	t.Setenv("SMS_ENABLED", "0")
	t.Setenv("EMAIL_PROVIDER", "aws-ses")
	code, out = e.call("GET", "/v1/charity", nil, nil)
	e.expect(200, code, out, "charity")
	got, ok = out["simulated"].([]any)
	if !ok || len(got) != 0 {
		t.Fatalf("simulated = %v (%T), want an empty list", out["simulated"], out["simulated"])
	}
	for _, secret := range []string{"aws-ses", "verified"} {
		if b, _ := json.Marshal(out); strings.Contains(string(b), secret) {
			t.Fatalf("response leaks a setting value %q: %s", secret, b)
		}
	}
}
