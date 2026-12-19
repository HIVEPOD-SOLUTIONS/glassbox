package main

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// notifyEnv is the case-flow environment with every channel configured on the platform. Configured is not wanted: each test starts with nobody
// having switched anything on.
func notifyEnv(t *testing.T) (*env, *simMailer, *simSMS, *simPush) {
	t.Helper()
	e := setup(t)
	e.publishRent()
	mail, sms, push := &simMailer{}, &simSMS{}, &simPush{}
	e.app.notifier = &notifier{mail: mail, sms: sms, push: push, vapidPub: "test-public-key", siteURL: "https://glassbox.example.org", smsMax: 2}
	return e, mail, sms, push
}

// fire records an event the way a handler does, in a transaction of its own.
func (e *env) fire(kind, id, event, dedupe string, params map[string]any) {
	e.t.Helper()
	if err := e.app.tx(context.Background(), func(tx pgx.Tx) error {
		return e.app.notify(context.Background(), tx, kind, id, event, params, dedupe)
	}); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) deliveries(where string) int {
	e.t.Helper()
	return e.count(`SELECT count(*) FROM notify_deliveries d JOIN notify_outbox o ON o.id=d.outbox_id WHERE ` + where)
}

func (m *simMailer) all() []simMail {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]simMail(nil), m.sent...)
}

// verifyAndPay takes an approved case through identity verification, a payout reservation and the payout being marked sent.
func (e *env) verifyAndPay(caseID, key string) {
	e.t.Helper()
	code, out := e.call("POST", "/v1/applications/"+caseID+"/verify-identity", staffH("stf_rev"), nil)
	e.expect(200, code, out, "verify identity")
	code, out = e.reserve(caseID, key, "simulated")
	e.expect(200, code, out, "reserve")
	code, out = e.call("POST", "/internal/payouts/"+out["payout_id"].(string)+"/complete", internalH, map[string]any{"status": "sent", "tx_ref": "TX-" + key})
	e.expect(200, code, out, "complete")
}

func (e *env) notifySet(hdr map[string]string, path string, body map[string]any) (int, map[string]any) {
	return e.call("POST", path, hdr, body)
}

func TestNothingIsSentUntilAPersonSwitchesAChannelOn(t *testing.T) {
	e, mail, sms, push := notifyEnv(t)
	e.fire(kindStaff, "stf_admin", "treasury_action", "a1", nil)
	e.fire(kindStaff, "stf_admin", "delegation_expiring", "a2", nil)
	if n := e.count(`SELECT count(*) FROM notify_deliveries`); n != 0 {
		t.Fatalf("%d deliveries were queued for someone who switched nothing on", n)
	}
	e.app.sendDeliveries(context.Background())
	if mail.count() != 0 || len(sms.Sent) != 0 || len(push.Sent) != 0 {
		t.Fatal("something was sent to a person who asked for nothing")
	}
	// The settings say what can be used, and that none of it is on.
	code, out := e.call("GET", "/v1/me/notify", staffH("stf_admin"), nil)
	e.expect(200, code, out, "get")
	ch := out["channels"].(map[string]any)
	for _, name := range notifyChannels {
		c := ch[name].(map[string]any)
		if c["available"] != true || c["on"] != false {
			t.Fatalf("%s: %v", name, c)
		}
	}
}

func TestAStaffMemberChoosesChannelsAndEvents(t *testing.T) {
	e, mail, sms, _ := notifyEnv(t)
	h := staffH("stf_admin")

	// A channel needs somewhere to send before it can be switched on.
	if code, _ := e.notifySet(h, "/v1/me/notify", map[string]any{"channels": map[string]any{"email": true}}); code != 409 {
		t.Fatalf("email on with no address: %d", code)
	}
	if code, _ := e.notifySet(h, "/v1/me/notify", map[string]any{"phone": "0700 000 000"}); code != 400 {
		t.Fatalf("a phone number not in international form: %d", code)
	}
	if code, _ := e.notifySet(h, "/v1/me/notify", map[string]any{"email": "not an address"}); code != 400 {
		t.Fatalf("a bad address: %d", code)
	}
	code, out := e.notifySet(h, "/v1/me/notify", map[string]any{"email": "admin@example.org", "phone": "+254711111111", "channels": map[string]any{"email": true, "sms": true}})
	e.expect(200, code, out, "set")
	ch := out["channels"].(map[string]any)
	if ch["email"].(map[string]any)["on"] != true || ch["email"].(map[string]any)["contact"] != "a•••@example.org" || ch["sms"].(map[string]any)["on"] != true {
		t.Fatalf("state %v", ch)
	}

	e.fire(kindStaff, "stf_admin", "treasury_action", "t1", nil)
	e.app.sendDeliveries(context.Background())
	if mail.count() != 1 || len(sms.Sent) != 1 {
		t.Fatalf("one event on two channels: %d mails, %d texts", mail.count(), len(sms.Sent))
	}
	m := mail.last()
	if m.To != "admin@example.org" || m.Subject != "A treasury action needs approval" || !strings.Contains(m.Body, "https://glassbox.example.org/charity") {
		t.Fatalf("email %+v", m)
	}
	if !strings.HasPrefix(sms.Sent[0].Text, "Glassbox: ") || sms.Sent[0].To != "+254711111111" {
		t.Fatalf("text %+v", sms.Sent[0])
	}

	// Switch one channel off: the same kind of event now goes on the other only.
	code, out = e.notifySet(h, "/v1/me/notify", map[string]any{"channels": map[string]any{"sms": false}})
	e.expect(200, code, out, "sms off")
	e.fire(kindStaff, "stf_admin", "treasury_action", "t2", nil)
	e.app.sendDeliveries(context.Background())
	if mail.count() != 2 || len(sms.Sent) != 1 {
		t.Fatalf("after the text switch went off: %d mails, %d texts", mail.count(), len(sms.Sent))
	}

	// Switch one event off inside a channel that stays on.
	code, out = e.notifySet(h, "/v1/me/notify", map[string]any{"events": map[string]any{"treasury_action": false}})
	e.expect(200, code, out, "event off")
	e.fire(kindStaff, "stf_admin", "treasury_action", "t3", nil)
	e.fire(kindStaff, "stf_admin", "delegation_expiring", "d1", nil)
	e.app.sendDeliveries(context.Background())
	if mail.count() != 3 || mail.last().Subject != "An agent's permission expires soon" {
		t.Fatalf("a switched-off event still arrived: %d mails, last %q", mail.count(), mail.last().Subject)
	}

	// The same event twice is one message.
	e.fire(kindStaff, "stf_admin", "delegation_expiring", "d1", nil)
	e.app.sendDeliveries(context.Background())
	if mail.count() != 3 {
		t.Fatal("a repeated event was sent again")
	}
}

func TestASwitchTurnedOffAfterTheEventStopsTheMessage(t *testing.T) {
	e, mail, _, _ := notifyEnv(t)
	h := staffH("stf_admin")
	code, out := e.notifySet(h, "/v1/me/notify", map[string]any{"email": "admin@example.org", "channels": map[string]any{"email": true}})
	e.expect(200, code, out, "set")
	e.fire(kindStaff, "stf_admin", "treasury_action", "x", nil)
	if e.deliveries(`d.status='pending'`) != 1 {
		t.Fatal("no delivery was queued")
	}
	code, out = e.notifySet(h, "/v1/me/notify", map[string]any{"channels": map[string]any{"email": false}})
	e.expect(200, code, out, "off")
	e.app.sendDeliveries(context.Background())
	if mail.count() != 0 || e.deliveries(`d.status='skipped'`) != 1 {
		t.Fatalf("%d mails; skipped %d", mail.count(), e.deliveries(`d.status='skipped'`))
	}
}

func TestWhatThePlatformHasNotSetUpCannotBeSwitchedOn(t *testing.T) {
	e, _, _, _ := notifyEnv(t)
	h := staffH("stf_admin")
	e.app.notifier.sms, e.app.notifier.push = nil, nil
	code, out := e.notifySet(h, "/v1/me/notify", map[string]any{"phone": "+254711111111", "channels": map[string]any{"sms": true}})
	if code != 409 {
		t.Fatalf("a text switch with no SMS sender: %d %v", code, out)
	}
	code, out = e.notifySet(h, "/v1/me/notify/push", map[string]any{"endpoint": "https://push.example.org/x", "keys": map[string]any{"p256dh": "k", "auth": "a"}})
	if code != 409 {
		t.Fatalf("push with no keys configured: %d %v", code, out)
	}
	_, out = e.call("GET", "/v1/me/notify", h, nil)
	ch := out["channels"].(map[string]any)
	if ch["sms"].(map[string]any)["available"] != false || ch["push"].(map[string]any)["available"] != false || ch["email"].(map[string]any)["available"] != true {
		t.Fatalf("availability %v", ch)
	}
	// The operator's switch for a whole channel overrides a person's own.
	t.Setenv("EMAIL_ENABLED", "0")
	code, out = e.notifySet(h, "/v1/me/notify", map[string]any{"email": "admin@example.org", "channels": map[string]any{"email": true}})
	if code != 409 {
		t.Fatalf("email switched on while the operator has it off: %d %v", code, out)
	}
}

func TestAnOperatorSwitchDoesNotStrandWhatWasAlreadyQueued(t *testing.T) {
	e, mail, _, _ := notifyEnv(t)
	h := staffH("stf_admin")
	code, out := e.notifySet(h, "/v1/me/notify", map[string]any{"email": "admin@example.org", "channels": map[string]any{"email": true}})
	e.expect(200, code, out, "set")
	e.fire(kindStaff, "stf_admin", "treasury_action", "q", nil)
	t.Setenv("EMAIL_ENABLED", "off")
	e.app.sendDeliveries(context.Background())
	if mail.count() != 0 || e.deliveries(`d.status='skipped'`) != 1 {
		t.Fatalf("the channel was off at send time: %d mails", mail.count())
	}
}

func TestBrowserPushIsSentAndAGoneBrowserIsForgotten(t *testing.T) {
	e, _, _, push := notifyEnv(t)
	h := staffH("stf_admin")
	sub := map[string]any{"endpoint": "https://push.example.org/send/abc", "keys": map[string]any{"p256dh": "BKey", "auth": "auth1"}}
	if code, _ := e.notifySet(h, "/v1/me/notify/push", map[string]any{"endpoint": "http://insecure.example.org/x", "keys": map[string]any{"p256dh": "k", "auth": "a"}}); code != 400 {
		t.Fatalf("a non-https endpoint: %d", code)
	}
	code, out := e.notifySet(h, "/v1/me/notify/push", sub)
	e.expect(200, code, out, "subscribe")
	p := out["channels"].(map[string]any)["push"].(map[string]any)
	if p["on"] != true || p["devices"] != float64(1) || out["push_key"] != "test-public-key" {
		t.Fatalf("after subscribing: %v", out)
	}
	// The endpoint is a capability to send to that browser: it is sealed at rest.
	var raw []byte
	e.queryRow(`SELECT endpoint_enc FROM push_subscriptions LIMIT 1`, &raw)
	if strings.Contains(string(raw), "push.example.org") {
		t.Fatal("a push endpoint is stored in the clear")
	}

	e.fire(kindStaff, "stf_admin", "treasury_action", "p1", nil)
	e.app.sendDeliveries(context.Background())
	if len(push.Sent) != 1 || push.Sent[0].To.Endpoint != "https://push.example.org/send/abc" || push.Sent[0].To.Auth != "auth1" {
		t.Fatalf("push %+v", push.Sent)
	}
	for _, want := range []string{`"title":"A treasury action needs approval"`, `"url":"https://glassbox.example.org/charity"`} {
		if !strings.Contains(push.Sent[0].Payload, want) {
			t.Fatalf("payload %s lacks %s", push.Sent[0].Payload, want)
		}
	}

	// The browser unsubscribes behind our back: the next send learns it, and forgets the subscription.
	push.Gone = map[string]bool{"https://push.example.org/send/abc": true}
	e.fire(kindStaff, "stf_admin", "treasury_action", "p2", nil)
	e.app.sendDeliveries(context.Background())
	if e.count(`SELECT count(*) FROM push_subscriptions`) != 0 || e.deliveries(`d.status='skipped'`) != 1 {
		t.Fatal("a gone browser was kept")
	}

	// Removing a browser on purpose.
	code, out = e.notifySet(h, "/v1/me/notify/push", sub)
	e.expect(200, code, out, "subscribe again")
	code, out = e.notifySet(h, "/v1/me/notify/push/remove", map[string]any{"endpoint": "https://push.example.org/send/abc"})
	e.expect(200, code, out, "remove")
	if out["channels"].(map[string]any)["push"].(map[string]any)["devices"] != float64(0) {
		t.Fatalf("after removing: %v", out)
	}
}

func TestTextsAreCappedPerPersonPerDay(t *testing.T) {
	e, _, sms, _ := notifyEnv(t)
	h := staffH("stf_admin")
	code, out := e.notifySet(h, "/v1/me/notify", map[string]any{"phone": "+254711111111", "channels": map[string]any{"sms": true}})
	e.expect(200, code, out, "set")
	for i, d := range []string{"c1", "c2", "c3"} {
		e.fire(kindStaff, "stf_admin", "treasury_action", d, nil)
		e.app.sendDeliveries(context.Background())
		if want := min(i+1, 2); len(sms.Sent) != want {
			t.Fatalf("after %d events: %d texts (cap 2)", i+1, len(sms.Sent))
		}
	}
	if e.deliveries(`d.status='skipped'`) != 1 {
		t.Fatal("the text over the cap was not skipped")
	}
}

func TestAFailedSendIsRetriedThenGivenUp(t *testing.T) {
	e, _, sms, _ := notifyEnv(t)
	h := staffH("stf_admin")
	code, out := e.notifySet(h, "/v1/me/notify", map[string]any{"phone": "+254711111111", "channels": map[string]any{"sms": true}})
	e.expect(200, code, out, "set")
	sms.Fail = context.DeadlineExceeded
	e.fire(kindStaff, "stf_admin", "treasury_action", "f1", nil)
	for i := 0; i < notifyMaxAttempts; i++ {
		e.sql(`UPDATE notify_deliveries SET next_at=NULL`)
		e.app.sendDeliveries(context.Background())
	}
	if e.deliveries(`d.status='failed' AND d.attempts=5`) != 1 {
		t.Fatalf("status after %d failures", notifyMaxAttempts)
	}
	sms.Fail = nil
	e.app.sendDeliveries(context.Background())
	if len(sms.Sent) != 0 {
		t.Fatal("a given-up message was sent after all")
	}
}

func TestEventsAreForTheRolesThatNeedThem(t *testing.T) {
	e, _, _, _ := notifyEnv(t)
	_, out := e.call("GET", "/v1/me/notify", staffH("stf_rev"), nil)
	keys := map[string]bool{}
	for _, ev := range out["events"].([]any) {
		keys[ev.(map[string]any)["key"].(string)] = true
	}
	if !keys["case_review"] || !keys["appeal_opened"] || keys["treasury_action"] || keys["delegation_expiring"] {
		t.Fatalf("a reviewer's events %v", keys)
	}
	if code, _ := e.notifySet(staffH("stf_rev"), "/v1/me/notify", map[string]any{"events": map[string]any{"treasury_action": false}}); code != 400 {
		t.Fatalf("switching an event that is not for this role: %d", code)
	}
	// A reviewer is not told about what only admins handle, even if they somehow had a switch on.
	e.notifySet(staffH("stf_rev"), "/v1/me/notify", map[string]any{"email": "rev@example.org", "channels": map[string]any{"email": true}})
	if err := e.app.tx(context.Background(), func(tx pgx.Tx) error {
		return e.app.notifyStaff(context.Background(), tx, rolesAdmin, "treasury_action", nil, "r1")
	}); err != nil {
		t.Fatal(err)
	}
	if e.deliveries(`o.subject_id='stf_rev'`) != 0 {
		t.Fatal("a reviewer was told about an admin-only event")
	}
}

func TestSettingsBelongToTheirOwner(t *testing.T) {
	e, _, _, _ := notifyEnv(t)
	if code, _ := e.call("GET", "/v1/me/notify", nil, nil); code != 401 {
		t.Fatalf("staff settings with no sign-in: %d", code)
	}
	caseID, hdr, _ := e.apply(facts(100, 1, 120))
	if code, _ := e.call("GET", "/v1/applications/"+caseID+"/notify", map[string]string{"X-Access-Token": "wrong"}, nil); code != 401 {
		t.Fatalf("an applicant's settings with a wrong token: %d", code)
	}
	if code, out := e.call("GET", "/v1/applications/"+caseID+"/notify", hdr, nil); code != 200 || out["kind"] != "applicant" {
		t.Fatalf("with the right one: %d %v", code, out)
	}
}

func TestAnApplicantIsToldAboutTheirPaymentOnlyIfTheyWantIt(t *testing.T) {
	e, _, sms, push := notifyEnv(t)
	e.app.notifier.smsMax = 10 // this applicant is told three times in a row; the cap has its own test
	e.donateUSD(500)

	// A first case where the applicant gave a phone number (which switches texts on, as the Apply form says) and then turned everything off.
	caseID, hdr0, _ := e.apply(facts(100, 1, 120))
	code0, out0 := e.call("POST", "/v1/applications/"+caseID+"/notify", hdr0, map[string]any{"channels": map[string]any{"sms": false}})
	e.expect(200, code0, out0, "texts off")
	e.verifyAndPay(caseID, "k1")
	e.app.sendDeliveries(context.Background())
	// The decision text was queued when texts were still on; turning them off afterwards stopped it, which is the point.
	if len(sms.Sent)+len(push.Sent) != 0 || e.deliveries(`d.status='sent'`) != 0 || e.deliveries(`d.status='skipped'`) == 0 {
		t.Fatal("an applicant who turned everything off was messaged")
	}

	// A second one who switches texts and browser push on before the payment.
	caseID, hdr, _ := e.apply(facts(100, 1, 80))
	code, out := e.call("POST", "/v1/applications/"+caseID+"/notify", hdr, map[string]any{"channels": map[string]any{"sms": true}})
	e.expect(200, code, out, "texts on")
	code, out = e.call("POST", "/v1/applications/"+caseID+"/notify/push", hdr, map[string]any{"endpoint": "https://push.example.org/app", "keys": map[string]any{"p256dh": "k", "auth": "a"}})
	e.expect(200, code, out, "push on")
	e.verifyAndPay(caseID, "k2")
	e.app.sendDeliveries(context.Background())
	// The decision (queued at apply time, while texts were on), staff verifying the identity, and the payment going out. Push was only allowed
	// after the decision, so it gets the last two.
	if len(sms.Sent) != 3 || len(push.Sent) != 2 {
		t.Fatalf("%d texts, %d pushes", len(sms.Sent), len(push.Sent))
	}
	if !strings.Contains(sms.Sent[0].Text, "decision was made") || !strings.Contains(sms.Sent[1].Text, "verified your identity") {
		t.Fatalf("first texts: %q, %q", sms.Sent[0].Text, sms.Sent[1].Text)
	}
	text := sms.Sent[2].Text
	if !strings.Contains(text, "$80.00") || strings.Contains(text, caseID) || strings.Contains(text, "Test Person") || strings.Contains(text, "TX-") {
		t.Fatalf("the payment text: %q", text)
	}
	// An applicant's phone number is not editable here.
	if code, _ := e.call("POST", "/v1/applications/"+caseID+"/notify", hdr, map[string]any{"phone": "+254722222222"}); code != 409 {
		t.Fatalf("changing an applicant's phone: %d", code)
	}
}

func TestStaffAreToldWhenACaseNeedsAPersonAndWhenADecisionIsAppealed(t *testing.T) {
	e, mail, _, _ := notifyEnv(t)
	for _, id := range []string{"stf_rev", "stf_lead", "stf_admin"} {
		code, out := e.notifySet(staffH(id), "/v1/me/notify", map[string]any{"email": id + "@example.org", "channels": map[string]any{"email": true}})
		e.expect(200, code, out, "set "+id)
	}
	// Above the review threshold ($200) a decision waits for a person.
	e.apply(facts(100, 1, 240))
	e.app.sendDeliveries(context.Background())
	got := map[string]bool{}
	for _, m := range mail.all() {
		if m.Subject == "A case needs review" {
			got[m.To] = true
		}
	}
	if len(got) != 3 {
		t.Fatalf("the reviewers told: %v", got)
	}

	// A declined decision that is appealed goes to the reviewers too.
	caseID, hdr, _ := e.apply(facts(900, 1, 120))
	code, out := e.call("POST", "/v1/applications/"+caseID+"/appeal", hdr, map[string]any{"reason": "my income dropped"})
	e.expect(201, code, out, "appeal")
	e.app.sendDeliveries(context.Background())
	n := 0
	for _, m := range mail.all() {
		if m.Subject == "A decision was appealed" {
			n++
			if strings.Contains(m.Body, caseID) {
				t.Fatal("the appeal notice names the case")
			}
		}
	}
	if n != 3 {
		t.Fatalf("%d appeal notices (want 3)", n)
	}
}

func TestADonorsTextAndPushMirrorTheirGiftNoticesAndEmailIsNotDoubled(t *testing.T) {
	e, node, mail := donorEnv(t)
	e.app.donors.siteURL = "https://glassbox.example.org"
	sms, push := &simSMS{}, &simPush{}
	e.app.notifier = &notifier{mail: mail, sms: sms, push: push, vapidPub: "k", siteURL: "https://glassbox.example.org", smsMax: 5}
	if code, _ := e.call("GET", "/v1/donor/notify", nil, nil); code != 401 {
		t.Fatalf("donor settings with no session: %d", code)
	}
	d := e.donorSignUp("Ada")
	node.credit(e.donorAddress(d.session), 2_100_000_000)
	e.verifiedEmail(d.session, "ada@example.org", mail)

	// Email for the receipt stays the notice worker's, switched by "receipt"; the engine adds text and push for the same event.
	code, out := e.setNotices(d.session, map[string]any{"receipt": true})
	e.expect(200, code, out, "receipt notice on")
	code, out = e.call("POST", "/v1/donor/notify", dH(d.session), map[string]any{"phone": "+254733333333", "email": "x@example.org"})
	if code != 409 {
		t.Fatalf("setting a donor's email through the notification settings: %d %v", code, out)
	}
	code, out = e.call("POST", "/v1/donor/notify", dH(d.session), map[string]any{"phone": "+254733333333", "channels": map[string]any{"sms": true, "email": true}})
	e.expect(200, code, out, "texts and email on")

	code, paid := e.donorPay(d.session, d.auth, "emergency-rent", 200)
	e.expect(201, code, paid, "pay")
	before := mail.count()
	e.app.sendDeliveries(context.Background())
	if len(sms.Sent) != 1 || !strings.Contains(sms.Sent[0].Text, "$200.00") || mail.count() != before {
		t.Fatalf("%d texts, %d extra mails from the engine", len(sms.Sent), mail.count()-before)
	}
	e.sendNotices()
	if mail.count() != before+1 || mail.last().Subject != "Your Glassbox gift receipt" {
		t.Fatalf("the receipt email: %d mails, last %q", mail.count()-before, mail.last().Subject)
	}
	// Removing the number switches texts off.
	code, out = e.call("POST", "/v1/donor/notify", dH(d.session), map[string]any{"phone": ""})
	e.expect(200, code, out, "remove phone")
	if out["channels"].(map[string]any)["sms"].(map[string]any)["on"] != false {
		t.Fatalf("texts stayed on with no number: %v", out)
	}
}
