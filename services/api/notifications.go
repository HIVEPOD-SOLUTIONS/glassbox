package main

import (
	"crypto/subtle"
	"errors"
	"net/http"
	"net/mail"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"glassbox/lib"
)

// smsMaxPerCasePerDay bounds how many messages one case can receive in 24 hours (a message goes out on every
// channel the applicant enabled, and counts once). SMS_MAX_PER_CASE_PER_DAY overrides it; the default is small
// because a case needs a handful of messages, not a stream.
func smsMaxPerCasePerDay() int {
	if n, err := strconv.Atoi(lib.EnvOr("SMS_MAX_PER_CASE_PER_DAY", "5")); err == nil && n > 0 {
		return n
	}
	return 5
}

// channelOn reports whether an operator-wide channel switch (SMS_ENABLED, EMAIL_ENABLED) is on. Unset means on;
// "0", "false" or "off" turns the channel off for every applicant without touching their own choices.
func channelOn(name string) bool {
	switch strings.ToLower(strings.TrimSpace(lib.EnvOr(name, "1"))) {
	case "0", "false", "off", "no":
		return false
	}
	return true
}

// notifyRecipient tells the gateway where to reach a case's applicant: the phone number and/or email address of
// the channels the applicant switched on. The agent that calls sms.send names the case, the case's access token
// and the words; the contact details never pass through the agent, so a hijacked agent cannot aim a message at an
// address of its choosing. The access token is the applicant's own capability for that one case (the same one that
// opens case.status), which an agent holds only for the case it is working on: without it, naming a case gets the
// same "no such case" as a case that does not exist. Each case is also capped per day, and every lookup that
// finds somewhere to send is counted.
func (a *App) notifyRecipient(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		CaseID      string `json:"case_id"`
		AccessToken string `json:"access_token"`
	}
	if !lib.ReadJSON(w, r, &in) {
		return nil
	}
	if in.CaseID == "" || in.AccessToken == "" {
		return fail(http.StatusBadRequest, "case_id and access_token are required")
	}
	out := map[string]any{}
	err := a.tx(r.Context(), func(tx pgx.Tx) error {
		var rcpID string
		var phoneEnc, emailEnc []byte
		var wantSMS, wantEmail bool
		var want *string
		if err := tx.QueryRow(r.Context(), `SELECT r.id, r.phone_enc, r.email_enc, r.notify_sms, r.notify_email, ap.access_token_hash FROM applications ap JOIN recipients r ON r.id=ap.recipient_id WHERE ap.id=$1`, in.CaseID).
			Scan(&rcpID, &phoneEnc, &emailEnc, &wantSMS, &wantEmail, &want); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return fail(http.StatusNotFound, "no such case")
			}
			return err
		}
		// A wrong token is indistinguishable from a missing case, so this endpoint cannot be used to find cases.
		if want == nil || subtle.ConstantTimeCompare([]byte(hashToken(in.AccessToken)), []byte(*want)) != 1 {
			return fail(http.StatusNotFound, "no such case")
		}
		channels := []string{}
		if wantSMS && channelOn("SMS_ENABLED") && len(phoneEnc) > 0 {
			phone, err := a.vault.Open(phoneEnc, rcpID)
			if err != nil {
				return err
			}
			if len(phone) > 0 {
				channels = append(channels, "sms")
				out["phone"] = string(phone)
			}
		}
		if wantEmail && channelOn("EMAIL_ENABLED") && len(emailEnc) > 0 {
			addr, err := a.vault.Open(emailEnc, rcpID)
			if err != nil {
				return err
			}
			if len(addr) > 0 {
				channels = append(channels, "email")
				out["email"] = string(addr)
			}
		}
		if len(channels) == 0 {
			return fail(http.StatusNotFound, "this case has no way to contact the applicant")
		}
		var n int
		if err := tx.QueryRow(r.Context(), `SELECT count(*) FROM sms_sends WHERE application_id=$1 AND at > now() - interval '24 hours'`, in.CaseID).Scan(&n); err != nil {
			return err
		}
		if n >= smsMaxPerCasePerDay() {
			return fail(http.StatusTooManyRequests, "this case has reached its daily limit of messages")
		}
		if _, err := tx.Exec(r.Context(), `INSERT INTO sms_sends (id, charity_id, application_id) VALUES ($1,$2,$3)`, lib.NewID("sms"), a.charityID, in.CaseID); err != nil {
			return err
		}
		out["channels"] = channels
		return nil
	})
	if err != nil {
		return err
	}
	lib.WriteJSON(w, http.StatusOK, out)
	return nil
}

// ---- the applicant's own settings ----

// normalizeEmail accepts one plain address ("name@example.org"): no display name, no list, no comments.
func normalizeEmail(s string) (string, error) {
	s = strings.TrimSpace(s)
	bad := fail(http.StatusBadRequest, "that does not look like an email address")
	if s == "" || utf8.RuneCountInString(s) > 254 {
		return "", bad
	}
	for _, r := range s {
		if r < 0x21 || r == 0x7f || r == ',' || r == ';' || r == '<' || r == '>' {
			return "", bad
		}
	}
	addr, err := mail.ParseAddress(s)
	if err != nil || addr.Name != "" || addr.Address != s {
		return "", bad
	}
	at := strings.LastIndexByte(s, '@')
	if at < 1 || !strings.Contains(s[at+1:], ".") || strings.HasSuffix(s, ".") {
		return "", bad
	}
	return s, nil
}

// maskPhone and maskEmail are what the settings page shows back: enough to recognise the contact, not enough
// to read it out of a shoulder-surfed screen.
func maskPhone(p string) string {
	d := strings.TrimPrefix(p, "+")
	if len(d) <= 4 {
		return "••••"
	}
	return "••••" + d[len(d)-2:]
}

func maskEmail(e string) string {
	at := strings.LastIndexByte(e, '@')
	if at < 1 {
		return "••••"
	}
	first, _ := utf8.DecodeRuneInString(e)
	return string(first) + "•••" + e[at:]
}

type notifyState struct {
	rcpID                  string
	phone, email           string
	phoneEnc, emailEnc     []byte
	notifySMS, notifyEmail bool
}

func (a *App) loadNotifyState(r *http.Request, tx pgx.Tx, appID string, lock bool) (*notifyState, error) {
	q := `SELECT r.id, r.phone_enc, r.email_enc, r.notify_sms, r.notify_email FROM applications ap JOIN recipients r ON r.id=ap.recipient_id WHERE ap.id=$1`
	if lock {
		q += ` FOR UPDATE OF r`
	}
	s := &notifyState{}
	if err := tx.QueryRow(r.Context(), q, appID).Scan(&s.rcpID, &s.phoneEnc, &s.emailEnc, &s.notifySMS, &s.notifyEmail); err != nil {
		return nil, err
	}
	if len(s.phoneEnc) > 0 {
		raw, err := a.vault.Open(s.phoneEnc, s.rcpID)
		if err != nil {
			return nil, err
		}
		s.phone = string(raw)
	}
	if len(s.emailEnc) > 0 {
		raw, err := a.vault.Open(s.emailEnc, s.rcpID)
		if err != nil {
			return nil, err
		}
		s.email = string(raw)
	}
	return s, nil
}

func (s *notifyState) view() map[string]any {
	v := map[string]any{
		"sms":       s.notifySMS && s.phone != "",
		"email":     s.notifyEmail && s.email != "",
		"has_phone": s.phone != "",
		"has_email": s.email != "",
	}
	if s.phone != "" {
		v["phone_hint"] = maskPhone(s.phone)
	}
	if s.email != "" {
		v["email_hint"] = maskEmail(s.email)
	}
	return v
}

// getNotifications shows the applicant how they are reached today. Authenticated by the case's access token.
func (a *App) getNotifications(w http.ResponseWriter, r *http.Request) error {
	appID := r.PathValue("id")
	var view map[string]any
	err := a.tx(r.Context(), func(tx pgx.Tx) error {
		if err := a.applicantOwns(r, tx, appID); err != nil {
			return err
		}
		s, err := a.loadNotifyState(r, tx, appID, false)
		if err != nil {
			return err
		}
		view = s.view()
		return nil
	})
	if err != nil {
		return err
	}
	lib.WriteJSON(w, http.StatusOK, view)
	return nil
}

// setNotifications lets the applicant choose text, email, both or neither, and add, change or remove an email
// address. The phone number cannot be changed here: mobile-money payouts are made to it. Giving an address turns
// email on unless the request says otherwise; removing it turns email off.
func (a *App) setNotifications(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		SMS          *bool   `json:"sms"`
		Email        *bool   `json:"email"`
		EmailAddress *string `json:"email_address"`
	}
	if !lib.ReadJSON(w, r, &in) {
		return nil
	}
	appID := r.PathValue("id")
	var view map[string]any
	err := a.tx(r.Context(), func(tx pgx.Tx) error {
		if err := a.applicantOwns(r, tx, appID); err != nil {
			return err
		}
		s, err := a.loadNotifyState(r, tx, appID, true)
		if err != nil {
			return err
		}
		if in.EmailAddress != nil {
			if strings.TrimSpace(*in.EmailAddress) == "" {
				s.email, s.emailEnc, s.notifyEmail = "", nil, false
			} else {
				addr, err := normalizeEmail(*in.EmailAddress)
				if err != nil {
					return err
				}
				s.email, s.emailEnc, s.notifyEmail = addr, a.vault.Seal([]byte(addr), s.rcpID), true
			}
		}
		if in.SMS != nil {
			if *in.SMS && s.phone == "" {
				return fail(http.StatusBadRequest, "there is no phone number on this case, so texts cannot be turned on")
			}
			s.notifySMS = *in.SMS
		}
		if in.Email != nil {
			if *in.Email && s.email == "" {
				return fail(http.StatusBadRequest, "add an email address before turning email on")
			}
			s.notifyEmail = *in.Email
		}
		if _, err := tx.Exec(r.Context(), `UPDATE recipients SET email_enc=$2, notify_sms=$3, notify_email=$4 WHERE id=$1`,
			s.rcpID, s.emailEnc, s.notifySMS, s.notifyEmail); err != nil {
			return err
		}
		view = s.view()
		return nil
	})
	if err != nil {
		return err
	}
	lib.WriteJSON(w, http.StatusOK, view)
	return nil
}
