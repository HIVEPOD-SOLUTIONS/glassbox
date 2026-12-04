package secrets

import (
	"context"
	"testing"
	"time"

	"glassbox/lib/secrets/secretstest"
)

// The on-failure refresh is limited to one per interval, and works again after the interval.
func TestRefreshOnFailureWindow(t *testing.T) {
	st := secretstest.New()
	st.Set("id", "v1")
	now := time.Unix(1000, 0)
	r, err := NewResolver(context.Background(), func(k string) string {
		return map[string]string{"GLASSBOX_SECRETS_PROVIDER": ProviderAWSSecrets, "X_SECRET_ID": "id"}[k]
	}, st)
	if err != nil {
		t.Fatal(err)
	}
	r.now = func() time.Time { return now }
	s, err := r.Secret(context.Background(), "X")
	if err != nil {
		t.Fatal(err)
	}
	s.now = r.now
	st.Set("id", "v2")
	if !s.RefreshOnFailure(context.Background()) || s.Value() != "v2" {
		t.Fatal("first failure must refresh")
	}
	st.Set("id", "v3")
	now = now.Add(9 * time.Second)
	if s.RefreshOnFailure(context.Background()) || s.Value() != "v2" {
		t.Fatal("refresh inside the window")
	}
	now = now.Add(2 * time.Second)
	if !s.RefreshOnFailure(context.Background()) || s.Value() != "v3" {
		t.Fatal("refresh after the window")
	}
}
