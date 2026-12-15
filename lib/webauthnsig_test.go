package lib

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"os"
	"strings"
	"testing"
)

const webauthnVectorsPath = "testdata/webauthn_vectors.json"

// assertion is what a passkey would return for challenge, with the knobs the negative tests turn.
type assertionOpts struct {
	flags     byte   // authenticatorData flags
	typ       string // clientDataJSON type
	challenge string // "" = the right one for msg
}

func makeAssertion(t *testing.T, priv *ecdsa.PrivateKey, msg []byte, o assertionOpts) string {
	t.Helper()
	if o.typ == "" {
		o.typ = "webauthn.get"
	}
	if o.challenge == "" {
		o.challenge = WebAuthnChallenge(msg)
	}
	rp := sha256.Sum256([]byte("glassbox.example.org"))
	authData := append(append([]byte{}, rp[:]...), o.flags, 0, 0, 0, 7)
	cd, _ := json.Marshal(map[string]any{"type": o.typ, "challenge": o.challenge, "origin": "https://glassbox.example.org", "crossOrigin": false})
	cdh := sha256.Sum256(cd)
	digest := sha256.Sum256(append(append([]byte{}, authData...), cdh[:]...))
	der, err := ecdsa.SignASN1(rand.Reader, priv, digest[:])
	if err != nil {
		t.Fatal(err)
	}
	return EncodeWebAuthnSig(authData, cd, der)
}

func newP256(t *testing.T) *ecdsa.PrivateKey {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func TestP256DIDRoundTrip(t *testing.T) {
	k := newP256(t)
	did := DIDFromP256(&k.PublicKey)
	if !strings.HasPrefix(did, "did:key:zDn") {
		t.Fatalf("a P-256 did:key starts did:key:zDn, got %s", did)
	}
	got, err := P256FromDID(did)
	if err != nil || got.X.Cmp(k.X) != 0 || got.Y.Cmp(k.Y) != 0 {
		t.Fatalf("round trip failed: %v", err)
	}
	if err := ValidSignerDID(did); err != nil {
		t.Fatal(err)
	}
	if err := ValidSignerDID(DevSigner(RoleAPI).DID); err != nil {
		t.Fatal(err)
	}
	if ValidSignerDID("did:key:zNotAKey") == nil || ValidSignerDID("did:web:example.org") == nil {
		t.Fatal("garbage must not be a valid signer")
	}
	xy, err := DIDFromP256XY(k.X.FillBytes(make([]byte, 32)), k.Y.FillBytes(make([]byte, 32)))
	if err != nil || xy != did {
		t.Fatalf("DIDFromP256XY differs: %v", err)
	}
	if _, err := DIDFromP256XY(make([]byte, 32), make([]byte, 32)); err == nil {
		t.Fatal("the origin is not on the curve")
	}
}

func TestWebAuthnSignatureVerdicts(t *testing.T) {
	k, other := newP256(t), newP256(t)
	did := DIDFromP256(&k.PublicKey)
	msg := []byte(`{"v":1,"type":"rule.publish"}`)
	const upuv = 0x05
	for _, c := range []struct {
		name string
		did  string
		msg  []byte
		sig  string
		ok   bool
	}{
		{"valid", did, msg, makeAssertion(t, k, msg, assertionOpts{flags: upuv}), true},
		{"valid with backup flags set", did, msg, makeAssertion(t, k, msg, assertionOpts{flags: upuv | 0x18}), true},
		{"different message", did, []byte("other"), makeAssertion(t, k, msg, assertionOpts{flags: upuv}), false},
		{"signed by another key", did, msg, makeAssertion(t, other, msg, assertionOpts{flags: upuv}), false},
		{"presence only", did, msg, makeAssertion(t, k, msg, assertionOpts{flags: 0x01}), false},
		{"verification only", did, msg, makeAssertion(t, k, msg, assertionOpts{flags: 0x04}), false},
		{"registration ceremony", did, msg, makeAssertion(t, k, msg, assertionOpts{flags: upuv, typ: "webauthn.create"}), false},
		{"someone else's challenge", did, msg, makeAssertion(t, k, msg, assertionOpts{flags: upuv, challenge: WebAuthnChallenge([]byte("x"))}), false},
		{"not base64", did, msg, WebAuthnSigPrefix + "!!!", false},
		{"not json", did, msg, WebAuthnSigPrefix + base64.StdEncoding.EncodeToString([]byte("nope")), false},
		{"ed25519 did", DevSigner(RoleAPI).DID, msg, makeAssertion(t, k, msg, assertionOpts{flags: upuv}), false},
	} {
		if err := VerifySig(c.did, c.sig, c.msg); (err == nil) != c.ok {
			t.Errorf("%s: ok=%v want %v (%v)", c.name, err == nil, c.ok, err)
		}
	}
}

// A record signed by a passkey goes through the same Validate and VerifySignature as any other.
func TestRecordSignedByPasskey(t *testing.T) {
	k := newP256(t)
	r := NewRecord("rule.publish", DevSigner(RoleCharity).DID, "rule_x", map[string]any{"rule_id": "x", "version": 1})
	r.Signer = DIDFromP256(&k.PublicKey)
	msg, err := r.signingBytes()
	if err != nil {
		t.Fatal(err)
	}
	r.Sig = makeAssertion(t, k, msg, assertionOpts{flags: 0x05})
	if err := r.Validate(); err != nil {
		t.Fatal(err)
	}
	if err := r.VerifySignature(); err != nil {
		t.Fatal(err)
	}
	if _, err := r.LeafHash(); err != nil {
		t.Fatal(err)
	}
	r.Body["version"] = 2
	if r.VerifySignature() == nil {
		t.Fatal("a changed body must fail")
	}
}

type webauthnVector struct {
	Name     string `json:"name"`
	Record   Record `json:"record"`
	LeafHash string `json:"leaf_hash"`
	SigValid bool   `json:"sig_valid"`
}

// The Rust and TypeScript verifiers read these. ECDSA signatures are randomised, so unlike
// vectors.json this file is written once and then only checked.
func TestWebAuthnVectors(t *testing.T) {
	if os.Getenv("GLASSBOX_WRITE_WEBAUTHN_VECTORS") == "1" {
		k, other := newP256(t), newP256(t)
		mk := func(name string, o assertionOpts, mut func(*Record), signWith *ecdsa.PrivateKey) webauthnVector {
			r := NewRecord("rule.publish", DevSigner(RoleCharity).DID, "rule_emergency-rent", map[string]any{"rule_id": "emergency-rent", "version": 4, "effective_from": "2026-12-16T00:00:00Z", "note": "café"})
			r.TS = "2026-12-15T12:00:00Z"
			r.Signer = DIDFromP256(&k.PublicKey)
			msg, _ := r.signingBytes()
			r.Sig = makeAssertion(t, signWith, msg, o)
			if mut != nil {
				mut(&r)
			}
			h, err := r.LeafHash()
			if err != nil {
				t.Fatal(err)
			}
			return webauthnVector{Name: name, Record: r, LeafHash: HashString(h), SigValid: r.VerifySignature() == nil}
		}
		vs := []webauthnVector{
			mk("passkey signature", assertionOpts{flags: 0x05}, nil, k),
			mk("tampered body", assertionOpts{flags: 0x05}, func(r *Record) { r.Body["version"] = 5 }, k),
			mk("signed by a different key", assertionOpts{flags: 0x05}, nil, other),
			mk("no user verification", assertionOpts{flags: 0x01}, nil, k),
			mk("wrong challenge", assertionOpts{flags: 0x05, challenge: WebAuthnChallenge([]byte("x"))}, nil, k),
			mk("registration ceremony", assertionOpts{flags: 0x05, typ: "webauthn.create"}, nil, k),
		}
		b, _ := json.MarshalIndent(vs, "", "  ")
		if err := os.WriteFile(webauthnVectorsPath, append(b, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	raw, err := os.ReadFile(webauthnVectorsPath)
	if err != nil {
		t.Fatalf("%v (run with GLASSBOX_WRITE_WEBAUTHN_VECTORS=1 to generate)", err)
	}
	var vs []webauthnVector
	if err := json.Unmarshal(raw, &vs); err != nil || len(vs) < 6 {
		t.Fatalf("bad vectors: %v", err)
	}
	for _, v := range vs {
		if got := v.Record.VerifySignature() == nil; got != v.SigValid {
			t.Errorf("%s: verdict %v, stored %v", v.Name, got, v.SigValid)
		}
		h, err := v.Record.LeafHash()
		if err != nil || HashString(h) != v.LeafHash {
			t.Errorf("%s: leaf hash differs (%v)", v.Name, err)
		}
	}
	if !vs[0].SigValid || vs[1].SigValid || vs[2].SigValid || vs[3].SigValid || vs[4].SigValid || vs[5].SigValid {
		t.Error("only the first vector is valid")
	}
}
