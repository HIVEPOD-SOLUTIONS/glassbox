package secrets_test

import (
	"bytes"
	"context"
	"errors"
	"log"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"glassbox/lib/secrets"
	"glassbox/lib/secrets/secretstest"
)

func env(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

const (
	tokenValue = "tok-VALUE-must-never-leak-1"
	dbPass     = "p@ss/w:rd#SECRET-2"
)

func newAWS(t *testing.T, m map[string]string, st *secretstest.Store) *secrets.Resolver {
	t.Helper()
	m["GLASSBOX_SECRETS_PROVIDER"] = "aws-secretsmanager"
	r, err := secrets.NewResolver(context.Background(), env(m), st)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestDevDefaultUnchanged(t *testing.T) {
	r, err := secrets.NewResolver(context.Background(), env(map[string]string{"INTERNAL_TOKEN": "dev"}), nil)
	if err != nil || r.Enabled() {
		t.Fatalf("%v %v", r, err)
	}
	s, err := r.Secret(context.Background(), "INTERNAL_TOKEN")
	if err != nil || s.Value() != "dev" || s.Refreshable() {
		t.Fatalf("%q %v", s.Value(), err)
	}
	// Unset stays empty, exactly as os.Getenv did.
	if s, err := r.Secret(context.Background(), "STAFF_TOKEN"); err != nil || s.Value() != "" {
		t.Fatal(err)
	}
	db, err := r.DatabaseURL(context.Background())
	if err != nil || db.Value() != "" {
		t.Fatal(err)
	}
}

func TestProviderSelection(t *testing.T) {
	for v, want := range map[string]bool{"": false, "local": false, "aws-secretsmanager": true} {
		got, err := secrets.Selected(env(map[string]string{"GLASSBOX_SECRETS_PROVIDER": v}))
		if err != nil || got != want {
			t.Errorf("%q: %v %v", v, got, err)
		}
	}
	if _, err := secrets.Selected(env(map[string]string{"GLASSBOX_SECRETS_PROVIDER": "vault"})); err == nil {
		t.Error("unknown provider accepted")
	}
	if _, err := secrets.NewResolver(context.Background(), env(map[string]string{"GLASSBOX_SECRETS_PROVIDER": "aws"}), nil); err == nil {
		t.Error("typo accepted")
	}
}

func TestRefusalRules(t *testing.T) {
	ctx := context.Background()
	st := secretstest.New()
	st.Set("arn:tok", tokenValue)
	for _, name := range []string{"INTERNAL_TOKEN", "STAFF_TOKEN", "DATABASE_URL"} {
		// Plaintext alongside the provider: refused, naming the variable, never echoing the value.
		r := newAWS(t, map[string]string{name: tokenValue, name + "_SECRET_ID": "arn:tok"}, st)
		var err error
		if name == "DATABASE_URL" {
			_, err = r.DatabaseURL(ctx)
		} else {
			_, err = r.Secret(ctx, name)
		}
		if err == nil || !strings.Contains(err.Error(), name+" is set") || strings.Contains(err.Error(), tokenValue) {
			t.Errorf("%s plaintext: %v", name, err)
		}
		// Missing id: startup error naming the variable.
		r = newAWS(t, map[string]string{}, st)
		if name == "DATABASE_URL" {
			_, err = r.DatabaseURL(ctx)
		} else {
			_, err = r.Secret(ctx, name)
		}
		if err == nil || !strings.Contains(err.Error(), name+"_SECRET_ID") {
			t.Errorf("%s missing id: %v", name, err)
		}
	}
	// The id without the provider is refused the other way round.
	r, _ := secrets.NewResolver(ctx, env(map[string]string{"INTERNAL_TOKEN_SECRET_ID": "x"}), nil)
	if _, err := r.Secret(ctx, "INTERNAL_TOKEN"); err == nil || !strings.Contains(err.Error(), "INTERNAL_TOKEN_SECRET_ID") {
		t.Errorf("id without provider: %v", err)
	}
	// Optional: absent id is fine, plaintext still refused.
	r = newAWS(t, map[string]string{}, st)
	if s, err := r.Optional(ctx, "SMS_API_KEY"); err != nil || s.Value() != "" {
		t.Errorf("optional absent: %v", err)
	}
	r = newAWS(t, map[string]string{"SMS_API_KEY": "k"}, st)
	if _, err := r.Optional(ctx, "SMS_API_KEY"); err == nil {
		t.Error("optional plaintext accepted")
	}
	// Empty and missing secrets fail at startup.
	st.Set("arn:empty", "  \n")
	r = newAWS(t, map[string]string{"INTERNAL_TOKEN_SECRET_ID": "arn:empty"}, st)
	if _, err := r.Secret(ctx, "INTERNAL_TOKEN"); err == nil {
		t.Error("empty secret accepted")
	}
	r = newAWS(t, map[string]string{"INTERNAL_TOKEN_SECRET_ID": "arn:absent"}, st)
	if _, err := r.Secret(ctx, "INTERNAL_TOKEN"); err == nil || !strings.Contains(err.Error(), "INTERNAL_TOKEN") {
		t.Errorf("absent: %v", err)
	}
}

func TestPlainStringTrimmedAndCached(t *testing.T) {
	ctx := context.Background()
	st := secretstest.New()
	st.Set("id1", tokenValue+"\n")
	r := newAWS(t, map[string]string{"INTERNAL_TOKEN_SECRET_ID": "id1"}, st)
	s, err := r.Secret(ctx, "INTERNAL_TOKEN")
	if err != nil || s.Value() != tokenValue {
		t.Fatalf("%q %v", s.Value(), err)
	}
	for i := 0; i < 50; i++ {
		_ = s.Value()
		_ = s.Match(tokenValue)
	}
	if st.Count("id1") != 1 {
		t.Fatalf("value reads hit the store %d times", st.Count("id1"))
	}
}

func TestRotationBackgroundAndOnFailure(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	st := secretstest.New()
	st.Set("id1", "old-token")
	m := map[string]string{"INTERNAL_TOKEN_SECRET_ID": "id1", "GLASSBOX_SECRETS_FAIL_REFRESH_SECONDS": "3600"}
	r := newAWS(t, m, st)
	s, _ := r.Secret(ctx, "INTERNAL_TOKEN")

	// Rotation: until a refresh, the old value is what is held.
	st.Set("id1", "new-token")
	if s.Value() != "old-token" {
		t.Fatal("value changed without a refresh")
	}
	// On a failed authentication with the new token, one refresh picks it up.
	if !s.Match("new-token") {
		t.Fatal("rotated token not accepted after the on-failure refresh")
	}
	if s.Value() != "new-token" {
		t.Fatal("not refreshed")
	}
	if s.Match("old-token") {
		t.Fatal("old token still accepted")
	}
	// Rate limit: a flood of wrong tokens costs at most the one refresh already spent.
	before := st.Count("id1")
	for i := 0; i < 100; i++ {
		if s.Match("wrong") {
			t.Fatal("wrong token matched")
		}
	}
	if st.Count("id1") != before {
		t.Fatalf("on-failure refresh not rate limited: %d extra reads", st.Count("id1")-before)
	}

	// Background loop.
	m2 := map[string]string{"INTERNAL_TOKEN_SECRET_ID": "id1", "GLASSBOX_SECRETS_TTL_SECONDS": "1"}
	r2 := newAWS(t, m2, st)
	s2, _ := r2.Secret(ctx, "INTERNAL_TOKEN")
	st.Set("id1", "newer-token")
	r2.Start(ctx)
	deadline := time.Now().Add(5 * time.Second)
	for s2.Value() != "newer-token" && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if s2.Value() != "newer-token" {
		t.Fatal("background refresh did not pick up the rotation")
	}
}

func TestRefreshFailureKeepsValueAndLeaksNothing(t *testing.T) {
	ctx := context.Background()
	st := secretstest.New()
	st.Set("id1", tokenValue)
	r := newAWS(t, map[string]string{"INTERNAL_TOKEN_SECRET_ID": "id1"}, st)
	s, _ := r.Secret(ctx, "INTERNAL_TOKEN")
	st.SetErr(errors.New("AccessDeniedException: not allowed"))
	var buf bytes.Buffer
	log.SetOutput(&buf)
	defer log.SetOutput(nil)
	err := s.Refresh(ctx)
	r.RefreshAll(ctx)
	s.RefreshOnFailure(ctx)
	if err == nil || s.Value() != tokenValue {
		t.Fatalf("outage dropped the value: %v", err)
	}
	if strings.Contains(err.Error(), tokenValue) || strings.Contains(buf.String(), tokenValue) {
		t.Fatal("secret value leaked into an error or the log")
	}
	if !s.Match(tokenValue) {
		t.Fatal("cached value must keep working during an outage")
	}
	// Startup with an outage is an error naming the variable.
	r2 := newAWS(t, map[string]string{"STAFF_TOKEN_SECRET_ID": "id1"}, st)
	if _, err := r2.Secret(ctx, "STAFF_TOKEN"); err == nil || !strings.Contains(err.Error(), "STAFF_TOKEN") {
		t.Fatalf("%v", err)
	}
}

func TestMatchConcurrentRefreshSingleFlight(t *testing.T) {
	st := secretstest.New()
	st.Set("id1", "a")
	r := newAWS(t, map[string]string{"INTERNAL_TOKEN_SECRET_ID": "id1"}, st)
	s, _ := r.Secret(context.Background(), "INTERNAL_TOKEN")
	st.Set("id1", "b")
	var ok atomic.Int32
	done := make(chan bool)
	for i := 0; i < 20; i++ {
		go func() {
			if s.Match("b") {
				ok.Add(1)
			}
			done <- true
		}()
	}
	for i := 0; i < 20; i++ {
		<-done
	}
	if ok.Load() != 20 {
		t.Fatalf("only %d of 20 concurrent callers accepted the rotated token", ok.Load())
	}
}

func TestStaticMatchEmptyNeverMatches(t *testing.T) {
	if secrets.Static("").Match("") {
		t.Fatal("empty secret must not match")
	}
	if !secrets.Static("x").Match("x") || secrets.Static("x").Match("y") {
		t.Fatal("static compare")
	}
}

func TestDatabaseURLJSON(t *testing.T) {
	ctx := context.Background()
	st := secretstest.New()
	st.Set("db", `{"username":"gb","password":"`+dbPass+`","engine":"postgres","host":"db.example.internal","port":5433,"dbname":"glassbox","dbInstanceIdentifier":"x"}`)
	r := newAWS(t, map[string]string{"DATABASE_URL_SECRET_ID": "db"}, st)
	s, err := r.DatabaseURL(ctx)
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(s.Value())
	if err != nil {
		t.Fatal(err)
	}
	pw, _ := u.User.Password()
	if u.Scheme != "postgres" || u.Host != "db.example.internal:5433" || u.Path != "/glassbox" || u.User.Username() != "gb" || pw != dbPass {
		t.Fatalf("assembled URL wrong: scheme=%s host=%s path=%s", u.Scheme, u.Host, u.Path)
	}
	// Default port and sslmode.
	st.Set("db2", `{"username":"gb","password":"p","host":"h","dbname":"d","sslmode":"require"}`)
	r = newAWS(t, map[string]string{"DATABASE_URL_SECRET_ID": "db2"}, st)
	s, _ = r.DatabaseURL(ctx)
	if s.Value() != "postgres://gb:p@h:5432/d?sslmode=require" {
		t.Fatalf("%s", s.Value())
	}
	// Plain URL string secret.
	st.Set("db3", "postgres://u:p@h/d\n")
	r = newAWS(t, map[string]string{"DATABASE_URL_SECRET_ID": "db3"}, st)
	if s, err = r.DatabaseURL(ctx); err != nil || s.Value() != "postgres://u:p@h/d" {
		t.Fatalf("%v", err)
	}
	// Rotation of the password flows through.
	st.Set("db3", "postgres://u:p2@h/d")
	if err := s.Refresh(ctx); err != nil || s.Value() != "postgres://u:p2@h/d" {
		t.Fatal("rotation")
	}
	// Bad JSON: error names keys, never values.
	for _, bad := range []string{
		`{"username":"gb","password":"` + dbPass + `","host":"h"}`,
		`{"username":"gb","password":"` + dbPass + `","host":"h","dbname":"d","port":"abc"}`,
		`{"password":"` + dbPass + `", broken`,
	} {
		st.Set("bad", bad)
		r = newAWS(t, map[string]string{"DATABASE_URL_SECRET_ID": "bad"}, st)
		_, err := r.DatabaseURL(ctx)
		if err == nil || strings.Contains(err.Error(), dbPass) || strings.Contains(err.Error(), "SECRET-2") {
			t.Errorf("bad JSON %q: %v", bad[:12], err)
		}
	}
	st.Set("bad", `{"username":"gb","password":"`+dbPass+`","host":"h"}`)
	r = newAWS(t, map[string]string{"DATABASE_URL_SECRET_ID": "bad"}, st)
	if _, err := r.DatabaseURL(ctx); err == nil || !strings.Contains(err.Error(), "dbname") {
		t.Errorf("missing key not named: %v", err)
	}
}
