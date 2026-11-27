package main

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/jackc/pgx/v5"

	"glassbox/lib"
)

// smsMaxPerCasePerDay bounds how many texts one case can receive in 24 hours. SMS_MAX_PER_CASE_PER_DAY
// overrides it; the default is small because a case needs a handful of messages, not a stream.
func smsMaxPerCasePerDay() int {
	if n, err := strconv.Atoi(lib.EnvOr("SMS_MAX_PER_CASE_PER_DAY", "5")); err == nil && n > 0 {
		return n
	}
	return 5
}

// smsRecipient tells the gateway which number to text for a case. The agent that calls sms.send names
// only the case and the words; the number never passes through the agent, so a hijacked agent cannot
// aim a message at a number of its choosing. It can still pick which applicant to text, so each case
// is capped per day, and every lookup is counted.
func (a *App) smsRecipient(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		CaseID string `json:"case_id"`
	}
	if !lib.ReadJSON(w, r, &in) {
		return nil
	}
	if in.CaseID == "" {
		return fail(http.StatusBadRequest, "case_id is required")
	}
	var phone string
	err := a.tx(r.Context(), func(tx pgx.Tx) error {
		var rcpID string
		var enc []byte
		if err := tx.QueryRow(r.Context(), `SELECT r.id, r.phone_enc FROM applications ap JOIN recipients r ON r.id=ap.recipient_id WHERE ap.id=$1`, in.CaseID).Scan(&rcpID, &enc); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return fail(http.StatusNotFound, "no such case")
			}
			return err
		}
		raw, err := a.vault.Open(enc, rcpID)
		if err != nil {
			return err
		}
		if len(raw) == 0 {
			return fail(http.StatusNotFound, "this case has no phone number")
		}
		var n int
		if err := tx.QueryRow(r.Context(), `SELECT count(*) FROM sms_sends WHERE application_id=$1 AND at > now() - interval '24 hours'`, in.CaseID).Scan(&n); err != nil {
			return err
		}
		if n >= smsMaxPerCasePerDay() {
			return fail(http.StatusTooManyRequests, "this case has reached its daily limit of texts")
		}
		if _, err := tx.Exec(r.Context(), `INSERT INTO sms_sends (id, charity_id, application_id) VALUES ($1,$2,$3)`, lib.NewID("sms"), a.charityID, in.CaseID); err != nil {
			return err
		}
		phone = string(raw)
		return nil
	})
	if err != nil {
		return err
	}
	lib.WriteJSON(w, http.StatusOK, map[string]string{"to": phone})
	return nil
}
