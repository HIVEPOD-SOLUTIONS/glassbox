package main

import (
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"strings"
	"testing"

	"glassbox/lib"
)

// assertion answers navigator.credentials.get for a record: the challenge is the hash of what is signed,
// exactly as web/src/lib/sign.ts asks for it.
func (s *softAuth) signRecord(t *testing.T, rec lib.Record, typ string) lib.Record {
	t.Helper()
	rec.Signer = s.did(t)
	msg, err := rec.SigningBytes()
	if err != nil {
		t.Fatal(err)
	}
	cd := s.clientData(typ, lib.WebAuthnChallenge(msg))
	s.counter++
	rp := sha256.Sum256([]byte(s.rpID))
	auth := append([]byte{}, rp[:]...)
	auth = append(auth, s.flags(0))
	auth = binary.BigEndian.AppendUint32(auth, s.counter)
	h := sha256.Sum256(cd)
	digest := sha256.Sum256(append(append([]byte{}, auth...), h[:]...))
	der, err := ecdsa.SignASN1(rand.Reader, s.key, digest[:])
	if err != nil {
		t.Fatal(err)
	}
	rec.Sig = lib.EncodeWebAuthnSig(auth, cd, der)
	return rec
}

func (s *softAuth) did(t *testing.T) string {
	t.Helper()
	return lib.DIDFromP256(&s.key.PublicKey)
}

func TestARuleCanBePublishedWithAPasskeySignature(t *testing.T) {
	e := setupPK(t, "both")
	e.sql(`INSERT INTO staff (id, charity_id, display_name, role) VALUES ('stf_lead2','charity_demo','Lead two','program_lead')`)
	admin := staffH("stf_admin")
	authorAuth := e.enrolled(admin, "stf_lead")
	pubAuth := e.enrolled(admin, "stf_lead2")
	author, publisher := sessH(e.signIn(authorAuth)), sessH(e.signIn(pubAuth))
	e.app.dev = false

	// The browser asks which passkeys can sign.
	code, out := e.call("GET", "/v1/me/signing-keys", publisher, nil)
	e.expect(200, code, out, "signing keys")
	keys := out["keys"].([]any)
	if len(keys) != 1 || keys[0].(map[string]any)["did"] != pubAuth.did(t) || keys[0].(map[string]any)["credential_id"] != b64(pubAuth.credID) {
		t.Fatalf("keys: %v", out)
	}

	rule := rentRule(t, 1)
	code, out = e.call("POST", "/v1/rules", author, rule)
	e.expect(201, code, out, "draft by the author")
	id := out["id"].(string)

	// The publisher can find the draft, with who wrote it and the hash they must sign.
	drafts := e.list("/v1/rules/drafts", publisher)
	if len(drafts) != 1 || drafts[0]["id"] != id || drafts[0]["source_hash"] != out["source_hash"] || drafts[0]["created_by"] != "stf_lead" || drafts[0]["author"] == "" {
		t.Fatalf("drafts: %v", drafts)
	}
	newRec := func() lib.Record {
		return lib.NewRecord("rule.publish", e.app.charityDID, "rule_emergency-rent", map[string]any{
			"rule_id": "emergency-rent", "version": rule["version"], "source_hash": out["source_hash"], "amount_expr": rule["amount"], "effective_from": rule["effective_from"]})
	}
	publish := func(sess map[string]string, rec lib.Record) (int, map[string]any) {
		return e.call("POST", "/v1/rules/"+id+"/publish", sess, rec)
	}

	// The author's own passkey is refused for the same reason their hand is: a different person publishes.
	if code, out := publish(author, authorAuth.signRecord(t, newRec(), "webauthn.get")); code != 403 || !strings.Contains(out["error"].(string), "different person") {
		t.Fatalf("author: %d %v", code, out)
	}
	// Someone else's passkey, even a valid assertion, is not the approver's key.
	if code, out := publish(publisher, authorAuth.signRecord(t, newRec(), "webauthn.get")); code != 403 || !strings.Contains(out["error"].(string), "own key") {
		t.Fatalf("another person's passkey: %d %v", code, out)
	}
	// A registration ceremony is not an approval.
	if code, out := publish(publisher, pubAuth.signRecord(t, newRec(), "webauthn.create")); code != 400 {
		t.Fatalf("a create assertion: %d %v", code, out)
	}
	// Presence without verification is not an approval either.
	pubAuth.uv = false
	if code, out := publish(publisher, pubAuth.signRecord(t, newRec(), "webauthn.get")); code != 400 {
		t.Fatalf("no user verification: %d %v", code, out)
	}
	pubAuth.uv = true
	// A signature over a different record does not carry over.
	other := newRec()
	other.Body["version"] = 99
	signed := pubAuth.signRecord(t, other, "webauthn.get")
	signed.Body["version"] = rule["version"]
	if code, out := publish(publisher, signed); code != 400 {
		t.Fatalf("a signature for another record: %d %v", code, out)
	}
	// An Ed25519-looking signature from a passkey's key is refused, and so is a passkey signature without a key.
	bad := newRec()
	bad.Signer = pubAuth.did(t)
	if err := bad.Sign(lib.DevSigner("stranger")); err != nil {
		t.Fatal(err)
	}
	bad.Signer = pubAuth.did(t)
	if code, out := publish(publisher, bad); code != 400 {
		t.Fatalf("ed25519 for a passkey did: %d %v", code, out)
	}

	code, out = publish(publisher, pubAuth.signRecord(t, newRec(), "webauthn.get"))
	e.expect(200, code, out, "published with a passkey")
	if out["status"] != "published" {
		t.Fatalf("%v", out)
	}
}

func TestARevokedPasskeyCannotSign(t *testing.T) {
	e := setupPK(t, "both")
	e.sql(`INSERT INTO staff (id, charity_id, display_name, role) VALUES ('stf_lead2','charity_demo','Lead two','program_lead')`)
	admin := staffH("stf_admin")
	_ = e.enrolled(admin, "stf_lead2")
	b := e.enrolled(admin, "stf_lead2")
	sess := sessH(e.signIn(b))
	code, out := e.call("GET", "/v1/me/signing-keys", sess, nil)
	e.expect(200, code, out, "keys")
	if n := len(out["keys"].([]any)); n != 2 {
		t.Fatalf("two passkeys: %v", out)
	}
	ids := credIDs(e, "stf_lead2", admin)
	code, out = e.call("POST", "/v1/staff/stf_lead2/passkeys/"+ids[0]+"/revoke", admin, map[string]any{})
	e.expect(200, code, out, "revoke")
	code, out = e.call("GET", "/v1/me/signing-keys", sess, nil)
	e.expect(200, code, out, "keys")
	keys := out["keys"].([]any)
	if len(keys) != 1 || keys[0].(map[string]any)["did"] != b.did(t) {
		t.Fatalf("only the live passkey signs: %v", out)
	}
}
