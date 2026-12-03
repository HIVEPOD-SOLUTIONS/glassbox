package main

import (
	"encoding/base64"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"glassbox/lib"
)

// Endpoints for asynchronous payout rails (mobile money). The gateway is the only caller. They
// persist the provider state machine (payout_provider_events, migration 0007), release the
// recipient's phone number to the gateway for exactly one purpose, and report the rolling daily total.

// mobileRecipient reveals, to the gateway only, the phone number and salt behind a case's recipient
// commitment so the gateway can check the commitment and pay a mobile wallet. Like chainRecipient it
// answers 404 unless the case has an issued approval and no payout already sent, so it cannot list
// recipients or read a number after the money has moved. The number never appears in a log or error.
func (a *App) mobileRecipient(w http.ResponseWriter, r *http.Request) error {
	caseID := r.URL.Query().Get("case_id")
	if caseID == "" {
		return fail(http.StatusBadRequest, "case_id is required")
	}
	out := map[string]string{}
	err := a.tx(r.Context(), func(tx pgx.Tx) error {
		var rcpID string
		var saltEnc, phoneEnc, nameEnc []byte
		var addr *string
		if err := tx.QueryRow(r.Context(), `SELECT r.id, r.salt_enc, r.phone_enc, r.name_enc, r.payout_address FROM applications ap JOIN recipients r ON r.id=ap.recipient_id WHERE ap.id=$1`, caseID).
			Scan(&rcpID, &saltEnc, &phoneEnc, &nameEnc, &addr); err != nil {
			return err
		}
		_, decisionID, _, err := a.loadApproval(r.Context(), tx, caseID)
		if err != nil {
			return err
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
		phone, err := a.vault.Open(phoneEnc, rcpID)
		if err != nil {
			return err
		}
		if len(phone) == 0 {
			return pgx.ErrNoRows
		}
		out["phone"], out["salt"], out["recipient_id"] = string(phone), base64.StdEncoding.EncodeToString(salt), rcpID
		// The middle input of the commitment: the chain address when one is set, else the row id.
		out["commitment_input"] = rcpID
		if addr != nil {
			out["commitment_input"] = *addr
		}
		if len(nameEnc) > 0 {
			if name, err := a.vault.Open(nameEnc, rcpID); err == nil && len(name) > 0 {
				out["name"] = string(name)
			}
		}
		return nil
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return fail(http.StatusNotFound, "no mobile recipient for this case")
	}
	if err != nil {
		return err
	}
	w.Header().Set("Cache-Control", "no-store")
	lib.WriteJSON(w, http.StatusOK, out)
	return nil
}

// ProviderEvent is one provider request for a payout.
type ProviderEvent struct {
	PayoutID         string  `json:"payout_id"`
	CaseID           string  `json:"case_id,omitempty"`
	AmountUSD        float64 `json:"amount_usd,omitempty"`
	Commitment       string  `json:"recipient_commitment,omitempty"`
	PayoutStatus     string  `json:"payout_status,omitempty"`
	Attempt          int     `json:"attempt"`
	Provider         string  `json:"provider"`
	WireRef          string  `json:"wire_ref,omitempty"`
	ProviderRef      string  `json:"provider_ref,omitempty"`
	State            string  `json:"state"`
	RawStatus        string  `json:"raw_status,omitempty"`
	Reason           string  `json:"reason,omitempty"`
	AmountLocalMinor int64   `json:"amount_local_minor"`
	Currency         string  `json:"currency"`
	FXRate           string  `json:"fx_rate,omitempty"`
	FXAsOf           string  `json:"fx_as_of,omitempty"`
	PollCount        int     `json:"poll_count"`
	LastPolledAt     *string `json:"last_polled_at,omitempty"`
	LogIndex         *int64  `json:"log_index,omitempty"`
	Conflict         bool    `json:"conflict,omitempty"`
	CreatedAt        string  `json:"created_at,omitempty"`
	UpdatedAt        string  `json:"updated_at,omitempty"`
}

const eventCols = `e.payout_id, e.attempt, e.provider, COALESCE(e.wire_ref,''), COALESCE(e.provider_ref,''), e.state, COALESCE(e.raw_status,''), COALESCE(e.reason,''),
	e.amount_local_minor, e.currency, COALESCE(e.fx_rate,''), COALESCE(e.fx_as_of,''), e.poll_count, e.last_polled_at, e.log_index, e.conflict, e.created_at, e.updated_at,
	d.application_id, p.amount::float8, p.status, COALESCE(ap.payload->>'recipient_commitment','')`

const eventFrom = ` FROM payout_provider_events e JOIN payouts p ON p.id=e.payout_id JOIN decisions d ON d.id=p.decision_id
	LEFT JOIN approvals ap ON ap.decision_id=p.decision_id`

func scanEvent(row pgx.Row) (ProviderEvent, error) {
	var e ProviderEvent
	var polled *time.Time
	var created, updated time.Time
	err := row.Scan(&e.PayoutID, &e.Attempt, &e.Provider, &e.WireRef, &e.ProviderRef, &e.State, &e.RawStatus, &e.Reason,
		&e.AmountLocalMinor, &e.Currency, &e.FXRate, &e.FXAsOf, &e.PollCount, &polled, &e.LogIndex, &e.Conflict, &created, &updated,
		&e.CaseID, &e.AmountUSD, &e.PayoutStatus, &e.Commitment)
	if polled != nil {
		s := polled.UTC().Format(time.RFC3339Nano)
		e.LastPolledAt = &s
	}
	e.CreatedAt = created.UTC().Format(time.RFC3339Nano)
	e.UpdatedAt = updated.UTC().Format(time.RFC3339Nano)
	return e, err
}

// providerBegin opens the one provider request a payout may have in flight. Under the payout row's
// lock it returns the existing request when one is open or confirmed (existing=true: the caller must
// not submit again), and creates the next attempt only when the previous one failed definitively.
func (a *App) providerBegin(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Provider         string `json:"provider"`
		AmountLocalMinor int64  `json:"amount_local_minor"`
		Currency         string `json:"currency"`
		FXRate           string `json:"fx_rate"`
		FXAsOf           string `json:"fx_as_of"`
	}
	if !lib.ReadJSON(w, r, &in) {
		return nil
	}
	if in.Provider == "" || in.AmountLocalMinor <= 0 || len(in.Currency) < 3 || len(in.Currency) > 8 {
		return fail(http.StatusBadRequest, "provider, amount_local_minor and currency are required")
	}
	id := r.PathValue("id")
	var out ProviderEvent
	existing := false
	err := a.tx(r.Context(), func(tx pgx.Tx) error {
		var status string
		if err := tx.QueryRow(r.Context(), `SELECT status FROM payouts WHERE id=$1 FOR UPDATE`, id).Scan(&status); err != nil {
			return err
		}
		if status != "pending" {
			return fail(http.StatusConflict, "payout is %s", status)
		}
		var conflicted bool
		if err := tx.QueryRow(r.Context(), `SELECT EXISTS (SELECT 1 FROM payout_provider_events WHERE payout_id=$1 AND conflict)`, id).Scan(&conflicted); err != nil {
			return err
		}
		if conflicted {
			return fail(http.StatusConflict, "a provider reported success after an earlier request for this payout was called failed: it may already have been paid, so no new request is opened until a person has checked")
		}
		var attempt int
		var state string
		var abandoned bool
		err := tx.QueryRow(r.Context(), `SELECT attempt, state, (state='initiated' AND wire_ref IS NULL AND created_at < now() - interval '60 seconds')
			FROM payout_provider_events WHERE payout_id=$1 ORDER BY attempt DESC LIMIT 1`, id).Scan(&attempt, &state, &abandoned)
		next := 1
		switch {
		case errors.Is(err, pgx.ErrNoRows):
		case err != nil:
			return err
		case abandoned:
			// The gateway records the wire reference BEFORE it contacts the provider, so an attempt that
			// has none, a minute after it began, never reached the provider (its begin response was lost, or
			// the gateway died between begin and the next step). Nothing was sent: fail it, and this is a
			// new attempt, instead of reporting an open attempt that nothing will ever settle.
			if _, err := tx.Exec(r.Context(), `UPDATE payout_provider_events SET state='failed', reason='the provider request was never sent', updated_at=now() WHERE payout_id=$1 AND attempt=$2`, id, attempt); err != nil {
				return err
			}
			next = attempt + 1
		case state != "failed":
			existing = true
			next = attempt
		default:
			next = attempt + 1
		}
		if !existing {
			if _, err := tx.Exec(r.Context(), `INSERT INTO payout_provider_events (id, charity_id, payout_id, attempt, provider, state, amount_local_minor, currency, fx_rate, fx_as_of)
				VALUES ($1,$2,$3,$4,$5,'initiated',$6,$7,NULLIF($8,''),NULLIF($9,''))`,
				lib.NewID("ppe"), a.charityID, id, next, in.Provider, in.AmountLocalMinor, in.Currency, in.FXRate, in.FXAsOf); err != nil {
				return err
			}
		}
		out, err = scanEvent(tx.QueryRow(r.Context(), `SELECT `+eventCols+eventFrom+` WHERE e.payout_id=$1 AND e.attempt=$2`, id, next))
		return err
	})
	if err != nil {
		return err
	}
	lib.WriteJSON(w, http.StatusOK, map[string]any{"existing": existing, "event": out})
	return nil
}

var allowedTransition = map[string]map[string]bool{
	"initiated": {"initiated": true, "pending": true, "failed": true, "unknown": true, "confirmed": true},
	"pending":   {"pending": true, "confirmed": true, "failed": true, "unknown": true},
	"unknown":   {"unknown": true, "pending": true, "confirmed": true, "failed": true},
	"confirmed": {"confirmed": true},
	"failed":    {"failed": true},
}

func clip(s string, n int) string {
	if len(s) > n {
		s = strings.ToValidUTF8(s[:n], "")
	}
	return s
}

// providerUpdate moves one attempt along its state machine. A terminal state never changes: a
// provider that later contradicts it sets conflict (a person must look) and nothing else. The
// answer's changed is true only for the call that moved the attempt into its new state, so when a
// webhook and the reconciler race to confirm, exactly one of them settles.
func (a *App) providerUpdate(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Attempt     int     `json:"attempt"`
		State       string  `json:"state"`
		WireRef     *string `json:"wire_ref"`
		ProviderRef *string `json:"provider_ref"`
		RawStatus   *string `json:"raw_status"`
		Reason      *string `json:"reason"`
		LogIndex    *int64  `json:"log_index"`
		Polled      bool    `json:"polled"`
	}
	if !lib.ReadJSON(w, r, &in) {
		return nil
	}
	if _, ok := allowedTransition[in.State]; !ok || in.Attempt < 1 {
		return fail(http.StatusBadRequest, "attempt and a valid state are required")
	}
	id := r.PathValue("id")
	var out ProviderEvent
	changed := false
	err := a.tx(r.Context(), func(tx pgx.Tx) error {
		var cur string
		if err := tx.QueryRow(r.Context(), `SELECT state FROM payout_provider_events WHERE payout_id=$1 AND attempt=$2 FOR UPDATE`, id, in.Attempt).Scan(&cur); err != nil {
			return err
		}
		next, conflict := in.State, false
		if !allowedTransition[cur][in.State] {
			next, conflict = cur, true
			if cur != "confirmed" && cur != "failed" {
				return fail(http.StatusConflict, "cannot move from %s to %s", cur, in.State)
			}
		}
		// A terminal state is final: only a log index (confirmed) or a conflict flag may still be set.
		terminal := cur == "confirmed" || cur == "failed"
		changed = next != cur
		set := func(p *string, max int) *string {
			if p == nil || terminal {
				return nil
			}
			s := clip(*p, max)
			return &s
		}
		if _, err := tx.Exec(r.Context(), `UPDATE payout_provider_events SET state=$3,
				wire_ref=COALESCE($4, wire_ref), provider_ref=COALESCE($5, provider_ref), raw_status=COALESCE($6, raw_status), reason=COALESCE($7, reason),
				log_index=COALESCE($8, log_index), conflict = conflict OR $9,
				poll_count = poll_count + $10, last_polled_at = CASE WHEN $10 > 0 THEN now() ELSE last_polled_at END, updated_at=now()
			WHERE payout_id=$1 AND attempt=$2`,
			id, in.Attempt, next, set(in.WireRef, 128), set(in.ProviderRef, 128), set(in.RawStatus, 80), set(in.Reason, 300), in.LogIndex, conflict, boolInt(in.Polled)); err != nil {
			return err
		}
		var err error
		out, err = scanEvent(tx.QueryRow(r.Context(), `SELECT `+eventCols+eventFrom+` WHERE e.payout_id=$1 AND e.attempt=$2`, id, in.Attempt))
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return fail(http.StatusNotFound, "no such provider request")
	}
	if err != nil {
		return err
	}
	lib.WriteJSON(w, http.StatusOK, map[string]any{"changed": changed, "event": out})
	return nil
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// providerOpen lists the requests the gateway's settlement worker still has to resolve: not yet
// terminal, or confirmed with the payout not yet completed (a restart between the two steps).
func (a *App) providerOpen(w http.ResponseWriter, r *http.Request) error {
	out := []ProviderEvent{}
	err := a.tx(r.Context(), func(tx pgx.Tx) error {
		rows, err := tx.Query(r.Context(), `SELECT `+eventCols+eventFrom+` WHERE p.status='pending' AND e.state IN ('initiated','pending','unknown','confirmed') ORDER BY e.created_at LIMIT 500`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			e, err := scanEvent(rows)
			if err != nil {
				return err
			}
			out = append(out, e)
		}
		return rows.Err()
	})
	if err != nil {
		return err
	}
	lib.WriteJSON(w, http.StatusOK, out)
	return nil
}

// providerLookup finds the request a provider reference belongs to, for webhooks. It answers 404 for
// anything unknown; the gateway treats that as "not ours" and still answers the provider 200.
func (a *App) providerLookup(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	provider, wire, pref := q.Get("provider"), q.Get("wire_ref"), q.Get("provider_ref")
	if provider == "" || (wire == "" && pref == "") {
		return fail(http.StatusBadRequest, "provider and wire_ref or provider_ref are required")
	}
	var out ProviderEvent
	err := a.tx(r.Context(), func(tx pgx.Tx) error {
		var err error
		out, err = scanEvent(tx.QueryRow(r.Context(), `SELECT `+eventCols+eventFrom+` WHERE e.provider=$1 AND (e.wire_ref=NULLIF($2,'') OR e.provider_ref=NULLIF($3,'')) ORDER BY e.created_at DESC LIMIT 1`, provider, wire, pref))
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return fail(http.StatusNotFound, "unknown reference")
	}
	if err != nil {
		return err
	}
	lib.WriteJSON(w, http.StatusOK, out)
	return nil
}

// dailyTotalCents is what the charity has paid out or has pending in the last 24 hours, on every
// rail, optionally leaving one payout out (the one about to be sent).
func dailyTotalCents(r *http.Request, tx pgx.Tx, exclude string) (int64, error) {
	var c int64
	err := tx.QueryRow(r.Context(), `SELECT COALESCE(SUM(round(amount*100)),0)::bigint FROM payouts WHERE status IN ('sent','pending') AND id <> $1 AND created_at > now() - interval '24 hours'`, exclude).Scan(&c)
	return c, err
}

func (a *App) dailyTotal(w http.ResponseWriter, r *http.Request) error {
	var c int64
	err := a.tx(r.Context(), func(tx pgx.Tx) (err error) {
		c, err = dailyTotalCents(r, tx, r.URL.Query().Get("exclude"))
		return
	})
	if err != nil {
		return err
	}
	lib.WriteJSON(w, http.StatusOK, map[string]int64{"total_cents": c})
	return nil
}
