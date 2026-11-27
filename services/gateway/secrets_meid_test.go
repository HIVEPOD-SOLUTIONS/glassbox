package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"glassbox/lib/secrets"
	"glassbox/lib/secrets/secretstest"
)

// The API's ME ID refusals reach the gateway as distinct errors: the payout is marked failed with
// a reason a person can read, and nothing is sent to the chain.
func TestMEIdentityRefusalsAreDistinctAndRecorded(t *testing.T) {
	cases := []struct {
		name     string
		code     int
		body     string
		wantHTTP int
		wantErr  string
	}{
		{"refused", 403, `{"error":"payout refused: The ME ID for this address is not active, so it cannot receive a payout.","code":"me_id_refused"}`, http.StatusUnprocessableEntity, "ME ID check failed"},
		{"unavailable", 503, `{"error":"payout paused: the recipient's ME ID could not be checked, so no payment was made","code":"me_id_unavailable"}`, http.StatusServiceUnavailable, "could not be checked"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			m := newMERig(t, meToken)
			ap := m.approveFor("case_1", 180, testRecipient, testSalt)
			m.api.chainErr = &struct {
				code int
				body string
			}{c.code, c.body}
			code, out := m.call(m.token, "treasury", payArgs(ap))
			if code != c.wantHTTP {
				t.Fatalf("want %d got %d %v", c.wantHTTP, code, out)
			}
			if !strings.Contains(out["error"].(string), c.wantErr) {
				t.Fatalf("error %v", out)
			}
			if _, has := out["tx_ref"]; has {
				t.Fatal("a refused payout returned a reference")
			}
			if m.api.payouts["case_1"] != "failed" {
				t.Fatalf("payout row %q, want failed", m.api.payouts["case_1"])
			}
			if r := m.api.failReasons["case_1"]; !strings.Contains(r, c.wantErr) || len(r) > 300 {
				t.Fatalf("failure reason %q", r)
			}
			for _, ty := range m.types() {
				if ty == "payout.sent" {
					t.Fatal("payout.sent logged")
				}
			}
		})
	}
}

func TestMEConnectorErrorsAreDistinct(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(403)
		w.Write([]byte(`{"error":"x","code":"me_id_refused"}`))
	}))
	defer srv.Close()
	c := MEConnector{APIURL: srv.URL, Token: "t"}
	_, _, err := c.recipient(context.Background(), "case_1")
	if !errorsIs(err, ErrIdentityRefused) || errorsIs(err, ErrIdentityUnavailable) {
		t.Fatalf("%v", err)
	}
}

func errorsIs(err, target error) bool {
	for err != nil {
		if err == target {
			return true
		}
		u, ok := err.(interface{ Unwrap() error })
		if !ok {
			return false
		}
		err = u.Unwrap()
	}
	return false
}

func rotatingToken(t *testing.T, st *secretstest.Store) *secrets.Source {
	t.Helper()
	r, err := secrets.NewResolver(context.Background(), func(k string) string {
		return map[string]string{"GLASSBOX_SECRETS_PROVIDER": "aws-secretsmanager", "INTERNAL_TOKEN_SECRET_ID": "tok"}[k]
	}, st)
	if err != nil {
		t.Fatal(err)
	}
	s, err := r.Secret(context.Background(), "INTERNAL_TOKEN")
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// A rotated internal token: the gateway's calls to the API and the connector's recipient lookup
// retry once with the refreshed token after a 401, with no restart.
func TestInternalTokenRotationRetries(t *testing.T) {
	st := secretstest.New()
	st.Set("tok", "old")
	src := rotatingToken(t, st)
	want := "new" // the API already rotated
	var hits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		if r.Header.Get("Authorization") != "Bearer "+want {
			w.WriteHeader(401)
			w.Write([]byte(`{"error":"unauthorized"}`))
			return
		}
		w.Write([]byte(`{"recipient":"tst1x","salt":"` + "BwcHBwcHBwc=" + `","ok":true}`))
	}))
	defer srv.Close()
	st.Set("tok", "new")

	g := &Gateway{apiURL: srv.URL, httpc: srv.Client(), internalSrc: src}
	var out map[string]any
	if err := g.get(context.Background(), "/x", &out); err != nil || out["ok"] != true {
		t.Fatalf("gateway call after rotation: %v", err)
	}
	if hits != 2 {
		t.Fatalf("expected 401 then one retry, got %d requests", hits)
	}

	// The connector, with its own source still on the old value when the API rotates.
	st2 := secretstest.New()
	st2.Set("tok", "new")
	src2 := rotatingToken(t, st2)
	want = "newer"
	st2.Set("tok", "newer")
	hits = 0
	c := MEConnector{APIURL: srv.URL, TokenSource: src2}
	rcp, salt, err := c.recipient(context.Background(), "case_1")
	if err != nil || rcp != "tst1x" || len(salt) == 0 {
		t.Fatalf("connector after rotation: %v", err)
	}
	if hits != 2 {
		t.Fatalf("connector: expected 401 then one retry, got %d", hits)
	}
}
