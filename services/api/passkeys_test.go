package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/fxamacker/cbor/v2"
	"github.com/jackc/pgx/v5"

	"glassbox/services/api/internal/enrollment"
)

const (
	testRPID   = "localhost"
	testOrigin = "http://localhost:3100"
)

// softAuth is a software authenticator: an ES256 credential, attestation "none", user
// verification on, and a signature counter that goes up by one per assertion. The fields can be
// changed between calls to model a wrong origin, a wrong relying party, or a cloned key.
type softAuth struct {
	key     *ecdsa.PrivateKey
	credID  []byte
	handle  []byte
	rpID    string
	origin  string
	counter uint32
	uv      bool
}

func newSoftAuth() *softAuth {
	k, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	id := make([]byte, 32)
	_, _ = rand.Read(id)
	return &softAuth{key: k, credID: id, rpID: testRPID, origin: testOrigin, uv: true}
}

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }
func unb64(t *testing.T, s string) []byte {
	t.Helper()
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func (s *softAuth) flags(extra byte) byte {
	f := byte(0x01) | extra // user present
	if s.uv {
		f |= 0x04
	}
	return f
}

func (s *softAuth) clientData(typ, challenge string) []byte {
	b, _ := json.Marshal(map[string]any{"type": typ, "challenge": challenge, "origin": s.origin, "crossOrigin": false})
	return b
}

// create answers a registration challenge.
func (s *softAuth) create(t *testing.T, options map[string]any) map[string]any {
	t.Helper()
	pk := options["publicKey"].(map[string]any)
	s.handle = unb64(t, pk["user"].(map[string]any)["id"].(string))
	cd := s.clientData("webauthn.create", pk["challenge"].(string))
	x, y := make([]byte, 32), make([]byte, 32)
	s.key.PublicKey.X.FillBytes(x)
	s.key.PublicKey.Y.FillBytes(y)
	cose, err := cbor.Marshal(map[int]any{1: 2, 3: -7, -1: 1, -2: x, -3: y})
	if err != nil {
		t.Fatal(err)
	}
	rp := sha256.Sum256([]byte(s.rpID))
	auth := append([]byte{}, rp[:]...)
	auth = append(auth, s.flags(0x40)) // attested credential data present
	auth = binary.BigEndian.AppendUint32(auth, s.counter)
	auth = append(auth, make([]byte, 16)...) // AAGUID
	auth = binary.BigEndian.AppendUint16(auth, uint16(len(s.credID)))
	auth = append(auth, s.credID...)
	auth = append(auth, cose...)
	att, _ := cbor.Marshal(map[string]any{"fmt": "none", "attStmt": map[string]any{}, "authData": auth})
	return map[string]any{"id": b64(s.credID), "rawId": b64(s.credID), "type": "public-key",
		"response": map[string]any{"clientDataJSON": b64(cd), "attestationObject": b64(att)}}
}

// get answers a sign-in challenge.
func (s *softAuth) get(t *testing.T, options map[string]any) map[string]any {
	t.Helper()
	pk := options["publicKey"].(map[string]any)
	cd := s.clientData("webauthn.get", pk["challenge"].(string))
	s.counter++
	rp := sha256.Sum256([]byte(s.rpID))
	auth := append([]byte{}, rp[:]...)
	auth = append(auth, s.flags(0))
	auth = binary.BigEndian.AppendUint32(auth, s.counter)
	h := sha256.Sum256(cd)
	digest := sha256.Sum256(append(append([]byte{}, auth...), h[:]...))
	sig, err := ecdsa.SignASN1(rand.Reader, s.key, digest[:])
	if err != nil {
		t.Fatal(err)
	}
	return map[string]any{"id": b64(s.credID), "rawId": b64(s.credID), "type": "public-key",
		"response": map[string]any{"clientDataJSON": b64(cd), "authenticatorData": b64(auth), "signature": b64(sig), "userHandle": b64(s.handle)}}
}

// setupPK is setup with passkeys on in the given mode.
func setupPK(t *testing.T, mode string) *env {
	t.Helper()
	t.Setenv("STAFF_AUTH", mode)
	t.Setenv("WEBAUTHN_RP_ID", testRPID)
	t.Setenv("WEBAUTHN_ORIGINS", testOrigin)
	t.Setenv("WEBAUTHN_RP_NAME", "Glassbox test")
	return setup(t)
}

func sessH(tok string) map[string]string { return map[string]string{"X-Staff-Session": tok} }

// enrollTok has admin make an enrollment for a person and returns the token.
func (e *env) enrollTok(admin map[string]string, staffID string) string {
	e.t.Helper()
	code, out := e.call("POST", "/v1/staff/"+staffID+"/passkey-enrollments", admin, nil)
	e.expect(201, code, out, "create enrollment")
	return out["token"].(string)
}

// register runs both halves of the registration ceremony.
func (e *env) register(token string, a *softAuth) (int, map[string]any) {
	e.t.Helper()
	code, out := e.call("POST", "/v1/passkeys/register/begin", nil, map[string]any{"token": token})
	if code != 200 {
		return code, out
	}
	cred := a.create(e.t, out["options"].(map[string]any))
	return e.call("POST", "/v1/passkeys/register/finish", nil, map[string]any{"challenge_id": out["challenge_id"], "credential": cred, "name": "Test key"})
}

func (e *env) loginBegin() (string, map[string]any) {
	e.t.Helper()
	code, out := e.call("POST", "/v1/passkeys/login/begin", nil, nil)
	e.expect(200, code, out, "login begin")
	return out["challenge_id"].(string), out["options"].(map[string]any)
}

func (e *env) loginWith(a *softAuth, hdr map[string]string) (int, map[string]any) {
	e.t.Helper()
	id, opts := e.loginBegin()
	return e.call("POST", "/v1/passkeys/login/finish", hdr, map[string]any{"challenge_id": id, "credential": a.get(e.t, opts)})
}

// enrolled registers a fresh authenticator for a person and returns it.
func (e *env) enrolled(admin map[string]string, staffID string) *softAuth {
	e.t.Helper()
	a := newSoftAuth()
	code, out := e.register(e.enrollTok(admin, staffID), a)
	e.expect(201, code, out, "register")
	return a
}

func (e *env) signIn(a *softAuth) string {
	e.t.Helper()
	code, out := e.loginWith(a, nil)
	e.expect(200, code, out, "passkey login")
	return out["session"].(string)
}

func (e *env) sql(q string, args ...any) {
	e.t.Helper()
	if _, err := e.app.db.Exec(context.Background(), q, args...); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) count(q string, args ...any) int {
	e.t.Helper()
	var n int
	if err := e.app.db.QueryRow(context.Background(), q, args...).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

func TestPasskeyCeremonies(t *testing.T) {
	e := setupPK(t, "both")
	admin := staffH("stf_admin")

	a := e.enrolled(admin, "stf_rev")
	code, out := e.loginWith(a, nil)
	e.expect(200, code, out, "login")
	sess := out["session"].(string)
	if staff := out["staff"].(map[string]any); staff["id"] != "stf_rev" || staff["display_name"] != "Reviewer" || staff["role"] != "reviewer" {
		t.Fatalf("session resolved to %v", staff)
	}
	// The session resolves to the same Staff struct the token path gives, so attribution is unchanged.
	code, me := e.call("GET", "/v1/me", sessH(sess), nil)
	e.expect(200, code, me, "me by session")
	code, viaToken := e.call("GET", "/v1/me", staffH("stf_rev"), nil)
	e.expect(200, code, viaToken, "me by token")
	if me["id"] != viaToken["id"] || me["display_name"] != viaToken["display_name"] || me["role"] != viaToken["role"] || me["signing_did"] != viaToken["signing_did"] {
		t.Fatalf("session and token resolve differently: %v vs %v", me, viaToken)
	}
	// Roles still apply to a session: a reviewer cannot create delegations.
	code, out = e.call("POST", "/v1/delegations", sessH(sess), map[string]any{})
	e.expect(403, code, out, "reviewer by session cannot do admin things")

	for _, kind := range []string{"enrollment_created", "enrollment_redeemed", "login"} {
		if e.count(`SELECT count(*) FROM staff_auth_events WHERE kind=$1 AND staff_id='stf_rev'`, kind) != 1 {
			t.Errorf("audit event %s missing", kind)
		}
	}
	if e.count(`SELECT count(*) FROM staff_enrollments WHERE staff_id='stf_rev' AND used_at IS NOT NULL AND credential_id IS NOT NULL`) != 1 {
		t.Error("enrollment not recorded as redeemed")
	}
	// Nothing sensitive lands in the credentials table beyond the public key record.
	if e.count(`SELECT count(*) FROM staff_sessions WHERE token_hash=$1`, sess) != 0 || e.count(`SELECT count(*) FROM staff_sessions WHERE token_hash=$1`, hashToken(sess)) != 1 {
		t.Error("session id must be stored hashed")
	}

	// Logout ends the session.
	code, out = e.call("POST", "/v1/session/logout", sessH(sess), nil)
	e.expect(200, code, out, "logout")
	code, out = e.call("GET", "/v1/me", sessH(sess), nil)
	e.expect(401, code, out, "session after logout")
	// And a second sign-in with the same passkey works (the counter moved forward).
	e.signIn(a)
}

func TestPasskeyLoginRotatesSession(t *testing.T) {
	e := setupPK(t, "both")
	a := e.enrolled(staffH("stf_admin"), "stf_rev")
	first := e.signIn(a)
	code, out := e.loginWith(a, sessH(first))
	e.expect(200, code, out, "second login")
	second := out["session"].(string)
	if first == second {
		t.Fatal("session id was not rotated")
	}
	code, out = e.call("GET", "/v1/me", sessH(first), nil)
	e.expect(401, code, out, "old session after a new sign-in")
	code, out = e.call("GET", "/v1/me", sessH(second), nil)
	e.expect(200, code, out, "new session")
}

func TestPasskeyChallengeSingleUseAndExpiry(t *testing.T) {
	e := setupPK(t, "both")
	a := e.enrolled(staffH("stf_admin"), "stf_rev")

	id, opts := e.loginBegin()
	body := map[string]any{"challenge_id": id, "credential": a.get(t, opts)}
	code, out := e.call("POST", "/v1/passkeys/login/finish", nil, body)
	e.expect(200, code, out, "first use")
	code, out = e.call("POST", "/v1/passkeys/login/finish", nil, body)
	e.expect(400, code, out, "replayed challenge")

	id, opts = e.loginBegin()
	e.sql(`UPDATE staff_challenges SET expires_at = now() - interval '1 second' WHERE id=$1`, id)
	code, out = e.call("POST", "/v1/passkeys/login/finish", nil, map[string]any{"challenge_id": id, "credential": a.get(t, opts)})
	e.expect(400, code, out, "expired challenge")

	// A challenge answered with a different challenge's assertion is refused, and spent.
	id1, _ := e.loginBegin()
	_, opts2 := e.loginBegin()
	code, out = e.call("POST", "/v1/passkeys/login/finish", nil, map[string]any{"challenge_id": id1, "credential": a.get(t, opts2)})
	e.expect(401, code, out, "assertion for another challenge")

	// A registration challenge cannot be used to sign in, nor the reverse.
	tok := e.enrollTok(staffH("stf_admin"), "stf_lead")
	code, reg := e.call("POST", "/v1/passkeys/register/begin", nil, map[string]any{"token": tok})
	e.expect(200, code, reg, "register begin")
	code, out = e.call("POST", "/v1/passkeys/login/finish", nil, map[string]any{"challenge_id": reg["challenge_id"], "credential": a.get(t, reg["options"].(map[string]any))})
	e.expect(400, code, out, "register challenge used for login")
	// The enrollment is still usable: a rejected ceremony does not burn the link.
	b := newSoftAuth()
	code, out = e.register(tok, b)
	e.expect(201, code, out, "enrollment survives a bad attempt")
}

func TestPasskeyWrongOriginAndRelyingParty(t *testing.T) {
	e := setupPK(t, "both")
	admin := staffH("stf_admin")

	evil := newSoftAuth()
	evil.origin = "https://evil.example"
	code, out := e.register(e.enrollTok(admin, "stf_rev"), evil)
	e.expect(400, code, out, "registration from another origin")
	wrongRP := newSoftAuth()
	wrongRP.rpID = "example.org"
	code, out = e.register(e.enrollTok(admin, "stf_rev"), wrongRP)
	e.expect(400, code, out, "registration for another relying party")
	if e.count(`SELECT count(*) FROM staff_credentials`) != 0 {
		t.Fatal("a rejected registration stored a credential")
	}

	a := e.enrolled(admin, "stf_rev")
	a.origin = "http://localhost:3999" // same host, unlisted port
	code, out = e.loginWith(a, nil)
	e.expect(401, code, out, "sign-in from an unlisted origin")
	a.origin = testOrigin
	a.rpID = "example.org"
	code, out = e.loginWith(a, nil)
	e.expect(401, code, out, "sign-in answering for another relying party")
	a.rpID = testRPID
	e.signIn(a) // and the real thing still works
}

func TestPasskeyRequiresUserVerification(t *testing.T) {
	e := setupPK(t, "both")
	a := newSoftAuth()
	a.uv = false
	code, out := e.register(e.enrollTok(staffH("stf_admin"), "stf_rev"), a)
	e.expect(400, code, out, "registration without user verification")
	a.uv = true
	b := e.enrolled(staffH("stf_admin"), "stf_rev")
	b.uv = false
	code, out = e.loginWith(b, nil)
	e.expect(401, code, out, "sign-in without user verification")
}

func TestPasskeyCounterRegressionFlagsClone(t *testing.T) {
	e := setupPK(t, "both")
	a := e.enrolled(staffH("stf_admin"), "stf_rev")
	sess := e.signIn(a) // counter 1
	e.signIn(a)         // counter 2 (and rotates nothing: no header sent, so sess lives)
	code, out := e.call("GET", "/v1/me", sessH(sess), nil)
	e.expect(200, code, out, "session before the clone shows up")

	a.counter = 0 // a copy of the key that was cloned earlier, now at an old counter
	code, out = e.loginWith(a, nil)
	e.expect(401, code, out, "counter regression")
	if e.count(`SELECT count(*) FROM staff_credentials WHERE clone_flagged`) != 1 {
		t.Fatal("credential not flagged")
	}
	if e.count(`SELECT count(*) FROM staff_auth_events WHERE kind='clone_suspected'`) != 1 {
		t.Fatal("no audit event for the clone")
	}
	code, out = e.call("GET", "/v1/me", sessH(sess), nil)
	e.expect(401, code, out, "sessions of a flagged credential end")
	a.counter = 50 // even a plausible counter does not bring a flagged credential back
	code, out = e.loginWith(a, nil)
	e.expect(401, code, out, "flagged credential stays refused")
	// An admin sees it flagged and can revoke it.
	list := e.list("/v1/staff/stf_rev/passkeys", staffH("stf_admin"))
	if len(list) != 1 || list[0]["clone_flagged"] != true {
		t.Fatalf("passkey list: %v", list)
	}
	code, out = e.call("POST", "/v1/staff/stf_rev/passkeys/"+list[0]["id"].(string)+"/revoke", staffH("stf_admin"), nil)
	e.expect(200, code, out, "revoke flagged")
}

func TestPasskeyEnrollmentRules(t *testing.T) {
	e := setupPK(t, "both")
	admin := staffH("stf_admin")

	// Only admins create enrollments, whichever way they signed in.
	for _, who := range []string{"stf_rev", "stf_lead"} {
		code, out := e.call("POST", "/v1/staff/stf_rev/passkey-enrollments", staffH(who), nil)
		e.expect(403, code, out, who+" creating an enrollment")
	}
	rev := e.enrolled(admin, "stf_rev")
	revSess := e.signIn(rev)
	code, out := e.call("POST", "/v1/staff/stf_rev/passkey-enrollments", sessH(revSess), nil)
	e.expect(403, code, out, "reviewer creating one for themself by session")
	code, out = e.call("POST", "/v1/staff/stf_rev/passkey-enrollments", nil, nil)
	e.expect(401, code, out, "unauthenticated")
	code, out = e.call("POST", "/v1/staff/nobody/passkey-enrollments", admin, nil)
	e.expect(404, code, out, "unknown person")

	// An admin with a passkey session can create one too.
	adm := e.enrolled(admin, "stf_admin")
	admSess := e.signIn(adm)
	code, out = e.call("POST", "/v1/staff/stf_lead/passkey-enrollments", sessH(admSess), nil)
	e.expect(201, code, out, "admin by session")
	if _, ok := out["token"].(string); !ok || out["expires_at"] == nil {
		t.Fatalf("response: %v", out)
	}

	// Stored hashed, expiring (default 24h).
	tok := e.enrollTok(admin, "stf_lead")
	if e.count(`SELECT count(*) FROM staff_enrollments WHERE token_hash=$1`, tok) != 0 || e.count(`SELECT count(*) FROM staff_enrollments WHERE token_hash=$1`, hashToken(tok)) != 1 {
		t.Fatal("enrollment token must be stored hashed")
	}
	if hashToken("x") != enrollment.Hash("x") {
		t.Fatal("enrollment hash differs from the API's token hash")
	}
	if e.count(`SELECT count(*) FROM staff_enrollments WHERE token_hash=$1 AND expires_at BETWEEN now() + interval '23 hours' AND now() + interval '25 hours'`, hashToken(tok)) != 1 {
		t.Fatal("default expiry is not 24 hours")
	}

	// The credential belongs to the person the enrollment names, nobody else.
	lead := newSoftAuth()
	code, out = e.register(tok, lead)
	e.expect(201, code, out, "redeem")
	var owner string
	_ = e.app.db.QueryRow(context.Background(), `SELECT staff_id FROM staff_credentials WHERE credential_id=$1`, lead.credID).Scan(&owner)
	if owner != "stf_lead" {
		t.Fatalf("credential belongs to %q", owner)
	}
	code, out = e.loginWith(lead, nil)
	e.expect(200, code, out, "login")
	if out["staff"].(map[string]any)["id"] != "stf_lead" {
		t.Fatal("signed in as the wrong person")
	}

	// Single use.
	code, out = e.register(tok, newSoftAuth())
	e.expect(400, code, out, "reused link")
	// Unknown and malformed tokens look the same.
	code, out2 := e.call("POST", "/v1/passkeys/register/begin", nil, map[string]any{"token": "pke_nope"})
	e.expect(400, code, out2, "unknown token")
	if out["error"] != out2["error"] {
		t.Errorf("used and unknown links answer differently: %v vs %v", out["error"], out2["error"])
	}

	// Expiry.
	tok = e.enrollTok(admin, "stf_lead")
	e.sql(`UPDATE staff_enrollments SET expires_at = now() - interval '1 second' WHERE token_hash=$1`, hashToken(tok))
	code, out = e.register(tok, newSoftAuth())
	e.expect(400, code, out, "expired link")

	// Expired between begin and finish.
	tok = e.enrollTok(admin, "stf_lead")
	a := newSoftAuth()
	code, begin := e.call("POST", "/v1/passkeys/register/begin", nil, map[string]any{"token": tok})
	e.expect(200, code, begin, "begin")
	e.sql(`UPDATE staff_enrollments SET expires_at = now() - interval '1 second' WHERE token_hash=$1`, hashToken(tok))
	code, out = e.call("POST", "/v1/passkeys/register/finish", nil, map[string]any{"challenge_id": begin["challenge_id"], "credential": a.create(t, begin["options"].(map[string]any))})
	e.expect(400, code, out, "link expired mid-ceremony")

	// The same authenticator cannot be registered twice.
	code, out = e.register(e.enrollTok(admin, "stf_lead"), lead)
	if code == 201 {
		t.Fatal("registered the same authenticator twice")
	}
}

func TestPasskeyEnrollmentConcurrentRedeem(t *testing.T) {
	e := setupPK(t, "both")
	tok := e.enrollTok(staffH("stf_admin"), "stf_rev")
	var wg sync.WaitGroup
	codes := make([]int, 6)
	for i := range codes {
		wg.Add(1)
		go func() {
			defer wg.Done()
			code, _ := e.register(tok, newSoftAuth())
			codes[i] = code
		}()
	}
	wg.Wait()
	won := 0
	for _, c := range codes {
		if c == 201 {
			won++
		}
	}
	if won != 1 || e.count(`SELECT count(*) FROM staff_credentials`) != 1 {
		t.Fatalf("one link made %d credentials (codes %v)", e.count(`SELECT count(*) FROM staff_credentials`), codes)
	}
}

func credIDs(e *env, staffID string, admin map[string]string) []string {
	var ids []string
	for _, p := range e.list("/v1/staff/"+staffID+"/passkeys", admin) {
		ids = append(ids, p["id"].(string))
	}
	return ids
}

func TestPasskeyListAndRevoke(t *testing.T) {
	e := setupPK(t, "both")
	admin := staffH("stf_admin")
	rev1 := e.enrolled(admin, "stf_rev")
	rev2 := e.enrolled(admin, "stf_rev") // several passkeys per person
	lead := e.enrolled(admin, "stf_lead")
	s1, s2, sLead := e.signIn(rev1), e.signIn(rev2), e.signIn(lead)

	ids := credIDs(e, "stf_rev", sessH(s1))
	if len(ids) != 2 {
		t.Fatalf("want two passkeys, got %v", ids)
	}
	// Not someone else's.
	code, out := e.call("GET", "/v1/staff/stf_rev/passkeys", sessH(sLead), nil)
	e.expect(403, code, out, "list another person's passkeys")
	code, out = e.call("POST", "/v1/staff/stf_rev/passkeys/"+ids[0]+"/revoke", sessH(sLead), nil)
	e.expect(403, code, out, "revoke another person's passkey")
	// An id from another person's list does not work under your own.
	leadIDs := credIDs(e, "stf_lead", sessH(sLead))
	code, out = e.call("POST", "/v1/staff/stf_rev/passkeys/"+leadIDs[0]+"/revoke", sessH(s1), nil)
	e.expect(404, code, out, "credential of another person under my id")
	// Listing is only for staff; the enrollments' staff list is admin only.
	code, out = e.call("GET", "/v1/staff", sessH(s1), nil)
	e.expect(403, code, out, "staff list for a reviewer")
	if got := e.list("/v1/staff", admin); len(got) != 3 {
		t.Fatalf("staff list: %v", got)
	}

	// Self revoke: the passkey stops working and its sessions end; the other one is unaffected.
	which := func(a *softAuth) string {
		var id string
		_ = e.app.db.QueryRow(context.Background(), `SELECT id FROM staff_credentials WHERE credential_id=$1`, a.credID).Scan(&id)
		return id
	}
	code, out = e.call("POST", "/v1/staff/stf_rev/passkeys/"+which(rev1)+"/revoke", sessH(s1), nil)
	e.expect(200, code, out, "self revoke")
	code, out = e.call("GET", "/v1/me", sessH(s1), nil)
	e.expect(401, code, out, "session of a revoked passkey")
	code, out = e.loginWith(rev1, nil)
	e.expect(401, code, out, "revoked passkey signs in")
	code, out = e.call("GET", "/v1/me", sessH(s2), nil)
	e.expect(200, code, out, "other passkey's session")
	code, out = e.call("POST", "/v1/staff/stf_rev/passkeys/"+which(rev1)+"/revoke", sessH(s2), nil)
	e.expect(404, code, out, "revoking twice")
	if e.count(`SELECT count(*) FROM staff_auth_events WHERE kind='credential_revoked' AND staff_id='stf_rev'`) != 1 {
		t.Fatal("revocation not audited")
	}

	// Admin revokes someone else's; the event names the actor.
	code, out = e.call("POST", "/v1/staff/stf_lead/passkeys/"+which(lead)+"/revoke", admin, nil)
	e.expect(200, code, out, "admin revoke")
	code, out = e.call("GET", "/v1/me", sessH(sLead), nil)
	e.expect(401, code, out, "session of an admin-revoked passkey")
	if e.count(`SELECT count(*) FROM staff_auth_events WHERE kind='credential_revoked' AND staff_id='stf_lead' AND actor_id='stf_admin'`) != 1 {
		t.Fatal("admin revocation not attributed")
	}
	// A revoked authenticator can be enrolled again (a new credential row, same device is fine).
	again := e.enrolled(admin, "stf_lead")
	e.signIn(again)
}

func TestPasskeyLastAdminProtection(t *testing.T) {
	e := setupPK(t, "passkey")
	ctx := context.Background()
	// With passkeys only, nobody can mint the first enrollment through the API; the operator does.
	op := func(staffID string) string {
		var tok string
		if err := e.app.tx(ctx, func(tx pgx.Tx) error {
			var err error
			tok, _, _, err = enrollment.Create(ctx, tx, "charity_demo", staffID, "", time.Hour)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return tok
	}
	reg := func(tok string) *softAuth {
		a := newSoftAuth()
		code, out := e.register(tok, a)
		e.expect(201, code, out, "register")
		return a
	}
	adm1 := reg(op("stf_admin"))
	s1 := e.signIn(adm1)
	rev := reg(op("stf_rev"))
	e.sql(`INSERT INTO staff (id, charity_id, display_name, role) VALUES ('stf_admin2','charity_demo','Second Admin','admin')`)

	ids := credIDs(e, "stf_admin", sessH(s1))
	code, out := e.call("POST", "/v1/staff/stf_admin/passkeys/"+ids[0]+"/revoke", sessH(s1), nil)
	e.expect(409, code, out, "removing the only admin passkey")
	if code, _ := e.call("GET", "/v1/me", sessH(s1), nil); code != 200 {
		t.Fatal("refused revocation still ended the session")
	}
	// A non-admin can still remove their own last passkey.
	sRev := e.signIn(rev)
	rids := credIDs(e, "stf_rev", sessH(sRev))
	code, out = e.call("POST", "/v1/staff/stf_rev/passkeys/"+rids[0]+"/revoke", sessH(sRev), nil)
	e.expect(200, code, out, "reviewer removes own last passkey")

	// With a second admin holding a passkey, the first may be removed; then the second is the last.
	adm2 := reg(op("stf_admin2"))
	s2 := e.signIn(adm2)
	code, out = e.call("POST", "/v1/staff/stf_admin/passkeys/"+ids[0]+"/revoke", sessH(s1), nil)
	e.expect(200, code, out, "removing one of two admins' passkeys")
	ids2 := credIDs(e, "stf_admin2", sessH(s2))
	code, out = e.call("POST", "/v1/staff/stf_admin2/passkeys/"+ids2[0]+"/revoke", sessH(s2), nil)
	e.expect(409, code, out, "removing the last admin passkey")

	// In both mode the shared token is still a way in, so the same revocation is allowed.
	e.app.authCfg.mode = authBoth
	code, out = e.call("POST", "/v1/staff/stf_admin2/passkeys/"+ids2[0]+"/revoke", sessH(s2), nil)
	e.expect(200, code, out, "last admin passkey while the token still works")
}

func TestPasskeySessionExpiry(t *testing.T) {
	e := setupPK(t, "both")
	a := e.enrolled(staffH("stf_admin"), "stf_rev")

	s := e.signIn(a)
	code, out := e.call("GET", "/v1/me", sessH(s), nil)
	e.expect(200, code, out, "fresh")
	e.sql(`UPDATE staff_sessions SET last_seen_at = now() - interval '31 minutes' WHERE token_hash=$1`, hashToken(s))
	code, out = e.call("GET", "/v1/me", sessH(s), nil)
	e.expect(401, code, out, "idle past 30 minutes")

	s = e.signIn(a)
	e.sql(`UPDATE staff_sessions SET last_seen_at = now() - interval '29 minutes' WHERE token_hash=$1`, hashToken(s))
	code, out = e.call("GET", "/v1/me", sessH(s), nil)
	e.expect(200, code, out, "idle just inside the limit")
	if e.count(`SELECT count(*) FROM staff_sessions WHERE token_hash=$1 AND last_seen_at > now() - interval '1 minute'`, hashToken(s)) != 1 {
		t.Fatal("use did not refresh the idle timer")
	}

	s = e.signIn(a)
	e.sql(`UPDATE staff_sessions SET expires_at = now() - interval '1 second' WHERE token_hash=$1`, hashToken(s))
	code, out = e.call("GET", "/v1/me", sessH(s), nil)
	e.expect(401, code, out, "absolute expiry, however active")
	if e.count(`SELECT count(*) FROM staff_sessions WHERE token_hash=$1 AND expires_at > now() + interval '11 hours'`, hashToken(e.signIn(a))) != 1 {
		t.Fatal("default absolute lifetime is not 12 hours")
	}
	code, out = e.call("GET", "/v1/me", sessH("gbs_made-up"), nil)
	e.expect(401, code, out, "unknown session id")
}

func TestStaffAuthModeMatrix(t *testing.T) {
	type want struct{ token, session, ceremony int }
	for mode, w := range map[string]want{
		"token":   {200, 401, 404},
		"passkey": {401, 200, 200},
		"both":    {200, 200, 200},
	} {
		t.Run(mode, func(t *testing.T) {
			e := setupPK(t, mode)
			ctx := context.Background()
			var tok string
			if err := e.app.tx(ctx, func(tx pgx.Tx) error {
				var err error
				tok, _, _, err = enrollment.Create(ctx, tx, "charity_demo", "stf_rev", "", time.Hour)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			code, out := e.call("GET", "/v1/auth/config", nil, nil)
			e.expect(200, code, out, "config")
			if out["mode"] != mode || out["token"] != (mode != "passkey") || out["passkey"] != (mode != "token") {
				t.Fatalf("config: %v", out)
			}
			code, out = e.call("GET", "/v1/me", staffH("stf_rev"), nil)
			e.expect(w.token, code, out, "shared token")
			code, out = e.call("POST", "/v1/passkeys/login/begin", nil, nil)
			e.expect(w.ceremony, code, out, "ceremony endpoint")
			if mode == "token" {
				code, out = e.call("POST", "/v1/staff/stf_rev/passkey-enrollments", staffH("stf_admin"), nil)
				e.expect(409, code, out, "enrollment while passkeys are off")
				code, out = e.call("GET", "/v1/me", sessH("gbs_anything"), nil)
				e.expect(401, code, out, "session header in token mode")
				return
			}
			a := newSoftAuth()
			code, out = e.register(tok, a)
			e.expect(201, code, out, "register")
			sess := e.signIn(a)
			code, out = e.call("GET", "/v1/me", sessH(sess), nil)
			e.expect(w.session, code, out, "session")
			// A bad session is never rescued by a good token sent with it.
			hdr := staffH("stf_rev")
			hdr["X-Staff-Session"] = "gbs_bad"
			code, out = e.call("GET", "/v1/me", hdr, nil)
			e.expect(401, code, out, "bad session plus good token")
			if mode == "passkey" {
				for _, p := range []string{"/v1/cases", "/v1/rules/drafts", "/v1/agent-actions"} {
					code, out = e.call("GET", p, staffH("stf_admin"), nil)
					e.expect(401, code, out, "token on "+p)
				}
			}
		})
	}
}

func TestStaffAuthConfigErrors(t *testing.T) {
	e := setupPK(t, "token")
	for name, env := range map[string]map[string]string{
		"unknown mode":      {"STAFF_AUTH": "magic"},
		"no rp id":          {"STAFF_AUTH": "passkey", "WEBAUTHN_ORIGINS": testOrigin},
		"no origins":        {"STAFF_AUTH": "both", "WEBAUTHN_RP_ID": testRPID},
		"plain http origin": {"STAFF_AUTH": "both", "WEBAUTHN_RP_ID": "charity.example.org", "WEBAUTHN_ORIGINS": "http://charity.example.org"},
		"trailing slash":    {"STAFF_AUTH": "both", "WEBAUTHN_RP_ID": testRPID, "WEBAUTHN_ORIGINS": testOrigin + "/"},
	} {
		a := &App{}
		if err := a.initStaffAuth(func(k string) string { return env[k] }); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	ok := &App{}
	if err := ok.initStaffAuth(func(k string) string {
		return map[string]string{"STAFF_AUTH": "both", "WEBAUTHN_RP_ID": "charity.example.org", "WEBAUTHN_ORIGINS": "https://charity.example.org, https://staff.example.org"}[k]
	}); err != nil || !ok.passkeysOn() {
		t.Fatalf("valid config refused: %v", err)
	}
	if err := (&App{}).initStaffAuth(func(string) string { return "" }); err != nil {
		t.Fatalf("token mode needs no WebAuthn settings: %v", err)
	}
	_ = e
}

func TestPasskeyRateLimit(t *testing.T) {
	e := setupPK(t, "both")
	e.app.pk.limiter = newRateLimiter(3, time.Minute)
	for i := 0; i < 3; i++ {
		code, out := e.call("POST", "/v1/passkeys/login/begin", nil, nil)
		e.expect(200, code, out, "within the limit")
	}
	code, out := e.call("POST", "/v1/passkeys/login/begin", nil, nil)
	e.expect(429, code, out, "over the limit")
	code, out = e.call("POST", "/v1/passkeys/register/begin", nil, map[string]any{"token": "pke_guess"})
	e.expect(429, code, out, "register shares the limit")
	// Other clients are unaffected when the proxy names them.
	e.app.authCfg.clientIPHeader = "X-Glassbox-Client-Ip"
	code, out = e.call("POST", "/v1/passkeys/login/begin", map[string]string{"X-Glassbox-Client-Ip": "203.0.113.9"}, nil)
	e.expect(200, code, out, "a different client")
}

func TestRateLimiterWindow(t *testing.T) {
	now := time.Unix(1000, 0)
	l := newRateLimiter(2, time.Minute)
	l.now = func() time.Time { return now }
	if !l.allow("a") || !l.allow("a") || l.allow("a") {
		t.Fatal("limit of two not enforced")
	}
	if !l.allow("b") {
		t.Fatal("keys must be independent")
	}
	now = now.Add(61 * time.Second)
	if !l.allow("a") {
		t.Fatal("window did not slide")
	}
	if len(l.hits) > 2 {
		t.Fatal("stale keys not swept")
	}
}
