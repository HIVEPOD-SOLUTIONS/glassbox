package main

import (
	"testing"

	"glassbox/lib"
)

// chainsync signs treasury.admin records; the dev signer list admits it, and a KMS deployment lists
// its `keyctl did` output in LOG_ALLOWED_SIGNERS like every other role.
func TestChainsyncSignerIsAllowedInDevAndAcceptedRecordType(t *testing.T) {
	got, _, _, err := allowedSigners(func(k string) string {
		if k == "GLASSBOX_DEV_KEYS" {
			return "1"
		}
		return ""
	}, "")
	if err != nil || !got.permits(lib.DevSigner(lib.RoleChainSync).DID, "treasury.admin") {
		t.Fatalf("chainsync dev signer not allowed: %v %v", got, err)
	}
	if !lib.RecordTypes["treasury.admin"] {
		t.Fatal("treasury.admin is not an accepted record type")
	}
	srv, _ := newTestServer(t, t.TempDir())
	l := srv.log
	rec := lib.NewRecord("treasury.admin", lib.DevSigner(lib.RoleCharity).DID, "chaintx_ab_1", map[string]any{"contract": "treasury", "action": "pause"})
	if err := rec.Sign(lib.DevSigner(lib.RoleChainSync)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := l.Append(rec); err != nil {
		t.Fatalf("the log refused a treasury.admin record: %v", err)
	}
}
