package main

// The endpoints of ramp.go: what a donor asks for (a quote, a top-up, a cash-out, their orders) and what an admin sets up (the reserve wallet,
// the float, a pause). A donor's cash-out is approved with the account's passkey like any payment; a top-up moves no money out of the donor's
// wallet, so it needs only the session.

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"
	"github.com/jackc/pgx/v5"

	"glassbox/lib"
)

func (a *App) rampGuard(w http.ResponseWriter) error {
	if !a.rampOn() {
		return fail(http.StatusNotFound, "converting mobile money and MEC is not enabled on this server")
	}
	return nil
}

// rampConfig is GET /v1/ramp/config: what the page may offer. Public; it holds no secret.
func (a *App) rampConfig(w http.ResponseWriter, r *http.Request) error {
	if !a.rampOn() {
		lib.WriteJSON(w, http.StatusOK, map[string]any{"enabled": false})
		return nil
	}
	cur := []map[string]any{}
	for _, c := range sortedKeys(a.ramp.rates) {
		e := a.ramp.rates[c]
		cur = append(cur, map[string]any{"code": c, "rate": e.text, "as_of": e.asOf.UTC().Format(time.RFC3339), "minor_digits": rampMinorX[c], "stale": time.Since(e.asOf) > a.ramp.maxAge})
	}
	out := map[string]any{
		"enabled": true, "mode": a.ramp.mode, "sandbox": a.ramp.sandbox, "currencies": cur,
		"buy_spread_bps": a.ramp.buyBps, "sell_spread_bps": a.ramp.sellBps,
		"min_usd": a.ramp.minCents / 100, "max_usd": a.ramp.maxCents / 100, "donor_daily_usd": a.ramp.donorDayCents / 100,
	}
	if a.ramp.mode == "provider" {
		out["sell_url"] = a.ramp.sellURL
	}
	// What the donor converts to and from: MEC, or the stablecoin the treasury holds. Best effort: the page says MEC if the chain is slow.
	if a.chainVerify != nil {
		ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
		defer cancel()
		if cfg, err := a.chainVerify.config(ctx); err == nil {
			out["asset"] = cfg.Denom
		}
	}
	lib.WriteJSON(w, http.StatusOK, out)
	return nil
}

func sortedKeys(m map[string]rampRate) []string {
	var ks []string
	for k := range m {
		ks = append(ks, k)
	}
	for i := 1; i < len(ks); i++ {
		for j := i; j > 0 && ks[j] < ks[j-1]; j-- {
			ks[j], ks[j-1] = ks[j-1], ks[j]
		}
	}
	return ks
}

type rampIn struct {
	USD      float64 `json:"usd"`
	Currency string  `json:"currency"`
	Phone    string  `json:"phone"`
}

func (a *App) rampQuoteFor(ctx context.Context, kind string, in rampIn) (*rampQuote, *treasuryConfig, error) {
	c, err := parseUSDCents(in.USD)
	if err != nil {
		return nil, nil, err
	}
	cfg, err := a.chainVerify.config(ctx)
	if err != nil {
		return nil, nil, fail(http.StatusBadGateway, "the chain did not answer")
	}
	per, _ := new(big.Int).SetString(cfg.UnitsPerCent, 10)
	q, err := a.ramp.quote(kind, c, in.Currency, per, time.Now())
	return q, cfg, err
}

// rampQuoteHandler is POST /v1/donor/ramp/quote {"kind":"topup|cashout","usd","currency"}: what an order would cost or pay, with nothing created.
func (a *App) rampQuoteHandler(w http.ResponseWriter, r *http.Request, d donorSess) error {
	if err := a.rampGuard(w); err != nil {
		return err
	}
	var in struct {
		rampIn
		Kind string `json:"kind"`
	}
	if !lib.ReadJSON(w, r, &in) {
		return nil
	}
	if in.Kind != "topup" && in.Kind != "cashout" {
		return fail(http.StatusBadRequest, "kind must be topup or cashout")
	}
	if a.ramp.mode == "provider" {
		return fail(http.StatusConflict, "quotes come from the ramp provider's own page")
	}
	q, cfg, err := a.rampQuoteFor(r.Context(), in.Kind, in.rampIn)
	if err != nil {
		return err
	}
	lib.WriteJSON(w, http.StatusOK, a.quoteJSON(in.Kind, q, cfg))
	return nil
}

func (a *App) quoteJSON(kind string, q *rampQuote, cfg *treasuryConfig) map[string]any {
	return map[string]any{
		"kind": kind, "usd": fmt.Sprintf("%.2f", float64(q.Cents)/100), "currency": q.Currency, "local_minor": q.LocalMin, "local_amount": formatMinor(q.LocalMin, q.Currency),
		"units": q.Units.String(), "denom": cfg.Denom, "rate": q.Rate, "spread_bps": q.SpreadBps, "sandbox": a.ramp.sandbox,
	}
}

func (a *App) rampOrderJSON(ctx context.Context, o *rampOrder) map[string]any {
	phone := a.rampPhone(o)
	last4 := ""
	if len(phone) >= 4 {
		last4 = phone[len(phone)-4:]
	}
	out := map[string]any{
		"id": o.id, "kind": o.kind, "status": o.status, "currency": o.currency, "local_minor": o.local, "local_amount": formatMinor(o.local, o.currency),
		"usd": fmt.Sprintf("%.2f", float64(o.cents)/100), "units": o.units.String(), "rate": o.rate, "spread_bps": o.spread, "phone_last4": last4,
		"sandbox": a.ramp.sandbox, "created_at": o.created.UTC().Format(time.RFC3339),
		"can_simulate": a.ramp.sandbox && o.kind == "topup" && o.status == "awaiting_payment",
	}
	if o.expires != nil {
		out["expires_at"] = o.expires.UTC().Format(time.RFC3339)
	}
	events := []map[string]any{}
	_ = a.tx(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT kind, detail, created_at FROM ramp_events WHERE order_id=$1 ORDER BY id`, o.id)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var k, dtl string
			var at time.Time
			if rows.Scan(&k, &dtl, &at) == nil {
				events = append(events, map[string]any{"kind": k, "detail": dtl, "at": at.UTC().Format(time.RFC3339)})
			}
		}
		return nil
	})
	out["events"] = events
	return out
}

// checkRampCaps refuses an order that would take the donor or the charity past a day's limit. Run inside the transaction that inserts the order,
// after the advisory lock, so two orders cannot both pass.
func (a *App) checkRampCaps(ctx context.Context, tx pgx.Tx, donorID string, cents int64) error {
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('ramp-caps', 5))`); err != nil {
		return err
	}
	var mine, all int64
	if err := tx.QueryRow(ctx, `SELECT COALESCE(sum(usd_cents) FILTER (WHERE donor_id=$1),0), COALESCE(sum(usd_cents),0) FROM ramp_orders
		WHERE created_at > now() - interval '24 hours' AND status NOT IN ('failed','expired','refunded')`, donorID).Scan(&mine, &all); err != nil {
		return err
	}
	if mine+cents > a.ramp.donorDayCents {
		return fail(http.StatusConflict, "that would take you past your limit of $%d in 24 hours", a.ramp.donorDayCents/100)
	}
	if all+cents > a.ramp.globalDayCents {
		return fail(http.StatusConflict, "the charity has reached its limit for conversions today: try again tomorrow")
	}
	return nil
}

func validPhone(s string) (string, error) {
	s = strings.ReplaceAll(strings.ReplaceAll(strings.TrimSpace(s), " ", ""), "-", "")
	if !e164Phone.MatchString(s) {
		return "", fail(http.StatusBadRequest, "enter the mobile money number with its country code, like +254700000000")
	}
	return s, nil
}

// rampTopup is POST /v1/donor/ramp/topup {"usd","currency","phone"}: in provider mode, the provider's checkout link for the wallet; in float
// mode, an order the donor approves on their phone.
func (a *App) rampTopup(w http.ResponseWriter, r *http.Request, d donorSess) error {
	if err := a.rampGuard(w); err != nil {
		return err
	}
	if !rampLimit.allow(a.clientIP(r)) {
		return fail(http.StatusTooManyRequests, "too many orders: wait a while")
	}
	var in rampIn
	if !lib.ReadJSON(w, r, &in) {
		return nil
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	if a.ramp.mode == "provider" {
		return a.providerLink(ctx, w, d, in)
	}
	phone, err := validPhone(in.Phone)
	if err != nil {
		return err
	}
	q, cfg, err := a.rampQuoteFor(ctx, "topup", in)
	if err != nil {
		return err
	}
	resv, paused, err := a.reserveAddress(ctx)
	if err != nil {
		return fail(http.StatusServiceUnavailable, "this is not set up yet: the charity has not made its MEC reserve")
	}
	if paused {
		return fail(http.StatusServiceUnavailable, "conversions are paused for now")
	}
	tcfg, err := a.chainVerify.config(ctx)
	if err != nil {
		return fail(http.StatusBadGateway, "the chain did not answer")
	}
	funds, err := a.fundsFor(ctx, tcfg, resv, q.Units)
	if err != nil {
		return fail(http.StatusBadGateway, "the chain did not answer")
	}
	if !funds.enough() {
		return fail(http.StatusServiceUnavailable, "the charity has run out of %s to sell for now: try a smaller amount or come back later", tcfg.Denom)
	}
	id := newToken("rmp_")
	expires := time.Now().Add(rampPayWindow)
	err = a.tx(ctx, func(tx pgx.Tx) error {
		if err := a.checkRampCaps(ctx, tx, d.id, q.Cents); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO ramp_orders (id, charity_id, donor_id, kind, status, currency, local_minor, usd_cents, units, rate, spread_bps, phone_enc, partner, expires_at)
			VALUES ($1,$2,$3,'topup','awaiting_payment',$4,$5,$6,$7,$8,$9,$10,$11,$12)`,
			id, a.charityID, d.id, q.Currency, q.LocalMin, q.Cents, q.Units.String(), q.Rate, q.SpreadBps, a.vault.Seal([]byte(phone), "ramp-phone:"+id), a.ramp.partner.Name(), expires); err != nil {
			return err
		}
		return a.rampEvent(ctx, tx, id, "created", fmt.Sprintf("Waiting for you to approve %s %s on your phone.", formatMinor(q.LocalMin, q.Currency), q.Currency))
	})
	if err != nil {
		return err
	}
	if err := a.ramp.partner.Collect(ctx, id, phone, q.Currency, q.LocalMin); err != nil {
		_, _ = a.rampMove(ctx, id, "awaiting_payment", "failed", "The mobile money request could not be made. Nothing was taken.", nil)
	}
	_ = cfg
	o, err := a.loadRampOrder(ctx, id)
	if err != nil {
		return err
	}
	lib.WriteJSON(w, http.StatusCreated, a.rampOrderJSON(ctx, o))
	return nil
}

// providerLink fills the provider's checkout template for this donor's wallet. The provider delivers MEC to the address; nothing it says is
// trusted, and the wallet's balance on the chain is the only proof.
func (a *App) providerLink(ctx context.Context, w http.ResponseWriter, d donorSess, in rampIn) error {
	addr, err := a.donorAddress(ctx, d.id)
	if err != nil {
		return err
	}
	usd := ""
	if in.USD > 0 {
		c, err := parseUSDCents(in.USD)
		if err != nil {
			return err
		}
		usd = fmt.Sprintf("%.2f", float64(c)/100)
	}
	cur := strings.ToUpper(strings.TrimSpace(in.Currency))
	if cur != "" && len(cur) != 3 {
		return fail(http.StatusBadRequest, "currency must be a 3-letter code")
	}
	link := strings.NewReplacer("{address}", url.QueryEscape(addr), "{usd}", url.QueryEscape(usd), "{currency}", url.QueryEscape(cur)).Replace(a.ramp.checkoutURL)
	lib.WriteJSON(w, http.StatusOK, map[string]any{"mode": "provider", "checkout_url": link, "address": addr,
		"note": "The provider takes your mobile money and sends MEC to your wallet address. Your balance shows it once it arrives."})
	return nil
}

// rampSimulate is POST /v1/donor/ramp/orders/{id}/simulate: on a test network, the donor presses "approve" on the pretend phone prompt.
func (a *App) rampSimulate(w http.ResponseWriter, r *http.Request, d donorSess) error {
	if err := a.rampGuard(w); err != nil {
		return err
	}
	sim, ok := a.ramp.partner.(simPartner)
	if !ok || !a.ramp.sandbox {
		return fail(http.StatusNotFound, "there is no pretend phone prompt on this server")
	}
	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()
	o, err := a.ownedRampOrder(ctx, d, r.PathValue("id"))
	if err != nil {
		return err
	}
	if o.kind != "topup" || o.status != "awaiting_payment" {
		return fail(http.StatusConflict, "this order is not waiting for a payment")
	}
	if err := sim.approve(ctx, o.id, a.rampPhone(o)); err != nil {
		return err
	}
	return a.writeOrderAfterStep(ctx, w, d, o.id, http.StatusOK)
}

func (a *App) ownedRampOrder(ctx context.Context, d donorSess, id string) (*rampOrder, error) {
	o, err := a.loadRampOrder(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && o.donorID != d.id) {
		return nil, fail(http.StatusNotFound, "no such order")
	}
	return o, err
}

func (a *App) writeOrderAfterStep(ctx context.Context, w http.ResponseWriter, d donorSess, id string, status int) error {
	if err := a.stepRampOrder(ctx, id); err != nil {
		// The answer below shows where the order is; the worker keeps trying.
		_ = err
	}
	o, err := a.ownedRampOrder(ctx, d, id)
	if err != nil {
		return err
	}
	lib.WriteJSON(w, status, a.rampOrderJSON(ctx, o))
	return nil
}

// rampOrderGet is GET /v1/donor/ramp/orders/{id}.
func (a *App) rampOrderGet(w http.ResponseWriter, r *http.Request, d donorSess) error {
	if err := a.rampGuard(w); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	if _, err := a.ownedRampOrder(ctx, d, r.PathValue("id")); err != nil {
		return err
	}
	return a.writeOrderAfterStep(ctx, w, d, r.PathValue("id"), http.StatusOK)
}

// rampOrders is GET /v1/donor/ramp/orders: the donor's recent orders.
func (a *App) rampOrders(w http.ResponseWriter, r *http.Request, d donorSess) error {
	if err := a.rampGuard(w); err != nil {
		return err
	}
	var ids []string
	if err := a.tx(r.Context(), func(tx pgx.Tx) error {
		rows, err := tx.Query(r.Context(), `SELECT id FROM ramp_orders WHERE donor_id=$1 ORDER BY created_at DESC LIMIT 20`, d.id)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				return err
			}
			ids = append(ids, id)
		}
		return rows.Err()
	}); err != nil {
		return err
	}
	out := []map[string]any{}
	for _, id := range ids {
		if o, err := a.loadRampOrder(r.Context(), id); err == nil {
			out = append(out, a.rampOrderJSON(r.Context(), o))
		}
	}
	lib.WriteJSON(w, http.StatusOK, out)
	return nil
}

// ---- cash-out ----

type cashoutPlan struct {
	Cents    int64  `json:"cents"`
	Currency string `json:"currency"`
	Phone    string `json:"phone"` // sealed with the vault, base64: the number never sits in the challenge in the clear
}

// rampCashoutBegin is POST /v1/donor/ramp/cashout/begin {"usd","currency","phone"}: everything is checked before the donor is asked to approve.
func (a *App) rampCashoutBegin(w http.ResponseWriter, r *http.Request, d donorSess) error {
	if err := a.rampGuard(w); err != nil {
		return err
	}
	if a.ramp.mode == "provider" {
		return fail(http.StatusConflict, "cashing out goes through the ramp provider's own page")
	}
	if !rampLimit.allow(a.clientIP(r)) {
		return fail(http.StatusTooManyRequests, "too many orders: wait a while")
	}
	var in rampIn
	if !lib.ReadJSON(w, r, &in) {
		return nil
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	phone, err := validPhone(in.Phone)
	if err != nil {
		return err
	}
	q, cfg, err := a.rampQuoteFor(ctx, "cashout", in)
	if err != nil {
		return err
	}
	if _, paused, err := a.reserveAddress(ctx); err != nil {
		return fail(http.StatusServiceUnavailable, "this is not set up yet: the charity has not made its MEC reserve")
	} else if paused {
		return fail(http.StatusServiceUnavailable, "conversions are paused for now")
	}
	float, err := a.floatBalance(ctx, q.Currency)
	if err != nil {
		return err
	}
	if float < q.LocalMin {
		return fail(http.StatusConflict, "the charity cannot pay out that much %s right now: try a smaller amount or come back later", q.Currency)
	}
	var passkeys int
	if err := a.tx(ctx, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT count(*) FROM donor_credentials WHERE donor_id=$1 AND revoked_at IS NULL AND NOT clone_flagged`, d.id).Scan(&passkeys)
	}); err != nil {
		return err
	}
	if passkeys == 0 {
		return fail(http.StatusForbidden, "cashing out needs a passkey on your account: add one first")
	}
	donorAddr, err := a.donorAddress(ctx, d.id)
	if err != nil {
		return err
	}
	a.coverFee(ctx, cfg, d.id, donorAddr)
	funds, err := a.fundsFor(ctx, cfg, donorAddr, q.Units)
	if err != nil {
		return fail(http.StatusBadGateway, "the chain did not answer")
	}
	if !funds.enough() {
		return fail(http.StatusConflict, "%s", funds.explain(cfg, "this"))
	}
	var u wUser
	if err := a.tx(ctx, func(tx pgx.Tx) error {
		var err error
		u, err = a.loadDonorUser(ctx, tx, d.id)
		return err
	}); err != nil {
		return err
	}
	opts, sd, err := a.pk.wa.BeginLogin(u, webauthn.WithUserVerification(a.donorUV()))
	if err != nil {
		return err
	}
	plan := cashoutPlan{Cents: q.Cents, Currency: q.Currency, Phone: base64.StdEncoding.EncodeToString(a.vault.Seal([]byte(phone), "ramp-challenge"))}
	cid, err := a.donorChallenge(ctx, "cashout", sd, d.id, plan)
	if err != nil {
		return err
	}
	resp := a.quoteJSON("cashout", q, cfg)
	resp["challenge_id"], resp["options"] = cid, opts
	lib.WriteJSON(w, http.StatusOK, resp)
	return nil
}

// rampCashoutFinish is POST /v1/donor/ramp/cashout/finish {"challenge_id","credential"}. The amount, currency and number are those fixed when the
// approval began; the answer cannot change them. The reserve address the MEC goes to is the charity's own, read from the database.
func (a *App) rampCashoutFinish(w http.ResponseWriter, r *http.Request, d donorSess) error {
	if err := a.rampGuard(w); err != nil {
		return err
	}
	var in struct {
		ChallengeID string          `json:"challenge_id"`
		Credential  json.RawMessage `json:"credential"`
	}
	if !lib.ReadJSON(w, r, &in) {
		return nil
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	ch, err := a.takeDonorChallenge(ctx, "cashout", in.ChallengeID)
	if err != nil {
		return err
	}
	if ch.donorID != d.id {
		return errDonorChallenge
	}
	var plan cashoutPlan
	if err := json.Unmarshal(ch.payload, &plan); err != nil || plan.Cents <= 0 {
		return errDonorChallenge
	}
	sealed, err := base64.StdEncoding.DecodeString(plan.Phone)
	if err != nil {
		return errDonorChallenge
	}
	phoneB, err := a.vault.Open(sealed, "ramp-challenge")
	if err != nil {
		return errDonorChallenge
	}
	if err := a.checkDonorAssertion(ctx, d.id, ch.sd, in.Credential); err != nil {
		return err
	}
	// Priced again now: the rate may have moved, or gone stale, since the donor was asked.
	q, cfg, err := a.rampQuoteFor(ctx, "cashout", rampIn{USD: float64(plan.Cents) / 100, Currency: plan.Currency})
	if err != nil {
		return err
	}
	resv, paused, err := a.reserveAddress(ctx)
	if err != nil || paused {
		return fail(http.StatusServiceUnavailable, "conversions are not available right now")
	}
	id := newToken("rmp_")
	err = a.tx(ctx, func(tx pgx.Tx) error {
		// One money movement from a donor's wallet at a time, shared with payments.
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 3))`, "donor-pay:"+d.id); err != nil {
			return err
		}
		var busy int
		if err := tx.QueryRow(ctx, `SELECT (SELECT count(*) FROM donor_payments WHERE donor_id=$1 AND status IN ('sending','needs_review') AND created_at > now() - interval '3 minutes')
			+ (SELECT count(*) FROM ramp_orders WHERE donor_id=$1 AND kind='cashout' AND status='sending')`, d.id).Scan(&busy); err != nil {
			return err
		}
		if busy > 0 {
			return fail(http.StatusConflict, "another payment from this wallet is still being made: wait for it to finish")
		}
		if err := a.checkRampCaps(ctx, tx, d.id, q.Cents); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO ramp_orders (id, charity_id, donor_id, kind, status, currency, local_minor, usd_cents, units, rate, spread_bps, phone_enc, partner, attempts)
			VALUES ($1,$2,$3,'cashout','sending',$4,$5,$6,$7,$8,$9,$10,$11,1)`,
			id, a.charityID, d.id, q.Currency, q.LocalMin, q.Cents, q.Units.String(), q.Rate, q.SpreadBps, a.vault.Seal(phoneB, "ramp-phone:"+id), a.ramp.partner.Name()); err != nil {
			return err
		}
		return a.rampEvent(ctx, tx, id, "created", "Sending your MEC to the charity's reserve.")
	})
	if err != nil {
		return err
	}
	if waddr, aerr := a.donorAddress(ctx, d.id); aerr == nil {
		a.coverFee(ctx, cfg, d.id, waddr)
	}
	cl, err := a.donorWalletClient(ctx, d.id, cfg)
	if err != nil {
		_, _ = a.rampMove(ctx, id, "sending", "needs_review", "Your wallet could not be opened. Nothing was sent.", nil)
		return fail(http.StatusInternalServerError, "your wallet could not be opened: nothing was sent, and the charity has been told")
	}
	hash, out, serr := sendAsset(ctx, cl, cfg, resv, q.Units)
	switch out {
	case sentOK, sentPending:
		if err := a.setRampCols(ctx, id, `wallet_tx=$2`, hash); err != nil {
			return err
		}
	case sentRetry:
		_, _ = a.rampMove(ctx, id, "sending", "failed", "The transfer did not go through. Nothing left your wallet.", nil)
		return fail(http.StatusBadGateway, "the transfer did not go through; try again in a moment")
	default:
		_, _ = a.rampMove(ctx, id, "sending", "needs_review", "The transfer may or may not have gone through: "+errString(serr), nil)
		return fail(http.StatusConflict, "this may or may not have gone through: check your orders in a few minutes before trying again")
	}
	return a.writeOrderAfterStep(ctx, w, d, id, http.StatusCreated)
}

// ---- admin ----

func (a *App) rampAdminStatus(w http.ResponseWriter, r *http.Request, _ Staff) error {
	if err := a.rampGuard(w); err != nil {
		return err
	}
	ctx := r.Context()
	out := map[string]any{"mode": a.ramp.mode, "sandbox": a.ramp.sandbox, "partner": nil}
	if a.ramp.partner != nil {
		out["partner"] = a.ramp.partner.Name()
	}
	if addr, paused, err := a.reserveAddress(ctx); err == nil {
		res := map[string]any{"address": addr, "paused": paused}
		if bal, cfg, err := a.chainBalance(ctx, addr); err == nil {
			res["balance_units"], res["denom"] = bal.String(), cfg.Denom
			if per, ok := new(big.Int).SetString(cfg.UnitsPerCent, 10); ok {
				res["balance_usd"] = unitsToUSD(bal, per)
			}
			if a.donors.chain.separateFee(cfg) { // the reserve pays fees in the native coin, which a stablecoin cannot cover
				if cfg.isToken() {
					res["token"] = cfg.Cw20
				}
				if fb, fd, err := a.feeBalanceOf(ctx, cfg, addr); err == nil {
					res["fee_denom"], res["fee_balance_units"] = fd, fb.String()
				}
			}
		}
		out["reserve"] = res
	}
	floats := []map[string]any{}
	var open int
	_ = a.tx(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT currency, balance_minor FROM ramp_float ORDER BY currency`)
		if err != nil {
			return err
		}
		for rows.Next() {
			var c string
			var b int64
			if rows.Scan(&c, &b) == nil {
				floats = append(floats, map[string]any{"currency": c, "balance_minor": b, "balance": formatMinor(b, c)})
			}
		}
		rows.Close()
		return tx.QueryRow(ctx, `SELECT count(*) FROM ramp_orders WHERE status IN ('awaiting_payment','collected','sending','received','paying','refunding','needs_review')`).Scan(&open)
	})
	out["float"], out["open_orders"] = floats, open
	lib.WriteJSON(w, http.StatusOK, out)
	return nil
}

// rampAdminReserve is POST /v1/ramp/reserve: makes the charity's reserve wallet. It is made once; an admin then funds its address with MEC.
func (a *App) rampAdminReserve(w http.ResponseWriter, r *http.Request, s Staff) error {
	if err := a.rampGuard(w); err != nil {
		return err
	}
	if a.ramp.mode != "float" {
		return fail(http.StatusConflict, "a reserve is only used in float mode")
	}
	key, addr, err := newWalletKey(a.donors.chain, a.chainVerify)
	if err != nil {
		return err
	}
	defer wipe(key)
	err = a.tx(r.Context(), func(tx pgx.Tx) error {
		tag, err := tx.Exec(r.Context(), `INSERT INTO ramp_reserve (charity_id, address, sealed_key) VALUES ($1,$2,$3) ON CONFLICT (charity_id) DO NOTHING`, a.charityID, addr, a.vault.Seal(key, "ramp-reserve:"+a.charityID))
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return fail(http.StatusConflict, "the reserve wallet already exists")
		}
		return a.donorEvent(r.Context(), tx, "", "ramp_reserve_made", "by "+s.ID)
	})
	if err != nil {
		return err
	}
	lib.WriteJSON(w, http.StatusCreated, map[string]any{"address": addr, "note": "Fund this address with MEC. It sends only to donors' wallets, for top-ups and refunds."})
	return nil
}

// rampAdminFloat is POST /v1/ramp/float {"currency","delta_minor","reason"}: records a real deposit to, or withdrawal from, the charity's mobile
// money account so the float matches it. The reason is required and the change is logged with who made it.
func (a *App) rampAdminFloat(w http.ResponseWriter, r *http.Request, s Staff) error {
	if err := a.rampGuard(w); err != nil {
		return err
	}
	var in struct {
		Currency   string `json:"currency"`
		DeltaMinor int64  `json:"delta_minor"`
		Reason     string `json:"reason"`
	}
	if !lib.ReadJSON(w, r, &in) {
		return nil
	}
	cur := strings.ToUpper(strings.TrimSpace(in.Currency))
	if _, ok := rampMinorX[cur]; !ok || in.DeltaMinor == 0 || len(strings.TrimSpace(in.Reason)) < 3 || len(in.Reason) > 200 {
		return fail(http.StatusBadRequest, "give a known currency, a non-zero change in minor units, and a reason of 3 to 200 characters")
	}
	if in.DeltaMinor > 1_000_000_000_00 || in.DeltaMinor < -1_000_000_000_00 {
		return fail(http.StatusBadRequest, "that change is out of range")
	}
	err := a.tx(r.Context(), func(tx pgx.Tx) error {
		return a.rampFloatAdd(r.Context(), tx, cur, in.DeltaMinor, strings.TrimSpace(in.Reason), "", s.ID)
	})
	if errors.Is(err, errFloatShort) {
		return fail(http.StatusConflict, "the float does not hold that much")
	}
	if err != nil {
		return err
	}
	bal, _ := a.floatBalance(r.Context(), cur)
	lib.WriteJSON(w, http.StatusOK, map[string]any{"currency": cur, "balance_minor": bal, "balance": formatMinor(bal, cur)})
	return nil
}

// rampAdminPause is POST /v1/ramp/pause {"paused": bool}: stops new orders. Orders already moving are finished or refunded.
func (a *App) rampAdminPause(w http.ResponseWriter, r *http.Request, s Staff) error {
	if err := a.rampGuard(w); err != nil {
		return err
	}
	var in struct {
		Paused *bool `json:"paused"`
	}
	if !lib.ReadJSON(w, r, &in) || in.Paused == nil {
		return fail(http.StatusBadRequest, "paused must be true or false")
	}
	tag, err := a.db.Exec(r.Context(), `WITH s AS (SELECT set_config('app.charity_id', $1, true)) UPDATE ramp_reserve SET paused=$2 WHERE charity_id=$1`, a.charityID, *in.Paused)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return fail(http.StatusConflict, "the reserve wallet has not been made")
	}
	lib.WriteJSON(w, http.StatusOK, map[string]bool{"paused": *in.Paused})
	return nil
}

var _ = rand.Read
var _ = protocol.VerificationRequired
