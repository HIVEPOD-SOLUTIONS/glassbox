package main

import (
	"context"
	"encoding/json"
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
	mu     sync.Mutex
	tree   *lib.Tree
	recs   []lib.Record
	signer *lib.Signer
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
