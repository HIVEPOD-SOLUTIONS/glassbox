package main

import (
	"fmt"
	"math/big"
	"strings"
	"testing"
	"time"
)

func newTestRamp(a *App) *ramp {
	return &ramp{
		mode: "float", partner: simPartner{a}, sandbox: true, maxAge: 48 * time.Hour, buyBps: 100, sellBps: 100,
		minCents: 100, maxCents: 10000, donorDayCents: 30000, globalDayCents: 300000,
		rates: map[string]rampRate{"KES": {rate: big.NewRat(1295, 10), text: "129.5", asOf: time.Now().Add(-time.Hour)}},
	}
}

// rampSetup is the donor stack with a float-mode ramp, a funded reserve wallet, and an opening float of 5,000.00 KES.
func rampSetup(t *testing.T) (e *env, node *giftNode, mail *simMailer, reserve string) {
	t.Helper()
	e, node, mail = donorEnv(t)
	e.app.ramp = newTestRamp(e.app)
	oldL := rampLimit
	rampLimit = newRateLimiter(100000, time.Hour)
	t.Cleanup(func() { rampLimit = oldL })
	code, out := e.call("POST", "/v1/ramp/reserve", staffH("stf_admin"), nil)
	e.expect(201, code, out, "make the reserve")
	reserve = out["address"].(string)
	node.credit(reserve, 5_000_000_000)
	code, out = e.call("POST", "/v1/ramp/float", staffH("stf_admin"), map[string]any{"currency": "KES", "delta_minor": 500000, "reason": "opening float"})
	e.expect(200, code, out, "opening float")
	return
}

func (e *env) topup(sess string, usd float64, phone string) (int, map[string]any) {
	return e.call("POST", "/v1/donor/ramp/topup", dH(sess), map[string]any{"usd": usd, "currency": "KES", "phone": phone})
}

func (e *env) approve(sess, id string) (int, map[string]any) {
	return e.call("POST", "/v1/donor/ramp/orders/"+id+"/simulate", dH(sess), nil)
}

func (e *env) cashout(sess string, a *softAuth, usd float64, phone string) (int, map[string]any) {
	e.t.Helper()
	code, out := e.call("POST", "/v1/donor/ramp/cashout/begin", dH(sess), map[string]any{"usd": usd, "currency": "KES", "phone": phone})
	if code != 200 {
		return code, out
	}
	return e.call("POST", "/v1/donor/ramp/cashout/finish", dH(sess), map[string]any{"challenge_id": out["challenge_id"], "credential": a.get(e.t, out["options"].(map[string]any))})
}

func (e *env) bal(addr string, node *giftNode) int64 {
	node.mu.Lock()
	defer node.mu.Unlock()
	if node.balances[addr] == nil {
		return 0
	}
	return node.balances[addr].Int64()
}

func (e *env) floatKES() int64 {
	var b int64
	e.queryRow(`SELECT balance_minor FROM ramp_float WHERE currency='KES'`, &b)
	return b
}

func TestQuotesRoundInTheCharitysFavourAndRefuseWhatIsStale(t *testing.T) {
	r := newTestRamp(&App{})
	per := big.NewInt(10000)
	now := time.Now()
	for _, c := range []struct {
		kind  string
		cents int64
		want  int64
	}{
		{"topup", 1000, 130795},   // $10 x 129.5 = 1,295.00 KES, plus 1% = 1,307.95
		{"cashout", 1000, 128205}, // minus 1% = 1,282.05
		{"topup", 107, 13996},     // 13,856.5 minor x 1.01 = 13,995.065: up
		{"cashout", 107, 13717},   // 13,856.5 minor x 0.99 = 13,717.935: down
	} {
		q, err := r.quote(c.kind, c.cents, "kes", per, now)
		if err != nil || q.LocalMin != c.want || q.Units.String() != new(big.Int).Mul(big.NewInt(c.cents), per).String() {
			t.Errorf("%s %d: %+v %v, want %d", c.kind, c.cents, q, err, c.want)
		}
	}
	// the charity never pays more or takes less than the exact amount: a top-up's local amount is at least exact, a cash-out's at most
	for cents := int64(100); cents < 140; cents++ {
		up, _ := r.quote("topup", cents, "KES", per, now)
		down, _ := r.quote("cashout", cents, "KES", per, now)
		exact := new(big.Rat).Mul(big.NewRat(cents, 100), big.NewRat(1295, 10))
		exact.Mul(exact, big.NewRat(100, 1))
		if new(big.Rat).SetInt64(up.LocalMin).Cmp(exact) < 0 || new(big.Rat).SetInt64(down.LocalMin).Cmp(exact) > 0 {
			t.Fatalf("%d cents: top-up %d, cash-out %d, exact %s", cents, up.LocalMin, down.LocalMin, exact.FloatString(3))
		}
	}
	for name, f := range map[string]func() error{
		"unknown currency":  func() error { _, err := r.quote("topup", 1000, "XYZ", per, now); return err },
		"below the minimum": func() error { _, err := r.quote("topup", 50, "KES", per, now); return err },
		"above the maximum": func() error { _, err := r.quote("topup", 10001, "KES", per, now); return err },
		"a stale rate":      func() error { _, err := r.quote("topup", 1000, "KES", per, now.Add(72*time.Hour)); return err },
	} {
		if f() == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// a currency with no minor digits
	r.rates["UGX"] = rampRate{rate: big.NewRat(3700, 1), text: "3700", asOf: now}
	if q, _ := r.quote("cashout", 1000, "UGX", per, now); q.LocalMin != 36630 { // $10 x 3,700 = 37,000, minus 1%
		t.Fatalf("UGX %+v", q)
	}
	if got := formatMinor(130795, "KES") + " " + formatMinor(36630, "UGX") + " " + formatMinor(5, "KES"); got != "1,307.95 36,630 0.05" {
		t.Fatalf("formatted %q", got)
	}
}

func TestATopUpIsPaidByMobileMoneyAndTheReserveSendsTheMEC(t *testing.T) {
	e, node, _, reserve := rampSetup(t)
	d := e.donorSignUp("Ada")
	wallet := e.donorAddress(d.session)

	code, out := e.topup(d.session, 10, "+254 700-000-001")
	e.expect(201, code, out, "topup")
	id := out["id"].(string)
	if out["status"] != "awaiting_payment" || out["local_amount"] != "1,307.95" || out["usd"] != "10.00" || out["sandbox"] != true || out["can_simulate"] != true || out["phone_last4"] != "0001" {
		t.Fatalf("order %v", out)
	}
	// Nothing has moved until the phone approves: no MEC, no float.
	if e.bal(wallet, node) != 0 || e.floatKES() != 500000 || node.sent != 0 {
		t.Fatalf("money moved before approval: wallet %d, float %d, sends %d", e.bal(wallet, node), e.floatKES(), node.sent)
	}
	before := e.bal(reserve, node)
	code, out = e.approve(d.session, id)
	e.expect(200, code, out, "approve")
	if out["status"] != "completed" {
		t.Fatalf("after approval: %v", out)
	}
	if e.bal(wallet, node) != 10_000_000 || e.bal(reserve, node) != before-10_010_000 || e.floatKES() != 500000+130795 || node.sent != 1 {
		t.Fatalf("wallet %d, reserve %d (was %d), float %d, sends %d", e.bal(wallet, node), e.bal(reserve, node), before, e.floatKES(), node.sent)
	}
	// The MEC went to this donor's wallet from the reserve, as a plain transfer.
	for _, x := range node.txs {
		if x.sender != reserve || x.to != wallet || x.amount != "10000000" || x.denom != "umec" {
			t.Fatalf("transfer %+v", x)
		}
	}
	// The phone number is not in the answer, the events or the table in the clear.
	body := ""
	for _, ev := range out["events"].([]any) {
		body += ev.(map[string]any)["detail"].(string)
	}
	if strings.Contains(body, "700000001") || strings.Contains(strings.ToLower(body), "254") {
		t.Fatalf("a phone number is in the events: %s", body)
	}
	var enc []byte
	e.queryRow(`SELECT phone_enc FROM ramp_orders WHERE id='`+id+`'`, &enc)
	if len(enc) == 0 || strings.Contains(string(enc), "700000001") {
		t.Fatal("the phone number is stored in the clear")
	}
	// The wallet shows the new balance, and the donor can now give from it.
	if w := e.donorMe(d.session)["wallet"].(map[string]any); w["balance_units"] != "10000000" {
		t.Fatalf("wallet %v", w)
	}
	// A second look at a finished order changes nothing.
	e.call("GET", "/v1/donor/ramp/orders/"+id, dH(d.session), nil)
	if node.sent != 1 || e.floatKES() != 500000+130795 {
		t.Fatalf("a finished order moved again: sends %d, float %d", node.sent, e.floatKES())
	}
}

func TestATopUpTheDonorDoesNotApproveOrIsDeclinedTakesNothing(t *testing.T) {
	e, node, _, _ := rampSetup(t)
	d := e.donorSignUp("Ada")
	wallet := e.donorAddress(d.session)

	// declined on the phone (a number ending 0000 is the sandbox's "insufficient funds")
	_, out := e.topup(d.session, 10, "+254700000000")
	code, out := e.approve(d.session, out["id"].(string))
	e.expect(200, code, out, "decline")
	if out["status"] != "failed" || e.floatKES() != 500000 || e.bal(wallet, node) != 0 || node.sent != 0 {
		t.Fatalf("declined: %v float %d", out, e.floatKES())
	}
	// never approved: it expires
	_, out = e.topup(d.session, 10, "+254700000001")
	id := out["id"].(string)
	e.sql(`UPDATE ramp_orders SET expires_at = now() - interval '1 minute' WHERE id='` + id + `'`)
	code, out = e.call("GET", "/v1/donor/ramp/orders/"+id, dH(d.session), nil)
	e.expect(200, code, out, "poll")
	if out["status"] != "expired" || e.floatKES() != 500000 || node.sent != 0 {
		t.Fatalf("expired: %v", out)
	}
	// an approval that comes after it expired does nothing
	if code, _ := e.approve(d.session, id); code != 409 {
		t.Fatalf("approving an expired order: %d", code)
	}
}

func TestATopUpWaitsForAReserveThatRanLowAndNeverSendsTwice(t *testing.T) {
	e, node, _, reserve := rampSetup(t)
	d := e.donorSignUp("Ada")
	wallet := e.donorAddress(d.session)

	// A reserve with too little is refused before the donor pays anything.
	node.mu.Lock()
	node.balances[reserve] = big.NewInt(5_000_000)
	node.mu.Unlock()
	if code, out := e.topup(d.session, 10, "+254700000001"); code != 503 {
		t.Fatalf("a reserve that cannot cover it: %d %v", code, out)
	}
	node.credit(reserve, 20_000_000)
	_, out := e.topup(d.session, 10, "+254700000001")
	id := out["id"].(string)

	// It runs dry between the order and the approval: the order is collected and waits, and says why.
	node.mu.Lock()
	node.balances[reserve] = big.NewInt(1)
	node.mu.Unlock()
	code, out := e.approve(d.session, id)
	e.expect(200, code, out, "approve")
	if out["status"] != "collected" || e.floatKES() != 500000+130795 || node.sent != 0 {
		t.Fatalf("while waiting: %v", out)
	}
	evs := fmt.Sprint(out["events"])
	if !strings.Contains(evs, "reserve is low") {
		t.Fatalf("the donor is not told: %s", evs)
	}
	// Topped up, it goes through once.
	node.credit(reserve, 20_000_000)
	_, out = e.call("GET", "/v1/donor/ramp/orders/"+id, dH(d.session), nil)
	if out["status"] != "completed" || node.sent != 1 || e.bal(wallet, node) != 10_000_000 {
		t.Fatalf("after the top-up: %v sends %d", out, node.sent)
	}
}

func TestAStoppedSendIsFoundOnTheChainAndNotRepeated(t *testing.T) {
	e, node, reserve, _ := func() (*env, *giftNode, string, string) {
		e, n, _, r := rampSetup(t)
		return e, n, r, ""
	}()
	d := e.donorSignUp("Ada")
	wallet := e.donorAddress(d.session)
	_, out := e.topup(d.session, 10, "+254700000001")
	id := out["id"].(string)
	e.approve(d.session, id)
	if node.sent != 1 || e.bal(wallet, node) != 10_000_000 {
		t.Fatalf("setup: sends %d", node.sent)
	}
	// The process stops after the transfer landed but before it was recorded: the order is back at "collected" with an attempt counted.
	e.sql(`UPDATE ramp_orders SET status='collected', reserve_tx=NULL, attempts=1 WHERE id='` + id + `'`)
	e.call("GET", "/v1/donor/ramp/orders/"+id, dH(d.session), nil)
	var status string
	e.queryRow(`SELECT status FROM ramp_orders WHERE id='`+id+`'`, &status)
	if status != "completed" || node.sent != 1 || e.bal(wallet, node) != 10_000_000 {
		t.Fatalf("a second send was made: %s, sends %d, wallet %d", status, node.sent, e.bal(wallet, node))
	}
	_ = reserve

	// A transfer to another donor, or of another amount, is never mistaken for it.
	other := e.donorSignUp("Bo")
	_, out = e.topup(other.session, 10, "+254700000001")
	oid := out["id"].(string)
	e.approve(other.session, oid)
	if node.sent != 2 {
		t.Fatalf("the second donor's top-up: sends %d", node.sent)
	}
	var n int
	e.queryRow(`SELECT count(DISTINCT reserve_tx) FROM ramp_orders`, &n)
	if n != 2 {
		t.Fatalf("two orders share a transfer: %d", n)
	}
}

func TestASlowChainDoesNotMakeASecondSend(t *testing.T) {
	e, node, _, reserve := rampSetup(t)
	d := e.donorSignUp("Ada")
	wallet := e.donorAddress(d.session)
	_, out := e.topup(d.session, 10, "+254700000001")
	id := out["id"].(string)

	node.hold = true // the node takes the transaction but shows no block yet
	code, out := e.approve(d.session, id)
	e.expect(200, code, out, "approve")
	if out["status"] != "collected" || node.sent != 1 {
		t.Fatalf("while slow: %v sends %d", out["status"], node.sent)
	}
	for i := 0; i < 3; i++ {
		e.call("GET", "/v1/donor/ramp/orders/"+id, dH(d.session), nil)
	}
	if node.sent != 1 {
		t.Fatalf("a slow chain made %d sends", node.sent)
	}
	// The chain catches up.
	var hash string
	e.queryRow(`SELECT reserve_tx FROM ramp_orders WHERE id='`+id+`'`, &hash)
	node.mu.Lock()
	node.hold = false
	node.txs[hash] = giftTx{hash: hash, sender: reserve, to: wallet, denom: "umec", amount: "10000000"}
	node.order = append(node.order, hash)
	node.mu.Unlock()
	_, out = e.call("GET", "/v1/donor/ramp/orders/"+id, dH(d.session), nil)
	if out["status"] != "completed" || node.sent != 1 {
		t.Fatalf("after: %v sends %d", out["status"], node.sent)
	}
}

func TestACashOutSendsMEConeWayAndPaysMobileMoneyTheOther(t *testing.T) {
	e, node, _, reserve := rampSetup(t)
	d := e.donorSignUp("Ada")
	wallet := e.donorAddress(d.session)
	node.credit(wallet, 20_000_000)

	code, out := e.cashout(d.session, d.auth, 10, "+254700000002")
	e.expect(201, code, out, "cashout")
	if out["status"] != "completed" || out["local_amount"] != "1,282.05" || out["usd"] != "10.00" || out["kind"] != "cashout" {
		t.Fatalf("order %v", out)
	}
	// The wallet paid the MEC and the fee to the reserve; the float paid the mobile money.
	if e.bal(wallet, node) != 20_000_000-10_000_000-10_000 || e.bal(reserve, node) != 5_000_000_000+10_000_000 || e.floatKES() != 500000-128205 {
		t.Fatalf("wallet %d, reserve %d, float %d", e.bal(wallet, node), e.bal(reserve, node), e.floatKES())
	}
	for _, x := range node.txs {
		if x.sender != wallet || x.to != reserve || x.amount != "10000000" {
			t.Fatalf("transfer %+v", x)
		}
	}
	// The sandbox partner was asked to pay this order once.
	if n := e.count(`SELECT count(*) FROM ramp_sim_requests WHERE kind='disburse' AND state='paid'`); n != 1 {
		t.Fatalf("%d disbursements", n)
	}
	// The same approval cannot be used again.
	node.credit(wallet, 20_000_000)
	_, begin := e.call("POST", "/v1/donor/ramp/cashout/begin", dH(d.session), map[string]any{"usd": 10, "currency": "KES", "phone": "+254700000002"})
	answer := d.auth.get(t, begin["options"].(map[string]any))
	body := map[string]any{"challenge_id": begin["challenge_id"], "credential": answer}
	if code, _ := e.call("POST", "/v1/donor/ramp/cashout/finish", dH(d.session), body); code != 201 {
		t.Fatalf("second cash-out: %d", code)
	}
	if code, _ := e.call("POST", "/v1/donor/ramp/cashout/finish", dH(d.session), body); code != 400 {
		t.Fatalf("replayed approval: %d", code)
	}
	if node.sent != 2 {
		t.Fatalf("%d transfers for two approvals", node.sent)
	}
}

func TestACashOutThePartnerCannotPayIsRefundedAndTheFloatRestored(t *testing.T) {
	e, node, _, reserve := rampSetup(t)
	d := e.donorSignUp("Ada")
	wallet := e.donorAddress(d.session)
	node.credit(wallet, 20_000_000)
	reserveBefore := e.bal(reserve, node)

	code, out := e.cashout(d.session, d.auth, 10, "+254700009999") // the sandbox cannot pay a number ending 9999
	e.expect(201, code, out, "cashout")
	if out["status"] != "refunded" {
		t.Fatalf("order %v", out)
	}
	// The donor is out only the two network fees; the reserve is where it was less its refund fee; the float is untouched.
	if e.bal(wallet, node) != 20_000_000-10_000 || e.floatKES() != 500000 || e.bal(reserve, node) != reserveBefore-10_000 {
		t.Fatalf("wallet %d, reserve %d (was %d), float %d", e.bal(wallet, node), e.bal(reserve, node), reserveBefore, e.floatKES())
	}
	if n := e.count(`SELECT count(*) FROM ramp_float_log WHERE reason LIKE 'cash-out%'`); n != 2 {
		t.Fatalf("the float log should show the commitment and its reversal: %d entries", n)
	}
}

func TestACashOutIsRefusedBeforeAnyApprovalWhenItCannotBePaid(t *testing.T) {
	e, node, _, _ := rampSetup(t)
	d := e.donorSignUp("Ada")
	wallet := e.donorAddress(d.session)
	node.credit(wallet, 20_000_000)
	begin := func(sess string, usd float64, cur, phone string) int {
		code, _ := e.call("POST", "/v1/donor/ramp/cashout/begin", dH(sess), map[string]any{"usd": usd, "currency": cur, "phone": phone})
		return code
	}
	for name, c := range map[string]struct {
		code int
		got  int
	}{
		"not a phone number":   {400, begin(d.session, 10, "KES", "0700000002")},
		"unknown currency":     {400, begin(d.session, 10, "XYZ", "+254700000002")},
		"below the minimum":    {400, begin(d.session, 0.5, "KES", "+254700000002")},
		"above the maximum":    {400, begin(d.session, 101, "KES", "+254700000002")},
		"part of a cent":       {400, begin(d.session, 10.001, "KES", "+254700000002")},
		"more than the wallet": {409, begin(d.session, 100, "KES", "+254700000002")},
		"more than the float": {409, func() int {
			e.sql(`UPDATE ramp_float SET balance_minor=1000`)
			return begin(d.session, 10, "KES", "+254700000002")
		}()},
	} {
		if c.got != c.code {
			t.Errorf("%s: %d, want %d", name, c.got, c.code)
		}
	}
	if node.sent != 0 || e.count(`SELECT count(*) FROM ramp_orders`) != 0 {
		t.Fatal("a refused cash-out left something behind")
	}
	// A rate that has gone stale refuses new orders.
	e.sql(`UPDATE ramp_float SET balance_minor=500000`)
	e.app.ramp.rates["KES"] = rampRate{rate: big.NewRat(1295, 10), text: "129.5", asOf: time.Now().Add(-100 * time.Hour)}
	if c := begin(d.session, 10, "KES", "+254700000002"); c != 503 {
		t.Fatalf("a stale rate: %d", c)
	}
	e.app.ramp.rates["KES"] = rampRate{rate: big.NewRat(1295, 10), text: "129.5", asOf: time.Now().Add(-time.Hour)}

	// Someone else's passkey, or an account with none, cannot approve.
	other := e.donorSignUp("Bo")
	node.credit(e.donorAddress(other.session), 20_000_000)
	_, b := e.call("POST", "/v1/donor/ramp/cashout/begin", dH(d.session), map[string]any{"usd": 10, "currency": "KES", "phone": "+254700000002"})
	if code, _ := e.call("POST", "/v1/donor/ramp/cashout/finish", dH(d.session), map[string]any{"challenge_id": b["challenge_id"], "credential": other.auth.get(t, b["options"].(map[string]any))}); code != 401 {
		t.Fatalf("a stranger's passkey: %d", code)
	}
	_, b = e.call("POST", "/v1/donor/ramp/cashout/begin", dH(d.session), map[string]any{"usd": 10, "currency": "KES", "phone": "+254700000002"})
	if code, _ := e.call("POST", "/v1/donor/ramp/cashout/finish", dH(other.session), map[string]any{"challenge_id": b["challenge_id"], "credential": d.auth.get(t, b["options"].(map[string]any))}); code != 400 {
		t.Fatalf("a borrowed challenge: %d", code)
	}
	e.app.donors.mailer = &simMailer{}
	e.call("POST", "/v1/programs/emergency-rent/donor-settings", staffH("stf_admin"), map[string]any{"email_otp": true})
	code, out := e.call("POST", "/v1/donor/email/signup/start", nil, map[string]any{"email": "eve@example.org", "display_name": "Eve"})
	e.expect(202, code, out, "email sign-up")
	code, out = e.call("POST", "/v1/donor/email/signup/finish", nil, map[string]any{"email": "eve@example.org", "code": lastCode(t, e.app.donors.mailer.(*simMailer))})
	e.expect(201, code, out, "email account")
	evesess := out["session"].(string)
	node.credit(e.donorAddress(evesess), 20_000_000)
	if c := begin(evesess, 10, "KES", "+254700000002"); c != 403 {
		t.Fatalf("an account with no passkey: %d", c)
	}
	if node.sent != 0 {
		t.Fatalf("%d sends", node.sent)
	}
}

func TestRampLimitsAndAnotherDonorsOrders(t *testing.T) {
	e, node, _, _ := rampSetup(t)
	e.app.ramp.donorDayCents = 15000
	d := e.donorSignUp("Ada")
	other := e.donorSignUp("Bo")
	_ = node

	code, out := e.topup(d.session, 100, "+254700000001")
	e.expect(201, code, out, "first")
	id := out["id"].(string)
	if code, _ := e.topup(d.session, 100, "+254700000001"); code != 409 {
		t.Fatalf("past the donor's daily limit: %d", code)
	}
	e.app.ramp.globalDayCents = 15000
	if code, _ := e.topup(other.session, 60, "+254700000001"); code != 409 {
		t.Fatalf("past the charity's daily limit: %d", code)
	}
	// Nobody else can see or approve an order.
	if code, _ := e.call("GET", "/v1/donor/ramp/orders/"+id, dH(other.session), nil); code != 404 {
		t.Fatalf("another donor read the order: %d", code)
	}
	if code, _ := e.approve(other.session, id); code != 404 {
		t.Fatalf("another donor approved the order: %d", code)
	}
	if _, list := e.call("GET", "/v1/donor/ramp/orders", dH(other.session), nil); list != nil {
		// the list endpoint answers an array, which the helper cannot decode into a map: no orders belong to this donor
		t.Fatalf("%v", list)
	}
	if got := e.list("/v1/donor/ramp/orders", dH(other.session)); len(got) != 0 {
		t.Fatalf("another donor's orders listed: %v", got)
	}
	if got := e.list("/v1/donor/ramp/orders", dH(d.session)); len(got) != 1 {
		t.Fatalf("own orders: %v", got)
	}
	// A failed or expired order does not count against the limit.
	e.sql(`UPDATE ramp_orders SET status='expired'`)
	if code, _ := e.topup(d.session, 100, "+254700000001"); code != 201 {
		t.Fatalf("after expiry: %d", code)
	}
}

func TestAdminSetsUpTheReserveAndTheFloat(t *testing.T) {
	e, _, _, reserve := rampSetup(t)
	admin := staffH("stf_admin")
	// only an admin; only once
	if code, _ := e.call("POST", "/v1/ramp/reserve", staffH("stf_rev"), nil); code != 403 {
		t.Fatalf("a reviewer made a reserve: %d", code)
	}
	if code, _ := e.call("POST", "/v1/ramp/reserve", admin, nil); code != 409 {
		t.Fatalf("a second reserve: %d", code)
	}
	var sealed []byte
	e.queryRow(`SELECT sealed_key FROM ramp_reserve`, &sealed)
	if k, err := e.app.vault.Open(sealed, "ramp-reserve:charity_demo"); err != nil || len(k) != 32 {
		t.Fatalf("the reserve key is not sealed under its row: %v", err)
	}
	// the float: a reason is required, the change is logged with who made it, it cannot go below zero
	for name, body := range map[string]map[string]any{
		"no reason":        {"currency": "KES", "delta_minor": 100, "reason": ""},
		"zero":             {"currency": "KES", "delta_minor": 0, "reason": "nothing"},
		"unknown currency": {"currency": "XYZ", "delta_minor": 100, "reason": "bad"},
	} {
		if code, _ := e.call("POST", "/v1/ramp/float", admin, body); code != 400 {
			t.Errorf("%s: %d", name, code)
		}
	}
	if code, _ := e.call("POST", "/v1/ramp/float", admin, map[string]any{"currency": "KES", "delta_minor": -600000, "reason": "withdrawal too big"}); code != 409 {
		t.Fatalf("a float below zero: %d", code)
	}
	code, out := e.call("POST", "/v1/ramp/float", admin, map[string]any{"currency": "KES", "delta_minor": -100000, "reason": "moved to the bank"})
	e.expect(200, code, out, "withdraw")
	if out["balance"] != "4,000.00" {
		t.Fatalf("%v", out)
	}
	var who string
	e.queryRow(`SELECT staff_id FROM ramp_float_log WHERE reason='moved to the bank'`, &who)
	if who != "stf_admin" {
		t.Fatalf("logged as %q", who)
	}
	// status
	code, out = e.call("GET", "/v1/ramp", admin, nil)
	e.expect(200, code, out, "status")
	res := out["reserve"].(map[string]any)
	if res["address"] != reserve || res["balance_usd"] != "5000.00" || res["paused"] != false || out["sandbox"] != true {
		t.Fatalf("status %v", out)
	}
	// pause stops new orders and nothing else
	d := e.donorSignUp("Ada")
	e.call("POST", "/v1/ramp/pause", admin, map[string]any{"paused": true})
	if code, _ := e.topup(d.session, 10, "+254700000001"); code != 503 {
		t.Fatalf("an order while paused: %d", code)
	}
	e.call("POST", "/v1/ramp/pause", admin, map[string]any{"paused": false})
	if code, _ := e.topup(d.session, 10, "+254700000001"); code != 201 {
		t.Fatalf("an order after resuming: %d", code)
	}
}

func TestProviderModeSendsTheDonorToTheProviderWithTheirWalletAddress(t *testing.T) {
	e, _, _ := donorEnv(t)
	e.app.ramp = &ramp{mode: "provider", checkoutURL: "https://ramp.example/buy?address={address}&usd={usd}&currency={currency}", sellURL: "https://ramp.example/sell"}
	d := e.donorSignUp("Ada")
	wallet := e.donorAddress(d.session)
	code, out := e.call("POST", "/v1/donor/ramp/topup", dH(d.session), map[string]any{"usd": 25, "currency": "kes"})
	e.expect(200, code, out, "provider link")
	if out["checkout_url"] != "https://ramp.example/buy?address="+wallet+"&usd=25.00&currency=KES" || out["mode"] != "provider" {
		t.Fatalf("link %v", out)
	}
	if e.count(`SELECT count(*) FROM ramp_orders`) != 0 {
		t.Fatal("provider mode made an order of its own")
	}
	if code, _ := e.call("POST", "/v1/donor/ramp/cashout/begin", dH(d.session), map[string]any{"usd": 10, "currency": "KES", "phone": "+254700000001"}); code != 409 {
		t.Fatalf("cash-out in provider mode: %d", code)
	}
	code, out = e.call("GET", "/v1/ramp/config", nil, nil)
	e.expect(200, code, out, "config")
	if out["mode"] != "provider" || out["sell_url"] != "https://ramp.example/sell" {
		t.Fatalf("config %v", out)
	}
	// off: no routes answer
	e.app.ramp = nil
	if code, out := e.call("GET", "/v1/ramp/config", nil, nil); code != 200 || out["enabled"] != false {
		t.Fatalf("off: %d %v", code, out)
	}
	if code, _ := e.call("POST", "/v1/donor/ramp/topup", dH(d.session), map[string]any{"usd": 10}); code != 404 {
		t.Fatalf("topup while off: %d", code)
	}
}

func TestRampSettingsFromTheEnvironment(t *testing.T) {
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	d := &donors{}
	fresh := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
	float := map[string]string{"RAMP_MODE": "float", "RAMP_PARTNER": "simulated", "RAMP_SANDBOX": "1", "RAMP_FX_RATES": `{"KES":"129.5"}`, "RAMP_FX_AS_OF": fresh, "RAMP_FX_MAX_AGE_HOURS": "24"}
	with := func(base map[string]string, kv ...string) map[string]string {
		m := map[string]string{}
		for k, v := range base {
			m[k] = v
		}
		for i := 0; i < len(kv); i += 2 {
			m[kv[i]] = kv[i+1]
		}
		return m
	}
	if r, err := rampFromEnv(env(nil), false, d); r != nil || err != nil {
		t.Fatalf("off: %v %v", r, err)
	}
	r, err := rampFromEnv(env(float), false, d)
	if err != nil || r.mode != "float" || !r.sandbox || r.maxCents != 10000 || r.donorDayCents != 30000 || r.buyBps != 0 || r.rates["KES"].text != "129.5" {
		t.Fatalf("float: %+v %v", r, err)
	}
	for name, c := range map[string]struct {
		m    map[string]string
		dev  bool
		d    *donors
		want string
	}{
		"no donor accounts":          {float, false, nil, "DONOR_ACCOUNTS"},
		"unknown mode":               {with(float, "RAMP_MODE", "magic"), false, d, "float or provider"},
		"simulated, not a test":      {with(float, "RAMP_SANDBOX", ""), false, d, "RAMP_SANDBOX=1"},
		"no partner":                 {with(float, "RAMP_PARTNER", ""), false, d, "RAMP_PARTNER"},
		"a real partner, no adapter": {with(float, "RAMP_PARTNER", "mpesa"), false, d, "no adapter"},
		"no rate age":                {with(float, "RAMP_FX_MAX_AGE_HOURS", ""), false, d, "RAMP_FX_MAX_AGE_HOURS"},
		"a JSON number rate":         {with(float, "RAMP_FX_RATES", `{"KES":129.5}`), false, d, "decimal string"},
		"a bad rate":                 {with(float, "RAMP_FX_RATES", `{"KES":"abc"}`), false, d, "positive decimal"},
		"a currency with no size":    {with(float, "RAMP_FX_RATES", `{"XYZ":"1"}`), false, d, "minor-unit"},
		"a rate with no date":        {with(float, "RAMP_FX_AS_OF", ""), false, d, "as_of"},
		"a future rate":              {with(float, "RAMP_FX_AS_OF", time.Now().Add(48*time.Hour).UTC().Format(time.RFC3339)), false, d, "future"},
		"a huge spread":              {with(float, "RAMP_BUY_SPREAD_BPS", "5000"), false, d, "typo"},
		"a bad limit":                {with(float, "RAMP_MAX_ORDER_USD", "lots"), false, d, "whole number"},
		"provider, no link":          {map[string]string{"RAMP_MODE": "provider"}, false, d, "RAMP_PROVIDER_CHECKOUT_URL"},
		"provider, no address slot":  {map[string]string{"RAMP_MODE": "provider", "RAMP_PROVIDER_CHECKOUT_URL": "https://ramp.example/buy"}, false, d, "{address}"},
		"provider, plain http":       {map[string]string{"RAMP_MODE": "provider", "RAMP_PROVIDER_CHECKOUT_URL": "http://ramp.example/?a={address}"}, false, d, "https"},
	} {
		if _, err := rampFromEnv(env(c.m), c.dev, c.d); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}
	// a development server may use the simulator without saying so, and a provider link on localhost may be http
	if r, err := rampFromEnv(env(with(float, "RAMP_SANDBOX", "")), true, d); err != nil || !r.sandbox {
		t.Fatalf("dev: %v", err)
	}
	if r, err := rampFromEnv(env(map[string]string{"RAMP_MODE": "provider", "RAMP_PROVIDER_CHECKOUT_URL": "http://localhost:9/?a={address}"}), false, d); err != nil || r.mode != "provider" {
		t.Fatalf("provider: %v", err)
	}
}
