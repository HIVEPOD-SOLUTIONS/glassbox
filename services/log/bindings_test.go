package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"glassbox/lib"
)

func register(t *testing.T, h http.Handler, did string, types []string) *httptest.ResponseRecorder {
	t.Helper()
	b, _ := json.Marshal(map[string]any{"did": did, "types": types})
	req := httptest.NewRequest(http.MethodPost, "/v1/signers", bytes.NewReader(b))
	req.Header.Set("Authorization", "Bearer tok")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}

func typed(t *testing.T, s *lib.Signer, typ string) lib.Record {
	t.Helper()
	r := lib.NewRecord(typ, s.DID, "subj_1", map[string]any{"n": 1})
	if err := r.Sign(s); err != nil {
		t.Fatal(err)
	}
	return r
}

func TestSignerRefusedTypeItIsNotBoundTo(t *testing.T) {
	srv, api := newTestServer(t, "")
	h := srv.Routes()
	// The API key may write donation.received (bound) but not payout.sent, case.decision or checkpoint.anchor.
	if w := post(t, h, typed(t, api, "donation.received"), "tok"); w.Code != http.StatusCreated {
		t.Fatalf("bound type refused: %d %s", w.Code, w.Body)
	}
	before := srv.log.Size()
	for _, typ := range []string{"payout.sent", "case.decision", "checkpoint.anchor", "treasury.admin"} {
		w := post(t, h, typed(t, api, typ), "tok")
		if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "not bound to record type "+typ) {
			t.Fatalf("%s: %d %s", typ, w.Code, w.Body)
		}
	}
	if srv.log.Size() != before {
		t.Fatal("a refused record was appended")
	}
}

func TestRegistrationNeedsTypes(t *testing.T) {
	srv, _ := newTestServer(t, t.TempDir())
	h := srv.Routes()
	staff := lib.DevSigner("staff")
	for _, types := range [][]string{nil, {}, {""}} {
		if w := register(t, h, staff.DID, types); w.Code != http.StatusBadRequest {
			t.Fatalf("registration with types %v: %d %s", types, w.Code, w.Body)
		}
	}
	if w := post(t, h, typed(t, staff, "rule.publish"), "tok"); w.Code != http.StatusForbidden {
		t.Fatalf("unregistered signer appended: %d", w.Code)
	}
	// The old request body (did only) is refused too.
	b, _ := json.Marshal(map[string]string{"did": staff.DID})
	req := httptest.NewRequest(http.MethodPost, "/v1/signers", bytes.NewReader(b))
	req.Header.Set("Authorization", "Bearer tok")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("old-format registration: %d", w.Code)
	}
}

func TestRegisteredSignerIsBoundToItsTypes(t *testing.T) {
	dir := t.TempDir()
	srv, _ := newTestServer(t, dir)
	srv.signers = filepath.Join(dir, "signers.txt")
	h := srv.Routes()
	staff := lib.DevSigner("staff")
	if w := register(t, h, staff.DID, []string{"rule.publish"}); w.Code != http.StatusOK {
		t.Fatalf("register: %d %s", w.Code, w.Body)
	}
	if w := post(t, h, typed(t, staff, "rule.publish"), "tok"); w.Code != http.StatusCreated {
		t.Fatalf("allowed type: %d %s", w.Code, w.Body)
	}
	if w := post(t, h, typed(t, staff, "payout.sent"), "tok"); w.Code != http.StatusForbidden {
		t.Fatalf("unbound type: %d", w.Code)
	}
	// The internal token can not mint a signer for a money type, or widen a configured signer.
	other := lib.DevSigner("other")
	if w := register(t, h, other.DID, []string{"payout.sent"}); w.Code != http.StatusForbidden {
		t.Fatalf("payout.sent registration: %d", w.Code)
	}
	if w := register(t, h, other.DID, []string{"nonsense.type"}); w.Code != http.StatusBadRequest {
		t.Fatalf("unknown type registration: %d", w.Code)
	}
	api := lib.DevSigner("api")
	srv.fixed = map[string]bool{api.DID: true}
	if w := register(t, h, api.DID, []string{"rule.publish"}); w.Code != http.StatusConflict {
		t.Fatalf("widening a configured signer: %d %s", w.Code, w.Body)
	}
	// The registration survives a restart, with its types.
	got, _, _, err := allowedSigners(func(string) string { return "" }, dir)
	if err != nil || !got.permits(staff.DID, "rule.publish") || got.permits(staff.DID, "payout.sent") {
		t.Fatalf("persisted: %v %v", got, err)
	}
}

func TestWildcardIsDevOnly(t *testing.T) {
	staff := lib.DevSigner("staff")
	// Registration: refused outside dev, accepted in dev.
	srv, _ := newTestServer(t, "")
	if w := register(t, srv.Routes(), staff.DID, []string{"*"}); w.Code != http.StatusForbidden {
		t.Fatalf("* outside dev: %d %s", w.Code, w.Body)
	}
	srv.dev = true
	if w := register(t, srv.Routes(), staff.DID, []string{"*"}); w.Code != http.StatusOK {
		t.Fatalf("* in dev: %d %s", w.Code, w.Body)
	}
	if w := post(t, srv.Routes(), typed(t, staff, "payout.sent"), "tok"); w.Code != http.StatusCreated {
		t.Fatalf("dev wildcard signer: %d %s", w.Code, w.Body)
	}
	// Configuration: LOG_ALLOWED_SIGNERS and signers.txt.
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	if _, _, _, err := allowedSigners(env(map[string]string{"LOG_ALLOWED_SIGNERS": staff.DID + "=*"}), ""); err == nil {
		t.Fatal("* in LOG_ALLOWED_SIGNERS accepted outside dev")
	}
	if _, _, _, err := allowedSigners(env(map[string]string{"GLASSBOX_DEV_KEYS": "1", "LOG_ALLOWED_SIGNERS": staff.DID + "=*"}), ""); err != nil {
		t.Fatalf("* refused in dev: %v", err)
	}
	dir := t.TempDir()
	mustWrite(t, filepath.Join(dir, "signers.txt"), []byte(staff.DID+"=*\n"))
	if _, _, _, err := allowedSigners(env(nil), dir); err == nil {
		t.Fatal("* in signers.txt accepted outside dev")
	}
}

func TestOldFormatNeverMeansAllTypes(t *testing.T) {
	staff := lib.DevSigner("staff")
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	// A bare DID in LOG_ALLOWED_SIGNERS stops the service.
	if _, _, _, err := allowedSigners(env(map[string]string{"LOG_ALLOWED_SIGNERS": staff.DID}), ""); err == nil {
		t.Fatal("bare DID accepted in LOG_ALLOWED_SIGNERS")
	}
	// An old-format signers.txt line binds no types.
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "signers.txt"), []byte(staff.DID+"\n"), 0o640); err != nil {
		t.Fatal(err)
	}
	got, _, _, err := allowedSigners(env(nil), dir)
	if err != nil || len(got[staff.DID]) != 0 {
		t.Fatalf("old line: %v %v", got, err)
	}
	for _, typ := range []string{"rule.publish", "payout.sent"} {
		if got.permits(staff.DID, typ) {
			t.Fatalf("old-format signer may append %s", typ)
		}
	}
}

// Every role in lib.RoleRecordTypes names real record types, and every record type has an owner.
func TestRoleTypeTableCoversRecordTypes(t *testing.T) {
	owned := map[string]bool{}
	for role, types := range lib.RoleRecordTypes {
		for _, typ := range types {
			if !lib.RecordTypes[typ] {
				t.Fatalf("role %s: unknown type %s", role, typ)
			}
			owned[typ] = true
		}
	}
	for typ := range lib.RecordTypes {
		if !owned[typ] {
			t.Fatalf("record type %s is written by no role", typ)
		}
	}
}

// The internet-facing listener serves the read routes and nothing else: no write handler exists on it,
// so a POST cannot append or register a signer whatever token it carries.
func TestPublicRoutesHaveNoWriteHandlers(t *testing.T) {
	srv, _ := newTestServer(t, t.TempDir())
	pub := httptest.NewServer(srv.PublicRoutes())
	defer pub.Close()
	full := httptest.NewServer(srv.Routes())
	defer full.Close()

	for _, path := range []string{"/healthz", "/checkpoint", "/v1/entries"} {
		resp, err := http.Get(pub.URL + path)
		if err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("public GET %s: %v %v", path, resp, err)
		}
		resp.Body.Close()
	}
	for _, path := range []string{"/v1/entries", "/v1/signers"} {
		req, _ := http.NewRequest(http.MethodPost, pub.URL+path, strings.NewReader(`{}`))
		req.Header.Set("Authorization", "Bearer "+srv.appendTk)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusMethodNotAllowed && resp.StatusCode != http.StatusNotFound {
			t.Fatalf("POST %s on the public listener answered %d: a write handler is reachable", path, resp.StatusCode)
		}
	}
	// and the full listener still has them (a request without the token is refused, not missing)
	req, _ := http.NewRequest(http.MethodPost, full.URL+"/v1/entries", strings.NewReader(`{}`))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("the full listener must still guard POST /v1/entries: %d", resp.StatusCode)
	}
}
