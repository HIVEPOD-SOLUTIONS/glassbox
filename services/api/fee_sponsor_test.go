package main

import (
	"math/big"
	"strings"
	"testing"
	"time"
)

func sponsorOf(mode string, units, daily int64) feeSponsor {
	return feeSponsor{mode: mode, units: big.NewInt(units), dailyUnits: big.NewInt(daily), grantTerm: 30 * 24 * time.Hour}
}

// A donor with the stablecoin and no fee coin, a funded ramp reserve (it pays the sponsorship), and a sponsor of the given kind.
func sponsoredDonor(t *testing.T, mode string, units, daily int64) (*env, *giftNode, donorAcct, string, string) {
	t.Helper()
	e, node, _, reserve := rampSetup(t)
	node.token = testToken
	node.creditToken(reserve, 5_000_000_000)
	e.app.giftWallets.feeDenom = "umec"
	e.app.giftWallets.sponsor = sponsorOf(mode, units, daily)
	d := e.donorSignUp("Ada")
	addr := e.donorAddress(d.session)
	node.creditToken(addr, 50_000_000)
	return e, node, d, addr, reserve
}

func (e *env) nativeOf(node *giftNode, addr string) int64 {
	node.mu.Lock()
	defer node.mu.Unlock()
	if node.balances[addr] == nil {
		return 0
	}
	return node.balances[addr].Int64()
}

func (e *env) sponsorships(status string) int {
	return e.count(`SELECT count(*) FROM donor_fee_sponsorships WHERE status='` + status + `'`)
}

func TestADripGivesAWalletThatHoldsOnlyTheStablecoinTheFeeCoinToPay(t *testing.T) {
	e, node, d, addr, reserve := sponsoredDonor(t, "drip", 200_000, 1_000_000)
	before := e.nativeOf(node, reserve)
	code, out := e.donorPay(d.session, d.auth, "emergency-rent", 10)
	e.expect(201, code, out, "pay")
	// The reserve sent the drip (one send), then the wallet paid the gift (one more): the wallet is left with the drip less one fee.
	if got := e.nativeOf(node, addr); got != 200_000-10_000 {
		t.Fatalf("the wallet holds %d umec, want the drip less one fee", got)
	}
	if got := e.nativeOf(node, reserve); got != before-200_000-10_000 {
		t.Fatalf("the reserve holds %d umec (was %d): the drip and its fee should have left", got, before)
	}
	if node.sent != 2 || e.sponsorships("done") != 1 {
		t.Fatalf("%d sends and %d sponsorships", node.sent, e.sponsorships("done"))
	}
	var kind, tx string
	e.queryRow(`SELECT kind, tx FROM donor_fee_sponsorships`, &kind, &tx)
	if kind != "drip" || len(tx) != 64 {
		t.Fatalf("recorded %q %q", kind, tx)
	}
	// A wallet that is not short is not sponsored again.
	if code, out := e.donorPay(d.session, d.auth, "emergency-rent", 5); code != 201 {
		t.Fatalf("second gift: %d %v", code, out)
	}
	if e.sponsorships("done") != 1 {
		t.Fatalf("a wallet with enough was sponsored again")
	}
}

func TestADripIsLimitedPerDonorAndPerDay(t *testing.T) {
	e, node, d, addr, _ := sponsoredDonor(t, "drip", 200_000, 250_000)
	begin := func(sess string) (int, map[string]any) {
		return e.call("POST", "/v1/donor/pay/begin", dH(sess), map[string]any{"program": "emergency-rent", "amount": 10})
	}
	if code, out := begin(d.session); code != 200 {
		t.Fatalf("first begin: %d %v", code, out)
	}
	if e.sponsorships("done") != 1 {
		t.Fatal("no drip was made")
	}
	// The wallet spends it elsewhere; it is short again, but one drip was made for this donor within the hour.
	node.mu.Lock()
	node.balances[addr] = big.NewInt(0)
	node.mu.Unlock()
	sent := node.sent
	code, out := begin(d.session)
	if code != 409 || out["fee_shortfall_units"] != "10000" || node.sent != sent {
		t.Fatalf("a second drip inside the cooldown: %d %v, sends %d -> %d", code, out, sent, node.sent)
	}
	// Another donor: the day's total would pass its limit, so none is made.
	b := e.donorSignUp("Bo")
	node.creditToken(e.donorAddress(b.session), 50_000_000)
	sent = node.sent
	code, out = begin(b.session)
	if code != 409 || node.sent != sent || e.sponsorships("done") != 1 {
		t.Fatalf("over the daily limit: %d %v, sends %d -> %d, %d sponsorships", code, out, sent, node.sent, e.sponsorships("done"))
	}
}

func TestADripThatMayBePendingBlocksAnotherUntilAPersonLooks(t *testing.T) {
	e, node, d, addr, _ := sponsoredDonor(t, "drip", 200_000, 1_000_000)
	node.hold = true // the node accepts the transaction but never shows it in a block
	e.call("POST", "/v1/donor/pay/begin", dH(d.session), map[string]any{"program": "emergency-rent", "amount": 10})
	if got := e.sponsorships("needs_review"); got != 1 {
		t.Fatalf("%d sponsorships need review", got)
	}
	node.mu.Lock()
	node.balances[addr] = big.NewInt(0)
	node.mu.Unlock()
	sent := node.sent
	e.call("POST", "/v1/donor/pay/begin", dH(d.session), map[string]any{"program": "emergency-rent", "amount": 10})
	if node.sent != sent {
		t.Fatalf("a second drip was sent while the first may be pending")
	}
}

func TestAFeeGrantLetsAWalletWithNoFeeCoinPayAndChargesTheReserve(t *testing.T) {
	e, node, d, addr, reserve := sponsoredDonor(t, "grant", 100_000, 1_000_000)
	reserveBefore := e.nativeOf(node, reserve)
	code, out := e.donorPay(d.session, d.auth, "emergency-rent", 10)
	e.expect(201, code, out, "pay")
	// The wallet never held a fee coin and still paid: its fee came from the reserve's grant, which was made first.
	if got := e.nativeOf(node, addr); got != 0 {
		t.Fatalf("the wallet holds %d umec: its own coin paid the fee", got)
	}
	if left := node.allowanceOf(reserve, addr); left == nil || left.Int64() != 100_000-10_000 {
		t.Fatalf("allowance left %v, want 90000", left)
	}
	if got := e.nativeOf(node, reserve); got != reserveBefore-10_000-10_000 { // the grant transaction's fee and the gift's
		t.Fatalf("the reserve holds %d umec (was %d)", got, reserveBefore)
	}
	var gift giftTx
	for _, x := range node.txs {
		if x.tokenOp == "send" {
			gift = x
		}
	}
	if gift.granter != reserve || gift.sender != addr || gift.amount != "10000000" {
		t.Fatalf("the gift's transaction %+v", gift)
	}
	me := e.donorMe(d.session)["wallet"].(map[string]any)
	if me["fee_sponsored"] != "grant" || me["fee_granted"] != true || me["fee_balance_units"] != "0" {
		t.Fatalf("wallet %v", me)
	}
	// A second gift uses the same grant: no new one is made.
	if code, out := e.donorPay(d.session, d.auth, "emergency-rent", 5); code != 201 {
		t.Fatalf("second gift: %d %v", code, out)
	}
	if e.sponsorships("done") != 1 || node.allowanceOf(reserve, addr).Int64() != 80_000 {
		t.Fatalf("%d grants, allowance %v", e.sponsorships("done"), node.allowanceOf(reserve, addr))
	}
}

func TestASpentFeeGrantIsRenewedAndACashOutCanUseIt(t *testing.T) {
	e, node, d, addr, reserve := sponsoredDonor(t, "grant", 100_000, 1_000_000)
	if code, out := e.donorPay(d.session, d.auth, "emergency-rent", 1); code != 201 {
		t.Fatalf("first gift: %d %v", code, out)
	}
	// Run the allowance down below one fee; the next payment revokes it and grants a fresh one (an hour on, past the cooldown).
	node.mu.Lock()
	node.allow[reserve+"|"+addr] = big.NewInt(5_000)
	node.mu.Unlock()
	e.sql(`UPDATE donor_fee_sponsorships SET created_at = now() - interval '2 hours'`)
	code, out := e.cashout(d.session, d.auth, 5, "+254700000002")
	e.expect(201, code, out, "cash-out")
	if out["status"] != "completed" {
		t.Fatalf("order %v", out)
	}
	if left := node.allowanceOf(reserve, addr); left == nil || left.Int64() != 100_000-10_000 {
		t.Fatalf("the renewed allowance %v", left)
	}
	if e.sponsorships("done") != 2 || e.nativeOf(node, addr) != 0 {
		t.Fatalf("%d grants; wallet holds %d umec", e.sponsorships("done"), e.nativeOf(node, addr))
	}
}

func TestNothingIsSponsoredForANativeTreasuryOrWhenOff(t *testing.T) {
	// A native treasury whose asset is the fee coin: one balance, nothing to cover.
	e, node, _, reserve := rampSetup(t)
	e.app.giftWallets.sponsor = sponsorOf("drip", 200_000, 1_000_000)
	d := e.donorSignUp("Ada")
	node.credit(e.donorAddress(d.session), 20_000_000)
	if code, out := e.donorPay(d.session, d.auth, "emergency-rent", 10); code != 201 {
		t.Fatalf("pay: %d %v", code, out)
	}
	if e.sponsorships("done")+e.sponsorships("failed") != 0 {
		t.Fatal("a native treasury's donor was sponsored")
	}
	// A stablecoin treasury with the sponsor off: the donor is told what is missing.
	e2, node2, d2, addr2, _ := sponsoredDonor(t, "drip", 200_000, 1_000_000)
	e2.app.giftWallets.sponsor = feeSponsor{}
	code, out := e2.call("POST", "/v1/donor/pay/begin", dH(d2.session), map[string]any{"program": "emergency-rent", "amount": 10})
	if code != 409 || out["fee_shortfall_units"] != "10000" || e2.nativeOf(node2, addr2) != 0 {
		t.Fatalf("sponsor off: %d %v", code, out)
	}
	_ = reserve
}

func TestFeeSponsorSettingsFromTheEnvironment(t *testing.T) {
	env := func(kv ...string) func(string) string {
		m := map[string]string{}
		for i := 0; i+1 < len(kv); i += 2 {
			m[kv[i]] = kv[i+1]
		}
		return func(k string) string { return m[k] }
	}
	if s, err := feeSponsorFromEnv(env(), "10000"); err != nil || s.on() {
		t.Fatalf("off by default: %+v %v", s, err)
	}
	s, err := feeSponsorFromEnv(env("DONOR_FEE_SPONSOR", "grant"), "10000")
	if err != nil || s.units.Int64() != 500_000 || s.dailyUnits.Int64() != 50_000_000 || s.grantTerm != 30*24*time.Hour {
		t.Fatalf("grant defaults: %+v %v", s, err)
	}
	s, err = feeSponsorFromEnv(env("DONOR_FEE_SPONSOR", "drip", "DONOR_FEE_SPONSOR_UNITS", "300000", "DONOR_FEE_GRANT_DAYS", "7"), "10000")
	if err != nil || s.units.Int64() != 300_000 || s.grantTerm != 7*24*time.Hour {
		t.Fatalf("drip: %+v %v", s, err)
	}
	for name, kv := range map[string][]string{
		"unknown mode":         {"DONOR_FEE_SPONSOR", "airdrop"},
		"units below a fee":    {"DONOR_FEE_SPONSOR", "drip", "DONOR_FEE_SPONSOR_UNITS", "5"},
		"not a number":         {"DONOR_FEE_SPONSOR", "drip", "DONOR_FEE_SPONSOR_UNITS", "lots"},
		"daily below one":      {"DONOR_FEE_SPONSOR", "drip", "DONOR_FEE_SPONSOR_DAILY_UNITS", "10"},
		"term over a year":     {"DONOR_FEE_SPONSOR", "grant", "DONOR_FEE_GRANT_DAYS", "400"},
		"term not a number":    {"DONOR_FEE_SPONSOR", "grant", "DONOR_FEE_GRANT_DAYS", "soon"},
		"negative daily units": {"DONOR_FEE_SPONSOR", "drip", "DONOR_FEE_SPONSOR_DAILY_UNITS", "-5"},
	} {
		if _, err := feeSponsorFromEnv(env(kv...), "10000"); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	_ = strings.ToUpper
}

// A native stablecoin: a bank denom that is not the fee coin. The treasury holds uusd; wallets pay fees in umec.
func TestANativeBankDenomStablecoinNeedsItsOwnFeeCoinToo(t *testing.T) {
	e, node, _ := donorEnv(t)
	node.stableDenom = "uusd"
	e.app.giftWallets.feeDenom = "umec"
	d := e.donorSignUp("Ada")
	addr := e.donorAddress(d.session)
	node.creditStable(addr, 50_000_000)
	w := e.donorMe(d.session)["wallet"].(map[string]any)
	if w["denom"] != "uusd" || w["balance_units"] != "50000000" || w["fee_denom"] != "umec" || w["fee_balance_units"] != "0" || w["token"] != nil {
		t.Fatalf("wallet %v", w)
	}
	code, out := e.call("POST", "/v1/donor/pay/begin", dH(d.session), map[string]any{"program": "emergency-rent", "amount": 10})
	if code != 409 || out["shortfall_units"] != "0" || out["fee_shortfall_units"] != "10000" || out["denom"] != "uusd" {
		t.Fatalf("no fee coin: %d %v", code, out)
	}
	node.credit(addr, 70_000)
	code, out = e.donorPay(d.session, d.auth, "emergency-rent", 10)
	e.expect(201, code, out, "pay")
	var tx giftTx
	for _, x := range node.txs {
		tx = x
	}
	if tx.contract != testTreasury || tx.denom != "uusd" || tx.amount != "10000000" || tx.tokenOp != "" {
		t.Fatalf("the deposit %+v", tx)
	}
	node.mu.Lock()
	stable, treasury, native := node.stableOf(addr).Int64(), node.stableOf(testTreasury).Int64(), node.balances[addr].Int64()
	node.mu.Unlock()
	if stable != 40_000_000 || treasury != 10_000_000 || native != 60_000 {
		t.Fatalf("uusd: wallet %d, treasury %d; umec left %d", stable, treasury, native)
	}
	// One-time addresses need both coins sent to them: not offered.
	if code, out := e.call("POST", "/v1/donations/wallet", nil, map[string]any{"program": "emergency-rent", "amount": 10}); code != 409 {
		t.Fatalf("one-time address: %d %v", code, out)
	}
	_, info := e.call("GET", "/v1/donations/chain", nil, nil)
	if info["gift_wallets"] != false || info["denom"] != "uusd" {
		t.Fatalf("info %v", info)
	}
}

func TestANativeStablecoinTopUpAndCashOutMoveTheBankDenom(t *testing.T) {
	e, node, _, reserve := rampSetup(t)
	node.stableDenom = "uusd"
	node.creditStable(reserve, 5_000_000_000)
	e.app.giftWallets.feeDenom = "umec"
	d := e.donorSignUp("Ada")
	wallet := e.donorAddress(d.session)
	code, out := e.topup(d.session, 10, "+254700000001")
	e.expect(201, code, out, "topup")
	code, out = e.approve(d.session, out["id"].(string))
	e.expect(200, code, out, "approve")
	node.mu.Lock()
	got := node.stableOf(wallet).Int64()
	node.mu.Unlock()
	if out["status"] != "completed" || got != 10_000_000 {
		t.Fatalf("top-up %v, wallet holds %d uusd", out["status"], got)
	}
	// The wallet has uusd and no umec: a cash-out is refused for the fee, then goes through once it has some.
	if code, out := e.cashout(d.session, d.auth, 5, "+254700000002"); code != 409 || !strings.Contains(out["error"].(string), "umec") {
		t.Fatalf("no fee coin: %d %v", code, out)
	}
	node.credit(wallet, 50_000)
	code, out = e.cashout(d.session, d.auth, 5, "+254700000002")
	e.expect(201, code, out, "cashout")
	node.mu.Lock()
	w2, r2 := node.stableOf(wallet).Int64(), node.stableOf(reserve).Int64()
	node.mu.Unlock()
	if out["status"] != "completed" || w2 != 5_000_000 || r2 != 5_000_000_000-10_000_000+5_000_000 {
		t.Fatalf("cash-out %v: wallet %d uusd, reserve %d", out["status"], w2, r2)
	}
}
