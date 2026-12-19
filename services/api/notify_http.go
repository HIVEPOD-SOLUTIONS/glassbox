package main

// The settings behind notifications, the same for all three kinds of person (docs/notifications.md, "Every role"):
//
//	GET  <base>/notify              the channels, their state and contact hints, the events this person can be told about and which are on
//	POST <base>/notify              {"channels": {"email": true, "sms": false, "push": true}, "events": {"payout_sent": false},
//	                                 "email": "a@b.org", "phone": "+254700000000"}   any part may be left out; "" removes a contact
//	POST <base>/notify/push         {"endpoint": "...", "keys": {"p256dh": "...", "auth": "..."}}: this browser may be sent push (turns push on)
//	POST <base>/notify/push/remove  {"endpoint": "..."}
//
// with <base> = /v1/me for staff, /v1/donor for donors and /v1/applications/{id} for an applicant (X-Access-Token, like the rest of a case). Nothing is
// ever switched on for someone except by their own request, and a channel the platform has not set up cannot be switched on at all.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/mail"
	"net/url"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"glassbox/lib"
)

type notifyIn struct {
	Channels map[string]bool `json:"channels"`
	Events   map[string]bool `json:"events"`
	Email    *string         `json:"email"`
	Phone    *string         `json:"phone"`
}

type pushIn struct {
	Endpoint string `json:"endpoint"`
	Keys     struct {
		P256dh string `json:"p256dh"`
		Auth   string `json:"auth"`
	} `json:"keys"`
}

const maxPushDevices = 10

// notifyServe runs one of the four calls for whoever `who` finds, inside one transaction.
func (a *App) notifyServe(w http.ResponseWriter, r *http.Request, mode string, who func(tx pgx.Tx) (subject, string, error)) error {
	var in notifyIn
	var pin pushIn
	switch mode {
	case "set":
		if !lib.ReadJSON(w, r, &in) {
			return nil
		}
	case "push", "unpush":
		if !lib.ReadJSON(w, r, &pin) {
			return nil
		}
	}
	var out map[string]any
	err := a.tx(r.Context(), func(tx pgx.Tx) error {
		s, role, err := who(tx)
		if err != nil {
			return err
		}
		ctx := r.Context()
		switch mode {
		case "set":
			err = a.notifySet(ctx, tx, s, role, in)
		case "push":
			err = a.pushSubscribe(ctx, tx, s, pin)
		case "unpush":
			err = a.pushUnsubscribe(ctx, tx, s, pin.Endpoint)
		}
		if err != nil {
			return err
		}
		out, err = a.notifyState(ctx, tx, s, role)
		return err
	})
	if err != nil {
		return err
	}
	lib.WriteJSON(w, http.StatusOK, out)
	return nil
}

func (a *App) staffNotify(mode string) func(http.ResponseWriter, *http.Request, Staff) error {
	return func(w http.ResponseWriter, r *http.Request, s Staff) error {
		return a.notifyServe(w, r, mode, func(pgx.Tx) (subject, string, error) { return subject{kindStaff, s.ID}, s.Role, nil })
	}
}

func (a *App) donorNotify(mode string) func(http.ResponseWriter, *http.Request, donorSess) error {
	return func(w http.ResponseWriter, r *http.Request, d donorSess) error {
		return a.notifyServe(w, r, mode, func(pgx.Tx) (subject, string, error) { return subject{kindDonor, d.id}, "", nil })
	}
}

func (a *App) applicantNotify(mode string) func(http.ResponseWriter, *http.Request) error {
	return func(w http.ResponseWriter, r *http.Request) error {
		return a.notifyServe(w, r, mode, func(tx pgx.Tx) (subject, string, error) {
			appID := r.PathValue("id")
			if err := a.applicantOwns(r, tx, appID); err != nil {
				return subject{}, "", err
			}
			var rcp string
			if err := tx.QueryRow(r.Context(), `SELECT recipient_id FROM applications WHERE id=$1`, appID).Scan(&rcp); err != nil {
				return subject{}, "", err
			}
			return subject{kindApplicant, rcp}, "", nil
		})
	}
}

// notifyState is what a settings screen needs.
func (a *App) notifyState(ctx context.Context, tx pgx.Tx, s subject, role string) (map[string]any, error) {
	chans := map[string]any{}
	for _, ch := range notifyChannels {
		on, has, err := a.channelState(ctx, tx, s, ch)
		if err != nil {
			return nil, err
		}
		c := map[string]any{"available": a.notifier.available(ch), "on": on && has, "has_contact": has}
		switch ch {
		case "push":
			var n int
			if err := tx.QueryRow(ctx, `SELECT count(*) FROM push_subscriptions WHERE subject_kind=$1 AND subject_id=$2`, s.kind, s.id).Scan(&n); err != nil {
				return nil, err
			}
			c["devices"] = n
		default:
			hint := ""
			if v, err := a.contactFor(ctx, tx, s, ch); err == nil && v != "" {
				hint = maskPhone(v)
				if ch == "email" {
					hint = maskEmail(v)
				}
			}
			c["contact"] = hint
			// Where a contact is set from: staff set both here, a donor sets a phone here and an email through email sign-in, an applicant's are
			// set on their case's contact settings.
			c["editable"] = s.kind == kindStaff || (s.kind == kindDonor && ch == "sms")
		}
		chans[ch] = c
	}
	evs := []map[string]any{}
	for _, e := range eventsFor(s.kind, role) {
		off, err := a.eventOff(ctx, tx, s, e.Key)
		if err != nil {
			return nil, err
		}
		item := map[string]any{"key": e.Key, "label": e.Label, "on": !off}
		if e.NoEmail {
			item["email_note"] = "Email for this one has its own switch under Email notices."
		}
		evs = append(evs, item)
	}
	return map[string]any{"kind": s.kind, "channels": chans, "events": evs, "push_key": a.notifier.vapidPub}, nil
}

func (a *App) notifySet(ctx context.Context, tx pgx.Tx, s subject, role string, in notifyIn) error {
	// Contacts first, so a channel can be switched on in the same call.
	if in.Email != nil {
		if s.kind != kindStaff {
			return fail(http.StatusConflict, "your email address is set where you sign in or on your case's contact settings")
		}
		if err := a.setContact(ctx, tx, s, "email", strings.TrimSpace(*in.Email)); err != nil {
			return err
		}
	}
	if in.Phone != nil {
		if s.kind == kindApplicant {
			return fail(http.StatusConflict, "an applicant's phone number cannot be changed here: payouts use it, so ask the charity")
		}
		if err := a.setContact(ctx, tx, s, "sms", strings.TrimSpace(*in.Phone)); err != nil {
			return err
		}
	}
	for ch, on := range in.Channels {
		if !slices.Contains(notifyChannels, ch) {
			return fail(http.StatusBadRequest, "channel must be email, sms or push")
		}
		if on {
			if !a.notifier.available(ch) {
				return fail(http.StatusConflict, "%s notifications are not set up on this server", map[string]string{"email": "email", "sms": "text", "push": "push"}[ch])
			}
			if _, has, err := a.channelState(ctx, tx, s, ch); err != nil {
				return err
			} else if !has {
				return fail(http.StatusConflict, "add %s first", map[string]string{"email": "a confirmed email address", "sms": "a phone number", "push": "a browser to send to (allow notifications in it)"}[ch])
			}
		}
		if err := a.setChannel(ctx, tx, s, ch, on); err != nil {
			return err
		}
	}
	if len(in.Events) > 0 {
		allowed := map[string]bool{}
		for _, e := range eventsFor(s.kind, role) {
			allowed[e.Key] = true
		}
		for key, on := range in.Events {
			if !allowed[key] {
				return fail(http.StatusBadRequest, "%q is not something you can be told about", key)
			}
			if _, err := tx.Exec(ctx, `INSERT INTO notify_event_prefs (charity_id, subject_kind, subject_id, event, enabled) VALUES ($1,$2,$3,$4,$5)
				ON CONFLICT (subject_kind, subject_id, event) DO UPDATE SET enabled=EXCLUDED.enabled`, a.charityID, s.kind, s.id, key, on); err != nil {
				return err
			}
		}
	}
	return nil
}

// setChannel writes the person's switch: an applicant's email and text switches are the ones on their recipient row (the case's contact settings).
func (a *App) setChannel(ctx context.Context, tx pgx.Tx, s subject, ch string, on bool) error {
	switch {
	case s.kind == kindApplicant && ch == "email":
		_, err := tx.Exec(ctx, `UPDATE recipients SET notify_email=$2 WHERE id=$1`, s.id, on)
		return err
	case s.kind == kindApplicant && ch == "sms":
		_, err := tx.Exec(ctx, `UPDATE recipients SET notify_sms=$2 WHERE id=$1`, s.id, on)
		return err
	}
	_, err := tx.Exec(ctx, `INSERT INTO notify_prefs (charity_id, subject_kind, subject_id, channel, enabled) VALUES ($1,$2,$3,$4,$5)
		ON CONFLICT (subject_kind, subject_id, channel) DO UPDATE SET enabled=EXCLUDED.enabled`, a.charityID, s.kind, s.id, ch, on)
	return err
}

// setContact seals and stores an email address (staff) or a phone number (staff, donor); "" removes it and switches the channel off.
func (a *App) setContact(ctx context.Context, tx pgx.Tx, s subject, ch, value string) error {
	var enc []byte
	if value != "" {
		switch ch {
		case "email":
			addr, err := mail.ParseAddress(value)
			if err != nil || addr.Address != value || len(value) > 254 {
				return fail(http.StatusBadRequest, "that does not look like an email address")
			}
		case "sms":
			if !e164.MatchString(value) {
				return fail(http.StatusBadRequest, "write the phone number in international form, like +254700000000")
			}
		}
		enc = a.vault.Seal([]byte(value), fmt.Sprintf("%s-%s:%s", s.kind, map[string]string{"email": "email", "sms": "phone"}[ch], s.id))
	}
	var q string
	switch {
	case s.kind == kindStaff && ch == "email":
		q = `UPDATE staff SET email_enc=$2 WHERE id=$1`
	case s.kind == kindStaff && ch == "sms":
		q = `UPDATE staff SET phone_enc=$2 WHERE id=$1`
	case s.kind == kindDonor && ch == "sms":
		q = `UPDATE donors SET phone_enc=$2 WHERE id=$1`
	default:
		return fail(http.StatusConflict, "that contact is not set here")
	}
	if _, err := tx.Exec(ctx, q, s.id, nullBytes(enc)); err != nil {
		return err
	}
	if value == "" {
		return a.setChannel(ctx, tx, s, ch, false)
	}
	return nil
}

func nullBytes(b []byte) any {
	if len(b) == 0 {
		return nil
	}
	return b
}

func (a *App) pushSubscribe(ctx context.Context, tx pgx.Tx, s subject, in pushIn) error {
	if !a.notifier.available("push") {
		return fail(http.StatusConflict, "push notifications are not set up on this server")
	}
	u, err := url.Parse(in.Endpoint)
	if err != nil || u.Scheme != "https" || u.Host == "" || len(in.Endpoint) > 2048 {
		return fail(http.StatusBadRequest, "endpoint must be an https address")
	}
	if in.Keys.P256dh == "" || in.Keys.Auth == "" || len(in.Keys.P256dh) > 200 || len(in.Keys.Auth) > 200 {
		return fail(http.StatusBadRequest, "keys.p256dh and keys.auth are required")
	}
	hash := lib.SHA256Hex([]byte(in.Endpoint))
	// The same browser may have belonged to someone else: it now belongs to whoever just allowed it.
	if _, err := tx.Exec(ctx, `DELETE FROM push_subscriptions WHERE endpoint_hash=$1`, hash); err != nil {
		return err
	}
	var n int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM push_subscriptions WHERE subject_kind=$1 AND subject_id=$2`, s.kind, s.id).Scan(&n); err != nil {
		return err
	}
	if n >= maxPushDevices {
		return fail(http.StatusConflict, "at most %d browsers can receive push: remove one first", maxPushDevices)
	}
	id := newToken("psb_")
	keys := `{"P256dh":` + jsonString(in.Keys.P256dh) + `,"Auth":` + jsonString(in.Keys.Auth) + `}`
	if _, err := tx.Exec(ctx, `INSERT INTO push_subscriptions (id, charity_id, subject_kind, subject_id, endpoint_hash, endpoint_enc, keys_enc) VALUES ($1,$2,$3,$4,$5,$6,$7)`,
		id, a.charityID, s.kind, s.id, hash, a.vault.Seal([]byte(in.Endpoint), "push-endpoint:"+id), a.vault.Seal([]byte(keys), "push-keys:"+id)); err != nil {
		return err
	}
	return a.setChannel(ctx, tx, s, "push", true)
}

func (a *App) pushUnsubscribe(ctx context.Context, tx pgx.Tx, s subject, endpoint string) error {
	_, err := tx.Exec(ctx, `DELETE FROM push_subscriptions WHERE endpoint_hash=$1 AND subject_kind=$2 AND subject_id=$3`, lib.SHA256Hex([]byte(endpoint)), s.kind, s.id)
	return err
}

func jsonString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}
