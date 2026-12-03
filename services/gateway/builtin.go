package main

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"glassbox/lib"
	"glassbox/lib/chain"
)

// treasuryPay is the payout tool. Order matters: reserve the one payout row for this decision
// first, so a retry or a second agent can never pay twice, then move money, then record it.
func (g *Gateway) treasuryPay(conn PayoutConnector, payer *lib.Signer) ToolFunc {
	return func(ctx context.Context, c Call) (any, error) {
		// The gateway verified an approval before running this tool. Money, case and commitment
		// come from it; the agent's arguments were only checked against it and decide nothing.
		ap := c.Verified.Approval
		if ap == nil || c.Verified.DelegationID == "" {
			return nil, toolError{"treasury.pay was not authorised by the gateway", http.StatusInternalServerError}
		}
		a := struct {
			CaseID              string
			AmountUSD           float64
			RecipientCommitment string
		}{ap.CaseID, ap.AmountUSD, ap.RecipientCommitment}
		if mr, ok := conn.(*MobileRail); ok {
			return mr.payWith(ctx, *ap, c.Verified.DelegationID, c.Verified.PeriodCapCents, c.Verified.PeriodSecs)
		}
		if g.isPaused() {
			return nil, toolError{"payouts are paused", http.StatusServiceUnavailable}
		}
		key := "pay:" + a.CaseID
		var res struct {
			PayoutID       string  `json:"payout_id"`
			Status         string  `json:"status"`
			Existing       bool    `json:"existing"`
			TxRef          *string `json:"tx_ref"`
			PendingAgeSecs int64   `json:"pending_age_secs"`
			// PendingTotalSecs is how long the payout has been pending in all, whatever resumes there were.
			PendingTotalSecs int64 `json:"pending_total_secs"`
		}
		if err := g.post(ctx, "/internal/payouts/reserve", map[string]any{"case_id": a.CaseID, "idempotency_key": key, "rail": conn.Rail(), "daily_cap_cents": g.dailyCapCents,
			"period_cap_cents": c.Verified.PeriodCapCents, "period_secs": c.Verified.PeriodSecs}, &res); err != nil {
			var te toolError
			if errors.As(err, &te) && te.status == http.StatusConflict && strings.Contains(te.msg, "daily payout cap") {
				return nil, toolError{"payout refused: the daily payout cap would be exceeded", http.StatusConflict}
			}
			return nil, err
		}
		if res.Status == "sent" && res.TxRef != nil {
			return map[string]any{"status": "sent", "tx_ref": *res.TxRef, "case_id": a.CaseID, "already_paid": true}, nil
		}
		if res.Status == "pending" && res.Existing && res.PendingAgeSecs < resumeAfterSecs {
			return nil, toolError{"a payout for this case is already in flight", http.StatusConflict}
		}
		// Reaching here with an existing pending payout means its earlier call died (a crash, a restart,
		// a completion that never arrived) and it has sat pending longer than any call takes. Paying
		// again is safe: the connector asks the chain before it sends, and the treasury pays a case once.
		txRef, err := conn.Pay(ctx, PayRequest{CaseID: a.CaseID, AmountUSD: a.AmountUSD, RecipientCommitment: a.RecipientCommitment, IdempotencyKey: key,
			Approval: *ap, DelegationID: c.Verified.DelegationID})
		if err != nil {
			if payOutcomeUnknown(ctx, err) && !gaveUp(ctx, err, res.Existing, res.PendingTotalSecs) {
				// The payment may still land (or already has): recording it as failed would free the
				// money in the pool and let the case be paid a second time somewhere else. It stays
				// pending, and the next attempt asks the chain and settles it either way.
				log.Printf("gateway: payout %s outcome unknown, left pending: %v", res.PayoutID, err)
				return nil, toolError{"payout outcome unknown, it stays reserved and will be checked on the next attempt: " + failureReason(err), http.StatusGatewayTimeout}
			}
			// Only a payment known not to have happened is recorded as failed. Record it even if the
			// call's own deadline is what ran out, or the row stays "pending" until it is resumed.
			reason := failureReason(err)
			_ = g.post(context.WithoutCancel(ctx), "/internal/payouts/"+res.PayoutID+"/complete", map[string]any{"status": "failed", "reason": reason}, nil)
			code := http.StatusBadGateway
			if errors.Is(err, ErrIdentityRefused) {
				code = http.StatusUnprocessableEntity
			} else if errors.Is(err, ErrIdentityUnavailable) {
				code = http.StatusServiceUnavailable
			}
			return nil, toolError{"payout failed: " + err.Error(), code}
		}
		// The money has moved: the record and the completion must not be lost because the caller gave
		// up waiting (its own deadline is shorter than a slow chain), so they outlive the request.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		rec := lib.NewRecord("payout.sent", g.charityDID(), a.CaseID, payoutSentBody(a.CaseID, a.AmountUSD, conn.Rail(), txRef, a.RecipientCommitment))
		var logIndex *int64
		// The payout has happened; if the record cannot be signed (KMS unavailable, say) or appended
		// the payout is still completed, but say so loudly: the log is missing a payout.sent.
		if err := rec.Sign(payer); err != nil {
			log.Printf("gateway: payout %s sent (%s) but payout.sent could not be signed: %v", res.PayoutID, txRef, err)
		} else if ar, err := g.ledger.Append(ctx, rec); err != nil {
			log.Printf("gateway: payout %s sent (%s) but payout.sent could not be appended: %v", res.PayoutID, txRef, err)
		} else {
			i := int64(ar.Index)
			logIndex = &i
		}
		if err := g.post(ctx, "/internal/payouts/"+res.PayoutID+"/complete", map[string]any{"status": "sent", "tx_ref": txRef, "log_index": logIndex}, nil); err != nil {
			return nil, err
		}
		return map[string]any{"status": "sent", "tx_ref": txRef, "case_id": a.CaseID, "payout_log_index": logIndex}, nil
	}
}

// failureReason is the text stored with a failed payout: the error, shortened. Errors on this path
// carry no secrets (connector errors name causes, never keys or tokens).
func failureReason(err error) string {
	r := err.Error()
	if len(r) > 300 {
		r = strings.ToValidUTF8(r[:300], "")
	}
	return r
}

func (g *Gateway) charityDID() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.charity
}

// SMSOutbox is the simulator: messages stay in memory so the web SMS simulator can show them.
type SMSOutbox struct {
	mu   sync.Mutex
	msgs []map[string]any
}

func (o *SMSOutbox) send(_ context.Context, c Call) (any, error) {
	var a struct{ To, Text string }
	if err := json.Unmarshal(c.Args, &a); err != nil || a.To == "" || strings.TrimSpace(a.Text) == "" || len(a.Text) > 480 {
		return nil, toolError{"sms.send needs to and text (max 480 chars)", http.StatusBadRequest}
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	o.msgs = append(o.msgs, map[string]any{"to": a.To, "text": a.Text, "at": time.Now().UTC().Format(time.RFC3339)})
	return map[string]any{"queued": true, "provider": "simulator"}, nil
}

func (o *SMSOutbox) handle(w http.ResponseWriter, _ *http.Request) {
	o.mu.Lock()
	defer o.mu.Unlock()
	lib.WriteJSON(w, http.StatusOK, o.msgs)
}

// saveDraftFacts forwards the intake agent's structured output, unconfirmed, to the case API.
func (g *Gateway) saveDraftFacts(ctx context.Context, c Call) (any, error) {
	var a struct {
		CaseID  string          `json:"case_id"`
		Facts   json.RawMessage `json:"facts"`
		Receipt string          `json:"extracted_by_receipt"`
	}
	if err := json.Unmarshal(c.Args, &a); err != nil || a.CaseID == "" || len(a.Facts) == 0 {
		return nil, toolError{"facts.save_draft needs case_id and facts", http.StatusBadRequest}
	}
	var out map[string]any
	if err := g.post(ctx, "/internal/applications/"+a.CaseID+"/facts", map[string]any{"facts": a.Facts, "extracted_by_receipt": a.Receipt}, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// pendingApprovals lets the payout agent discover signed approvals awaiting payment.
func (g *Gateway) pendingApprovals(ctx context.Context, _ Call) (any, error) {
	var out []map[string]any
	if err := g.get(ctx, "/internal/approvals/pending", &out); err != nil {
		return nil, err
	}
	return map[string]any{"pending": out}, nil
}

// caseStatus is the support agent's tool. The caller supplies the applicant's own access code, and
// the API's normal applicant check decides: the agent can only read the case that code unlocks.
func (g *Gateway) caseStatus(ctx context.Context, c Call) (any, error) {
	var a struct {
		CaseID      string `json:"case_id"`
		AccessToken string `json:"access_token"`
	}
	if err := json.Unmarshal(c.Args, &a); err != nil || a.CaseID == "" || a.AccessToken == "" {
		return nil, toolError{"case.status needs case_id and access_token", http.StatusBadRequest}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, g.apiURL+"/v1/applications/"+url.PathEscape(a.CaseID), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("X-Access-Token", a.AccessToken)
	resp, err := g.httpc.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, toolError{"no such case for that access code", http.StatusNotFound}
	}
	var full map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&full); err != nil {
		return nil, err
	}
	// Status and decision only: never the facts the applicant typed.
	out := map[string]any{"case_id": a.CaseID, "status": full["status"]}
	if d, ok := full["decision"].(map[string]any); ok {
		out["decision"] = map[string]any{"outcome": d["outcome"], "amount": d["amount"], "reason_text": d["reason_text"], "needs_human": d["needs_human"]}
	}
	if p, ok := full["payout"]; ok {
		out["payout"] = p
	}
	return out, nil
}

// resumeAfterSecs is how long a payout may sit pending before it is treated as abandoned. A payment
// call takes at most about 90 seconds (the chain wait is 60), so a pending row older than this has
// no call behind it any more.
const resumeAfterSecs = 180

// payOutcomeUnknown reports that a payment attempt ended without telling whether money moved: the
// chain could not say (chain.ErrPayUncertain), or the call itself was cancelled or ran out of time.
func payOutcomeUnknown(ctx context.Context, err error) bool {
	return errors.Is(err, chain.ErrPayUncertain) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil
}

// giveUpAfterSecs: a payout that has been pending this long (far longer than a transaction can wait
// in a mempool or a node can be down for a retry to be hopeless) and whose latest attempt asked the
// chain and found no payment is ended as failed, so a permanent error does not hold its money
// reserved for ever. If a payment does turn up on chain later, re-arming the payout adopts it.
const giveUpAfterSecs = 6 * 3600

func gaveUp(ctx context.Context, err error, resumed bool, pendingTotalSecs int64) bool {
	var pu *chain.PayUncertainError
	return resumed && ctx.Err() == nil && pendingTotalSecs > giveUpAfterSecs && errors.As(err, &pu) && pu.ChainUnpaid
}
