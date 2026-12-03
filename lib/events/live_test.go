package events

import (
	"encoding/json"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
)

// TestAgainstARealServer runs the publisher against a real NATS server with JetStream when NATS_TEST_URL
// is set, for example: docker run --rm -p 4222:4222 nats:2 -js and NATS_TEST_URL=nats://localhost:4222.
func TestAgainstARealServer(t *testing.T) {
	url := os.Getenv("NATS_TEST_URL")
	if url == "" {
		t.Skip("NATS_TEST_URL not set")
	}
	stream := "GBTEST" + time.Now().Format("150405")
	nc, err := nats.Connect(url)
	if err != nil {
		t.Fatal(err)
	}
	defer nc.Close()
	js, _ := nc.JetStream()
	// The stream does not exist yet: the publisher must create it.
	c, err := New(Config{Enabled: true, URL: url, Stream: stream, Service: "api", Replicas: 1, Queue: 100, Timeout: 3 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { c.Close(); js.DeleteStream(stream) }()
	c.Publish("payout.sent", Payout{PayoutID: "pay_1", Status: "sent", AmountCents: 237})
	c.Publish("alert.gateway_block", GatewayBlock{Tool: "treasury.pay", FailedCheck: "token_revoked"})
	c.Publish("log.gateway.block", LogAppended{Index: 7, Type: "gateway.block"})
	waitFor(t, "three events stored", func() bool { s, _ := c.Stats(); return s == 3 })
	if c.State() != "on" {
		t.Fatalf("state %q", c.State())
	}
	info, err := js.StreamInfo(stream)
	if err != nil || info.State.Msgs != 3 || info.Config.Storage != nats.FileStorage || info.Config.MaxAge != 7*24*time.Hour {
		t.Fatalf("stream %+v %v", info, err)
	}
	// Read them back: subjects, envelopes, and the dedup id.
	sub, err := js.SubscribeSync("glassbox.payout.*", nats.BindStream(stream), nats.DeliverAll())
	if err != nil {
		t.Fatal(err)
	}
	m, err := sub.NextMsg(3 * time.Second)
	if err != nil {
		t.Fatal(err)
	}
	var env struct {
		ID, Type, Service string
		Data              Payout
	}
	if err := json.Unmarshal(m.Data, &env); err != nil || m.Subject != "glassbox.payout.sent" || env.Service != "api" || env.Data.AmountCents != 237 || env.ID == "" {
		t.Fatalf("%s %+v %v", m.Subject, env, err)
	}
	if m.Header.Get(nats.MsgIdHdr) != env.ID {
		t.Fatalf("the dedup id %q is not the event id %q", m.Header.Get(nats.MsgIdHdr), env.ID)
	}
	// The same event id sent again is stored once.
	s2, err := connectJetStream(Config{URL: url, Stream: stream, Service: "api", Replicas: 1, Timeout: 3 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer s2.close()
	for i := 0; i < 2; i++ {
		if err := s2.publish("glassbox.alert.dup", "same-id", []byte(`{}`), 3*time.Second); err != nil {
			t.Fatal(err)
		}
	}
	if info, _ := js.StreamInfo(stream); info.State.Msgs != 4 {
		t.Fatalf("a duplicate was stored twice: %d messages", info.State.Msgs)
	}
	// An event outside the stream's subjects is refused by the server, and does not break the publisher.
	if err := s2.publish("other.subject", "x", []byte(`{}`), time.Second); err == nil {
		t.Fatal("a subject outside the stream should not be stored")
	}
}

// TestServerRestartOnARealServer stops and starts the named Docker container (NATS_TEST_CONTAINER) under a
// running publisher: while it is down Publish must not block, and once it is back (and the breaker pause
// has passed) events flow again with no restart of the publisher.
func TestServerRestartOnARealServer(t *testing.T) {
	url, box := os.Getenv("NATS_TEST_URL"), os.Getenv("NATS_TEST_CONTAINER")
	if url == "" || box == "" {
		t.Skip("NATS_TEST_URL and NATS_TEST_CONTAINER not set")
	}
	stream := "GBRESTART" + time.Now().Format("150405")
	c, err := New(Config{Enabled: true, URL: url, Stream: stream, Service: "api", Replicas: 1, Queue: 100, Timeout: 500 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		c.Close()
		if nc, err := nats.Connect(url); err == nil {
			js, _ := nc.JetStream()
			js.DeleteStream(stream)
			nc.Close()
		}
	}()
	c.Publish("alert.before", nil)
	waitFor(t, "the first event", func() bool { s, _ := c.Stats(); return s == 1 })

	if out, err := exec.Command("docker", "stop", box).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	start := time.Now()
	for i := 0; i < 50; i++ {
		c.Publish("alert.during", nil)
	}
	if time.Since(start) > time.Second {
		t.Fatal("Publish blocked while the server was down")
	}
	time.Sleep(3 * time.Second)
	if out, err := exec.Command("docker", "start", box).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	time.Sleep(breakFor + 3*time.Second)
	// The container was started without a data volume, so the stream is gone: the publisher must make it again.
	before, _ := c.Stats()
	for i := 0; i < 20 && func() bool { s, _ := c.Stats(); return s == before }(); i++ {
		c.Publish("alert.after", nil)
		time.Sleep(time.Second)
	}
	if s, _ := c.Stats(); s == before {
		t.Fatal("no event was stored after the server came back")
	}
	if c.State() != "on" {
		t.Fatalf("state %q", c.State())
	}
}

// An operator's own stream over glassbox.> (under any name) is used, not fought with.
func TestAnExistingStreamUnderAnotherNameIsUsed(t *testing.T) {
	url := os.Getenv("NATS_TEST_URL")
	if url == "" {
		t.Skip("NATS_TEST_URL not set")
	}
	nc, err := nats.Connect(url)
	if err != nil {
		t.Fatal(err)
	}
	defer nc.Close()
	js, _ := nc.JetStream()
	theirs := "THEIRS" + time.Now().Format("150405")
	if _, err := js.AddStream(&nats.StreamConfig{Name: theirs, Subjects: []string{"glassbox.>"}}); err != nil {
		t.Fatal(err)
	}
	defer js.DeleteStream(theirs)
	c, err := New(Config{Enabled: true, URL: url, Stream: "OURS" + time.Now().Format("150405"), Service: "api", Replicas: 1, Queue: 10, Timeout: 3 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.Publish("alert.test", nil)
	waitFor(t, "an event in their stream", func() bool { s, _ := c.Stats(); return s == 1 })
	if info, _ := js.StreamInfo(theirs); info.State.Msgs != 1 {
		t.Fatalf("their stream holds %d messages", info.State.Msgs)
	}
}

// TestSecuredClusterOnARealServer runs against a TLS, password-protected NATS (the cluster from
// infra/k8s/nats.yaml, started by scripts/nats-cluster-check.sh) when NATS_TEST_SECURE_URL, NATS_TEST_CA and
// NATS_TEST_STREAM are set. It can be run again with a server stopped: it adds to the stream it finds.
func TestSecuredClusterOnARealServer(t *testing.T) {
	url, ca, stream := os.Getenv("NATS_TEST_SECURE_URL"), os.Getenv("NATS_TEST_CA"), os.Getenv("NATS_TEST_STREAM")
	if url == "" || ca == "" || stream == "" {
		t.Skip("NATS_TEST_SECURE_URL, NATS_TEST_CA and NATS_TEST_STREAM not set")
	}
	replicas := 1
	if v := os.Getenv("NATS_TEST_REPLICAS"); v != "" {
		replicas, _ = strconv.Atoi(v)
	}
	cfg := Config{Enabled: true, URL: url, CAFile: ca, Stream: stream, Service: "api", Replicas: replicas, Queue: 100, Timeout: 5 * time.Second}

	// Everything that should be refused is refused, before anything is published.
	for name, bad := range map[string]Config{
		"no CA (the certificate is not in the system roots)": {URL: url, Stream: stream, Service: "x", Timeout: 2 * time.Second},
		"wrong password": {URL: strings.Replace(url, "glassbox:", "glassbox:wrong", 1), CAFile: ca, Stream: stream, Service: "x", Timeout: 2 * time.Second},
		"no credentials": {URL: "tls://" + url[strings.Index(url, "@")+1:], CAFile: ca, Stream: stream, Service: "x", Timeout: 2 * time.Second},
		"plain text":     {URL: "nats://" + url[strings.Index(url, "@")+1:], CAFile: ca, Stream: stream, Service: "x", Timeout: 2 * time.Second},
	} {
		if s, err := connectJetStream(bad); err == nil {
			s.close()
			t.Errorf("%s: the server accepted the connection", name)
		}
	}

	c, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	for i := 0; i < 3; i++ {
		c.Publish("alert.cluster_check", map[string]int{"n": i})
	}
	waitFor(t, "three events stored", func() bool { s, _ := c.Stats(); return s == 3 })

	nc, err := nats.Connect(url, nats.RootCAs(ca))
	if err != nil {
		t.Fatal(err)
	}
	defer nc.Close()
	js, _ := nc.JetStream()
	info, err := js.StreamInfo(stream)
	if err != nil {
		t.Fatal(err)
	}
	if info.State.Msgs < 3 || info.State.Msgs%3 != 0 {
		t.Fatalf("the stream holds %d messages, expected a multiple of 3", info.State.Msgs)
	}
	if info.Config.Replicas != replicas {
		t.Fatalf("the stream has %d copies, want %d", info.Config.Replicas, replicas)
	}
	t.Logf("stream %s: %d messages, %d copies, leader %s", stream, info.State.Msgs, info.Config.Replicas, info.Cluster.Leader)
}
