package events

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func env(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

type fakeSink struct {
	mu    sync.Mutex
	got   []item
	err   error
	block chan struct{} // when set, publish waits for it to close
}

func (f *fakeSink) publish(subject, id string, data []byte, _ time.Duration) error {
	if f.block != nil {
		<-f.block
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return f.err
	}
	f.got = append(f.got, item{subject: subject, id: id, data: data})
	return nil
}
func (f *fakeSink) close() {}
func (f *fakeSink) items() []item {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]item(nil), f.got...)
}

func newFake(t *testing.T, cfg Config, f *fakeSink) (*Client, *int) {
	t.Helper()
	cfg.Enabled, cfg.URL = true, "nats://127.0.0.1:4222"
	c, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	dials := new(int)
	var mu sync.Mutex
	c.connect = func(Config) (sink, error) {
		mu.Lock()
		*dials++
		mu.Unlock()
		if f == nil {
			return nil, errors.New("connection refused")
		}
		return f, nil
	}
	t.Cleanup(c.Close)
	return c, dials
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for i := 0; i < 400; i++ {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func TestConfigFromEnv(t *testing.T) {
	for _, tc := range []struct {
		v       string
		enabled bool
		bad     bool
	}{{"", false, false}, {"0", false, false}, {"OFF", false, false}, {"1", true, false}, {" true ", true, false}, {"enabled", false, true}, {"2", false, true}} {
		c, err := ConfigFromEnv(env(map[string]string{"NATS_ENABLED": tc.v}), "api")
		if (err != nil) != tc.bad || c.Enabled != tc.enabled {
			t.Errorf("NATS_ENABLED=%q: %v %v", tc.v, c.Enabled, err)
		}
	}
	for k, v := range map[string]string{"NATS_STREAM": "has space", "NATS_STREAM_REPLICAS": "9", "NATS_QUEUE_SIZE": "3", "NATS_TIMEOUT_MS": "5"} {
		if _, err := ConfigFromEnv(env(map[string]string{k: v}), "api"); err == nil {
			t.Errorf("%s=%s should be refused", k, v)
		}
	}
	c, _ := ConfigFromEnv(env(map[string]string{}), "gateway")
	if c.Stream != "GLASSBOX" || c.Queue != 1000 || c.Service != "gateway" {
		t.Errorf("defaults: %+v", c)
	}
}

func TestEnabledNeedsAUsableURL(t *testing.T) {
	for _, u := range []string{"", "http://x:1", "nats://", "redis://h:1"} {
		if _, err := New(Config{Enabled: true, URL: u}); err == nil {
			t.Errorf("URL %q should be refused", u)
		}
	}
	for _, c := range []Config{{Enabled: true, URL: "nats://h:1", Creds: "/no/such/file"}, {Enabled: true, URL: "tls://h:1", CAFile: "/no/such/file"}} {
		if _, err := New(c); err == nil {
			t.Errorf("a missing file should be refused: %+v", c)
		}
	}
	if _, err := New(Config{URL: "garbage"}); err != nil {
		t.Errorf("a disabled publisher must not look at the URL: %v", err)
	}
}

func TestFromEnvResolvesTheURLOnlyWhenEnabled(t *testing.T) {
	called := 0
	resolve := func() (string, error) { called++; return "nats://h:4222", nil }
	off, err := FromEnv(env(nil), "api", resolve)
	if err != nil || off.Active() || called != 0 {
		t.Fatalf("disabled: %v %v %d", err, off.Active(), called)
	}
	on, err := FromEnv(env(map[string]string{"NATS_ENABLED": "1"}), "api", resolve)
	if err != nil || called != 1 || !on.Active() {
		t.Fatalf("enabled: %v %d", err, called)
	}
	on.Close()
}

func TestDisabledAndNilNeverConnect(t *testing.T) {
	off, _ := New(Config{})
	off.connect = func(Config) (sink, error) { t.Fatal("a disabled publisher connected"); return nil, nil }
	var nilc *Client
	for _, c := range []*Client{off, nilc} {
		c.Publish("payout.sent", Payout{PayoutID: "p"})
		if c.Active() || c.State() != "disabled" {
			t.Fatalf("state %q", c.State())
		}
		if s, d := c.Stats(); s != 0 || d != 0 {
			t.Fatalf("stats %d %d", s, d)
		}
		c.Close()
	}
}

func TestPublishSendsAnEnvelopeWithADedupID(t *testing.T) {
	f := &fakeSink{}
	c, _ := newFake(t, Config{Service: "api"}, f)
	c.Publish("payout.sent", Payout{PayoutID: "pay_1", Status: "sent", AmountCents: 1234})
	waitFor(t, "the event", func() bool { return len(f.items()) == 1 })
	it := f.items()[0]
	if it.subject != "glassbox.payout.sent" || it.id == "" {
		t.Fatalf("%+v", it)
	}
	var env struct {
		ID, Type, Service string
		Time              time.Time
		Data              Payout
	}
	if err := json.Unmarshal(it.data, &env); err != nil {
		t.Fatal(err)
	}
	if env.ID != it.id || env.Type != "payout.sent" || env.Service != "api" || env.Data.AmountCents != 1234 || env.Time.IsZero() {
		t.Fatalf("%+v", env)
	}
	if c.State() != "on" {
		t.Fatalf("state %q", c.State())
	}
	if s, d := c.Stats(); s != 1 || d != 0 {
		t.Fatalf("stats %d %d", s, d)
	}
}

func TestBadSubjectsAreDropped(t *testing.T) {
	f := &fakeSink{}
	c, _ := newFake(t, Config{}, f)
	for _, s := range []string{"", "Payout.Sent", "a..b", "a b", "a.>", "a.*", "payout.sent\r\nPUB x 1"} {
		c.Publish(s, nil)
	}
	c.Publish("ok.event", nil)
	waitFor(t, "the good event", func() bool { return len(f.items()) == 1 })
	if _, d := c.Stats(); d != 7 {
		t.Fatalf("dropped %d", d)
	}
	if LogSubject("gateway.block") != "log.gateway.block" || LogSubject("Bad Type") != "" || LogSubject("") != "" {
		t.Fatal("LogSubject")
	}
}

func TestAFullQueueDropsWithoutBlocking(t *testing.T) {
	f := &fakeSink{block: make(chan struct{})}
	c, _ := newFake(t, Config{Queue: 10}, f)
	start := time.Now()
	for i := 0; i < 200; i++ {
		c.Publish("alert.test", nil)
	}
	if time.Since(start) > time.Second {
		t.Fatal("Publish blocked the caller")
	}
	if _, d := c.Stats(); d < 150 {
		t.Fatalf("only %d dropped of 200 with a queue of 10", d)
	}
	close(f.block)
}

func TestServerDownDropsThenBreakerThenRecovers(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	var f *fakeSink // nil: connecting fails
	c, dials := newFake(t, Config{}, f)
	c.now = func() time.Time { return now }
	if c.State() != "connecting" {
		t.Fatalf("state %q", c.State())
	}
	for i := 0; i < breakAfter; i++ {
		c.Publish("alert.test", nil)
	}
	waitFor(t, "failures", func() bool { _, d := c.Stats(); return d >= breakAfter })
	before := *dials
	c.Publish("alert.test", nil)
	waitFor(t, "a drop while open", func() bool { _, d := c.Stats(); return d > breakAfter })
	if *dials != before {
		t.Fatal("an open breaker must not dial")
	}
	// The server comes back after the pause.
	good := &fakeSink{}
	c.connect = func(Config) (sink, error) { return good, nil }
	now = now.Add(breakFor + time.Second)
	c.Publish("alert.test", nil)
	waitFor(t, "recovery", func() bool { return len(good.items()) == 1 })
	if c.State() != "on" {
		t.Fatalf("state %q", c.State())
	}
}

func TestAPublishErrorDoesNotReachTheCaller(t *testing.T) {
	f := &fakeSink{err: errors.New("no responders")}
	c, _ := newFake(t, Config{}, f)
	c.Publish("alert.test", nil) // returns nothing, panics never
	waitFor(t, "the drop", func() bool { _, d := c.Stats(); return d == 1 })
}

func TestOffFileTurnsItOffWithoutARestart(t *testing.T) {
	f := &fakeSink{}
	off := filepath.Join(t.TempDir(), "nats.off")
	c, _ := newFake(t, Config{OffFile: off}, f)
	now := time.Unix(1_700_000_000, 0)
	c.now = func() time.Time { return now }
	c.Publish("alert.one", nil)
	waitFor(t, "first", func() bool { return len(f.items()) == 1 })
	if err := os.WriteFile(off, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	now = now.Add(2 * time.Second)
	c.Publish("alert.two", nil)
	time.Sleep(50 * time.Millisecond)
	if len(f.items()) != 1 || c.State() != "off" {
		t.Fatalf("with the file nothing may be sent: %d, %q", len(f.items()), c.State())
	}
	os.Remove(off)
	now = now.Add(2 * time.Second)
	c.Publish("alert.three", nil)
	waitFor(t, "back on", func() bool { return len(f.items()) == 2 })
	if !strings.HasSuffix(f.items()[1].subject, "alert.three") {
		t.Fatalf("%+v", f.items())
	}
}

func TestCloseSendsWhatIsQueued(t *testing.T) {
	f := &fakeSink{}
	c, _ := newFake(t, Config{}, f)
	for i := 0; i < 5; i++ {
		c.Publish("alert.test", nil)
	}
	c.Close()
	c.Close() // twice is fine
	if len(f.items()) != 5 {
		t.Fatalf("sent %d of 5 before closing", len(f.items()))
	}
}
