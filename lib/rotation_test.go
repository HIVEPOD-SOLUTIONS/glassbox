package lib

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"glassbox/lib/secrets"
	"glassbox/lib/secrets/secretstest"
)

func rotating(t *testing.T, st *secretstest.Store) *secrets.Source {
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

func TestBearerAuthSourceAcceptsRotatedToken(t *testing.T) {
	st := secretstest.New()
	st.Set("tok", "old")
	src := rotating(t, st)
	h := BearerAuthSource(src, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(204) })
	do := func(tok string) int {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest("GET", "/", nil)
		if tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
		h(rec, req)
		return rec.Code
	}
	if do("old") != 204 {
		t.Fatal("basic auth")
	}
	st.Set("tok", "new") // rotated in Secrets Manager; the service has not been restarted
	if do("new") != 204 {
		t.Fatal("rotated token refused")
	}
	if do("old") != 401 || do("nope") != 401 || do("") != 401 {
		t.Fatal("old, wrong or missing token accepted")
	}
	// Development: a static empty token disables the check, as BearerAuth always did.
	open := BearerAuthSource(secrets.Static(""), func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(204) })
	rec := httptest.NewRecorder()
	open(rec, httptest.NewRequest("GET", "/", nil))
	if rec.Code != 204 {
		t.Fatal("dev default changed")
	}
}

func TestLogClientRetriesOnceAfterRotation(t *testing.T) {
	st := secretstest.New()
	st.Set("tok", "old")
	src := rotating(t, st)
	hits := 0
	want := "new"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		if r.Header.Get("Authorization") != "Bearer "+want {
			http.Error(w, "unauthorized", 401)
			return
		}
		w.Write([]byte(`{"index":7,"leaf_hash":"x"}`))
	}))
	defer srv.Close()
	c := NewLogClient(srv.URL, "")
	c.TokenSource = src
	st.Set("tok", "new") // server side rotated; the client still holds "old"
	if _, err := c.Append(context.Background(), Record{}); err != nil {
		t.Fatalf("append after rotation: %v", err)
	}
	if hits != 2 {
		t.Fatalf("expected one 401 then one retry, got %d requests", hits)
	}
	// A genuinely wrong token is not retried in a loop.
	want = "never-matches"
	hits = 0
	if _, err := c.Append(context.Background(), Record{}); err == nil {
		t.Fatal("wrong token accepted")
	}
	if hits > 2 {
		t.Fatalf("retry storm: %d requests", hits)
	}
}
