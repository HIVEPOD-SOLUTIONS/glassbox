package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"glassbox/lib"
)

func newTestServer(t *testing.T, dir string) (*Server, *lib.Signer) {
	t.Helper()
	api := lib.DevSigner("api")
	l, err := OpenLog("test", lib.DevSigner("log"), dir)
	if err != nil {
		t.Fatal(err)
	}
	return &Server{log: l, allowed: signerSet{api.DID: {"donation.received": true, "inference.receipt": true}}, appendTk: "tok"}, api
}

func post(t *testing.T, h http.Handler, rec lib.Record, token string) *httptest.ResponseRecorder {
	t.Helper()
	b, _ := json.Marshal(rec)
	req := httptest.NewRequest(http.MethodPost, "/v1/entries", bytes.NewReader(b))
	req.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}

func signed(t *testing.T, s *lib.Signer, subj string, n int) lib.Record {
	t.Helper()
	r := lib.NewRecord("donation.received", s.DID, subj, map[string]any{"amount": n})
	if err := r.Sign(s); err != nil {
		t.Fatal(err)
	}
	return r
}

func TestAppendAndProofs(t *testing.T) {
	srv, api := newTestServer(t, "")
	h := srv.Routes()
	for i := 1; i <= 11; i++ {
		if w := post(t, h, signed(t, api, "don_1", i), "tok"); w.Code != http.StatusCreated {
			t.Fatalf("append %d: %d %s", i, w.Code, w.Body)
		}
	}
	// Inclusion proof verifies independently of the server.
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/v1/proof/inclusion?index=6&size=11", nil))
	var p InclusionProof
	json.Unmarshal(w.Body.Bytes(), &p)
	leaf, _ := lib.ParseHash(p.LeafHash)
	root, _ := lib.ParseHash(p.Root)
	var proof [][]byte
	for _, s := range p.Proof {
		b, _ := lib.ParseHash(s)
		proof = append(proof, b)
	}
	if !lib.VerifyInclusion(leaf, 6, 11, proof, root) {
		t.Fatal("inclusion proof does not verify")
	}
	// The checkpoint is signed and matches the root.
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/checkpoint", nil))
	var cp lib.Checkpoint
	json.Unmarshal(w.Body.Bytes(), &cp)
	if err := cp.Verify(); err != nil || cp.Size != 11 || cp.Root != p.Root {
		t.Fatalf("bad checkpoint %+v: %v", cp, err)
	}
	// Consistency 5 -> 11.
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/v1/proof/consistency?from=5&to=11", nil))
	var c ConsistencyProof
	json.Unmarshal(w.Body.Bytes(), &c)
	r1, _ := lib.ParseHash(c.FromRoot)
	r2, _ := lib.ParseHash(c.ToRoot)
	var cproof [][]byte
	for _, s := range c.Proof {
		b, _ := lib.ParseHash(s)
		cproof = append(cproof, b)
	}
	if !lib.VerifyConsistency(5, 11, r1, r2, cproof) {
		t.Fatal("consistency proof does not verify")
	}
}

func TestAppendRejections(t *testing.T) {
	srv, api := newTestServer(t, "")
	h := srv.Routes()
	good := signed(t, api, "don_1", 1)

	if w := post(t, h, good, "wrong"); w.Code != http.StatusUnauthorized {
		t.Fatalf("bad token: %d", w.Code)
	}
	stranger := lib.DevSigner("stranger")
	if w := post(t, h, signed(t, stranger, "don_1", 1), "tok"); w.Code != http.StatusForbidden {
		t.Fatalf("unknown signer: %d", w.Code)
	}
	tampered := good
	tampered.Body = map[string]any{"amount": 999}
	if w := post(t, h, tampered, "tok"); w.Code != http.StatusBadRequest {
		t.Fatalf("tampered body: %d", w.Code)
	}
	bad := good
	bad.Type = "made.up"
	if w := post(t, h, bad, "tok"); w.Code != http.StatusBadRequest {
		t.Fatalf("unknown type: %d", w.Code)
	}
	// Idempotent re-append.
	if w := post(t, h, good, "tok"); w.Code != http.StatusCreated {
		t.Fatalf("first: %d", w.Code)
	}
	if w := post(t, h, good, "tok"); w.Code != http.StatusOK || srv.log.Size() != 1 {
		t.Fatalf("duplicate should be a no-op: %d size %d", w.Code, srv.log.Size())
	}
}

func TestPersistenceAndTamperDetection(t *testing.T) {
	dir := t.TempDir()
	srv, api := newTestServer(t, dir)
	for i := 1; i <= 5; i++ {
		post(t, srv.Routes(), signed(t, api, "s", i), "tok")
	}
	want := srv.log.Checkpoint()

	srv2, _ := newTestServer(t, dir)
	if got := srv2.log.Checkpoint(); got.Root != want.Root || got.Size != 5 {
		t.Fatalf("restart changed the log: %+v vs %+v", got, want)
	}

	// Edit a persisted record: the log must refuse to start.
	path := filepath.Join(dir, "entries.jsonl")
	data := mustRead(t, path)
	mustWrite(t, path, bytes.Replace(data, []byte(`"amount":3`), []byte(`"amount":4`), 1))
	if _, err := OpenLog("test", lib.DevSigner("log"), dir); err == nil {
		t.Fatal("tampered log file was accepted")
	}
}

func TestTiles(t *testing.T) {
	srv, api := newTestServer(t, "")
	for i := 1; i <= 5; i++ {
		post(t, srv.Routes(), signed(t, api, "s", i), "tok")
	}
	data, full, err := srv.log.Tile(0, 0)
	if err != nil || full || len(data) != 5*32 {
		t.Fatalf("level 0: len %d full %v err %v", len(data), full, err)
	}
	data, _, err = srv.log.Tile(2, 0) // one complete subtree of 4 leaves
	if err != nil || len(data) != 32 {
		t.Fatalf("level 2: len %d err %v", len(data), err)
	}
	if _, _, err := srv.log.Tile(0, 1); err == nil {
		t.Fatal("tile beyond the tree should not exist")
	}
}
