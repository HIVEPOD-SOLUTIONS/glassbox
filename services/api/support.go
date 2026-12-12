package main

import (
	"errors"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"glassbox/lib"
)

// Staff support actions on a case, and the read-only lists staff need to run a charity: payouts, donations and
// the settings the operator controls. Nothing here shows a full phone number or address (masked hints only), and
// every change is audited with the case and the field changed, never the value.

var e164 = regexp.MustCompile(`^\+[1-9][0-9]{7,14}$`)

// supportContact is POST /v1/cases/{id}/contact. Any reviewer may turn an applicant's channels on or off or set their
// email address (for example when they ask by phone). Only an admin may change the phone number, because mobile-money
// payouts are made to it.
func (a *App) supportContact(w http.ResponseWriter, r *http.Request, who Staff) error {
	var in struct {
		Phone        *string `json:"phone"`
		SMS          *bool   `json:"sms"`
		Email        *bool   `json:"email"`
		EmailAddress *string `json:"email_address"`
	}
	if !lib.ReadJSON(w, r, &in) {
		return nil
	}
	if in.Phone == nil && in.SMS == nil && in.Email == nil && in.EmailAddress == nil {
		return fail(http.StatusBadRequest, "nothing to change")
	}
	if in.Phone != nil && who.Role != "admin" {
		return fail(http.StatusForbidden, "only an administrator can change a phone number: payouts are made to it")
	}
	appID := r.PathValue("id")
	var view map[string]any
	err := a.tx(r.Context(), func(tx pgx.Tx) error {
		s, err := a.loadNotifyState(r, tx, appID, true)
		if errors.Is(err, pgx.ErrNoRows) {
			return fail(http.StatusNotFound, "no such case")
		}
		if err != nil {
			return err
		}
		var changed []string
		if in.Phone != nil {
			p := strings.TrimSpace(*in.Phone)
			if !e164.MatchString(p) {
				return fail(http.StatusBadRequest, "phone must be in international form, like +254700000000")
			}
			s.phone, s.phoneEnc = p, a.vault.Seal([]byte(p), s.rcpID)
			changed = append(changed, "phone")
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
			changed = append(changed, "email_address")
		}
		if in.SMS != nil {
			if *in.SMS && s.phone == "" {
				return fail(http.StatusBadRequest, "there is no phone number on this case, so texts cannot be turned on")
			}
			s.notifySMS = *in.SMS
			changed = append(changed, "sms")
		}
		if in.Email != nil {
			if *in.Email && s.email == "" {
				return fail(http.StatusBadRequest, "there is no email address on this case, so email cannot be turned on")
			}
			s.notifyEmail = *in.Email
			changed = append(changed, "email")
		}
		if _, err := tx.Exec(r.Context(), `UPDATE recipients SET phone_enc=$2, email_enc=$3, notify_sms=$4, notify_email=$5 WHERE id=$1`,
			s.rcpID, s.phoneEnc, s.emailEnc, s.notifySMS, s.notifyEmail); err != nil {
			return err
		}
		view = s.view()
		return a.audit(r.Context(), tx, "case_contact_changed", "", who.ID, "", appID+" "+strings.Join(changed, ","))
	})
	if err != nil {
		return err
	}
	lib.WriteJSON(w, http.StatusOK, view)
	return nil
}

// supportContactView is GET /v1/cases/{id}/contact: how the applicant is reached today, as masked hints only.
func (a *App) supportContactView(w http.ResponseWriter, r *http.Request, _ Staff) error {
	var view map[string]any
	err := a.tx(r.Context(), func(tx pgx.Tx) error {
		s, err := a.loadNotifyState(r, tx, r.PathValue("id"), false)
		if errors.Is(err, pgx.ErrNoRows) {
			return fail(http.StatusNotFound, "no such case")
		}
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

// supportAccessCode is POST /v1/cases/{id}/access-code: for an applicant who lost their private access code. It makes
// a new one, which replaces the old (the old one stops working), and shows it to the staff member once, to give to the
// applicant. The code is stored only as a hash, so the old one cannot be read back.
func (a *App) supportAccessCode(w http.ResponseWriter, r *http.Request, who Staff) error {
	appID := r.PathValue("id")
	token := newToken("acc_")
	err := a.tx(r.Context(), func(tx pgx.Tx) error {
		tag, err := tx.Exec(r.Context(), `UPDATE applications SET access_token_hash=$2 WHERE id=$1`, appID, hashToken(token))
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return fail(http.StatusNotFound, "no such case")
		}
		return a.audit(r.Context(), tx, "case_access_code_reset", "", who.ID, "", appID)
	})
	if err != nil {
		return err
	}
	w.Header().Set("Cache-Control", "no-store")
	lib.WriteJSON(w, http.StatusOK, map[string]any{"case_id": appID, "access_token": token})
	return nil
}

// listPayouts is GET /v1/payouts: the latest payouts with where each one stands.
func (a *App) listPayouts(w http.ResponseWriter, r *http.Request, _ Staff) error {
	out := []map[string]any{}
	err := a.tx(r.Context(), func(tx pgx.Tx) error {
		rows, err := tx.Query(r.Context(), `SELECT p.id, d.application_id, p.amount::float8, p.rail, p.status, COALESCE(p.failure_reason,''), COALESCE(p.tx_ref,''), p.created_at
			FROM payouts p JOIN decisions d ON d.id=p.decision_id ORDER BY p.created_at DESC LIMIT 100`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id, caseID, rail, status, reason, ref string
			var amt float64
			var at time.Time
			if err := rows.Scan(&id, &caseID, &amt, &rail, &status, &reason, &ref, &at); err != nil {
				return err
			}
			out = append(out, map[string]any{"id": id, "case_id": caseID, "amount": amt, "rail": rail, "status": status,
				"failure_reason": reason, "tx_ref": ref, "created_at": at.UTC().Format(time.RFC3339)})
		}
		return rows.Err()
	})
	if err != nil {
		return err
	}
	lib.WriteJSON(w, http.StatusOK, out)
	return nil
}

// listDonations is GET /v1/donations: the latest donations. The donor's reference is left out.
func (a *App) listDonations(w http.ResponseWriter, r *http.Request, _ Staff) error {
	out := []map[string]any{}
	err := a.tx(r.Context(), func(tx pgx.Tx) error {
		rows, err := tx.Query(r.Context(), `SELECT id, program, amount::float8, currency, COALESCE(chain_tx,'') FROM donations ORDER BY id DESC LIMIT 100`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id, program, currency, tx string
			var amt float64
			if err := rows.Scan(&id, &program, &amt, &currency, &tx); err != nil {
				return err
			}
			out = append(out, map[string]any{"id": id, "program": program, "amount": amt, "currency": currency, "chain_tx": tx})
		}
		return rows.Err()
	})
	if err != nil {
		return err
	}
	lib.WriteJSON(w, http.StatusOK, out)
	return nil
}

// systemSettings is GET /v1/settings: what the operator has switched on or off for every applicant. These come from
// the server's environment, so the page shows them and says where to change them; it cannot change them.
func (a *App) systemSettings(w http.ResponseWriter, _ *http.Request, _ Staff) error {
	lib.WriteJSON(w, http.StatusOK, map[string]any{
		"sms_enabled":                   channelOn("SMS_ENABLED"),
		"email_enabled":                 channelOn("EMAIL_ENABLED"),
		"max_messages_per_case_per_day": smsMaxPerCasePerDay(),
		"donation_mode":                 lib.EnvOr("DONATION_MODE", ""),
		"staff_auth":                    a.authCfg.mode,
	})
	return nil
}
