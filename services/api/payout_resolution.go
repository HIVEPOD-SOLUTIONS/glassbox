package main

// Resolving a payout the provider never answered.
//
// An asynchronous payout (mobile money) can end up "unknown": the request timed out, or the provider's answers
// never settled it. Nothing retries it blindly, because the money may have moved. The settlement worker keeps
// asking the provider. When it cannot get an answer, a person has to find out what happened (on the provider's
// own portal, with its support, or on a bank statement) and record it. That decision is dangerous in one
// direction: marking a payout "failed" when the money did move frees its approval, so the payout agent can pay
// again. So it takes two different people, evidence, and a waiting period, and it leaves a record on the log.
//
//	propose (admin or programme lead)   what happened, how it was checked, the evidence reference
//	approve (a different admin)         the API then marks the provider request and the payout failed or sent,
//	                                    with the same accounting as a normal completion (finishPayoutTx)
//
// The rules, all enforced here and not only in the dashboard:
//   - the person who proposes cannot approve (outside development, see PAYOUT_RESOLVE_ALLOW_SELF_APPROVAL), and
//     outside development both must have signed in with a passkey: the shared staff token plus an X-Staff-Id
//     header cannot tell two people apart, so whoever held it could play both;
//   - it opens only after PAYOUT_RESOLVE_MIN_AGE_MINUTES (60) since the provider request, longer for a request
//     the provider still calls pending (PAYOUT_RESOLVE_PENDING_AFTER_HOURS, 24), so the worker gets its chance;
//   - "failed" needs evidence from the provider, its support or a bank statement, not the recipient's word alone;
//   - a proposal is pinned to the provider request's attempt, state and status word: if any changes before
//     approval, the approval is refused and it must be proposed again;
//   - a proposal not approved within PAYOUT_RESOLVE_TTL_HOURS (24) expires, because its evidence goes stale;
//   - one proposal waits per payout, and an already-sent payout cannot be resolved;
//   - approval appends a signed payout.resolution record in the same transaction, so there is no resolution
//     without a record. The record holds ids and the evidence reference, never a phone number or a name.
//
// If the provider later contradicts a payout called failed (its money arrives after all), the conflict flag on the
// provider request is set and the payout cannot be paid again: it appears in the same list, and two people record
// what happened (the money did move: it is marked sent; it did not: the flag is cleared and it may be paid again).

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"glassbox/lib"
	"glassbox/lib/events"
)

var rolesProposers = []string{"admin", "program_lead"}

const stuckListAfter = 15 * time.Minute // a request still open after this long appears in the list

// resolveSettings are the waiting periods, read once at start (docs/payout-rails.md).
type resolveSettings struct {
	minAge       time.Duration // before an unknown or initiated request may be resolved
	pendingAfter time.Duration // before a request the provider still calls pending may be
	ttl          time.Duration // how long a proposal waits for its second person
	selfOK       bool          // development only: one person may approve their own proposal
}

func defaultResolveSettings() resolveSettings {
	return resolveSettings{minAge: time.Hour, pendingAfter: 24 * time.Hour, ttl: 24 * time.Hour}
}

// resolveSettingsFromEnv reads the settings. Self-approval is refused outside development, where it exists so a
// one-person demo can run the whole flow.
func resolveSettingsFromEnv(getenv func(string) string, dev bool) (resolveSettings, error) {
	c := defaultResolveSettings()
	for _, d := range []struct {
		name string
		dst  *time.Duration
		unit time.Duration
		min  int
		max  int
	}{
		{"PAYOUT_RESOLVE_MIN_AGE_MINUTES", &c.minAge, time.Minute, 0, 10080},
		{"PAYOUT_RESOLVE_PENDING_AFTER_HOURS", &c.pendingAfter, time.Hour, 0, 720},
		{"PAYOUT_RESOLVE_TTL_HOURS", &c.ttl, time.Hour, 1, 168},
	} {
		if v := strings.TrimSpace(getenv(d.name)); v != "" {
			n, err := strconv.Atoi(v)
			if err != nil || n < d.min || n > d.max {
				return c, fmt.Errorf("%s must be a whole number from %d to %d", d.name, d.min, d.max)
			}
			*d.dst = time.Duration(n) * d.unit
		}
	}
	if getenv("PAYOUT_RESOLVE_ALLOW_SELF_APPROVAL") == "1" {
		if !dev {
			return c, errors.New("PAYOUT_RESOLVE_ALLOW_SELF_APPROVAL=1 is for development only (GLASSBOX_DEV_KEYS=1): resolving a stuck payout takes two different people")
		}
		c.selfOK = true
	}
	return c, nil
}

// requireSessionStaff refuses a request that did not come from a passkey session, outside development. Anything that
// takes two different people (resolving a stuck payout, an appeal overturn above the review threshold, publishing a rule
// someone else drafted) needs it: the shared staff token plus an X-Staff-Id header cannot tell two people apart.
func (a *App) requireSessionStaff(s Staff) error {
	if a.dev || s.Via == "session" {
		return nil
	}
	return fail(http.StatusForbidden, "this takes two different people who each sign in with a passkey: the shared staff token cannot tell them apart (STAFF_AUTH=passkey or both)")
}

// ---- views ----

type resolutionView struct {
	ID          string     `json:"id"`
	PayoutID    string     `json:"payout_id"`
	CaseID      string     `json:"case_id"`
	Attempt     int        `json:"attempt"`
	Outcome     string     `json:"outcome"`
	CheckedWith string     `json:"checked_with"`
	EvidenceRef string     `json:"evidence_ref"`
	Note        string     `json:"note"`
	Status      string     `json:"status"`
	RequestedBy staffRef   `json:"requested_by"`
	RequestedAt time.Time  `json:"requested_at"`
	ExpiresAt   time.Time  `json:"expires_at"`
	DecidedBy   *staffRef  `json:"decided_by"`
	DecidedAt   *time.Time `json:"decided_at"`
	LogIndex    *int64     `json:"log_index"`
}

const resolutionCols = `r.id, r.payout_id, d.application_id, r.event_attempt, r.outcome, r.checked_with, r.evidence_ref, COALESCE(r.note,''), r.status,
	r.requested_by, rq.display_name, r.requested_at, COALESCE(r.decided_by,''), COALESCE(dc.display_name,''), r.decided_at, r.log_index`

const resolutionFrom = ` FROM payout_resolutions r JOIN payouts p ON p.id=r.payout_id JOIN decisions d ON d.id=p.decision_id
	JOIN staff rq ON rq.id=r.requested_by LEFT JOIN staff dc ON dc.id=r.decided_by`

func (a *App) scanResolution(row pgx.Row) (resolutionView, error) {
	var v resolutionView
	var by, byName string
	err := row.Scan(&v.ID, &v.PayoutID, &v.CaseID, &v.Attempt, &v.Outcome, &v.CheckedWith, &v.EvidenceRef, &v.Note, &v.Status,
		&v.RequestedBy.ID, &v.RequestedBy.Name, &v.RequestedAt, &by, &byName, &v.DecidedAt, &v.LogIndex)
	if err != nil {
		return v, err
	}
	if by != "" {
		v.DecidedBy = &staffRef{ID: by, Name: byName}
	}
	v.ExpiresAt = v.RequestedAt.Add(a.resolve.ttl)
	if v.Status == "pending" && time.Now().After(v.ExpiresAt) {
		v.Status = "expired" // shown as expired at once; the row is updated the next time anyone proposes or approves
	}
	return v, nil
}

// stuckPayout is one payout whose provider request is still open and needs attention, with what a person needs
// to decide whether it can be resolved yet.
type stuckPayout struct {
	PayoutID         string          `json:"payout_id"`
	CaseID           string          `json:"case_id"`
	Rail             string          `json:"rail"`
	PayoutStatus     string          `json:"payout_status"` // pending, or failed with a provider that later said success
	AmountUSD        float64         `json:"amount_usd"`
	Attempt          int             `json:"attempt"`
	Provider         string          `json:"provider"`
	State            string          `json:"state"`
	RawStatus        string          `json:"raw_status"`
	AmountLocalMinor int64           `json:"amount_local_minor"`
	Currency         string          `json:"currency"`
	Polls            int             `json:"polls"`
	Conflict         bool            `json:"conflict"`
	SentAt           time.Time       `json:"sent_at"`
	Eligible         bool            `json:"eligible"`
	EligibleAt       time.Time       `json:"eligible_at"`
	Blocker          string          `json:"blocker"`
	Pending          *resolutionView `json:"pending"`
}

// stuckSelect is every payout a person may be asked about: a pending one whose latest provider request is open, or a
// failed one whose latest provider request reported success after it was called failed (the conflict flag). Chain and
// simulated rails settle against the chain or nothing, not against a provider, so they are not here.
const stuckSelect = `SELECT p.id, d.application_id, p.rail, p.status, p.amount::float8, e.attempt, e.provider, e.state, COALESCE(e.raw_status,''),
		e.amount_local_minor, e.currency, e.poll_count, e.conflict, e.created_at
	FROM payouts p JOIN decisions d ON d.id=p.decision_id
	JOIN LATERAL (SELECT * FROM payout_provider_events WHERE payout_id=p.id ORDER BY attempt DESC LIMIT 1) e ON true
	WHERE p.rail NOT IN ('me-treasury','simulated')
	  AND ((p.status='pending' AND e.state IN ('initiated','pending','unknown')) OR (p.status='failed' AND e.conflict))`

func scanStuck(row pgx.Row) (stuckPayout, error) {
	var s stuckPayout
	err := row.Scan(&s.PayoutID, &s.CaseID, &s.Rail, &s.PayoutStatus, &s.AmountUSD, &s.Attempt, &s.Provider, &s.State, &s.RawStatus,
		&s.AmountLocalMinor, &s.Currency, &s.Polls, &s.Conflict, &s.SentAt)
	return s, err
}

// judge fills in whether a stuck payout may be resolved yet, and if not why.
func (a *App) judge(s *stuckPayout, now time.Time) {
	wait := a.resolve.minAge
	if s.State == "pending" && a.resolve.pendingAfter > wait {
		wait = a.resolve.pendingAfter
	}
	s.EligibleAt = s.SentAt.Add(wait)
	switch {
	case s.PayoutStatus == "failed":
		// The provider said it was paid after the payout was called failed: nothing to wait for, and nothing may be
		// paid again until two people have recorded what happened.
		s.Eligible = true
	case s.Conflict:
		s.Blocker = "the provider contradicted an earlier answer: a person must investigate this before anything is resolved"
	case now.Before(s.EligibleAt):
		s.Blocker = "the settlement worker is still asking the provider; resolving opens " + s.EligibleAt.UTC().Format("2006-01-02 15:04") + " UTC"
	default:
		s.Eligible = true
	}
}

// attachPending adds each payout's waiting proposal.
func (a *App) attachPending(ctx context.Context, tx pgx.Tx, list []stuckPayout) error {
	for i := range list {
		v, err := a.scanResolution(tx.QueryRow(ctx, `SELECT `+resolutionCols+resolutionFrom+` WHERE r.payout_id=$1 AND r.status='pending'`, list[i].PayoutID))
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return err
		}
		if v.Status == "pending" {
			list[i].Pending = &v
		}
	}
	return nil
}

// stuckPayouts is GET /v1/payouts/stuck: the payouts whose provider request is unknown, or open for more than a
// quarter of an hour, with whether each may be resolved yet.
func (a *App) stuckPayouts(w http.ResponseWriter, r *http.Request, _ Staff) error {
	out := []stuckPayout{}
	err := a.tx(r.Context(), func(tx pgx.Tx) error {
		rows, err := tx.Query(r.Context(), stuckSelect+` AND (e.state='unknown' OR p.status='failed' OR e.created_at < now() - make_interval(secs => $1)) ORDER BY e.created_at LIMIT 100`, stuckListAfter.Seconds())
		if err != nil {
			return err
		}
		for rows.Next() {
			s, err := scanStuck(rows)
			if err != nil {
				rows.Close()
				return err
			}
			a.judge(&s, time.Now())
			out = append(out, s)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		return a.attachPending(r.Context(), tx, out)
	})
	if err != nil {
		return err
	}
	lib.WriteJSON(w, http.StatusOK, out)
	return nil
}

// listPayoutResolutions is GET /v1/payout-resolutions[?payout_id=...]: the most recent proposals and what became of them.
func (a *App) listPayoutResolutions(w http.ResponseWriter, r *http.Request, _ Staff) error {
	out := []resolutionView{}
	payout := r.URL.Query().Get("payout_id")
	err := a.tx(r.Context(), func(tx pgx.Tx) error {
		q, args := `SELECT `+resolutionCols+resolutionFrom+` ORDER BY r.requested_at DESC LIMIT 100`, []any{}
		if payout != "" {
			q, args = `SELECT `+resolutionCols+resolutionFrom+` WHERE r.payout_id=$1 ORDER BY r.requested_at DESC LIMIT 100`, []any{payout}
		}
		rows, err := tx.Query(r.Context(), q, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			v, err := a.scanResolution(rows)
			if err != nil {
				return err
			}
			out = append(out, v)
		}
		return rows.Err()
	})
	if err != nil {
		return err
	}
	lib.WriteJSON(w, http.StatusOK, out)
	return nil
}

// ---- propose ----

var checkedWith = map[string]bool{"provider_portal": true, "provider_support": true, "bank_statement": true, "recipient_confirmed": true}

// evidenceRef accepts a short printable reference: a receipt number, a ticket or statement id.
func evidenceRef(s string) (string, bool) {
	s = strings.TrimSpace(s)
	if len(s) < 6 || len(s) > 120 {
		return "", false
	}
	for _, c := range s {
		if !unicode.IsPrint(c) || c == '\n' || c == '\r' {
			return "", false
		}
	}
	return s, true
}

func (a *App) proposePayoutResolution(w http.ResponseWriter, r *http.Request, s Staff) error {
	if err := a.requireSessionStaff(s); err != nil {
		return err
	}
	var in struct {
		Outcome     string `json:"outcome"`
		CheckedWith string `json:"checked_with"`
		EvidenceRef string `json:"evidence_ref"`
		Note        string `json:"note"`
	}
	if !lib.ReadJSON(w, r, &in) {
		return nil
	}
	if in.Outcome != "failed" && in.Outcome != "sent" {
		return fail(http.StatusBadRequest, "outcome must be failed (the money did not move) or sent (it did)")
	}
	if !checkedWith[in.CheckedWith] {
		return fail(http.StatusBadRequest, "checked_with must be provider_portal, provider_support, bank_statement or recipient_confirmed")
	}
	if in.Outcome == "failed" && in.CheckedWith == "recipient_confirmed" {
		return fail(http.StatusBadRequest, "the recipient saying nothing arrived is not enough to call a payout failed (the provider may still deliver it): check the provider, its support or a statement")
	}
	ref, ok := evidenceRef(in.EvidenceRef)
	if !ok {
		return fail(http.StatusBadRequest, "evidence_ref is required: 6 to 120 printable characters, such as the provider's receipt number or a support ticket or statement id")
	}
	if len(in.Note) > 500 {
		return fail(http.StatusBadRequest, "the note may be at most 500 characters")
	}
	payout := r.PathValue("id")
	id := lib.NewID("prs")
	var view resolutionView
	err := a.tx(r.Context(), func(tx pgx.Tx) error {
		var status string
		if err := tx.QueryRow(r.Context(), `SELECT status FROM payouts WHERE id=$1 FOR UPDATE`, payout).Scan(&status); err != nil {
			return err
		}
		if status != "pending" && status != "failed" {
			return fail(http.StatusConflict, "this payout is %s: only a pending payout, or a failed one the provider later reported paid, can be resolved", status)
		}
		st, err := scanStuck(tx.QueryRow(r.Context(), stuckSelect+` AND p.id=$1`, payout))
		if errors.Is(err, pgx.ErrNoRows) {
			return fail(http.StatusConflict, "this payout has nothing to resolve: it is not waiting on a mobile-money provider, the provider has settled it, or it failed and the provider has not contradicted that")
		}
		if err != nil {
			return err
		}
		a.judge(&st, time.Now())
		if !st.Eligible {
			return fail(http.StatusConflict, "%s", st.Blocker)
		}
		// An old proposal nobody approved is expired, to let a fresh one in.
		if _, err := tx.Exec(r.Context(), `UPDATE payout_resolutions SET status='expired' WHERE payout_id=$1 AND status='pending' AND requested_at < now() - make_interval(secs => $2)`, payout, a.resolve.ttl.Seconds()); err != nil {
			return err
		}
		if _, err := tx.Exec(r.Context(), `INSERT INTO payout_resolutions (id, charity_id, payout_id, event_attempt, event_state, event_raw, outcome, checked_with, evidence_ref, note, status, requested_by)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,NULLIF($10,''),'pending',$11)`,
			id, a.charityID, payout, st.Attempt, st.State, st.RawStatus, in.Outcome, in.CheckedWith, ref, strings.TrimSpace(in.Note), s.ID); err != nil {
			return err
		}
		view, err = a.scanResolution(tx.QueryRow(r.Context(), `SELECT `+resolutionCols+resolutionFrom+` WHERE r.id=$1`, id))
		return err
	})
	var pe *pgconn.PgError
	if errors.As(err, &pe) && pe.Code == "23505" {
		return fail(http.StatusConflict, "a proposal for this payout is already waiting for a second person")
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return fail(http.StatusNotFound, "no such payout")
	}
	if err != nil {
		return err
	}
	a.events.Publish("alert.payout_resolution", events.PayoutResolution{ResolutionID: id, PayoutID: payout, Outcome: in.Outcome, Status: "pending"})
	lib.WriteJSON(w, http.StatusCreated, view)
	return nil
}

// payoutResolutionBody is the body of the payout.resolution record: ids, the outcome, how it was checked, the
// evidence reference and the payout's amount in dollars (so a payout resolved as sent counts in the public audit of
// what was paid, as a payout.sent record does). No phone number, no name.
func payoutResolutionBody(id, payout, caseID, outcome, checkedWith, evidence, provider string, amountUSD float64, attempt int, proposedBy, approvedBy string) map[string]any {
	return map[string]any{"resolution_id": id, "payout_id": payout, "case_id": caseID, "outcome": outcome, "checked_with": checkedWith, "evidence_ref": evidence,
		"attempt": attempt, "provider": provider, "amount_usd": amountUSD, "proposed_by": proposedBy, "approved_by": approvedBy}
}

// ---- approve ----

func (a *App) approvePayoutResolution(w http.ResponseWriter, r *http.Request, s Staff) error {
	if err := a.requireSessionStaff(s); err != nil {
		return err
	}
	id := r.PathValue("id")
	var view resolutionView
	var finished int64
	var outcome, payout string
	var expired bool
	err := a.tx(r.Context(), func(tx pgx.Tx) error {
		var attempt int
		var evState, evRaw, checked, ref, status, proposer string
		var requestedAt time.Time
		if err := tx.QueryRow(r.Context(), `SELECT payout_id, event_attempt, event_state, event_raw, outcome, checked_with, evidence_ref, status, requested_by, requested_at
			FROM payout_resolutions WHERE id=$1 FOR UPDATE`, id).Scan(&payout, &attempt, &evState, &evRaw, &outcome, &checked, &ref, &status, &proposer, &requestedAt); err != nil {
			return err
		}
		if status != "pending" {
			return fail(http.StatusConflict, "this proposal is %s, not waiting for approval", status)
		}
		if time.Since(requestedAt) > a.resolve.ttl {
			expired = true
			_, err := tx.Exec(r.Context(), `UPDATE payout_resolutions SET status='expired' WHERE id=$1`, id)
			return err // committed, so the proposal shows as expired; the caller is told below
		}
		if proposer == s.ID && !a.resolve.selfOK {
			return fail(http.StatusForbidden, "a different person must approve a proposal you made")
		}
		var payStatus, caseID string
		var amountUSD float64
		if err := tx.QueryRow(r.Context(), `SELECT p.status, d.application_id, p.amount::float8 FROM payouts p JOIN decisions d ON d.id=p.decision_id WHERE p.id=$1 FOR UPDATE OF p`, payout).Scan(&payStatus, &caseID, &amountUSD); err != nil {
			return err
		}
		if payStatus != "pending" && payStatus != "failed" {
			return fail(http.StatusConflict, "this payout is now %s, so there is nothing to resolve", payStatus)
		}
		var curAttempt int
		var curState, curRaw, provider string
		var conflict bool
		if err := tx.QueryRow(r.Context(), `SELECT attempt, state, COALESCE(raw_status,''), provider, conflict FROM payout_provider_events WHERE payout_id=$1 ORDER BY attempt DESC LIMIT 1 FOR UPDATE`,
			payout).Scan(&curAttempt, &curState, &curRaw, &provider, &conflict); err != nil {
			return err
		}
		// A pending payout's request must be exactly as it was proposed and not contradicted; a failed payout is here
		// only because its request is flagged (the provider reported success after it was called failed).
		if curAttempt != attempt || curState != evState || curRaw != evRaw || conflict != (payStatus == "failed") {
			return fail(http.StatusConflict, "the provider request changed since this was proposed (now attempt %d, %s): reject it and propose again with fresh evidence", curAttempt, curState)
		}
		// The log call is a network call made while row locks are held: bound it.
		lctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		defer cancel()
		idx, _, err := a.record(lctx, a.apiKey, "payout.resolution", caseID, payoutResolutionBody(id, payout, caseID, outcome, checked, ref, provider, amountUSD, attempt, proposer, s.ID), "")
		if err != nil {
			return err // no record, no resolution
		}
		logIdx := int64(idx)
		// The evidence reference is typed by a person: it is kept as the payout's receipt, but the provider reference
		// the webhooks are matched against is prefixed, so it can never be mistaken for another payout's real receipt.
		switch {
		case outcome == "sent":
			_, err = tx.Exec(r.Context(), `UPDATE payout_provider_events SET state='confirmed', raw_status='resolved_by_staff', provider_ref=$3, log_index=$4, conflict=false, updated_at=now() WHERE payout_id=$1 AND attempt=$2`,
				payout, attempt, "staff:"+ref, logIdx)
		case payStatus == "failed":
			// The provider's late success did not reach the recipient after all: the payout stays failed, the flag is
			// cleared, and it may be paid again.
			_, err = tx.Exec(r.Context(), `UPDATE payout_provider_events SET raw_status='resolved_by_staff', conflict=false, updated_at=now() WHERE payout_id=$1 AND attempt=$2`, payout, attempt)
		default:
			_, err = tx.Exec(r.Context(), `UPDATE payout_provider_events SET state='failed', raw_status='resolved_by_staff', reason='resolved by two staff members', updated_at=now() WHERE payout_id=$1 AND attempt=$2`,
				payout, attempt)
		}
		if err != nil {
			return err
		}
		if outcome == "sent" || payStatus == "pending" {
			if finished, err = a.finishPayoutTx(r.Context(), tx, payout, outcome, ref, &logIdx, "resolved by two staff members after checking: "+checked); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(r.Context(), `UPDATE payout_resolutions SET status='applied', decided_by=$2, decided_at=now(), log_index=$3 WHERE id=$1`, id, s.ID, logIdx); err != nil {
			return err
		}
		view, err = a.scanResolution(tx.QueryRow(r.Context(), `SELECT `+resolutionCols+resolutionFrom+` WHERE r.id=$1`, id))
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return fail(http.StatusNotFound, "no such proposal")
	}
	if err != nil {
		return err
	}
	if expired {
		return fail(http.StatusConflict, "this proposal waited too long and has expired: propose it again with fresh evidence")
	}
	if finished > 0 {
		a.events.Publish("payout."+outcome, events.Payout{PayoutID: payout, Status: outcome, AmountCents: finished})
	}
	a.events.Publish("alert.payout_resolution", events.PayoutResolution{ResolutionID: id, PayoutID: payout, Outcome: outcome, Status: "applied", LogIndex: view.LogIndex})
	lib.WriteJSON(w, http.StatusOK, view)
	return nil
}

// ---- reject (or withdraw) ----

func (a *App) rejectPayoutResolution(w http.ResponseWriter, r *http.Request, s Staff) error {
	if err := a.requireSessionStaff(s); err != nil {
		return err
	}
	id := r.PathValue("id")
	var view resolutionView
	var payout, outcome string
	err := a.tx(r.Context(), func(tx pgx.Tx) error {
		var proposer, status string
		if err := tx.QueryRow(r.Context(), `SELECT payout_id, outcome, requested_by, status FROM payout_resolutions WHERE id=$1 FOR UPDATE`, id).Scan(&payout, &outcome, &proposer, &status); err != nil {
			return err
		}
		if status != "pending" {
			return fail(http.StatusConflict, "this proposal is %s, not waiting", status)
		}
		// The person who proposed may withdraw it; otherwise only an administrator may decline it.
		if proposer != s.ID && s.Role != "admin" {
			return fail(http.StatusForbidden, "only an administrator, or the person who proposed it, can reject this")
		}
		if _, err := tx.Exec(r.Context(), `UPDATE payout_resolutions SET status='rejected', decided_by=$2, decided_at=now() WHERE id=$1`, id, s.ID); err != nil {
			return err
		}
		var err error
		view, err = a.scanResolution(tx.QueryRow(r.Context(), `SELECT `+resolutionCols+resolutionFrom+` WHERE r.id=$1`, id))
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return fail(http.StatusNotFound, "no such proposal")
	}
	if err != nil {
		return err
	}
	a.events.Publish("alert.payout_resolution", events.PayoutResolution{ResolutionID: id, PayoutID: payout, Outcome: outcome, Status: "rejected"})
	lib.WriteJSON(w, http.StatusOK, view)
	return nil
}
