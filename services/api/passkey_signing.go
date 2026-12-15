package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"

	"github.com/go-webauthn/webauthn/protocol/webauthncose"
	"github.com/go-webauthn/webauthn/webauthn"
	"github.com/jackc/pgx/v5"

	"glassbox/lib"
)

// A staff member's passkey can sign records, not only sign them in. The record's signer is then the
// did:key of the passkey's P-256 public key, and the signature carries the WebAuthn assertion
// (lib/webauthnsig.go). The API only has to know which keys belong to whom.

type signingKey struct {
	CredentialID string `json:"credential_id"` // base64url, what navigator.credentials.get is told to use
	Name         string `json:"name"`
	DID          string `json:"did"`
}

// passkeyDID returns the did:key of a credential's public key, and false when the credential cannot
// sign records (an RSA key, or a curve other than P-256).
func passkeyDID(c webauthn.Credential) (string, bool) {
	pk, err := webauthncose.ParsePublicKey(c.PublicKey)
	if err != nil {
		return "", false
	}
	ec, ok := pk.(webauthncose.EC2PublicKeyData)
	if !ok || ec.Algorithm != int64(webauthncose.AlgES256) || ec.Curve != int64(webauthncose.P256) {
		return "", false
	}
	did, err := lib.DIDFromP256XY(ec.XCoord, ec.YCoord)
	return did, err == nil
}

// signingKeysOf lists the usable passkeys of a staff member that can sign records.
func signingKeysOf(ctx context.Context, tx pgx.Tx, staffID string) ([]signingKey, error) {
	rows, err := tx.Query(ctx, `SELECT name, credential FROM staff_credentials
		WHERE staff_id=$1 AND revoked_at IS NULL AND NOT clone_flagged ORDER BY created_at`, staffID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	keys := []signingKey{}
	for rows.Next() {
		var name string
		var raw []byte
		var c webauthn.Credential
		if err := rows.Scan(&name, &raw); err != nil {
			return nil, err
		}
		if json.Unmarshal(raw, &c) != nil {
			continue
		}
		if did, ok := passkeyDID(c); ok {
			keys = append(keys, signingKey{CredentialID: base64.RawURLEncoding.EncodeToString(c.ID), Name: name, DID: did})
		}
	}
	return keys, rows.Err()
}

// mySigningKeys is what the browser asks before it offers to sign with a passkey.
func (a *App) mySigningKeys(w http.ResponseWriter, r *http.Request, s Staff) error {
	var keys []signingKey
	if err := a.tx(r.Context(), func(tx pgx.Tx) error {
		var err error
		keys, err = signingKeysOf(r.Context(), tx, s.ID)
		return err
	}); err != nil {
		return err
	}
	lib.WriteJSON(w, http.StatusOK, map[string]any{"keys": keys, "seed_did": s.SigningDID})
	return nil
}
