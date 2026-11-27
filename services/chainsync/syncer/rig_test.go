package syncer_test

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/btcsuite/btcd/btcutil/bech32"

	"glassbox/lib"
	"glassbox/lib/chain"
	"glassbox/lib/chain/chaintest"
	"glassbox/services/chainsync/syncer"
)

const (
	chainID = "test-chain-1"
	prefix  = "tst"
	denom   = "umec"
	feeAmt  = "2500"
	gasLim  = uint64(300000)
)

// ---- a fake log ----

type fakeLog struct {
	mu        sync.Mutex
	entries   []lib.Entry
	byLeaf    map[string]int
	readErr   error
	appendErr error
	reads     int
}

func newFakeLog() *fakeLog { return &fakeLog{byLeaf: map[string]int{}} }

func (l *fakeLog) Entries(_ context.Context, from uint64, limit int, subject, typ string) ([]lib.Entry, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.reads++
	if l.readErr != nil {
		return nil, l.readErr
	}
	out := []lib.Entry{}
	for i := from; i < uint64(len(l.entries)) && len(out) < limit; i++ {
		e := l.entries[i]
		if (subject == "" || e.Record.Subject == subject) && (typ == "" || e.Record.Type == typ) {
			out = append(out, e)
		}
	}
	return out, nil
}

func (l *fakeLog) Append(_ context.Context, rec lib.Record) (lib.AppendResult, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.appendErr != nil {
		return lib.AppendResult{}, l.appendErr
	}
	if err := rec.Validate(); err != nil {
		return lib.AppendResult{}, err
	}
	if err := rec.VerifySignature(); err != nil {
		return lib.AppendResult{}, err
	}
	leaf, _ := rec.LeafHash()
	lh := lib.HashString(leaf)
	if i, ok := l.byLeaf[lh]; ok {
		return lib.AppendResult{Index: uint64(i), LeafHash: lh}, nil
	}
	// the real log hands records back as decoded JSON: numbers are float64
	raw, _ := json.Marshal(rec)
	var back lib.Record
	_ = json.Unmarshal(raw, &back)
	l.entries = append(l.entries, lib.Entry{Index: uint64(len(l.entries)), LeafHash: lh, Record: back})
	l.byLeaf[lh] = len(l.entries) - 1
	return lib.AppendResult{Index: uint64(len(l.entries) - 1), LeafHash: lh}, nil
}

func (l *fakeLog) add(t testing.TB, rec lib.Record, by *lib.Signer) {
	t.Helper()
	if err := rec.Sign(by); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Append(context.Background(), rec); err != nil {
		t.Fatal(err)
	}
}

func (l *fakeLog) ofType(typ string) []lib.Entry {
	e, _ := l.Entries(context.Background(), 0, 1000, "", typ)
	return e
}

// ---- a fake delegations contract on the fake node ----

type onChainDel struct {
	Agent     string `json:"agent"`
	TokenHash string `json:"token_hash"`
	Caps      struct {
		PerTx     uint64 `json:"per_tx_cents"`
		PerPeriod uint64 `json:"per_period_cents"`
		PeriodSec uint64 `json:"period_secs"`
	} `json:"caps"`
	Expires string `json:"expires"`
	Revoked bool   `json:"revoked"`
}

type rig struct {
	t        *testing.T
	node     *chaintest.Node
	log      *fakeLog
	cfg      syncer.Config
	s        *syncer.Syncer
	charity  *lib.Signer
	other    *lib.Signer
	recSign  *lib.Signer
	admin    *chain.Client
	funderC  *chain.Client
	funder   *chain.Funder
	gateway  string
	extra    string
	delAddr  string
	treasury string
	anchor   string
	dir      string

	mu          sync.Mutex
	dels        map[string]*onChainDel
	getMissOnce map[string]bool // first Get of this id answers "not found" even if it exists
	registers   int
	revokes     int
}

func keyFor(seed byte) []byte {
	k := make([]byte, 32)
	k[0], k[31] = 7, seed
	return k
}

func addrOf(t testing.TB, key []byte) string {
	t.Helper()
	s, err := chain.LocalSigner(key)
	if err != nil {
		t.Fatal(err)
	}
	a, _ := chain.AddressFromPubKey(prefix, s.PubKey())
	return a
}

func fakeContract(name string) string {
	var b [20]byte
	copy(b[:], name)
	a, _ := bech32.EncodeFromBase256(prefix, b[:])
	return a
}

func newClient(t testing.TB, n *chaintest.Node, key []byte) *chain.Client {
	c, err := chain.NewClient(chain.Config{RESTURL: n.URL, ChainID: chainID, Bech32Prefix: prefix, FeeDenom: denom, FeeAmount: feeAmt, GasLimit: gasLim,
		PrivateKey: key, PollInterval: 5 * time.Millisecond, PollTimeout: 200 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

type rigOpts struct {
	dryRun bool
	mutate func(*syncer.Config)
}

func newRig(t *testing.T, o rigOpts) *rig {
	t.Helper()
	n := chaintest.New(chainID, prefix, denom, feeAmt, gasLim)
	t.Cleanup(n.Close)
	r := &rig{t: t, node: n, log: newFakeLog(), dir: t.TempDir(), dels: map[string]*onChainDel{}, getMissOnce: map[string]bool{},
		charity: lib.DevSigner(lib.RoleCharity), other: lib.DevSigner(lib.RoleAPI), recSign: lib.DevSigner(lib.RoleChainSync),
		delAddr: fakeContract("delegations"), treasury: fakeContract("treasury"), anchor: fakeContract("anchor")}
	adminKey, funderKey, gwKey, extraKey := keyFor(1), keyFor(2), keyFor(3), keyFor(4)
	r.admin, r.funderC = newClient(t, n, adminKey), newClient(t, n, funderKey)
	r.gateway, r.extra = addrOf(t, gwKey), addrOf(t, extraKey)
	n.AddAccount(r.admin.Address(), 1, 0)
	n.AddAccount(r.funderC.Address(), 2, 0)
	n.SetBalance(r.funderC.Address(), denom, "100000000")
	n.SetBalance(r.gateway, denom, "1000000000")
	n.SetBalance(r.extra, denom, "1000000000")

	n.SetSmart(r.delAddr, func(q []byte) ([]byte, error) {
		var m struct {
			Get struct{ ID string } `json:"get"`
		}
		if err := json.Unmarshal(q, &m); err != nil {
			return nil, err
		}
		r.mu.Lock()
		defer r.mu.Unlock()
		d, ok := r.dels[m.Get.ID]
		if !ok || r.getMissOnce[m.Get.ID] {
			delete(r.getMissOnce, m.Get.ID)
			return nil, fmt.Errorf("Generic error: Querier contract error: delegation %s not found", m.Get.ID)
		}
		return json.Marshal(d)
	})
	n.OnAccept = func(_ *chaintest.Node, tx chaintest.Tx) {
		if tx.Kind != "execute" || tx.Contract != r.delAddr {
			return
		}
		r.mu.Lock()
		defer r.mu.Unlock()
		var reg struct {
			Register *struct {
				ID, Agent string
				TokenHash string `json:"token_hash"`
				Caps      struct {
					PerTx     uint64 `json:"per_tx_cents"`
					PerPeriod uint64 `json:"per_period_cents"`
					PeriodSec uint64 `json:"period_secs"`
				}
				Expires string
			} `json:"register"`
			Revoke *struct{ ID string } `json:"revoke"`
		}
		if json.Unmarshal(tx.Msg, &reg) != nil {
			return
		}
		switch {
		case reg.Register != nil:
			r.registers++
			if _, dup := r.dels[reg.Register.ID]; dup {
				return // the contract refuses a duplicate id
			}
			d := &onChainDel{Agent: reg.Register.Agent, TokenHash: reg.Register.TokenHash, Expires: reg.Register.Expires}
			d.Caps.PerTx, d.Caps.PerPeriod, d.Caps.PeriodSec = reg.Register.Caps.PerTx, reg.Register.Caps.PerPeriod, reg.Register.Caps.PeriodSec
			r.dels[reg.Register.ID] = d
		case reg.Revoke != nil:
			r.revokes++
			if d, ok := r.dels[reg.Revoke.ID]; ok {
				d.Revoked = true
			}
		}
	}
	n.ExtraEvents = func(tx chaintest.Tx) []chaintest.Event {
		var m struct {
			Pause *struct{} `json:"pause"`
			Upd   *struct {
				Add []string `json:"add"`
			} `json:"update_admins"`
		}
		if json.Unmarshal(tx.Msg, &m) != nil {
			return nil
		}
		name := map[string]string{r.delAddr: "delegations", r.treasury: "treasury", r.anchor: "anchor"}[tx.Contract]
		switch {
		case m.Pause != nil:
			return []chaintest.Event{{Type: "wasm-glassbox_admin", Attributes: []chaintest.Attribute{{Key: "_contract_address", Value: tx.Contract},
				{Key: "contract", Value: name}, {Key: "action", Value: "pause"}, {Key: "by", Value: tx.Sender}}}}
		case m.Upd != nil:
			return []chaintest.Event{{Type: "wasm-glassbox_admin", Attributes: []chaintest.Attribute{{Key: "_contract_address", Value: tx.Contract},
				{Key: "contract", Value: name}, {Key: "action", Value: "update_admins"}, {Key: "by", Value: tx.Sender}, {Key: "added", Value: "x"}}}}
		}
		return nil
	}

	pol := chain.FundingPolicy{Denom: denom, Min: big.NewInt(1_000_000), TopUp: big.NewInt(5_000_000), DailyBudget: big.NewInt(12_000_000),
		Reserve: big.NewInt(1_000_000), Allowed: []string{r.gateway, r.extra}}
	r.cfg = syncer.Config{CharityDID: r.charity.DID, Interval: time.Minute, DryRun: o.dryRun, DataDir: r.dir, PausedFile: filepath.Join(r.dir, "PAUSED"),
		MaxPerTxCents: 100_000, MaxPerPeriodCents: 1_000_000, Contracts: syncer.Contracts{Delegations: r.delAddr, Treasury: r.treasury, Anchor: r.anchor},
		GatewayAddress: r.gateway, Funding: pol, RecordSigner: r.recSign}
	if o.mutate != nil {
		o.mutate(&r.cfg)
	}
	r.build()
	return r
}

// build (re)creates the Syncer as a restart would: same data directory, same log, same chain.
func (r *rig) build() {
	l, err := chain.OpenLedger(r.dir)
	if err != nil {
		r.t.Fatal(err)
	}
	r.funder = &chain.Funder{Client: r.funderC, Policy: r.cfg.Funding, Ledger: l}
	r.s, err = syncer.New(r.cfg, r.log, r.admin, r.funder)
	if err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) run() error { return r.s.Run(context.Background()) }

func (r *rig) mustRun() syncer.Status {
	r.t.Helper()
	if err := r.run(); err != nil {
		r.t.Fatalf("run: %v", err)
	}
	return r.s.Snapshot()
}

// txs returns the accepted transactions of one kind.
func (r *rig) txs(kind string) []chaintest.Tx {
	var out []chaintest.Tx
	for _, tx := range r.node.Submitted() {
		if tx.Kind == kind {
			out = append(out, tx)
		}
	}
	return out
}

func (r *rig) noProblems() {
	r.t.Helper()
	if p := r.node.Problems(); len(p) != 0 {
		r.t.Fatalf("node found problems: %v", p)
	}
}

type grantOpts struct {
	id       string
	tools    []string
	perTx    float64
	perPer   float64
	period   float64
	expiry   time.Time
	hash     string
	signer   *lib.Signer
	agentDID string
}

func (r *rig) grant(o grantOpts) {
	r.t.Helper()
	if o.tools == nil {
		o.tools = []string{"treasury.pay"}
	}
	if o.perTx == 0 {
		o.perTx = 250
	}
	if o.perPer == 0 {
		o.perPer = 1000
	}
	if o.period == 0 {
		o.period = 604800
	}
	if o.expiry.IsZero() {
		o.expiry = time.Now().Add(48 * time.Hour)
	}
	if o.hash == "" {
		o.hash = "sha256:" + hex.EncodeToString(append([]byte(o.id), make([]byte, 32-len(o.id))...))
	}
	if o.signer == nil {
		o.signer = r.charity
	}
	body := map[string]any{"delegation_id": o.id, "agent": "did:key:zagent", "token_hash": o.hash, "granted_by": "staff_1",
		"caps":   map[string]any{"tools": o.tools, "per_tx_usd": o.perTx, "per_period_usd": o.perPer, "period_secs": o.period},
		"expiry": o.expiry.UTC().Truncate(time.Second).Format(time.RFC3339)}
	r.log.add(r.t, lib.NewRecord("delegation.grant", r.charity.DID, o.id, body), o.signer)
}

func (r *rig) revoke(id string, by *lib.Signer) {
	r.t.Helper()
	if by == nil {
		by = r.charity
	}
	r.log.add(r.t, lib.NewRecord("delegation.revoke", r.charity.DID, id, map[string]any{"delegation_id": id, "token_hash": "sha256:" + hex.EncodeToString(make([]byte, 32)), "revoked_by": "staff_1"}), by)
}

func (r *rig) onChain(id string) *onChainDel {
	r.mu.Lock()
	defer r.mu.Unlock()
	if d, ok := r.dels[id]; ok {
		c := *d
		return &c
	}
	return nil
}

func (r *rig) setOnChain(id string, d *onChainDel) {
	r.mu.Lock()
	r.dels[id] = d
	r.mu.Unlock()
}

func (r *rig) pause() {
	if err := os.WriteFile(r.cfg.PausedFile, []byte("stop"), 0o600); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) unpause() { _ = os.Remove(r.cfg.PausedFile) }

func hasAlert(st syncer.Status, kind, id string) bool {
	for _, a := range st.Alerts {
		if a.Kind == kind && a.ID == id {
			return true
		}
	}
	return false
}

func expiresNanos(t time.Time) string { return strconv.FormatInt(t.UnixNano(), 10) }

var errTest = errors.New("test error")

func newHTTP(t *testing.T, r *rig) string {
	t.Helper()
	srv := httptest.NewServer(r.s.Handler())
	t.Cleanup(srv.Close)
	return srv.URL
}

func get(t *testing.T, url string) string {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 {
		t.Fatalf("%s: %d", url, resp.StatusCode)
	}
	return string(b)
}

func contains(s, sub string) bool { return strings.Contains(s, sub) }
