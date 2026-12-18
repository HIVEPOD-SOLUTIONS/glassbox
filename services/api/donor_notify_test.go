package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
)

// verifiedEmail adds and confirms an address on an account, the way the account page does.
func (e *env) verifiedEmail(sess, email string, mail *simMailer) {
	e.t.Helper()
	code, out := e.call("POST", "/v1/donor/email/start", dH(sess), map[string]any{"email": email})
	e.expect(202, code, out, "email start")
	code, out = e.call("POST", "/v1/donor/email/verify", dH(sess), map[string]any{"code": lastCode(e.t, mail)})
	e.expect(200, code, out, "email verify")
}

func (e *env) setNotices(sess string, body map[string]any) (int, map[string]any) {
	return e.call("POST", "/v1/donor/notifications", dH(sess), body)
}

func (e *env) notices() int { return e.count(`SELECT count(*) FROM donor_notifications`) }
func (e *env) noticeStatuses() string {
	e.t.Helper()
	rows, err := e.app.db.Query(context.Background(), `SELECT kind||':'||status FROM donor_notifications ORDER BY created_at, id`)
	if err != nil {
		e.t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			e.t.Fatal(err)
		}
		out = append(out, s)
	}
	return strings.Join(out, ",")
}

func (e *env) sendNotices() { e.app.sendDonorNotices(context.Background()) }

func TestADonorWhoAskedGetsAReceiptAndANoteWhenAPayoutUsesTheirGift(t *testing.T) {
	e, node, mail := donorEnv(t)
	e.app.donors.siteURL = "https://glassbox.example.org"
	d := e.donorSignUp("Ada")
	node.credit(e.donorAddress(d.session), 2_100_000_000)

	// Notices are off until asked for, and need a verified address.
	if code, _ := e.setNotices(d.session, map[string]any{"receipt": true}); code != 409 {
		t.Fatalf("turning a notice on with no email: %d", code)
	}
	if code, _ := e.setNotices(d.session, map[string]any{}); code != 400 {
		t.Fatalf("saying nothing: %d", code)
	}
	e.verifiedEmail(d.session, "ada@example.org", mail)
	if n := e.donorMe(d.session)["notices"].(map[string]any); n["available"] != true || n["receipt"] != false || n["used"] != false {
		t.Fatalf("defaults %v", n)
	}
	code, out := e.setNotices(d.session, map[string]any{"receipt": true, "used": true})
	e.expect(200, code, out, "turn on")
	if n := e.donorMe(d.session)["notices"].(map[string]any); n["receipt"] != true || n["used"] != true {
		t.Fatalf("after %v", n)
	}

	// A receipt for the gift. The event does not wait on the mail: the notice is written first, and sent by the worker.
	mailsBefore := mail.count()
	code, paid := e.donorPay(d.session, d.auth, "emergency-rent", 200)
	e.expect(201, code, paid, "pay")
	if e.noticeStatuses() != "receipt:pending" || mail.count() != mailsBefore {
		t.Fatalf("before the worker runs: %s, %d mails", e.noticeStatuses(), mail.count()-mailsBefore)
	}
	e.sendNotices()
	m := mail.last()
	if e.noticeStatuses() != "receipt:sent" || m.To != "ada@example.org" || m.Subject != "Your Glassbox gift receipt" {
		t.Fatalf("receipt: %s %+v", e.noticeStatuses(), m)
	}
	for _, want := range []string{"$200.00", "emergency-rent", paid["tx_hash"].(string), "https://glassbox.example.org/track/" + paid["tracking_token"].(string)} {
		if !strings.Contains(m.Body, want) {
			t.Fatalf("the receipt lacks %q:\n%s", want, m.Body)
		}
	}
	// The worker does not send it again.
	n := mail.count()
	e.sendNotices()
	if mail.count() != n {
		t.Fatal("a sent receipt was sent again")
	}

	// A payout that draws on the gift: the donor is told, without a name, a case or a way to reach anyone.
	caseID, _, _ := e.apply(facts(100, 1, 120))
	code, out = e.reserve(caseID, "k1", "simulated")
	e.expect(200, code, out, "reserve")
	payout := out["payout_id"].(string)
	var payCents int64
	e.queryRow(`SELECT (amount*100)::bigint FROM payouts WHERE id='`+payout+`'`, &payCents)
	code, out = e.call("POST", "/internal/payouts/"+payout+"/complete", internalH, map[string]any{"status": "sent", "tx_ref": "TX-NOTE"})
	e.expect(200, code, out, "complete")
	if e.noticeStatuses() != "receipt:sent,used:pending" {
		t.Fatalf("after the payout: %s", e.noticeStatuses())
	}
	e.sendNotices()
	m = mail.last()
	share := fmt.Sprintf("$%d.%02d", payCents/100, payCents%100)
	if m.To != "ada@example.org" || m.Subject != "Your gift helped fund a payout" || !strings.Contains(m.Body, share) || !strings.Contains(m.Body, "emergency-rent") {
		t.Fatalf("note: %+v (want %s)", m, share)
	}
	for _, leak := range []string{caseID, "Test Person", "254700000000", "TX-NOTE", payout} {
		if strings.Contains(m.Subject+m.Body, leak) {
			t.Fatalf("the note reveals %q:\n%s", leak, m.Body)
		}
	}
	if !strings.Contains(m.Body, "https://glassbox.example.org/track/"+paid["tracking_token"].(string)) {
		t.Fatalf("the note does not link the gift:\n%s", m.Body)
	}
	// Marking the same payout sent again is not news.
	e.call("POST", "/internal/payouts/"+payout+"/complete", internalH, map[string]any{"status": "sent", "tx_ref": "TX-NOTE"})
	n = mail.count()
	e.sendNotices()
	if e.notices() != 2 || mail.count() != n {
		t.Fatalf("a repeat completion made another note: %d notices", e.notices())
	}
}

func TestNoticesFollowWhatTheDonorWantsAtTheMomentOfSending(t *testing.T) {
	e, node, mail := donorEnv(t)
	d := e.donorSignUp("Ada")
	other := e.donorSignUp("Bo") // never turns anything on
	node.credit(e.donorAddress(d.session), 200_000_000)
	node.credit(e.donorAddress(other.session), 200_000_000)
	e.verifiedEmail(d.session, "ada@example.org", mail)
	e.verifiedEmail(other.session, "bo@example.org", mail)
	e.setNotices(d.session, map[string]any{"receipt": true})

	// A donor who did not ask gets nothing, and nothing is even queued for them.
	if code, out := e.donorPay(other.session, other.auth, "emergency-rent", 10); code != 201 {
		t.Fatalf("other pay: %d %v", code, out)
	}
	if e.notices() != 0 {
		t.Fatalf("a notice was queued for someone who did not ask: %s", e.noticeStatuses())
	}

	// Turned off between the gift and the send: skipped, not sent.
	if code, out := e.donorPay(d.session, d.auth, "emergency-rent", 10); code != 201 {
		t.Fatalf("pay: %d %v", code, out)
	}
	e.setNotices(d.session, map[string]any{"receipt": false})
	n := mail.count()
	e.sendNotices()
	if e.noticeStatuses() != "receipt:skipped" || mail.count() != n {
		t.Fatalf("after turning it off: %s", e.noticeStatuses())
	}

	// Removing the address turns both off; a later gift queues nothing.
	e.setNotices(d.session, map[string]any{"receipt": true, "used": true})
	if code, _ := e.call("POST", "/v1/donor/email/remove", dH(d.session), nil); code != 200 {
		t.Fatalf("remove email: %d", code)
	}
	if nn := e.donorMe(d.session)["notices"].(map[string]any); nn["receipt"] != false || nn["used"] != false || nn["available"] != false {
		t.Fatalf("after removing the address: %v", nn)
	}
	if code, out := e.donorPay(d.session, d.auth, "emergency-rent", 10); code != 201 {
		t.Fatalf("pay again: %d %v", code, out)
	}
	if e.noticeStatuses() != "receipt:skipped" {
		t.Fatalf("a notice was queued for an account with no address: %s", e.noticeStatuses())
	}
}

func TestAFailedSendIsRetriedAndGivenUpAfterFewTries(t *testing.T) {
	e, node, mail := donorEnv(t)
	d := e.donorSignUp("Ada")
	node.credit(e.donorAddress(d.session), 200_000_000)
	e.verifiedEmail(d.session, "ada@example.org", mail)
	e.setNotices(d.session, map[string]any{"receipt": true})
	e.donorPay(d.session, d.auth, "emergency-rent", 10)

	mail.fail = errors.New("ses is down")
	e.sendNotices()
	if e.noticeStatuses() != "receipt:pending" {
		t.Fatalf("one failure: %s", e.noticeStatuses())
	}
	// It is not tried again before its time.
	n := mail.count()
	e.sendNotices()
	if mail.count() != n {
		t.Fatal("retried before its time")
	}
	// Mail comes back, and the notice goes out.
	mail.fail = nil
	e.sql(`UPDATE donor_notifications SET next_at=now()`)
	e.sendNotices()
	if e.noticeStatuses() != "receipt:sent" || mail.count() != n+1 {
		t.Fatalf("after recovery: %s", e.noticeStatuses())
	}

	// Mail that never comes back: given up, not retried forever.
	e.setNotices(d.session, map[string]any{"receipt": true})
	e.donorPay(d.session, d.auth, "emergency-rent", 10)
	mail.fail = errors.New("ses is down")
	for i := 0; i < noticeMaxAttempts+2; i++ {
		e.sql(`UPDATE donor_notifications SET next_at=now()`)
		e.sendNotices()
	}
	if got := e.noticeStatuses(); got != "receipt:sent,receipt:failed" {
		t.Fatalf("after many failures: %s", got)
	}
}

func TestNoticesAreOffWhenThereIsNoMailer(t *testing.T) {
	e, node, mail := donorEnv(t)
	d := e.donorSignUp("Ada")
	node.credit(e.donorAddress(d.session), 200_000_000)
	e.verifiedEmail(d.session, "ada@example.org", mail)
	e.app.donors.mailer = nil
	if n := e.donorMe(d.session)["notices"].(map[string]any); n["available"] != false {
		t.Fatalf("available without a mailer: %v", n)
	}
	if code, _ := e.setNotices(d.session, map[string]any{"receipt": true}); code != 409 {
		t.Fatalf("turning on with no mailer: %d", code)
	}
	e.sendNotices() // must not panic
}
