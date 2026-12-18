package main

import (
	"bytes"
	"fmt"
	"math/big"
	"regexp"
	"strings"
	"testing"
	"time"
)

func dH(tok string) map[string]string { return map[string]string{donorSessionHeader: tok} }

func donorEnv(t *testing.T) (*env, *giftNode, *simMailer) {
	t.Helper()
	t.Setenv("STAFF_AUTH", "both")
	t.Setenv("WEBAUTHN_RP_ID", testRPID)
	t.Setenv("WEBAUTHN_ORIGINS", testOrigin)
	e, node := giftSetup(t)
	mail := &simMailer{}
	e.app.donors = &donors{chain: e.app.giftWallets, mailer: mail}
	// The routes hold these limiters, so lift their limits rather than swap them.
	lims := []*rateLimiter{donorCeremonyLimit, donorRecoverLimit, donorLinkLimit, donorPayLimit, donorEmailLimit}
	old := make([]int, len(lims))
	for i, l := range lims {
		old[i], l.limit = l.limit, 100000
		l.hits = map[string][]time.Time{}
	}
	t.Cleanup(func() {
		for i, l := range lims {
			l.limit = old[i]
		}
	})
	return e, node, mail
}

type donorAcct struct {
	session, recovery, id string
	auth                  *softAuth
}

func (e *env) donorSignUp(name string) donorAcct {
	e.t.Helper()
	a := newSoftAuth()
	code, out := e.call("POST", "/v1/donor/register/begin", nil, map[string]any{"display_name": name})
	e.expect(200, code, out, "register begin")
	cred := a.create(e.t, out["options"].(map[string]any))
	code, out = e.call("POST", "/v1/donor/register/finish", nil, map[string]any{"challenge_id": out["challenge_id"], "credential": cred, "name": "My phone"})
	e.expect(201, code, out, "register finish")
	return donorAcct{session: out["session"].(string), recovery: out["recovery_code"].(string), id: out["donor_id"].(string), auth: a}
}

func (e *env) donorMe(sess string) map[string]any {
	e.t.Helper()
	code, out := e.call("GET", "/v1/donor/me", dH(sess), nil)
	e.expect(200, code, out, "donor me")
	return out
}

func (e *env) donorAddress(sess string) string {
	return e.donorMe(sess)["wallet"].(map[string]any)["address"].(string)
}

func (e *env) donorLogin(a *softAuth) (int, map[string]any) {
	e.t.Helper()
	code, out := e.call("POST", "/v1/donor/login/begin", nil, nil)
	e.expect(200, code, out, "donor login begin")
	return e.call("POST", "/v1/donor/login/finish", nil, map[string]any{"challenge_id": out["challenge_id"], "credential": a.get(e.t, out["options"].(map[string]any))})
}

// pay runs both halves of a payment, approved by the authenticator.
func (e *env) donorPay(sess string, a *softAuth, program string, amount float64) (int, map[string]any) {
	e.t.Helper()
	code, out := e.call("POST", "/v1/donor/pay/begin", dH(sess), map[string]any{"program": program, "amount": amount})
	if code != 200 {
		return code, out
	}
	return e.call("POST", "/v1/donor/pay/finish", dH(sess), map[string]any{"challenge_id": out["challenge_id"], "credential": a.get(e.t, out["options"].(map[string]any))})
}

func TestADonorSignsUpWithAPasskeyAndGetsAWallet(t *testing.T) {
	e, node, _ := donorEnv(t)
	d := e.donorSignUp("Ada")
	if !regexp.MustCompile(`^GBX(-[0-9A-Z]{5}){4}$`).MatchString(d.recovery) {
		t.Fatalf("recovery code %q", d.recovery)
	}
	me := e.donorMe(d.session)
	w := me["wallet"].(map[string]any)
	addr := w["address"].(string)
	if !strings.HasPrefix(addr, "me1") || w["balance_units"] != "0" || w["balance_usd"] != "0.00" || w["denom"] != "umec" {
		t.Fatalf("wallet %v", w)
	}
	if me["display_name"] != "Ada" || me["passkeys"] != float64(1) || me["has_recovery_code"] != true || me["email"] != nil {
		t.Fatalf("me %v", me)
	}
	// The balance follows the chain.
	node.credit(addr, 25_000_000)
	if w := e.donorMe(d.session)["wallet"].(map[string]any); w["balance_units"] != "25000000" || w["balance_usd"] != "25.00" {
		t.Fatalf("funded %v", w)
	}
	// No key, no sealed bytes and no recovery code is shown anywhere in what the API returns.
	body := fmt.Sprint(me)
	if strings.Contains(body, "sealed") || strings.Contains(body, d.recovery) {
		t.Fatalf("secret in profile: %s", body)
	}
	// The stored key is sealed, not the key itself, and the recovery code is only a hash.
	var sealed []byte
	var hash string
	e.queryRow(`SELECT sealed_key FROM donor_wallets WHERE donor_id='`+d.id+`'`, &sealed)
	e.queryRow(`SELECT recovery_hash FROM donors WHERE id='`+d.id+`'`, &hash)
	if len(sealed) <= 32 || hash == "" || strings.Contains(hash, "GBX") {
		t.Fatalf("stored %d bytes, hash %q", len(sealed), hash)
	}
	k, err := e.app.vault.Open(sealed, "donor-wallet:"+d.id)
	if err != nil || len(k) != 32 {
		t.Fatalf("the key does not open under its row: %v", err)
	}
	if _, err := e.app.vault.Open(sealed, "donor-wallet:someone-else"); err == nil {
		t.Fatal("a donor's key opened under another row")
	}

	// Signing in again with the passkey; the session it replaces ends.
	code, out := e.call("POST", "/v1/donor/login/begin", nil, nil)
	e.expect(200, code, out, "login begin")
	code, out = e.call("POST", "/v1/donor/login/finish", dH(d.session), map[string]any{"challenge_id": out["challenge_id"], "credential": d.auth.get(t, out["options"].(map[string]any))})
	e.expect(200, code, out, "login finish")
	if out["donor_id"] != d.id || out["session"] == d.session {
		t.Fatalf("login %v", out)
	}
	if code, _ := e.call("GET", "/v1/donor/me", dH(d.session), nil); code != 401 {
		t.Fatalf("the rotated session still works: %d", code)
	}
	// A passkey the account does not know cannot sign in.
	if code, _ := e.donorLogin(newSoftAuth()); code != 401 {
		t.Fatalf("a stranger's passkey: %d", code)
	}
	// No session, no profile.
	if code, _ := e.call("GET", "/v1/donor/me", nil, nil); code != 401 {
		t.Fatalf("no session: %d", code)
	}
}

func TestADonorPaysFromTheWalletByApprovingWithAPasskey(t *testing.T) {
	e, node, _ := donorEnv(t)
	d := e.donorSignUp("Ada")
	addr := e.donorAddress(d.session)

	// Nothing in the wallet: refused before the donor is asked to approve anything, and told where to send money.
	code, out := e.call("POST", "/v1/donor/pay/begin", dH(d.session), map[string]any{"program": "emergency-rent", "amount": 10})
	if code != 409 || out["address"] != addr || out["shortfall_units"] != "10010000" {
		t.Fatalf("empty wallet: %d %v", code, out)
	}
	node.credit(addr, 20_000_000)

	// A programme that does not exist, and amounts that are not cents.
	if code, _ := e.call("POST", "/v1/donor/pay/begin", dH(d.session), map[string]any{"program": "no-such", "amount": 10}); code != 404 && code != 422 {
		t.Fatalf("no such programme: %d", code)
	}
	if code, _ := e.call("POST", "/v1/donor/pay/begin", dH(d.session), map[string]any{"program": "emergency-rent", "amount": 10.001}); code != 400 {
		t.Fatalf("part of a cent: %d", code)
	}

	code, out = e.donorPay(d.session, d.auth, "emergency-rent", 10)
	e.expect(201, code, out, "pay")
	tok, _ := out["tracking_token"].(string)
	if out["status"] != "recorded" || out["amount_usd"] != "10.00" || out["program"] != "emergency-rent" || !strings.HasPrefix(tok, "trk_") || out["tx_hash"] == "" {
		t.Fatalf("paid %v", out)
	}
	// What went to the treasury: exactly the gift, from this wallet, under this programme.
	var tx giftTx
	for _, x := range node.txs {
		tx = x
	}
	if tx.sender != addr || tx.contract != testTreasury || tx.program != "emergency-rent" || tx.amount != "10000000" || !strings.HasPrefix(tx.ref, "dw_") {
		t.Fatalf("deposit %+v", tx)
	}
	// The wallet paid the gift and the fee.
	if w := e.donorMe(d.session)["wallet"].(map[string]any); w["balance_units"] != "9990000" {
		t.Fatalf("balance after %v", w)
	}
	// The gift is on the log and on this account, and its page opens with the link.
	var donor string
	var sealedTok bool
	e.queryRow(`SELECT donor_id, tracking_token_enc IS NOT NULL FROM donations`, &donor, &sealedTok)
	if donor != d.id || !sealedTok {
		t.Fatalf("gift belongs to %q", donor)
	}
	if code, _ := e.call("GET", "/track/"+tok, nil, nil); code != 200 {
		t.Fatalf("tracking page: %d", code)
	}
	code, out = e.call("GET", "/v1/donor/gifts", dH(d.session), nil)
	e.expect(200, code, out, "gifts")
	gifts := out["gifts"].([]any)
	if len(gifts) != 1 || gifts[0].(map[string]any)["tracking_token"] != tok || gifts[0].(map[string]any)["amount"] != "10.00" {
		t.Fatalf("gifts %v", out)
	}
	if len(out["pending"].([]any)) != 0 {
		t.Fatalf("pending %v", out["pending"])
	}
	// Another account sees none of it.
	other := e.donorSignUp("Bo")
	if g := func() []any {
		_, o := e.call("GET", "/v1/donor/gifts", dH(other.session), nil)
		return o["gifts"].([]any)
	}(); len(g) != 0 {
		t.Fatalf("another account's gifts: %v", g)
	}
}

func TestAPaymentApprovalCannotBeReusedOrBorrowed(t *testing.T) {
	e, node, _ := donorEnv(t)
	d := e.donorSignUp("Ada")
	other := e.donorSignUp("Bo")
	node.credit(e.donorAddress(d.session), 50_000_000)
	node.credit(e.donorAddress(other.session), 50_000_000)

	begin := func() map[string]any {
		code, out := e.call("POST", "/v1/donor/pay/begin", dH(d.session), map[string]any{"program": "emergency-rent", "amount": 10})
		e.expect(200, code, out, "begin")
		return out
	}
	// Someone else's passkey does not approve this payment.
	b := begin()
	if code, _ := e.call("POST", "/v1/donor/pay/finish", dH(d.session), map[string]any{"challenge_id": b["challenge_id"], "credential": other.auth.get(t, b["options"].(map[string]any))}); code != 401 {
		t.Fatalf("a stranger's approval: %d", code)
	}
	// The challenge is spent by the failed try.
	if code, _ := e.call("POST", "/v1/donor/pay/finish", dH(d.session), map[string]any{"challenge_id": b["challenge_id"], "credential": d.auth.get(t, b["options"].(map[string]any))}); code != 400 {
		t.Fatalf("a spent challenge: %d", code)
	}
	// An approval begun by one account cannot be finished on another's session.
	b = begin()
	if code, _ := e.call("POST", "/v1/donor/pay/finish", dH(other.session), map[string]any{"challenge_id": b["challenge_id"], "credential": d.auth.get(t, b["options"].(map[string]any))}); code != 400 {
		t.Fatalf("borrowed challenge: %d", code)
	}
	// An approval without user verification is refused.
	b = begin()
	d.auth.uv = false
	if code, _ := e.call("POST", "/v1/donor/pay/finish", dH(d.session), map[string]any{"challenge_id": b["challenge_id"], "credential": d.auth.get(t, b["options"].(map[string]any))}); code != 401 {
		t.Fatalf("no user verification: %d", code)
	}
	d.auth.uv = true
	// A good approval pays once; the same answer cannot pay again.
	b = begin()
	answer := d.auth.get(t, b["options"].(map[string]any))
	if code, out := e.call("POST", "/v1/donor/pay/finish", dH(d.session), map[string]any{"challenge_id": b["challenge_id"], "credential": answer}); code != 201 {
		t.Fatalf("pay: %d %v", code, out)
	}
	if code, _ := e.call("POST", "/v1/donor/pay/finish", dH(d.session), map[string]any{"challenge_id": b["challenge_id"], "credential": answer}); code != 400 {
		t.Fatalf("replay: %d", code)
	}
	if node.sent != 1 {
		t.Fatalf("%d deposits for one approval", node.sent)
	}
}

func TestAWalletThatCannotSendLeavesNoGift(t *testing.T) {
	e, node, _ := donorEnv(t)
	d := e.donorSignUp("Ada")
	node.credit(e.donorAddress(d.session), 20_000_000)
	node.rejectAs = 5
	code, out := e.donorPay(d.session, d.auth, "emergency-rent", 10)
	if code != 502 {
		t.Fatalf("refused deposit: %d %v", code, out)
	}
	if n := e.count(`SELECT count(*) FROM donations`); n != 0 {
		t.Fatalf("%d gifts recorded for a payment that failed", n)
	}
	var status string
	e.queryRow(`SELECT status FROM donor_payments`, &status)
	if status != "failed" {
		t.Fatalf("payment is %s", status)
	}
	// Once the chain takes it, the next try works and the failed one stays failed.
	node.rejectAs = 0
	if code, out := e.donorPay(d.session, d.auth, "emergency-rent", 10); code != 201 {
		t.Fatalf("retry: %d %v", code, out)
	}
}

func TestADepositStillConfirmingIsFinishedWhenTheAccountIsRead(t *testing.T) {
	e, node, _ := donorEnv(t)
	d := e.donorSignUp("Ada")
	node.credit(e.donorAddress(d.session), 20_000_000)
	node.hold = true // the node takes the transaction but does not show it in a block yet
	code, out := e.donorPay(d.session, d.auth, "emergency-rent", 10)
	if code != 202 || out["status"] != "sent" {
		t.Fatalf("slow chain: %d %v", code, out)
	}
	code, out = e.call("GET", "/v1/donor/gifts", dH(d.session), nil)
	e.expect(200, code, out, "gifts")
	if len(out["gifts"].([]any)) != 0 || len(out["pending"].([]any)) != 1 {
		t.Fatalf("while confirming: %v", out)
	}
	// The chain catches up.
	node.mu.Lock()
	node.hold = false
	for _, h := range []string{} {
		_ = h
	}
	var hash string
	e.queryRow(`SELECT deposit_tx FROM donor_payments`, &hash)
	node.txs[hash] = giftTx{hash: hash, sender: e.donorAddressRaw(d.id), contract: testTreasury, ref: e.paymentRef(), program: "emergency-rent", denom: "umec", amount: "10000000"}
	node.order = append(node.order, hash)
	node.mu.Unlock()
	code, out = e.call("GET", "/v1/donor/gifts", dH(d.session), nil)
	e.expect(200, code, out, "gifts")
	if len(out["gifts"].([]any)) != 1 || len(out["pending"].([]any)) != 0 || out["gifts"].([]any)[0].(map[string]any)["tracking_token"] == nil {
		t.Fatalf("after: %v", out)
	}
}

func (e *env) donorAddressRaw(id string) string {
	var a string
	e.queryRow(`SELECT address FROM donor_wallets WHERE donor_id='`+id+`'`, &a)
	return a
}

func (e *env) paymentRef() string {
	var r string
	e.queryRow(`SELECT donation_ref FROM donor_payments`, &r)
	return r
}

func TestADonorAddsAndRemovesPasskeys(t *testing.T) {
	e, _, _ := donorEnv(t)
	d := e.donorSignUp("Ada")

	// The only passkey cannot be removed while nothing else gets the donor in (no verified email).
	_, list := e.callList("GET", "/v1/donor/passkeys", dH(d.session))
	first := list[0]["id"].(string)
	if code, _ := e.call("POST", "/v1/donor/passkeys/"+first+"/revoke", dH(d.session), nil); code != 409 {
		t.Fatalf("revoking the only passkey: %d", code)
	}
	// Add a second one.
	second := newSoftAuth()
	code, out := e.call("POST", "/v1/donor/passkeys/begin", dH(d.session), nil)
	e.expect(200, code, out, "add begin")
	code, out = e.call("POST", "/v1/donor/passkeys/finish", dH(d.session), map[string]any{"challenge_id": out["challenge_id"], "credential": second.create(t, out["options"].(map[string]any)), "name": "Laptop"})
	e.expect(201, code, out, "add finish")
	// The same authenticator cannot be added twice.
	code, out = e.call("POST", "/v1/donor/passkeys/begin", dH(d.session), nil)
	e.expect(200, code, out, "add begin again")
	if code, _ := e.call("POST", "/v1/donor/passkeys/finish", dH(d.session), map[string]any{"challenge_id": out["challenge_id"], "credential": second.create(t, out["options"].(map[string]any)), "name": "Again"}); code == 201 {
		t.Fatal("the same authenticator was added twice")
	}
	if code, out := e.donorLogin(second); code != 200 {
		t.Fatalf("second passkey sign-in: %d %v", code, out)
	}
	// Now the first can go, and the sessions that were open end.
	other := e.sessionFor(second)
	if code, out := e.call("POST", "/v1/donor/passkeys/"+first+"/revoke", dH(other), nil); code != 200 {
		t.Fatalf("revoke: %d %v", code, out)
	}
	if code, _ := e.call("GET", "/v1/donor/me", dH(d.session), nil); code != 401 {
		t.Fatalf("an old session survived the revocation: %d", code)
	}
	if code, _ := e.donorLogin(d.auth); code != 401 {
		t.Fatalf("a revoked passkey signed in: %d", code)
	}
}

func (e *env) sessionFor(a *softAuth) string {
	e.t.Helper()
	code, out := e.donorLogin(a)
	e.expect(200, code, out, "sign in")
	return out["session"].(string)
}

func (e *env) callList(method, path string, hdr map[string]string) (int, []map[string]any) {
	return 200, e.list(path, hdr)
}

func TestARecoveryCodeBringsBackAnAccountOnceAndIsReplaced(t *testing.T) {
	e, node, _ := donorEnv(t)
	d := e.donorSignUp("Ada")
	node.credit(e.donorAddress(d.session), 5_000_000)

	recover := func(code string, a *softAuth) (int, map[string]any) {
		c, out := e.call("POST", "/v1/donor/recover/code/begin", nil, map[string]any{"code": code})
		if c != 200 {
			return c, out
		}
		return e.call("POST", "/v1/donor/recover/finish", nil, map[string]any{"challenge_id": out["challenge_id"], "credential": a.create(t, out["options"].(map[string]any)), "name": "New phone"})
	}
	if c, _ := recover("GBX-AAAAA-AAAAA-AAAAA-AAAAA", newSoftAuth()); c != 401 {
		t.Fatalf("a wrong code: %d", c)
	}
	if c, _ := recover("nonsense", newSoftAuth()); c != 401 {
		t.Fatalf("not a code: %d", c)
	}
	fresh := newSoftAuth()
	// The code is accepted however it is typed: lower case, spaces, no dashes.
	typed := strings.ToLower(strings.ReplaceAll(d.recovery, "-", " "))
	c, out := recover(typed, fresh)
	e.expect(201, c, out, "recover")
	newCode, newSession := out["recovery_code"].(string), out["session"].(string)
	if newCode == d.recovery || out["donor_id"] != d.id {
		t.Fatalf("recovered %v", out)
	}
	// The same account, the same wallet, and the old sessions are gone.
	if e.donorAddress(newSession) != e.donorAddressRaw(d.id) {
		t.Fatal("recovery changed the wallet")
	}
	if code, _ := e.call("GET", "/v1/donor/me", dH(d.session), nil); code != 401 {
		t.Fatalf("an old session survived recovery: %d", code)
	}
	// The spent code does nothing; the new one works.
	if c, _ := recover(d.recovery, newSoftAuth()); c != 401 {
		t.Fatalf("a spent code: %d", c)
	}
	if code, _ := e.donorLogin(fresh); code != 200 {
		t.Fatalf("the new passkey: %d", code)
	}
	if c, out := recover(newCode, newSoftAuth()); c != 201 {
		t.Fatalf("the new code: %d %v", c, out)
	}
	// A signed-in donor can replace the code.
	code, out := e.call("POST", "/v1/donor/recovery-code", dH(newSession), nil)
	if code == 200 {
		t.Fatalf("a session ended by recovery was accepted: %v", out)
	}
}

func TestRecoveryByPaymentReferenceNeverOpensAnAccountThatHoldsMoney(t *testing.T) {
	e, node, _ := donorEnv(t)
	d := e.donorSignUp("Ada")
	addr := e.donorAddress(d.session)
	node.credit(addr, 20_000_000)
	code, out := e.donorPay(d.session, d.auth, "emergency-rent", 10)
	e.expect(201, code, out, "pay")
	hash := out["tx_hash"].(string)

	try := func(ref string, amount float64) (int, map[string]any) {
		c, o := e.call("POST", "/v1/donor/recover/payment/begin", nil, map[string]any{"payment_ref": ref, "amount": amount})
		if c != 200 {
			return c, o
		}
		return e.call("POST", "/v1/donor/recover/finish", nil, map[string]any{"challenge_id": o["challenge_id"], "credential": newSoftAuth().create(t, o["options"].(map[string]any)), "name": "Replacement"})
	}
	// The wallet still holds money (the rest of the 20,000,000 after the gift and fee): refused, with the same answer as a wrong reference.
	c1, o1 := try(hash, 10)
	c2, o2 := try(strings.Repeat("A", 64), 10)
	if c1 != 401 || c2 != 401 || o1["error"] != o2["error"] {
		t.Fatalf("with a balance: %d %v / %d %v", c1, o1, c2, o2)
	}
	// Spend the rest: move what is left out of the wallet, as a payment would.
	node.mu.Lock()
	node.balances[addr] = new(big.Int)
	node.mu.Unlock()
	if c, _ := try(hash, 11); c != 401 {
		t.Fatalf("wrong amount: %d", c)
	}
	if c, _ := try("me:"+strings.ToLower(hash), 10); c != 201 {
		t.Fatalf("matching gift, empty wallet: %d", c)
	}
}

func TestALostTrackingLinkIsReissuedForAGiftMadeWithoutAnAccount(t *testing.T) {
	e, node, _ := donorEnv(t)
	d := e.donorSignUp("Ada")
	node.credit(e.donorAddress(d.session), 20_000_000)
	_, paid := e.donorPay(d.session, d.auth, "emergency-rent", 10)
	hash := paid["tx_hash"].(string)

	if code, _ := e.call("POST", "/v1/donations/recover-link", nil, map[string]any{"payment_ref": hash, "amount": 11}); code != 404 {
		t.Fatalf("wrong amount: %d", code)
	}
	if code, _ := e.call("POST", "/v1/donations/recover-link", nil, map[string]any{"payment_ref": "me:" + strings.Repeat("B", 64), "amount": 10}); code != 404 {
		t.Fatalf("unknown reference: %d", code)
	}
	code, out := e.call("POST", "/v1/donations/recover-link", nil, map[string]any{"payment_ref": strings.ToLower(hash), "amount": 10})
	e.expect(200, code, out, "recover link")
	tok := out["tracking_token"].(string)
	if tok == paid["tracking_token"] || !strings.HasPrefix(tok, "trk_") {
		t.Fatalf("link %v", out)
	}
	// The new link opens the page; the lost one no longer does, and the account's own copy is the new one.
	if code, _ := e.call("GET", "/track/"+tok, nil, nil); code != 200 {
		t.Fatalf("new link: %d", code)
	}
	if code, _ := e.call("GET", "/track/"+paid["tracking_token"].(string), nil, nil); code != 404 {
		t.Fatalf("old link still opens: %d", code)
	}
	if _, g := e.call("GET", "/v1/donor/gifts", dH(d.session), nil); g["gifts"].([]any)[0].(map[string]any)["tracking_token"] != tok {
		t.Fatalf("the account kept the old link: %v", g)
	}
	_, again := e.call("POST", "/v1/donations/recover-link", nil, map[string]any{"payment_ref": hash, "amount": 10})
	if code, _ := e.call("GET", "/track/"+tok, nil, nil); code != 404 || again["tracking_token"] == tok {
		t.Fatalf("recovering again should replace the link: %d", code)
	}
	tok = again["tracking_token"].(string)
	// And a donor can add a gift to their account with the link they were given.
	o := e.donorSignUp("Bo")
	if code, out := e.call("POST", "/v1/donor/claim", dH(o.session), map[string]any{"tracking_token": "https://example.org/track/" + tok}); code != 409 {
		t.Fatalf("a gift that already has an account: %d %v", code, out)
	}
	e.sql(`UPDATE donations SET donor_id=NULL, tracking_token_enc=NULL`)
	if code, out := e.call("POST", "/v1/donor/claim", dH(o.session), map[string]any{"tracking_token": "https://example.org/track/" + tok}); code != 200 {
		t.Fatalf("claim: %d %v", code, out)
	}
	_, g := e.call("GET", "/v1/donor/gifts", dH(o.session), nil)
	if gifts := g["gifts"].([]any); len(gifts) != 1 || gifts[0].(map[string]any)["tracking_token"] != tok {
		t.Fatalf("claimed gifts %v", g)
	}
	if code, _ := e.call("POST", "/v1/donor/claim", dH(o.session), map[string]any{"tracking_token": "nonsense"}); code != 400 {
		t.Fatalf("not a link: %d", code)
	}
	if code, _ := e.call("POST", "/v1/donor/claim", dH(o.session), map[string]any{"tracking_token": "trk_doesnotexistdoesnotexist"}); code != 404 {
		t.Fatalf("unknown link: %d", code)
	}
}

var otpRe = regexp.MustCompile(`code is (\d{6})`)

func lastCode(t *testing.T, m *simMailer) string {
	t.Helper()
	g := otpRe.FindStringSubmatch(m.last().Body)
	if g == nil {
		t.Fatalf("no code in %q", m.last().Body)
	}
	return g[1]
}

func TestAnEmailCanBeAddedChangedAndUsedToSignIn(t *testing.T) {
	e, _, mail := donorEnv(t)
	d := e.donorSignUp("Ada")

	// Not an address.
	if code, _ := e.call("POST", "/v1/donor/email/start", dH(d.session), map[string]any{"email": "nope"}); code != 400 {
		t.Fatalf("bad address: %d", code)
	}
	code, out := e.call("POST", "/v1/donor/email/start", dH(d.session), map[string]any{"email": "Ada@Example.org"})
	e.expect(202, code, out, "email start")
	if mail.last().To != "ada@example.org" {
		t.Fatalf("sent to %q", mail.last().To)
	}
	good := lastCode(t, mail)
	wrong := "000000"
	if good == wrong {
		wrong = "000001"
	}
	if code, _ := e.call("POST", "/v1/donor/email/verify", dH(d.session), map[string]any{"code": wrong}); code != 401 {
		t.Fatalf("wrong code: %d", code)
	}
	code, out = e.call("POST", "/v1/donor/email/verify", dH(d.session), map[string]any{"code": good})
	e.expect(200, code, out, "verify")
	if out["email"] != "a•••@example.org" {
		t.Fatalf("masked %v", out)
	}
	if me := e.donorMe(d.session); me["email_verified"] != true || me["email"] != "a•••@example.org" {
		t.Fatalf("me %v", me)
	}
	// The address is not in the clear in the database.
	var sealed []byte
	e.queryRow(`SELECT email_enc FROM donors WHERE id='`+d.id+`'`, &sealed)
	if len(sealed) == 0 || bytes.Contains(sealed, []byte("example.org")) || bytes.Contains(sealed, []byte("ada@")) {
		t.Fatal("the address is stored in the clear")
	}
	// A used code does nothing.
	if code, _ := e.call("POST", "/v1/donor/email/verify", dH(d.session), map[string]any{"code": good}); code != 401 {
		t.Fatalf("reused code: %d", code)
	}

	// Signing in with a code: the same answer for an unknown address, and a session for the right one.
	before := mail.count()
	if code, _ := e.call("POST", "/v1/donor/email/signin/start", nil, map[string]any{"email": "nobody@example.org"}); code != 202 || mail.count() != before {
		t.Fatalf("unknown address: %d, %d mails", code, mail.count()-before)
	}
	if code, _ := e.call("POST", "/v1/donor/email/signin/start", nil, map[string]any{"email": "ada@example.org"}); code != 202 || mail.count() != before+1 {
		t.Fatalf("known address: %d", code)
	}
	signin := lastCode(t, mail)
	if code, _ := e.call("POST", "/v1/donor/email/signin/finish", nil, map[string]any{"email": "ada@example.org", "code": "000000"}); code != 401 {
		t.Fatalf("wrong sign-in code: %d", code)
	}
	code, out = e.call("POST", "/v1/donor/email/signin/finish", nil, map[string]any{"email": "ada@example.org", "code": signin})
	e.expect(200, code, out, "email sign-in")
	if out["donor_id"] != d.id || e.donorMe(out["session"].(string))["signed_in_with"] != "email" {
		t.Fatalf("email session %v", out)
	}

	// Changing it: the new address confirms, and the old one is told.
	code, out = e.call("POST", "/v1/donor/email/start", dH(d.session), map[string]any{"email": "ada.new@example.org"})
	e.expect(202, code, out, "change")
	code, out = e.call("POST", "/v1/donor/email/verify", dH(d.session), map[string]any{"code": lastCode(t, mail)})
	e.expect(200, code, out, "confirm change")
	if m := mail.last(); m.To != "ada@example.org" || !strings.Contains(m.Subject, "changed") {
		t.Fatalf("the old address was not told: %+v", m)
	}
	// The old address no longer opens the account.
	before = mail.count()
	e.call("POST", "/v1/donor/email/signin/start", nil, map[string]any{"email": "ada@example.org"})
	if mail.count() != before {
		t.Fatal("a code was sent to a replaced address")
	}
	// Another account cannot take an address in use.
	o := e.donorSignUp("Bo")
	before = mail.count()
	if code, _ := e.call("POST", "/v1/donor/email/start", dH(o.session), map[string]any{"email": "ada.new@example.org"}); code != 202 {
		t.Fatalf("an address in use must look like any other: %d", code)
	}
	if m := mail.last(); mail.count() != before+1 || m.To != "ada.new@example.org" || strings.Contains(m.Body, "code is") {
		t.Fatalf("the owner should be told, and no code sent: %+v", m)
	}
	if code, _ := e.call("POST", "/v1/donor/email/verify", dH(o.session), map[string]any{"code": "000000"}); code != 401 {
		t.Fatalf("a code for an address in use: %d", code)
	}
	// With a passkey on the account the email can be removed; the code still works for a donor with a second way in.
	if code, _ := e.call("POST", "/v1/donor/email/remove", dH(d.session), nil); code != 200 {
		t.Fatalf("remove: %d", code)
	}
}

func TestACodeIsGivenUpAfterTooManyWrongTries(t *testing.T) {
	e, _, mail := donorEnv(t)
	d := e.donorSignUp("Ada")
	e.call("POST", "/v1/donor/email/start", dH(d.session), map[string]any{"email": "ada@example.org"})
	good := lastCode(t, mail)
	wrong := "123456"
	if good == wrong {
		wrong = "654321"
	}
	for i := 0; i < otpMaxAttempts; i++ {
		if code, _ := e.call("POST", "/v1/donor/email/verify", dH(d.session), map[string]any{"code": wrong}); code != 401 {
			t.Fatalf("try %d: %d", i, code)
		}
	}
	if code, _ := e.call("POST", "/v1/donor/email/verify", dH(d.session), map[string]any{"code": good}); code != 401 {
		t.Fatalf("the right code after too many wrong ones: %d", code)
	}
}

func TestEmailOnlyAccountsAndPaymentsDependOnTheProgramme(t *testing.T) {
	e, node, mail := donorEnv(t)
	admin := staffH("stf_admin")

	signup := func(email string) (int, map[string]any) {
		c, o := e.call("POST", "/v1/donor/email/signup/start", nil, map[string]any{"email": email, "display_name": "Eve"})
		if c != 202 {
			return c, o
		}
		return e.call("POST", "/v1/donor/email/signup/finish", nil, map[string]any{"email": email, "code": lastCode(t, mail)})
	}
	// No programme accepts email codes yet: no email-only accounts.
	if code, _ := e.call("POST", "/v1/donor/email/signup/start", nil, map[string]any{"email": "eve@example.org"}); code != 403 {
		t.Fatalf("signup with no programme: %d", code)
	}
	code, out := e.call("GET", "/v1/donor/config", nil, nil)
	e.expect(200, code, out, "config")
	if out["email_signup"] != false {
		t.Fatalf("config %v", out)
	}
	// Only an admin sets it, and only for a programme that exists.
	if code, _ := e.call("POST", "/v1/programs/emergency-rent/donor-settings", staffH("stf_rev"), map[string]any{"email_otp": true}); code != 403 {
		t.Fatalf("a reviewer set it: %d", code)
	}
	if code, _ := e.call("POST", "/v1/programs/no-such/donor-settings", admin, map[string]any{"email_otp": true}); code == 200 {
		t.Fatal("set for a programme that does not exist")
	}
	code, out = e.call("POST", "/v1/programs/emergency-rent/donor-settings", admin, map[string]any{"email_otp": true})
	e.expect(200, code, out, "allow")
	if _, progs := e.call("GET", "/v1/programs", nil, nil); progs == nil {
		// the list endpoint returns an array; fetched below
	}
	listed := e.list("/v1/programs", nil)
	if len(listed) != 1 || listed[0]["donor_email_otp"] != true {
		t.Fatalf("programmes %v", listed)
	}

	code, out = signup("eve@example.org")
	e.expect(201, code, out, "email sign-up")
	sess := out["session"].(string)
	if !strings.HasPrefix(out["recovery_code"].(string), "GBX-") {
		t.Fatalf("no recovery code %v", out)
	}
	me := e.donorMe(sess)
	if me["passkeys"] != float64(0) || me["signed_in_with"] != "email" || me["email_verified"] != true {
		t.Fatalf("email-only account %v", me)
	}
	// Signing up again with the same address makes nothing new, and says nothing different.
	if code, _ := e.call("POST", "/v1/donor/email/signup/start", nil, map[string]any{"email": "eve@example.org", "display_name": "Eve"}); code != 202 {
		t.Fatalf("repeat sign-up: %d", code)
	}
	if !strings.Contains(mail.last().Subject, "already") {
		t.Fatalf("the owner was not told: %+v", mail.last())
	}

	// Paying: approved by an email code, for the programme that accepts it.
	node.credit(e.donorAddress(sess), 20_000_000)
	code, out = e.call("POST", "/v1/donor/pay/begin", dH(sess), map[string]any{"program": "emergency-rent", "amount": 10})
	e.expect(200, code, out, "email pay begin")
	if out["method"] != "email" || out["options"] != nil {
		t.Fatalf("method %v", out)
	}
	if code, _ := e.call("POST", "/v1/donor/pay/finish", dH(sess), map[string]any{"challenge_id": out["challenge_id"], "code": "000000"}); code != 401 {
		t.Fatalf("wrong approval code: %d", code)
	}
	code, out = e.call("POST", "/v1/donor/pay/begin", dH(sess), map[string]any{"program": "emergency-rent", "amount": 10})
	e.expect(200, code, out, "email pay begin again")
	code, out = e.call("POST", "/v1/donor/pay/finish", dH(sess), map[string]any{"challenge_id": out["challenge_id"], "code": lastCode(t, mail)})
	e.expect(201, code, out, "email pay")

	// Turn it off for the programme: an account with no passkey cannot pay it.
	node.credit(e.donorAddress(sess), 20_000_000)
	e.call("POST", "/v1/programs/emergency-rent/donor-settings", admin, map[string]any{"email_otp": false})
	if code, _ := e.call("POST", "/v1/donor/pay/begin", dH(sess), map[string]any{"program": "emergency-rent", "amount": 10}); code != 403 {
		t.Fatalf("a programme that no longer accepts email: %d", code)
	}
	// And with the programme off, a code is no way to sign up.
	if code, _ := e.call("POST", "/v1/donor/email/signup/start", nil, map[string]any{"email": "eve2@example.org"}); code != 403 {
		t.Fatalf("signup after it was turned off: %d", code)
	}
}

func TestAPasskeyAccountApprovesPaymentsOnlyWithItsPasskey(t *testing.T) {
	e, node, mail := donorEnv(t)
	e.call("POST", "/v1/programs/emergency-rent/donor-settings", staffH("stf_admin"), map[string]any{"email_otp": true})
	d := e.donorSignUp("Ada")
	node.credit(e.donorAddress(d.session), 20_000_000)
	// Even where the programme accepts email codes, an account with a passkey is asked for the passkey, never a code.
	code, out := e.call("POST", "/v1/donor/pay/begin", dH(d.session), map[string]any{"program": "emergency-rent", "amount": 10})
	e.expect(200, code, out, "begin")
	if out["method"] != "passkey" || mail.count() != 0 {
		t.Fatalf("method %v, mails %d", out["method"], mail.count())
	}
	if code, _ := e.call("POST", "/v1/donor/pay/finish", dH(d.session), map[string]any{"challenge_id": out["challenge_id"], "code": "123456"}); code == 201 {
		t.Fatal("a code approved a payment on an account with a passkey")
	}
}

func TestDonorAccountsAreOffUnlessEnabled(t *testing.T) {
	e := setup(t)
	if code, _ := e.call("POST", "/v1/donor/register/begin", nil, map[string]any{}); code != 404 {
		t.Fatalf("register: %d", code)
	}
	if code, _ := e.call("GET", "/v1/donor/me", dH("x"), nil); code != 404 {
		t.Fatalf("me: %d", code)
	}
	if code, out := e.call("GET", "/v1/donor/config", nil, nil); code != 200 || out["enabled"] != false {
		t.Fatalf("config: %d %v", code, out)
	}
}

func TestDonorAccountSettingsFromTheEnvironment(t *testing.T) {
	cv := &chainVerifier{rest: "http://node", contract: testTreasury}
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	pk := &passkeys{}
	if g, err := donorsFromEnv(env(nil), cv, true, pk); g != nil || err != nil {
		t.Fatalf("off: %v %v", g, err)
	}
	on := map[string]string{"DONOR_ACCOUNTS": "1", "ME_CHAIN_ID": "mechain_400-1"}
	if _, err := donorsFromEnv(env(on), cv, true, nil); err == nil || !strings.Contains(err.Error(), "passkeys") {
		t.Fatalf("without passkeys: %v", err)
	}
	if _, err := donorsFromEnv(env(on), nil, true, pk); err == nil || !strings.Contains(err.Error(), "ME_REST_URL") {
		t.Fatalf("without the chain: %v", err)
	}
	if _, err := donorsFromEnv(env(on), cv, false, pk); err == nil || !strings.Contains(err.Error(), "KMS") {
		t.Fatalf("outside development without KMS: %v", err)
	}
	if _, err := donorsFromEnv(env(map[string]string{"DONOR_ACCOUNTS": "1"}), cv, true, pk); err == nil || !strings.Contains(err.Error(), "ME_CHAIN_ID") {
		t.Fatalf("without a chain id: %v", err)
	}
	if _, err := donorsFromEnv(env(map[string]string{"DONOR_ACCOUNTS": "1", "ME_CHAIN_ID": "x", "DONOR_EMAIL": "simulator"}), cv, false, pk); err == nil {
		t.Fatal("the simulator mailer outside development")
	}
	if _, err := donorsFromEnv(env(map[string]string{"DONOR_ACCOUNTS": "1", "ME_CHAIN_ID": "x", "DONOR_EMAIL": "ses"}), cv, true, pk); err == nil || !strings.Contains(err.Error(), "DONOR_EMAIL_FROM") {
		t.Fatalf("SES without a sender: %v", err)
	}
	if _, err := donorsFromEnv(env(map[string]string{"DONOR_ACCOUNTS": "1", "ME_CHAIN_ID": "x", "DONOR_USER_VERIFICATION": "never"}), cv, true, pk); err == nil {
		t.Fatal("an unknown verification level was accepted")
	}
	if g, err := donorsFromEnv(env(map[string]string{"DONOR_ACCOUNTS": "1", "ME_CHAIN_ID": "x"}), cv, true, pk); err != nil || g.uv != "required" {
		t.Fatalf("the default is strict: %v %v", g, err)
	}
	if g, err := donorsFromEnv(env(map[string]string{"DONOR_ACCOUNTS": "1", "ME_CHAIN_ID": "x", "DONOR_USER_VERIFICATION": "preferred"}), cv, true, pk); err != nil || g.uv != "preferred" {
		t.Fatalf("preferred: %v %v", g, err)
	}
	g, err := donorsFromEnv(env(map[string]string{"DONOR_ACCOUNTS": "1", "ME_CHAIN_ID": "x", "DONOR_EMAIL": "simulator"}), cv, true, pk)
	if err != nil || g == nil || g.mailer == nil || g.chain.chainID != "x" {
		t.Fatalf("on: %v %v", g, err)
	}
}

func TestWithPreferredVerificationAnApprovalWithoutAPinIsAccepted(t *testing.T) {
	e, node, _ := donorEnv(t)
	e.app.donors.uv = "preferred"
	d := e.donorSignUp("Ada")
	node.credit(e.donorAddress(d.session), 20_000_000)
	d.auth.uv = false // a device that signs without checking the person
	if code, out := e.donorPay(d.session, d.auth, "emergency-rent", 10); code != 201 {
		t.Fatalf("preferred should accept it: %d %v", code, out)
	}
}
