package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"glassbox/lib"
	"glassbox/lib/kms/kmstest"
)

func kmsSigner(t *testing.T, f *kmstest.Fake, id string) *lib.Signer {
	t.Helper()
	f.AddEd25519(id)
	s, err := lib.NewKMSSigner(context.Background(), f, id)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// A log whose own key is in KMS serves checkpoints that verify, signs once per tree size, and
// accepts records from KMS-backed signers whose DIDs were configured from `keyctl did` output.
func TestLogWithKMSKeys(t *testing.T) {
	f := kmstest.New()
	logKey := kmsSigner(t, f, "log")
	apiKey := kmsSigner(t, f, "api")
	l, err := OpenLog("test", logKey, "")
	if err != nil {
		t.Fatal(err)
	}
	allowed, _, _, err := allowedSigners(func(k string) string {
		return map[string]string{"GLASSBOX_KEY_PROVIDER": "aws-kms", "LOG_ALLOWED_SIGNERS": " " + apiKey.DID + "=donation.received , "}[k]
	}, "")
	if err != nil || !allowed.permits(apiKey.DID, "donation.received") || len(allowed) != 1 {
		t.Fatalf("allowed signers: %v %v", allowed, err)
	}
	srv := &Server{log: l, allowed: allowed, appendTk: "tok"}
	h := srv.Routes()
	if w := post(t, h, signed(t, apiKey, "don_1", 1), "tok"); w.Code != http.StatusCreated {
		t.Fatalf("append: %d %s", w.Code, w.Body)
	}
	// The log's own key is not an allowed appender unless configured.
	if w := post(t, h, signed(t, logKey, "x", 1), "tok"); w.Code != http.StatusForbidden {
		t.Fatalf("log key appended: %d", w.Code)
	}
	get := func() (lib.Checkpoint, int) {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", "/checkpoint", nil))
		var cp lib.Checkpoint
		_ = json.Unmarshal(w.Body.Bytes(), &cp)
		return cp, w.Code
	}
	before := f.Calls("Sign")
	cp, code := get()
	if code != 200 || cp.Verify() != nil || cp.Signer != logKey.DID || cp.Size != 1 {
		t.Fatalf("checkpoint: %d %+v %v", code, cp, cp.Verify())
	}
	for i := 0; i < 5; i++ {
		if again, _ := get(); again.Sig != cp.Sig {
			t.Fatal("checkpoint changed without the log growing")
		}
	}
	if n := f.Calls("Sign") - before; n != 1 {
		t.Fatalf("%d KMS signatures for 6 requests at one size, want 1", n)
	}
	post(t, h, signed(t, apiKey, "don_1", 2), "tok")
	cp2, _ := get()
	if cp2.Size != 2 || cp2.Verify() != nil {
		t.Fatalf("grown checkpoint %+v", cp2)
	}
}

func TestCheckpointKMSFailureIs503(t *testing.T) {
	f := kmstest.New()
	logKey := kmsSigner(t, f, "log")
	l, _ := OpenLog("test", logKey, "")
	h := (&Server{log: l, allowed: signerSet{}, appendTk: "tok"}).Routes()
	f.FailNext = errors.New("AccessDeniedException: secret-detail")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/checkpoint", nil))
	if w.Code != http.StatusServiceUnavailable || strings.Contains(w.Body.String(), "secret-detail") {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	// Recovers when KMS does.
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/checkpoint", nil))
	if w.Code != 200 {
		t.Fatalf("no recovery: %d", w.Code)
	}
}

func TestAllowedSigners(t *testing.T) {
	dir := t.TempDir()
	runtimeDID := lib.DevSigner("staff").DID
	if err := os.WriteFile(filepath.Join(dir, "signers.txt"), []byte(runtimeDID+"=rule.publish\n"), 0o640); err != nil {
		t.Fatal(err)
	}
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	apiDID := lib.DevSigner("api").DID

	got, _, file, err := allowedSigners(env(map[string]string{"LOG_ALLOWED_SIGNERS": apiDID + "=donation.received"}), dir)
	if err != nil || !got.permits(apiDID, "donation.received") || !got.permits(runtimeDID, "rule.publish") || len(got) != 2 || file != filepath.Join(dir, "signers.txt") {
		t.Fatalf("%v %v %q", got, err, file)
	}
	// Dev keys (local mode) add the dev DIDs, each bound to its own role's types.
	got, _, _, _ = allowedSigners(env(map[string]string{"GLASSBOX_DEV_KEYS": "1"}), "")
	if !got.permits(lib.DevSigner(lib.RoleGateway).DID, "agent.action") || got.permits(lib.DevSigner(lib.RoleGateway).DID, "payout.sent") {
		t.Fatal("dev signers missing or unbound in local mode")
	}
	// KMS mode never adds dev DIDs: it refuses.
	if _, _, _, err := allowedSigners(env(map[string]string{"GLASSBOX_KEY_PROVIDER": "aws-kms", "GLASSBOX_DEV_KEYS": "1", "LOG_ALLOWED_SIGNERS": apiDID + "=donation.received"}), ""); err == nil {
		t.Fatal("dev keys accepted under aws-kms")
	}
	// A typo in a configured DID stops the service instead of silently allowing nothing.
	if _, _, _, err := allowedSigners(env(map[string]string{"LOG_ALLOWED_SIGNERS": apiDID + "=donation.received,did:key:zNotAKey=donation.received"}), ""); err == nil || !strings.Contains(err.Error(), "LOG_ALLOWED_SIGNERS") {
		t.Fatalf("bad DID: %v", err)
	}
}
