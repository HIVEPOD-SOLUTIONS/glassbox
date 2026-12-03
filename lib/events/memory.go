package events

import (
	"encoding/json"
	"strings"
	"sync"
	"time"
)

// Memory records what a publisher sends, for tests of the services that publish. It is not used in
// production.
type Memory struct {
	mu  sync.Mutex
	got []Published
}

// Published is one event as the server would have stored it.
type Published struct {
	Subject string // with the glassbox. prefix
	ID      string
	Body    Envelope
	Data    json.RawMessage
}

// NewMemory returns an enabled publisher whose events land in the returned Memory instead of NATS.
func NewMemory(service string) (*Client, *Memory) {
	m := &Memory{}
	c, _ := New(Config{Enabled: true, URL: "nats://memory:4222", Service: service, Queue: 100, Timeout: time.Second})
	c.connect = func(Config) (sink, error) { return m, nil }
	return c, m
}

func (m *Memory) publish(subject, id string, data []byte, _ time.Duration) error {
	var env struct {
		Envelope
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(data, &env); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.got = append(m.got, Published{Subject: subject, ID: id, Body: env.Envelope, Data: env.Data})
	return nil
}

func (m *Memory) close() {}

// Events returns what has arrived so far.
func (m *Memory) Events() []Published {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]Published(nil), m.got...)
}

// Wait returns the events once there are at least n, or whatever has arrived after about a second.
func (m *Memory) Wait(n int) []Published {
	for i := 0; i < 200; i++ {
		if got := m.Events(); len(got) >= n {
			return got
		}
		time.Sleep(5 * time.Millisecond)
	}
	return m.Events()
}

// Settle waits a moment and returns everything that arrived, for asserting that nothing else did.
func (m *Memory) Settle() []Published {
	time.Sleep(60 * time.Millisecond)
	return m.Events()
}

// Subjects lists the subjects of events, for short assertions.
func Subjects(ps []Published) string {
	var s []string
	for _, p := range ps {
		s = append(s, p.Subject)
	}
	return strings.Join(s, ",")
}
