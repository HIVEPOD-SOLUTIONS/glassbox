package main

import (
	"context"
	"strings"
	"testing"
)

// The two-person rule is only as strong as the way administrators are told apart, and the second
// approver is the whole of it. A treasury admin key beside the shared staff token, or beside
// self-approval, would leave one person able to do both halves.
func TestTreasuryControlsRefuseAConfigurationThatCannotEnforceTwoPeople(t *testing.T) {
	base := map[string]string{
		"ME_TREASURY_CONTRACT": "me1huwwh5dtdmau8e4qwerycgkkzqtua8q7yjnxn2csxjxcffd6dm6qmn2fk6", "ME_REST_URL": "http://node.invalid", "ME_CHAIN_ID": "mechain_400-1",
		"ME_BECH32_PREFIX": "me", "ME_FEE_DENOM": "umec", "ME_FEE_AMOUNT": "12000", "ME_GAS_LIMIT": "600000",
		"ME_TREASURY_ADMIN_KEY_HEX": "11111111111111111111111111111111111111111111111111111111111111ff",
	}
	with := func(over map[string]string) func(string) string {
		m := map[string]string{}
		for k, v := range base {
			m[k] = v
		}
		for k, v := range over {
			m[k] = v
		}
		return func(k string) string { return m[k] }
	}
	refused := func(name string, over map[string]string, want string) {
		t.Helper()
		_, err := initTreasuryAdmin(with(over))
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: want a refusal mentioning %q, got %v", name, want, err)
		}
	}
	accepted := func(name string, over map[string]string) {
		t.Helper()
		if _, err := initTreasuryAdmin(with(over)); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}

	refused("shared staff token (the default)", nil, "STAFF_AUTH must be passkey")
	refused("explicit token mode", map[string]string{"STAFF_AUTH": "token"}, "STAFF_AUTH must be passkey")
	refused("both modes let the shared token in", map[string]string{"STAFF_AUTH": "both"}, "STAFF_AUTH must be passkey")
	refused("self-approval outside development", map[string]string{"STAFF_AUTH": "passkey", "TREASURY_ALLOW_SELF_APPROVAL": "1"}, "TREASURY_ALLOW_SELF_APPROVAL")

	accepted("per-person sign-in", map[string]string{"STAFF_AUTH": "passkey"})
	accepted("development (dev keys) with the shared token", map[string]string{"GLASSBOX_DEV_KEYS": "1"})
	accepted("development with self-approval", map[string]string{"GLASSBOX_DEV_KEYS": "1", "TREASURY_ALLOW_SELF_APPROVAL": "1"})
}

func TestTreasuryActionsExpire(t *testing.T) {
	if treasuryActionTTL.Hours() < 24 || treasuryActionTTL.Hours() > 24*30 {
		t.Fatalf("a request should wait days, not minutes or months: %v", treasuryActionTTL)
	}
}

// A request that waited past its time is refused, not executed: nothing about it can be edited, so
// a stale reserve address or sweep must be asked for again.
func TestAnExpiredTreasuryRequestCannotBeApproved(t *testing.T) {
	e, f := treasuryEnv(t)
	code, out := e.act("stf_admin", "propose-global-cap", map[string]any{"cap_cents": 500000, "window_secs": 172800})
	if code != 201 {
		t.Fatalf("%d %v", code, out)
	}
	id := out["id"].(string)
	if _, err := e.app.db.Exec(context.Background(), `UPDATE treasury_actions SET requested_at = now() - interval '8 days' WHERE id=$1`, id); err != nil {
		t.Fatal(err)
	}
	code, out = e.call("POST", "/v1/treasury/actions/"+id+"/approve", staffH("stf_admin2"), nil)
	if code != 409 || !strings.Contains(out["error"].(string), "expired") || f.sentCount() != 0 {
		t.Fatalf("an expired request must be refused: %d %v (sent %d)", code, out, f.sentCount())
	}

	// a fresh one right after goes through
	if _, err := e.app.db.Exec(context.Background(), `UPDATE treasury_actions SET status='rejected' WHERE id=$1`, id); err != nil {
		t.Fatal(err)
	}
	code, out = e.act("stf_admin", "propose-global-cap", map[string]any{"cap_cents": 500000, "window_secs": 172800})
	if code != 201 {
		t.Fatalf("%d %v", code, out)
	}
	code, out = e.call("POST", "/v1/treasury/actions/"+out["id"].(string)+"/approve", staffH("stf_admin2"), nil)
	if code != 200 || f.sentCount() != 1 {
		t.Fatalf("a fresh request: %d %v", code, out)
	}
}
