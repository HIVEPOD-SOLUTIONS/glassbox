package main

// Email one-time codes for donor accounts. A donor may add a verified address to their account (to sign in with a code, and to be told when it
// is changed). Signing up with only an email, and approving a payment with a code instead of a passkey, are offered only for a programme whose
// admin turned that on (program_settings.donor_email_otp): a code in an inbox is a weaker proof than a passkey, so it is the programme's call.

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"glassbox/lib"
)

const (
	otpTTL         = 10 * time.Minute
	otpMaxAttempts = 5
	otpPerHour     = 5 // codes one address may be sent in an hour
)

var (
	donorEmailLimit = newRateLimiter(12, time.Hour) // email requests per client
	errOTP          = fail(http.StatusUnauthorized, "that code was not accepted: it may be wrong, used or expired")
)

func (a *App) mailerOn() bool { return a.donors != nil && a.donors.mailer != nil }

func (a *App) emailHash(email string) string { return a.vault.Hash("donor-email", email) }

// emailOTPPrograms lists the programmes that accept an email code in place of a passkey.
func (a *App) emailOTPPrograms(ctx context.Context) ([]string, error) {
	out := []string{}
	err := a.tx(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT program FROM program_settings WHERE donor_email_otp ORDER BY program`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var p string
			if err := rows.Scan(&p); err != nil {
				return err
			}
			out = append(out, p)
		}
		return rows.Err()
	})
	return out, err
}

func (a *App) programAllowsEmailOTP(ctx context.Context, tx pgx.Tx, program string) (bool, error) {
	var on bool
	err := tx.QueryRow(ctx, `SELECT donor_email_otp FROM program_settings WHERE charity_id=$1 AND program=$2`, a.charityID, program).Scan(&on)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return on, err
}

// setProgramDonorSettings is POST /v1/programs/{id}/donor-settings {"email_otp"}: an admin lets donors use an email code for this programme.
func (a *App) setProgramDonorSettings(w http.ResponseWriter, r *http.Request, s Staff) error {
	program := r.PathValue("id")
	var in struct {
		EmailOTP *bool `json:"email_otp"`
	}
	if !lib.ReadJSON(w, r, &in) {
		return nil
	}
	if in.EmailOTP == nil {
		return fail(http.StatusBadRequest, "email_otp must be true or false")
	}
	err := a.tx(r.Context(), func(tx pgx.Tx) error {
		if _, _, err := a.activeRule(r.Context(), tx, program); err != nil {
			return err
		}
		if _, err := tx.Exec(r.Context(), `INSERT INTO program_settings (charity_id, program, donor_email_otp) VALUES ($1,$2,$3)
			ON CONFLICT (charity_id, program) DO UPDATE SET donor_email_otp=$3, updated_at=now()`, a.charityID, program, *in.EmailOTP); err != nil {
			return err
		}
		return a.donorEvent(r.Context(), tx, "", "programme_email_otp", fmt.Sprintf("%s=%v by %s", program, *in.EmailOTP, s.ID))
	})
	if err != nil {
		return err
	}
	lib.WriteJSON(w, http.StatusOK, map[string]any{"program": program, "email_otp": *in.EmailOTP})
	return nil
}

// ---- codes ----

func sixDigits() string {
	n, _ := rand.Int(rand.Reader, big.NewInt(1_000_000))
	return fmt.Sprintf("%06d", n.Int64())
}

// issueOTP stores a code for an address and mails it. Too many codes for one address in an hour is a refusal the caller may hide.
func (a *App) issueOTP(ctx context.Context, purpose, email, donorID string, payload any, subject, intro string) error {
	if !a.mailerOn() {
		return fail(http.StatusServiceUnavailable, "email codes are not set up on this server")
	}
	hash := a.emailHash(email)
	id, code := newToken("otp_"), sixDigits()
	pl, _ := json.Marshal(payload)
	if payload == nil {
		pl = []byte("{}")
	}
	err := a.tx(ctx, func(tx pgx.Tx) error {
		var n int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM donor_otps WHERE email_hash=$1 AND created_at > now() - interval '1 hour'`, hash).Scan(&n); err != nil {
			return err
		}
		if n >= otpPerHour {
			return fail(http.StatusTooManyRequests, "too many codes were sent to that address; try again in an hour")
		}
		// A new code replaces the last one for the same purpose.
		if _, err := tx.Exec(ctx, `UPDATE donor_otps SET used_at=now() WHERE email_hash=$1 AND purpose=$2 AND used_at IS NULL`, hash, purpose); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO donor_otps (id, charity_id, purpose, email_hash, email_enc, donor_id, payload, code_hash, expires_at)
			VALUES ($1,$2,$3,$4,$5,NULLIF($6,''),$7::jsonb,$8, now() + make_interval(secs => $9::double precision))`,
			id, a.charityID, purpose, hash, a.vault.Seal([]byte(email), id), donorID, string(pl), a.vault.Hash("donor-otp:"+id, code), otpTTL.Seconds())
		return err
	})
	if err != nil {
		return err
	}
	body := fmt.Sprintf("%s\n\nYour code is %s\n\nIt works for %d minutes and only once. If you did not ask for it, you can ignore this email: nothing has changed.", intro, code, int(otpTTL.Minutes()))
	if err := a.donors.mailer.Send(ctx, email, subject, body); err != nil {
		_ = a.tx(ctx, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `UPDATE donor_otps SET used_at=now() WHERE id=$1`, id)
			return err
		})
		return fail(http.StatusBadGateway, "the email could not be sent; try again in a moment")
	}
	return nil
}

type otpRow struct {
	id, donorID string
	payload     json.RawMessage
	email       string
}

// consumeOTP checks a code against the newest unused one for (purpose, column = value) and spends it. A wrong guess counts against the code,
// which is given up after a few.
func (a *App) consumeOTP(ctx context.Context, purpose, col, val, code string) (otpRow, error) {
	var row otpRow
	rejected := false
	err := a.tx(ctx, func(tx pgx.Tx) error {
		var codeHash string
		var attempts int
		var enc []byte
		err := tx.QueryRow(ctx, `SELECT id, code_hash, attempts, payload, email_enc, COALESCE(donor_id,'') FROM donor_otps
			WHERE purpose=$1 AND `+col+`=$2 AND used_at IS NULL AND expires_at > now() ORDER BY created_at DESC LIMIT 1 FOR UPDATE`, purpose, val).
			Scan(&row.id, &codeHash, &attempts, &row.payload, &enc, &row.donorID)
		if errors.Is(err, pgx.ErrNoRows) {
			rejected = true
			return nil
		}
		if err != nil {
			return err
		}
		want := a.vault.Hash("donor-otp:"+row.id, strings.TrimSpace(code))
		if attempts >= otpMaxAttempts || subtle.ConstantTimeCompare([]byte(want), []byte(codeHash)) != 1 {
			rejected = true
			_, err := tx.Exec(ctx, `UPDATE donor_otps SET attempts=attempts+1, used_at=CASE WHEN attempts+1 >= $2 THEN now() ELSE used_at END WHERE id=$1`, row.id, otpMaxAttempts)
			return err
		}
		if len(enc) > 0 {
			if b, err := a.vault.Open(enc, row.id); err == nil {
				row.email = string(b)
			}
		}
		_, err = tx.Exec(ctx, `UPDATE donor_otps SET used_at=now() WHERE id=$1`, row.id)
		return err
	})
	if err != nil {
		return otpRow{}, err
	}
	if rejected {
		return otpRow{}, errOTP
	}
	return row, nil
}

func (a *App) emailParam(in string) (string, error) {
	e, err := normalizeEmail(in)
	if err != nil {
		return "", fail(http.StatusBadRequest, "enter one email address like name@example.org")
	}
	return strings.ToLower(e), nil
}

func accepted(w http.ResponseWriter) error {
	lib.WriteJSON(w, http.StatusAccepted, map[string]any{"ok": true, "message": "if that address can be used, a code is on its way"})
	return nil
}

// ---- signing in with a code ----

// donorEmailSignInStart is POST /v1/donor/email/signin/start {"email"}. It answers the same whether or not an account has the address.
func (a *App) donorEmailSignInStart(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Email string `json:"email"`
	}
	if !lib.ReadJSON(w, r, &in) {
		return nil
	}
	if !a.mailerOn() {
		return fail(http.StatusServiceUnavailable, "email codes are not set up on this server")
	}
	email, err := a.emailParam(in.Email)
	if err != nil {
		return err
	}
	var donorID string
	err = a.tx(r.Context(), func(tx pgx.Tx) error {
		return tx.QueryRow(r.Context(), `SELECT id FROM donors WHERE email_hash=$1 AND email_verified_at IS NOT NULL`, a.emailHash(email)).Scan(&donorID)
	})
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if donorID != "" {
		var he httpErr
		if err := a.issueOTP(r.Context(), "signin", email, donorID, nil, "Your Glassbox sign-in code", "Someone asked to sign in to your Glassbox donor account."); err != nil && !(errors.As(err, &he) && he.code == http.StatusTooManyRequests) {
			return err
		}
	}
	return accepted(w)
}

func (a *App) donorEmailSignInFinish(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Email string `json:"email"`
		Code  string `json:"code"`
	}
	if !lib.ReadJSON(w, r, &in) {
		return nil
	}
	email, err := a.emailParam(in.Email)
	if err != nil {
		return err
	}
	row, err := a.consumeOTP(r.Context(), "signin", "email_hash", a.emailHash(email), in.Code)
	if err != nil {
		return err
	}
	var token, name string
	var exp time.Time
	err = a.tx(r.Context(), func(tx pgx.Tx) error {
		if err := tx.QueryRow(r.Context(), `SELECT display_name FROM donors WHERE id=$1`, row.donorID).Scan(&name); err != nil {
			return err
		}
		var err error
		if token, exp, err = a.newDonorSession(r.Context(), tx, row.donorID, "email"); err != nil {
			return err
		}
		return a.donorEvent(r.Context(), tx, row.donorID, "login", "email")
	})
	if err != nil {
		return err
	}
	lib.WriteJSON(w, http.StatusOK, sessionJSON(token, exp, map[string]any{"donor_id": row.donorID, "display_name": name}))
	return nil
}

// ---- signing up with only an email ----

// donorEmailSignUpStart is POST /v1/donor/email/signup/start {"email","display_name"}. It is offered only when some programme accepts email
// codes: an account with no passkey can pay only those programmes.
func (a *App) donorEmailSignUpStart(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Email       string `json:"email"`
		DisplayName string `json:"display_name"`
	}
	if !lib.ReadJSON(w, r, &in) {
		return nil
	}
	if !a.mailerOn() {
		return fail(http.StatusServiceUnavailable, "email codes are not set up on this server")
	}
	progs, err := a.emailOTPPrograms(r.Context())
	if err != nil {
		return err
	}
	if len(progs) == 0 {
		return fail(http.StatusForbidden, "no programme accepts an email code right now: create the account with a passkey")
	}
	email, err := a.emailParam(in.Email)
	if err != nil {
		return err
	}
	name, err := cleanDonorName(in.DisplayName)
	if err != nil {
		return err
	}
	var exists bool
	if err := a.tx(r.Context(), func(tx pgx.Tx) error {
		return tx.QueryRow(r.Context(), `SELECT EXISTS(SELECT 1 FROM donors WHERE email_hash=$1)`, a.emailHash(email)).Scan(&exists)
	}); err != nil {
		return err
	}
	var he httpErr
	if exists {
		// Say nothing different on the page; tell the address's owner what to do instead.
		_ = a.donors.mailer.Send(r.Context(), email, "You already have a Glassbox donor account", "Someone asked to make a donor account with this address, but one already exists. Use \"Email me a code\" on the sign-in page to open it.")
		return accepted(w)
	}
	if err := a.issueOTP(r.Context(), "signup", email, "", map[string]string{"name": name}, "Your Glassbox sign-up code", "Someone asked to make a Glassbox donor account with this address."); err != nil && !(errors.As(err, &he) && he.code == http.StatusTooManyRequests) {
		return err
	}
	return accepted(w)
}

func (a *App) donorEmailSignUpFinish(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Email string `json:"email"`
		Code  string `json:"code"`
	}
	if !lib.ReadJSON(w, r, &in) {
		return nil
	}
	email, err := a.emailParam(in.Email)
	if err != nil {
		return err
	}
	row, err := a.consumeOTP(r.Context(), "signup", "email_hash", a.emailHash(email), in.Code)
	if err != nil {
		return err
	}
	var pl struct {
		Name string `json:"name"`
	}
	_ = json.Unmarshal(row.payload, &pl)
	name, _ := cleanDonorName(pl.Name)
	id := lib.NewID("dnr")
	recovery, recoveryHash := a.newRecoveryCode()
	var token string
	var exp time.Time
	err = a.tx(r.Context(), func(tx pgx.Tx) error {
		if err := a.insertDonor(r.Context(), tx, id, name, recoveryHash); err != nil {
			return err
		}
		if _, err := tx.Exec(r.Context(), `UPDATE donors SET email_enc=$2, email_hash=$3, email_verified_at=now() WHERE id=$1`, id, a.vault.Seal([]byte(email), "donor-email:"+id), a.emailHash(email)); err != nil {
			return err
		}
		var err error
		if token, exp, err = a.newDonorSession(r.Context(), tx, id, "email"); err != nil {
			return err
		}
		return a.donorEvent(r.Context(), tx, id, "account_created", "email")
	})
	if err != nil {
		if strings.Contains(err.Error(), "donors_email") {
			return fail(http.StatusConflict, "that address already has an account: use \"Email me a code\" to sign in")
		}
		return err
	}
	lib.WriteJSON(w, http.StatusCreated, sessionJSON(token, exp, map[string]any{"donor_id": id, "display_name": name, "recovery_code": recovery}))
	return nil
}

// ---- the address on an account ----

// donorEmailStart is POST /v1/donor/email/start {"email"}: a code goes to the new address, which replaces the old one once it is confirmed.
func (a *App) donorEmailStart(w http.ResponseWriter, r *http.Request, d donorSess) error {
	var in struct {
		Email string `json:"email"`
	}
	if !lib.ReadJSON(w, r, &in) {
		return nil
	}
	if !donorEmailLimit.allow(a.clientIP(r)) {
		return fail(http.StatusTooManyRequests, "too many email requests; wait a while")
	}
	email, err := a.emailParam(in.Email)
	if err != nil {
		return err
	}
	var taken bool
	if err := a.tx(r.Context(), func(tx pgx.Tx) error {
		return tx.QueryRow(r.Context(), `SELECT EXISTS(SELECT 1 FROM donors WHERE email_hash=$1 AND id<>$2)`, a.emailHash(email), d.id).Scan(&taken)
	}); err != nil {
		return err
	}
	if taken {
		// Say nothing different on the page (an account holder could otherwise ask which addresses are registered): tell the address's owner instead.
		if a.mailerOn() {
			_ = a.donors.mailer.Send(r.Context(), email, "Someone tried to use your email on Glassbox", "Someone asked to add this address to another Glassbox donor account. Nothing was changed. If it was not you, you can ignore this email.")
		}
		return accepted(w)
	}
	if err := a.issueOTP(r.Context(), "verify", email, d.id, nil, "Confirm your email for Glassbox", "Confirm this address for your Glassbox donor account."); err != nil {
		return err
	}
	return accepted(w)
}

// donorEmailVerify is POST /v1/donor/email/verify {"code"}. The old address, if there was one, is told it was replaced.
func (a *App) donorEmailVerify(w http.ResponseWriter, r *http.Request, d donorSess) error {
	var in struct {
		Code string `json:"code"`
	}
	if !lib.ReadJSON(w, r, &in) {
		return nil
	}
	row, err := a.consumeOTP(r.Context(), "verify", "donor_id", d.id, in.Code)
	if err != nil {
		return err
	}
	var oldEmail string
	err = a.tx(r.Context(), func(tx pgx.Tx) error {
		var enc []byte
		if err := tx.QueryRow(r.Context(), `SELECT email_enc FROM donors WHERE id=$1 FOR UPDATE`, d.id).Scan(&enc); err != nil {
			return err
		}
		if len(enc) > 0 {
			if b, err := a.vault.Open(enc, "donor-email:"+d.id); err == nil {
				oldEmail = string(b)
			}
		}
		if _, err := tx.Exec(r.Context(), `UPDATE donors SET email_enc=$2, email_hash=$3, email_verified_at=now() WHERE id=$1`, d.id, a.vault.Seal([]byte(row.email), "donor-email:"+d.id), a.emailHash(row.email)); err != nil {
			return err
		}
		return a.donorEvent(r.Context(), tx, d.id, "email_changed", "")
	})
	if err != nil {
		return err
	}
	if oldEmail != "" && !strings.EqualFold(oldEmail, row.email) {
		// Best effort: the change is made either way, but the old address should know.
		_ = a.donors.mailer.Send(r.Context(), oldEmail, "Your Glassbox email was changed", "The email on your Glassbox donor account was changed. If this was not you, sign in and check your account, and use your recovery code if you cannot.")
	}
	lib.WriteJSON(w, http.StatusOK, map[string]any{"email": maskEmail(row.email), "verified": true})
	return nil
}

// donorEmailRemove is DELETE /v1/donor/email. It refuses when the account has no passkey: the address would be its only way in besides the code.
func (a *App) donorEmailRemove(w http.ResponseWriter, r *http.Request, d donorSess) error {
	err := a.tx(r.Context(), func(tx pgx.Tx) error {
		var n int
		if err := tx.QueryRow(r.Context(), `SELECT count(*) FROM donor_credentials WHERE donor_id=$1 AND revoked_at IS NULL AND NOT clone_flagged`, d.id).Scan(&n); err != nil {
			return err
		}
		if n == 0 {
			return fail(http.StatusConflict, "add a passkey first: the email is the only way into this account besides its recovery code")
		}
		if _, err := tx.Exec(r.Context(), `UPDATE donors SET email_enc=NULL, email_hash=NULL, email_verified_at=NULL, notify_receipt=false, notify_used=false WHERE id=$1`, d.id); err != nil {
			return err
		}
		return a.donorEvent(r.Context(), tx, d.id, "email_removed", "")
	})
	if err != nil {
		return err
	}
	lib.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
	return nil
}
