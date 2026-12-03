package main

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	mrand "math/rand"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"glassbox/lib"
)

// MobileRail runs the asynchronous payout rails. It is one PayoutConnector for the gateway however
// many providers sit behind it: PAYOUT_ROUTES picks the provider for each recipient's phone prefix.
//
// Safety properties, in the order a payout meets them:
//   - the destination is resolved from the case API, never from the agent, and the approval's
//     commitment sha256(salt || recipient || case_id) is recomputed before any money moves;
//   - one payout row per decision (reserve), and one provider request per payout row and attempt
//     (begin, under the row's lock): a request that may have been sent is never sent again, it is
//     looked up by its deterministic reference;
//   - settlement (the payout.sent record, the API's complete) happens only when a status query to the
//     provider says the money moved and the amount it reports is the amount we sent.
type MobileRail struct {
	g         *Gateway
	providers map[string]Provider
	routes    []Route
	fx        *FX
	limits    map[string]Limit
	now       func() time.Time
	mask      []byte // keys the logged hash of a phone number

	pollBase, pollCap, slowEvery, maxAge time.Duration
	notFoundGrace, confirmedGrace        time.Duration
	jitter                               func() float64 // [0,1)

	bg      sync.WaitGroup
	locks   sync.Map // payout id -> *sync.Mutex
	alerted sync.Map // payout id -> time of last alert
}

func NewMobileRail(g *Gateway, provs []Provider, routes []Route, fx *FX, limits map[string]Limit) *MobileRail {
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	m := &MobileRail{g: g, providers: map[string]Provider{}, routes: routes, fx: fx, limits: limits, now: time.Now, mask: key,
		pollBase: 15 * time.Second, pollCap: 5 * time.Minute, slowEvery: time.Hour, maxAge: 24 * time.Hour,
		notFoundGrace: 10 * time.Minute, confirmedGrace: 30 * time.Second, jitter: mrand.Float64}
	for _, p := range provs {
		m.providers[p.Name()] = p
	}
	return m
}

func (m *MobileRail) Rail() string { return "mobile-money" }

// Pay exists to satisfy PayoutConnector; treasury.pay takes the asynchronous path (pay) for this rail.
func (m *MobileRail) Pay(context.Context, PayRequest) (string, error) {
	return "", errors.New("mobile money settles asynchronously")
}

func (m *MobileRail) lock(payoutID string) func() {
	v, _ := m.locks.LoadOrStore(payoutID, &sync.Mutex{})
	mu := v.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

// maskPhone is what logs carry in place of a number: a keyed hash prefix.
func (m *MobileRail) maskPhone(phone string) string {
	h := hmac.New(sha256.New, m.mask)
	h.Write([]byte(phone))
	return hex.EncodeToString(h.Sum(nil))[:12]
}

func (m *MobileRail) logf(format string, args ...any) { log.Printf("payout: "+format, args...) }

// evRow mirrors the API's ProviderEvent.
type evRow struct {
	PayoutID         string  `json:"payout_id"`
	CaseID           string  `json:"case_id"`
	AmountUSD        float64 `json:"amount_usd"`
	Commitment       string  `json:"recipient_commitment"`
	PayoutStatus     string  `json:"payout_status"`
	Attempt          int     `json:"attempt"`
	Provider         string  `json:"provider"`
	WireRef          string  `json:"wire_ref"`
	ProviderRef      string  `json:"provider_ref"`
	State            string  `json:"state"`
	RawStatus        string  `json:"raw_status"`
	AmountLocalMinor int64   `json:"amount_local_minor"`
	Currency         string  `json:"currency"`
	FXRate           string  `json:"fx_rate"`
	PollCount        int     `json:"poll_count"`
	LastPolledAt     *string `json:"last_polled_at"`
	LogIndex         *int64  `json:"log_index"`
	CreatedAt        string  `json:"created_at"`
	UpdatedAt        string  `json:"updated_at"`
}

type mobileRecipient struct {
	Phone           string `json:"phone"`
	Salt            string `json:"salt"`
	RecipientID     string `json:"recipient_id"`
	CommitmentInput string `json:"commitment_input"`
	Name            string `json:"name"`
}

// ---- the payout path (treasury.pay) ----

func refusal(code int, format string, args ...any) error {
	return toolError{fmt.Sprintf(format, args...), code}
}

// pay starts one payout. It returns "pending" as soon as the provider has accepted the order; the
// settlement worker or a webhook finishes it.
func (m *MobileRail) pay(ctx context.Context, ap lib.Approval, delegationID string) (any, error) {
	return m.payWith(ctx, ap, delegationID, 0, 0)
}

// payWith is pay with the delegation's rolling cap, which the API enforces under its lock when it reserves the
// payout (zero: no cap to enforce there).
func (m *MobileRail) payWith(ctx context.Context, ap lib.Approval, delegationID string, periodCapCents, periodSecs int64) (any, error) {
	g := m.g
	if g.isPaused() {
		return nil, refusal(http.StatusServiceUnavailable, "payouts are paused")
	}
	caseID := ap.CaseID
	// 1. Where the money goes, from the case API. Nothing here came from the agent.
	var rec mobileRecipient
	var prov Provider
	var route Route
	var minor int64
	var rate, asOf string
	simulated := false
	if sp, ok := m.simulatedOnly(); ok {
		prov, simulated = sp, true
		route = Route{Provider: sp.Name(), Currency: "USD"}
		minor = lib.Cents(ap.AmountUSD)
	} else {
		if err := g.get(ctx, "/internal/payouts/mobile-recipient?case_id="+url.QueryEscape(caseID), &rec); err != nil {
			var te toolError
			if errors.As(err, &te) && te.status == http.StatusNotFound {
				return nil, refusal(http.StatusUnprocessableEntity, "payout refused: this case has no mobile recipient to pay")
			}
			return nil, refusal(http.StatusBadGateway, "payout refused: the recipient could not be looked up")
		}
		salt, err := base64.StdEncoding.DecodeString(rec.Salt)
		input := firstNonEmpty(rec.CommitmentInput, rec.RecipientID)
		if err != nil || len(salt) == 0 || input == "" {
			return nil, refusal(http.StatusBadGateway, "payout refused: the case API sent an unreadable recipient")
		}
		if lib.SHA256Hex(append(append(append([]byte{}, salt...), input...), caseID...)) != ap.RecipientCommitment {
			return nil, refusal(http.StatusUnprocessableEntity, "payout refused: the recipient on file does not match the approval's recipient commitment")
		}
		if !e164.MatchString(rec.Phone) {
			return nil, refusal(http.StatusUnprocessableEntity, "payout refused: the recipient's phone number is not a valid E.164 number")
		}
		var ok bool
		if route, ok = routeFor(m.routes, rec.Phone); !ok {
			return nil, refusal(http.StatusUnprocessableEntity, "payout refused: no payout route is configured for this recipient's country prefix")
		}
		if prov, ok = m.providers[route.Provider]; !ok {
			return nil, refusal(http.StatusUnprocessableEntity, "payout refused: the route's provider is not enabled")
		}
		if err := prov.Supports(route, rec.Phone); err != nil {
			return nil, refusal(http.StatusUnprocessableEntity, "payout refused: %v", err)
		}
		minor, rate, asOf, err = m.fx.Convert(lib.Cents(ap.AmountUSD), route.Currency, prov.Step(route.Currency), m.now())
		if err != nil {
			return nil, refusal(http.StatusUnprocessableEntity, "payout refused: %v", err)
		}
		if err := checkLimit(m.limits, prov.Name(), route.Currency, minor); err != nil {
			return nil, refusal(http.StatusUnprocessableEntity, "payout refused: %v", err)
		}
	}
	// 2. The one payout row for this decision (the API enforces the daily cap in the same step).
	var res struct {
		PayoutID string  `json:"payout_id"`
		Status   string  `json:"status"`
		Existing bool    `json:"existing"`
		TxRef    *string `json:"tx_ref"`
	}
	if err := g.post(ctx, "/internal/payouts/reserve", map[string]any{"case_id": caseID, "idempotency_key": "pay:" + caseID, "rail": prov.Name(), "daily_cap_cents": g.dailyCapCents,
		"period_cap_cents": periodCapCents, "period_secs": periodSecs}, &res); err != nil {
		var te toolError
		if errors.As(err, &te) && te.status == http.StatusConflict {
			return nil, refusal(http.StatusConflict, "payout refused: %s", scrub(strings.TrimPrefix(te.msg, "api /internal/payouts/reserve: ")))
		}
		return nil, err
	}
	if res.Status == "sent" && res.TxRef != nil {
		return map[string]any{"status": "sent", "tx_ref": *res.TxRef, "case_id": caseID, "already_paid": true}, nil
	}
	unlock := m.lock(res.PayoutID)
	defer unlock()
	// 3. The one provider request for this row and attempt.
	var begin struct {
		Existing bool  `json:"existing"`
		Event    evRow `json:"event"`
	}
	if err := g.post(ctx, "/internal/payouts/"+res.PayoutID+"/provider/begin", map[string]any{"provider": prov.Name(),
		"amount_local_minor": minor, "currency": route.Currency, "fx_rate": rate, "fx_as_of": asOf}, &begin); err != nil {
		// Nothing has been sent to any provider (that happens only after begin), so the payout is
		// freed to be armed again. Left alone it would stay pending with no attempt for the
		// reconciler to find, and the case could never be paid.
		m.completeFailed(ctx, res.PayoutID, "could not record the provider request")
		return nil, err
	}
	ev := begin.Event
	if begin.Existing {
		// Never send a second request: an earlier one is open (or confirmed and waiting to settle).
		if ev.State == StConfirmed {
			m.settle(ctx, ev)
		}
		return map[string]any{"status": "pending", "case_id": caseID, "payout_id": res.PayoutID, "provider": prov.Name(), "already_in_flight": true}, nil
	}
	wire := prov.WireRef(res.PayoutID, ev.Attempt)
	if _, err := m.update(ctx, ev, map[string]any{"state": StInitiated, "wire_ref": wire}); err != nil {
		m.failAttempt(ctx, ev, "internal error before sending")
		return nil, refusal(http.StatusBadGateway, "payout failed: could not record the provider request")
	}
	// 4. Last checks before the provider is contacted.
	if g.isPaused() {
		m.failAttempt(ctx, ev, "payouts are paused")
		return nil, refusal(http.StatusServiceUnavailable, "payouts are paused")
	}
	if g.dailyCapCents > 0 {
		var dt struct {
			Total int64 `json:"total_cents"`
		}
		if err := g.get(ctx, "/internal/payouts/daily-total?exclude="+url.QueryEscape(res.PayoutID), &dt); err != nil || dt.Total+lib.Cents(ap.AmountUSD) > g.dailyCapCents {
			m.failAttempt(ctx, ev, "the daily payout cap would be exceeded")
			return nil, refusal(http.StatusConflict, "payout refused: the daily payout cap would be exceeded")
		}
	}
	// 5. Send. The phone number exists only in this Order.
	order := Order{PayoutID: res.PayoutID, Attempt: ev.Attempt, WireRef: wire, Phone: rec.Phone, Name: rec.Name, AmountMinor: minor, Currency: route.Currency, Network: route.Network, Prefix: route.Prefix}
	if simulated {
		order.Phone = ""
	}
	m.logf("submit %s attempt %d via %s, %s %s, recipient %s", res.PayoutID, ev.Attempt, prov.Name(), major(minor, route.Currency), route.Currency, m.maskPhone(rec.Phone))
	// The provider has been (or may have been) asked, and what it answered must be recorded even if
	// the caller has given up waiting: the rest of this call no longer depends on the request.
	ctx = context.WithoutCancel(ctx)
	sub := prov.Submit(ctx, order)
	order.Phone, rec.Phone = "", ""
	switch sub.State {
	case StFailed:
		reason := scrub(firstNonEmpty(sub.Reason, "the provider refused the request"))
		if _, err := m.update(ctx, ev, map[string]any{"state": StFailed, "reason": reason, "raw_status": sub.RawStatus}); err != nil {
			return nil, err
		}
		m.completeFailed(ctx, res.PayoutID, reason)
		return nil, refusal(http.StatusBadGateway, "payout failed: %s", reason)
	case StPending:
		_, _ = m.update(ctx, ev, map[string]any{"state": StPending, "provider_ref": sub.ProviderRef, "raw_status": sub.RawStatus})
	default:
		// Timeout or an ambiguous answer: the request may have been accepted. Not retried; the
		// settlement worker asks the provider.
		_, _ = m.update(ctx, ev, map[string]any{"state": StUnknown, "raw_status": sub.RawStatus, "reason": scrub(sub.Reason)})
		return map[string]any{"status": "pending", "case_id": caseID, "payout_id": res.PayoutID, "provider": prov.Name(), "outcome": "unknown"}, nil
	}
	return map[string]any{"status": "pending", "case_id": caseID, "payout_id": res.PayoutID, "provider": prov.Name()}, nil
}

// simulatedOnly: when the only enabled provider is the simulator, there is no recipient to resolve.
func (m *MobileRail) simulatedOnly() (Provider, bool) {
	if len(m.providers) == 1 {
		for _, p := range m.providers {
			if p.Name() == "simulated-async" {
				return p, true
			}
		}
	}
	return nil, false
}

func (m *MobileRail) update(ctx context.Context, ev evRow, fields map[string]any) (changed bool, err error) {
	fields["attempt"] = ev.Attempt
	var out struct {
		Changed bool  `json:"changed"`
		Event   evRow `json:"event"`
	}
	if err := m.g.post(ctx, "/internal/payouts/"+ev.PayoutID+"/provider/update", fields, &out); err != nil {
		return false, err
	}
	return out.Changed, nil
}

// completeFailed records a payout as failed. It retries: a lost completion leaves the row pending
// with a failed attempt, which nothing else resolves.
func (m *MobileRail) completeFailed(ctx context.Context, payoutID, reason string) {
	var err error
	for i, wait := 0, 250*time.Millisecond; i < 4; i, wait = i+1, wait*2 {
		if err = m.g.post(context.WithoutCancel(ctx), "/internal/payouts/"+payoutID+"/complete", map[string]any{"status": "failed", "reason": reason}, nil); err == nil {
			return
		}
		time.Sleep(wait)
	}
	m.logf("ALERT: could not mark payout %s failed after 4 tries, it stays pending: %v", payoutID, err)
}

// failAttempt ends an attempt that never reached the provider, and frees the payout to be armed again.
func (m *MobileRail) failAttempt(ctx context.Context, ev evRow, reason string) {
	if _, err := m.update(context.WithoutCancel(ctx), ev, map[string]any{"state": StFailed, "reason": reason}); err != nil {
		m.logf("could not fail attempt %s/%d: %v", ev.PayoutID, ev.Attempt, err)
	}
	m.completeFailed(ctx, ev.PayoutID, reason)
}

// ---- settlement ----

func (m *MobileRail) alert(ev evRow, msg string) {
	if t, ok := m.alerted.Load(ev.PayoutID); ok && m.now().Sub(t.(time.Time)) < 10*time.Minute {
		return
	}
	m.alerted.Store(ev.PayoutID, m.now())
	log.Printf("ALERT payout %s (%s, attempt %d, state %s): %s", ev.PayoutID, ev.Provider, ev.Attempt, ev.State, msg)
}

// settle records a confirmed payout: the payout.sent record (once, even across a restart: the log
// index is kept on the provider request) and the API's complete. Safe to call again.
func (m *MobileRail) settle(ctx context.Context, ev evRow) {
	g := m.g
	ref := firstNonEmpty(ev.ProviderRef, ev.WireRef)
	logIndex := ev.LogIndex
	if logIndex == nil {
		fxRate := ev.FXRate
		rec := lib.NewRecord("payout.sent", g.charityDID(), ev.CaseID, payoutSentBodyMobile(ev.CaseID, ev.AmountUSD, "mobile-money", ref, ev.Commitment, ev.Provider, ev.Currency, ev.AmountLocalMinor, fxRate))
		if g.payer == nil {
			m.logf("payout %s confirmed (%s) but the gateway has no payout signer", ev.PayoutID, ref)
		} else if err := rec.Sign(g.payer); err != nil {
			m.logf("payout %s confirmed (%s) but payout.sent could not be signed: %v", ev.PayoutID, ref, err)
		} else if ar, err := g.ledger.Append(ctx, rec); err != nil {
			m.logf("payout %s confirmed (%s) but payout.sent could not be appended: %v", ev.PayoutID, ref, err)
		} else {
			i := int64(ar.Index)
			logIndex = &i
			if _, err := m.update(ctx, ev, map[string]any{"state": StConfirmed, "log_index": i}); err != nil {
				m.logf("payout %s: could not store the payout.sent index: %v", ev.PayoutID, err)
			}
		}
	}
	if err := g.post(ctx, "/internal/payouts/"+ev.PayoutID+"/complete", map[string]any{"status": "sent", "tx_ref": ref, "log_index": logIndex}, nil); err != nil {
		m.logf("could not complete payout %s: %v", ev.PayoutID, err)
	}
}

// apply folds a provider's status answer into the persisted state and settles when it is final.
func (m *MobileRail) apply(ctx context.Context, p Provider, ev evRow, res StatusResult) {
	age := m.now().Sub(parseTime(ev.CreatedAt))
	switch res.State {
	case StConfirmed:
		if (res.HasAmount && res.AmountMinor != ev.AmountLocalMinor) || (res.Currency != "" && !strings.EqualFold(res.Currency, ev.Currency)) {
			// The provider reports a different amount or currency from the one we sent. Do not settle.
			_, _ = m.update(ctx, ev, map[string]any{"state": StUnknown, "raw_status": "amount_mismatch", "polled": true})
			m.alert(ev, "the provider's confirmation does not match the amount sent; not settled")
			return
		}
		changed, err := m.update(ctx, ev, map[string]any{"state": StConfirmed, "provider_ref": res.ProviderRef, "raw_status": res.RawStatus, "polled": true})
		if err != nil {
			m.logf("payout %s: %v", ev.PayoutID, err)
			return
		}
		if changed {
			ev.State, ev.ProviderRef = StConfirmed, firstNonEmpty(res.ProviderRef, ev.ProviderRef)
			m.settle(ctx, ev)
		}
	case StFailed:
		reason := scrub(firstNonEmpty(res.Reason, "the provider reports the payment failed"))
		changed, err := m.update(ctx, ev, map[string]any{"state": StFailed, "reason": reason, "raw_status": res.RawStatus, "polled": true})
		if err != nil {
			m.logf("payout %s: %v", ev.PayoutID, err)
			return
		}
		if changed {
			m.completeFailed(ctx, ev.PayoutID, reason)
		}
	case StNotFound:
		if p.NotFoundIsFinal() && (ev.State == StInitiated || ev.State == StUnknown) && age >= m.notFoundGrace {
			reason := "the provider has no record of the request, so no money moved"
			if changed, err := m.update(ctx, ev, map[string]any{"state": StFailed, "reason": reason, "raw_status": "not_found", "polled": true}); err == nil && changed {
				m.completeFailed(ctx, ev.PayoutID, reason)
			}
			return
		}
		_, _ = m.update(ctx, ev, map[string]any{"state": keepOpen(ev.State), "raw_status": "not_found", "polled": true})
	case StPending:
		_, _ = m.update(ctx, ev, map[string]any{"state": StPending, "provider_ref": res.ProviderRef, "raw_status": res.RawStatus, "polled": true})
	default:
		_, _ = m.update(ctx, ev, map[string]any{"state": StUnknown, "raw_status": res.RawStatus, "polled": true})
	}
	if age > m.maxAge {
		m.alert(ev, fmt.Sprintf("still unresolved after %s; polling continues at a slow rate", age.Round(time.Minute)))
	}
}

// keepOpen keeps a request's state when a lookup says nothing new (initiated stays initiated).
func keepOpen(s string) string {
	if s == StInitiated || s == StPending || s == StUnknown {
		return s
	}
	return StUnknown
}

func parseTime(s string) time.Time {
	t, _ := time.Parse(time.RFC3339Nano, s)
	return t
}

// resolve asks the provider about one request and applies the answer.
func (m *MobileRail) resolve(ctx context.Context, ev evRow) {
	p, ok := m.providers[ev.Provider]
	if !ok {
		m.logf("payout %s: provider %q is not enabled; cannot resolve", ev.PayoutID, ev.Provider)
		return
	}
	unlock := m.lock(ev.PayoutID)
	defer unlock()
	if ev.PayoutStatus == "sent" {
		return // already settled
	}
	if ev.State == StConfirmed {
		m.settle(ctx, ev)
		return
	}
	wire := firstNonEmpty(ev.WireRef, p.WireRef(ev.PayoutID, ev.Attempt))
	res := p.Status(ctx, StatusQuery{PayoutID: ev.PayoutID, Attempt: ev.Attempt, WireRef: wire, ProviderRef: ev.ProviderRef, AmountMinor: ev.AmountLocalMinor, Currency: ev.Currency})
	m.apply(ctx, p, ev, res)
}

// due reports whether the settlement worker should look at this request now: exponential backoff
// with jitter, and a slow fixed rate once the request is older than maxAge.
func (m *MobileRail) due(ev evRow) bool {
	now := m.now()
	created := parseTime(ev.CreatedAt)
	last := created
	if ev.LastPolledAt != nil {
		last = parseTime(*ev.LastPolledAt)
	}
	if ev.State == StConfirmed {
		return now.Sub(parseTime(ev.UpdatedAt)) >= m.confirmedGrace
	}
	var wait time.Duration
	if now.Sub(created) > m.maxAge {
		wait = m.slowEvery
	} else {
		n := math.Min(float64(ev.PollCount), 20)
		wait = time.Duration(math.Min(float64(m.pollBase)*math.Pow(2, n), float64(m.pollCap)))
	}
	wait = time.Duration(float64(wait) * (0.8 + 0.4*m.jitter()))
	return now.Sub(last) >= wait
}

// ReconcileOnce resolves every open request that is due and returns how many it looked at.
func (m *MobileRail) ReconcileOnce(ctx context.Context) int {
	var open []evRow
	if err := m.g.get(ctx, "/internal/payouts/provider-open", &open); err != nil {
		m.logf("settlement worker: could not list open payouts: %v", err)
		return 0
	}
	n := 0
	for _, ev := range open {
		if !m.due(ev) {
			continue
		}
		n++
		m.resolve(ctx, ev)
	}
	return n
}

// Run is the settlement worker. Its state lives in the API, so a restart loses nothing.
func (m *MobileRail) Run(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			m.ReconcileOnce(ctx)
		}
	}
}

// Wait blocks until background webhook work has finished (tests).
func (m *MobileRail) Wait() { m.bg.Wait() }

// ---- webhooks ----

// Mount registers every provider's webhook paths.
func (m *MobileRail) Mount(mux *http.ServeMux) {
	for _, name := range sortedKeys(m.providers) {
		p := m.providers[name]
		for pattern, kind := range p.WebhookPaths() {
			mux.HandleFunc(pattern, m.webhook(p, kind))
		}
	}
}

func (m *MobileRail) webhook(p Provider, kind string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 64<<10))
		if err != nil {
			http.Error(w, "too large", http.StatusRequestEntityTooLarge)
			return
		}
		hint, err := p.Webhook(kind, r, body)
		if err != nil {
			// Forged or unauthenticated: nothing happens. The status says so without saying why.
			m.logf("%s webhook refused", p.Name())
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ResultCode":0,"ResultDesc":"Accepted"}`))
		if hint.WireRef == "" && hint.ProviderRef == "" {
			return
		}
		m.bg.Add(1)
		go func() {
			defer m.bg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()
			m.handleHint(ctx, p, hint)
		}()
	}
}

// handleHint finds the request a webhook is about and, whatever the webhook claimed, asks the
// provider what happened. Unknown references are ignored.
func (m *MobileRail) handleHint(ctx context.Context, p Provider, h Hint) {
	q := url.Values{"provider": {p.Name()}}
	if h.WireRef != "" {
		q.Set("wire_ref", h.WireRef)
	}
	if h.ProviderRef != "" {
		q.Set("provider_ref", h.ProviderRef)
	}
	var ev evRow
	if err := m.g.get(ctx, "/internal/payouts/provider-lookup?"+q.Encode(), &ev); err != nil {
		return
	}
	if h.Result != nil && ev.State != StConfirmed && ev.State != StFailed {
		unlock := m.lock(ev.PayoutID)
		defer unlock()
		m.apply(ctx, p, ev, *h.Result)
		return
	}
	m.resolve(ctx, ev)
}

// ---- kill switch ----

// isPaused is true while the PAYOUT_PAUSED_FILE exists. Checked before every provider request.
func (g *Gateway) isPaused() bool {
	if g.pausedFile == "" {
		return false
	}
	_, err := os.Stat(g.pausedFile)
	// Paused if the file exists, and also if it cannot be told (a permission error, a broken mount): a kill
	// switch that fails open is no kill switch. Only "there is no such file" means not paused.
	return err == nil || !errors.Is(err, os.ErrNotExist)
}

func payoutSentBodyMobile(caseID string, amountUSD float64, rail, ref, commitment, provider, currency string, localMinor int64, fxRate string) map[string]any {
	b := payoutSentBody(caseID, amountUSD, rail, ref, commitment)
	b["provider"], b["currency"], b["local_amount_minor"] = provider, currency, localMinor
	if fxRate != "" {
		b["fx_rate"] = fxRate
	}
	return b
}

var _ = json.Marshal
