// Package syncer is chainsync's reconciler. The public log is the source of truth: it never asks
// the API what to do.
//
//  1. Delegations: every charity-signed delegation.grant that moves money is registered on the
//     delegations contract (agent = the gateway's chain account), and every delegation.revoke is
//     sent as Revoke. Non-money delegations are never registered.
//  2. Funding: the gateway's and the allowlisted fee accounts are topped up from a separate
//     funder key, within a rolling 24-hour budget and a reserve (see lib/chain funding.go).
//  3. Admin events: every wasm-glassbox_admin event on the three contracts is copied into the log as
//     a signed treasury.admin record, once.
//
// Nothing is sent while the dry-run flag is on (the default) or the paused file exists.
package syncer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"glassbox/lib"
	"glassbox/lib/chain"
)

// LogAPI is the part of lib.LogClient chainsync uses.
type LogAPI interface {
	Entries(ctx context.Context, from uint64, limit int, subject, typ string) ([]lib.Entry, error)
	Append(ctx context.Context, rec lib.Record) (lib.AppendResult, error)
}

var _ LogAPI = (*lib.LogClient)(nil)

// AdminChain is the part of the admin chain.Client chainsync uses. It signs with the delegations
// admin key only.
type AdminChain interface {
	Address() string
	SmartQuery(ctx context.Context, contract string, query []byte) ([]byte, error)
	ExecuteTx(ctx context.Context, contract string, msg []byte, funds []chain.Coin) (*chain.TxResult, error)
	FindTxsByEvent(ctx context.Context, eventType, key, value string, page, limit int) ([]*chain.TxResult, int, error)
}

var _ AdminChain = (*chain.Client)(nil)

// Syncer runs the reconciliation. Build one with New.
type Syncer struct {
	cfg    Config
	log    LogAPI
	admin  AdminChain
	funder *chain.Funder
	Now    func() time.Time
	Logf   func(format string, a ...any)

	mu       sync.Mutex // guards st and failures: /status never waits for a run
	st       Status
	failures int
	runMu    sync.Mutex // one run at a time; guards everything below

	// delegation scan state, rebuilt from the log after a restart
	alerts    map[string]Alert
	from      map[string]uint64 // log cursor per record type
	grants    map[string]*grant
	grantIDs  []string
	revokes   map[string]bool
	revIDs    []string
	done      map[string]bool // delegations that need no more queries
	foreign   int             // records ignored so far because the charity did not sign them
	invalid   int
	funderBal string
	mirrored  map[string]bool
	cursors   map[string]int // events: pages fully consumed per contract (live only)
	dryCur    map[string]int // the same for a dry run, never persisted
	// counters of the current run
	run *runCounts
}

// New builds a Syncer. funder may be nil only in tests that do not exercise funding.
func New(cfg Config, log LogAPI, admin AdminChain, funder *chain.Funder) (*Syncer, error) {
	s := &Syncer{cfg: cfg, log: log, admin: admin, funder: funder, Now: time.Now, Logf: func(string, ...any) {},
		alerts: map[string]Alert{}, from: map[string]uint64{}, grants: map[string]*grant{}, revokes: map[string]bool{},
		done: map[string]bool{}, mirrored: map[string]bool{}, cursors: map[string]int{}, dryCur: map[string]int{}}
	if err := os.MkdirAll(cfg.DataDir, 0o750); err != nil {
		return nil, fmt.Errorf("data directory: %w", err)
	}
	if err := s.loadState(); err != nil {
		return nil, err
	}
	s.st.DryRun = cfg.DryRun
	return s, nil
}

// Config returns the configuration the Syncer runs with.
func (s *Syncer) Config() Config { return s.cfg }

type runCounts struct {
	c       Counts
	pending []string
	alerts  map[string]Alert
}

func (s *Syncer) raise(kind, id, msg string) {
	key := kind + ":" + id
	if _, ok := s.run.alerts[key]; ok {
		return
	}
	a := Alert{Kind: kind, ID: id, Message: msg, Since: s.Now().UTC()}
	if old, ok := s.alerts[key]; ok {
		a.Since = old.Since
	}
	s.run.alerts[key] = a
	s.Logf("ALERT %s %s: %s", kind, id, msg)
}

// canSend reports whether this run may send transactions: not a dry run and not paused.
func (s *Syncer) canSend() (ok bool, paused bool) {
	paused = s.cfg.Paused()
	return !s.cfg.DryRun && !paused, paused
}

// Run does one reconciliation pass. Each phase runs even when an earlier one failed; the
// returned error joins the failures (a chain or log error), which the loop answers with backoff.
func (s *Syncer) Run(ctx context.Context) error {
	s.runMu.Lock()
	defer s.runMu.Unlock()
	s.run = &runCounts{alerts: map[string]Alert{}}
	start := s.Now()
	_, paused := s.canSend()
	var errs []error
	if err := s.reconcileDelegations(ctx); err != nil {
		errs = append(errs, fmt.Errorf("delegations: %w", err))
	}
	if err := s.reconcileFunding(ctx); err != nil {
		errs = append(errs, fmt.Errorf("funding: %w", err))
	}
	if err := s.mirrorAdminEvents(ctx); err != nil {
		errs = append(errs, fmt.Errorf("admin events: %w", err))
	}
	err := errors.Join(errs...)
	s.alerts = s.run.alerts
	s.finishStatus(start, paused, err)
	return err
}

// ---- backoff and loop ----

// MaxBackoff bounds the delay after repeated failures.
const MaxBackoff = 10 * time.Minute

// Backoff is the delay before the next run after `failures` consecutive failed runs: the interval
// when there were none, then doubled each time, never above MaxBackoff (or the interval itself,
// if that is larger).
func Backoff(interval time.Duration, failures int) time.Duration {
	if failures <= 0 {
		return interval
	}
	d := interval
	limit := MaxBackoff
	if interval > limit {
		limit = interval
	}
	for i := 0; i < failures && d < limit; i++ {
		d *= 2
	}
	if d > limit {
		d = limit
	}
	return d
}

// Loop runs until ctx ends. It never spins: after a failed run it waits Backoff(interval, n).
func (s *Syncer) Loop(ctx context.Context) {
	for {
		rctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
		err := s.Run(rctx)
		cancel()
		s.mu.Lock()
		if err != nil {
			s.failures++
			s.Logf("run failed (%d in a row): %v", s.failures, err)
		} else {
			s.failures = 0
		}
		wait := Backoff(s.cfg.Interval, s.failures)
		s.st.NextRunAt = s.Now().Add(wait).UTC()
		s.mu.Unlock()
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		}
	}
}

// ---- state file (events cursor) ----

const stateFile = "events-cursor.json"

func (s *Syncer) loadState() error {
	b, err := os.ReadFile(filepath.Join(s.cfg.DataDir, stateFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var f struct {
		Pages map[string]int `json:"pages_consumed"`
	}
	if err := json.Unmarshal(b, &f); err != nil {
		// Losing the cursor only costs a rescan, which the log lookup makes harmless.
		s.Logf("ignoring unreadable %s: %v", stateFile, err)
		return nil
	}
	for k, v := range f.Pages {
		if v > 0 {
			s.cursors[k] = v
		}
	}
	return nil
}

func (s *Syncer) saveState() error {
	b, _ := json.MarshalIndent(map[string]any{"pages_consumed": s.cursors}, "", " ")
	p := filepath.Join(s.cfg.DataDir, stateFile)
	if err := os.WriteFile(p+".tmp", b, 0o640); err != nil {
		return err
	}
	return os.Rename(p+".tmp", p)
}

// sortedKeys is for stable output.
func sortedKeys[T any](m map[string]T) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func shortHash(h string) string {
	if len(h) > 12 {
		return strings.ToLower(h[:12])
	}
	return strings.ToLower(h)
}
