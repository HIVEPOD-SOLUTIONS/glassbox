package main

import (
	"encoding/json"
	"strings"
	"testing"

	"glassbox/lib"
	"glassbox/lib/events"
)

func TestPayoutAndRevocationEvents(t *testing.T) {
	e := setup(t)
	ev, mem := events.NewMemory("api")
	t.Cleanup(ev.Close)
	e.app.events = ev

	// A payout that fails, fails again (not news), is re-armed, and then is sent.
	e.publishRent()
	e.donateUSD(120)
	id, _, _ := e.apply(facts(100, 1, 120))
	code, out := e.reserve(id, "k1", "simulated")
	e.expect(200, code, out, "reserve")
	pay := out["payout_id"].(string)
	if n := len(mem.Settle()); n != 0 {
		t.Fatalf("reserving published %d events", n)
	}
	code, out = e.call("POST", "/internal/payouts/"+pay+"/complete", internalH, map[string]any{"status": "failed", "reason": "provider said: account 254700000000 is closed"})
	e.expect(200, code, out, "fail")
	got := mem.Wait(1)
	if len(got) != 1 || got[0].Subject != "glassbox.payout.failed" {
		t.Fatalf("%v", events.Subjects(got))
	}
	var p events.Payout
	if err := json.Unmarshal(got[0].Data, &p); err != nil || p.PayoutID != pay || p.AmountCents != 12000 || p.Status != "failed" {
		t.Fatalf("%+v %v", p, err)
	}
	if strings.Contains(string(got[0].Data), "254700000000") || strings.Contains(string(got[0].Data), "closed") {
		t.Fatalf("the failure reason (provider text, a phone number) reached the event: %s", got[0].Data)
	}
	code, out = e.call("POST", "/internal/payouts/"+pay+"/complete", internalH, map[string]any{"status": "failed", "reason": "again"})
	e.expect(200, code, out, "fail again")
	if n := len(mem.Settle()); n != 1 {
		t.Fatalf("a repeated failure published %d events in all", n)
	}
	code, out = e.reserve(id, "k1", "simulated")
	e.expect(200, code, out, "re-arm")
	code, out = e.call("POST", "/internal/payouts/"+pay+"/complete", internalH, map[string]any{"status": "sent", "tx_ref": "TX-1"})
	e.expect(200, code, out, "sent")
	got = mem.Wait(2)
	if len(got) != 2 || got[1].Subject != "glassbox.payout.sent" {
		t.Fatalf("%v", events.Subjects(got))
	}
	code, out = e.call("POST", "/internal/payouts/"+pay+"/complete", internalH, map[string]any{"status": "sent", "tx_ref": "TX-1"})
	e.expect(200, code, out, "sent again")
	if n := len(mem.Settle()); n != 2 {
		t.Fatalf("completing a sent payout again published %d events in all", n)
	}

	// Revoking a delegation: one alert, with no token in it; a refused second revoke says nothing.
	agent := lib.DevSigner("payout-agent")
	code, dlg := e.call("POST", "/v1/delegations", staffH("stf_admin"), map[string]any{"agent_did": agent.DID, "tools": []string{"treasury.pay"}, "per_tx_usd": 100, "per_period_usd": 500, "period_secs": 3600})
	e.expect(201, code, dlg, "issue")
	if n := len(mem.Settle()); n != 2 {
		t.Fatalf("issuing a delegation published %d events in all", n)
	}
	code, out = e.call("POST", "/v1/delegations/"+dlg["id"].(string)+"/revoke", staffH("stf_admin"), nil)
	e.expect(200, code, out, "revoke")
	got = mem.Wait(3)
	if len(got) != 3 || got[2].Subject != "glassbox.alert.delegation_revoked" {
		t.Fatalf("%v", events.Subjects(got))
	}
	var d events.DelegationRevoked
	if err := json.Unmarshal(got[2].Data, &d); err != nil || d.DelegationID != dlg["id"] || d.RevokedBy != "stf_admin" {
		t.Fatalf("%+v %v", d, err)
	}
	if strings.Contains(string(got[2].Data), dlg["token_hash"].(string)) || strings.Contains(string(got[2].Data), dlg["token"].(string)) {
		t.Fatalf("a token or its hash is in the alert: %s", got[2].Data)
	}
	if code, _ := e.call("POST", "/v1/delegations/"+dlg["id"].(string)+"/revoke", staffH("stf_admin"), nil); code != 409 {
		t.Fatalf("second revoke: %d", code)
	}
	if n := len(mem.Settle()); n != 3 {
		t.Fatalf("a refused revoke published %d events in all", n)
	}
}

// With no publisher at all (the default) a payout completes exactly as before.
func TestPayoutsWorkWithoutAPublisher(t *testing.T) {
	e := setup(t)
	if e.app.events != nil && e.app.events.Active() {
		t.Fatal("the test environment must start with events off")
	}
	e.publishRent()
	e.donateUSD(120)
	id, _, _ := e.apply(facts(100, 1, 120))
	code, out := e.reserve(id, "k1", "simulated")
	e.expect(200, code, out, "reserve")
	code, out = e.call("POST", "/internal/payouts/"+out["payout_id"].(string)+"/complete", internalH, map[string]any{"status": "sent", "tx_ref": "TX"})
	e.expect(200, code, out, "sent")
}
