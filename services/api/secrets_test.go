package main

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"

	"glassbox/lib/secrets"
	"glassbox/lib/secrets/secretstest"
)

func smResolver(t *testing.T, st *secretstest.Store, m map[string]string) *secrets.Resolver {
	t.Helper()
	m["GLASSBOX_SECRETS_PROVIDER"] = "aws-secretsmanager"
	r, err := secrets.NewResolver(context.Background(), func(k string) string { return m[k] }, st)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// With the Secrets Manager provider the API takes INTERNAL_TOKEN and STAFF_TOKEN from the secrets,
// refuses plaintext ones, and accepts a rotated token without a restart.
func TestAPITokensFromSecretsManager(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	st := secretstest.New()
	st.Set("int", "sm-internal-1")
	st.Set("stf", "sm-staff-1")
	ids := func() map[string]string {
		return map[string]string{"INTERNAL_TOKEN_SECRET_ID": "int", "STAFF_TOKEN_SECRET_ID": "stf"}
	}

	// Refusals: plaintext alongside the provider, and a missing id. (setup left INTERNAL_TOKEN in
	// the process environment; the resolver here reads only its own map.)
	m := ids()
	m["INTERNAL_TOKEN"] = "plain"
	if _, err := NewAppWith(ctx, e.app.db, smResolver(t, st, m)); err == nil || !strings.Contains(err.Error(), "INTERNAL_TOKEN is set") || strings.Contains(err.Error(), "plain") {
		t.Fatalf("plaintext INTERNAL_TOKEN: %v", err)
	}
	m = ids()
	delete(m, "STAFF_TOKEN_SECRET_ID")
	if _, err := NewAppWith(ctx, e.app.db, smResolver(t, st, m)); err == nil || !strings.Contains(err.Error(), "STAFF_TOKEN_SECRET_ID") {
		t.Fatalf("missing id: %v", err)
	}

	app, err := NewAppWith(ctx, e.app.db, smResolver(t, st, ids()))
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(app.Routes())
	defer srv.Close()
	e2 := &env{t: t, srv: srv, log: e.log, app: app, lead: e.lead}
	bearer := func(tok string) map[string]string { return map[string]string{"Authorization": "Bearer " + tok} }
	pending := func(tok string) int {
		code, _ := e2.call("GET", "/internal/approvals/pending", bearer(tok), nil)
		return code
	}
	staff := func(tok string) int {
		code, _ := e2.call("GET", "/v1/me", map[string]string{"Authorization": "Bearer " + tok, "X-Staff-Id": "stf_admin"}, nil)
		return code
	}
	if pending("sm-internal-1") != 200 {
		t.Fatal("internal token from the secret")
	}
	if staff("sm-staff-1") != 200 {
		t.Fatal("staff token from the secret")
	}

	// Rotation without a restart.
	st.Set("int", "sm-internal-2")
	st.Set("stf", "sm-staff-2")
	if pending("sm-internal-2") != 200 {
		t.Fatal("rotated internal token refused")
	}
	if pending("sm-internal-1") != 401 {
		t.Fatal("old internal token still accepted after rotation")
	}
	if staff("sm-staff-2") != 200 || staff("sm-staff-1") != 401 {
		t.Fatal("staff token rotation")
	}
	// Wrong credentials stay refused: the secret's id, nothing, the other service's token.
	if pending("int") != 401 || pending("") != 401 || staff("sm-internal-2") != 401 {
		t.Fatal("wrong credentials accepted")
	}
}
