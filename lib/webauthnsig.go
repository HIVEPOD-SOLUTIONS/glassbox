package lib

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"strings"
)

// A person's passkey can sign a log record. Passkeys use P-256 (ES256) and sign
// authenticatorData || SHA-256(clientDataJSON), so a record signed with one carries the whole
// WebAuthn assertion and the verifier rebuilds that message. The signature is self-contained: it
// stays checkable after the passkey, the site's domain or the staff member's account is gone.
//
//	signer: did:key:zDn…            multibase base58btc of 0x8024 || compressed P-256 point (multicodec p256-pub)
//	sig:    webauthn-es256:<base64> standard base64 of {"a": authenticatorData, "c": clientDataJSON, "s": DER signature},
//	                                each value standard base64
//
// The assertion's challenge is base64url(SHA-256(record signing bytes)), which is what ties it to
// one record. The relying party ID and origin are not checked here: they belong to the site that
// asked for the signature, not to the record, and they change if the domain does.
const WebAuthnSigPrefix = "webauthn-es256:"

// p256Prefix is the unsigned-varint multicodec code 0x1200 (p256-pub).
var p256Prefix = []byte{0x80, 0x24}

// WebAuthnChallenge is the challenge a passkey must be asked to sign for the given record bytes.
func WebAuthnChallenge(signingBytes []byte) string {
	h := sha256.Sum256(signingBytes)
	return base64.RawURLEncoding.EncodeToString(h[:])
}

// DIDFromP256 returns the did:key for a P-256 public key.
func DIDFromP256(pub *ecdsa.PublicKey) string {
	return "did:key:z" + base58Encode(append(append([]byte{}, p256Prefix...), elliptic.MarshalCompressed(elliptic.P256(), pub.X, pub.Y)...))
}

// DIDFromP256XY builds the did:key from the affine coordinates in a passkey's COSE key.
func DIDFromP256XY(x, y []byte) (string, error) {
	if len(x) != 32 || len(y) != 32 {
		return "", errors.New("a P-256 coordinate is 32 bytes")
	}
	pub := &ecdsa.PublicKey{Curve: elliptic.P256(), X: new(big.Int).SetBytes(x), Y: new(big.Int).SetBytes(y)}
	if !pub.Curve.IsOnCurve(pub.X, pub.Y) {
		return "", errors.New("the point is not on the P-256 curve")
	}
	return DIDFromP256(pub), nil
}

// P256FromDID decodes a P-256 did:key.
func P256FromDID(did string) (*ecdsa.PublicKey, error) {
	rest, ok := strings.CutPrefix(did, "did:key:z")
	if !ok {
		return nil, fmt.Errorf("unsupported DID %q: only did:key is accepted", did)
	}
	raw, err := base58Decode(rest)
	if err != nil || len(raw) != 35 || raw[0] != p256Prefix[0] || raw[1] != p256Prefix[1] {
		return nil, fmt.Errorf("DID %q is not a P-256 did:key", did)
	}
	x, y := elliptic.UnmarshalCompressed(elliptic.P256(), raw[2:])
	if x == nil {
		return nil, fmt.Errorf("DID %q holds an invalid P-256 point", did)
	}
	return &ecdsa.PublicKey{Curve: elliptic.P256(), X: x, Y: y}, nil
}

// ValidSignerDID accepts either kind of did:key that can sign a record.
func ValidSignerDID(did string) error {
	if _, err := PubFromDID(did); err == nil {
		return nil
	}
	if _, err := P256FromDID(did); err == nil {
		return nil
	}
	return fmt.Errorf("DID %q is not an ed25519 or P-256 did:key", did)
}

type webauthnSig struct {
	A string `json:"a"` // authenticatorData
	C string `json:"c"` // clientDataJSON
	S string `json:"s"` // DER ECDSA signature
}

// EncodeWebAuthnSig packs an assertion's three parts into the sig string of a record.
func EncodeWebAuthnSig(authData, clientDataJSON, derSig []byte) string {
	b, _ := json.Marshal(webauthnSig{
		A: base64.StdEncoding.EncodeToString(authData),
		C: base64.StdEncoding.EncodeToString(clientDataJSON),
		S: base64.StdEncoding.EncodeToString(derSig),
	})
	return WebAuthnSigPrefix + base64.StdEncoding.EncodeToString(b)
}

// verifyWebAuthnES256 checks a passkey assertion made over msg by the P-256 did:key signer.
func verifyWebAuthnES256(did, sig string, msg []byte) error {
	pub, err := P256FromDID(did)
	if err != nil {
		return err
	}
	enc, _ := strings.CutPrefix(sig, WebAuthnSigPrefix)
	packed, err := base64.StdEncoding.DecodeString(enc)
	if err != nil {
		return fmt.Errorf("bad signature encoding: %w", err)
	}
	var ws webauthnSig
	if err := json.Unmarshal(packed, &ws); err != nil {
		return errors.New("bad passkey signature")
	}
	authData, err1 := base64.StdEncoding.DecodeString(ws.A)
	clientData, err2 := base64.StdEncoding.DecodeString(ws.C)
	der, err3 := base64.StdEncoding.DecodeString(ws.S)
	if err1 != nil || err2 != nil || err3 != nil {
		return errors.New("bad passkey signature encoding")
	}
	var cd struct {
		Type      string `json:"type"`
		Challenge string `json:"challenge"`
	}
	if err := json.Unmarshal(clientData, &cd); err != nil {
		return errors.New("bad clientDataJSON")
	}
	if cd.Type != "webauthn.get" {
		return errors.New("clientDataJSON is not an assertion")
	}
	if subtle.ConstantTimeCompare([]byte(cd.Challenge), []byte(WebAuthnChallenge(msg))) != 1 {
		return errors.New("the passkey did not sign this record")
	}
	// authenticatorData is rpIdHash (32) || flags (1) || signCount (4) || extensions. The person must have
	// been present (UP, 0x01) and verified (UV, 0x04): a touch alone is not an approval.
	if len(authData) < 37 || authData[32]&0x01 == 0 || authData[32]&0x04 == 0 {
		return errors.New("the passkey was not used with user verification")
	}
	cdHash := sha256.Sum256(clientData)
	digest := sha256.Sum256(append(append([]byte{}, authData...), cdHash[:]...))
	if !ecdsa.VerifyASN1(pub, digest[:], der) {
		return errors.New("signature does not verify")
	}
	return nil
}
