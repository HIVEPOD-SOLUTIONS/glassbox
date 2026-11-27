// Package enrollment creates single-use passkey enrollment tokens. The API uses it when an admin
// makes a link, and cmd/staff-enroll uses it for the operator's break-glass path, so both write
// the same rows and the same audit event.
package enrollment

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// MaxStaffIDLen is the WebAuthn user handle limit (64 bytes); the staff id is the handle.
const MaxStaffIDLen = 64

// NewToken returns a fresh random token (192 bits).
func NewToken() string {
	b := make([]byte, 24)
	_, _ = rand.Read(b)
	return "pke_" + base64.RawURLEncoding.EncodeToString(b)
}

// Hash is what is stored instead of the token: hex SHA-256.
func Hash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// Create stores an enrollment for staffID inside tx, which must already have app.charity_id set.
// createdBy is the admin's staff id, or "" for an operator. It returns the token, which is not
// stored and cannot be recovered, and when it expires.
func Create(ctx context.Context, tx pgx.Tx, charityID, staffID, createdBy string, ttl time.Duration) (token string, exp time.Time, name string, err error) {
	if len(staffID) > MaxStaffIDLen {
		return "", exp, "", fmt.Errorf("staff id is too long for a passkey user handle")
	}
	if err = tx.QueryRow(ctx, `SELECT display_name FROM staff WHERE id=$1`, staffID).Scan(&name); err != nil {
		return "", exp, "", err
	}
	token = NewToken()
	id := "enr_" + NewToken()[4:]
	if err = tx.QueryRow(ctx, `INSERT INTO staff_enrollments (id, charity_id, staff_id, token_hash, created_by, expires_at)
		VALUES ($1,$2,$3,$4,NULLIF($5,''), now() + make_interval(secs => $6::double precision)) RETURNING expires_at`,
		id, charityID, staffID, Hash(token), createdBy, ttl.Seconds()).Scan(&exp); err != nil {
		return "", exp, "", err
	}
	detail := id
	if createdBy == "" {
		detail = id + " (operator)"
	}
	_, err = tx.Exec(ctx, `INSERT INTO staff_auth_events (id, charity_id, kind, staff_id, actor_id, detail)
		VALUES ($1,$2,'enrollment_created',$3,NULLIF($4,''),$5)`, "ev_"+NewToken()[4:], charityID, staffID, createdBy, detail)
	return token, exp, name, err
}
