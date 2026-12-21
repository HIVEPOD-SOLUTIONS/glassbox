package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math/big"
	"net/http"
	"os"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"glassbox/lib"
	"glassbox/lib/cache"
	"glassbox/lib/delegation"
	"glassbox/lib/events"
)

func cents(usd float64) int64 { return lib.Cents(usd) }

var currencyRe = regexp.MustCompile(`^[A-Z]{3,5}$`)

// ---- donations and tracking ----

// payoutResumeAfterSecs is how long a pending payout may sit (since it was reserved, or last handed
// to a resumer) before it is treated as abandoned. It must match the gateway's resumeAfterSecs and
// the interval in pendingApprovals: a payment call takes about two minutes at most.
const payoutResumeAfterSecs = 180

// resumableRail: a rail whose payments can be settled by asking again, because the chain is asked
// first. Mobile-money rails have their own reconciler and are never resumed by age.
func resumableRail(rail string) bool { return rail == "me-treasury" || rail == "simulated" }

// poolCurrency is the one currency the pool is counted in. Payouts and approvals are in US dollars,
// so a donation in any other currency is recorded (and shown to its donor) but never counted as money
// the pool can pay out: adding 1,000 KES to a dollar pool would be wrong in both directions.
const poolCurrency = "USD"

// donationGate decides who may record a donation. A donation is a claim that money arrived, and
// the pool, the public figures and the payout check all believe it. In the default "verified"
// mode only the charity's own systems can make that claim: a payment-processor integration, or an
// administrator recording a gift that was received. The integration presents DONATION_TOKEN when
// that is set (so the shared internal token, which many services hold, cannot record a gift), or
// the internal token when it is not. Every gift needs the payment's own reference (payment_ref),
// recorded once, so a webhook delivered twice cannot count the same money twice.
// DONATION_MODE=demo lets anyone record one without a reference, which is only for local development and demos.
func (a *App) donationGate(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if a.donationDemo {
			next(w, r)
			return
		}
		got, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if a.donationSrc != nil && a.donationSrc.Value() != "" {
			if got != "" && a.donationSrc.Match(got) {
				next(w, r)
				return
			}
		} else if got != "" && a.internalSrc.Value() != "" && a.internalSrc.Match(got) {
			next(w, r)
			return
		}
		if s, err := a.authenticateStaff(r); err == nil && s.Role == "admin" {
			next(w, r)
			return
		}
		lib.WriteError(w, http.StatusForbidden, "Gifts are recorded by the charity once its payment provider confirms them, so this page cannot record one yet.")
	}
}

// donationIn is one gift to record. PaymentRef is the payment provider's own id for the payment (or "me:" and a chain
// transaction hash): required outside demo mode, and a gift is recorded once per reference.
type donationIn struct {
	Program    string  `json:"program"`
	Amount     float64 `json:"amount"`
	Currency   string  `json:"currency"`
	DonorRef   string  `json:"donor_ref"`
	ChainTx    string  `json:"chain_tx"`
	PaymentRef string  `json:"payment_ref"`
}

// recordDonation writes a gift and its signed log record. A repeat of a payment_ref returns the gift already
// recorded (dup) with no tracking token: that is shown once, when the gift is first recorded.
func (a *App) recordDonation(ctx context.Context, in donationIn) (id, token string, idx uint64, dup bool, err error) {
	id, token = lib.NewID("don"), newToken("trk_")
	dup = false // the payment_ref was already recorded: the earlier gift is returned, nothing new is counted
	err = a.tx(ctx, func(tx pgx.Tx) error {
		if _, _, err := a.activeRule(ctx, tx, in.Program); err != nil {
			return err
		}
		if in.PaymentRef != "" {
			// Serialise gifts with the same reference, then answer a repeat with the gift already recorded.
			if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 1))`, "donation:"+in.PaymentRef); err != nil {
				return err
			}
			var prog, cur string
			var amt float64
			var li *int64
			err := tx.QueryRow(ctx, `SELECT id, program, amount::float8, currency, log_index FROM donations WHERE charity_id=$1 AND payment_ref=$2`, a.charityID, in.PaymentRef).Scan(&id, &prog, &amt, &cur, &li)
			if err == nil {
				if prog != in.Program || cur != in.Currency || cents(amt) != cents(in.Amount) {
					return fail(http.StatusConflict, "this payment_ref was already recorded for a different gift: it is not recorded again")
				}
				dup, token = true, ""
				if li != nil {
					idx = uint64(*li)
				}
				return nil
			}
			if !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `INSERT INTO donations (id, charity_id, program, amount, currency, donor_ref, tracking_token_hash, chain_tx, payment_ref)
			VALUES ($1,$2,$3,$4,$5,NULLIF($6,''),$7,NULLIF($8,''),NULLIF($9,''))`, id, a.charityID, in.Program, in.Amount, in.Currency, in.DonorRef, hashToken(token), in.ChainTx, in.PaymentRef); err != nil {
			return err
		}
		var err error
		idx, _, err = a.record(ctx, a.apiKey, "donation.received", id, donationReceivedBody(id, in.Amount, in.Currency, in.Program, hashToken(token)), "")
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE donations SET log_index=$2 WHERE id=$1`, id, int64(idx))
		return err
	})
	return id, token, idx, dup, err
}

func (a *App) createDonation(w http.ResponseWriter, r *http.Request) error {
	var in donationIn
	if !lib.ReadJSON(w, r, &in) {
		return nil
	}
	if in.Currency == "" {
		in.Currency = "USD"
	}
	switch {
	case !(in.Amount > 0) || in.Amount > lib.MaxUSD:
		return fail(http.StatusBadRequest, "amount must be positive")
	case func() bool { _, err := lib.WholeCents(in.Amount); return err != nil }():
		return fail(http.StatusBadRequest, "amount must be a whole number of cents")
	case !currencyRe.MatchString(in.Currency):
		return fail(http.StatusBadRequest, "currency must be an upper-case code such as USD")
	}
	in.PaymentRef = strings.TrimSpace(in.PaymentRef)
	if (in.PaymentRef == "" && !a.donationDemo) || (in.PaymentRef != "" && (len(in.PaymentRef) < 6 || len(in.PaymentRef) > 120 || strings.ContainsAny(in.PaymentRef, "\r\n"))) {
		return fail(http.StatusBadRequest, "payment_ref is required: the payment provider's own id for this payment (6 to 120 characters), so the same payment is never recorded twice")
	}
	id, token, idx, dup, err := a.recordDonation(r.Context(), in)
	if err != nil {
		return err
	}
	if dup {
		// The tracking token is shown once, when the gift is first recorded (only its hash is kept).
		lib.WriteJSON(w, http.StatusOK, map[string]any{"donation_id": id, "duplicate": true, "log_index": idx})
		return nil
	}
	lib.WriteJSON(w, http.StatusCreated, map[string]any{"donation_id": id, "tracking_token": token, "log_index": idx})
	return nil
}

// track returns everything the log holds about where one donation went. The browser re-verifies
// each record's signature and inclusion proof itself.
func (a *App) track(w http.ResponseWriter, r *http.Request) error {
	var don struct {
		ID, Program, Currency string
		Amount                float64
		At                    time.Time
	}
	cases := []string{}
	var paidOut float64
	type signedApproval struct {
		CaseID   string    `json:"case_id"`
		Approval *Approval `json:"approval"`
	}
	approvals := []signedApproval{}
	err := a.tx(r.Context(), func(tx pgx.Tx) error {
		if err := tx.QueryRow(r.Context(), `SELECT id, program, currency, amount::float8, created_at FROM donations WHERE (tracking_token_hash=$1 AND primary_link_revoked_at IS NULL) OR id=(SELECT donation_id FROM donation_links WHERE token_hash=$1 AND revoked_at IS NULL)`, hashToken(r.PathValue("token"))).
			Scan(&don.ID, &don.Program, &don.Currency, &don.Amount, &don.At); err != nil {
			return err
		}
		rows, err := tx.Query(r.Context(), `SELECT DISTINCT ap.id, al.amount::float8 FROM allocations al JOIN payouts p ON p.id=al.payout_id
			JOIN decisions d ON d.id=p.decision_id JOIN applications ap ON ap.id=d.application_id WHERE al.donation_id=$1 AND p.status='sent'`, don.ID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var c string
			var amt float64
			if err := rows.Scan(&c, &amt); err != nil {
				return err
			}
			cases = append(cases, c)
			paidOut += amt
		}
		if err := rows.Err(); err != nil {
			return err
		}
		rows.Close()
		// The rules service's signed approval for each paid case, so the browser can check it.
		for _, c := range cases {
			if ap, _, _, err := a.loadApproval(r.Context(), tx, c); err == nil {
				approvals = append(approvals, signedApproval{CaseID: c, Approval: ap})
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	byIndex := map[uint64]lib.Entry{}
	for _, subject := range append([]string{don.ID}, cases...) {
		es, err := a.ledger.Entries(r.Context(), 0, 500, subject, "")
		if err != nil {
			return err
		}
		for _, e := range es {
			byIndex[e.Index] = e
		}
	}
	entries := make([]lib.Entry, 0, len(byIndex))
	var last uint64
	for _, e := range byIndex {
		entries = append(entries, e)
		last = max(last, e.Index)
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Index < entries[j].Index })

	// The first anchor that covers the newest record.
	var anchor *lib.Entry
	if anchors, err := a.ledger.Entries(r.Context(), 0, 500, "", "checkpoint.anchor"); err == nil {
		for i := range anchors {
			if size, _ := anchors[i].Record.Body["log_size"].(float64); uint64(size) > last {
				anchor = &anchors[i]
				break
			}
		}
	}
	lib.WriteJSON(w, http.StatusOK, map[string]any{
		"donation": map[string]any{"id": don.ID, "program": don.Program, "currency": don.Currency, "amount": don.Amount, "created_at": don.At.UTC().Format(time.RFC3339)},
		"paid_out": paidOut, "entries": entries, "anchor": anchor, "approvals": approvals,
	})
	return nil
}

func (a *App) treasury(w http.ResponseWriter, r *http.Request) error {
	type prog struct {
		ID      string  `json:"id"`
		Donated float64 `json:"donated"`
		PaidOut float64 `json:"paid_out"`
		Balance float64 `json:"balance"`
	}
	byProg := map[string]*prog{}
	get := func(id string) *prog {
		if byProg[id] == nil {
			byProg[id] = &prog{ID: id}
		}
		return byProg[id]
	}
	err := a.tx(r.Context(), func(tx pgx.Tx) error {
		rows, err := tx.Query(r.Context(), `SELECT program, SUM(amount)::float8 FROM donations WHERE currency=$1 GROUP BY program`, poolCurrency)
		if err != nil {
			return err
		}
		for rows.Next() {
			var p string
			var v float64
			if err := rows.Scan(&p, &v); err != nil {
				rows.Close()
				return err
			}
			get(p).Donated = v
		}
		rows.Close()
		rows, err = tx.Query(r.Context(), `SELECT ap.program, SUM(p.amount)::float8 FROM payouts p JOIN decisions d ON d.id=p.decision_id
			JOIN applications ap ON ap.id=d.application_id WHERE p.status='sent' GROUP BY ap.program`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var p string
			var v float64
			if err := rows.Scan(&p, &v); err != nil {
				return err
			}
			get(p).PaidOut = v
		}
		return rows.Err()
	})
	if err != nil {
		return err
	}
	out := []prog{}
	var total prog
	for _, p := range byProg {
		p.Balance = p.Donated - p.PaidOut
		total.Donated += p.Donated
		total.PaidOut += p.PaidOut
		out = append(out, *p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	// "donated", "paid_out" and "balance" come from this charity's own records. "on_chain" is what the treasury contract holds right now, read
	// from the chain, so the two can be compared: gifts made in other ways (a card, a simulated rail) are in the records but not in the contract.
	lib.WriteJSON(w, http.StatusOK, map[string]any{"donated": total.Donated, "paid_out": total.PaidOut, "balance": total.Donated - total.PaidOut, "programs": out, "on_chain": a.onChainBalance(r.Context())})
	return nil
}

// onChainBalance is what the treasury contract holds, in its own asset, or nil when the API has no chain to ask or the chain does not answer
// (the records are then shown alone; a slow chain must not take the page down).
func (a *App) onChainBalance(ctx context.Context) map[string]any {
	v := a.chainVerify
	if v == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cfg, err := v.config(ctx)
	if err != nil {
		return nil
	}
	units, err := v.assetBalance(ctx, cfg, v.contract)
	if err != nil {
		return nil
	}
	perCent, ok := new(big.Int).SetString(cfg.UnitsPerCent, 10)
	if !ok || perCent.Sign() == 0 {
		return nil
	}
	cents := new(big.Int).Div(units, perCent)
	usd, _ := new(big.Float).Quo(new(big.Float).SetInt(cents), big.NewFloat(100)).Float64()
	return map[string]any{"asset": cfg.Denom, "contract": v.contract, "units": units.String(), "balance": usd}
}

func (a *App) programs(w http.ResponseWriter, r *http.Request) error {
	out := []map[string]any{}
	err := a.tx(r.Context(), func(tx pgx.Tx) error {
		rows, err := tx.Query(r.Context(), `SELECT DISTINCT rule_id FROM rules WHERE status='published' ORDER BY rule_id`)
		if err != nil {
			return err
		}
		var ids []string
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return err
			}
			ids = append(ids, id)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		// Offer each programme under the version that is in effect now. A version scheduled for a
		// later date is not offered yet, and a programme with nothing in effect is not offered at all.
		for _, id := range ids {
			_, c, err := a.activeRule(r.Context(), tx, id)
			if err != nil {
				continue
			}
			p := map[string]any{"id": id, "description": c.def.Description, "rule": id + "@" + itoa(c.def.Version), "human_review_above_usd": c.def.HumanReviewAbove}
			var emailOTP bool
			_ = tx.QueryRow(r.Context(), `SELECT donor_email_otp FROM program_settings WHERE charity_id=$1 AND program=$2`, a.charityID, id).Scan(&emailOTP)
			p["donor_email_otp"] = emailOTP
			// The questions a person must answer, so the web can ask them and check eligibility in the browser.
			if s, err := a.factsSchema(c.def.FactsSchema); err == nil {
				p["facts_schema"] = s
			}
			out = append(out, p)
		}
		return nil
	})
	lib.WriteJSON(w, http.StatusOK, out)
	return err
}

func (a *App) charity(w http.ResponseWriter, r *http.Request) error {
	var name string
	if err := a.tx(r.Context(), func(tx pgx.Tx) error {
		return tx.QueryRow(r.Context(), `SELECT name FROM charities WHERE id=$1`, a.charityID).Scan(&name)
	}); err != nil {
		return err
	}
	// chain_payouts tells the web app whether this deployment pays recipients on chain, so it only
	// asks for a wallet address when one can be used.
	lib.WriteJSON(w, http.StatusOK, map[string]any{"id": a.charityID, "name": name, "root_did": a.charityDID, "rules_did": a.rulesKey.DID, "api_did": a.apiKey.DID,
		"chain_payouts": lib.EnvOr("CHAIN_PAYOUTS", "") == "1", "intake": intakeURL() != "", "simulated": stackStatus(os.Getenv)})
	return nil
}

// ---- delegations ----

type delegationIn struct {
	AgentDID   string   `json:"agent_did"`
	Tools      []string `json:"tools"`
	PerTxUSD   float64  `json:"per_tx_usd"`
	PerPeriod  float64  `json:"per_period_usd"`
	PeriodSecs int64    `json:"period_secs"`
	TTLSecs    int64    `json:"ttl_secs"`
}

// grantsMoneyTool: any tool on the treasury server moves money.
func grantsMoneyTool(tools []string) bool {
	for _, t := range tools {
		if srv, _, ok := strings.Cut(t, "."); ok && srv == "treasury" {
			return true
		}
	}
	return false
}

func (a *App) createDelegation(w http.ResponseWriter, r *http.Request, s Staff) error {
	var in delegationIn
	if !lib.ReadJSON(w, r, &in) {
		return nil
	}
	if _, err := lib.PubFromDID(in.AgentDID); err != nil {
		return fail(http.StatusBadRequest, "agent_did: %v", err)
	}
	if in.TTLSecs == 0 {
		in.TTLSecs = 24 * 3600 // tokens are short-lived (spec 9)
	}
	if in.TTLSecs < 60 || in.TTLSecs > 7*24*3600 {
		return fail(http.StatusBadRequest, "ttl_secs must be between 60 and 604800")
	}
	if len(in.Tools) > maxDelegTools {
		return fail(http.StatusBadRequest, "a delegation may list at most %d tools (it lists %d)", maxDelegTools, len(in.Tools))
	}
	for _, tl := range in.Tools {
		if len(tl) > maxToolNameLen {
			return fail(http.StatusBadRequest, "a tool name may be at most %d characters", maxToolNameLen)
		}
	}
	var perTx, perPeriod int64
	if in.PerTxUSD != 0 || in.PerPeriod != 0 || grantsMoneyTool(in.Tools) {
		// A token that moves money carries a cap per payout and per period, and those are what the
		// gateway enforces with the approval and recipient checks. A zero, sub-cent or oversized cap
		// would turn into 0 cents or a wrapped number and mint a token with no limits at all.
		var err error
		if perTx, err = lib.WholeCents(in.PerTxUSD); err != nil {
			return fail(http.StatusBadRequest, "per_tx_usd: %v", err)
		}
		if perPeriod, err = lib.WholeCents(in.PerPeriod); err != nil {
			return fail(http.StatusBadRequest, "per_period_usd: %v", err)
		}
		if perTx > perPeriod {
			return fail(http.StatusBadRequest, "per_tx_usd cannot exceed per_period_usd")
		}
		// The period cap is a rolling total over period_secs: a period of a second would make it meaningless, and a
		// period of years would overflow the listing's arithmetic.
		if in.PeriodSecs < minPeriodSecs || in.PeriodSecs > maxPeriodSecs {
			return fail(http.StatusBadRequest, "period_secs must be from %d (an hour) to %d (a year) for a token that moves money", minPeriodSecs, maxPeriodSecs)
		}
	}
	caps := delegation.Caps{Tools: in.Tools, PerTxCents: perTx, PerPeriodCents: perPeriod, PeriodSecs: in.PeriodSecs}
	expiry := time.Now().Add(time.Duration(in.TTLSecs) * time.Second).UTC().Truncate(time.Second)
	token, err := delegation.Issue(a.charityKey.Priv, in.AgentDID, caps, expiry)
	if err != nil {
		return fail(http.StatusUnprocessableEntity, "%v", err)
	}
	id, th := lib.NewID("dlg"), lib.SHA256Hex(token)
	capsJSON, _ := json.Marshal(caps)
	var idx uint64
	err = a.tx(r.Context(), func(tx pgx.Tx) error {
		if _, err := tx.Exec(r.Context(), `INSERT INTO delegations (id, charity_id, agent_did, token_hash, caps, expires_at) VALUES ($1,$2,$3,$4,$5,$6)`,
			id, a.charityID, in.AgentDID, th, capsJSON, expiry); err != nil {
			return err
		}
		var err error
		idx, _, err = a.record(r.Context(), a.charityKey, "delegation.grant", id, delegationGrantBody(id, in.AgentDID, th, s.ID, in, caps, expiry), "")
		if err != nil {
			return err
		}
		_, err = tx.Exec(r.Context(), `UPDATE delegations SET log_index=$2 WHERE id=$1`, id, int64(idx))
		return err
	})
	if err != nil {
		return err
	}
	// The token is returned once; only its hash is stored.
	lib.WriteJSON(w, http.StatusCreated, map[string]any{"id": id, "token": base64.URLEncoding.EncodeToString(token), "token_hash": th, "expires_at": expiry, "log_index": idx})
	return nil
}

// The bounds of a money token's rolling cap period, in seconds.
const (
	minPeriodSecs = 3600
	maxPeriodSecs = 366 * 24 * 3600
)

func (a *App) revokeDelegation(w http.ResponseWriter, r *http.Request, s Staff) error {
	id := r.PathValue("id")
	var idx uint64
	var tokenHash string
	err := a.tx(r.Context(), func(tx pgx.Tx) error {
		var th string
		var revoked *time.Time
		if err := tx.QueryRow(r.Context(), `SELECT token_hash, revoked_at FROM delegations WHERE id=$1 FOR UPDATE`, id).Scan(&th, &revoked); err != nil {
			return err
		}
		if revoked != nil {
			return fail(http.StatusConflict, "already revoked")
		}
		if _, err := tx.Exec(r.Context(), `UPDATE delegations SET revoked_at=now() WHERE id=$1`, id); err != nil {
			return err
		}
		var err error
		idx, _, err = a.record(r.Context(), a.charityKey, "delegation.revoke", id, delegationRevokeBody(id, th, s.ID), "")
		tokenHash = th
		return err
	})
	if err != nil {
		return err
	}
	// Tell the gateways at once. After the commit, so a rolled-back revoke is never published, and best
	// effort: the gateways ask this API about every call anyway, and the database says revoked.
	if a.cache.Active() {
		// Forget the gateways' "active" answer too, then publish the revocation.
		if err := a.cache.Del(r.Context(), cache.DelegationKey(a.cache, tokenHash)); err != nil {
			log.Printf("valkey: could not clear the cached status of %s: %v", id, err)
		}
		if err := a.cache.SetEx(r.Context(), cache.RevokedKey(a.cache, tokenHash), "1", cache.RevokedTTL); err != nil {
			log.Printf("valkey: could not publish the revocation of %s: %v", id, err)
		}
	}
	a.events.Publish("alert.delegation_revoked", events.DelegationRevoked{DelegationID: id, RevokedBy: s.ID, LogIndex: idx})
	lib.WriteJSON(w, http.StatusOK, map[string]any{"id": id, "status": "revoked", "log_index": idx})
	return nil
}

func (a *App) listDelegations(w http.ResponseWriter, r *http.Request, _ Staff) error {
	out := []map[string]any{}
	err := a.tx(r.Context(), func(tx pgx.Tx) error {
		rows, err := tx.Query(r.Context(), `SELECT d.id, d.agent_did, d.caps, d.expires_at, d.revoked_at, d.log_index,
			COALESCE((SELECT SUM(p.amount) FROM payouts p WHERE p.status IN ('sent','pending')
				AND p.created_at > now() - make_interval(secs => COALESCE((d.caps->>'period_secs')::int, 0))),0)::float8
			FROM delegations d ORDER BY d.expires_at DESC`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id, agent string
			var caps []byte
			var exp time.Time
			var rev *time.Time
			var idx *int64
			var spent float64
			if err := rows.Scan(&id, &agent, &caps, &exp, &rev, &idx, &spent); err != nil {
				return err
			}
			out = append(out, map[string]any{"id": id, "agent_did": agent, "caps": json.RawMessage(caps), "expires_at": exp, "revoked_at": rev, "log_index": idx, "spent_in_period_usd": spent})
		}
		return rows.Err()
	})
	lib.WriteJSON(w, http.StatusOK, out)
	return err
}

// ---- internal: trusted facts for the gateway ----

// PayoutContext is everything the gateway may treat as true about a payout request. It comes
// from the database and the rules service's signed approval, never from the agent.
type PayoutContext struct {
	DelegationID      string          `json:"delegation_id"`
	Known             bool            `json:"delegation_known"`
	Revoked           bool            `json:"revoked"`
	Caps              delegation.Caps `json:"caps"`
	Approval          *Approval       `json:"approval,omitempty"`
	ApprovalValid     bool            `json:"approval_valid"`
	ApprovalProblem   string          `json:"approval_problem,omitempty"`
	AmountCents       int64           `json:"amount_cents"`
	RecipientVerified bool            `json:"recipient_verified"`
	PeriodTotalCents  int64           `json:"period_total_cents"` // sent + pending in the period, excluding this payout
	AlreadyPaid       bool            `json:"already_paid"`
}

func (a *App) loadApproval(ctx context.Context, tx pgx.Tx, caseID string) (ap *Approval, decisionID string, usedAt *time.Time, err error) {
	var payload []byte
	var id string
	err = tx.QueryRow(ctx, `SELECT a.id, a.payload, a.decision_id, a.used_at FROM approvals a JOIN decisions d ON d.id=a.decision_id
		WHERE d.application_id=$1 ORDER BY a.expires_at DESC LIMIT 1`, caseID).Scan(&id, &payload, &decisionID, &usedAt)
	if err != nil {
		return nil, "", nil, err
	}
	ap = &Approval{}
	if err = json.Unmarshal(payload, ap); err != nil {
		return nil, "", nil, err
	}
	return ap, decisionID, usedAt, a.refreshApproval(ctx, tx, id, ap, decisionID, usedAt)
}

// approvalDomainFromEnv reads the signing domain for chain payouts. ME_TREASURY_CONTRACT without
// ME_CHAIN_ID is a startup error: an approval signed for no chain would be refused on chain, and one
// signed for the wrong chain is exactly what the domain exists to stop.
func approvalDomainFromEnv(getenv func(string) string) (chainID, treasury string, err error) {
	treasury = strings.TrimSpace(getenv("ME_TREASURY_CONTRACT"))
	chainID = strings.TrimSpace(getenv("ME_CHAIN_ID"))
	if treasury == "" {
		return "", "", nil
	}
	if chainID == "" {
		return "", "", errors.New("ME_TREASURY_CONTRACT is set but ME_CHAIN_ID is not: approvals are signed for a chain and a treasury")
	}
	return chainID, treasury, nil
}

// refreshApproval re-signs an approval that has not been used, in the two cases where doing so changes
// nothing about what was approved, and saves it:
//
//   - it was issued without this deployment's signing domain (before domain separation, or the chain
//     settings changed): it is signed again, same fields and same expiry, with the domain;
//   - it expired while a payout for the decision was already in flight (a reservation exists, so the
//     payment was attempted inside the validity period and may have landed): it gets a new expiry, so
//     the gateway can resume the payment and adopt what the chain already shows. An approval that
//     expired with NO payout in flight stays expired: that expiry is the control on how long an
//     approval can wait, and only a new decision reissues it.
//
// The amount, recipient commitment and decision leaf are never touched.
func (a *App) refreshApproval(ctx context.Context, tx pgx.Tx, id string, ap *Approval, decisionID string, used *time.Time) error {
	if used != nil || a.rulesKey == nil {
		return nil
	}
	changed := false
	if a.approvalTreasury != "" && (ap.Treasury != a.approvalTreasury || ap.ChainID != a.approvalChainID) {
		ap.Treasury, ap.ChainID = a.approvalTreasury, a.approvalChainID
		changed = true
	}
	if exp, err := time.Parse(time.RFC3339, ap.Expires); err != nil || time.Now().After(exp) {
		var inFlight bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM payouts WHERE decision_id=$1 AND status='pending')`, decisionID).Scan(&inFlight); err != nil {
			return err
		}
		if inFlight {
			ap.Expires = time.Now().Add(a.approvalTT).UTC().Format(time.RFC3339)
			changed = true
		}
	}
	if !changed {
		return nil
	}
	if err := ap.Sign(a.rulesKey); err != nil {
		return err
	}
	payload, err := json.Marshal(ap)
	if err != nil {
		return err
	}
	exp, _ := time.Parse(time.RFC3339, ap.Expires)
	_, err = tx.Exec(ctx, `UPDATE approvals SET payload=$2, sig=$3, expires_at=$4 WHERE id=$1 AND used_at IS NULL`, id, payload, ap.Sig, exp)
	return err
}

func (a *App) payoutContext(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		CaseID    string `json:"case_id"`
		TokenHash string `json:"token_hash"`
	}
	if !lib.ReadJSON(w, r, &in) {
		return nil
	}
	pc := PayoutContext{}
	err := a.tx(r.Context(), func(tx pgx.Tx) error {
		var caps []byte
		var exp time.Time
		var revoked *time.Time
		err := tx.QueryRow(r.Context(), `SELECT id, caps, expires_at, revoked_at FROM delegations WHERE token_hash=$1`, in.TokenHash).Scan(&pc.DelegationID, &caps, &exp, &revoked)
		if err == nil {
			pc.Known, pc.Revoked = true, revoked != nil || time.Now().After(exp)
			_ = json.Unmarshal(caps, &pc.Caps)
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		ap, decisionID, used, err := a.loadApproval(r.Context(), tx, in.CaseID)
		if errors.Is(err, pgx.ErrNoRows) {
			pc.ApprovalProblem = "no approval exists for this case"
			return nil
		} else if err != nil {
			return err
		}
		pc.Approval = ap
		pc.AmountCents = cents(ap.AmountUSD)
		if err := ap.Verify(a.rulesKey.DID, in.CaseID, time.Now()); err != nil {
			pc.ApprovalProblem = err.Error()
		} else if used != nil {
			pc.ApprovalProblem = "approval already used"
		} else {
			pc.ApprovalValid = true
		}
		var ident string
		if err := tx.QueryRow(r.Context(), `SELECT r.identity_status FROM applications ap JOIN recipients r ON r.id=ap.recipient_id WHERE ap.id=$1`, in.CaseID).Scan(&ident); err != nil {
			return err
		}
		pc.RecipientVerified = ident == "verified"
		if err := tx.QueryRow(r.Context(), `SELECT COALESCE(ROUND(SUM(amount)*100),0) FROM payouts WHERE status IN ('sent','pending') AND decision_id <> $2 AND created_at > now() - make_interval(secs => $1)`,
			float64(pc.Caps.PeriodSecs), decisionID).Scan(&pc.PeriodTotalCents); err != nil {
			return err
		}
		var n int
		if err := tx.QueryRow(r.Context(), `SELECT count(*) FROM payouts WHERE decision_id=$1 AND status='sent'`, decisionID).Scan(&n); err != nil {
			return err
		}
		pc.AlreadyPaid = n > 0
		return nil
	})
	if err != nil {
		return err
	}
	lib.WriteJSON(w, http.StatusOK, pc)
	return nil
}

// chainRecipient reveals, to the gateway only, the chain address and salt behind a case's
// recipient commitment so the treasury contract can recompute it. It answers 404 unless the case
// has a payout address, an issued approval and no payout already sent, so it cannot be used to
// list recipients or to read an address after the money has moved.
func (a *App) chainRecipient(w http.ResponseWriter, r *http.Request) error {
	caseID := r.URL.Query().Get("case_id")
	if caseID == "" {
		return fail(http.StatusBadRequest, "case_id is required")
	}
	var out struct {
		Recipient string `json:"recipient"`
		Salt      string `json:"salt"`
	}
	err := a.tx(r.Context(), func(tx pgx.Tx) error {
		var rcpID string
		var saltEnc []byte
		var addr *string
		if err := tx.QueryRow(r.Context(), `SELECT r.id, r.salt_enc, r.payout_address FROM applications ap JOIN recipients r ON r.id=ap.recipient_id WHERE ap.id=$1`, caseID).Scan(&rcpID, &saltEnc, &addr); err != nil {
			return err
		}
		if addr == nil {
			return pgx.ErrNoRows
		}
		_, decisionID, _, err := a.loadApproval(r.Context(), tx, caseID)
		if err != nil {
			return err // no approval: pgx.ErrNoRows -> 404
		}
		var sent int
		if err := tx.QueryRow(r.Context(), `SELECT count(*) FROM payouts WHERE decision_id=$1 AND status='sent'`, decisionID).Scan(&sent); err != nil {
			return err
		}
		if sent > 0 {
			return pgx.ErrNoRows
		}
		salt, err := a.vault.Open(saltEnc, rcpID)
		if err != nil {
			return err
		}
		out.Recipient, out.Salt = *addr, base64.StdEncoding.EncodeToString(salt)
		return nil
	})
	if err != nil {
		return err
	}
	// Identity can lapse between approval and payout, so look the recipient up again now. This
	// runs after the transaction (no database lock is held across a network call) and before the
	// address is revealed to the gateway.
	if err := a.checkRecipientIdentity(r.Context(), out.Recipient); err != nil {
		return err
	}
	lib.WriteJSON(w, http.StatusOK, out)
	return nil
}

// delegationStatus lets the gateway check revocation for tools that move no money.
func (a *App) delegationStatus(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		TokenHash string `json:"token_hash"`
	}
	if !lib.ReadJSON(w, r, &in) {
		return nil
	}
	out := map[string]any{"known": false, "revoked": false}
	err := a.tx(r.Context(), func(tx pgx.Tx) error {
		var id string
		var exp time.Time
		var revoked *time.Time
		var caps []byte
		err := tx.QueryRow(r.Context(), `SELECT id, expires_at, revoked_at, caps FROM delegations WHERE token_hash=$1`, in.TokenHash).Scan(&id, &exp, &revoked, &caps)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		} else if err != nil {
			return err
		}
		out = map[string]any{"known": true, "delegation_id": id, "revoked": revoked != nil || time.Now().After(exp), "caps": json.RawMessage(caps)}
		return nil
	})
	if err != nil {
		return err
	}
	lib.WriteJSON(w, http.StatusOK, out)
	return nil
}

type reserveIn struct {
	CaseID         string `json:"case_id"`
	IdempotencyKey string `json:"idempotency_key"`
	Rail           string `json:"rail"`
	// DailyCapCents, when positive, is the most that may be paid out or pending across every rail in
	// 24 hours. It is checked here, under a lock, so two payouts reserved together cannot both pass.
	DailyCapCents int64 `json:"daily_cap_cents"`
	// PeriodCapCents and PeriodSecs are the delegation's own rolling cap, read by the gateway from the token. The
	// gateway already refuses a payout that would break it, but it reads the running total in one call and
	// reserves in another, so several payouts for different cases could all pass together. Checked here, under
	// the same lock as the daily cap, they cannot.
	PeriodCapCents int64 `json:"period_cap_cents"`
	PeriodSecs     int64 `json:"period_secs"`
}

// reservePayout creates the one payout row a decision can ever have. The amount comes from the
// signed approval. Retrying returns the existing row; only a failed payout is re-armed.
func (a *App) reservePayout(w http.ResponseWriter, r *http.Request) error {
	var in reserveIn
	if !lib.ReadJSON(w, r, &in) {
		return nil
	}
	if in.CaseID == "" || in.IdempotencyKey == "" || in.Rail == "" {
		return fail(http.StatusBadRequest, "case_id, idempotency_key and rail are required")
	}
	if (in.Rail == "simulated" || in.Rail == "simulated-async") && !a.dev {
		// The simulated rails move nothing and are not checked against a real provider when they are completed
		// (simulated-async confirms any reference), so they must not be something a caller can choose in order to
		// get a payout marked sent without any money moving.
		return fail(http.StatusBadRequest, "the simulated rails are only available in development (GLASSBOX_DEV_KEYS=1)")
	}
	out := map[string]any{}
	err := a.tx(r.Context(), func(tx pgx.Tx) error {
		ap, decisionID, used, err := a.loadApproval(r.Context(), tx, in.CaseID)
		if err != nil {
			return err
		}
		var id, status string
		var txRef *string
		var amount float64
		var program string
		if err := tx.QueryRow(r.Context(), `SELECT program FROM applications WHERE id=$1`, in.CaseID).Scan(&program); err != nil {
			return err
		}
		// One payout at a time per programme past this point: the pool check reads the sum of every
		// sent and pending payout, and two concurrent reservations that both read it before either
		// writes would both pass (READ COMMITTED). This lock is always taken before the daily-cap
		// lock, so the two can never deadlock.
		if _, err := tx.Exec(r.Context(), `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, "pool:"+program); err != nil {
			return err
		}
		if in.DailyCapCents > 0 || in.PeriodCapCents > 0 {
			if _, err := tx.Exec(r.Context(), `SELECT pg_advisory_xact_lock(727275)`); err != nil {
				return err
			}
		}
		overCap := func(exclude string) error {
			if in.DailyCapCents > 0 {
				total, err := dailyTotalCents(r, tx, exclude)
				if err != nil {
					return err
				}
				if total+cents(ap.AmountUSD) > in.DailyCapCents {
					return fail(http.StatusConflict, "the daily payout cap would be exceeded")
				}
			}
			if in.PeriodCapCents > 0 && in.PeriodSecs > 0 {
				var total int64
				if err := tx.QueryRow(r.Context(), `SELECT COALESCE(ROUND(SUM(amount)*100),0) FROM payouts WHERE status IN ('sent','pending') AND id <> $2 AND created_at > now() - make_interval(secs => $1)`,
					float64(in.PeriodSecs), exclude).Scan(&total); err != nil {
					return err
				}
				if total+cents(ap.AmountUSD) > in.PeriodCapCents {
					return fail(http.StatusConflict, "the delegation's period cap would be exceeded")
				}
			}
			return nil
		}
		// pool checks that the programme's pool, in dollars, holds this payout on top of every payout
		// already sent or pending. A failed payout holds nothing, so re-arming one needs the check too.
		pool := func() error {
			var available float64
			if err := tx.QueryRow(r.Context(), `SELECT COALESCE((SELECT SUM(amount) FROM donations WHERE program=$1 AND currency=$2),0)::float8
				- COALESCE((SELECT SUM(p.amount) FROM payouts p JOIN decisions d ON d.id=p.decision_id JOIN applications x ON x.id=d.application_id
					WHERE x.program=$1 AND p.status IN ('sent','pending')),0)::float8`, program, poolCurrency).Scan(&available); err != nil {
				return err
			}
			if cents(available) < cents(ap.AmountUSD) {
				return fail(http.StatusConflict, "insufficient funds in the %s pool", program)
			}
			return nil
		}
		var pendingAge, totalAge float64 // since the last lease (or the start), and since the start of the pending episode
		var rail string
		err = tx.QueryRow(r.Context(), `SELECT id, status, tx_ref, amount::float8, rail,
				EXTRACT(EPOCH FROM now()-GREATEST(pending_at, COALESCE(lease_at, pending_at)))::float8, EXTRACT(EPOCH FROM now()-pending_at)::float8
			FROM payouts WHERE decision_id=$1 FOR UPDATE`, decisionID).Scan(&id, &status, &txRef, &amount, &rail, &pendingAge, &totalAge)
		switch {
		case err == nil:
			existing := true
			if status == "failed" {
				// A provider that reported success AFTER this payout was called failed set the conflict flag on its
				// request: the money may already have been paid. Paying again would pay twice. A person must check
				// with the provider and record what happened (two people, docs/payout-rails.md) first.
				var conflicted bool
				if err := tx.QueryRow(r.Context(), `SELECT EXISTS (SELECT 1 FROM payout_provider_events WHERE payout_id=$1 AND conflict)`, id).Scan(&conflicted); err != nil {
					return err
				}
				if conflicted {
					return fail(http.StatusConflict, "the provider reported success after this payout was called failed, so it may already have been paid: a person must check with the provider and record what happened before it is paid again")
				}
				if err := overCap(id); err != nil {
					return err
				}
				// A failed payout holds no money in the pool, so re-arming it needs the pool to hold it
				// again, unless the treasury already shows this payment as made (a payment wrongly
				// recorded as failed): that is not a new draw, it is the old one being recorded.
				if !a.paidOnChain(r.Context(), tx, in.CaseID, rail, ap.AmountUSD) {
					if err := pool(); err != nil {
						return err
					}
				}
				if _, err := tx.Exec(r.Context(), `UPDATE payouts SET status='pending', pending_at=now(), lease_at=NULL WHERE id=$1`, id); err != nil {
					return err
				}
				status, existing, pendingAge, totalAge = "pending", false, 0, 0
			} else if status == "pending" && resumableRail(rail) && pendingAge >= payoutResumeAfterSecs {
				// This caller takes the lease: its payment call died long ago and nobody else has been
				// handed the payout since, so it resumes it. Anyone asking in the next window sees a
				// payout that is in flight.
				if _, err := tx.Exec(r.Context(), `UPDATE payouts SET lease_at=now() WHERE id=$1`, id); err != nil {
					return err
				}
			}
			out = map[string]any{"payout_id": id, "status": status, "existing": existing, "tx_ref": txRef, "amount_usd": amount, "pending_age_secs": int64(pendingAge), "pending_total_secs": int64(totalAge)}
			return nil
		case !errors.Is(err, pgx.ErrNoRows):
			return err
		}
		if used != nil {
			return fail(http.StatusConflict, "approval already used")
		}
		if err := pool(); err != nil {
			return err
		}
		if err := overCap(""); err != nil {
			return err
		}
		id = lib.NewID("pay")
		_, err = tx.Exec(r.Context(), `INSERT INTO payouts (id, charity_id, decision_id, amount, rail, idempotency_key, status) VALUES ($1,$2,$3,$4,$5,$6,'pending')`,
			id, a.charityID, decisionID, ap.AmountUSD, in.Rail, in.IdempotencyKey)
		var pe *pgconn.PgError
		if errors.As(err, &pe) && pe.Code == "23505" {
			return fail(http.StatusConflict, "idempotency key already used for another payout")
		}
		out = map[string]any{"payout_id": id, "status": "pending", "existing": false, "amount_usd": ap.AmountUSD, "pending_age_secs": 0}
		return err
	})
	if err != nil {
		return err
	}
	lib.WriteJSON(w, http.StatusOK, out)
	return nil
}

// completePayout records the connector's result. On success the approval is spent, the case is
// marked paid and the money is traced back to the donations that funded it (first in, first out).
func (a *App) completePayout(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Status   string `json:"status"` // sent | failed
		TxRef    string `json:"tx_ref"`
		LogIndex *int64 `json:"log_index"`
		Reason   string `json:"reason"` // why a payout failed, for people (shortened, optional)
	}
	if !lib.ReadJSON(w, r, &in) {
		return nil
	}
	if in.Status != "sent" && in.Status != "failed" {
		return fail(http.StatusBadRequest, "status must be sent or failed")
	}
	id := r.PathValue("id")
	if in.Status == "sent" {
		if err := a.verifySettlement(r.Context(), id); err != nil {
			return err
		}
	}
	var finishedCents int64 // set when this call is what moved the payout to sent or failed
	err := a.tx(r.Context(), func(tx pgx.Tx) error {
		var err error
		finishedCents, err = a.finishPayoutTx(r.Context(), tx, id, in.Status, in.TxRef, in.LogIndex, in.Reason)
		return err
	})
	if err != nil {
		return err
	}
	if finishedCents > 0 {
		// A notification after the commit; never the reason text, which may come from a provider.
		a.events.Publish("payout."+in.Status, events.Payout{PayoutID: id, Status: in.Status, AmountCents: finishedCents})
	}
	lib.WriteJSON(w, http.StatusOK, map[string]string{"status": in.Status})
	return nil
}

// finishPayoutTx moves a pending payout to sent or failed inside tx, with the accounting that goes with it: a
// failed payout frees its approval and its pool; a sent one marks the approval used, the application paid and
// draws the amount down from the donations. It returns the cents this call finished (0 when nothing changed:
// the payout was already sent, or already failed and failed again). Everything that ends a payout, the
// gateway's completion and a two-person resolution of a stuck one, goes through here.
func (a *App) finishPayoutTx(ctx context.Context, tx pgx.Tx, id, newStatus, txRef string, logIndex *int64, reason string) (int64, error) {
	var finished int64
	var decisionID, status, appID, program string
	var amount float64
	if err := tx.QueryRow(ctx, `SELECT p.decision_id, p.status, p.amount::float8, d.application_id, ap.program
			FROM payouts p JOIN decisions d ON d.id=p.decision_id JOIN applications ap ON ap.id=d.application_id WHERE p.id=$1 FOR UPDATE OF p`, id).
		Scan(&decisionID, &status, &amount, &appID, &program); err != nil {
		return 0, err
	}
	if status == "sent" {
		return 0, nil // idempotent
	}
	if newStatus == "failed" {
		// A payout on a provider rail is failed only once its latest provider request is failed: if it is still
		// open or confirmed, the money may have moved, and calling the payout failed would free its approval and
		// pool for a second payment.
		var state string
		err := tx.QueryRow(ctx, `SELECT state FROM payout_provider_events WHERE payout_id=$1 ORDER BY attempt DESC LIMIT 1`, id).Scan(&state)
		if err == nil && state != "failed" {
			return 0, fail(http.StatusConflict, "the provider request for this payout is %s, not failed: it cannot be called failed while the money may have moved", state)
		}
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return 0, err
		}
	}
	if status != newStatus { // a repeated "failed" updates the reason but is not news
		finished = cents(amount)
	}
	if newStatus == "failed" {
		if len(reason) > 300 {
			reason = strings.ToValidUTF8(reason[:300], "")
		}
		_, err := tx.Exec(ctx, `UPDATE payouts SET status='failed', failure_reason=NULLIF($2,'') WHERE id=$1`, id, reason)
		return finished, err
	}
	if _, err := tx.Exec(ctx, `UPDATE payouts SET status='sent', tx_ref=$2, log_index=$3 WHERE id=$1`, id, txRef, logIndex); err != nil {
		return 0, err
	}
	if _, err := tx.Exec(ctx, `UPDATE approvals SET used_at=now() WHERE decision_id=$1`, decisionID); err != nil {
		return 0, err
	}
	if _, err := tx.Exec(ctx, `UPDATE applications SET status='paid' WHERE id=$1`, appID); err != nil {
		return 0, err
	}
	rows, err := tx.Query(ctx, `SELECT d.id, (d.amount - COALESCE((SELECT SUM(al.amount) FROM allocations al WHERE al.donation_id=d.id),0))::float8, COALESCE(d.donor_id,'')
			FROM donations d WHERE d.program=$1 AND d.currency=$2 ORDER BY d.created_at, d.id FOR UPDATE OF d`, program, poolCurrency)
	if err != nil {
		return 0, err
	}
	type slot struct {
		id    string
		rem   float64
		donor string
	}
	var slots []slot
	for rows.Next() {
		var s slot
		if err := rows.Scan(&s.id, &s.rem, &s.donor); err != nil {
			rows.Close()
			return 0, err
		}
		slots = append(slots, s)
	}
	rows.Close()
	left := cents(amount)
	// What this payout drew from each donor's gifts, for the note a donor may have asked for (donor_notify.go).
	type share struct {
		total, best int64
		donation    string
	}
	shares := map[string]*share{}
	for _, s := range slots {
		if left <= 0 {
			break
		}
		take := min(left, cents(s.rem))
		if take <= 0 {
			continue
		}
		if _, err := tx.Exec(ctx, `INSERT INTO allocations (id, charity_id, donation_id, payout_id, amount) VALUES ($1,$2,$3,$4,$5)`,
			lib.NewID("alc"), a.charityID, s.id, id, float64(take)/100); err != nil {
			return 0, err
		}
		left -= take
		if s.donor != "" {
			sh := shares[s.donor]
			if sh == nil {
				sh = &share{}
				shares[s.donor] = sh
			}
			sh.total += take
			if take > sh.best {
				sh.best, sh.donation = take, s.id
			}
		}
	}
	for donor, sh := range shares {
		if err := a.enqueueDonorNotice(ctx, tx, "used", donor, sh.donation, id, sh.total); err != nil {
			return 0, err
		}
	}
	if err := a.notifyPayoutSent(ctx, tx, id); err != nil {
		return 0, err
	}
	if left > 0 {
		// The money has moved, so the payout is recorded as sent regardless; but the donations no longer hold all
		// of it (the pool was drawn down by other payouts while this one was marked failed). Say so loudly.
		log.Printf("ALERT payout %s: %d cents of this payment are not covered by any donation (the pool was overdrawn)", id, left)
	}
	return finished, nil
}

// pendingApprovals lists signed, unspent, unexpired approvals so the payout agent can find work
// through the gateway without holding any database access.
func (a *App) pendingApprovals(w http.ResponseWriter, r *http.Request) error {
	out := []map[string]any{}
	err := a.tx(r.Context(), func(tx pgx.Tx) error {
		rows, err := tx.Query(r.Context(), `SELECT ap.payload, r.identity_status FROM approvals ap
			JOIN decisions d ON d.id=ap.decision_id JOIN applications x ON x.id=d.application_id JOIN recipients r ON r.id=x.recipient_id
			WHERE ap.used_at IS NULL AND ap.expires_at > now() AND NOT EXISTS (SELECT 1 FROM payouts p WHERE p.decision_id=d.id AND (p.status='sent'
				-- a pending payout is in flight, unless it is on a rail that can be resumed from the chain
				-- and has sat pending longer than any payment call can take: its call died, and asking
				-- again finishes it (the chain is checked before anything is sent)
				OR (p.status='pending' AND NOT (p.rail IN ('me-treasury','simulated') AND GREATEST(p.pending_at, COALESCE(p.lease_at, p.pending_at)) < now() - interval '3 minutes'))))
			ORDER BY ap.expires_at LIMIT 100`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var payload []byte
			var ident string
			if err := rows.Scan(&payload, &ident); err != nil {
				return err
			}
			out = append(out, map[string]any{"approval": json.RawMessage(payload), "recipient_verified": ident == "verified"})
		}
		return rows.Err()
	})
	if err != nil {
		return err
	}
	lib.WriteJSON(w, http.StatusOK, out)
	return nil
}

// recordAgentAction stores the gateway's audit row (the signed record is on the log).
func (a *App) recordAgentAction(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		DelegationID string `json:"delegation_id"`
		Tool         string `json:"tool"`
		ArgsHash     string `json:"args_hash"`
		ResultHash   string `json:"result_hash"`
		Decision     string `json:"decision"`
		FailedCheck  string `json:"failed_check"`
		LogIndex     *int64 `json:"log_index"`
	}
	if !lib.ReadJSON(w, r, &in) {
		return nil
	}
	err := a.tx(r.Context(), func(tx pgx.Tx) error {
		_, err := tx.Exec(r.Context(), `INSERT INTO agent_actions (id, charity_id, delegation_id, tool, args_hash, result_hash, decision, failed_check, log_index)
			VALUES ($1,$2,$3,$4,$5,NULLIF($6,''),$7,NULLIF($8,''),$9)`, lib.NewID("act"), a.charityID, in.DelegationID, in.Tool, in.ArgsHash, in.ResultHash, in.Decision, in.FailedCheck, in.LogIndex)
		return err
	})
	if err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (a *App) listActions(w http.ResponseWriter, r *http.Request, _ Staff) error {
	out := []map[string]any{}
	err := a.tx(r.Context(), func(tx pgx.Tx) error {
		rows, err := tx.Query(r.Context(), `SELECT delegation_id, tool, decision, COALESCE(failed_check,''), log_index, ts FROM agent_actions ORDER BY ts DESC LIMIT 200`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var dlg, tool, dec, fc string
			var idx *int64
			var ts time.Time
			if err := rows.Scan(&dlg, &tool, &dec, &fc, &idx, &ts); err != nil {
				return err
			}
			out = append(out, map[string]any{"delegation_id": dlg, "tool": tool, "decision": dec, "failed_check": fc, "log_index": idx, "ts": ts.UTC().Format(time.RFC3339)})
		}
		return rows.Err()
	})
	lib.WriteJSON(w, http.StatusOK, out)
	return err
}

// checkPoolCurrency refuses to start on a database that holds donations in a currency other than
// poolCurrency, until the operator says they know. The pool is USD only: a gift in another currency is
// recorded but not counted (there is no FX conversion of gifts), so a database whose payouts were
// once funded by such gifts would now compute a smaller pool and refuse payouts it used to allow.
// Doing that silently is the problem; ACK_NON_USD_DONATIONS=1 is the operator's acknowledgement.
func (a *App) checkPoolCurrency(ctx context.Context, getenv func(string) string) error {
	rows, err := a.db.Query(ctx, `SELECT currency, COUNT(*), SUM(amount)::float8 FROM donations WHERE currency <> $1 GROUP BY currency ORDER BY currency`, poolCurrency)
	if err != nil {
		return err
	}
	defer rows.Close()
	var found []string
	for rows.Next() {
		var cur string
		var n int
		var sum float64
		if err := rows.Scan(&cur, &n, &sum); err != nil {
			return err
		}
		found = append(found, fmt.Sprintf("%d gift(s) in %s totalling %.2f", n, cur, sum))
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(found) == 0 {
		return nil
	}
	msg := strings.Join(found, "; ")
	if getenv("ACK_NON_USD_DONATIONS") == "1" {
		log.Printf("api: WARNING: this database holds donations the %s pool does not count (%s); acknowledged by ACK_NON_USD_DONATIONS=1", poolCurrency, msg)
		return nil
	}
	return fmt.Errorf("this database holds donations the %s pool does not count (%s). They are recorded but not counted, so the pool, and every payout check against it, is smaller than the gifts suggest. Review it, then start with ACK_NON_USD_DONATIONS=1", poolCurrency, msg)
}
