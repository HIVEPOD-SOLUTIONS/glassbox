package main

// WebAuthn ceremonies and passkey management for charity staff. See docs/passkeys.md.

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/protocol/webauthncose"
	"github.com/go-webauthn/webauthn/webauthn"
	"github.com/jackc/pgx/v5"

	"glassbox/lib"
	"glassbox/services/api/internal/enrollment"
)

// wUser adapts a staff member to webauthn.User. The user handle is the staff id: authorisation
// always goes through the stored credential, never through the handle alone.
type wUser struct {
	id, name string
	creds    []webauthn.Credential
}

func (u wUser) WebAuthnID() []byte                         { return []byte(u.id) }
func (u wUser) WebAuthnName() string                       { return u.id }
func (u wUser) WebAuthnDisplayName() string                { return u.name }
func (u wUser) WebAuthnCredentials() []webauthn.Credential { return u.creds }

const maxCredentialName = 60

var (
	errChallenge   = fail(http.StatusBadRequest, "this attempt expired or was already used; start again")
	errEnrollment  = fail(http.StatusBadRequest, "this enrollment link has expired or was already used; ask an admin for a new one")
	errNotAccepted = fail(http.StatusUnauthorized, "that passkey was not accepted")
)

func ptr[T any](v T) *T { return &v }

// loadUser reads a staff member and their usable (not revoked, not flagged) credentials.
func loadUser(ctx context.Context, tx pgx.Tx, staffID string) (wUser, error) {
	u := wUser{id: staffID}
	if err := tx.QueryRow(ctx, `SELECT display_name FROM staff WHERE id=$1`, staffID).Scan(&u.name); err != nil {
		return u, err
	}
	rows, err := tx.Query(ctx, `SELECT credential FROM staff_credentials WHERE staff_id=$1 AND revoked_at IS NULL AND NOT clone_flagged`, staffID)
	if err != nil {
		return u, err
	}
	defer rows.Close()
	for rows.Next() {
		var raw []byte
		var c webauthn.Credential
		if err := rows.Scan(&raw); err != nil {
			return u, err
		}
		if err := json.Unmarshal(raw, &c); err != nil {
			return u, err
		}
		u.creds = append(u.creds, c)
	}
	return u, rows.Err()
}

func (a *App) storeChallenge(ctx context.Context, kind string, sd *webauthn.SessionData, staffID, enrollID string) (string, error) {
	raw, _ := json.Marshal(sd)
	id := newToken("chl_")
	err := a.tx(ctx, func(tx pgx.Tx) error {
		// Old ceremony state is of no use to anyone; keep the table small.
		if _, err := tx.Exec(ctx, `DELETE FROM staff_challenges WHERE expires_at < now() - interval '1 hour'`); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO staff_challenges (id, charity_id, kind, session_data, staff_id, enrollment_id, expires_at)
			VALUES ($1,$2,$3,$4::jsonb,NULLIF($5,''),NULLIF($6,''), now() + make_interval(secs => $7::double precision))`,
			id, a.charityID, kind, string(raw), staffID, enrollID, a.authCfg.challengeTTL.Seconds())
		return err
	})
	return id, err
}

// consumeChallenge marks a challenge used and returns what it was issued for. It commits before
// anything is verified, so a challenge is spent whether or not the answer turns out to be good.
func (a *App) consumeChallenge(ctx context.Context, kind, id string) (sd webauthn.SessionData, staffID, enrollID string, err error) {
	var raw []byte
	err = a.tx(ctx, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `UPDATE staff_challenges SET used_at = now()
			WHERE id=$1 AND kind=$2 AND used_at IS NULL AND expires_at > now()
			RETURNING session_data, COALESCE(staff_id,''), COALESCE(enrollment_id,'')`, id, kind).Scan(&raw, &staffID, &enrollID)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return sd, "", "", errChallenge
	}
	if err != nil {
		return sd, "", "", err
	}
	return sd, staffID, enrollID, json.Unmarshal(raw, &sd)
}

// ---- login ----

// loginBegin starts a discoverable-credential sign-in: no staff id, the authenticator offers the
// passkeys it holds for this site. User verification is required.
func (a *App) loginBegin(w http.ResponseWriter, r *http.Request) error {
	opts, sd, err := a.pk.wa.BeginDiscoverableLogin(webauthn.WithUserVerification(protocol.VerificationRequired))
	if err != nil {
		return err
	}
	id, err := a.storeChallenge(r.Context(), "login", sd, "", "")
	if err != nil {
		return err
	}
	lib.WriteJSON(w, http.StatusOK, map[string]any{"challenge_id": id, "options": opts})
	return nil
}

type finishReq struct {
	ChallengeID string          `json:"challenge_id"`
	Credential  json.RawMessage `json:"credential"`
	Name        string          `json:"name"`
}

func (a *App) loginFinish(w http.ResponseWriter, r *http.Request) error {
	var in finishReq
	if !lib.ReadJSON(w, r, &in) {
		return nil
	}
	ctx := r.Context()
	sd, _, _, err := a.consumeChallenge(ctx, "login", in.ChallengeID)
	if err != nil {
		return err
	}
	parsed, err := protocol.ParseCredentialRequestResponseBytes(in.Credential)
	if err != nil {
		return fail(http.StatusBadRequest, "the browser's answer was not understood")
	}
	var credRow, staffID string
	lookup := func(rawID, userHandle []byte) (webauthn.User, error) {
		var u wUser
		err := a.tx(ctx, func(tx pgx.Tx) error {
			if err := tx.QueryRow(ctx, `SELECT id, staff_id FROM staff_credentials WHERE credential_id=$1 AND revoked_at IS NULL AND NOT clone_flagged`, rawID).
				Scan(&credRow, &staffID); err != nil {
				return err
			}
			var err error
			u, err = loadUser(ctx, tx, staffID)
			return err
		})
		return u, err
	}
	cred, err := a.pk.wa.ValidateDiscoverableLogin(lookup, sd, parsed)
	if err != nil {
		log.Printf("passkey login refused: %v", err)
		if staffID != "" {
			_ = a.tx(ctx, func(tx pgx.Tx) error {
				return a.audit(ctx, tx, "login_failed", staffID, "", credRow, "assertion rejected")
			})
		}
		return errNotAccepted
	}
	if cred.Authenticator.CloneWarning {
		// The counter did not advance: the private key may exist in two places. Refuse, and take
		// the credential out of use until an admin has looked at it.
		_ = a.tx(ctx, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `UPDATE staff_credentials SET clone_flagged = true WHERE id=$1`, credRow); err != nil {
				return err
			}
			if err := revokeSessionsOf(ctx, tx, credRow, "clone suspected"); err != nil {
				return err
			}
			return a.audit(ctx, tx, "clone_suspected", staffID, "", credRow, "signature counter did not increase")
		})
		return errNotAccepted
	}
	raw, _ := json.Marshal(cred)
	var token string
	var exp time.Time
	var s Staff
	err = a.tx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE staff_credentials SET credential=$2::jsonb, sign_count=$3, last_used_at=now() WHERE id=$1`,
			credRow, string(raw), int64(cred.Authenticator.SignCount)); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `SELECT id, display_name, role, COALESCE(signing_did,'') FROM staff WHERE id=$1`, staffID).
			Scan(&s.ID, &s.Name, &s.Role, &s.SigningDID); err != nil {
			return err
		}
		// Rotation: a session the browser still holds does not survive a new sign-in.
		if old := r.Header.Get(sessionHeader); old != "" {
			if _, err := tx.Exec(ctx, `UPDATE staff_sessions SET revoked_at = now(), revoked_reason = 'rotated' WHERE token_hash=$1 AND revoked_at IS NULL`, hashToken(old)); err != nil {
				return err
			}
		}
		var err error
		if token, exp, err = a.newSession(ctx, tx, staffID, credRow); err != nil {
			return err
		}
		return a.audit(ctx, tx, "login", staffID, "", credRow, "passkey")
	})
	if err != nil {
		return err
	}
	lib.WriteJSON(w, http.StatusOK, map[string]any{"session": token, "expires_at": exp, "idle_seconds": int(a.authCfg.sessionIdle.Seconds()), "staff": s})
	return nil
}

// ---- enrollment and registration ----

type enrollRow struct {
	id, staffID string
}

// enrollmentFor finds an unused, unexpired enrollment by its token. Every failure looks the same.
func (a *App) enrollmentFor(ctx context.Context, tx pgx.Tx, token string) (enrollRow, error) {
	var e enrollRow
	err := tx.QueryRow(ctx, `SELECT id, staff_id FROM staff_enrollments WHERE token_hash=$1 AND used_at IS NULL AND expires_at > now()`, enrollment.Hash(token)).Scan(&e.id, &e.staffID)
	if errors.Is(err, pgx.ErrNoRows) {
		return e, errEnrollment
	}
	return e, err
}

func (a *App) createEnrollment(w http.ResponseWriter, r *http.Request, admin Staff) error {
	if !a.passkeysOn() {
		return fail(http.StatusConflict, "passkey sign-in is not enabled (STAFF_AUTH is %q)", a.authCfg.mode)
	}
	staffID := r.PathValue("id")
	if len(staffID) > enrollment.MaxStaffIDLen {
		return fail(http.StatusBadRequest, "staff id is too long for a passkey user handle")
	}
	var token, name string
	var exp time.Time
	err := a.tx(r.Context(), func(tx pgx.Tx) error {
		// An administrator who already has a passkey can be given another only by themselves (signed in, "Add a passkey
		// for me"). Otherwise one administrator could mint a link for another, register their own authenticator under
		// that staff id, and be both people in every two-person rule (the treasury controls, resolving a stuck payout).
		// An administrator with no passkey yet has to be enrolled by someone: that first link is the one to watch
		// (every enrollment is audited, docs/passkeys.md).
		if staffID != admin.ID {
			var role string
			var active int
			err := tx.QueryRow(r.Context(), `SELECT role, (SELECT count(*) FROM staff_credentials c WHERE c.staff_id=staff.id AND c.revoked_at IS NULL AND NOT c.clone_flagged) FROM staff WHERE id=$1`, staffID).Scan(&role, &active)
			if err == nil && role == "admin" && active > 0 {
				return fail(http.StatusForbidden, "an administrator who already has a passkey can only add another for themselves: ask them to sign in and use \"Add a passkey for me\"")
			}
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
		}
		var err error
		token, exp, name, err = enrollment.Create(r.Context(), tx, a.charityID, staffID, admin.ID, a.authCfg.enrollmentTTL)
		return err
	})
	if err != nil {
		return err
	}
	lib.WriteJSON(w, http.StatusCreated, map[string]any{"token": token, "staff_id": staffID, "display_name": name, "expires_at": exp})
	return nil
}

type registerBeginReq struct {
	Token string `json:"token"`
}

func (a *App) registerBegin(w http.ResponseWriter, r *http.Request) error {
	var in registerBeginReq
	if !lib.ReadJSON(w, r, &in) {
		return nil
	}
	ctx := r.Context()
	var u wUser
	var enr enrollRow
	if err := a.tx(ctx, func(tx pgx.Tx) error {
		var err error
		if enr, err = a.enrollmentFor(ctx, tx, in.Token); err != nil {
			return err
		}
		u, err = loadUser(ctx, tx, enr.staffID)
		return err
	}); err != nil {
		return err
	}
	var exclude []protocol.CredentialDescriptor
	for _, c := range u.creds {
		exclude = append(exclude, protocol.CredentialDescriptor{Type: protocol.PublicKeyCredentialType, CredentialID: c.ID})
	}
	creation, sd, err := a.pk.wa.BeginRegistration(u,
		webauthn.WithAuthenticatorSelection(protocol.AuthenticatorSelection{
			ResidentKey:        protocol.ResidentKeyRequirementPreferred,
			RequireResidentKey: ptr(false),
			UserVerification:   protocol.VerificationRequired,
		}),
		webauthn.WithConveyancePreference(protocol.PreferNoAttestation),
		// ES256 first: only a P-256 passkey can sign records. RS256 stays as a fallback so an old authenticator can still sign in.
		webauthn.WithCredentialParameters([]protocol.CredentialParameter{
			{Type: protocol.PublicKeyCredentialType, Algorithm: webauthncose.AlgES256},
			{Type: protocol.PublicKeyCredentialType, Algorithm: webauthncose.AlgRS256},
		}),
		webauthn.WithExclusions(exclude))
	if err != nil {
		return err
	}
	id, err := a.storeChallenge(ctx, "register", sd, enr.staffID, enr.id)
	if err != nil {
		return err
	}
	lib.WriteJSON(w, http.StatusOK, map[string]any{"challenge_id": id, "options": creation, "display_name": u.name})
	return nil
}

func (a *App) registerFinish(w http.ResponseWriter, r *http.Request) error {
	var in finishReq
	if !lib.ReadJSON(w, r, &in) {
		return nil
	}
	ctx := r.Context()
	name := strings.TrimSpace(in.Name)
	if name == "" {
		name = "Passkey"
	}
	if len([]rune(name)) > maxCredentialName {
		return fail(http.StatusBadRequest, "name the passkey in %d characters or fewer", maxCredentialName)
	}
	sd, staffID, enrollID, err := a.consumeChallenge(ctx, "register", in.ChallengeID)
	if err != nil {
		return err
	}
	parsed, err := protocol.ParseCredentialCreationResponseBytes(in.Credential)
	if err != nil {
		return fail(http.StatusBadRequest, "the browser's answer was not understood")
	}
	var u wUser
	if err := a.tx(ctx, func(tx pgx.Tx) error {
		var err error
		u, err = loadUser(ctx, tx, staffID)
		return err
	}); err != nil {
		return err
	}
	cred, err := a.pk.wa.CreateCredential(u, sd, parsed)
	if err != nil {
		log.Printf("passkey registration refused: %v", err)
		return fail(http.StatusBadRequest, "that passkey could not be verified (wrong site, or the device did not confirm it was you)")
	}
	raw, _ := json.Marshal(cred)
	row := newToken("pkc_")
	err = a.tx(ctx, func(tx pgx.Tx) error {
		// The link is spent here, in the same transaction that stores the credential, so two
		// concurrent finishes cannot both succeed.
		tag, err := tx.Exec(ctx, `UPDATE staff_enrollments SET used_at = now(), credential_id = NULL WHERE id=$1 AND used_at IS NULL AND expires_at > now()`, enrollID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return errEnrollment
		}
		if _, err := tx.Exec(ctx, `INSERT INTO staff_credentials (id, charity_id, staff_id, credential_id, credential, name, sign_count)
			VALUES ($1,$2,$3,$4,$5::jsonb,$6,$7)`, row, a.charityID, staffID, cred.ID, string(raw), name, int64(cred.Authenticator.SignCount)); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE staff_enrollments SET credential_id=$2 WHERE id=$1`, enrollID, row); err != nil {
			return err
		}
		return a.audit(ctx, tx, "enrollment_redeemed", staffID, "", row, enrollID)
	})
	if err != nil {
		if strings.Contains(err.Error(), "staff_credentials_credential_id_key") {
			return fail(http.StatusConflict, "that authenticator already has a passkey registered here")
		}
		return err
	}
	lib.WriteJSON(w, http.StatusCreated, map[string]any{"id": row, "name": name})
	return nil
}

// ---- management ----

func (a *App) listStaff(w http.ResponseWriter, r *http.Request, _ Staff) error {
	out := []map[string]any{}
	err := a.tx(r.Context(), func(tx pgx.Tx) error {
		rows, err := tx.Query(r.Context(), `SELECT s.id, s.display_name, s.role,
			(SELECT count(*) FROM staff_credentials c WHERE c.staff_id=s.id AND c.revoked_at IS NULL AND NOT c.clone_flagged)
			FROM staff s ORDER BY s.display_name, s.id`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id, name, role string
			var n int
			if err := rows.Scan(&id, &name, &role, &n); err != nil {
				return err
			}
			out = append(out, map[string]any{"id": id, "display_name": name, "role": role, "passkeys": n})
		}
		return rows.Err()
	})
	if err != nil {
		return err
	}
	lib.WriteJSON(w, http.StatusOK, out)
	return nil
}

// staffRoles are the roles an admin can give a new staff member.
var staffRoles = map[string]bool{"admin": true, "program_lead": true, "reviewer": true}

// createStaff adds a person to the charity. It gives them no way to sign in: an admin then creates their one-time
// passkey link, which is audited. Adding an admin is allowed (the first link for an admin without a passkey is the
// one that is watched, see createEnrollment).
func (a *App) createStaff(w http.ResponseWriter, r *http.Request, admin Staff) error {
	var in struct {
		DisplayName string `json:"display_name"`
		Role        string `json:"role"`
	}
	if !lib.ReadJSON(w, r, &in) {
		return nil
	}
	in.DisplayName = strings.TrimSpace(in.DisplayName)
	if n := len([]rune(in.DisplayName)); n == 0 || n > 80 || strings.ContainsAny(in.DisplayName, "\r\n\t") {
		return fail(http.StatusBadRequest, "display_name must be 1 to 80 characters on one line")
	}
	if !staffRoles[in.Role] {
		return fail(http.StatusBadRequest, "role must be admin, program_lead or reviewer")
	}
	id := lib.NewID("stf")
	err := a.tx(r.Context(), func(tx pgx.Tx) error {
		if _, err := tx.Exec(r.Context(), `INSERT INTO staff (id, charity_id, display_name, role) VALUES ($1,$2,$3,$4)`, id, a.charityID, in.DisplayName, in.Role); err != nil {
			return err
		}
		return a.audit(r.Context(), tx, "staff_added", id, admin.ID, "", in.Role)
	})
	if err != nil {
		return err
	}
	lib.WriteJSON(w, http.StatusCreated, map[string]any{"id": id, "display_name": in.DisplayName, "role": in.Role, "passkeys": 0})
	return nil
}

func selfOrAdmin(s Staff, id string) error {
	if s.ID != id && s.Role != "admin" {
		return fail(http.StatusForbidden, "you can only manage your own passkeys")
	}
	return nil
}

func (a *App) listPasskeys(w http.ResponseWriter, r *http.Request, s Staff) error {
	id := r.PathValue("id")
	if err := selfOrAdmin(s, id); err != nil {
		return err
	}
	out := []map[string]any{}
	err := a.tx(r.Context(), func(tx pgx.Tx) error {
		rows, err := tx.Query(r.Context(), `SELECT id, name, created_at, last_used_at, clone_flagged FROM staff_credentials
			WHERE staff_id=$1 AND revoked_at IS NULL ORDER BY created_at`, id)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var cid, name string
			var created time.Time
			var last *time.Time
			var flagged bool
			if err := rows.Scan(&cid, &name, &created, &last, &flagged); err != nil {
				return err
			}
			out = append(out, map[string]any{"id": cid, "name": name, "created_at": created, "last_used_at": last, "clone_flagged": flagged})
		}
		return rows.Err()
	})
	if err != nil {
		return err
	}
	lib.WriteJSON(w, http.StatusOK, out)
	return nil
}

// revokePasskey removes a passkey and ends every session it opened. In passkey-only mode it
// refuses to remove the last usable passkey any admin has, which would leave nobody able to sign
// in as an admin (the recovery for that is an operator's, see docs/passkeys.md).
func (a *App) revokePasskey(w http.ResponseWriter, r *http.Request, s Staff) error {
	staffID, credRow := r.PathValue("id"), r.PathValue("cred")
	if err := selfOrAdmin(s, staffID); err != nil {
		return err
	}
	ctx := r.Context()
	err := a.tx(ctx, func(tx pgx.Tx) error {
		// Serialise revocations so two admins cannot each remove "the other" last passkey.
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(727275)`); err != nil {
			return err
		}
		var flagged bool
		var role string
		if err := tx.QueryRow(ctx, `SELECT c.clone_flagged, st.role FROM staff_credentials c JOIN staff st ON st.id=c.staff_id
			WHERE c.id=$1 AND c.staff_id=$2 AND c.revoked_at IS NULL`, credRow, staffID).Scan(&flagged, &role); err != nil {
			return err
		}
		if a.authCfg.mode == authPasskey && role == "admin" && !flagged {
			var others int
			if err := tx.QueryRow(ctx, `SELECT count(*) FROM staff_credentials c JOIN staff st ON st.id=c.staff_id
				WHERE st.role='admin' AND c.revoked_at IS NULL AND NOT c.clone_flagged AND c.id<>$1`, credRow).Scan(&others); err != nil {
				return err
			}
			if others == 0 {
				return fail(http.StatusConflict, "this is the only passkey any admin has, and sign-in is by passkey only; add another admin passkey first")
			}
		}
		if _, err := tx.Exec(ctx, `UPDATE staff_credentials SET revoked_at = now(), revoked_by = $2 WHERE id=$1`, credRow, s.ID); err != nil {
			return err
		}
		if err := revokeSessionsOf(ctx, tx, credRow, "passkey revoked"); err != nil {
			return err
		}
		actor := ""
		if s.ID != staffID {
			actor = s.ID
		}
		return a.audit(ctx, tx, "credential_revoked", staffID, actor, credRow, "")
	})
	if err != nil {
		return err
	}
	lib.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
	return nil
}
