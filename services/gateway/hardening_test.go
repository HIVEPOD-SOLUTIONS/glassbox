package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"glassbox/lib/secrets"
)

func TestKillSwitchFailsClosed(t *testing.T) {
	dir := t.TempDir()
	g := &Gateway{}
	if g.isPaused() {
		t.Fatal("no kill switch configured: not paused")
	}
	g.pausedFile = filepath.Join(dir, "paused")
	if g.isPaused() {
		t.Fatal("no such file: not paused")
	}
	os.WriteFile(g.pausedFile, nil, 0o600)
	if !g.isPaused() {
		t.Fatal("the file exists: paused")
	}
	// A path that cannot be examined (here, a file used as a directory) is not "no such file": pause, do not pay.
	g.pausedFile = filepath.Join(g.pausedFile, "child")
	if !g.isPaused() {
		t.Fatal("when the switch cannot be read the gateway must stay paused")
	}
}

// simAsyncEnv is the smallest environment that builds the simulated asynchronous rail.
func simAsyncEnv(extra map[string]string) func(string) string {
	m := map[string]string{
		"PAYOUT_RAIL": "simulated-async", "PAYOUT_ROUTES": `[{"prefix":"+254","provider":"simulated-async","currency":"USD"}]`,
		"PAYOUT_FX_RATES": `{}`, "PAYOUT_FX_MAX_AGE_HOURS": "24", "PAYOUT_LIMITS": `{"simulated-async:USD":{"min":"1","max":"1000"}}`,
	}
	for k, v := range extra {
		m[k] = v
	}
	return func(k string) string { return m[k] }
}

func buildSimAsync(t *testing.T, extra map[string]string) error {
	t.Helper()
	get := simAsyncEnv(extra)
	res, _ := secrets.NewResolver(context.Background(), get, nil)
	_, err := mobileRailFromEnv(context.Background(), get, res, &Gateway{}, secrets.Static("tok"))
	return err
}

func TestTheSimulatedAsyncRailIsDevelopmentOnly(t *testing.T) {
	if err := buildSimAsync(t, nil); err == nil || !strings.Contains(err.Error(), "development only") {
		t.Fatalf("outside development it confirms any reference as paid: %v", err)
	}
	if err := buildSimAsync(t, map[string]string{"GLASSBOX_DEV_KEYS": "1"}); err != nil {
		t.Fatalf("in development: %v", err)
	}
}

func TestNotFoundGraceHasAFloor(t *testing.T) {
	dev := map[string]string{"GLASSBOX_DEV_KEYS": "1"}
	for grace, wantErr := range map[string]bool{"1": true, "119": true, "120": false, "600": false} {
		extra := map[string]string{"PAYOUT_NOTFOUND_GRACE_SECONDS": grace}
		for k, v := range dev {
			extra[k] = v
		}
		err := buildSimAsync(t, extra)
		if (err != nil) != wantErr {
			t.Errorf("grace %s: %v", grace, err)
		}
	}
}

func TestAnFXRateDatedInTheFutureIsRefused(t *testing.T) {
	future := time.Now().Add(48 * time.Hour).UTC().Format(time.RFC3339)
	if _, err := parseFX(`{"KES":"129.50"}`, future, "24"); err == nil || !strings.Contains(err.Error(), "future") {
		t.Fatalf("a future as_of would keep the rate from ever going stale: %v", err)
	}
	if _, err := parseFX(`{"KES":{"rate":"129.50","as_of":"`+future+`"}}`, "", "24"); err == nil {
		t.Fatal("a future as_of in the entry")
	}
	if _, err := parseFX(`{"KES":"129.50"}`, time.Now().Add(time.Minute).UTC().Format(time.RFC3339), "24"); err != nil {
		t.Fatalf("a minute of clock skew is fine: %v", err)
	}
	if _, err := parseFX(`{"KES":"129.50"}`, time.Now().Add(-time.Hour).UTC().Format(time.RFC3339), "24"); err != nil {
		t.Fatal(err)
	}
}
