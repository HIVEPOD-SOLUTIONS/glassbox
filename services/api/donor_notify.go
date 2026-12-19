package main

// Email notices for donors who ask for them (docs/donor-accounts.md, "Notices"): a receipt when a gift is recorded on their account, and a note
// when a payout draws on their gift. Both are off by default and go only to a verified address on the account. A notice is written to
// donor_notifications in the transaction of the event it reports, and a worker sends it afterwards, so the event never waits on the mail and a
// crash neither loses a notice nor sends it twice. What a notice says is deliberately small: an amount, a programme, a date and the gift's own
// tracking link. It never names a recipient, a case or a payout provider.

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"glassbox/lib"
)

const (
	noticeEvery       = 15 * time.Second
	noticeMaxAttempts = 5
)

func (a *App) noticesOn() bool { return a.donors != nil && a.donors.mailer != nil }

// enqueueDonorNotice writes a notice for the donor if they have this kind switched on and a verified address. It is a no-op otherwise, and
// for a notice already written (the unique index), so it is safe to call from an event that may repeat.
func (a *App) enqueueDonorNotice(ctx context.Context, tx pgx.Tx, kind, donorID, donationID, payoutID string, cents int64) error {
	// The same two events also go out as a text or a push to a donor who switched those on (notify.go); their email is this file's.
	if a.notifierOn() && donorID != "" {
		var program string
		if donationID != "" {
			_ = tx.QueryRow(ctx, `SELECT program FROM donations WHERE id=$1`, donationID).Scan(&program)
		}
		ev, dedupe := "gift_receipt", donationID
		if kind == "used" {
			ev, dedupe = "gift_used", payoutID+":"+donationID
		}
		if err := a.notify(ctx, tx, kindDonor, donorID, ev, map[string]any{"cents": cents, "program": program}, dedupe); err != nil {
			return err
		}
	}
	if !a.noticesOn() || donorID == "" {
		return nil
	}
	_, err := tx.Exec(ctx, `INSERT INTO donor_notifications (id, charity_id, donor_id, kind, donation_id, payout_id, amount_cents)
		SELECT $1, $2, d.id, $3, NULLIF($5,''), NULLIF($6,''), $7 FROM donors d
		WHERE d.id=$4 AND d.email_verified_at IS NOT NULL AND ($3='receipt' AND d.notify_receipt OR $3='used' AND d.notify_used)
		ON CONFLICT DO NOTHING`, newToken("dnt_"), a.charityID, kind, donorID, donationID, payoutID, cents)
	return err
}

// runDonorNotices sends pending notices until ctx ends.
func (a *App) runDonorNotices(ctx context.Context) {
	t := time.NewTicker(noticeEvery)
	defer t.Stop()
	for {
		a.sendDonorNotices(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// sendDonorNotices takes one pass over the pending notices. Each is handled on its own row lock, so two replicas never send the same one.
func (a *App) sendDonorNotices(ctx context.Context) {
	if !a.noticesOn() {
		return
	}
	var ids []string
	if err := a.tx(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT id FROM donor_notifications WHERE status='pending' AND (next_at IS NULL OR next_at <= now()) ORDER BY created_at LIMIT 25`)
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
		log.Printf("donor notices: could not list: %v", err)
		return
	}
	for _, id := range ids {
		if ctx.Err() != nil {
			return
		}
		if err := a.sendOneNotice(ctx, id); err != nil {
			log.Printf("donor notices: %s: %v", id, err)
		}
	}
}

func (a *App) sendOneNotice(ctx context.Context, id string) error {
	return a.tx(ctx, func(tx pgx.Tx) error {
		var kind, donorID, status string
		var donationID, payoutID *string
		var cents int64
		var attempts int
		err := tx.QueryRow(ctx, `SELECT kind, donor_id, donation_id, payout_id, amount_cents, status, attempts FROM donor_notifications WHERE id=$1 FOR UPDATE SKIP LOCKED`, id).
			Scan(&kind, &donorID, &donationID, &payoutID, &cents, &status, &attempts)
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && status != "pending") {
			return nil // another replica has it, or it is done
		}
		if err != nil {
			return err
		}
		skip := func(why string) error {
			_, err := tx.Exec(ctx, `UPDATE donor_notifications SET status='skipped', last_error=$2 WHERE id=$1`, id, why)
			return err
		}
		var enc []byte
		var verified *time.Time
		var wantReceipt, wantUsed bool
		if err := tx.QueryRow(ctx, `SELECT email_enc, email_verified_at, notify_receipt, notify_used FROM donors WHERE id=$1`, donorID).Scan(&enc, &verified, &wantReceipt, &wantUsed); err != nil {
			return err
		}
		// Re-read what the donor wants now: a switch turned off, or an address removed, since the notice was written stops it.
		if verified == nil || len(enc) == 0 || (kind == "receipt" && !wantReceipt) || (kind == "used" && !wantUsed) {
			return skip("the donor turned this off or has no verified address")
		}
		b, err := a.vault.Open(enc, "donor-email:"+donorID)
		if err != nil {
			return skip("the address could not be read")
		}
		var program, chainTx string
		var at time.Time
		var linkEnc []byte
		if donationID != nil {
			if err := tx.QueryRow(ctx, `SELECT program, created_at, COALESCE(chain_tx,''), tracking_token_enc FROM donations WHERE id=$1`, *donationID).Scan(&program, &at, &chainTx, &linkEnc); err != nil {
				return err
			}
		}
		link := a.noticeLink(donorID, donationID, linkEnc)
		subject, body := composeNotice(kind, program, cents, at, chainTx, link)

		sendCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		if err := a.donors.mailer.Send(sendCtx, string(b), subject, body); err != nil {
			attempts++
			next := time.Duration(1<<attempts) * time.Minute
			st := "pending"
			if attempts >= noticeMaxAttempts {
				st = "failed"
			}
			_, uerr := tx.Exec(ctx, `UPDATE donor_notifications SET attempts=$2, status=$3, last_error='the email could not be sent', next_at=now() + make_interval(secs => $4::double precision) WHERE id=$1`, id, attempts, st, next.Seconds())
			return uerr
		}
		_, err = tx.Exec(ctx, `UPDATE donor_notifications SET status='sent', sent_at=now(), attempts=attempts+1, last_error=NULL WHERE id=$1`, id)
		return err
	})
}

// noticeLink is the page the notice points to: the gift's own tracking page when the account holds its link, else the account page.
func (a *App) noticeLink(donorID string, donationID *string, linkEnc []byte) string {
	site := a.donors.siteURL
	if site == "" {
		return ""
	}
	if donationID != nil && len(linkEnc) > 0 {
		if t, err := a.vault.Open(linkEnc, "donation-link:"+*donationID); err == nil {
			return site + "/track/" + string(t)
		}
	}
	return site + "/account"
}

func composeNotice(kind, program string, cents int64, at time.Time, chainTx, link string) (subject, body string) {
	usd := fmt.Sprintf("$%d.%02d", cents/100, cents%100)
	var sb strings.Builder
	switch kind {
	case "receipt":
		subject = "Your Glassbox gift receipt"
		fmt.Fprintf(&sb, "Thank you. Your gift of %s to %s was recorded on %s UTC.\n", usd, program, at.UTC().Format("2 Jan 2006, 15:04"))
		if chainTx != "" {
			fmt.Fprintf(&sb, "\nChain transaction: %s\n", chainTx)
		}
		if link != "" {
			fmt.Fprintf(&sb, "\nSee where your gift goes (this link is private to you, so keep it to yourself):\n%s\n", link)
		}
	default:
		subject = "Your gift helped fund a payout"
		fmt.Fprintf(&sb, "A payout was sent that drew on your gift to %s. Your share of it was %s.\n", program, usd)
		sb.WriteString("\nNames and contact details of the people we help are never shared, with donors or anyone.\n")
		if link != "" {
			fmt.Fprintf(&sb, "\nThe decisions and payouts your gift funds, and the signed record of each (private to you):\n%s\n", link)
		}
	}
	sb.WriteString("\nYou get this because you turned it on in your Glassbox account. You can turn it off under My account, Email notices.\n")
	return subject, sb.String()
}

// donorNotices is POST /v1/donor/notifications {"receipt": bool, "used": bool}: either field may be left out to keep it as it is. Turning one
// on needs a verified email on the account.
func (a *App) donorNotices(w http.ResponseWriter, r *http.Request, d donorSess) error {
	var in struct {
		Receipt *bool `json:"receipt"`
		Used    *bool `json:"used"`
	}
	if !lib.ReadJSON(w, r, &in) {
		return nil
	}
	if in.Receipt == nil && in.Used == nil {
		return fail(http.StatusBadRequest, "say which notice to change: receipt or used")
	}
	var receipt, used bool
	err := a.tx(r.Context(), func(tx pgx.Tx) error {
		var verified bool
		if err := tx.QueryRow(r.Context(), `SELECT email_verified_at IS NOT NULL, notify_receipt, notify_used FROM donors WHERE id=$1 FOR UPDATE`, d.id).Scan(&verified, &receipt, &used); err != nil {
			return err
		}
		if in.Receipt != nil {
			receipt = *in.Receipt
		}
		if in.Used != nil {
			used = *in.Used
		}
		if (receipt || used) && (!verified || !a.noticesOn()) {
			return fail(http.StatusConflict, "add and confirm an email address first: notices go only to a verified address")
		}
		if _, err := tx.Exec(r.Context(), `UPDATE donors SET notify_receipt=$2, notify_used=$3 WHERE id=$1`, d.id, receipt, used); err != nil {
			return err
		}
		return a.donorEvent(r.Context(), tx, d.id, "notices_changed", fmt.Sprintf("receipt=%v used=%v", receipt, used))
	})
	if err != nil {
		return err
	}
	lib.WriteJSON(w, http.StatusOK, map[string]any{"receipt": receipt, "used": used})
	return nil
}
