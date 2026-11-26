package main

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"time"

	"glassbox/lib"
)

// treasuryPay is the payout tool. Order matters: reserve the one payout row for this decision
// first, so a retry or a second agent can never pay twice, then move money, then record it.
func (g *Gateway) treasuryPay(conn PayoutConnector, payer *lib.Signer) ToolFunc {
	return func(ctx context.Context, c Call) (any, error) {
		var a struct {
			CaseID              string  `json:"case_id"`
			AmountUSD           float64 `json:"amount_usd"`
			RecipientCommitment string  `json:"recipient_commitment"`
		}
		if err := json.Unmarshal(c.Args, &a); err != nil {
			return nil, toolError{"bad arguments", http.StatusBadRequest}
		}
		key := "pay:" + a.CaseID
		var res struct {
			PayoutID string  `json:"payout_id"`
			Status   string  `json:"status"`
			Existing bool    `json:"existing"`
			TxRef    *string `json:"tx_ref"`
		}
		if err := g.post(ctx, "/internal/payouts/reserve", map[string]string{"case_id": a.CaseID, "idempotency_key": key, "rail": conn.Rail()}, &res); err != nil {
			return nil, err
		}
		if res.Status == "sent" && res.TxRef != nil {
			return map[string]any{"status": "sent", "tx_ref": *res.TxRef, "case_id": a.CaseID, "already_paid": true}, nil
		}
		if res.Status == "pending" && res.Existing {
			return nil, toolError{"a payout for this case is already in flight", http.StatusConflict}
		}
		txRef, err := conn.Pay(ctx, PayRequest{CaseID: a.CaseID, AmountUSD: a.AmountUSD, RecipientCommitment: a.RecipientCommitment, IdempotencyKey: key})
		if err != nil {
			_ = g.post(ctx, "/internal/payouts/"+res.PayoutID+"/complete", map[string]any{"status": "failed"}, nil)
			return nil, toolError{"payout failed: " + err.Error(), http.StatusBadGateway}
		}
		rec := lib.NewRecord("payout.sent", g.charityDID(), a.CaseID, map[string]any{
			"case_id": a.CaseID, "amount": a.AmountUSD, "rail": conn.Rail(), "tx_ref": txRef, "recipient_commitment": a.RecipientCommitment})
		var logIndex *int64
		if err := rec.Sign(payer); err == nil {
			if ar, err := g.ledger.Append(ctx, rec); err == nil {
				i := int64(ar.Index)
				logIndex = &i
			}
		}
		if err := g.post(ctx, "/internal/payouts/"+res.PayoutID+"/complete", map[string]any{"status": "sent", "tx_ref": txRef, "log_index": logIndex}, nil); err != nil {
			return nil, err
		}
		return map[string]any{"status": "sent", "tx_ref": txRef, "case_id": a.CaseID, "payout_log_index": logIndex}, nil
	}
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
