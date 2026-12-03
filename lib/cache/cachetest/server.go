// Package cachetest is a small in-process Valkey stand-in for tests: just the commands the cache
// package sends (PING, AUTH, SELECT, SET with EX/PX/NX, GET, DEL, EXISTS, INCR), with a clock the test moves.
package cachetest

import (
	"bufio"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

type entry struct {
	val     string
	expires time.Time // zero: never
}

// Server is the fake. Create it with New; it listens on a free local port until the test ends.
type Server struct {
	mu       sync.Mutex
	ln       net.Listener
	conns    map[net.Conn]bool
	data     map[string]entry
	now      time.Time
	cmds     []string
	password string
	down     bool
}

// New starts a server. A non-empty password makes it require AUTH.
func New(t testing.TB, password string) *Server {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{ln: ln, conns: map[net.Conn]bool{}, data: map[string]entry{}, now: time.Unix(1_700_000_000, 0), password: password}
	go s.accept()
	t.Cleanup(s.Close)
	return s
}

// ServeTLS starts a TLS listener for the same server with a fresh self-signed certificate for 127.0.0.1
// and returns its rediss:// URL and the certificate as PEM (what VALKEY_CA_FILE would hold).
func (s *Server) ServeTLS(t testing.TB) (url string, caPEM []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "cachetest"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}, BasicConstraintsValid: true, IsCA: true}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			s.mu.Lock()
			s.conns[c] = true
			s.mu.Unlock()
			go s.serve(c)
		}
	}()
	u := "rediss://" + ln.Addr().String()
	if s.password != "" {
		u = "rediss://:" + s.password + "@" + ln.Addr().String()
	}
	return u, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

// URL is the redis:// address of the server.
func (s *Server) URL() string {
	if s.password != "" {
		return "redis://:" + s.password + "@" + s.ln.Addr().String()
	}
	return "redis://" + s.ln.Addr().String()
}

// Close stops the server and drops its connections.
func (s *Server) Close() {
	s.ln.Close()
	s.mu.Lock()
	for c := range s.conns {
		c.Close()
	}
	s.mu.Unlock()
}

// SetDown makes the server drop every connection and refuse commands until SetDown(false).
func (s *Server) SetDown(down bool) {
	s.mu.Lock()
	s.down = down
	if down {
		for c := range s.conns {
			c.Close()
		}
	}
	s.mu.Unlock()
}

// Advance moves the server's clock, which expires keys.
func (s *Server) Advance(d time.Duration) {
	s.mu.Lock()
	s.now = s.now.Add(d)
	s.mu.Unlock()
}

// Has reports whether a key is set and unexpired.
func (s *Server) Has(key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.get(key)
	return ok
}

// Value is a key's value.
func (s *Server) Value(key string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, _ := s.get(key)
	return e.val
}

// TTL is how long a key has left, or 0 when it has no expiry or is missing.
func (s *Server) TTL(key string) time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.get(key)
	if !ok || e.expires.IsZero() {
		return 0
	}
	return e.expires.Sub(s.now)
}

// Put sets a key directly, as another service would have.
func (s *Server) Put(key, val string) {
	s.mu.Lock()
	s.data[key] = entry{val: val}
	s.mu.Unlock()
}

// Delete removes a key directly.
func (s *Server) Delete(key string) {
	s.mu.Lock()
	delete(s.data, key)
	s.mu.Unlock()
}

// Commands lists every command received, upper-cased verb first, like "SET k 0 PX 60000 NX".
func (s *Server) Commands() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.cmds...)
}

func (s *Server) get(key string) (entry, bool) {
	e, ok := s.data[key]
	if ok && !e.expires.IsZero() && !s.now.Before(e.expires) {
		delete(s.data, key)
		return entry{}, false
	}
	return e, ok
}

func (s *Server) accept() {
	for {
		c, err := s.ln.Accept()
		if err != nil {
			return
		}
		s.mu.Lock()
		if s.down {
			s.mu.Unlock()
			c.Close()
			continue
		}
		s.conns[c] = true
		s.mu.Unlock()
		go s.serve(c)
	}
}

func (s *Server) serve(c net.Conn) {
	defer func() {
		c.Close()
		s.mu.Lock()
		delete(s.conns, c)
		s.mu.Unlock()
	}()
	br := bufio.NewReader(c)
	authed := s.password == ""
	for {
		args, err := readCommand(br)
		if err != nil {
			return
		}
		s.mu.Lock()
		if s.down {
			s.mu.Unlock()
			return
		}
		s.cmds = append(s.cmds, strings.Join(args, " "))
		reply := s.run(args, &authed)
		s.mu.Unlock()
		if _, err := io.WriteString(c, reply); err != nil {
			return
		}
	}
}

func (s *Server) run(a []string, authed *bool) string {
	verb := strings.ToUpper(a[0])
	if !*authed && verb != "AUTH" {
		return "-NOAUTH Authentication required.\r\n"
	}
	switch verb {
	case "PING":
		return "+PONG\r\n"
	case "AUTH":
		if len(a) >= 2 && a[len(a)-1] == s.password && s.password != "" {
			*authed = true
			return "+OK\r\n"
		}
		return "-WRONGPASS invalid username-password pair\r\n"
	case "SELECT":
		return "+OK\r\n"
	case "EXISTS":
		if _, ok := s.get(a[1]); ok {
			return ":1\r\n"
		}
		return ":0\r\n"
	case "DEL":
		n := 0
		for _, k := range a[1:] {
			if _, ok := s.get(k); ok {
				delete(s.data, k)
				n++
			}
		}
		return ":" + strconv.Itoa(n) + "\r\n"
	case "GET":
		if e, ok := s.get(a[1]); ok {
			return fmt.Sprintf("$%d\r\n%s\r\n", len(e.val), e.val)
		}
		return "$-1\r\n"
	case "INCR":
		e, _ := s.get(a[1])
		n, err := strconv.ParseInt(e.val, 10, 64)
		if e.val != "" && err != nil {
			return "-ERR value is not an integer or out of range\r\n"
		}
		e.val = strconv.FormatInt(n+1, 10)
		s.data[a[1]] = e // INCR keeps the expiry
		return ":" + e.val + "\r\n"
	case "SET":
		key, val := a[1], a[2]
		var ttl time.Duration
		nx := false
		for i := 3; i < len(a); i++ {
			switch strings.ToUpper(a[i]) {
			case "EX", "PX":
				if i+1 >= len(a) {
					return "-ERR syntax error\r\n"
				}
				n, err := strconv.ParseInt(a[i+1], 10, 64)
				if err != nil || n <= 0 {
					return "-ERR invalid expire time in 'set' command\r\n"
				}
				ttl = time.Duration(n) * time.Second
				if strings.ToUpper(a[i]) == "PX" {
					ttl = time.Duration(n) * time.Millisecond
				}
				i++
			case "NX":
				nx = true
			default:
				return "-ERR syntax error\r\n"
			}
		}
		if _, ok := s.get(key); ok && nx {
			return "$-1\r\n"
		}
		e := entry{val: val}
		if ttl > 0 {
			e.expires = s.now.Add(ttl)
		}
		s.data[key] = e
		return "+OK\r\n"
	}
	return "-ERR unknown command '" + a[0] + "'\r\n"
}

func readCommand(br *bufio.Reader) ([]string, error) {
	line, err := br.ReadString('\n')
	if err != nil {
		return nil, err
	}
	if !strings.HasPrefix(line, "*") {
		return nil, fmt.Errorf("want an array, got %q", line)
	}
	n, err := strconv.Atoi(strings.TrimSpace(line[1:]))
	if err != nil || n < 1 {
		return nil, fmt.Errorf("bad array length")
	}
	args := make([]string, n)
	for i := range args {
		l, err := br.ReadString('\n')
		if err != nil || !strings.HasPrefix(l, "$") {
			return nil, fmt.Errorf("want a bulk string")
		}
		size, err := strconv.Atoi(strings.TrimSpace(l[1:]))
		if err != nil || size < 0 {
			return nil, fmt.Errorf("bad bulk length")
		}
		data := make([]byte, size+2)
		if _, err := io.ReadFull(br, data); err != nil {
			return nil, err
		}
		args[i] = string(data[:size])
	}
	return args, nil
}
