package main

// A person who was supported recently and applies again goes to a staff member before any payment (docs/repeat-applicants.md). It does not refuse them:
// a second need can be real. It makes sure a person looks, and says which earlier case matched, so a reviewer can ask the right question.
// "The same person" is the same phone number (matched by a keyed hash, never the number) or the same payout address. A new phone number and a
// new address is a new person as far as this check can tell, so it narrows repeat claims and does not prove need; the ME ID requirement
// (treasury.require_me_id) is the stronger control.
//
//	REPEAT_APPLICANT_DAYS   how far back an earlier approved case counts (default 90; 0 turns the check off)

import (
	"context"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"glassbox/lib"
)

func repeatDays() int {
	if n, err := strconv.Atoi(strings.TrimSpace(lib.EnvOr("REPEAT_APPLICANT_DAYS", "90"))); err == nil && n >= 0 {
		return n
	}
	return 90
}

// normalizePhone keeps the digits and a leading plus, so "+254 700-000-000" and "+254700000000" are one number.
func normalizePhone(p string) string {
	var b strings.Builder
	for i, r := range strings.TrimSpace(p) {
		if r >= '0' && r <= '9' || (i == 0 && r == '+') {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func (a *App) phoneHash(phone string) any {
	n := normalizePhone(phone)
	if len(n) < 7 {
		return nil
	}
	return a.vault.Hash("phone", n)
}

// repeatApplication returns the id of an earlier case, approved within the window, that belongs to the same person as this one, or "".
func (a *App) repeatApplication(ctx context.Context, tx pgx.Tx, appID string) (string, error) {
	days := repeatDays()
	if days == 0 {
		return "", nil
	}
	var phoneHash, addr *string
	if err := tx.QueryRow(ctx, `SELECT r.phone_hash, r.payout_address FROM applications ap JOIN recipients r ON r.id=ap.recipient_id WHERE ap.id=$1`, appID).Scan(&phoneHash, &addr); err != nil {
		return "", err
	}
	if phoneHash == nil && addr == nil {
		return "", nil
	}
	var prior string
	err := tx.QueryRow(ctx, `SELECT ap2.id FROM applications ap2 JOIN recipients r2 ON r2.id=ap2.recipient_id JOIN decisions d2 ON d2.application_id=ap2.id
		WHERE ap2.id <> $1 AND d2.outcome='approved' AND d2.decided_at > now() - make_interval(days => $2)
		  AND ((r2.phone_hash IS NOT NULL AND r2.phone_hash = $3) OR (r2.payout_address IS NOT NULL AND r2.payout_address = $4))
		ORDER BY d2.decided_at DESC LIMIT 1`, appID, days, phoneHash, addr).Scan(&prior)
	return prior, ignoreNoRows(err)
}
