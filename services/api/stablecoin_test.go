package main

import (
	"strings"
	"testing"
)

const testToken = "me1stablecointokencontractaddressxxxxxxxxxxxxxxx"

// A treasury that holds a stablecoin: a donor's wallet holds the token for the gift and the native coin for the network fee, and a gift is the
// token's Send into the treasury.
func tokenDonor(t *testing.T) (*env, *giftNode, donorAcct, string) {
	t.Helper()
	e, node, _ := donorEnv(t)
	node.token = testToken
	e.app.giftWallets.feeDenom = "umec"
	d := e.donorSignUp("Ada")
	return e, node, d, e.donorAddress(d.session)
}

func TestADonorWalletShowsTheStablecoinAndTheNativeFeeCoinSeparately(t *testing.T) {
	e, node, d, addr := tokenDonor(t)
	node.creditToken(addr, 50_000_000)
	node.credit(addr, 70_000)
	w := e.donorMe(d.session)["wallet"].(map[string]any)
	if w["denom"] != "tUSD" || w["balance_units"] != "50000000" || w["balance_usd"] != "50.00" || w["token"] != testToken || w["fee_denom"] != "umec" || w["fee_balance_units"] != "70000" {
		t.Fatalf("wallet %v", w)
	}
}

func TestAStablecoinGiftNeedsTheTokenAndANativeFeeAndSaysWhichIsShort(t *testing.T) {
	e, node, d, addr := tokenDonor(t)
	// Neither: both are named.
	code, out := e.call("POST", "/v1/donor/pay/begin", dH(d.session), map[string]any{"program": "emergency-rent", "amount": 10})
	if code != 409 || out["shortfall_units"] != "10000000" || out["fee_shortfall_units"] != "10000" || out["denom"] != "tUSD" || out["fee_denom"] != "umec" {
		t.Fatalf("empty wallet: %d %v", code, out)
	}
	// All the token a gift needs but no native coin for the fee: the token cannot pay it.
	node.creditToken(addr, 50_000_000)
	code, out = e.call("POST", "/v1/donor/pay/begin", dH(d.session), map[string]any{"program": "emergency-rent", "amount": 10})
	if code != 409 || out["shortfall_units"] != "0" || out["fee_shortfall_units"] != "10000" || !strings.Contains(out["error"].(string), "umec") {
		t.Fatalf("no fee coin: %d %v", code, out)
	}
	if node.sent != 0 {
		t.Fatalf("%d transactions were sent for refused payments", node.sent)
	}
}

func TestADonorGivesAStablecoinGiftWithOneApprovalAndTheTreasuryHoldsTheToken(t *testing.T) {
	e, node, d, addr := tokenDonor(t)
	node.creditToken(addr, 50_000_000)
	node.credit(addr, 70_000)
	code, out := e.donorPay(d.session, d.auth, "emergency-rent", 10)
	e.expect(201, code, out, "pay")
	if out["status"] != "recorded" || out["amount_usd"] != "10.00" || out["program"] != "emergency-rent" || out["tx_hash"] == "" {
		t.Fatalf("paid %v", out)
	}
	// The deposit is the token's Send, to the treasury, with the gift and the donation reference in the hook, and no native funds.
	var tx giftTx
	for _, x := range node.txs {
		tx = x
	}
	if tx.tokenOp != "send" || tx.contract != testToken || tx.recip != testTreasury || tx.sender != addr || tx.amount != "10000000" || tx.program != "emergency-rent" || !strings.HasPrefix(tx.ref, "dw_") {
		t.Fatalf("deposit %+v", tx)
	}
	node.mu.Lock()
	donorTok, treasuryTok, donorNative := node.tokenOf(addr).Int64(), node.tokenOf(testTreasury).Int64(), node.balances[addr].Int64()
	node.mu.Unlock()
	if donorTok != 40_000_000 || treasuryTok != 10_000_000 || donorNative != 60_000 {
		t.Fatalf("token: donor %d, treasury %d; native fee left %d", donorTok, treasuryTok, donorNative)
	}
	var cents int64
	e.queryRow(`SELECT amount_cents FROM donor_payments`, &cents)
	if cents != 1000 {
		t.Fatalf("%d cents recorded", cents)
	}
}

func TestADepositIsRecordedOnlyInTheTreasurysOwnToken(t *testing.T) {
	e, node, _ := donorEnv(t)
	node.token = testToken
	mk := func(contract string) string {
		tx := giftTx{hash: strings.ToUpper(strings.Repeat("a", 63) + string(rune('0'+len(node.txs)))), sender: "me1someone", contract: contract, tokenOp: "send", recip: testTreasury,
			amount: "7000000", ref: "dw_x", program: "emergency-rent"}
		node.txs[tx.hash] = tx
		return tx.hash
	}
	// A token that is not the treasury's names itself in the event: refused.
	code, out := e.call("POST", "/v1/donations/chain", nil, map[string]any{"tx_hash": mk("me1someothertokenxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx")})
	if code != 422 {
		t.Fatalf("another token's deposit: %d %v", code, out)
	}
	code, out = e.call("POST", "/v1/donations/chain", nil, map[string]any{"tx_hash": mk(testToken)})
	e.expect(201, code, out, "the treasury's own token")
	if out["amount_usd"] != "7.00" || out["program"] != "emergency-rent" {
		t.Fatalf("recorded %v", out)
	}
}

func TestOneTimeAddressesAreNotOfferedWhileTheTreasuryHoldsAStablecoin(t *testing.T) {
	e, node := giftSetup(t)
	node.token = testToken
	code, out := e.call("POST", "/v1/donations/wallet", nil, map[string]any{"program": "emergency-rent", "amount": 10})
	if code != 409 || !strings.Contains(out["error"].(string), "tUSD") {
		t.Fatalf("%d %v", code, out)
	}
	_, info := e.call("GET", "/v1/donations/chain", nil, nil)
	if info["token_contract"] != testToken || info["gift_wallets"] != false {
		t.Fatalf("info %v", info)
	}
}

func TestAStablecoinTopUpSendsTheTokenAndANeedsNativeFeeInTheReserve(t *testing.T) {
	e, node, _, reserve := rampSetup(t)
	node.token = testToken
	e.app.giftWallets.feeDenom = "umec"
	d := e.donorSignUp("Ada")
	wallet := e.donorAddress(d.session)
	// The reserve holds native coin for fees but no token yet: the donor is told it has run out.
	code, out := e.topup(d.session, 10, "+254700000001")
	if code != 503 || !strings.Contains(out["error"].(string), "tUSD") {
		t.Fatalf("an empty token reserve: %d %v", code, out)
	}
	node.creditToken(reserve, 5_000_000_000)
	code, out = e.topup(d.session, 10, "+254700000001")
	e.expect(201, code, out, "topup")
	id := out["id"].(string)
	code, out = e.approve(d.session, id)
	e.expect(200, code, out, "approve")
	if out["status"] != "completed" {
		t.Fatalf("after approval: %v", out)
	}
	node.mu.Lock()
	got, left := node.tokenOf(wallet).Int64(), node.tokenOf(reserve).Int64()
	node.mu.Unlock()
	if got != 10_000_000 || left != 5_000_000_000-10_000_000 || node.sent != 1 {
		t.Fatalf("wallet holds %d tokens, reserve %d, sends %d", got, left, node.sent)
	}
	for _, x := range node.txs {
		if x.tokenOp != "transfer" || x.contract != testToken || x.sender != reserve || x.recip != wallet || x.amount != "10000000" {
			t.Fatalf("transfer %+v", x)
		}
	}
	// A second look changes nothing.
	e.call("GET", "/v1/donor/ramp/orders/"+id, dH(d.session), nil)
	if node.sent != 1 {
		t.Fatalf("a finished order sent again: %d", node.sent)
	}
}

func TestAStablecoinCashOutReturnsTheTokenToTheReserve(t *testing.T) {
	e, node, _, reserve := rampSetup(t)
	node.token = testToken
	e.app.giftWallets.feeDenom = "umec"
	d := e.donorSignUp("Ada")
	wallet := e.donorAddress(d.session)
	node.creditToken(wallet, 20_000_000)
	// Tokens alone cannot pay the fee.
	code, out := e.cashout(d.session, d.auth, 10, "+254700000002")
	if code != 409 || !strings.Contains(out["error"].(string), "umec") {
		t.Fatalf("no fee coin: %d %v", code, out)
	}
	node.credit(wallet, 50_000)
	code, out = e.cashout(d.session, d.auth, 10, "+254700000002")
	e.expect(201, code, out, "cashout")
	if out["status"] != "completed" {
		t.Fatalf("order %v", out)
	}
	node.mu.Lock()
	w, r := node.tokenOf(wallet).Int64(), node.tokenOf(reserve).Int64()
	node.mu.Unlock()
	if w != 10_000_000 || r != 10_000_000 {
		t.Fatalf("wallet holds %d tokens, reserve %d", w, r)
	}
	if n := e.count(`SELECT count(*) FROM ramp_sim_requests WHERE kind='disburse' AND state='paid'`); n != 1 {
		t.Fatalf("%d disbursements", n)
	}
}

func TestAStablecoinTreasuryNeedsAFeeCoinConfigured(t *testing.T) {
	e, node, d, addr := tokenDonor(t)
	e.app.giftWallets.feeDenom = "" // ME_FEE_DENOM unset
	node.creditToken(addr, 50_000_000)
	node.credit(addr, 70_000)
	code, out := e.call("POST", "/v1/donor/pay/begin", dH(d.session), map[string]any{"program": "emergency-rent", "amount": 10})
	if code == 200 || code == 201 {
		t.Fatalf("a payment began with no fee coin configured: %d %v", code, out)
	}
}

// The public treasury totals come from the charity's records; what the contract holds is read from the chain and shown beside them, so a
// reader can see the two side by side.
func TestTheTreasuryShowsWhatTheContractHoldsBesideTheRecords(t *testing.T) {
	e, node, _, _ := tokenDonor(t)
	node.creditToken(testTreasury, 4_000_000)
	code, out := e.call("GET", "/v1/treasury", nil, nil)
	if code != 200 {
		t.Fatalf("%d %v", code, out)
	}
	oc, _ := out["on_chain"].(map[string]any)
	if oc == nil || oc["asset"] != "tUSD" || oc["units"] != "4000000" || oc["balance"] != 4.0 || oc["contract"] != testTreasury {
		t.Fatalf("on_chain %v", out["on_chain"])
	}
	if _, ok := out["donated"]; !ok {
		t.Fatalf("the records' totals are gone: %v", out)
	}
	// With no chain to ask, the records are shown alone.
	e.app.chainVerify = nil
	_, out = e.call("GET", "/v1/treasury", nil, nil)
	if out["on_chain"] != nil {
		t.Fatalf("on_chain without a chain: %v", out["on_chain"])
	}
}
