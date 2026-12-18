package main

// Donor accounts: sign-up and sign-in by passkey, sessions, adding and removing passkeys, and recovery. A donor account holds a profile, the
// gifts made from it and one wallet (donor_wallet.go). It is anonymous: a passkey names nobody, and nothing here reaches the public log.
// See docs/donor-accounts.md.

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/protocol/webauthncose"
	"github.com/go-webauthn/webauthn/webauthn"
	"github.com/jackc/pgx/v5"

	"glassbox/lib"
)

// donorSessionHeader carries the donor's opaque session id from the web app's server to this API.
const donorSessionHeader = "X-Donor-Session"

const (
	donorSessionIdle = 8 * time.Hour
	donorSessionMax  = 30 * 24 * time.Hour
	maxDonorName     = 60
)

// donors is what the donor accounts need beyond the passkey settings: the chain settings the wallets sign with, and a mailer for the
// optional email codes (nil when no mail is set up).
type donors struct {
	chain  *giftWallets
	mailer donorMailer
	// uv is how hard a passkey must check the person: required (the default) refuses an approval the device gave without a PIN or fingerprint;
	// preferred accepts it. DONOR_USER_VERIFICATION=preferred is for a test network and for devices that cannot verify, and is weaker: whoever
	// holds an unlocked device can approve a gift. The wallet can still only pay into this charity's treasury.
	uv protocol.UserVerificationRequirement
	// siteURL is the address of the web app, for the links in notices: DONOR_SITE_URL, else the first WEBAUTHN_ORIGINS entry (the same site).
	siteURL string
}

var (
	donorCeremonyLimit = newRateLimiter(30, time.Minute) // passkey ceremonies per client
	donorRecoverLimit  = newRateLimiter(8, time.Hour)    // recovery attempts per client: a recovery code or a payment reference is a secret to guess
	donorLinkLimit     = newRateLimiter(10, time.Hour)   // lost-link lookups per client
	donorPayLimit      = newRateLimiter(20, time.Hour)   // payments a client may start
	errDonorChallenge  = fail(http.StatusBadRequest, "this attempt expired or was already used; start again")
	errDonorSession    = fail(http.StatusUnauthorized, "your session has ended; sign in again")
	errDonorPasskey    = fail(http.StatusUnauthorized, "that passkey was not accepted")
)

// donorsFromEnv returns nil unless DONOR_ACCOUNTS=1. Accounts hold a wallet, so they follow the same rule as gift wallets: the chain settings
// are required, and outside development so is a KMS-wrapped vault key.
func donorsFromEnv(getenv func(string) string, cv *chainVerifier, dev bool, pk *passkeys) (*donors, error) {
	if strings.TrimSpace(getenv("DONOR_ACCOUNTS")) != "1" {
		return nil, nil
	}
	if pk == nil {
		return nil, errors.New("DONOR_ACCOUNTS=1 needs passkeys: set STAFF_AUTH=passkey (or both) with WEBAUTHN_RP_ID and WEBAUTHN_ORIGINS")
	}
	g, err := walletSettings("DONOR_ACCOUNTS", getenv, cv, dev)
	if err != nil {
		return nil, err
	}
	m, err := donorMailerFromEnv(getenv, dev)
	if err != nil {
		return nil, err
	}
	uv := protocol.VerificationRequired
	switch v := strings.ToLower(strings.TrimSpace(getenv("DONOR_USER_VERIFICATION"))); v {
	case "", "required":
	case "preferred":
		uv = protocol.VerificationPreferred
	default:
		return nil, fmt.Errorf("DONOR_USER_VERIFICATION must be required or preferred, not %q", v)
	}
	site := strings.TrimRight(strings.TrimSpace(getenv("DONOR_SITE_URL")), "/")
	if site == "" {
		site = strings.TrimSpace(strings.Split(getenv("WEBAUTHN_ORIGINS"), ",")[0])
	}
	return &donors{chain: g, mailer: m, uv: uv, siteURL: site}, nil
}

func (a *App) donorUV() protocol.UserVerificationRequirement {
	if a.donors != nil && a.donors.uv != "" {
		return a.donors.uv
	}
	return protocol.VerificationRequired
}

// donor guards a donor endpoint: accounts must be on, and the caller must hold a live session.
func (a *App) donor(fn func(w http.ResponseWriter, r *http.Request, d donorSess) error) http.HandlerFunc {
	return h(func(w http.ResponseWriter, r *http.Request) error {
		if a.donors == nil {
			return fail(http.StatusNotFound, "donor accounts are not enabled on this server")
		}
		d, err := a.donorFromSession(r.Context(), r.Header.Get(donorSessionHeader))
		if err != nil {
			return err
		}
		return fn(w, r, d)
	})
}

// donorOpen guards a donor endpoint anyone may reach: accounts must be on, and the caller is limited by address.
func (a *App) donorOpen(lim *rateLimiter, fn func(w http.ResponseWriter, r *http.Request) error) http.HandlerFunc {
	return h(func(w http.ResponseWriter, r *http.Request) error {
		if a.donors == nil {
			return fail(http.StatusNotFound, "donor accounts are not enabled on this server")
		}
		if !lim.allow(a.clientIP(r)) {
			w.Header().Set("Retry-After", "60")
			return fail(http.StatusTooManyRequests, "too many attempts; wait a while and try again")
		}
		return fn(w, r)
	})
}

type donorSess struct {
	id, name, sessionID, via string
}

func (a *App) donorFromSession(ctx context.Context, token string) (donorSess, error) {
	if token == "" {
		return donorSess{}, errDonorSession
	}
	var d donorSess
	err := a.tx(ctx, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `SELECT d.id, d.display_name, s.id, s.via FROM donor_sessions s JOIN donors d ON d.id=s.donor_id
			WHERE s.token_hash=$1 AND s.revoked_at IS NULL AND s.expires_at > now()
			  AND s.last_seen_at > now() - make_interval(secs => $2::double precision)`, hashToken(token), donorSessionIdle.Seconds()).Scan(&d.id, &d.name, &d.sessionID, &d.via)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE donor_sessions SET last_seen_at=now() WHERE id=$1`, d.sessionID)
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return donorSess{}, errDonorSession
	}
	return d, err
}

func (a *App) newDonorSession(ctx context.Context, tx pgx.Tx, donorID, via string) (string, time.Time, error) {
	token := newToken("gbd_")
	var exp time.Time
	err := tx.QueryRow(ctx, `INSERT INTO donor_sessions (id, charity_id, token_hash, donor_id, via, expires_at)
		VALUES ($1,$2,$3,$4,$5, now() + make_interval(secs => $6::double precision)) RETURNING expires_at`,
		newToken("dss_"), a.charityID, hashToken(token), donorID, via, donorSessionMax.Seconds()).Scan(&exp)
	return token, exp, err
}

func (a *App) donorEvent(ctx context.Context, tx pgx.Tx, donorID, kind, detail string) error {
	_, err := tx.Exec(ctx, `INSERT INTO donor_events (charity_id, donor_id, kind, detail) VALUES ($1,NULLIF($2,''),$3,$4)`, a.charityID, donorID, kind, detail)
	return err
}

func sessionJSON(token string, exp time.Time, extra map[string]any) map[string]any {
	out := map[string]any{"session": token, "expires_at": exp, "idle_seconds": int(donorSessionIdle.Seconds())}
	for k, v := range extra {
		out[k] = v
	}
	return out
}

// ---- ceremony state ----

func (a *App) donorChallenge(ctx context.Context, kind string, sd *webauthn.SessionData, donorID string, payload any) (string, error) {
	var raw []byte
	if sd != nil {
		raw, _ = json.Marshal(sd)
	}
	pl, _ := json.Marshal(payload)
	if payload == nil {
		pl = []byte("{}")
	}
	id := newToken("dch_")
	err := a.tx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `DELETE FROM donor_challenges WHERE expires_at < now() - interval '1 hour'`); err != nil {
			return err
		}
		var sdArg any
		if raw != nil {
			sdArg = string(raw)
		}
		_, err := tx.Exec(ctx, `INSERT INTO donor_challenges (id, charity_id, kind, session_data, donor_id, payload, expires_at)
			VALUES ($1,$2,$3,$4::jsonb,NULLIF($5,''),$6::jsonb, now() + make_interval(secs => $7::double precision))`,
			id, a.charityID, kind, sdArg, donorID, string(pl), a.authCfg.challengeTTL.Seconds())
		return err
	})
	return id, err
}

type takenChallenge struct {
	sd      webauthn.SessionData
	donorID string
	payload json.RawMessage
}

// takeDonorChallenge marks a challenge used and returns what it was issued for. It commits before anything is verified, so a challenge is
// spent whether or not the answer turns out to be good.
func (a *App) takeDonorChallenge(ctx context.Context, kind, id string) (takenChallenge, error) {
	var c takenChallenge
	var raw []byte
	err := a.tx(ctx, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `UPDATE donor_challenges SET used_at=now() WHERE id=$1 AND kind=$2 AND used_at IS NULL AND expires_at > now()
			RETURNING session_data, COALESCE(donor_id,''), payload`, id, kind).Scan(&raw, &c.donorID, &c.payload)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return c, errDonorChallenge
	}
	if err != nil {
		return c, err
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &c.sd); err != nil {
			return c, err
		}
	}
	return c, nil
}

func (a *App) loadDonorUser(ctx context.Context, tx pgx.Tx, donorID string) (wUser, error) {
	u := wUser{id: donorID}
	if err := tx.QueryRow(ctx, `SELECT display_name FROM donors WHERE id=$1`, donorID).Scan(&u.name); err != nil {
		return u, err
	}
	rows, err := tx.Query(ctx, `SELECT credential FROM donor_credentials WHERE donor_id=$1 AND revoked_at IS NULL AND NOT clone_flagged`, donorID)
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

func (a *App) registrationOptions(u wUser) []webauthn.RegistrationOption {
	var exclude []protocol.CredentialDescriptor
	for _, c := range u.creds {
		exclude = append(exclude, protocol.CredentialDescriptor{Type: protocol.PublicKeyCredentialType, CredentialID: c.ID})
	}
	return []webauthn.RegistrationOption{
		// A donor signs in without typing anything, so the passkey must be one the device can offer by itself.
		webauthn.WithAuthenticatorSelection(protocol.AuthenticatorSelection{
			ResidentKey:        protocol.ResidentKeyRequirementRequired,
			RequireResidentKey: ptr(true),
			UserVerification:   a.donorUV(),
		}),
		webauthn.WithConveyancePreference(protocol.PreferNoAttestation),
		webauthn.WithCredentialParameters([]protocol.CredentialParameter{
			{Type: protocol.PublicKeyCredentialType, Algorithm: webauthncose.AlgES256},
			{Type: protocol.PublicKeyCredentialType, Algorithm: webauthncose.AlgRS256},
		}),
		webauthn.WithExclusions(exclude),
	}
}

func credentialName(s string) (string, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		s = "Passkey"
	}
	if len([]rune(s)) > maxCredentialName || strings.ContainsAny(s, "\r\n\t") {
		return "", fail(http.StatusBadRequest, "name the passkey in %d characters or fewer", maxCredentialName)
	}
	return s, nil
}

func cleanDonorName(s string) (string, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "Donor", nil
	}
	if n := len([]rune(s)); n > maxDonorName || strings.ContainsAny(s, "\r\n\t") {
		return "", fail(http.StatusBadRequest, "the name must be one line of %d characters or fewer", maxDonorName)
	}
	return s, nil
}

// ---- sign-up ----

// donorRegisterBegin is POST /v1/donor/register/begin {"display_name"}: the passkey ceremony for a new account. Nothing is stored until it is
// finished, so an abandoned attempt leaves no account behind.
func (a *App) donorRegisterBegin(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		DisplayName string `json:"display_name"`
	}
	if !lib.ReadJSON(w, r, &in) {
		return nil
	}
	name, err := cleanDonorName(in.DisplayName)
	if err != nil {
		return err
	}
	id := lib.NewID("dnr")
	creation, sd, err := a.pk.wa.BeginRegistration(wUser{id: id, name: name}, a.registrationOptions(wUser{})...)
	if err != nil {
		return err
	}
	cid, err := a.donorChallenge(r.Context(), "register", sd, id, map[string]string{"name": name})
	if err != nil {
		return err
	}
	lib.WriteJSON(w, http.StatusOK, map[string]any{"challenge_id": cid, "options": creation})
	return nil
}

// donorRegisterFinish creates the account, its first passkey, its wallet and its recovery code, and signs the donor in. The recovery code is
// shown here and never again.
func (a *App) donorRegisterFinish(w http.ResponseWriter, r *http.Request) error {
	var in finishReq
	if !lib.ReadJSON(w, r, &in) {
		return nil
	}
	ctx := r.Context()
	name, err := credentialName(in.Name)
	if err != nil {
		return err
	}
	ch, err := a.takeDonorChallenge(ctx, "register", in.ChallengeID)
	if err != nil {
		return err
	}
	var pl struct {
		Name string `json:"name"`
	}
	_ = json.Unmarshal(ch.payload, &pl)
	parsed, err := protocol.ParseCredentialCreationResponseBytes(in.Credential)
	if err != nil {
		return fail(http.StatusBadRequest, "the browser's answer was not understood")
	}
	cred, err := a.pk.wa.CreateCredential(wUser{id: ch.donorID, name: pl.Name}, ch.sd, parsed)
	if err != nil {
		log.Printf("donor registration refused: %s", whyRefused(err))
		return fail(http.StatusBadRequest, "that passkey could not be verified (wrong site, or the device did not confirm it was you)")
	}
	code, codeHash := a.newRecoveryCode()
	var token string
	var exp time.Time
	err = a.tx(ctx, func(tx pgx.Tx) error {
		if err := a.insertDonor(ctx, tx, ch.donorID, pl.Name, codeHash); err != nil {
			return err
		}
		if err := a.addDonorCredential(ctx, tx, ch.donorID, name, cred); err != nil {
			return err
		}
		var err error
		if token, exp, err = a.newDonorSession(ctx, tx, ch.donorID, "passkey"); err != nil {
			return err
		}
		return a.donorEvent(ctx, tx, ch.donorID, "account_created", "passkey")
	})
	if err != nil {
		if strings.Contains(err.Error(), "donor_credentials_credential_id_key") {
			return fail(http.StatusConflict, "that authenticator already has a passkey registered here: sign in with it")
		}
		return err
	}
	lib.WriteJSON(w, http.StatusCreated, sessionJSON(token, exp, map[string]any{"donor_id": ch.donorID, "display_name": pl.Name, "recovery_code": code}))
	return nil
}

// insertDonor writes the account row and its wallet. The wallet's key is made here and sealed at once; it never exists in the clear
// outside this call.
func (a *App) insertDonor(ctx context.Context, tx pgx.Tx, id, name, recoveryHash string) error {
	if _, err := tx.Exec(ctx, `INSERT INTO donors (id, charity_id, display_name, recovery_hash, recovery_set_at) VALUES ($1,$2,$3,NULLIF($4,''), CASE WHEN $4 = '' THEN NULL ELSE now() END)`,
		id, a.charityID, name, recoveryHash); err != nil {
		return err
	}
	key, addr, err := newWalletKey(a.donors.chain, a.chainVerify)
	if err != nil {
		return err
	}
	defer wipe(key)
	_, err = tx.Exec(ctx, `INSERT INTO donor_wallets (donor_id, charity_id, address, sealed_key) VALUES ($1,$2,$3,$4)`, id, a.charityID, addr, a.vault.Seal(key, "donor-wallet:"+id))
	return err
}

func (a *App) addDonorCredential(ctx context.Context, tx pgx.Tx, donorID, name string, cred *webauthn.Credential) error {
	raw, _ := json.Marshal(cred)
	_, err := tx.Exec(ctx, `INSERT INTO donor_credentials (id, charity_id, donor_id, credential_id, credential, name, sign_count)
		VALUES ($1,$2,$3,$4,$5::jsonb,$6,$7)`, newToken("dpk_"), a.charityID, donorID, cred.ID, string(raw), name, int64(cred.Authenticator.SignCount))
	return err
}

func wipe(b []byte) {
	for i := range b {
		b[i] = 0
	}
}

// ---- recovery codes ----

// A recovery code is 100 random bits in Crockford base32, shown as GBX-XXXXX-XXXXX-XXXXX-XXXXX. Only its hash is stored.
const crockford = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"

func (a *App) newRecoveryCode() (code, hash string) {
	b := make([]byte, 20)
	_, _ = rand.Read(b)
	var sb strings.Builder
	sb.WriteString("GBX")
	for i, x := range b {
		if i%5 == 0 {
			sb.WriteByte('-')
		}
		sb.WriteByte(crockford[int(x)%32])
	}
	code = sb.String()
	return code, a.recoveryHash(code)
}

// recoveryHash normalises what a person typed (case, dashes and spaces, the look-alike letters Crockford folds) before hashing it.
func (a *App) recoveryHash(code string) string {
	s := strings.ToUpper(code)
	var sb strings.Builder
	for _, r := range s {
		switch {
		case r == 'I' || r == 'L':
			r = '1'
		case r == 'O':
			r = '0'
		}
		if strings.ContainsRune(crockford, r) {
			sb.WriteRune(r)
		}
	}
	n := strings.TrimPrefix(sb.String(), "GBX")
	if len(n) != 20 {
		return "" // not a code: it matches nothing
	}
	return a.vault.Hash("donor-recovery", n)
}

// ---- sign-in ----

func (a *App) donorLoginBegin(w http.ResponseWriter, r *http.Request) error {
	opts, sd, err := a.pk.wa.BeginDiscoverableLogin(webauthn.WithUserVerification(a.donorUV()))
	if err != nil {
		return err
	}
	id, err := a.donorChallenge(r.Context(), "login", sd, "", nil)
	if err != nil {
		return err
	}
	lib.WriteJSON(w, http.StatusOK, map[string]any{"challenge_id": id, "options": opts})
	return nil
}

func (a *App) donorLoginFinish(w http.ResponseWriter, r *http.Request) error {
	var in finishReq
	if !lib.ReadJSON(w, r, &in) {
		return nil
	}
	ctx := r.Context()
	ch, err := a.takeDonorChallenge(ctx, "login", in.ChallengeID)
	if err != nil {
		return err
	}
	parsed, err := protocol.ParseCredentialRequestResponseBytes(in.Credential)
	if err != nil {
		return fail(http.StatusBadRequest, "the browser's answer was not understood")
	}
	var credRow, donorID string
	lookup := func(rawID, _ []byte) (webauthn.User, error) {
		var u wUser
		err := a.tx(ctx, func(tx pgx.Tx) error {
			if err := tx.QueryRow(ctx, `SELECT id, donor_id FROM donor_credentials WHERE credential_id=$1 AND revoked_at IS NULL AND NOT clone_flagged`, rawID).Scan(&credRow, &donorID); err != nil {
				return err
			}
			var err error
			u, err = a.loadDonorUser(ctx, tx, donorID)
			return err
		})
		return u, err
	}
	cred, err := a.pk.wa.ValidateDiscoverableLogin(lookup, ch.sd, parsed)
	if err != nil {
		log.Printf("donor passkey login refused: %s", whyRefused(err))
		return fail(http.StatusUnauthorized, "that passkey is not linked to a donor account: if you have not made one, use Create an account (a staff passkey does not work here)")
	}
	if err := a.afterAssertion(ctx, credRow, donorID, cred); err != nil {
		return err
	}
	var token string
	var exp time.Time
	var name string
	err = a.tx(ctx, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT display_name FROM donors WHERE id=$1`, donorID).Scan(&name); err != nil {
			return err
		}
		// A session the browser still holds does not survive a new sign-in.
		if old := r.Header.Get(donorSessionHeader); old != "" {
			if _, err := tx.Exec(ctx, `UPDATE donor_sessions SET revoked_at=now(), revoked_reason='rotated' WHERE token_hash=$1 AND revoked_at IS NULL`, hashToken(old)); err != nil {
				return err
			}
		}
		var err error
		if token, exp, err = a.newDonorSession(ctx, tx, donorID, "passkey"); err != nil {
			return err
		}
		return a.donorEvent(ctx, tx, donorID, "login", "passkey")
	})
	if err != nil {
		return err
	}
	lib.WriteJSON(w, http.StatusOK, sessionJSON(token, exp, map[string]any{"donor_id": donorID, "display_name": name}))
	return nil
}

// afterAssertion records a good assertion (the new signature counter) or, when the counter did not advance, takes the credential out of use:
// its private key may exist in two places.
func (a *App) afterAssertion(ctx context.Context, credRow, donorID string, cred *webauthn.Credential) error {
	if cred.Authenticator.CloneWarning {
		_ = a.tx(ctx, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `UPDATE donor_credentials SET clone_flagged=true WHERE id=$1`, credRow); err != nil {
				return err
			}
			return a.donorEvent(ctx, tx, donorID, "clone_suspected", "signature counter did not increase")
		})
		return errDonorPasskey
	}
	raw, _ := json.Marshal(cred)
	return a.tx(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE donor_credentials SET credential=$2::jsonb, sign_count=$3, last_used_at=now() WHERE id=$1`, credRow, string(raw), int64(cred.Authenticator.SignCount))
		return err
	})
}

func (a *App) donorLogout(w http.ResponseWriter, r *http.Request) error {
	if tok := r.Header.Get(donorSessionHeader); tok != "" && a.donors != nil {
		if err := a.tx(r.Context(), func(tx pgx.Tx) error {
			_, err := tx.Exec(r.Context(), `UPDATE donor_sessions SET revoked_at=now(), revoked_reason='logout' WHERE token_hash=$1 AND revoked_at IS NULL`, hashToken(tok))
			return err
		}); err != nil {
			return err
		}
	}
	lib.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
	return nil
}

// ---- passkeys on an account ----

func (a *App) donorPasskeys(w http.ResponseWriter, r *http.Request, d donorSess) error {
	out := []map[string]any{}
	err := a.tx(r.Context(), func(tx pgx.Tx) error {
		rows, err := tx.Query(r.Context(), `SELECT id, name, created_at, last_used_at FROM donor_credentials WHERE donor_id=$1 AND revoked_at IS NULL AND NOT clone_flagged ORDER BY created_at`, d.id)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id, name string
			var created time.Time
			var last *time.Time
			if err := rows.Scan(&id, &name, &created, &last); err != nil {
				return err
			}
			out = append(out, map[string]any{"id": id, "name": name, "created_at": created, "last_used_at": last})
		}
		return rows.Err()
	})
	if err != nil {
		return err
	}
	lib.WriteJSON(w, http.StatusOK, out)
	return nil
}

func (a *App) donorAddPasskeyBegin(w http.ResponseWriter, r *http.Request, d donorSess) error {
	var u wUser
	if err := a.tx(r.Context(), func(tx pgx.Tx) error {
		var err error
		u, err = a.loadDonorUser(r.Context(), tx, d.id)
		return err
	}); err != nil {
		return err
	}
	creation, sd, err := a.pk.wa.BeginRegistration(u, a.registrationOptions(u)...)
	if err != nil {
		return err
	}
	cid, err := a.donorChallenge(r.Context(), "add", sd, d.id, nil)
	if err != nil {
		return err
	}
	lib.WriteJSON(w, http.StatusOK, map[string]any{"challenge_id": cid, "options": creation})
	return nil
}

func (a *App) donorAddPasskeyFinish(w http.ResponseWriter, r *http.Request, d donorSess) error {
	var in finishReq
	if !lib.ReadJSON(w, r, &in) {
		return nil
	}
	name, err := credentialName(in.Name)
	if err != nil {
		return err
	}
	ch, err := a.takeDonorChallenge(r.Context(), "add", in.ChallengeID)
	if err != nil {
		return err
	}
	if ch.donorID != d.id {
		return errDonorChallenge // a ceremony begun for one account cannot be finished on another
	}
	parsed, err := protocol.ParseCredentialCreationResponseBytes(in.Credential)
	if err != nil {
		return fail(http.StatusBadRequest, "the browser's answer was not understood")
	}
	var u wUser
	if err := a.tx(r.Context(), func(tx pgx.Tx) error {
		var err error
		u, err = a.loadDonorUser(r.Context(), tx, d.id)
		return err
	}); err != nil {
		return err
	}
	cred, err := a.pk.wa.CreateCredential(u, ch.sd, parsed)
	if err != nil {
		log.Printf("donor passkey registration refused: %s", whyRefused(err))
		return fail(http.StatusBadRequest, "that passkey could not be verified (wrong site, or the device did not confirm it was you)")
	}
	err = a.tx(r.Context(), func(tx pgx.Tx) error {
		if err := a.addDonorCredential(r.Context(), tx, d.id, name, cred); err != nil {
			return err
		}
		return a.donorEvent(r.Context(), tx, d.id, "passkey_added", name)
	})
	if err != nil {
		if strings.Contains(err.Error(), "donor_credentials_credential_id_key") {
			return fail(http.StatusConflict, "that authenticator already has a passkey registered here")
		}
		return err
	}
	lib.WriteJSON(w, http.StatusCreated, map[string]any{"name": name})
	return nil
}

// donorRevokePasskey removes a passkey and ends every other session. It refuses to remove the last passkey of an account with no verified
// email: the recovery code would then be the only way back in.
func (a *App) donorRevokePasskey(w http.ResponseWriter, r *http.Request, d donorSess) error {
	cred := r.PathValue("cred")
	err := a.tx(r.Context(), func(tx pgx.Tx) error {
		if _, err := tx.Exec(r.Context(), `SELECT pg_advisory_xact_lock(hashtextextended($1, 2))`, "donor:"+d.id); err != nil {
			return err
		}
		var n int
		var verified bool
		if err := tx.QueryRow(r.Context(), `SELECT (SELECT count(*) FROM donor_credentials WHERE donor_id=$1 AND revoked_at IS NULL AND NOT clone_flagged),
			(SELECT email_verified_at IS NOT NULL FROM donors WHERE id=$1)`, d.id).Scan(&n, &verified); err != nil {
			return err
		}
		tag, err := tx.Exec(r.Context(), `UPDATE donor_credentials SET revoked_at=now() WHERE id=$1 AND donor_id=$2 AND revoked_at IS NULL`, cred, d.id)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return pgx.ErrNoRows
		}
		if n <= 1 && !verified {
			return fail(http.StatusConflict, "this is your only passkey: add another passkey or a verified email before removing it")
		}
		if _, err := tx.Exec(r.Context(), `UPDATE donor_sessions SET revoked_at=now(), revoked_reason='passkey revoked' WHERE donor_id=$1 AND id<>$2 AND revoked_at IS NULL`, d.id, d.sessionID); err != nil {
			return err
		}
		return a.donorEvent(r.Context(), tx, d.id, "passkey_revoked", cred)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return fail(http.StatusNotFound, "no such passkey")
	}
	if err != nil {
		return err
	}
	lib.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
	return nil
}

// ---- recovery ----

// donorRecoverCodeBegin is POST /v1/donor/recover/code/begin {"code"}: the recovery code opens a ceremony that adds a new passkey.
func (a *App) donorRecoverCodeBegin(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Code string `json:"code"`
	}
	if !lib.ReadJSON(w, r, &in) {
		return nil
	}
	hash := a.recoveryHash(in.Code)
	var donorID string
	if hash != "" {
		err := a.tx(r.Context(), func(tx pgx.Tx) error {
			return tx.QueryRow(r.Context(), `SELECT id FROM donors WHERE recovery_hash=$1`, hash).Scan(&donorID)
		})
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
	}
	if donorID == "" {
		return fail(http.StatusUnauthorized, "that recovery code was not accepted")
	}
	return a.beginRecovery(w, r, donorID, "code", hash)
}

// donorRecoverPaymentBegin is POST /v1/donor/recover/payment/begin {"payment_ref","amount"}: the reference of a gift made from this account,
// and its amount, open the same ceremony. A transaction hash on a public chain is not a secret, so this path never opens an account whose
// wallet holds money: for that, a recovery code or a verified email is needed.
func (a *App) donorRecoverPaymentBegin(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		PaymentRef string  `json:"payment_ref"`
		Amount     float64 `json:"amount"`
	}
	if !lib.ReadJSON(w, r, &in) {
		return nil
	}
	refused := fail(http.StatusUnauthorized, "those details do not match a gift made from an account, or the account's wallet holds money and needs its recovery code or email instead")
	ref := normalisePaymentRef(in.PaymentRef)
	if ref == "" || !(in.Amount > 0) {
		return refused
	}
	var donorID string
	err := a.tx(r.Context(), func(tx pgx.Tx) error {
		return tx.QueryRow(r.Context(), `SELECT donor_id FROM donations WHERE charity_id=$1 AND payment_ref=$2 AND donor_id IS NOT NULL AND amount=$3::numeric`,
			a.charityID, ref, fmt.Sprintf("%.2f", in.Amount)).Scan(&donorID)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return refused
	}
	if err != nil {
		return err
	}
	bal, err := a.donorBalance(r.Context(), donorID)
	if err != nil {
		return fail(http.StatusBadGateway, "the chain did not answer; try again in a moment")
	}
	if bal.Sign() > 0 {
		return refused
	}
	return a.beginRecovery(w, r, donorID, "payment", "")
}

// normalisePaymentRef accepts a provider's reference as given, or a chain transaction hash with or without the "me:" the API stores.
func normalisePaymentRef(s string) string {
	s = strings.TrimSpace(s)
	if len(s) < 6 || len(s) > 120 || strings.ContainsAny(s, "\r\n") {
		return ""
	}
	if hash := strings.TrimPrefix(strings.TrimPrefix(s, "me:"), "ME:"); txHashRe.MatchString(hash) {
		return "me:" + strings.ToUpper(hash)
	}
	return s
}

func (a *App) beginRecovery(w http.ResponseWriter, r *http.Request, donorID, via, codeHash string) error {
	var u wUser
	if err := a.tx(r.Context(), func(tx pgx.Tx) error {
		var err error
		u, err = a.loadDonorUser(r.Context(), tx, donorID)
		return err
	}); err != nil {
		return err
	}
	// A device that already holds one of this account's passkeys need not make another.
	creation, sd, err := a.pk.wa.BeginRegistration(u, a.registrationOptions(u)...)
	if err != nil {
		return err
	}
	cid, err := a.donorChallenge(r.Context(), "recover", sd, donorID, map[string]string{"via": via, "code_hash": codeHash})
	if err != nil {
		return err
	}
	lib.WriteJSON(w, http.StatusOK, map[string]any{"challenge_id": cid, "options": creation})
	return nil
}

// donorRecoverFinish adds the new passkey, signs the donor in, ends every other session, and gives a fresh recovery code (the one used, if it
// was a code, is spent).
func (a *App) donorRecoverFinish(w http.ResponseWriter, r *http.Request) error {
	var in finishReq
	if !lib.ReadJSON(w, r, &in) {
		return nil
	}
	ctx := r.Context()
	name, err := credentialName(in.Name)
	if err != nil {
		return err
	}
	ch, err := a.takeDonorChallenge(ctx, "recover", in.ChallengeID)
	if err != nil {
		return err
	}
	var pl struct {
		Via      string `json:"via"`
		CodeHash string `json:"code_hash"`
	}
	_ = json.Unmarshal(ch.payload, &pl)
	parsed, err := protocol.ParseCredentialCreationResponseBytes(in.Credential)
	if err != nil {
		return fail(http.StatusBadRequest, "the browser's answer was not understood")
	}
	var u wUser
	if err := a.tx(ctx, func(tx pgx.Tx) error {
		var err error
		u, err = a.loadDonorUser(ctx, tx, ch.donorID)
		return err
	}); err != nil {
		return err
	}
	cred, err := a.pk.wa.CreateCredential(u, ch.sd, parsed)
	if err != nil {
		log.Printf("donor recovery registration refused: %s", whyRefused(err))
		return fail(http.StatusBadRequest, "that passkey could not be verified (wrong site, or the device did not confirm it was you)")
	}
	fresh, freshHash := a.newRecoveryCode()
	var token string
	var exp time.Time
	err = a.tx(ctx, func(tx pgx.Tx) error {
		// The code is spent here, in the same transaction that stores the passkey, so two finishes cannot both succeed.
		if pl.Via == "code" {
			tag, err := tx.Exec(ctx, `UPDATE donors SET recovery_hash=$2, recovery_set_at=now() WHERE id=$1 AND recovery_hash=$3`, ch.donorID, freshHash, pl.CodeHash)
			if err != nil {
				return err
			}
			if tag.RowsAffected() != 1 {
				return errDonorChallenge
			}
		} else if _, err := tx.Exec(ctx, `UPDATE donors SET recovery_hash=$2, recovery_set_at=now() WHERE id=$1`, ch.donorID, freshHash); err != nil {
			return err
		}
		if err := a.addDonorCredential(ctx, tx, ch.donorID, name, cred); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE donor_sessions SET revoked_at=now(), revoked_reason='recovered' WHERE donor_id=$1 AND revoked_at IS NULL`, ch.donorID); err != nil {
			return err
		}
		var err error
		if token, exp, err = a.newDonorSession(ctx, tx, ch.donorID, "recovery"); err != nil {
			return err
		}
		return a.donorEvent(ctx, tx, ch.donorID, "recovered", pl.Via)
	})
	if err != nil {
		if strings.Contains(err.Error(), "donor_credentials_credential_id_key") {
			return fail(http.StatusConflict, "that authenticator already has a passkey registered here: sign in with it")
		}
		return err
	}
	lib.WriteJSON(w, http.StatusCreated, sessionJSON(token, exp, map[string]any{"donor_id": ch.donorID, "recovery_code": fresh}))
	return nil
}

// donorNewRecoveryCode is POST /v1/donor/recovery-code: a signed-in donor replaces their recovery code (the old one stops working).
func (a *App) donorNewRecoveryCode(w http.ResponseWriter, r *http.Request, d donorSess) error {
	code, hash := a.newRecoveryCode()
	err := a.tx(r.Context(), func(tx pgx.Tx) error {
		if _, err := tx.Exec(r.Context(), `UPDATE donors SET recovery_hash=$2, recovery_set_at=now() WHERE id=$1`, d.id, hash); err != nil {
			return err
		}
		return a.donorEvent(r.Context(), tx, d.id, "recovery_code_replaced", "")
	})
	if err != nil {
		return err
	}
	lib.WriteJSON(w, http.StatusOK, map[string]any{"recovery_code": code})
	return nil
}

// whyRefused is what the WebAuthn library found wrong, including the detail it keeps out of its message (which flag was missing, what
// origin or relying party was expected). It goes to the log, never to the donor.
func whyRefused(err error) string {
	var pe *protocol.Error
	if errors.As(err, &pe) && pe.DevInfo != "" {
		return fmt.Sprintf("%v (%s)", err, strings.TrimSpace(pe.DevInfo))
	}
	return err.Error()
}
