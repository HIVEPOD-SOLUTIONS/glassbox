package main

import (
	"context"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"glassbox/lib"
)

// Settlement verification: the API does not take the gateway's word that money moved.
//
// Completing a payout as "sent" is what spends the approval, marks the case paid and allocates the
// donations. It used to be accepted from anyone holding the internal token. Now the API checks the
// settlement itself, in the one place each rail can be checked:
//   - a mobile-money rail: a provider event for this payout has been confirmed (the provider's own
//     answer, recorded by provider/update, not by the caller of complete);
//   - the ME chain rail: when ME_REST_URL and ME_TREASURY_CONTRACT are set, the treasury contract
//     itself shows a payout for the case, for the approved amount, to the recipient's address;
//   - the simulated rail moves nothing and is not checked.

// chainVerifier asks the treasury contract what it paid.
type chainVerifier struct {
	rest, contract string
	hc             *http.Client
}

// chainVerifierFromEnv returns nil unless both ME_REST_URL and ME_TREASURY_CONTRACT are set.
func chainVerifierFromEnv(getenv func(string) string) (*chainVerifier, error) {
	rest, contract := strings.TrimSpace(getenv("ME_REST_URL")), strings.TrimSpace(getenv("ME_TREASURY_CONTRACT"))
	if rest == "" || contract == "" {
		return nil, nil
	}
	u, err := url.Parse(rest)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, errors.New("ME_REST_URL must be an http(s) URL")
	}
	return &chainVerifier{rest: strings.TrimRight(rest, "/"), contract: contract, hc: &http.Client{Timeout: 10 * time.Second}}, nil
}

type chainPayout struct {
	AmountCents uint64 `json:"amount_cents"`
	Recipient   string `json:"recipient"`
}

// payout returns the treasury's record for the case, or nil when it has none. An answer that cannot
// be read is an error, never "no payout".
func (v *chainVerifier) payout(ctx context.Context, caseID string) (*chainPayout, error) {
	q, _ := json.Marshal(map[string]any{"payout": map[string]string{"case_id": caseID}})
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, v.rest+"/cosmwasm/wasm/v1/contract/"+url.PathEscape(v.contract)+"/smart/"+base64.URLEncoding.EncodeToString(q), nil)
	if err != nil {
		return nil, err
	}
	resp, err := v.hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	if err != nil || resp.StatusCode != http.StatusOK {
		return nil, errors.New("the chain did not answer the payout query")
	}
	var out struct {
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, errors.New("the chain's payout answer could not be read")
	}
	if len(out.Data) == 0 || string(out.Data) == "null" {
		return nil, nil
	}
	var p chainPayout
	if err := json.Unmarshal(out.Data, &p); err != nil {
		return nil, errors.New("the chain's payout answer could not be read")
	}
	return &p, nil
}

// verifySettlement checks, before a payout is completed as sent, that the money really moved. It
// does its network calls outside the database transaction that completes the payout.
func (a *App) verifySettlement(ctx context.Context, payoutID string) error {
	var rail, status, caseID, addr string
	var amount float64
	err := a.tx(ctx, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT p.rail, p.status, p.amount::float8, d.application_id, COALESCE(r.payout_address,'')
			FROM payouts p JOIN decisions d ON d.id=p.decision_id JOIN applications ap ON ap.id=d.application_id JOIN recipients r ON r.id=ap.recipient_id
			WHERE p.id=$1`, payoutID).Scan(&rail, &status, &amount, &caseID, &addr)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil // completePayout reports the missing payout
	}
	if err != nil {
		return err
	}
	if status == "sent" {
		return nil // already settled: completing again changes nothing
	}
	switch rail {
	case "simulated":
		return nil
	case "me-treasury":
		if a.chainVerify == nil {
			if a.dev {
				return nil
			}
			// Outside development an ME payout is not accepted on the caller's word: without a way to
			// ask the treasury, completing it is refused rather than trusted.
			return fail(http.StatusServiceUnavailable, "an ME payout cannot be completed: the API cannot ask the treasury (set ME_REST_URL and ME_TREASURY_CONTRACT)")
		}
		p, err := a.chainVerify.payout(ctx, caseID)
		if err != nil {
			return fail(http.StatusServiceUnavailable, "the payout cannot be completed yet: the treasury could not be asked whether it paid")
		}
		switch {
		case p == nil:
			return fail(http.StatusConflict, "the treasury shows no payout for this case")
		case int64(p.AmountCents) != cents(amount) || p.Recipient != addr:
			return fail(http.StatusConflict, "the treasury's payout for this case differs from the approved amount or recipient")
		}
		return nil
	default: // a mobile-money provider
		var confirmed bool
		if err := a.tx(ctx, func(tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM payout_provider_events WHERE payout_id=$1 AND state='confirmed')`, payoutID).Scan(&confirmed)
		}); err != nil {
			return err
		}
		if !confirmed {
			return fail(http.StatusConflict, "the payout cannot be completed as sent: the provider has not confirmed it")
		}
		return nil
	}
}

// payoutWrite guards the endpoints that change payout state. When PAYOUT_TOKEN is set they need it
// instead of the internal token, which many more services hold (the log, the anchor, chainsync, the
// agents' tooling): whoever holds only that one can read but can no longer mark a payout sent or
// failed. Without PAYOUT_TOKEN they accept the internal token, as before.
func (a *App) payoutWrite(next http.HandlerFunc) http.HandlerFunc {
	internal := a.internal(next)
	return func(w http.ResponseWriter, r *http.Request) {
		if a.payoutToken == "" {
			internal(w, r)
			return
		}
		got, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if subtle.ConstantTimeCompare([]byte(got), []byte(a.payoutToken)) != 1 {
			lib.WriteError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		next(w, r)
	}
}

// paidOnChain reports whether the treasury already shows exactly this payment (right amount, the
// recipient's address) for the case, on the ME rail with verification configured. It is used only
// to let a payment that was wrongly recorded as failed be recorded again without drawing the pool a
// second time; any doubt (no verifier, another rail, the chain not answering, a mismatch) is "no".
func (a *App) paidOnChain(ctx context.Context, tx pgx.Tx, caseID, rail string, amountUSD float64) bool {
	if rail != "me-treasury" || a.chainVerify == nil {
		return false
	}
	var addr string
	if err := tx.QueryRow(ctx, `SELECT COALESCE(r.payout_address,'') FROM applications ap JOIN recipients r ON r.id=ap.recipient_id WHERE ap.id=$1`, caseID).Scan(&addr); err != nil || addr == "" {
		return false
	}
	p, err := a.chainVerify.payout(ctx, caseID)
	return err == nil && p != nil && int64(p.AmountCents) == cents(amountUSD) && p.Recipient == addr
}
