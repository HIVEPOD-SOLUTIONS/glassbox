package main

import (
	"context"
	"testing"

	"glassbox/lib/secrets"
	"glassbox/lib/secrets/secretstest"
)

// The append token follows rotation in Secrets Manager without a restart.
func TestAppendTokenRotation(t *testing.T) {
	st := secretstest.New()
	st.Set("tok", "tok-1")
	res, err := secrets.NewResolver(context.Background(), func(k string) string {
		return map[string]string{"GLASSBOX_SECRETS_PROVIDER": "aws-secretsmanager", "INTERNAL_TOKEN_SECRET_ID": "tok"}[k]
	}, st)
	if err != nil {
		t.Fatal(err)
	}
	src, err := res.Secret(context.Background(), "INTERNAL_TOKEN")
	if err != nil {
		t.Fatal(err)
	}
	s, api := newTestServer(t, t.TempDir())
	s.appendTk, s.appendSrc = src.Value(), src
	h := s.Routes()
	if w := post(t, h, signed(t, api, "case_1", 1), "tok-1"); w.Code != 201 {
		t.Fatalf("append with the current token: %d %s", w.Code, w.Body)
	}
	st.Set("tok", "tok-2")
	if w := post(t, h, signed(t, api, "case_2", 2), "tok-2"); w.Code != 201 {
		t.Fatalf("append with the rotated token: %d %s", w.Code, w.Body)
	}
	if w := post(t, h, signed(t, api, "case_3", 3), "tok-1"); w.Code != 401 {
		t.Fatalf("old token after rotation: %d", w.Code)
	}
}
