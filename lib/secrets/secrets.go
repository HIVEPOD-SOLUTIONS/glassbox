// Package secrets reads Glassbox's shared secrets (INTERNAL_TOKEN, STAFF_TOKEN, DATABASE_URL, any
// provider credential) either from plain environment variables (development, the default) or
// from AWS Secrets Manager (GLASSBOX_SECRETS_PROVIDER=aws-secretsmanager).
//
// The rules mirror package kms. With the provider set there is one source of truth: a secret named
// NAME comes from the Secrets Manager secret whose id is in NAME_SECRET_ID, a plaintext NAME in the
// environment is refused (not ignored), and a missing NAME_SECRET_ID is a startup error that names
// the variable. Without the provider, NAME_SECRET_ID is refused the other way round, so a
// half-configured deployment cannot silently fall back to a different source.
//
// A secret is held in a Source: a cached value that a background loop refreshes (rotation), and
// that can be refreshed once, rate limited, when an authentication fails. Secret values are never
// logged and never put in an error message by this package.
package secrets

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"log"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Environment names.
const (
	// EnvProvider selects where shared secrets come from. Unset or "local" is the environment.
	EnvProvider        = "GLASSBOX_SECRETS_PROVIDER"
	ProviderLocal      = "local"
	ProviderAWSSecrets = "aws-secretsmanager"

	// EnvTTL is how often a Source is re-read in the background (seconds, default 300).
	EnvTTL = "GLASSBOX_SECRETS_TTL_SECONDS"
	// EnvMinFailRefresh is the minimum gap between refreshes triggered by authentication failures
	// (seconds, default 10). It bounds how often an attacker can make us call Secrets Manager.
	EnvMinFailRefresh = "GLASSBOX_SECRETS_FAIL_REFRESH_SECONDS"
)

// IDSuffix is appended to a secret's name to get the variable holding its Secrets Manager id.
const IDSuffix = "_SECRET_ID"

// Selected reports whether secrets come from AWS Secrets Manager. An unknown provider is an error,
// so a typo can never silently select the environment.
func Selected(getenv func(string) string) (bool, error) {
	switch p := strings.TrimSpace(getenv(EnvProvider)); p {
	case "", ProviderLocal:
		return false, nil
	case ProviderAWSSecrets:
		return true, nil
	default:
		return false, fmt.Errorf("%s must be %q or %q, got %q", EnvProvider, ProviderAWSSecrets, ProviderLocal, p)
	}
}

// Store reads the current string value of a secret. The AWS implementation asks for the
// AWSCURRENT version; tests use secretstest.Store.
type Store interface {
	GetSecretString(ctx context.Context, secretID string) (string, error)
}

// Source is one secret's cached value.
type Source struct {
	name  string
	id    string // empty for a static (environment) value
	store Store
	conv  func(raw string) (string, error)

	minFail time.Duration
	now     func() time.Time

	mu         sync.RWMutex
	val        string
	lastFailAt time.Time // last refresh attempted because of an authentication failure

	fetch sync.Mutex // one refresh at a time
}

// Static returns a Source with a fixed value: the development default.
func Static(v string) *Source { return &Source{val: v} }

// Value is the current value. It never blocks on the network.
func (s *Source) Value() string {
	if s == nil {
		return ""
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.val
}

// Name is the variable name the secret was requested under ("" for Static).
func (s *Source) Name() string {
	if s == nil {
		return ""
	}
	return s.name
}

// Refreshable reports whether the value can change (it comes from Secrets Manager).
func (s *Source) Refreshable() bool { return s != nil && s.store != nil }

// Match compares got with the current value in constant time. If it does not match and the Source
// is refreshable, it refreshes once (rate limited, see RefreshOnFailure) and compares again, so a
// rotated secret is accepted without a restart. An empty current value never matches.
func (s *Source) Match(got string) bool {
	if s.eq(got) {
		return true
	}
	if !s.Refreshable() {
		return false
	}
	s.RefreshOnFailure(context.Background())
	return s.eq(got)
}

func (s *Source) eq(got string) bool {
	v := s.Value()
	return v != "" && subtle.ConstantTimeCompare([]byte(got), []byte(v)) == 1
}

// Refresh re-reads the secret. On any error the previous value is kept and the error (which never
// contains a secret value) is returned.
func (s *Source) Refresh(ctx context.Context) error {
	if !s.Refreshable() {
		return nil
	}
	s.fetch.Lock()
	defer s.fetch.Unlock()
	return s.refreshLocked(ctx)
}

func (s *Source) refreshLocked(ctx context.Context) error {
	raw, err := s.store.GetSecretString(ctx, s.id)
	if err != nil {
		return fmt.Errorf("refresh %s (secret %s): %w", s.name, s.id, err)
	}
	v, err := s.conv(raw)
	if err != nil {
		return fmt.Errorf("refresh %s (secret %s): %w", s.name, s.id, err)
	}
	s.mu.Lock()
	s.val = v
	s.mu.Unlock()
	return nil
}

// RefreshOnFailure is for the moment an authentication fails with the cached value: the secret may
// have been rotated. It refreshes at most once per minimum interval (default 10 s) and only one
// call at a time (concurrent callers wait for that call rather than starting another). It reports
// whether the value is now different from before.
func (s *Source) RefreshOnFailure(ctx context.Context) bool {
	if !s.Refreshable() {
		return false
	}
	s.fetch.Lock()
	defer s.fetch.Unlock()
	s.mu.RLock()
	last, old := s.lastFailAt, s.val
	s.mu.RUnlock()
	now := s.now()
	if !last.IsZero() && now.Sub(last) < s.minFail {
		// Rate limited, but a call that just finished may already have changed the value.
		return false
	}
	s.mu.Lock()
	s.lastFailAt = now
	s.mu.Unlock()
	if err := s.refreshLocked(ctx); err != nil {
		log.Printf("secrets: %v", err)
		return false
	}
	return s.Value() != old
}

// Resolver turns secret names into Sources according to the configured provider.
type Resolver struct {
	getenv  func(string) string
	store   Store // nil when the provider is the environment
	ttl     time.Duration
	minFail time.Duration
	now     func() time.Time

	mu      sync.Mutex
	sources []*Source
}

// NewResolver reads the provider from getenv. store is the Secrets Manager client; nil means the
// process's default AWS client (credentials from the SDK's default chain), created only when the
// provider is aws-secretsmanager.
func NewResolver(ctx context.Context, getenv func(string) string, store Store) (*Resolver, error) {
	on, err := Selected(getenv)
	if err != nil {
		return nil, err
	}
	r := &Resolver{getenv: getenv, ttl: durEnv(getenv, EnvTTL, 300), minFail: durEnv(getenv, EnvMinFailRefresh, 10), now: time.Now}
	if on {
		if store == nil {
			if store, err = NewAWS(ctx); err != nil {
				return nil, err
			}
		}
		r.store = store
	}
	return r, nil
}

func durEnv(getenv func(string) string, k string, def int) time.Duration {
	if n, err := strconv.Atoi(strings.TrimSpace(getenv(k))); err == nil && n > 0 {
		return time.Duration(n) * time.Second
	}
	return time.Duration(def) * time.Second
}

// Enabled reports whether secrets come from Secrets Manager.
func (r *Resolver) Enabled() bool { return r.store != nil }

// Secret resolves a required secret. In development (no provider) it returns the environment value
// of name, which may be empty (callers decide whether that is acceptable, exactly as before). With
// the provider it returns a Source that has been fetched once; an empty secret is an error.
func (r *Resolver) Secret(ctx context.Context, name string) (*Source, error) {
	return r.resolve(ctx, name, true, nil)
}

// Optional is Secret for a secret that may legitimately be absent: with the provider and no
// NAME_SECRET_ID it returns a Static empty Source. A plaintext NAME is still refused.
func (r *Resolver) Optional(ctx context.Context, name string) (*Source, error) {
	return r.resolve(ctx, name, false, nil)
}

func (r *Resolver) resolve(ctx context.Context, name string, required bool, conv func(string) (string, error)) (*Source, error) {
	idVar := name + IDSuffix
	id := strings.TrimSpace(r.getenv(idVar))
	if !r.Enabled() {
		if id != "" {
			return nil, fmt.Errorf("%s is set but %s is not %q: refusing to ignore it and fall back to the environment", idVar, EnvProvider, ProviderAWSSecrets)
		}
		return Static(r.getenv(name)), nil
	}
	if r.getenv(name) != "" {
		return nil, fmt.Errorf("%s is set but %s=%s: remove it, secrets must not be in the environment (set %s to the Secrets Manager secret id instead)", name, EnvProvider, ProviderAWSSecrets, idVar)
	}
	if id == "" {
		if !required {
			return Static(""), nil
		}
		return nil, fmt.Errorf("%s=%s but %s is not set for %s", EnvProvider, ProviderAWSSecrets, idVar, name)
	}
	if conv == nil {
		conv = plainString
	}
	s := &Source{name: name, id: id, store: r.store, conv: conv, minFail: r.minFail, now: r.now}
	if err := s.Refresh(ctx); err != nil {
		return nil, err
	}
	r.mu.Lock()
	r.sources = append(r.sources, s)
	r.mu.Unlock()
	return s, nil
}

// plainString accepts a Secrets Manager string secret as the value, trimming surrounding
// whitespace (consoles add a trailing newline easily). An empty secret is refused.
func plainString(raw string) (string, error) {
	v := strings.TrimSpace(raw)
	if v == "" {
		return "", errors.New("the secret is empty")
	}
	return v, nil
}

// Start refreshes every Source this Resolver created, every TTL, until ctx is cancelled, so a
// rotated secret is picked up without a restart. A failed refresh keeps the old value and logs
// the error (never the value). It returns at once.
func (r *Resolver) Start(ctx context.Context) {
	if !r.Enabled() {
		return
	}
	go func() {
		t := time.NewTicker(r.ttl)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				r.RefreshAll(ctx)
			}
		}
	}()
}

// RefreshAll refreshes every Source now, logging failures.
func (r *Resolver) RefreshAll(ctx context.Context) {
	r.mu.Lock()
	srcs := append([]*Source(nil), r.sources...)
	r.mu.Unlock()
	for _, s := range srcs {
		if err := s.Refresh(ctx); err != nil {
			log.Printf("secrets: %v (keeping the previous value)", err)
		}
	}
}
