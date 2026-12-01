package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"glassbox/lib"
	"glassbox/lib/chain"
	"glassbox/lib/chain/chaintest"
)

const (
	meChainID  = "test-chain-1"
	mePrefix   = "tst"
	meDenom    = "utok"
	meFee      = "2500"
	meGas      = uint64(300000)
	meContract = "tst1treasurycontract"
	meToken    = "int-token"
	agentKey   = "c9afa9d845ba75166b5c215767b1d6934e50c3db36e89b127b8a622b120f6721"
)

// meRig is the gateway on the ME rail against a fake chain node and the fake case API.
type meRig struct {
	*rig
	node   *chaintest.Node
	client *chain.Client
	// what the fake treasury answers to the `payout` query: "null" (unpaid) until a test sets it
	payoutAnswer string
}

func newMERig(t *testing.T, apiToken string) *meRig {
	t.Helper()
	node := chaintest.New(meChainID, mePrefix, meDenom, meFee, meGas)
	t.Cleanup(node.Close)
	key, _ := hex.DecodeString(agentKey)
	cl, err := chain.NewClient(chain.Config{RESTURL: node.URL, ChainID: meChainID, Bech32Prefix: mePrefix, FeeDenom: meDenom, FeeAmount: meFee,
		GasLimit: meGas, PrivateKey: key, PollInterval: 5 * time.Millisecond, PollTimeout: 400 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	node.AddAccount(cl.Address(), 12, 3)
	r := newRigConn(t, payCaps, func(apiURL string) PayoutConnector {
		return MEConnector{Chain: cl, Contract: meContract, APIURL: apiURL, Token: apiToken}
	})
	r.api.chainToken = meToken
	m := &meRig{rig: r, node: node, client: cl, payoutAnswer: "null"}
	node.SetSmart(meContract, func([]byte) ([]byte, error) { return []byte(m.payoutAnswer), nil })
	return m
}

func chainPayout(cents uint64, recipient string) string {
	return fmt.Sprintf(`{"amount_cents":%d,"amount":"%d0000","recipient":%q,"delegation_id":"dlg_1","time":"1796000000000000000"}`, cents, cents, recipient)
}

var testSalt = bytes.Repeat([]byte{7}, 32)

const testRecipient = "tst1recipientaddressxyz0123456789"

// approveFor registers a recipient on the API side and an approval whose commitment is the one the
// API would compute for it.
func (m *meRig) approveFor(caseID string, usd float64, addr string, salt []byte) lib.Approval {
	m.api.recipients[caseID] = chainRec{Recipient: addr, Salt: base64.StdEncoding.EncodeToString(salt)}
	return m.approve(caseID, usd, chain.RecipientCommitment(salt, addr, caseID))
}

func (m *meRig) assertFailed(code int, out map[string]any, caseID string) {
	m.t.Helper()
	if code != http.StatusBadGateway {
		m.t.Fatalf("want 502, got %d %v", code, out)
	}
	if _, has := out["tx_ref"]; has {
		m.t.Fatalf("a failed payout returned a reference: %v", out)
	}
	if m.api.payouts[caseID] != "failed" {
		m.t.Fatalf("payout row is %q, want failed", m.api.payouts[caseID])
	}
	for _, ty := range m.types() {
		if ty == "payout.sent" {
			m.t.Fatal("a payout.sent record was logged for a failed payout")
		}
	}
}

func TestMEPayProducesExactlyTheTreasuryMessage(t *testing.T) {
	m := newMERig(t, meToken)
	ap := m.approveFor("case_1", 180, testRecipient, testSalt)
	code, out := m.call(m.token, "treasury", payArgs(ap))
	if code != 200 || out["status"] != "sent" {
		t.Fatalf("pay: %d %v", code, out)
	}
	if p := m.node.Problems(); len(p) != 0 {
		t.Fatalf("node found problems: %v", p)
	}
	txs := m.node.Submitted()
	if len(txs) != 1 {
		t.Fatalf("%d transactions", len(txs))
	}
	tx := txs[0]
	if out["tx_ref"] != tx.Hash {
		t.Fatalf("reference %v is not the node's tx hash %s", out["tx_ref"], tx.Hash)
	}
	if m.api.payouts["case_1"] != "sent" {
		t.Fatalf("payout row: %q", m.api.payouts["case_1"])
	}
	if tx.Sender != m.client.Address() || tx.Contract != meContract || len(tx.Funds) != 0 {
		t.Fatalf("tx: sender %s contract %s funds %v", tx.Sender, tx.Contract, tx.Funds)
	}
	want, err := chain.PayMsg(ap, testRecipient, testSalt, "case_1", "dlg_1")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(tx.Msg, want) {
		t.Fatalf("message differs from lib/chain's builder:\n got %s\nwant %s", tx.Msg, want)
	}

	// The commitment relationship the treasury checks, read back out of the submitted bytes:
	// sha256(salt || recipient || case_id) equals the approval's commitment.
	var m2 struct {
		Pay struct {
			CaseID       string `json:"case_id"`
			Recipient    string `json:"recipient"`
			Salt         []byte `json:"salt"`
			DelegationID string `json:"delegation_id"`
			Approval     struct {
				RecipientCommitment string `json:"recipient_commitment"`
			} `json:"approval"`
		} `json:"pay"`
	}
	if err := json.Unmarshal(tx.Msg, &m2); err != nil {
		t.Fatal(err)
	}
	h := sha256.New()
	h.Write(m2.Pay.Salt)
	h.Write([]byte(m2.Pay.Recipient))
	h.Write([]byte(m2.Pay.CaseID))
	if got := "sha256:" + hex.EncodeToString(h.Sum(nil)); got != m2.Pay.Approval.RecipientCommitment || got != ap.RecipientCommitment {
		t.Fatalf("commitment %s does not match approval %s", got, ap.RecipientCommitment)
	}
	if m2.Pay.DelegationID != "dlg_1" {
		t.Fatalf("delegation id %q", m2.Pay.DelegationID)
	}
	// And the log has the payout with the on-chain reference.
	if got := m.types(); len(got) != 2 || got[0] != "payout.sent" {
		t.Fatalf("log: %v", got)
	}
}

func TestMEPayFailuresReturnNoReference(t *testing.T) {
	type tc struct {
		name  string
		setup func(m *meRig)
		token string
	}
	cases := []tc{
		{name: "API has no payout address (404)", setup: func(m *meRig) { delete(m.api.recipients, "case_1") }},
		{name: "API refuses the internal token (401)", token: "wrong"},
		{name: "recipient or salt does not match the approval", setup: func(m *meRig) {
			m.api.recipients["case_1"] = chainRec{Recipient: testRecipient, Salt: base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{9}, 32))}
		}},
		{name: "node rejects the broadcast", setup: func(m *meRig) { m.node.BroadcastCode, m.node.BroadcastLog = 5, "insufficient fee" }},
		{name: "tx fails in the block", setup: func(m *meRig) { m.node.DeliverCode, m.node.DeliverLog = 9, "treasury: not the delegation's agent" }},
		{name: "agent account does not exist on chain", setup: func(m *meRig) { delete(m.node.Accounts, m.client.Address()) }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			tok := c.token
			if tok == "" {
				tok = meToken
			}
			m := newMERig(t, tok)
			ap := m.approveFor("case_1", 180, testRecipient, testSalt)
			if c.setup != nil {
				c.setup(m)
			}
			code, out := m.call(m.token, "treasury", payArgs(ap))
			m.assertFailed(code, out, "case_1")
			if !strings.Contains(out["error"].(string), "payout failed") {
				t.Fatalf("error: %v", out)
			}
			// Whatever was broadcast, the failure never leaks the key.
			if strings.Contains(out["error"].(string), agentKey) {
				t.Fatal("error contains the key")
			}
		})
	}
}

// A payment that was broadcast but not seen in a block may still land. Recording it as failed would
// free its money in the pool and let the case be paid again; it stays pending until the chain says.
func TestMEUnknownOutcomeStaysPendingAndIsNeverRecordedAsFailed(t *testing.T) {
	m := newMERig(t, meToken)
	ap := m.approveFor("case_1", 180, testRecipient, testSalt)
	m.node.SetNeverInclude(true)
	code, out := m.call(m.token, "treasury", payArgs(ap))
	if code != http.StatusGatewayTimeout || !strings.Contains(out["error"].(string), "outcome unknown") {
		t.Fatalf("%d %v", code, out)
	}
	if got := m.api.payouts["case_1"]; got != "pending" {
		t.Fatalf("an unknown outcome must leave the payout pending, it is %q", got)
	}
	for _, ty := range m.types() {
		if ty == "payout.sent" {
			t.Fatal("a payout.sent record was logged although the outcome is unknown")
		}
	}
}

// A payout still pending is in flight (its call may be running): a second attempt is refused. One
// that has sat pending longer than any call takes has lost its call, and is resumed: the chain is
// asked first, so a payment that did land is adopted and never repeated.
func TestMEPendingPayoutResumesOnlyWhenStale(t *testing.T) {
	m := newMERig(t, meToken)
	ap := m.approveFor("case_1", 180, testRecipient, testSalt)
	m.node.SetNeverInclude(true)
	if code, out := m.call(m.token, "treasury", payArgs(ap)); code != http.StatusGatewayTimeout {
		t.Fatalf("first attempt: %d %v", code, out)
	}
	first := m.node.Submitted()[0].Hash

	// the payment lands later
	m.node.SetNeverInclude(false)
	m.payoutAnswer = chainPayout(18000, testRecipient)

	m.api.pendingAge["case_1"] = 30
	code, out := m.call(m.token, "treasury", payArgs(ap))
	if code != http.StatusConflict || !strings.Contains(out["error"].(string), "in flight") {
		t.Fatalf("a payout pending for 30 s is in flight: %d %v", code, out)
	}
	if len(m.node.Submitted()) != 1 {
		t.Fatalf("an in-flight payout was submitted again (%d)", len(m.node.Submitted()))
	}

	m.api.pendingAge["case_1"] = resumeAfterSecs + 1
	code, out = m.call(m.token, "treasury", payArgs(ap))
	if code != 200 || out["status"] != "sent" || out["tx_ref"] != first {
		t.Fatalf("a stale pending payout must be resumed and adopt the landed payment: %d %v (want %s)", code, out, first)
	}
	if len(m.node.Submitted()) != 1 || m.api.payouts["case_1"] != "sent" {
		t.Fatalf("txs=%d row=%q", len(m.node.Submitted()), m.api.payouts["case_1"])
	}
}

// A payout whose every attempt ends "unknown" must not hold its money for ever, but it may only be
// given up on after a very long time AND when the chain was asked and showed no payment.
func TestMEUnknownOutcomeIsGivenUpOnlyAfterAVeryLongTimeWithTheChainSayingUnpaid(t *testing.T) {
	m := newMERig(t, meToken)
	ap := m.approveFor("case_1", 180, testRecipient, testSalt)
	m.node.SetNeverInclude(true)
	if code, out := m.call(m.token, "treasury", payArgs(ap)); code != http.StatusGatewayTimeout {
		t.Fatalf("first attempt: %d %v", code, out)
	}
	// resumed, but only an hour in: still unknown, still pending
	m.api.pendingAge["case_1"], m.api.pendingTotal["case_1"] = resumeAfterSecs+1, 3600
	if code, out := m.call(m.token, "treasury", payArgs(ap)); code != http.StatusGatewayTimeout || m.api.payouts["case_1"] != "pending" {
		t.Fatalf("an hour in: %d %v row=%q", code, out, m.api.payouts["case_1"])
	}
	// resumed after 7 hours with the chain answering "no payout": ended as failed
	m.api.pendingAge["case_1"], m.api.pendingTotal["case_1"] = resumeAfterSecs+1, giveUpAfterSecs+60
	code, out := m.call(m.token, "treasury", payArgs(ap))
	m.assertFailed(code, out, "case_1")

	// the same long wait but the chain cannot be asked: no basis to say it failed
	m2 := newMERig(t, meToken)
	ap2 := m2.approveFor("case_1", 180, testRecipient, testSalt)
	m2.node.SetSmart(meContract, func([]byte) ([]byte, error) { return nil, errors.New("node is down") })
	m2.api.payouts["case_1"] = "pending"
	m2.api.pendingAge["case_1"], m2.api.pendingTotal["case_1"] = resumeAfterSecs+1, giveUpAfterSecs+60
	if code, _ := m2.call(m2.token, "treasury", payArgs(ap2)); code != http.StatusGatewayTimeout || m2.api.payouts["case_1"] != "pending" {
		t.Fatalf("with the chain unreachable the payout must stay pending: %d row=%q", code, m2.api.payouts["case_1"])
	}
}

func TestMEAgentCannotChooseRecipientSaltAmountOrApproval(t *testing.T) {
	m := newMERig(t, meToken)
	ap := m.approveFor("case_1", 180, testRecipient, testSalt)
	req := payArgs(ap)
	args := req["args"].(map[string]any)
	// Everything an injected agent might try to steer. None of these are inputs to the tool.
	args["recipient"] = "tst1attackerattackerattacker0000"
	args["salt"] = base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{1}, 32))
	args["delegation_id"] = "dlg_evil"
	args["contract"] = "tst1evilcontract"
	args["funds"] = []map[string]string{{"denom": meDenom, "amount": "999999"}}
	args["amount_usd"] = 180.004 // equal to the approval at the cent, so it passes the argument check
	code, out := m.call(m.token, "treasury", req)
	if code != 200 {
		t.Fatalf("pay: %d %v", code, out)
	}
	tx := m.node.Submitted()[0]
	want, _ := chain.PayMsg(ap, testRecipient, testSalt, "case_1", "dlg_1")
	if !bytes.Equal(tx.Msg, want) || tx.Contract != meContract || len(tx.Funds) != 0 {
		t.Fatalf("agent arguments leaked into the transaction:\n got %s\nwant %s", tx.Msg, want)
	}
	if !strings.Contains(string(tx.Msg), `"amount_usd":"180"`) {
		t.Fatalf("amount not taken from the approval: %s", tx.Msg)
	}

	// A different approval blob, or a different commitment, never reaches the chain.
	m2 := newMERig(t, meToken)
	ap2 := m2.approveFor("case_1", 180, testRecipient, testSalt)
	bad := payArgs(ap2)
	forged := ap2
	forged.AmountUSD = 5000
	bad["args"].(map[string]any)["approval"] = forged
	if code, _ := m2.call(m2.token, "treasury", bad); code != http.StatusForbidden || len(m2.node.Submitted()) != 0 {
		t.Fatalf("forged approval: %d, %d txs", code, len(m2.node.Submitted()))
	}
	bad = payArgs(ap2)
	bad["args"].(map[string]any)["recipient_commitment"] = chain.RecipientCommitment(testSalt, "tst1attackerattackerattacker0000", "case_1")
	if code, _ := m2.call(m2.token, "treasury", bad); code != http.StatusForbidden || len(m2.node.Submitted()) != 0 {
		t.Fatalf("redirected commitment: %d, %d txs", code, len(m2.node.Submitted()))
	}
	if m2.api.chainCalls != 0 {
		t.Fatal("the API's recipient endpoint was consulted for a denied call")
	}
}

func TestMEPayWithoutVerifiedApprovalIsRefused(t *testing.T) {
	m := newMERig(t, meToken)
	g := m.g
	fn := g.treasuryPay(MEConnector{Chain: m.client, Contract: meContract, APIURL: "http://127.0.0.1:1", Token: meToken}, lib.DevSigner("payout"))
	args, _ := json.Marshal(map[string]any{"case_id": "case_1", "amount_usd": 1.0, "recipient_commitment": "sha256:x"})
	if _, err := fn(context.Background(), Call{Tool: "treasury.pay", Args: args}); err == nil {
		t.Fatal("tool ran without a gateway-verified approval")
	}
	if len(m.node.Submitted()) != 0 {
		t.Fatal("a transaction was sent")
	}
}

// scriptConn is a connector whose payment succeeds after running a hook (here: the caller giving up).
type scriptConn struct{ hook func() }

func (scriptConn) Rail() string { return "me-treasury" }
func (c scriptConn) Pay(context.Context, PayRequest) (string, error) {
	c.hook()
	return "SCRIPTED-TX", nil
}

// The money has moved when the connector returns. If the caller has given up by then (its deadline
// is shorter than a slow chain), the payout.sent record and the completion must still be written, or
// the row stays pending with the money sent.
func TestMEPayCompletionSurvivesTheCallerGivingUp(t *testing.T) {
	m := newMERig(t, meToken)
	ap := m.approveFor("case_1", 180, testRecipient, testSalt)
	ctx, cancel := context.WithCancel(context.Background())
	fn := m.g.treasuryPay(scriptConn{hook: cancel}, lib.DevSigner("payout"))
	args, _ := json.Marshal(map[string]any{"case_id": "case_1", "amount_usd": ap.AmountUSD, "recipient_commitment": ap.RecipientCommitment})
	out, err := fn(ctx, Call{Tool: "treasury.pay", Args: args, Verified: Verified{Approval: &ap, DelegationID: "dlg_1"}})
	if err != nil {
		t.Fatalf("%v", err)
	}
	if res, _ := out.(map[string]any); res["status"] != "sent" || res["tx_ref"] != "SCRIPTED-TX" {
		t.Fatalf("%v", out)
	}
	if got := m.api.payouts["case_1"]; got != "sent" {
		t.Fatalf("the payout row is %q: the completion was lost when the caller gave up", got)
	}
	if got := m.types(); len(got) == 0 || got[0] != "payout.sent" {
		t.Fatalf("log: %v", got)
	}
}

func TestMEConnectorFromEnv(t *testing.T) {
	good := map[string]string{
		"ME_REST_URL": "http://node.invalid", "ME_CHAIN_ID": meChainID, "ME_BECH32_PREFIX": mePrefix, "ME_FEE_DENOM": meDenom,
		"ME_FEE_AMOUNT": meFee, "ME_GAS_LIMIT": "300000", "ME_TREASURY_CONTRACT": meContract, "ME_AGENT_KEY_HEX": agentKey,
	}
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	c, err := meConnectorFromEnv(env(good), "http://api", meToken)
	if err != nil {
		t.Fatal(err)
	}
	if c.Rail() != "me-treasury" || !strings.HasPrefix(c.Chain.Address(), mePrefix+"1") || c.Contract != meContract {
		t.Fatalf("%+v", c)
	}
	for name := range good {
		m := map[string]string{}
		for k, v := range good {
			if k != name {
				m[k] = v
			}
		}
		_, err := meConnectorFromEnv(env(m), "http://api", meToken)
		if err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("missing %s: error %v should name it", name, err)
		}
	}
	if _, err := meConnectorFromEnv(env(good), "http://api", ""); err == nil || !strings.Contains(err.Error(), "INTERNAL_TOKEN") {
		t.Errorf("missing internal token: %v", err)
	}
	for _, bad := range []string{"zz", agentKey[:62], strings.Repeat("00", 32)} {
		m := map[string]string{}
		for k, v := range good {
			m[k] = v
		}
		m["ME_AGENT_KEY_HEX"] = bad
		if _, err := meConnectorFromEnv(env(m), "http://api", meToken); err == nil || strings.Contains(err.Error(), bad) {
			t.Errorf("bad key %q: %v", bad, err)
		}
	}
	m := map[string]string{}
	for k, v := range good {
		m[k] = v
	}
	m["ME_GAS_LIMIT"] = "0"
	if _, err := meConnectorFromEnv(env(m), "http://api", meToken); err == nil {
		t.Error("zero gas accepted")
	}
}

// A transaction that is slow to confirm: the first attempt fails (the row is marked failed), the
// transaction lands later, and the retry adopts it instead of submitting a second payment.
func TestMESlowConfirmationThenRetryAdoptsTheOriginalTransaction(t *testing.T) {
	m := newMERig(t, meToken)
	ap := m.approveFor("case_1", 180, testRecipient, testSalt)
	m.node.SetNeverInclude(true)
	code, out := m.call(m.token, "treasury", payArgs(ap))
	if code != http.StatusGatewayTimeout || m.api.payouts["case_1"] != "pending" {
		t.Fatalf("the first attempt must end unknown and pending: %d %v row=%q", code, out, m.api.payouts["case_1"])
	}
	if len(m.node.Submitted()) != 1 {
		t.Fatalf("%d txs after the first attempt", len(m.node.Submitted()))
	}
	first := m.node.Submitted()[0].Hash

	// The chain now includes it: the treasury shows the payout, the event search finds the tx.
	m.node.SetNeverInclude(false)
	m.payoutAnswer = chainPayout(18000, testRecipient)
	m.api.pendingAge["case_1"] = resumeAfterSecs + 1 // the first call is long gone
	code, out = m.call(m.token, "treasury", payArgs(ap))
	if code != 200 || out["status"] != "sent" || out["tx_ref"] != first {
		t.Fatalf("retry: %d %v (want tx_ref %s)", code, out, first)
	}
	if len(m.node.Submitted()) != 1 {
		t.Fatalf("the retry submitted another transaction (%d)", len(m.node.Submitted()))
	}
	if m.api.payouts["case_1"] != "sent" {
		t.Fatalf("payout row %q", m.api.payouts["case_1"])
	}
	if got := m.types(); len(got) == 0 || got[0] != "payout.sent" {
		t.Fatalf("log: %v", got)
	}
}

func TestMEPayoutOnChainThatDiffersIsNeverResubmitted(t *testing.T) {
	for name, answer := range map[string]string{
		"other recipient": chainPayout(18000, "tst1someoneelseentirely000000000"),
		"other amount":    chainPayout(19000, testRecipient),
	} {
		t.Run(name, func(t *testing.T) {
			m := newMERig(t, meToken)
			ap := m.approveFor("case_1", 180, testRecipient, testSalt)
			m.payoutAnswer = answer
			for i := 0; i < 2; i++ { // and a retry changes nothing
				code, out := m.call(m.token, "treasury", payArgs(ap))
				m.assertFailed(code, out, "case_1")
				if !strings.Contains(out["error"].(string), "different payout") {
					t.Fatalf("error: %v", out)
				}
			}
			if len(m.node.Submitted()) != 0 {
				t.Fatalf("submitted %d transactions while the chain showed a different payout", len(m.node.Submitted()))
			}
		})
	}
}

func TestMENeverSubmitsWhenTheChainCannotBeAsked(t *testing.T) {
	m := newMERig(t, meToken)
	ap := m.approveFor("case_1", 180, testRecipient, testSalt)
	m.node.SetSmart(meContract, func([]byte) ([]byte, error) { return nil, fmt.Errorf("node is down") })
	code, out := m.call(m.token, "treasury", payArgs(ap))
	// Nothing is submitted, and it is not "failed" either: with the chain unreachable an earlier
	// attempt for this case may have landed, and recording a failure would free its money.
	if code != http.StatusGatewayTimeout || m.api.payouts["case_1"] != "pending" {
		t.Fatalf("want an unknown outcome and a payout left pending: %d %v row=%q", code, out, m.api.payouts["case_1"])
	}
	if len(m.node.Submitted()) != 0 {
		t.Fatal("submitted without being able to check the chain")
	}
}
