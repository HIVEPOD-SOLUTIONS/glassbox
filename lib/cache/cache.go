// Package cache is the optional Valkey (Redis protocol) client the API and the gateway share.
//
// It is a speed-up and never a source of truth. Postgres and the chain decide every payout; the cache
// can only make a service refuse sooner (a revoked delegation) or refuse more (a rate limit shared
// across replicas). So every method is safe to ignore on error, a missing or broken cache behaves
// exactly like no cache, and nothing here can allow what the database would deny.
//
// It is off unless VALKEY_ENABLED=1, and it can be turned off again without a restart by creating the
// file named by VALKEY_OFF_FILE. A small circuit breaker stops a dead server from slowing requests.
package cache

import (
	"bufio"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ErrUnavailable is returned when the cache is off, switched off by file, or its breaker is open.
// Callers treat it like any other error: carry on as if there were no cache.
var ErrUnavailable = errors.New("cache: unavailable")

// Config is the cache's settings. The zero value is a disabled cache.
type Config struct {
	Enabled bool          // VALKEY_ENABLED
	URL     string        // VALKEY_URL: redis://[user:password@]host:port[/db], or rediss:// for TLS
	Timeout time.Duration // VALKEY_TIMEOUT_MS: the longest any one call may take
	OffFile string        // VALKEY_OFF_FILE: while this file exists the cache is bypassed
	Prefix  string        // VALKEY_KEY_PREFIX: namespace for every key, "glassbox:" by default
	CAFile  string        // VALKEY_CA_FILE: PEM of the CA that signed the server, for a provider with its own CA (Aiven). Empty uses the system roots
}

// ConfigFromEnv reads the switch and the tuning variables. It does not read the URL's value into a
// log or error, and it does not require the URL: services may resolve VALKEY_URL from Secrets Manager
// and set Config.URL themselves, and New checks it. A switch that is not clearly on or off is an
// error, so a typo cannot silently leave the cache in the wrong state.
func ConfigFromEnv(getenv func(string) string) (Config, error) {
	var c Config
	switch v := strings.ToLower(strings.TrimSpace(getenv("VALKEY_ENABLED"))); v {
	case "", "0", "false", "off", "no":
	case "1", "true", "on", "yes":
		c.Enabled = true
	default:
		return c, fmt.Errorf("VALKEY_ENABLED=%q: use 1 or 0", v)
	}
	c.URL = strings.TrimSpace(getenv("VALKEY_URL"))
	c.Timeout = 200 * time.Millisecond
	if v := strings.TrimSpace(getenv("VALKEY_TIMEOUT_MS")); v != "" {
		ms, err := strconv.Atoi(v)
		if err != nil || ms < 10 || ms > 5000 {
			return c, errors.New("VALKEY_TIMEOUT_MS must be a whole number of milliseconds from 10 to 5000")
		}
		c.Timeout = time.Duration(ms) * time.Millisecond
	}
	c.OffFile = strings.TrimSpace(getenv("VALKEY_OFF_FILE"))
	c.CAFile = strings.TrimSpace(getenv("VALKEY_CA_FILE"))
	c.Prefix = getenv("VALKEY_KEY_PREFIX")
	if c.Prefix == "" {
		c.Prefix = "glassbox:"
	}
	return c, nil
}

const (
	poolSize      = 4
	breakAfter    = 3               // consecutive failures that open the breaker
	breakFor      = 5 * time.Second // how long it stays open
	offFileEvery  = time.Second     // how often the off file is looked for
	maxBulk       = 1 << 20         // the largest reply value read
	maxArrayItems = 1024
)

// Client talks to one Valkey server. Every method is safe on a nil *Client, which behaves as a
// disabled cache.
type Client struct {
	cfg      Config
	addr     string
	useTLS   bool
	host     string
	user     string
	password string
	db       int
	roots    *x509.CertPool // nil: the system roots
	now      func() time.Time
	pool     chan *conn

	mu        sync.Mutex
	fails     int
	openUntil time.Time
	offAt     time.Time
	off       bool
}

type conn struct {
	nc net.Conn
	br *bufio.Reader
}

// New builds a client. A disabled config gives a client that never touches the network. An enabled one
// needs a usable URL; it does not connect yet, so a server that is down at start does not stop the
// service (the breaker handles it).
func New(cfg Config) (*Client, error) {
	c := &Client{cfg: cfg, now: time.Now}
	if !cfg.Enabled {
		return c, nil
	}
	if cfg.Timeout <= 0 {
		c.cfg.Timeout = 200 * time.Millisecond
	}
	if c.cfg.Prefix == "" {
		c.cfg.Prefix = "glassbox:"
	}
	if cfg.URL == "" {
		return nil, errors.New("VALKEY_ENABLED=1 requires VALKEY_URL (or VALKEY_URL_SECRET_ID)")
	}
	u, err := url.Parse(cfg.URL)
	if err != nil || (u.Scheme != "redis" && u.Scheme != "rediss") || u.Hostname() == "" {
		return nil, errors.New("VALKEY_URL must look like redis://host:6379 or rediss://host:6379 (rediss is TLS)")
	}
	c.useTLS = u.Scheme == "rediss"
	if cfg.CAFile != "" {
		if !c.useTLS {
			return nil, errors.New("VALKEY_CA_FILE is only for a rediss:// (TLS) URL")
		}
		pem, err := os.ReadFile(cfg.CAFile)
		if err != nil {
			return nil, fmt.Errorf("VALKEY_CA_FILE: %w", err)
		}
		c.roots = x509.NewCertPool()
		if !c.roots.AppendCertsFromPEM(pem) {
			return nil, errors.New("VALKEY_CA_FILE holds no PEM certificate")
		}
	}
	c.host = u.Hostname()
	port := u.Port()
	if port == "" {
		port = "6379"
	}
	c.addr = net.JoinHostPort(c.host, port)
	if u.User != nil {
		c.user = u.User.Username()
		c.password, _ = u.User.Password()
	}
	if p := strings.Trim(u.Path, "/"); p != "" {
		if c.db, err = strconv.Atoi(p); err != nil || c.db < 0 {
			return nil, errors.New("VALKEY_URL: the database in the path must be a number")
		}
	}
	c.pool = make(chan *conn, poolSize)
	return c, nil
}

// Active reports whether a call would be attempted now: enabled, not switched off by file, and the
// breaker closed.
func (c *Client) Active() bool {
	if c == nil || !c.cfg.Enabled {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	if c.cfg.OffFile != "" && now.Sub(c.offAt) >= offFileEvery {
		_, err := os.Stat(c.cfg.OffFile)
		c.off, c.offAt = err == nil, now
	}
	return !c.off && !now.Before(c.openUntil)
}

// State is a one-word description for logs: "disabled", "off" (switched off by file), "open" (the
// breaker is open after failures) or "on".
func (c *Client) State() string {
	switch {
	case c == nil || !c.cfg.Enabled:
		return "disabled"
	case c.Active():
		return "on"
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.off {
		return "off"
	}
	return "open"
}

// Key adds the namespace to a key.
func (c *Client) Key(parts ...string) string {
	p := "glassbox:"
	if c != nil && c.cfg.Prefix != "" {
		p = c.cfg.Prefix
	}
	return p + strings.Join(parts, ":")
}

// Exists reports whether key is set.
func (c *Client) Exists(ctx context.Context, key string) (bool, error) {
	rs, err := c.do(ctx, []string{"EXISTS", key})
	if err != nil {
		return false, err
	}
	n, _ := rs[0].(int64)
	return n > 0, nil
}

// Get returns the value of key, and whether it is set.
func (c *Client) Get(ctx context.Context, key string) (string, bool, error) {
	rs, err := c.do(ctx, []string{"GET", key})
	if err != nil {
		return "", false, err
	}
	v, ok := rs[0].(string)
	return v, ok, nil
}

// Del removes key.
func (c *Client) Del(ctx context.Context, key string) error {
	_, err := c.do(ctx, []string{"DEL", key})
	return err
}

// SetEx sets key to value for ttl (at least one second).
func (c *Client) SetEx(ctx context.Context, key, value string, ttl time.Duration) error {
	secs := int64(ttl / time.Second)
	if secs < 1 {
		secs = 1
	}
	_, err := c.do(ctx, []string{"SET", key, value, "EX", strconv.FormatInt(secs, 10)})
	return err
}

// Hit counts one event for key in a fixed window that starts at the first event, and returns how many
// events the window holds. The key is hashed, so raw addresses are not stored. The window is created
// and counted in one pipelined write, so a crash cannot leave a counter without an expiry (which
// would lock the caller out for good).
func (c *Client) Hit(ctx context.Context, scope, key string, window time.Duration) (int64, error) {
	sum := sha256.Sum256([]byte(key))
	k := c.Key("rl", scope, hex.EncodeToString(sum[:12]))
	ms := window.Milliseconds()
	if ms < 1 {
		ms = 1
	}
	rs, err := c.do(ctx, []string{"SET", k, "0", "PX", strconv.FormatInt(ms, 10), "NX"}, []string{"INCR", k})
	if err != nil {
		return 0, err
	}
	n, ok := rs[1].(int64)
	if !ok {
		return 0, errors.New("cache: INCR did not return a number")
	}
	return n, nil
}

// Ping checks that the server answers.
func (c *Client) Ping(ctx context.Context) error {
	_, err := c.do(ctx, []string{"PING"})
	return err
}

// Close closes the idle connections.
func (c *Client) Close() {
	if c == nil || c.pool == nil {
		return
	}
	for {
		select {
		case cn := <-c.pool:
			cn.nc.Close()
		default:
			return
		}
	}
}

// do sends the commands in one write and reads one reply for each. A server error reply is returned
// as an error. Transport failures and server errors both count towards the breaker.
func (c *Client) do(ctx context.Context, cmds ...[]string) ([]any, error) {
	if !c.Active() {
		return nil, ErrUnavailable
	}
	cn, err := c.get(ctx)
	if err != nil {
		c.record(err)
		return nil, err
	}
	deadline := time.Now().Add(c.cfg.Timeout)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	cn.nc.SetDeadline(deadline)
	var buf []byte
	for _, cmd := range cmds {
		buf = appendCommand(buf, cmd)
	}
	out := make([]any, 0, len(cmds))
	var serverErr error
	_, err = cn.nc.Write(buf)
	for range cmds {
		if err != nil {
			break
		}
		var v any
		if v, err = readReply(cn.br, 0); err != nil {
			break
		}
		if se, ok := v.(serverError); ok && serverErr == nil {
			serverErr = se
		}
		out = append(out, v)
	}
	if err != nil {
		cn.nc.Close()
		c.record(err)
		return nil, err
	}
	c.put(cn)
	c.record(serverErr)
	if serverErr != nil {
		return nil, serverErr
	}
	return out, nil
}

func (c *Client) record(err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err == nil {
		c.fails = 0
		return
	}
	if c.fails++; c.fails >= breakAfter {
		c.openUntil = c.now().Add(breakFor)
		c.fails = 0
	}
}

func (c *Client) get(ctx context.Context) (*conn, error) {
	select {
	case cn := <-c.pool:
		return cn, nil
	default:
	}
	d := net.Dialer{Timeout: c.cfg.Timeout}
	var nc net.Conn
	var err error
	if c.useTLS {
		nc, err = (&tls.Dialer{NetDialer: &d, Config: &tls.Config{ServerName: c.host, RootCAs: c.roots, MinVersion: tls.VersionTLS12}}).DialContext(ctx, "tcp", c.addr)
	} else {
		nc, err = d.DialContext(ctx, "tcp", c.addr)
	}
	if err != nil {
		return nil, err
	}
	cn := &conn{nc: nc, br: bufio.NewReader(nc)}
	var setup [][]string
	if c.password != "" {
		if c.user != "" {
			setup = append(setup, []string{"AUTH", c.user, c.password})
		} else {
			setup = append(setup, []string{"AUTH", c.password})
		}
	}
	if c.db != 0 {
		setup = append(setup, []string{"SELECT", strconv.Itoa(c.db)})
	}
	if len(setup) == 0 {
		return cn, nil
	}
	nc.SetDeadline(time.Now().Add(c.cfg.Timeout))
	var buf []byte
	for _, cmd := range setup {
		buf = appendCommand(buf, cmd)
	}
	if _, err := nc.Write(buf); err != nil {
		nc.Close()
		return nil, err
	}
	for range setup {
		v, err := readReply(cn.br, 0)
		if err == nil {
			if se, ok := v.(serverError); ok {
				err = errors.New("cache: sign-in refused: " + string(se))
			}
		}
		if err != nil {
			nc.Close()
			return nil, err
		}
	}
	return cn, nil
}

func (c *Client) put(cn *conn) {
	select {
	case c.pool <- cn:
	default:
		cn.nc.Close()
	}
}

// ---- RESP ----

type serverError string

func (e serverError) Error() string { return "cache: server: " + string(e) }

func appendCommand(b []byte, args []string) []byte {
	b = append(b, '*')
	b = strconv.AppendInt(b, int64(len(args)), 10)
	b = append(b, "\r\n"...)
	for _, a := range args {
		b = append(b, '$')
		b = strconv.AppendInt(b, int64(len(a)), 10)
		b = append(b, "\r\n"...)
		b = append(b, a...)
		b = append(b, "\r\n"...)
	}
	return b
}

// readReply reads one RESP value: a string, an int64, nil, a serverError or a []any.
func readReply(r *bufio.Reader, depth int) (any, error) {
	line, err := r.ReadString('\n')
	if err != nil {
		return nil, err
	}
	if len(line) < 3 || !strings.HasSuffix(line, "\r\n") {
		return nil, errors.New("cache: malformed reply")
	}
	body := line[1 : len(line)-2]
	switch line[0] {
	case '+':
		return body, nil
	case '-':
		return serverError(body), nil
	case ':':
		n, err := strconv.ParseInt(body, 10, 64)
		if err != nil {
			return nil, errors.New("cache: malformed number")
		}
		return n, nil
	case '$':
		n, err := strconv.Atoi(body)
		if err != nil || n < -1 || n > maxBulk {
			return nil, errors.New("cache: malformed bulk length")
		}
		if n == -1 {
			return nil, nil
		}
		data := make([]byte, n+2)
		if _, err := io.ReadFull(r, data); err != nil {
			return nil, err
		}
		return string(data[:n]), nil
	case '*':
		n, err := strconv.Atoi(body)
		if err != nil || n < -1 || n > maxArrayItems || depth > 4 {
			return nil, errors.New("cache: malformed array")
		}
		if n == -1 {
			return nil, nil
		}
		items := make([]any, n)
		for i := range items {
			if items[i], err = readReply(r, depth+1); err != nil {
				return nil, err
			}
		}
		return items, nil
	}
	return nil, errors.New("cache: unknown reply type")
}

// FromEnv is what a service calls at start. resolveURL fetches VALKEY_URL (from Secrets Manager in
// production, since the URL carries the password); it is called only when the cache is enabled, so a
// disabled cache needs no URL and no secret. A bad setting stops the service at start rather than
// leaving the cache half on.
func FromEnv(getenv func(string) string, resolveURL func() (string, error)) (*Client, error) {
	cfg, err := ConfigFromEnv(getenv)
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

// RevokedTTL is how long a revoked token's hash is kept. A revocation is permanent and the tokens
// are short-lived, so a month is far past any token's life; the entry is a hash, never the token.
const RevokedTTL = 30 * 24 * time.Hour

// RevokedKey is the key under which the API and the gateways publish "this token hash is revoked".
// Both must use it, so it lives here.
func RevokedKey(c *Client, tokenHash string) string { return c.Key("revoked", tokenHash) }

// DelegationKey is the key under which a gateway remembers, for a few seconds, that the API said a
// token's delegation is active. The value is the delegation id and nothing else.
func DelegationKey(c *Client, tokenHash string) string { return c.Key("delegation", tokenHash) }
