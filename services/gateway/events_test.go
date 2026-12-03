package main

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"glassbox/lib"
	"glassbox/lib/delegation"
	"glassbox/lib/events"
)

func TestABlockedCallPublishesAnAlertWithoutSecrets(t *testing.T) {
	r := newRig(t, payCaps)
	ev, mem := events.NewMemory("gateway")
	t.Cleanup(ev.Close)
	r.g.events = ev
	ap := r.approve("case_1", 100, com)
	r.api.delegations[r.hash].revoked = true
	if code, out := r.call(r.token, "treasury", payArgs(ap)); code != 403 || out["failed_check"] != "token_revoked" {
		t.Fatalf("%d %v", code, out)
	}
	got := mem.Wait(1)
	if len(got) != 1 || got[0].Subject != "glassbox.alert.gateway_block" || got[0].Body.Service != "gateway" {
		t.Fatalf("%v", events.Subjects(got))
	}
	var b events.GatewayBlock
	if err := json.Unmarshal(got[0].Data, &b); err != nil || b.Tool != "treasury.pay" || b.FailedCheck != "token_revoked" || b.DelegationID != "dlg_1" {
		t.Fatalf("%+v %v", b, err)
	}
	for _, secret := range []string{r.token, r.hash, "recipient", ap.RecipientCommitment} {
		if strings.Contains(string(got[0].Data), secret) {
			t.Fatalf("the alert holds %q: %s", secret, got[0].Data)
		}
	}
}

func TestAnAllowedCallPublishesNoAlert(t *testing.T) {
	r := newRig(t, payCaps)
	ev, mem := events.NewMemory("gateway")
	t.Cleanup(ev.Close)
	r.g.events = ev
	intake, _ := delegation.Issue(r.api.charity.Priv, "did:key:z6MkIntake", delegation.Caps{Tools: []string{"sms.send"}}, r.now.Add(time.Hour))
	r.api.delegations[lib.SHA256Hex(intake)] = &delState{id: "dlg_intake"}
	if code, out := r.call(base64.URLEncoding.EncodeToString(intake), "sms", map[string]any{"tool": "sms.send", "args": map[string]any{"to": "+254700000000", "text": "Hello"}}); code != 200 {
		t.Fatalf("%d %v", code, out)
	}
	if n := len(mem.Settle()); n != 0 {
		t.Fatalf("an allowed call published %d events", n)
	}
}
