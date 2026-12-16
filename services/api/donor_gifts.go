package main

// The gifts a donor account holds, adding a gift made earlier to an account, and getting a lost tracking link back without an account.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"glassbox/lib"
)

// donorGifts is GET /v1/donor/gifts: every gift made from or added to this account, with the tracking link of each (the account keeps them
// sealed, so none has to be saved by hand), and any payment that is not recorded yet.
func (a *App) donorGifts(w http.ResponseWriter, r *http.Request, d donorSess) error {
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	if a.chainVerify != nil {
		a.reconcileDonorPayments(ctx, d.id)
	}
	gifts := []map[string]any{}
	pending := []map[string]any{}
	type missing struct{ id string }
	var needLink []missing
	err := a.tx(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT id, program, amount::float8, currency, created_at, chain_tx, tracking_token_enc FROM donations WHERE donor_id=$1 ORDER BY created_at DESC, id`, d.id)
		if err != nil {
			return err
		}
		for rows.Next() {
			var id, program, currency string
			var amount float64
			var at time.Time
			var chainTx *string
			var enc []byte
			if err := rows.Scan(&id, &program, &amount, &currency, &at, &chainTx, &enc); err != nil {
				rows.Close()
				return err
			}
			g := map[string]any{"donation_id": id, "program": program, "amount": fmt.Sprintf("%.2f", amount), "currency": currency, "at": at.UTC().Format(time.RFC3339)}
			if chainTx != nil {
				g["tx_hash"] = *chainTx
			}
			if len(enc) > 0 {
				if b, err := a.vault.Open(enc, "donation-link:"+id); err == nil {
					g["tracking_token"] = string(b)
				}
			}
			if g["tracking_token"] == nil {
				needLink = append(needLink, missing{id})
			}
			gifts = append(gifts, g)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		ps, err := tx.Query(ctx, `SELECT id, program, amount_cents, status, COALESCE(deposit_tx,''), created_at FROM donor_payments WHERE donor_id=$1 AND status <> 'recorded' ORDER BY created_at DESC LIMIT 20`, d.id)
		if err != nil {
			return err
		}
		defer ps.Close()
		for ps.Next() {
			var id, program, status, hash string
			var c int64
			var at time.Time
			if err := ps.Scan(&id, &program, &c, &status, &hash, &at); err != nil {
				return err
			}
			p := map[string]any{"id": id, "program": program, "amount": fmt.Sprintf("%.2f", float64(c)/100), "status": status, "at": at.UTC().Format(time.RFC3339)}
			if hash != "" {
				p["tx_hash"] = hash
			}
			pending = append(pending, p)
		}
		return ps.Err()
	})
	if err != nil {
		return err
	}
	// A gift added to the account without its link (the donor typed a payment reference) gets one made for it now.
	for _, m := range needLink {
		tok, err := a.addDonationLink(ctx, m.id)
		if err != nil {
			return err
		}
		if err := a.tx(ctx, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `UPDATE donations SET tracking_token_enc=$2 WHERE id=$1 AND donor_id=$3`, m.id, a.vault.Seal([]byte(tok), "donation-link:"+m.id), d.id)
			return err
		}); err != nil {
			return err
		}
		for _, g := range gifts {
			if g["donation_id"] == m.id {
				g["tracking_token"] = tok
			}
		}
	}
	lib.WriteJSON(w, http.StatusOK, map[string]any{"gifts": gifts, "pending": pending})
	return nil
}

// donorClaim is POST /v1/donor/claim {"tracking_token"}: a gift made without an account is added to this one by the link its donor was given.
func (a *App) donorClaim(w http.ResponseWriter, r *http.Request, d donorSess) error {
	var in struct {
		TrackingToken string `json:"tracking_token"`
	}
	if !lib.ReadJSON(w, r, &in) {
		return nil
	}
	tok := strings.TrimSpace(in.TrackingToken)
	if i := strings.LastIndex(tok, "/"); i >= 0 { // a pasted link works as well as the bare token
		tok = tok[i+1:]
	}
	if !strings.HasPrefix(tok, "trk_") || len(tok) > 120 {
		return fail(http.StatusBadRequest, "paste the tracking link or the code that starts with trk_")
	}
	err := a.tx(r.Context(), func(tx pgx.Tx) error {
		var id string
		var owner *string
		err := tx.QueryRow(r.Context(), `SELECT id, donor_id FROM donations WHERE tracking_token_hash=$1 AND primary_link_revoked_at IS NULL
			UNION ALL SELECT dn.id, dn.donor_id FROM donation_links l JOIN donations dn ON dn.id=l.donation_id WHERE l.token_hash=$1 AND l.revoked_at IS NULL LIMIT 1`, hashToken(tok)).Scan(&id, &owner)
		if errors.Is(err, pgx.ErrNoRows) {
			return fail(http.StatusNotFound, "no gift has that link")
		}
		if err != nil {
			return err
		}
		if owner != nil && *owner != d.id {
			return fail(http.StatusConflict, "that gift already belongs to another account")
		}
		if _, err := tx.Exec(r.Context(), `UPDATE donations SET donor_id=$2, tracking_token_enc=$3 WHERE id=$1`, id, d.id, a.vault.Seal([]byte(tok), "donation-link:"+id)); err != nil {
			return err
		}
		return a.donorEvent(r.Context(), tx, d.id, "gift_claimed", id)
	})
	if err != nil {
		return err
	}
	lib.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
	return nil
}

// recoverLink is POST /v1/donations/recover-link {"payment_ref","amount"}: a donor who lost the link of a gift made without an account gives
// the payment's own reference (the transaction hash, or the provider's id) and its amount, and gets a new link. Every earlier link stops
// opening the page (a lost link may also have been found); the public log keeps the first link's hash as the record of the gift. A
// transaction hash is public, so anyone who knows it and the amount could replace a donor's link: the donor then recovers again.
func (a *App) recoverLink(w http.ResponseWriter, r *http.Request) error {
	if !donorLinkLimit.allow(a.clientIP(r)) {
		return fail(http.StatusTooManyRequests, "too many attempts; wait a while and try again")
	}
	var in struct {
		PaymentRef string  `json:"payment_ref"`
		Amount     float64 `json:"amount"`
	}
	if !lib.ReadJSON(w, r, &in) {
		return nil
	}
	refused := fail(http.StatusNotFound, "no gift matches that reference and amount")
	ref := normalisePaymentRef(in.PaymentRef)
	if ref == "" || !(in.Amount > 0) {
		return refused
	}
	var id string
	err := a.tx(r.Context(), func(tx pgx.Tx) error {
		return tx.QueryRow(r.Context(), `SELECT id FROM donations WHERE charity_id=$1 AND payment_ref=$2 AND amount=$3::numeric`, a.charityID, ref, fmt.Sprintf("%.2f", in.Amount)).Scan(&id)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return refused
	}
	if err != nil {
		return err
	}
	tok := newToken("trk_")
	err = a.tx(r.Context(), func(tx pgx.Tx) error {
		if _, err := tx.Exec(r.Context(), `UPDATE donations SET primary_link_revoked_at=COALESCE(primary_link_revoked_at, now()) WHERE id=$1`, id); err != nil {
			return err
		}
		if _, err := tx.Exec(r.Context(), `UPDATE donation_links SET revoked_at=now() WHERE donation_id=$1 AND revoked_at IS NULL`, id); err != nil {
			return err
		}
		if _, err := tx.Exec(r.Context(), `INSERT INTO donation_links (token_hash, charity_id, donation_id) VALUES ($1,$2,$3)`, hashToken(tok), a.charityID, id); err != nil {
			return err
		}
		// An account that holds the gift keeps the new link, so its page still opens from there.
		_, err := tx.Exec(r.Context(), `UPDATE donations SET tracking_token_enc=$2 WHERE id=$1 AND donor_id IS NOT NULL`, id, a.vault.Seal([]byte(tok), "donation-link:"+id))
		return err
	})
	if err != nil {
		return err
	}
	lib.WriteJSON(w, http.StatusOK, map[string]any{"donation_id": id, "tracking_token": tok})
	return nil
}
