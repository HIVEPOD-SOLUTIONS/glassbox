package cache

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"glassbox/lib/cache/cachetest"
)

func env(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func mustNew(t *testing.T, cfg Config) *Client {
	t.Helper()
	c, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	return c
}

func TestConfigFromEnvSwitch(t *testing.T) {
	for _, tc := range []struct {
		v       string
		enabled bool
		bad     bool
	}{{"", false, false}, {"0", false, false}, {"false", false, false}, {"OFF", false, false}, {"1", true, false}, {"true", true, false}, {" On ", true, false}, {"enabled", false, true}, {"2", false, true}} {
		c, err := ConfigFromEnv(env(map[string]string{"VALKEY_ENABLED": tc.v}))
		if (err != nil) != tc.bad || c.Enabled != tc.enabled {
			t.Errorf("VALKEY_ENABLED=%q: enabled=%v err=%v", tc.v, c.Enabled, err)
		}
	}
	if _, err := ConfigFromEnv(env(map[string]string{"VALKEY_TIMEOUT_MS": "5"})); err == nil {
		t.Error("a 5 ms timeout should be refused")
	}
	if _, err := ConfigFromEnv(env(map[string]string{"VALKEY_TIMEOUT_MS": "soon"})); err == nil {
		t.Error("a timeout that is not a number should be refused")
	}
}

func TestEnabledNeedsAUsableURL(t *testing.T) {
	for _, u := range []string{"", "http://x:1", "valkey", "redis://", "redis://h:1/notanumber"} {
		if _, err := New(Config{Enabled: true, URL: u}); err == nil {
			t.Errorf("URL %q should be refused", u)
		}
	}
	// The disabled cache ignores the URL entirely, even a bad one.
	if _, err := New(Config{URL: "garbage"}); err != nil {
		t.Errorf("a disabled cache must not look at the URL: %v", err)
	}
}

func TestDisabledAndNilNeverTouchTheNetwork(t *testing.T) {
	srv := cachetest.New(t, "")
	off, _ := New(Config{Enabled: false, URL: srv.URL()})
	var nilc *Client
	for _, c := range []*Client{off, nilc} {
		if c.Active() || c.State() != "disabled" {
			t.Fatalf("state %q", c.State())
		}
		if _, err := c.Exists(context.Background(), "k"); err != ErrUnavailable {
			t.Errorf("Exists: %v", err)
		}
		if err := c.SetEx(context.Background(), "k", "v", time.Minute); err != ErrUnavailable {
			t.Errorf("SetEx: %v", err)
		}
		if _, err := c.Hit(context.Background(), "s", "k", time.Minute); err != ErrUnavailable {
			t.Errorf("Hit: %v", err)
		}
		c.Close()
	}
	if n := len(srv.Commands()); n != 0 {
		t.Fatalf("a disabled cache sent %d commands", n)
	}
}

func TestSetExistsRoundTrip(t *testing.T) {
	srv := cachetest.New(t, "")
	c := mustNew(t, Config{Enabled: true, URL: srv.URL()})
	ctx := context.Background()
	if ok, err := c.Exists(ctx, "k"); err != nil || ok {
		t.Fatalf("missing key: %v %v", ok, err)
	}
	if err := c.SetEx(ctx, "k", "1", 90*time.Second); err != nil {
		t.Fatal(err)
	}
	if ok, err := c.Exists(ctx, "k"); err != nil || !ok {
		t.Fatalf("set key: %v %v", ok, err)
	}
	if got := srv.TTL("k"); got != 90*time.Second {
		t.Fatalf("ttl %v", got)
	}
	srv.Advance(91 * time.Second)
	if ok, _ := c.Exists(ctx, "k"); ok {
		t.Fatal("the key should have expired")
	}
	if c.State() != "on" {
		t.Fatalf("state %q", c.State())
	}
}

func TestGetAndDel(t *testing.T) {
	srv := cachetest.New(t, "")
	c := mustNew(t, Config{Enabled: true, URL: srv.URL()})
	ctx := context.Background()
	if v, ok, err := c.Get(ctx, "k"); err != nil || ok || v != "" {
		t.Fatalf("missing: %q %v %v", v, ok, err)
	}
	c.SetEx(ctx, "k", "dlg_1", time.Minute)
	if v, ok, err := c.Get(ctx, "k"); err != nil || !ok || v != "dlg_1" {
		t.Fatalf("set: %q %v %v", v, ok, err)
	}
	if err := c.Del(ctx, "k"); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := c.Get(ctx, "k"); ok {
		t.Fatal("Del did not remove the key")
	}
	if err := c.Del(ctx, "never-set"); err != nil {
		t.Fatalf("deleting a missing key is not an error: %v", err)
	}
}

func TestHitCountsAWindowAndAlwaysSetsAnExpiry(t *testing.T) {
	srv := cachetest.New(t, "")
	c := mustNew(t, Config{Enabled: true, URL: srv.URL()})
	ctx := context.Background()
	for want := int64(1); want <= 3; want++ {
		if n, err := c.Hit(ctx, "login", "203.0.113.9", time.Minute); err != nil || n != want {
			t.Fatalf("hit %d: got %d, %v", want, n, err)
		}
	}
	if n, _ := c.Hit(ctx, "login", "203.0.113.10", time.Minute); n != 1 {
		t.Fatalf("another caller shares the count: %d", n)
	}
	// The window is created with its expiry in the same write as the count.
	cmds := srv.Commands()
	if len(cmds) < 2 || !strings.HasPrefix(cmds[0], "SET ") || !strings.HasSuffix(cmds[0], " 0 PX 60000 NX") || !strings.HasPrefix(cmds[1], "INCR ") {
		t.Fatalf("commands %q", cmds)
	}
	for _, cmd := range cmds {
		if strings.Contains(cmd, "203.0.113") {
			t.Fatalf("a raw address reached the server: %q", cmd)
		}
	}
	// A new window starts after the old one expires.
	srv.Advance(61 * time.Second)
	if n, _ := c.Hit(ctx, "login", "203.0.113.9", time.Minute); n != 1 {
		t.Fatalf("after the window: %d", n)
	}
}

func TestSignIn(t *testing.T) {
	srv := cachetest.New(t, "s3cret")
	ok := mustNew(t, Config{Enabled: true, URL: srv.URL()})
	if err := ok.Ping(context.Background()); err != nil {
		t.Fatalf("right password: %v", err)
	}
	bad := mustNew(t, Config{Enabled: true, URL: strings.Replace(srv.URL(), "s3cret", "wrong", 1)})
	if err := bad.Ping(context.Background()); err == nil {
		t.Fatal("a wrong password must fail")
	} else if strings.Contains(err.Error(), "wrong") {
		t.Fatalf("the error repeats the password: %v", err)
	}
}

func TestBreakerOpensThenRecovers(t *testing.T) {
	srv := cachetest.New(t, "")
	now := time.Unix(1_700_000_000, 0)
	c := mustNew(t, Config{Enabled: true, URL: srv.URL(), Timeout: 200 * time.Millisecond})
	c.now = func() time.Time { return now }
	ctx := context.Background()
	if err := c.Ping(ctx); err != nil {
		t.Fatal(err)
	}
	srv.SetDown(true)
	for i := 0; i < breakAfter; i++ {
		if err := c.Ping(ctx); err == nil || err == ErrUnavailable {
			t.Fatalf("call %d should fail on the wire, got %v", i, err)
		}
	}
	if c.Active() || c.State() != "open" {
		t.Fatalf("the breaker should be open, state %q", c.State())
	}
	if err := c.Ping(ctx); err != ErrUnavailable {
		t.Fatalf("an open breaker must skip the network: %v", err)
	}
	srv.SetDown(false)
	now = now.Add(breakFor + time.Second)
	if err := c.Ping(ctx); err != nil {
		t.Fatalf("after the pause the cache should try again: %v", err)
	}
	if c.State() != "on" {
		t.Fatalf("state %q", c.State())
	}
}

func TestOffFileTurnsItOffWithoutARestart(t *testing.T) {
	srv := cachetest.New(t, "")
	off := filepath.Join(t.TempDir(), "valkey.off")
	now := time.Unix(1_700_000_000, 0)
	c := mustNew(t, Config{Enabled: true, URL: srv.URL(), OffFile: off})
	c.now = func() time.Time { return now }
	ctx := context.Background()
	if err := c.Ping(ctx); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(off, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	now = now.Add(2 * time.Second)
	if err := c.Ping(ctx); err != ErrUnavailable || c.State() != "off" {
		t.Fatalf("with the file the cache must be off: %v, %q", err, c.State())
	}
	sent := len(srv.Commands())
	c.Ping(ctx)
	if len(srv.Commands()) != sent {
		t.Fatal("an off cache sent a command")
	}
	os.Remove(off)
	now = now.Add(2 * time.Second)
	if err := c.Ping(ctx); err != nil || c.State() != "on" {
		t.Fatalf("without the file the cache must be back on: %v, %q", err, c.State())
	}
}

func TestServerNeverStartedIsAnErrorNotAHang(t *testing.T) {
	srv := cachetest.New(t, "")
	url := srv.URL()
	srv.Close()
	c := mustNew(t, Config{Enabled: true, URL: url, Timeout: 100 * time.Millisecond})
	start := time.Now()
	if _, err := c.Exists(context.Background(), "k"); err == nil {
		t.Fatal("a dead server must be an error")
	}
	if time.Since(start) > 2*time.Second {
		t.Fatal("a dead server must not hold the caller")
	}
}

func TestKeyNamespace(t *testing.T) {
	c := mustNew(t, Config{Enabled: true, URL: "redis://h:1", Prefix: "gb:"})
	if got := c.Key("revoked", "abc"); got != "gb:revoked:abc" {
		t.Fatal(got)
	}
	var nilc *Client
	if got := nilc.Key("x"); got != "glassbox:x" {
		t.Fatal(got)
	}
}

func TestFromEnvResolvesTheURLOnlyWhenEnabled(t *testing.T) {
	called := 0
	resolve := func() (string, error) { called++; return "redis://h:1", nil }
	off, err := FromEnv(env(map[string]string{}), resolve)
	if err != nil || off.Active() || called != 0 {
		t.Fatalf("disabled: err=%v active=%v resolved=%d", err, off.Active(), called)
	}
	on, err := FromEnv(env(map[string]string{"VALKEY_ENABLED": "1"}), resolve)
	if err != nil || called != 1 || on.State() != "on" {
		t.Fatalf("enabled: err=%v resolved=%d state=%q", err, called, on.State())
	}
	if _, err := FromEnv(env(map[string]string{"VALKEY_ENABLED": "1"}), func() (string, error) { return "", nil }); err == nil {
		t.Fatal("enabled without a URL must fail at start")
	}
	if _, err := FromEnv(env(map[string]string{"VALKEY_ENABLED": "maybe"}), resolve); err == nil {
		t.Fatal("an unclear switch must fail at start")
	}
}

func TestTLS(t *testing.T) {
	srv := cachetest.New(t, "s3cret")
	url, caPEM := srv.ServeTLS(t)
	ctx := context.Background()

	// Trusted through VALKEY_CA_FILE: works, password and all.
	ca := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(ca, caPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	c := mustNew(t, Config{Enabled: true, URL: url, CAFile: ca})
	if err := c.SetEx(ctx, "k", "1", time.Minute); err != nil {
		t.Fatalf("with the CA: %v", err)
	}
	if ok, err := c.Exists(ctx, "k"); err != nil || !ok {
		t.Fatalf("over TLS: %v %v", ok, err)
	}

	// Not trusted (system roots): the handshake must fail, never fall back to plain text.
	bad := mustNew(t, Config{Enabled: true, URL: url, Timeout: time.Second})
	if err := bad.Ping(ctx); err == nil {
		t.Fatal("a certificate no root vouches for must be refused")
	}

	// Plain text to a TLS port fails too.
	plain := mustNew(t, Config{Enabled: true, URL: strings.Replace(url, "rediss://", "redis://", 1), Timeout: 300 * time.Millisecond})
	if err := plain.Ping(ctx); err == nil {
		t.Fatal("redis:// against a TLS port must not work")
	}
}

func TestCAFileMistakes(t *testing.T) {
	dir := t.TempDir()
	junk := filepath.Join(dir, "junk.pem")
	os.WriteFile(junk, []byte("not a certificate"), 0o600)
	for name, cfg := range map[string]Config{
		"missing file":    {Enabled: true, URL: "rediss://h:1", CAFile: filepath.Join(dir, "nope.pem")},
		"not pem":         {Enabled: true, URL: "rediss://h:1", CAFile: junk},
		"plain with a CA": {Enabled: true, URL: "redis://h:1", CAFile: junk},
	} {
		if _, err := New(cfg); err == nil {
			t.Errorf("%s should be refused", name)
		}
	}
}
