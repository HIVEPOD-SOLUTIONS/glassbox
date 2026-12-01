package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"glassbox/lib"
	"glassbox/lib/chain"
)

// Anchorer writes a checkpoint to an external chain and returns the tx hash. The chain is behind
// this interface so other connectors can be added without touching the core.
type Anchorer interface {
	Chain() string
	Anchor(ctx context.Context, cp lib.Checkpoint) (txHash string, err error)
	// Lookup is what the chain itself says about a transaction, so a browser can check the log's
	// claim against the chain instead of against the log. ok is false when the chain has no such tx.
	Lookup(ctx context.Context, txHash string) (rec ChainRecord, ok bool, err error)
}

// ChainRecord is what a chain holds for one anchor transaction: the log head it commits to.
type ChainRecord struct {
	Chain string `json:"chain"`
	Tx    string `json:"tx"`
	LogID string `json:"log_id"`
	Size  uint64 `json:"size"`
	Root  string `json:"root"`
	At    string `json:"at"`
}

// MockAnchorer is the local-development chain: it records nothing outside this machine and says so
// in the tx hash. It keeps its own ledger (Path, a JSON-lines file; memory when empty) apart from
// the log, so a lookup answers from the "chain" and not from the log's own record of the anchor.
type MockAnchorer struct{ Path string }

var mockMem = struct {
	sync.Mutex
	m map[string]ChainRecord
}{m: map[string]ChainRecord{}}

func (MockAnchorer) Chain() string { return "mock" }

func (m MockAnchorer) Anchor(_ context.Context, cp lib.Checkpoint) (string, error) {
	h := lib.SHA256Hex([]byte(cp.Note))
	rec := ChainRecord{Chain: "mock", Tx: "MOCK-" + h[7:23], LogID: cp.LogID, Size: cp.Size, Root: cp.Root, At: time.Now().UTC().Format(time.RFC3339)}
	if m.Path == "" {
		mockMem.Lock()
		mockMem.m[rec.Tx] = rec
		mockMem.Unlock()
		return rec.Tx, nil
	}
	f, err := os.OpenFile(m.Path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o640)
	if err != nil {
		return "", err
	}
	defer f.Close()
	line, _ := json.Marshal(rec)
	if _, err := f.Write(append(line, '\n')); err != nil {
		return "", err
	}
	return rec.Tx, nil
}

func (m MockAnchorer) Lookup(_ context.Context, tx string) (ChainRecord, bool, error) {
	if m.Path == "" {
		mockMem.Lock()
		defer mockMem.Unlock()
		rec, ok := mockMem.m[tx]
		return rec, ok, nil
	}
	b, err := os.ReadFile(m.Path)
	if errors.Is(err, os.ErrNotExist) {
		return ChainRecord{}, false, nil
	} else if err != nil {
		return ChainRecord{}, false, err
	}
	for _, line := range strings.Split(string(b), "\n") {
		var rec ChainRecord
		if json.Unmarshal([]byte(line), &rec) == nil && rec.Tx == tx {
			return rec, true, nil
		}
	}
	return ChainRecord{}, false, nil
}

// MEAnchorer executes glassbox-anchor's Anchor message on a CosmWasm chain (ME Network) and reads
// the result back from the chain's REST API. The chain's id, address prefix, denom and fees are
// all configuration (see meAnchorerFromEnv); nothing about them is assumed. It has only been run
// against an in-process fake node, never a real chain.
type MEAnchorer struct {
	RESTURL  string // base of the node's REST (LCD) API; also where Lookup reads
	Contract string // glassbox-anchor contract address
	Client   *chain.Client
}

func (MEAnchorer) Chain() string { return "me-testnet" }

func (a MEAnchorer) Lookup(ctx context.Context, txHash string) (ChainRecord, bool, error) {
	return a.lookup(ctx, txHash)
}

// Anchor relays the signed checkpoint to the contract. The contract itself verifies the log's
// signature, so the operator key signing this transaction cannot anchor anything the log did not sign.
func (a MEAnchorer) Anchor(ctx context.Context, cp lib.Checkpoint) (string, error) {
	if a.Client == nil || a.RESTURL == "" || a.Contract == "" {
		return "", errors.New("ME anchorer is not configured to submit (ME_REST_URL, ME_ANCHOR_CONTRACT and the signing account)")
	}
	msg, err := chain.AnchorMsg(cp)
	if err != nil {
		return "", err
	}
	tx, err := a.Client.Execute(ctx, a.Contract, msg, nil)
	if err != nil {
		if tx != "" {
			return "", fmt.Errorf("transaction %s: %w", tx, err)
		}
		return "", err
	}
	return tx, nil
}

// State survives restarts so a checkpoint is never anchored twice.
type State struct {
	AnchoredSize uint64 `json:"anchored_size"` // size of the last checkpoint anchored
	AnchoredRoot string `json:"anchored_root"`
	SeenSize     uint64 `json:"seen_size"` // log size right after our own checkpoint.anchor record
	TxHash       string `json:"tx_hash"`
	AnchoredAt   string `json:"anchored_at"`
	// PendingTx and PendingCP: a checkpoint that IS anchored on chain but whose checkpoint.anchor
	// record could not be appended to the log yet. It is logged on a later tick; it is never anchored
	// again (the contract refuses a size that does not grow, and a refused transaction still costs its fee).
	PendingTx string          `json:"pending_tx,omitempty"`
	PendingCP *lib.Checkpoint `json:"pending_checkpoint,omitempty"`
}

type Worker struct {
	log       *lib.LogClient
	logURL    string
	logSigner string // expected checkpoint signer DID
	signer    *lib.Signer
	charity   string
	anchorer  Anchorer
	every     time.Duration
	minNew    uint64 // anchor early once this many new records exist
	statePath string
	httpc     *http.Client

	mu       sync.Mutex
	state    State
	lastTick time.Time
	lastErr  string

	// Anchoring costs a transaction fee each time it is attempted, and a deterministic refusal (an
	// operator removed, a log key not yet applied) repeats for ever: failed attempts back off
	// (30 s doubling to an hour) instead of retrying every poll.
	failures  int
	notBefore time.Time
	now       func() time.Time // time.Now unless a test sets it
}

func (w *Worker) clock() time.Time {
	if w.now != nil {
		return w.now()
	}
	return time.Now()
}

// logAnchor appends the checkpoint.anchor record for an anchor that is already on chain and records
// the new state. It never anchors.
func (w *Worker) logAnchor(ctx context.Context, cp lib.Checkpoint, tx string) error {
	rec := lib.NewRecord("checkpoint.anchor", w.charity, "log_"+cp.LogID, anchorRecordBody(cp, w.anchorer.Chain(), tx))
	if err := rec.Sign(w.signer); err != nil {
		return err
	}
	res, err := w.log.Append(ctx, rec)
	if err != nil {
		return err
	}
	w.mu.Lock()
	w.state = State{AnchoredSize: cp.Size, AnchoredRoot: cp.Root, SeenSize: res.Index + 1, TxHash: tx, AnchoredAt: w.clock().UTC().Format(time.RFC3339)}
	err = w.save()
	w.mu.Unlock()
	log.Printf("anchored log size %d on %s: %s (record %d)", cp.Size, w.anchorer.Chain(), tx, res.Index)
	return err
}

func (w *Worker) load() error {
	if w.statePath == "" {
		return nil
	}
	b, err := os.ReadFile(w.statePath)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	return json.Unmarshal(b, &w.state)
}

func (w *Worker) save() error {
	if w.statePath == "" {
		return nil
	}
	b, _ := json.Marshal(w.state)
	tmp := w.statePath + ".tmp"
	if err := os.WriteFile(tmp, b, 0o640); err != nil {
		return err
	}
	return os.Rename(tmp, w.statePath)
}

// Tick checks the log and anchors its head when it has moved. force skips the "enough records"
// threshold, which the timer sets.
func (w *Worker) Tick(ctx context.Context, force bool) error {
	cp, err := w.log.Checkpoint(ctx)
	if err != nil {
		return fmt.Errorf("fetch checkpoint: %w", err)
	}
	if err := cp.Verify(); err != nil {
		return fmt.Errorf("checkpoint is not validly signed: %w", err)
	}
	if w.logSigner != "" && cp.Signer != w.logSigner {
		return fmt.Errorf("checkpoint signed by %s, expected the log's key %s", cp.Signer, w.logSigner)
	}
	w.mu.Lock()
	st := w.state
	w.mu.Unlock()

	// An anchor that landed on chain but could not be logged is finished first, and never repeated.
	if st.PendingTx != "" && st.PendingCP != nil {
		if err := w.logAnchor(ctx, *st.PendingCP, st.PendingTx); err != nil {
			return fmt.Errorf("anchored at %s (%s) but could not log it yet: %w", st.PendingTx, w.anchorer.Chain(), err)
		}
		w.mu.Lock()
		st = w.state
		w.mu.Unlock()
	}

	// Nothing to anchor for a head that is already anchored.
	if cp.Size <= st.AnchoredSize {
		return nil
	}
	// Records added since the last anchor, not counting our own checkpoint.anchor record.
	if cp.Size <= st.SeenSize {
		return nil
	}
	if !force && cp.Size-st.SeenSize < w.minNew {
		return nil
	}

	// The log must only ever have grown: check the new head against the last one we anchored.
	if st.AnchoredSize > 0 {
		var proof struct {
			FromRoot string   `json:"from_root"`
			ToRoot   string   `json:"to_root"`
			Proof    []string `json:"proof"`
		}
		url := fmt.Sprintf("%s/v1/proof/consistency?from=%d&to=%d", w.logURL, st.AnchoredSize, cp.Size)
		if err := w.getJSON(ctx, url, &proof); err != nil {
			return fmt.Errorf("consistency proof: %w", err)
		}
		r1, e1 := lib.ParseHash(st.AnchoredRoot)
		r2, e2 := lib.ParseHash(cp.Root)
		path := make([][]byte, len(proof.Proof))
		for i, p := range proof.Proof {
			b, err := lib.ParseHash(p)
			if err != nil {
				return err
			}
			path[i] = b
		}
		if e1 != nil || e2 != nil || !lib.VerifyConsistency(st.AnchoredSize, cp.Size, r1, r2, path) {
			return fmt.Errorf("LOG INCONSISTENCY: the head at size %d is not an extension of the head anchored at size %d; refusing to anchor", cp.Size, st.AnchoredSize)
		}
	}

	if w.clock().Before(w.notBefore) {
		return nil // backing off after a failed anchor: no new attempt (and so no new fee) yet
	}
	tx, err := w.anchorer.Anchor(ctx, cp)
	if err != nil {
		w.failures++
		delay := 30 * time.Second << min(w.failures-1, 7)
		if delay > time.Hour {
			delay = time.Hour
		}
		w.notBefore = w.clock().Add(delay)
		return fmt.Errorf("anchor on %s (attempt %d failed, next try in %s): %w", w.anchorer.Chain(), w.failures, delay, err)
	}
	w.failures, w.notBefore = 0, time.Time{}
	if err := w.logAnchor(ctx, cp, tx); err != nil {
		// The anchor happened. Remember it (and the checkpoint) so it is logged later and not anchored
		// again: a second anchor of the same head would be refused on chain, and still cost a fee.
		w.mu.Lock()
		pcp := cp
		w.state = State{AnchoredSize: cp.Size, AnchoredRoot: cp.Root, SeenSize: st.SeenSize, TxHash: tx, AnchoredAt: w.clock().UTC().Format(time.RFC3339), PendingTx: tx, PendingCP: &pcp}
		_ = w.save()
		w.mu.Unlock()
		return fmt.Errorf("anchored at %s (%s) but could not log it: %w", tx, w.anchorer.Chain(), err)
	}
	return nil
}

func (w *Worker) getJSON(ctx context.Context, url string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	resp, err := w.httpc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s: %d %s", url, resp.StatusCode, b)
	}
	return json.Unmarshal(b, out)
}

// Run polls the log: it anchors every `every`, or sooner once `minNew` records have piled up.
func (w *Worker) Run(ctx context.Context, poll time.Duration) {
	var lastAnchor = time.Now()
	t := time.NewTicker(poll)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			force := time.Since(lastAnchor) >= w.every
			err := w.Tick(ctx, force)
			w.mu.Lock()
			w.lastTick, w.lastErr = time.Now(), ""
			if err != nil {
				w.lastErr = err.Error()
			}
			w.mu.Unlock()
			if err != nil {
				log.Printf("anchor: %v", err)
			} else if force {
				lastAnchor = time.Now()
			}
		}
	}
}

func (w *Worker) status(rw http.ResponseWriter, _ *http.Request) {
	w.mu.Lock()
	defer w.mu.Unlock()
	lib.WriteJSON(rw, http.StatusOK, map[string]any{"chain": w.anchorer.Chain(), "state": w.state, "last_tick": w.lastTick, "last_error": w.lastErr})
}

// chain answers GET /chain/{tx} from the chain, never from the log.
func (w *Worker) chain(rw http.ResponseWriter, r *http.Request) {
	rec, ok, err := w.anchorer.Lookup(r.Context(), r.PathValue("tx"))
	switch {
	case err != nil:
		lib.WriteError(rw, http.StatusNotImplemented, err.Error())
	case !ok:
		lib.WriteError(rw, http.StatusNotFound, "the chain has no such transaction")
	default:
		lib.WriteJSON(rw, http.StatusOK, rec)
	}
}

// anchorRecordBody is the body of checkpoint.anchor: fixed-shape hashes, a DID and short names.
// Kept separate so a test can check the largest legal body fits the 4096-byte KMS signing limit.
func anchorRecordBody(cp lib.Checkpoint, chain, tx string) map[string]any {
	return map[string]any{"log_id": cp.LogID, "log_size": cp.Size, "root_hash": cp.Root, "chain": chain, "tx_hash": tx, "checkpoint_signer": cp.Signer}
}
