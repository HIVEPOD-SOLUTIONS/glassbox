package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"glassbox/lib"
)

// mobAPI plays the case API for the asynchronous rails: it implements the endpoints of
// services/api/mobile.go with the same state machine, and falls back to fakeAPI for everything else
// (the charity key, the log, agent actions).
type mobAPI struct {
	*fakeAPI
	mu2        sync.Mutex
	rcpt       map[string]mobileRecipient // by case
	rows       map[string]*mrow           // by payout id
	byCase     map[string]string
	capCents   int64
	completes  []map[string]any
	reserveReq []map[string]any
	logIndex   int64
	clock      func() time.Time
	beginFail  bool // answer provider/begin with a server error (the API briefly unavailable)
}

type mrow struct {
	id, caseID, status, txRef string
	usd                       float64
	commitment                string
	events                    []*evRow
}

func newMobAPI(f *fakeAPI) *mobAPI {
	return &mobAPI{fakeAPI: f, rcpt: map[string]mobileRecipient{}, rows: map[string]*mrow{}, byCase: map[string]string{}}
}

var legalMove = map[string]map[string]bool{
	"initiated": {"initiated": true, "pending": true, "failed": true, "unknown": true, "confirmed": true},
	"pending":   {"pending": true, "confirmed": true, "failed": true, "unknown": true},
	"unknown":   {"unknown": true, "pending": true, "confirmed": true, "failed": true},
	"confirmed": {"confirmed": true},
	"failed":    {"failed": true},
}

func (a *mobAPI) view(r *mrow, e *evRow) evRow {
	c := *e
	c.CaseID, c.AmountUSD, c.Commitment, c.PayoutStatus = r.caseID, r.usd, r.commitment, r.status
	return c
}

func (a *mobAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Path
	owned := strings.HasPrefix(p, "/internal/payouts/") && !strings.HasPrefix(p, "/internal/payouts/chain-recipient")
	if !owned {
		a.fakeAPI.ServeHTTP(w, r)
		return
	}
	a.mu2.Lock()
	defer a.mu2.Unlock()
	var in map[string]any
	if r.Method == http.MethodPost {
		json.NewDecoder(r.Body).Decode(&in)
	}
	str := func(k string) string { s, _ := in[k].(string); return s }
	num := func(k string) int64 { f, _ := in[k].(float64); return int64(f) }
	sendErr := func(code int, msg string) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		json.NewEncoder(w).Encode(map[string]string{"error": msg})
	}
	total := func(exclude string) int64 {
		var t int64
		for id, row := range a.rows {
			if id != exclude && (row.status == "pending" || row.status == "sent") {
				t += lib.Cents(row.usd)
			}
		}
		return t
	}
	rest := strings.TrimPrefix(p, "/internal/payouts/")
	switch {
	case rest == "mobile-recipient":
		c := r.URL.Query().Get("case_id")
		rc, ok := a.rcpt[c]
		if !ok || a.fakeAPI.payouts[c] == "sent" {
			sendErr(404, "no mobile recipient for this case")
			return
		}
		lib.WriteJSON(w, 200, rc)
	case rest == "reserve":
		a.reserveReq = append(a.reserveReq, in)
		c := str("case_id")
		ap, ok := a.fakeAPI.approvals[c]
		if !ok {
			sendErr(404, "no approval")
			return
		}
		if id, ok := a.byCase[c]; ok {
			row := a.rows[id]
			if row.status == "failed" {
				if cp := int64(in["daily_cap_cents"].(float64)); cp > 0 && total(id)+lib.Cents(row.usd) > cp {
					sendErr(409, "the daily payout cap would be exceeded")
					return
				}
				row.status = "pending"
				lib.WriteJSON(w, 200, map[string]any{"payout_id": id, "status": "pending", "existing": false})
				return
			}
			var tx *string
			if row.txRef != "" {
				tx = &row.txRef
			}
			lib.WriteJSON(w, 200, map[string]any{"payout_id": id, "status": row.status, "existing": true, "tx_ref": tx})
			return
		}
		if cp, _ := in["daily_cap_cents"].(float64); cp > 0 && total("")+lib.Cents(ap.AmountUSD) > int64(cp) {
			sendErr(409, "the daily payout cap would be exceeded")
			return
		}
		id := "pay_" + c
		a.rows[id] = &mrow{id: id, caseID: c, status: "pending", usd: ap.AmountUSD, commitment: ap.RecipientCommitment}
		a.byCase[c] = id
		lib.WriteJSON(w, 200, map[string]any{"payout_id": id, "status": "pending", "existing": false})
	case rest == "provider-open":
		out := []evRow{}
		for _, row := range a.rows {
			for _, e := range row.events {
				if row.status == "pending" && e.State != "failed" {
					out = append(out, a.view(row, e))
				}
			}
		}
		lib.WriteJSON(w, 200, out)
	case rest == "provider-lookup":
		q := r.URL.Query()
		for _, row := range a.rows {
			for _, e := range row.events {
				if e.Provider == q.Get("provider") && ((q.Get("wire_ref") != "" && e.WireRef == q.Get("wire_ref")) || (q.Get("provider_ref") != "" && e.ProviderRef == q.Get("provider_ref"))) {
					lib.WriteJSON(w, 200, a.view(row, e))
					return
				}
			}
		}
		sendErr(404, "unknown reference")
	case rest == "daily-total":
		lib.WriteJSON(w, 200, map[string]int64{"total_cents": total(r.URL.Query().Get("exclude"))})
	case strings.HasSuffix(rest, "/provider/begin"):
		row := a.rows[strings.TrimSuffix(rest, "/provider/begin")]
		if a.beginFail {
			sendErr(500, "temporarily unavailable")
			return
		}
		if row == nil || row.status != "pending" {
			sendErr(409, "payout is not pending")
			return
		}
		if n := len(row.events); n > 0 && row.events[n-1].State != "failed" {
			lib.WriteJSON(w, 200, map[string]any{"existing": true, "event": a.view(row, row.events[n-1])})
			return
		}
		e := &evRow{PayoutID: row.id, Attempt: len(row.events) + 1, Provider: str("provider"), State: "initiated", AmountLocalMinor: num("amount_local_minor"),
			Currency: str("currency"), FXRate: str("fx_rate"), CreatedAt: a.clock().UTC().Format(time.RFC3339Nano), UpdatedAt: a.clock().UTC().Format(time.RFC3339Nano)}
		row.events = append(row.events, e)
		lib.WriteJSON(w, 200, map[string]any{"existing": false, "event": a.view(row, e)})
	case strings.HasSuffix(rest, "/provider/update"):
		row := a.rows[strings.TrimSuffix(rest, "/provider/update")]
		if row == nil {
			sendErr(404, "no such payout")
			return
		}
		var e *evRow
		for _, x := range row.events {
			if int64(x.Attempt) == num("attempt") {
				e = x
			}
		}
		if e == nil {
			sendErr(404, "no such provider request")
			return
		}
		next, changed := str("state"), false
		terminal := e.State == "confirmed" || e.State == "failed"
		if !legalMove[e.State][next] {
			if !terminal {
				sendErr(409, "bad transition")
				return
			}
			next = e.State
		}
		changed = next != e.State
		e.State = next
		if !terminal {
			if v, ok := in["wire_ref"].(string); ok {
				e.WireRef = v
			}
			if v, ok := in["provider_ref"].(string); ok && v != "" {
				e.ProviderRef = v
			}
			if v, ok := in["raw_status"].(string); ok {
				e.RawStatus = v
			}
		}
		if v, ok := in["log_index"].(float64); ok {
			i := int64(v)
			e.LogIndex = &i
		}
		if b, _ := in["polled"].(bool); b {
			e.PollCount++
			t := a.clock().UTC().Format(time.RFC3339Nano)
			e.LastPolledAt = &t
		}
		e.UpdatedAt = a.clock().UTC().Format(time.RFC3339Nano)
		lib.WriteJSON(w, 200, map[string]any{"changed": changed, "event": a.view(row, e)})
	case strings.HasSuffix(rest, "/complete"):
		row := a.rows[strings.TrimSuffix(rest, "/complete")]
		if row == nil {
			sendErr(404, "no such payout")
			return
		}
		a.completes = append(a.completes, in)
		if row.status != "sent" {
			row.status = str("status")
			if row.status == "sent" {
				row.txRef = str("tx_ref")
				a.fakeAPI.payouts[row.caseID] = "sent"
			}
		}
		lib.WriteJSON(w, 200, map[string]string{"status": row.status})
	default:
		sendErr(404, "not found")
	}
}

func (a *mobAPI) row(caseID string) *mrow {
	a.mu2.Lock()
	defer a.mu2.Unlock()
	return a.rows[a.byCase[caseID]]
}

func (a *mobAPI) status(caseID string) string {
	if r := a.row(caseID); r != nil {
		a.mu2.Lock()
		defer a.mu2.Unlock()
		return r.status
	}
	return ""
}

func (a *mobAPI) lastEvent(caseID string) evRow {
	r := a.row(caseID)
	a.mu2.Lock()
	defer a.mu2.Unlock()
	return *r.events[len(r.events)-1]
}

func (a *mobAPI) eventCount(caseID string) int {
	r := a.row(caseID)
	if r == nil {
		return 0
	}
	a.mu2.Lock()
	defer a.mu2.Unlock()
	return len(r.events)
}

func (a *mobAPI) payoutSent() int {
	n := 0
	a.fakeAPI.mu.Lock()
	defer a.fakeAPI.mu.Unlock()
	for _, rec := range a.fakeAPI.log {
		if rec.Type == "payout.sent" {
			n++
		}
	}
	return n
}

func (a *mobAPI) sentBodies() []map[string]any {
	a.fakeAPI.mu.Lock()
	defer a.fakeAPI.mu.Unlock()
	var out []map[string]any
	for _, rec := range a.fakeAPI.log {
		if rec.Type == "payout.sent" {
			out = append(out, rec.Body)
		}
	}
	return out
}

// ---- the rig ----

const testPhone = "+254712345678"

type logBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *logBuf) Write(p []byte) (int, error) { l.mu.Lock(); defer l.mu.Unlock(); return l.b.Write(p) }
func (l *logBuf) String() string              { l.mu.Lock(); defer l.mu.Unlock(); return l.b.String() }

type mrig struct {
	t    *testing.T
	api  *mobAPI
	g    *Gateway
	mr   *MobileRail
	gw   *httptest.Server
	mux  *http.ServeMux
	now  time.Time
	mu   sync.Mutex
	logs *logBuf
	salt []byte
}

func (r *mrig) clock() time.Time { r.mu.Lock(); defer r.mu.Unlock(); return r.now }
func (r *mrig) advance(d time.Duration) {
	r.mu.Lock()
	r.now = r.now.Add(d)
	r.mu.Unlock()
}

// newMRig builds a gateway whose mobile rail uses the providers mk makes once the gateway's own
// URL is known (callbacks must point at it).
func newMRig(t *testing.T, routes []Route, fx *FX, limits map[string]Limit, mk func(gwURL string, now func() time.Time) []Provider) *mrig {
	t.Helper()
	base := &fakeAPI{recipients: map[string]chainRec{}, charity: lib.DevSigner("charity"), rules: lib.DevSigner("rules"), approvals: map[string]lib.Approval{},
		delegations: map[string]*delState{}, verified: map[string]bool{}, payouts: map[string]string{}}
	api := newMobAPI(base)
	api.clock = time.Now
	as := httptest.NewServer(api)
	t.Cleanup(as.Close)
	r := &mrig{t: t, api: api, now: time.Now(), logs: &logBuf{}, salt: []byte("salty-salt-1234567890")}
	api.clock = r.clock
	log.SetOutput(r.logs)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	g := &Gateway{signer: lib.DevSigner("gateway"), payer: lib.DevSigner("payout"), ledger: lib.NewLogClient(as.URL, ""), apiURL: as.URL, httpc: http.DefaultClient,
		now: r.clock, revoked: map[string]time.Time{}, revokeTTL: time.Second, charity: base.charity.DID}
	r.g = g
	r.mux = http.NewServeMux()
	r.gw = httptest.NewServer(r.mux)
	t.Cleanup(r.gw.Close)
	provs := mk(r.gw.URL, r.clock)
	r.mr = NewMobileRail(g, provs, routes, fx, limits)
	r.mr.now = r.clock
	r.mr.jitter = func() float64 { return 0.5 }
	r.mr.notFoundGrace = 10 * time.Minute
	r.mr.confirmedGrace = 0
	r.mr.Mount(r.mux)
	return r
}

// newCase registers a recipient and a signed approval for usd and returns the approval.
func (r *mrig) newCase(caseID string, usd float64, phone string) lib.Approval {
	r.t.Helper()
	rid := "rcp_" + caseID
	com := lib.SHA256Hex(append(append(append([]byte{}, r.salt...), rid...), caseID...))
	r.api.mu2.Lock()
	r.api.rcpt[caseID] = mobileRecipient{Phone: phone, Salt: base64.StdEncoding.EncodeToString(r.salt), RecipientID: rid, CommitmentInput: rid, Name: "Test Person"}
	r.api.mu2.Unlock()
	ap := lib.Approval{CaseID: caseID, AmountUSD: usd, RecipientCommitment: com, DecisionLeaf: "sha256:" + strings.Repeat("a", 64), Expires: r.clock().Add(time.Hour).UTC().Format(time.RFC3339)}
	if err := ap.Sign(r.api.fakeAPI.rules); err != nil {
		r.t.Fatal(err)
	}
	r.api.fakeAPI.mu.Lock()
	r.api.fakeAPI.approvals[caseID] = ap
	r.api.fakeAPI.verified[caseID] = true
	r.api.fakeAPI.mu.Unlock()
	return ap
}

func (r *mrig) pay(ap lib.Approval) (map[string]any, error) {
	r.t.Helper()
	out, err := r.mr.pay(context.Background(), ap, "dlg_1")
	if err != nil {
		return nil, err
	}
	return out.(map[string]any), nil
}

func (r *mrig) post(path string, hdr map[string]string, body []byte) int {
	r.t.Helper()
	req, _ := http.NewRequest("POST", r.gw.URL+path, bytes.NewReader(body))
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		r.t.Fatal(err)
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	r.mr.Wait()
	return resp.StatusCode
}

// reconcile runs the settlement worker once after advancing the clock past any backoff.
func (r *mrig) reconcile() int {
	r.advance(2 * time.Minute)
	n := r.mr.ReconcileOnce(context.Background())
	r.mr.Wait()
	return n
}

func fxKES() *FX {
	fx, err := parseFX(`{"KES":"129.50","GHS":"15.25","UGX":"3700"}`, time.Now().UTC().Format(time.RFC3339), "24")
	if err != nil {
		panic(err)
	}
	return fx
}

func limitsFor(provider, cur, min, max string) map[string]Limit {
	l, err := parseLimits(fmt.Sprintf(`{"%s:%s":{"min":"%s","max":"%s"}}`, provider, cur, min, max))
	if err != nil {
		panic(err)
	}
	return l
}

func jsonBody(v any) []byte { b, _ := json.Marshal(v); return b }

var _ = url.QueryEscape

func context_() context.Context { return context.Background() }

// reserveForTest creates the payout row for a case the way the API's reserve does (caller holds mu2).
func (a *mobAPI) reserveForTest(caseID string) {
	ap := a.fakeAPI.approvals[caseID]
	id := "pay_" + caseID
	a.rows[id] = &mrow{id: id, caseID: caseID, status: "pending", usd: ap.AmountUSD, commitment: ap.RecipientCommitment}
	a.byCase[caseID] = id
}

// newMobileRailLike is a new process: a fresh MobileRail and provider over the same API and the same provider.
func newMobileRailLike(r *mrig, f fakeProv) *MobileRail {
	m := NewMobileRail(r.g, []Provider{f.newProvider(r.gw.URL, r.clock)}, r.mr.routes, r.mr.fx, r.mr.limits)
	m.now, m.jitter, m.notFoundGrace, m.confirmedGrace = r.clock, r.mr.jitter, r.mr.notFoundGrace, 0
	return m
}
