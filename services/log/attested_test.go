package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"glassbox/lib"
)

func postReceipt(t *testing.T, h http.Handler, rec lib.Record, attestedBy string) *httptest.ResponseRecorder {
	t.Helper()
	b, _ := json.Marshal(rec)
	req := httptest.NewRequest(http.MethodPost, "/v1/entries", bytes.NewReader(b))
	req.Header.Set("Authorization", "Bearer tok")
	if attestedBy != "" {
		req.Header.Set(lib.AttestedByHeader, attestedBy)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}

func receipt(t *testing.T, s *lib.Signer, mode string) lib.Record {
	t.Helper()
	r := lib.NewRecord("inference.receipt", s.DID, "model_1", map[string]any{"mode": mode, "n": mode})
	if err := r.Sign(s); err != nil {
		t.Fatal(err)
	}
	return r
}

// A holder of only the shared append token cannot log an aws-nitro receipt the API never checked.
func TestAttestedReceiptNeedsTheAPICredential(t *testing.T) {
	srv, api := newTestServer(t, "")
	h := srv.Routes()

	// Unattested modes are unaffected.
	if w := postReceipt(t, h, receipt(t, api, "unattested"), ""); w.Code != http.StatusCreated {
		t.Fatalf("unattested receipt: %d %s", w.Code, w.Body)
	}
	// With no credential configured, aws-nitro receipts are refused outright (fail closed).
	if w := postReceipt(t, h, receipt(t, api, "aws-nitro"), "anything"); w.Code != http.StatusForbidden {
		t.Fatalf("no credential configured: got %d, want 403", w.Code)
	}
	srv.attestedTk = "vouch"
	if w := postReceipt(t, h, receipt(t, api, "aws-nitro"), ""); w.Code != http.StatusForbidden {
		t.Fatalf("missing credential: got %d, want 403", w.Code)
	}
	if w := postReceipt(t, h, receipt(t, api, "aws-nitro"), "wrong"); w.Code != http.StatusForbidden {
		t.Fatalf("wrong credential: got %d, want 403", w.Code)
	}
	if w := postReceipt(t, h, receipt(t, api, "aws-nitro"), "vouch"); w.Code != http.StatusCreated {
		t.Fatalf("right credential: got %d %s", w.Code, w.Body)
	}
}
