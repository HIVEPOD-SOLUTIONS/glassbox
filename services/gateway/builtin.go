package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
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
