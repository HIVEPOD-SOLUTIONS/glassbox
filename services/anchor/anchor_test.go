package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"
	"time"

	"glassbox/lib"
)

// fakeLog serves what the worker reads: signed checkpoints and consistency proofs.
type fakeLog struct {
	mu         sync.Mutex
	tree       *lib.Tree
	recs       []lib.Record
	signer     *lib.Signer
	failAppend bool // appends answer 503
}

func (f *fakeLog) add(r lib.Record) uint64 {
	leaf, _ := r.LeafHash()
	f.tree.Append(leaf)
	f.recs = append(f.recs, r)
	return f.tree.Size() - 1
}

func (f *fakeLog) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch r.URL.Path {
	case "/checkpoint":
		n := f.tree.Size()
		lib.WriteJSON(w, 200, lib.SignCheckpoint(f.signer, "t", n, f.tree.Root(n), "2026-12-01T00:00:00Z"))
	case "/v1/proof/consistency":
		from, _ := strconv.ParseUint(r.URL.Query().Get("from"), 10, 64)
		to, _ := strconv.ParseUint(r.URL.Query().Get("to"), 10, 64)
		p, err := f.tree.ConsistencyProof(from, to)
		if err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		var ps []string
		for _, h := range p {
			ps = append(ps, lib.HashString(h))
		}
		lib.WriteJSON(w, 200, map[string]any{"from_root": lib.HashString(f.tree.Root(from)), "to_root": lib.HashString(f.tree.Root(to)), "proof": ps})
	case "/v1/entries":
		if f.failAppend {
			http.Error(w, "log unavailable", 503)
			return
		}
		var rec lib.Record
		json.NewDecoder(r.Body).Decode(&rec)
		if rec.VerifySignature() != nil {
			http.Error(w, "bad signature", 400)
			return
		}
		lib.WriteJSON(w, 201, lib.AppendResult{Index: f.add(rec)})
	}
}

func newWorker(t *testing.T) (*Worker, *fakeLog, *httptest.Server) {
	t.Helper()
	fl := &fakeLog{tree: lib.NewTree(), signer: lib.DevSigner("log")}
	srv := httptest.NewServer(fl)
	t.Cleanup(srv.Close)
	for i := 0; i < 5; i++ {
		s := lib.DevSigner("api")
		r := lib.NewRecord("donation.received", "did:key:z6MkCharity", "don_"+strconv.Itoa(i), map[string]any{"amount": i + 1})
		r.Sign(s)
		fl.add(r)
	}
	w := &Worker{log: lib.NewLogClient(srv.URL, ""), logURL: srv.URL, logSigner: fl.signer.DID, signer: lib.DevSigner("anchor"), charity: "did:key:z6MkCharity",
		anchorer: MockAnchorer{}, minNew: 3, statePath: t.TempDir() + "/state.json", httpc: http.DefaultClient}
	return w, fl, srv
}

func (f *fakeLog) donate(n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := 0; i < n; i++ {
		r := lib.NewRecord("donation.received", "did:key:z6MkCharity", "don_x"+strconv.Itoa(len(f.recs)), map[string]any{"amount": 1})
		r.Sign(lib.DevSigner("api"))
		f.add(r)
	}
}

func (f *fakeLog) anchors() (n int, last map[string]any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, r := range f.recs {
		if r.Type == "checkpoint.anchor" {
			n++
			last = r.Body
		}
	}
	return
}

func TestAnchorsOnceThenWaitsForNewRecords(t *testing.T) {
	w, fl, _ := newWorker(t)
	ctx := context.Background()
	if err := w.Tick(ctx, true); err != nil {
		t.Fatal(err)
	}
	n, body := fl.anchors()
	if n != 1 || body["log_size"] != 5.0 || body["chain"] != "mock" {
		t.Fatalf("first anchor: %d %v", n, body)
	}
	// Our own checkpoint.anchor record must not trigger another anchor, even when forced.
	for i := 0; i < 3; i++ {
		if err := w.Tick(ctx, true); err != nil {
			t.Fatal(err)
		}
	}
	if n, _ := fl.anchors(); n != 1 {
		t.Fatalf("re-anchored with nothing new: %d anchors", n)
	}
	// Below the record threshold and not forced: wait.
	fl.donate(2)
	w.Tick(ctx, false)
	if n, _ := fl.anchors(); n != 1 {
		t.Fatalf("anchored before threshold: %d", n)
	}
	fl.donate(1)
	if err := w.Tick(ctx, false); err != nil {
		t.Fatal(err)
	}
	n, body = fl.anchors()
	if n != 2 || body["log_size"] != 9.0 { // 5 + anchor + 3 new
		t.Fatalf("second anchor: %d %v", n, body)
	}
}

func TestStateSurvivesRestart(t *testing.T) {
	w, fl, srv := newWorker(t)
	if err := w.Tick(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	w2 := &Worker{log: lib.NewLogClient(srv.URL, ""), logURL: srv.URL, logSigner: fl.signer.DID, signer: w.signer, charity: w.charity, anchorer: MockAnchorer{}, minNew: 3, statePath: w.statePath, httpc: http.DefaultClient}
	if err := w2.load(); err != nil {
		t.Fatal(err)
	}
	if err := w2.Tick(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	if n, _ := fl.anchors(); n != 1 {
		t.Fatalf("restart re-anchored: %d", n)
	}
}

func TestRefusesToAnchorARewrittenLog(t *testing.T) {
	w, fl, _ := newWorker(t)
	ctx := context.Background()
	if err := w.Tick(ctx, true); err != nil {
		t.Fatal(err)
	}
	// An operator quietly replaces history: new tree, same size or larger, different early records.
	fl.mu.Lock()
	fl.tree, fl.recs = lib.NewTree(), nil
	fl.mu.Unlock()
	for i := 0; i < 12; i++ {
		r := lib.NewRecord("donation.received", "did:key:z6MkCharity", "forged_"+strconv.Itoa(i), map[string]any{"amount": 999})
		r.Sign(lib.DevSigner("api"))
		fl.add(r)
	}
	err := w.Tick(ctx, true)
	if err == nil || n(fl) != 0 {
		t.Fatalf("rewritten log was anchored: err=%v anchors=%d", err, n(fl))
	}
}

func n(f *fakeLog) int { c, _ := f.anchors(); return c }

func TestRejectsCheckpointFromWrongSigner(t *testing.T) {
	w, fl, _ := newWorker(t)
	w.logSigner = lib.DevSigner("someone-else").DID
	if err := w.Tick(context.Background(), true); err == nil || n(fl) != 0 {
		t.Fatalf("anchored a checkpoint from an unexpected signer: %v", err)
	}
}

func TestMEAnchorerRefusesUntilConfigured(t *testing.T) {
	if _, err := (MEAnchorer{}).Anchor(context.Background(), lib.Checkpoint{}); err == nil {
		t.Fatal("unconfigured ME anchorer returned a tx hash")
	}
	_ = time.Second
}

// The chain answers for a tx from its own ledger, so a browser can compare it to the log's claim.
func TestChainLookupAnswersFromTheChain(t *testing.T) {
	w, fl, _ := newWorker(t)
	w.anchorer = MockAnchorer{Path: t.TempDir() + "/mockchain.jsonl"}
	if err := w.Tick(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	_, body := fl.anchors()
	tx := body["tx_hash"].(string)

	get := func(tx string) (int, ChainRecord) {
		req := httptest.NewRequest("GET", "/chain/"+tx, nil)
		req.SetPathValue("tx", tx)
		rec := httptest.NewRecorder()
		w.chain(rec, req)
		var cr ChainRecord
		_ = json.Unmarshal(rec.Body.Bytes(), &cr)
		return rec.Code, cr
	}
	code, cr := get(tx)
	if code != 200 || cr.Root != body["root_hash"] || cr.Size != 5 || cr.Chain != "mock" {
		t.Fatalf("lookup: %d %+v, log says %v", code, cr, body)
	}
	if code, _ := get("MOCK-0000000000000000"); code != 404 {
		t.Fatalf("unknown tx: %d", code)
	}
}

// countingAnchorer counts how many times the chain is asked to anchor (each one costs a fee).
type countingAnchorer struct {
	inner MockAnchorer
	calls int
	err   error
}

func (c *countingAnchorer) Chain() string { return c.inner.Chain() }
func (c *countingAnchorer) Anchor(ctx context.Context, cp lib.Checkpoint) (string, error) {
	c.calls++
	if c.err != nil {
		return "", c.err
	}
	return c.inner.Anchor(ctx, cp)
}
func (c *countingAnchorer) Lookup(ctx context.Context, tx string) (ChainRecord, bool, error) {
	return c.inner.Lookup(ctx, tx)
}

// If the checkpoint lands on chain but the log cannot take the record, the next ticks must finish
// the logging, not anchor the same head again: the contract refuses a size that does not grow, and a
// refused transaction still costs its full fee, every poll.
func TestALogOutageAfterAnchoringNeverReAnchors(t *testing.T) {
	w, fl, _ := newWorker(t)
	ca := &countingAnchorer{}
	w.anchorer = ca
	ctx := context.Background()

	fl.failAppend = true
	if err := w.Tick(ctx, true); err == nil {
		t.Fatal("the first tick must report that it could not log the anchor")
	}
	for i := 0; i < 20; i++ {
		w.Tick(ctx, true) // the log is still down, and every poll is forced
	}
	if ca.calls != 1 {
		t.Fatalf("the chain was asked to anchor %d times for one head: each costs a fee", ca.calls)
	}
	if n, _ := fl.anchors(); n != 0 {
		t.Fatalf("nothing could have been logged yet: %d", n)
	}

	fl.failAppend = false
	if err := w.Tick(ctx, true); err != nil {
		t.Fatalf("once the log is back the pending record is logged: %v", err)
	}
	if n, body := fl.anchors(); n != 1 || body["log_size"] != 5.0 {
		t.Fatalf("the anchor record: %d %v", n, body)
	}
	for i := 0; i < 5; i++ {
		w.Tick(ctx, true)
	}
	if ca.calls != 1 {
		t.Fatalf("anchored again after recovering: %d calls", ca.calls)
	}
	if n, _ := fl.anchors(); n != 1 {
		t.Fatalf("logged more than once: %d", n)
	}
	if w.state.PendingTx != "" || w.state.PendingCP != nil {
		t.Fatalf("the pending anchor must be cleared once logged: %+v", w.state)
	}
}

// The pending anchor survives a restart: it is saved with the state.
func TestAPendingAnchorSurvivesARestart(t *testing.T) {
	w, fl, srv := newWorker(t)
	ca := &countingAnchorer{}
	w.anchorer = ca
	ctx := context.Background()
	fl.failAppend = true
	w.Tick(ctx, true)

	ca2 := &countingAnchorer{}
	w2 := &Worker{log: lib.NewLogClient(srv.URL, ""), logURL: srv.URL, logSigner: fl.signer.DID, signer: w.signer, charity: w.charity, anchorer: ca2, minNew: 3, statePath: w.statePath, httpc: http.DefaultClient}
	if err := w2.load(); err != nil {
		t.Fatal(err)
	}
	fl.failAppend = false
	if err := w2.Tick(ctx, true); err != nil {
		t.Fatal(err)
	}
	if ca2.calls != 0 || ca.calls != 1 {
		t.Fatalf("a restart must not anchor again: %d then %d", ca.calls, ca2.calls)
	}
	if n, _ := fl.anchors(); n != 1 {
		t.Fatalf("the pending record must be logged after the restart: %d", n)
	}
}

// A refusal that repeats (an operator removed, a log key not yet applied) must not cost a fee every
// poll: failed attempts back off.
func TestAFailingAnchorBacksOff(t *testing.T) {
	w, _, _ := newWorker(t)
	ca := &countingAnchorer{err: errors.New("tx failed in block: operator not allowed")}
	w.anchorer = ca
	clock := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	w.now = func() time.Time { return clock }
	ctx := context.Background()

	w.Tick(ctx, true)
	for i := 0; i < 50; i++ { // a poll every 5 seconds for four minutes
		clock = clock.Add(5 * time.Second)
		if clock.Sub(time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)) < 30*time.Second {
			w.Tick(ctx, true)
		}
	}
	if ca.calls != 1 {
		t.Fatalf("within the first 30 seconds only the first attempt may have been made: %d", ca.calls)
	}
	// from then on the delay doubles: 30s, 60s, 120s ...
	start := ca.calls
	last := clock
	for i := 0; i < 2000; i++ {
		clock = clock.Add(5 * time.Second)
		w.Tick(ctx, true)
	}
	attempts := ca.calls - start
	// 2000 polls = 10,000 s. With a 30s doubling to a 1h cap that is about 8 more attempts, not 2000.
	if attempts < 3 || attempts > 12 {
		t.Fatalf("%d attempts over %s of failing polls", attempts, clock.Sub(last))
	}
	// a success clears the back-off
	ca.err = nil
	clock = clock.Add(2 * time.Hour)
	if err := w.Tick(ctx, true); err != nil {
		t.Fatal(err)
	}
	if w.failures != 0 || !w.notBefore.IsZero() {
		t.Fatalf("a successful anchor must reset the back-off: %d %v", w.failures, w.notBefore)
	}
}
