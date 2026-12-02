package main

import (
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"glassbox/lib"
)

// What staff can see about one case's money movement and messages, without leaving the dashboard:
// the payout and each attempt a payment provider has made (state, local amount and rate, whether the
// provider contradicted itself), and how often the applicant was texted. It reads only. It carries no
// phone number, name, wallet or message text: the SMS table keeps none, and neither does this.

type payoutView struct {
	ID        string     `json:"id"`
	Status    string     `json:"status"`
	Rail      string     `json:"rail"`
	AmountUSD float64    `json:"amount_usd"`
	TxRef     *string    `json:"tx_ref"`
	PendingAt *time.Time `json:"pending_at"`
}

type attemptView struct {
	Attempt          int       `json:"attempt"`
	Provider         string    `json:"provider"`
	State            string    `json:"state"`
	RawStatus        *string   `json:"raw_status"`
	Reason           *string   `json:"reason"`
	ProviderRef      *string   `json:"provider_ref"`
	AmountLocalMinor int64     `json:"amount_local_minor"`
	Currency         string    `json:"currency"`
	FXRate           *string   `json:"fx_rate"`
	FXAsOf           *string   `json:"fx_as_of"`
	Polls            int       `json:"polls"`
	Conflict         bool      `json:"conflict"`
	CreatedAt        time.Time `json:"created_at"`
	UpdatedAt        time.Time `json:"updated_at"`
}

type messagesView struct {
	Total  int        `json:"total"`
	Last24 int        `json:"last_24h"`
	LastAt *time.Time `json:"last_at"`
}

func (a *App) caseActivity(w http.ResponseWriter, r *http.Request, _ Staff) error {
	id := r.PathValue("id")
	out := map[string]any{"case_id": id, "payout": nil, "attempts": []attemptView{}}
	err := a.tx(r.Context(), func(tx pgx.Tx) error {
		var exists bool
		if err := tx.QueryRow(r.Context(), `SELECT EXISTS (SELECT 1 FROM applications WHERE id=$1)`, id).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			return fail(http.StatusNotFound, "no such case")
		}
		var p payoutView
		err := tx.QueryRow(r.Context(), `SELECT p.id, p.status, p.rail, p.amount::float8, p.tx_ref, p.pending_at FROM payouts p
			JOIN decisions d ON d.id=p.decision_id WHERE d.application_id=$1 ORDER BY p.created_at DESC LIMIT 1`, id).
			Scan(&p.ID, &p.Status, &p.Rail, &p.AmountUSD, &p.TxRef, &p.PendingAt)
		switch {
		case err == nil:
			out["payout"] = p
			rows, err := tx.Query(r.Context(), `SELECT attempt, provider, state, raw_status, reason, provider_ref, amount_local_minor, currency,
				fx_rate, fx_as_of, poll_count, conflict, created_at, updated_at FROM payout_provider_events WHERE payout_id=$1 ORDER BY attempt`, p.ID)
			if err != nil {
				return err
			}
			defer rows.Close()
			attempts := []attemptView{}
			for rows.Next() {
				var at attemptView
				if err := rows.Scan(&at.Attempt, &at.Provider, &at.State, &at.RawStatus, &at.Reason, &at.ProviderRef, &at.AmountLocalMinor, &at.Currency,
					&at.FXRate, &at.FXAsOf, &at.Polls, &at.Conflict, &at.CreatedAt, &at.UpdatedAt); err != nil {
					return err
				}
				attempts = append(attempts, at)
			}
			if err := rows.Err(); err != nil {
				return err
			}
			out["attempts"] = attempts
		case err != pgx.ErrNoRows:
			return err
		}
		var m messagesView
		if err := tx.QueryRow(r.Context(), `SELECT COUNT(*), COUNT(*) FILTER (WHERE at > now() - interval '24 hours'), MAX(at) FROM sms_sends WHERE application_id=$1`, id).
			Scan(&m.Total, &m.Last24, &m.LastAt); err != nil {
			return err
		}
		out["messages"] = m
		return nil
	})
	if err != nil {
		return err
	}
	lib.WriteJSON(w, http.StatusOK, out)
	return nil
}
