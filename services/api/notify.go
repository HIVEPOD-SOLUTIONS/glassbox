package main

// Notifications for every role (docs/notifications.md, "Every role"). Anything that happens writes a row to notify_outbox in the transaction of the
// event, and one notify_deliveries row for each channel (email, text, push) the person has switched on. A worker sends the deliveries afterwards, so
// the event never waits on a mail server and a crash neither loses a message nor sends it twice.
//
// Who gets what is the person's own choice, at two levels: a switch per channel (off until they turn it on) and, inside a channel, a switch per event.
// What the platform has configured (a mailer, an SMS sender, push keys, EMAIL_ENABLED and SMS_ENABLED) only decides whether a channel can be used. It
// never turns one on for anyone. The worker reads the switches again when it sends, so one turned off after the event stops the message.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	notifyEvery       = 10 * time.Second
	notifySweepEvery  = time.Minute
	notifyMaxAttempts = 5
)

type subject struct{ kind, id string }

func (a *App) notifierOn() bool { return a.notifier != nil }

// channelState is the person's own switch for a channel, and whether there is somewhere to send to: a verified address, a number, or a browser.
func (a *App) channelState(ctx context.Context, tx pgx.Tx, s subject, ch string) (on, has bool, err error) {
	switch {
	case s.kind == kindApplicant && ch == "email":
		err = tx.QueryRow(ctx, `SELECT notify_email, email_enc IS NOT NULL FROM recipients WHERE id=$1`, s.id).Scan(&on, &has)
		return on, has, ignoreNoRows(err)
	case s.kind == kindApplicant && ch == "sms":
		err = tx.QueryRow(ctx, `SELECT notify_sms, phone_enc IS NOT NULL FROM recipients WHERE id=$1`, s.id).Scan(&on, &has)
		return on, has, ignoreNoRows(err)
	}
	if err = tx.QueryRow(ctx, `SELECT COALESCE((SELECT enabled FROM notify_prefs WHERE subject_kind=$1 AND subject_id=$2 AND channel=$3), false)`, s.kind, s.id, ch).Scan(&on); err != nil {
		return false, false, err
	}
	var q string
	switch {
	case ch == "push":
		q = `SELECT count(*) > 0 FROM push_subscriptions WHERE subject_kind=$1 AND subject_id=$2`
	case s.kind == kindDonor && ch == "email":
		q = `SELECT email_verified_at IS NOT NULL AND email_enc IS NOT NULL FROM donors WHERE id=$2 AND $1='donor'`
	case s.kind == kindDonor && ch == "sms":
		q = `SELECT phone_enc IS NOT NULL FROM donors WHERE id=$2 AND $1='donor'`
	case s.kind == kindStaff && ch == "email":
		q = `SELECT email_enc IS NOT NULL FROM staff WHERE id=$2 AND $1='staff'`
	case s.kind == kindStaff && ch == "sms":
		q = `SELECT phone_enc IS NOT NULL FROM staff WHERE id=$2 AND $1='staff'`
	default:
		return on, false, nil
	}
	err = tx.QueryRow(ctx, q, s.kind, s.id).Scan(&has)
	return on, has, ignoreNoRows(err)
}

// channelActive: switched on by the person AND somewhere to send.
func (a *App) channelActive(ctx context.Context, tx pgx.Tx, s subject, ch string) (bool, error) {
	on, has, err := a.channelState(ctx, tx, s, ch)
	return on && has, err
}

func ignoreNoRows(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	return err
}

// eventOff reports whether the person switched this event off.
func (a *App) eventOff(ctx context.Context, tx pgx.Tx, s subject, event string) (bool, error) {
	var off bool
	err := tx.QueryRow(ctx, `SELECT COALESCE((SELECT NOT enabled FROM notify_event_prefs WHERE subject_kind=$1 AND subject_id=$2 AND event=$3), false)`, s.kind, s.id, event).Scan(&off)
	return off, err
}

// notify records an event for one person and queues a delivery on each channel they want and the platform has. It is a no-op for a channel nobody
// asked for, and for an event already recorded under the same dedupe key, so it is safe to call from something that may repeat. dedupe is what makes
// the event "the same one": a decision id, a payout id.
func (a *App) notify(ctx context.Context, tx pgx.Tx, kind, id, event string, params map[string]any, dedupe string) error {
	if !a.notifierOn() || id == "" {
		return nil
	}
	ev := eventByKey(event)
	if ev == nil || ev.Kind != kind {
		return fmt.Errorf("notify: %q is not an event for a %s", event, kind)
	}
	s := subject{kind, id}
	if off, err := a.eventOff(ctx, tx, s, event); err != nil || off {
		return err
	}
	var channels []string
	for _, ch := range notifyChannels {
		if ch == "email" && ev.NoEmail || !a.notifier.available(ch) {
			continue
		}
		on, err := a.channelActive(ctx, tx, s, ch)
		if err != nil {
			return err
		}
		if on {
			channels = append(channels, ch)
		}
	}
	if len(channels) == 0 {
		return nil
	}
	if dedupe == "" {
		dedupe = newToken("")
	}
	pj, _ := json.Marshal(params)
	oid := newToken("nob_")
	tag, err := tx.Exec(ctx, `INSERT INTO notify_outbox (id, charity_id, subject_kind, subject_id, event, params, dedupe) VALUES ($1,$2,$3,$4,$5,$6,$7) ON CONFLICT DO NOTHING`,
		oid, a.charityID, kind, id, event, pj, dedupe)
	if err != nil || tag.RowsAffected() == 0 {
		return err
	}
	for _, ch := range channels {
		if _, err := tx.Exec(ctx, `INSERT INTO notify_deliveries (id, charity_id, outbox_id, channel) VALUES ($1,$2,$3,$4)`, newToken("ndl_"), a.charityID, oid, ch); err != nil {
			return err
		}
	}
	return nil
}

// notifyStaff tells every member of staff with one of these roles. The same dedupe key is used for each, which is fine: it is per person.
func (a *App) notifyStaff(ctx context.Context, tx pgx.Tx, roles []string, event string, params map[string]any, dedupe string) error {
	if !a.notifierOn() {
		return nil
	}
	rows, err := tx.Query(ctx, `SELECT id FROM staff WHERE role = ANY($1)`, roles)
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
	for _, id := range ids {
		if err := a.notify(ctx, tx, kindStaff, id, event, params, dedupe); err != nil {
			return err
		}
	}
	return nil
}

// runNotifier sends pending deliveries, and looks for things that happen with time rather than through a request, until ctx ends.
func (a *App) runNotifier(ctx context.Context) {
	t := time.NewTicker(notifyEvery)
	defer t.Stop()
	var lastSweep time.Time
	for {
		a.sendDeliveries(ctx)
		if time.Since(lastSweep) >= notifySweepEvery {
			lastSweep = time.Now()
			if err := a.notifySweep(ctx); err != nil {
				log.Printf("notify: sweep: %v", err)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (a *App) sendDeliveries(ctx context.Context) {
	var ids []string
	if err := a.tx(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT id FROM notify_deliveries WHERE status='pending' AND (next_at IS NULL OR next_at <= now()) ORDER BY created_at LIMIT 50`)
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
		log.Printf("notify: could not list deliveries: %v", err)
		return
	}
	for _, id := range ids {
		if ctx.Err() != nil {
			return
		}
		if err := a.sendOneDelivery(ctx, id); err != nil {
			log.Printf("notify: %s: %v", id, err)
		}
	}
}

// pushRow is one browser to send to.
type pushRow struct {
	id string
	to pushTarget
}

func (a *App) sendOneDelivery(ctx context.Context, id string) error {
	return a.tx(ctx, func(tx pgx.Tx) error {
		var ch, status, kind, sid, event string
		var pj []byte
		var attempts int
		err := tx.QueryRow(ctx, `SELECT d.channel, d.status, d.attempts, o.subject_kind, o.subject_id, o.event, o.params
			FROM notify_deliveries d JOIN notify_outbox o ON o.id=d.outbox_id WHERE d.id=$1 FOR UPDATE OF d SKIP LOCKED`, id).Scan(&ch, &status, &attempts, &kind, &sid, &event, &pj)
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && status != "pending") {
			return nil // another replica has it, or it is done
		}
		if err != nil {
			return err
		}
		skip := func(why string) error {
			_, err := tx.Exec(ctx, `UPDATE notify_deliveries SET status='skipped', last_error=$2 WHERE id=$1`, id, why)
			return err
		}
		s := subject{kind, sid}
		ev := eventByKey(event)
		if ev == nil || !a.notifier.available(ch) {
			return skip("this channel is not available any more")
		}
		// What the person wants now, not when the event happened.
		if off, err := a.eventOff(ctx, tx, s, event); err != nil {
			return err
		} else if off {
			return skip("the person turned this event off")
		}
		if on, err := a.channelActive(ctx, tx, s, ch); err != nil {
			return err
		} else if !on {
			return skip("the person turned this channel off or removed the contact")
		}
		var params map[string]any
		_ = json.Unmarshal(pj, &params)
		subjectLine, text := ev.Subject, ev.Text(params)

		sendCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		var sendErr error
		switch ch {
		case "email":
			addr, err := a.contactFor(ctx, tx, s, "email")
			if err != nil || addr == "" {
				return skip("the address could not be read")
			}
			sendErr = a.notifier.mail.Send(sendCtx, addr, subjectLine, a.emailBody(s, text))
		case "sms":
			phone, err := a.contactFor(ctx, tx, s, "sms")
			if err != nil || phone == "" {
				return skip("the number could not be read")
			}
			var n int
			if err := tx.QueryRow(ctx, `SELECT count(*) FROM notify_deliveries d JOIN notify_outbox o ON o.id=d.outbox_id
				WHERE o.subject_kind=$1 AND o.subject_id=$2 AND d.channel='sms' AND d.status='sent' AND d.sent_at > now() - interval '24 hours'`, kind, sid).Scan(&n); err != nil {
				return err
			}
			if n >= a.notifier.smsMax {
				return skip("the daily limit of texts for this person was reached")
			}
			sendErr = a.notifier.sms.Send(sendCtx, phone, smsText(text))
		case "push":
			rows, err := a.pushRows(ctx, tx, s)
			if err != nil {
				return err
			}
			if len(rows) == 0 {
				return skip("no browser is subscribed any more")
			}
			payload, _ := json.Marshal(map[string]string{"title": subjectLine, "body": text, "url": a.noticeURL(s)})
			delivered := 0
			for _, r := range rows {
				switch err := a.notifier.push.Send(sendCtx, r.to, payload); {
				case err == nil:
					delivered++
				case errors.Is(err, errPushGone):
					if _, derr := tx.Exec(ctx, `DELETE FROM push_subscriptions WHERE id=$1`, r.id); derr != nil {
						return derr
					}
				default:
					sendErr = err
				}
			}
			if delivered > 0 {
				sendErr = nil
			} else if sendErr == nil {
				return skip("every subscribed browser has gone away")
			}
		}
		if sendErr != nil {
			attempts++
			st := "pending"
			if attempts >= notifyMaxAttempts {
				st = "failed"
			}
			next := time.Duration(1<<attempts) * time.Minute
			_, uerr := tx.Exec(ctx, `UPDATE notify_deliveries SET attempts=$2, status=$3, last_error=$4, next_at=now() + make_interval(secs => $5::double precision) WHERE id=$1`,
				id, attempts, st, "the "+ch+" could not be sent", next.Seconds())
			return uerr
		}
		_, err = tx.Exec(ctx, `UPDATE notify_deliveries SET status='sent', sent_at=now(), attempts=attempts+1, last_error=NULL WHERE id=$1`, id)
		return err
	})
}

// smsText keeps a text short: one segment where it can.
func smsText(t string) string {
	t = "Glassbox: " + t
	if r := []rune(t); len(r) > 300 {
		t = string(r[:299]) + "…"
	}
	return t
}

// noticeURL is the page a notification opens: where this kind of person goes in the web app.
func (a *App) noticeURL(s subject) string {
	site := a.notifier.siteURL
	switch s.kind {
	case kindDonor:
		return site + "/account"
	case kindStaff:
		return site + "/charity"
	}
	return site + "/settings"
}

func (a *App) emailBody(s subject, text string) string {
	var sb strings.Builder
	sb.WriteString(text + "\n")
	if u := a.noticeURL(s); !strings.HasPrefix(u, "/") {
		sb.WriteString("\n" + u + "\n")
	}
	where := "your notification settings"
	switch s.kind {
	case kindDonor:
		where = "My account, Notifications"
	case kindApplicant:
		where = "Contact settings"
	case kindStaff:
		where = "the Notifications panel on the dashboard"
	}
	sb.WriteString("\nYou get this because you turned on email notifications in Glassbox. You can change that, or switch single messages off, under " + where + ".\n")
	return sb.String()
}

// contactFor opens a person's address or number.
func (a *App) contactFor(ctx context.Context, tx pgx.Tx, s subject, ch string) (string, error) {
	var enc []byte
	var aad string
	var err error
	switch {
	case s.kind == kindApplicant && ch == "email":
		err = tx.QueryRow(ctx, `SELECT email_enc FROM recipients WHERE id=$1`, s.id).Scan(&enc)
		aad = s.id
	case s.kind == kindApplicant && ch == "sms":
		err = tx.QueryRow(ctx, `SELECT phone_enc FROM recipients WHERE id=$1`, s.id).Scan(&enc)
		aad = s.id
	case s.kind == kindDonor && ch == "email":
		err = tx.QueryRow(ctx, `SELECT email_enc FROM donors WHERE id=$1`, s.id).Scan(&enc)
		aad = "donor-email:" + s.id
	case s.kind == kindDonor && ch == "sms":
		err = tx.QueryRow(ctx, `SELECT phone_enc FROM donors WHERE id=$1`, s.id).Scan(&enc)
		aad = "donor-phone:" + s.id
	case s.kind == kindStaff && ch == "email":
		err = tx.QueryRow(ctx, `SELECT email_enc FROM staff WHERE id=$1`, s.id).Scan(&enc)
		aad = "staff-email:" + s.id
	case s.kind == kindStaff && ch == "sms":
		err = tx.QueryRow(ctx, `SELECT phone_enc FROM staff WHERE id=$1`, s.id).Scan(&enc)
		aad = "staff-phone:" + s.id
	default:
		return "", nil
	}
	if err != nil || len(enc) == 0 {
		return "", ignoreNoRows(err)
	}
	b, err := a.vault.Open(enc, aad)
	return string(b), err
}

func (a *App) pushRows(ctx context.Context, tx pgx.Tx, s subject) ([]pushRow, error) {
	rows, err := tx.Query(ctx, `SELECT id, endpoint_enc, keys_enc FROM push_subscriptions WHERE subject_kind=$1 AND subject_id=$2 ORDER BY created_at`, s.kind, s.id)
	if err != nil {
		return nil, err
	}
	type raw struct {
		id       string
		ep, keys []byte
	}
	var raws []raw
	for rows.Next() {
		var r raw
		if err := rows.Scan(&r.id, &r.ep, &r.keys); err != nil {
			rows.Close()
			return nil, err
		}
		raws = append(raws, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var out []pushRow
	for _, r := range raws {
		ep, err1 := a.vault.Open(r.ep, "push-endpoint:"+r.id)
		kb, err2 := a.vault.Open(r.keys, "push-keys:"+r.id)
		var k struct{ P256dh, Auth string }
		if err1 != nil || err2 != nil || json.Unmarshal(kb, &k) != nil {
			continue
		}
		out = append(out, pushRow{id: r.id, to: pushTarget{Endpoint: string(ep), P256dh: k.P256dh, Auth: k.Auth}})
	}
	return out, nil
}

// notifySweep looks for what happens with the passage of time, not through a request: a payout that has waited too long for its provider, an agent's
// permission close to expiring. Each is announced once (the dedupe key is the thing's own id).
func (a *App) notifySweep(ctx context.Context) error {
	if !a.notifierOn() {
		return nil
	}
	return a.tx(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT x.id FROM (`+stuckSelect+`) x WHERE x.created_at < now() - $1::interval`, fmt.Sprintf("%d seconds", int(stuckListAfter.Seconds())))
		if err != nil {
			return err
		}
		var stuck []string
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return err
			}
			stuck = append(stuck, id)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		for _, id := range stuck {
			if err := a.notifyStaff(ctx, tx, rolesProposers, "payout_stuck", nil, id); err != nil {
				return err
			}
		}
		drows, err := tx.Query(ctx, `SELECT id FROM delegations WHERE revoked_at IS NULL AND expires_at > now() AND expires_at < now() + interval '3 days'`)
		if err != nil {
			return err
		}
		var expiring []string
		for drows.Next() {
			var id string
			if err := drows.Scan(&id); err != nil {
				drows.Close()
				return err
			}
			expiring = append(expiring, id)
		}
		drows.Close()
		if err := drows.Err(); err != nil {
			return err
		}
		for _, id := range expiring {
			if err := a.notifyStaff(ctx, tx, rolesAdmin, "delegation_expiring", nil, id); err != nil {
				return err
			}
		}
		return nil
	})
}

// notifyCase tells the applicant of a case (through their recipient row) about something.
func (a *App) notifyCase(ctx context.Context, tx pgx.Tx, appID, event string, params map[string]any, dedupe string) error {
	if !a.notifierOn() {
		return nil
	}
	var rcp string
	if err := tx.QueryRow(ctx, `SELECT recipient_id FROM applications WHERE id=$1`, appID).Scan(&rcp); err != nil {
		return ignoreNoRows(err)
	}
	return a.notify(ctx, tx, kindApplicant, rcp, event, params, dedupe)
}

// notifyDecision: a decision that needs a person goes to the reviewers; a final one goes to the applicant.
func (a *App) notifyDecision(ctx context.Context, tx pgx.Tx, d *decisionRow) error {
	if !a.notifierOn() {
		return nil
	}
	if d.NeedsHuman && d.ReviewedBy == "" {
		return a.notifyStaff(ctx, tx, rolesReview, "case_review", nil, d.ID)
	}
	return a.notifyCase(ctx, tx, d.AppID, "decision_made", nil, d.ID)
}

// notifyPayoutSent tells the applicant a payment went out, once per payout.
func (a *App) notifyPayoutSent(ctx context.Context, tx pgx.Tx, payoutID string) error {
	if !a.notifierOn() {
		return nil
	}
	var rcp string
	var cents int64
	err := tx.QueryRow(ctx, `SELECT ap.recipient_id, ROUND(p.amount*100)::bigint FROM payouts p JOIN decisions d ON d.id=p.decision_id
		JOIN applications ap ON ap.id=d.application_id WHERE p.id=$1`, payoutID).Scan(&rcp, &cents)
	if err != nil {
		return ignoreNoRows(err)
	}
	return a.notify(ctx, tx, kindApplicant, rcp, "payout_sent", map[string]any{"cents": cents}, payoutID)
}
