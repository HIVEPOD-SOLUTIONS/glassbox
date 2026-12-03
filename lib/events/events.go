// Package events publishes Glassbox's optional notifications to NATS JetStream.
//
// Events tell other systems that something happened: a record was appended to the log, a payout
// finished, a delegation was revoked, the gateway blocked a call. They are notifications, never inputs.
// No service reads an event to decide anything, so an event that is late, dropped or never sent cannot
// change what is paid. The transparency log and Postgres stay the record; this is a fast way to
// watch them.
//
// It is off unless NATS_ENABLED=1, and can be switched off again without a restart by creating the file
// named by NATS_OFF_FILE. Publish never blocks and never fails the caller: events go onto a bounded
// queue, a worker sends them, and when the queue is full or the server is down they are dropped
// (and counted).
package events

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"glassbox/lib"
)

// Config is the publisher's settings. The zero value is a disabled publisher.
type Config struct {
	Enabled  bool          // NATS_ENABLED
	URL      string        // NATS_URL: nats://[user:password@]host:4222, or tls://host:4222
	Creds    string        // NATS_CREDS_FILE: a .creds file (JWT and NKey seed), for Synadia Cloud or an operator-mode server
	CAFile   string        // NATS_CA_FILE: PEM of the CA that signed the server, when it is not in the system roots
	OffFile  string        // NATS_OFF_FILE: while this file exists nothing is published
	Stream   string        // NATS_STREAM: the JetStream stream that stores the events
	Replicas int           // NATS_STREAM_REPLICAS: copies of the stream when this publisher creates it
	Queue    int           // NATS_QUEUE_SIZE: events held while the worker sends
	Timeout  time.Duration // NATS_TIMEOUT_MS: the longest one connect or publish may take
	Service  string        // which service is publishing (set by the caller, goes in every event)
}

// ConfigFromEnv reads the settings. A switch that is not clearly on or off is an error, so a typo
// cannot leave the publisher in the wrong state. The URL is not required here: a service may resolve it
// from Secrets Manager, and New checks it.
func ConfigFromEnv(getenv func(string) string, service string) (Config, error) {
	c := Config{Service: service, Stream: "GLASSBOX", Replicas: 1, Queue: 1000, Timeout: 2 * time.Second}
	switch v := strings.ToLower(strings.TrimSpace(getenv("NATS_ENABLED"))); v {
	case "", "0", "false", "off", "no":
	case "1", "true", "on", "yes":
		c.Enabled = true
	default:
		return c, fmt.Errorf("NATS_ENABLED=%q: use 1 or 0", v)
	}
	c.URL = strings.TrimSpace(getenv("NATS_URL"))
	c.Creds = strings.TrimSpace(getenv("NATS_CREDS_FILE"))
	c.CAFile = strings.TrimSpace(getenv("NATS_CA_FILE"))
	c.OffFile = strings.TrimSpace(getenv("NATS_OFF_FILE"))
	if v := strings.TrimSpace(getenv("NATS_STREAM")); v != "" {
		if !streamName.MatchString(v) {
			return c, errors.New("NATS_STREAM must be letters, digits, dashes and underscores")
		}
		c.Stream = v
	}
	for _, p := range []struct {
		name     string
		dst      *int
		min, max int
	}{{"NATS_STREAM_REPLICAS", &c.Replicas, 1, 5}, {"NATS_QUEUE_SIZE", &c.Queue, 10, 100000}} {
		if v := strings.TrimSpace(getenv(p.name)); v != "" {
			n, err := strconv.Atoi(v)
			if err != nil || n < p.min || n > p.max {
				return c, fmt.Errorf("%s must be a whole number from %d to %d", p.name, p.min, p.max)
			}
			*p.dst = n
		}
	}
	if v := strings.TrimSpace(getenv("NATS_TIMEOUT_MS")); v != "" {
		ms, err := strconv.Atoi(v)
		if err != nil || ms < 100 || ms > 30000 {
			return c, errors.New("NATS_TIMEOUT_MS must be a whole number of milliseconds from 100 to 30000")
		}
		c.Timeout = time.Duration(ms) * time.Millisecond
	}
	return c, nil
}

var (
	streamName   = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
	subjectToken = regexp.MustCompile(`^[a-z0-9_-]{1,64}$`)
)

const (
	breakAfter = 3
	breakFor   = 5 * time.Second
	offEvery   = time.Second
)

// sink is what the worker sends through. The real one is NATS JetStream (nats.go); tests use a fake.
type sink interface {
	// publish sends one event and returns when the server has stored it. id is the dedup id.
	publish(subject, id string, data []byte, timeout time.Duration) error
	close()
}

// Client publishes events. Every method is safe on a nil *Client, which behaves as a disabled one.
type Client struct {
	cfg     Config
	connect func(Config) (sink, error) // replaced in tests
	now     func() time.Time
	queue   chan item
	done    chan struct{}
	wg      sync.WaitGroup
	once    sync.Once

	sent, dropped atomic.Int64

	mu        sync.Mutex
	fails     int
	openUntil time.Time
	offAt     time.Time
	off       bool
	up        bool
}

type item struct {
	subject, id string
	data        []byte
}

// New builds a publisher. A disabled config gives one that never touches the network. An enabled one
// needs a usable URL; it connects in the background, so a server that is down at start does not stop the
// service.
func New(cfg Config) (*Client, error) {
	c := &Client{cfg: cfg, now: time.Now, connect: connectJetStream}
	if !cfg.Enabled {
		return c, nil
	}
	u, err := url.Parse(cfg.URL)
	if err != nil || (u.Scheme != "nats" && u.Scheme != "tls") || u.Hostname() == "" {
		return nil, errors.New("NATS_URL must look like nats://host:4222 or tls://host:4222")
	}
	if cfg.CAFile != "" {
		if _, err := os.Stat(cfg.CAFile); err != nil {
			return nil, fmt.Errorf("NATS_CA_FILE: %w", err)
		}
	}
	if cfg.Creds != "" {
		if _, err := os.Stat(cfg.Creds); err != nil {
			return nil, fmt.Errorf("NATS_CREDS_FILE: %w", err)
		}
	}
	if c.cfg.Queue <= 0 {
		c.cfg.Queue = 1000
	}
	if c.cfg.Timeout <= 0 {
		c.cfg.Timeout = 2 * time.Second
	}
	if c.cfg.Stream == "" {
		c.cfg.Stream = "GLASSBOX"
	}
	c.queue = make(chan item, c.cfg.Queue)
	c.done = make(chan struct{})
	c.wg.Add(1)
	go c.run()
	return c, nil
}

// FromEnv is what a service calls at start. resolveURL fetches NATS_URL (from Secrets Manager in
// production, since the URL may carry a password); it is called only when events are enabled.
func FromEnv(getenv func(string) string, service string, resolveURL func() (string, error)) (*Client, error) {
	cfg, err := ConfigFromEnv(getenv, service)
	if err != nil {
		return nil, err
	}
	if cfg.Enabled && resolveURL != nil {
		if cfg.URL, err = resolveURL(); err != nil {
			return nil, err
		}
	}
	return New(cfg)
}

// Active reports whether an event would be queued now: enabled, and not switched off by file.
func (c *Client) Active() bool {
	if c == nil || !c.cfg.Enabled || c.queue == nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	if c.cfg.OffFile != "" && now.Sub(c.offAt) >= offEvery {
		_, err := os.Stat(c.cfg.OffFile)
		c.off, c.offAt = err == nil, now
	}
	return !c.off
}

// State is a one-word description for logs: "disabled", "off" (switched off by file), "connecting"
// (enabled, not connected yet or the server is unreachable) or "on".
func (c *Client) State() string {
	switch {
	case c == nil || !c.cfg.Enabled:
		return "disabled"
	case !c.Active():
		return "off"
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.up {
		return "on"
	}
	return "connecting"
}

// Stats returns how many events were sent and how many were dropped (queue full, server down, off).
func (c *Client) Stats() (sent, dropped int64) {
	if c == nil {
		return 0, 0
	}
	return c.sent.Load(), c.dropped.Load()
}

// Publish queues an event on subject (for example "payout.sent"; the stream's prefix is added) with data
// as its body. It never blocks and never fails the caller. Data must not hold secrets or personal data:
// ids, statuses and counts only. A subject that is not lower-case dotted tokens is dropped.
func (c *Client) Publish(subject string, data any) {
	if c == nil || !c.cfg.Enabled {
		return
	}
	if !c.Active() {
		c.dropped.Add(1)
		return
	}
	for _, tok := range strings.Split(subject, ".") {
		if !subjectToken.MatchString(tok) {
			log.Printf("events: dropped an event with the subject %q", subject)
			c.dropped.Add(1)
			return
		}
	}
	id := lib.NewULID()
	body, err := json.Marshal(Envelope{ID: id, Type: subject, Time: c.now().UTC(), Service: c.cfg.Service, Data: data})
	if err != nil {
		c.dropped.Add(1)
		return
	}
	select {
	case c.queue <- item{subject: Prefix + subject, id: id, data: body}:
	default:
		c.dropped.Add(1)
	}
}

// Close stops the worker after it has tried to send what is queued (for at most the timeout).
func (c *Client) Close() {
	if c == nil || c.queue == nil {
		return
	}
	c.once.Do(func() { close(c.done) })
	c.wg.Wait()
}

// Prefix starts every subject, so the stream's subject filter is "glassbox.>".
const Prefix = "glassbox."

// Envelope wraps every event.
type Envelope struct {
	ID      string    `json:"id"`      // unique per event; also the dedup id in the stream
	Type    string    `json:"type"`    // the subject without the prefix, for example "payout.sent"
	Time    time.Time `json:"time"`    // when it was queued
	Service string    `json:"service"` // api, gateway or log
	Data    any       `json:"data"`
}

func (c *Client) run() {
	defer c.wg.Done()
	var s sink
	defer func() {
		if s != nil {
			s.close()
		}
	}()
	for {
		var it item
		select {
		case it = <-c.queue:
		case <-c.done:
			// Shut down: send what is already queued if the server is there, then stop.
			for {
				select {
				case it = <-c.queue:
					c.send(&s, it, true)
				default:
					return
				}
			}
		}
		c.send(&s, it, false)
	}
}

func (c *Client) send(sp *sink, it item, closing bool) {
	c.mu.Lock()
	wait := c.openUntil.After(c.now())
	c.mu.Unlock()
	if wait && !closing {
		c.dropped.Add(1) // the breaker is open: the server is down, do not hold the queue
		return
	}
	if *sp == nil {
		s, err := c.connect(c.cfg)
		if err != nil {
			c.fail(err)
			c.dropped.Add(1)
			return
		}
		*sp = s
	}
	if err := (*sp).publish(it.subject, it.id, it.data, c.cfg.Timeout); err != nil {
		c.fail(err)
		c.dropped.Add(1)
		return
	}
	c.mu.Lock()
	c.fails, c.up = 0, true
	c.mu.Unlock()
	c.sent.Add(1)
}

func (c *Client) fail(err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.up = false
	if c.fails++; c.fails == 1 {
		log.Printf("events: NATS is not taking events: %v", err)
	}
	if c.fails >= breakAfter {
		c.openUntil = c.now().Add(breakFor)
		c.fails = 0
	}
}
