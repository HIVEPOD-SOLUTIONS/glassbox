package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

const testTreasury = "me1treasurycontractaddressxxxxxxxxxxxxxxxxxxxxxx"

// fakeNode answers the two REST reads a MEC donation needs: the treasury's config and a transaction by hash.
type fakeNode struct {
	mu   sync.Mutex
	txs  map[string]string // hash -> JSON body of the tx_response
	down bool
}

func (f *fakeNode) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		http.Error(w, "boom", 500)
		return
	}
	switch {
	case strings.Contains(r.URL.Path, "/smart/"):
		fmt.Fprint(w, `{"data":{"denom":"umec","units_per_cent":"10000"}}`)
	case strings.HasPrefix(r.URL.Path, "/cosmos/tx/v1beta1/txs/"):
		body, ok := f.txs[strings.TrimPrefix(r.URL.Path, "/cosmos/tx/v1beta1/txs/")]
		if !ok {
			w.WriteHeader(404)
			fmt.Fprint(w, `{"code":5,"message":"tx not found"}`)
			return
		}
		fmt.Fprint(w, body)
	default:
		w.WriteHeader(404)
	}
}

func depositEvent(contract, ref, program, amount, denom string) string {
	b, _ := json.Marshal(map[string]any{"type": "wasm-glassbox_deposit", "attributes": []map[string]string{
		{"key": "_contract_address", "value": contract}, {"key": "donation_ref", "value": ref}, {"key": "program", "value": program},
		{"key": "amount", "value": amount}, {"key": "denom", "value": denom},
	}})
	return string(b)
}

func txBody(code int, events ...string) string {
	return fmt.Sprintf(`{"tx_response":{"height":"1234","code":%d,"events":[%s]}}`, code, strings.Join(events, ","))
}

func hash(c byte) string { return strings.Repeat(string(c), 64) }

func chainSetup(t *testing.T) (*env, *fakeNode) {
	e := setup(t)
	e.publishRent()
	node := &fakeNode{txs: map[string]string{}}
	srv := httptest.NewServer(node)
	t.Cleanup(srv.Close)
	e.app.chainVerify = &chainVerifier{rest: srv.URL, contract: testTreasury, hc: srv.Client()}
	e.app.donationDemo = false // the chain, not the demo switch, is what lets this through
	old := chainDonLimit
	chainDonLimit = newRateLimiter(1000, time.Minute)
	t.Cleanup(func() { chainDonLimit = old })
	return e, node
}

func TestMECDonationIsRecordedFromTheChainOnly(t *testing.T) {
	e, node := chainSetup(t)
	h1 := hash('A')
	// 2,500,000,000 umec at 10,000 per cent is $250,000.00; use a small one: 12,340,000 umec = 1,234 cents.
	node.txs[h1] = txBody(0, depositEvent(testTreasury, "web_abc123", "emergency-rent", "12340000", "umec"))

	code, out := e.call("GET", "/v1/donations/chain", nil, nil)
	e.expect(200, code, out, "info")
	if out["enabled"] != true || out["contract"] != testTreasury || out["denom"] != "umec" || out["units_per_cent"] != "10000" {
		t.Fatalf("info %v", out)
	}
	// Enough for a browser to send the deposit itself: where the node is, the address prefix, and a fee the testnet accepts.
	if out["rest_url"] == "" || out["rest_url"] == nil || out["bech32_prefix"] != "me" || out["fee_amount"] != "10000" || out["gas_limit"] != "400000" {
		t.Fatalf("info lacks what a browser wallet needs: %v", out)
	}

	// Without the charity's token an ordinary gift is refused, but a deposit proven on chain is not.
	if code, _ := e.call("POST", "/v1/donations", nil, map[string]any{"program": "emergency-rent", "amount": 12.34}); code != 403 {
		t.Fatalf("a plain gift should need the charity: %d", code)
	}
	code, out = e.call("POST", "/v1/donations/chain", nil, map[string]any{"tx_hash": strings.ToLower(h1)})
	e.expect(201, code, out, "record")
	if out["amount_usd"] != "12.34" || out["program"] != "emergency-rent" || out["tx_hash"] != h1 {
		t.Fatalf("recorded %v", out)
	}
	tok, _ := out["tracking_token"].(string)
	if !strings.HasPrefix(tok, "trk_") {
		t.Fatalf("no receipt token: %v", out)
	}
	var amt, ref, tx, cur, donor string
	e.queryRow(`SELECT amount::text, payment_ref, chain_tx, currency, COALESCE(donor_ref,'') FROM donations`, &amt, &ref, &tx, &cur, &donor)
	if amt != "12.34" || ref != "me:"+h1 || tx != h1 || cur != "USD" || donor != "web_abc123" {
		t.Fatalf("stored %s %s %s %s %s", amt, ref, tx, cur, donor)
	}
	// The receipt page can be opened with the token.
	if code, out := e.call("GET", "/track/"+tok, nil, nil); code != 200 {
		t.Fatalf("track: %d %v", code, out)
	}

	// The same transaction again is not counted twice, and its token is not shown again.
	code, out = e.call("POST", "/v1/donations/chain", nil, map[string]any{"tx_hash": h1})
	e.expect(200, code, out, "repeat")
	if out["duplicate"] != true || out["tracking_token"] != nil {
		t.Fatalf("repeat %v", out)
	}
	var n int
	e.queryRow(`SELECT count(*) FROM donations`, &n)
	if n != 1 {
		t.Fatalf("%d donations for one transaction", n)
	}
}

func TestMECDonationRefusesWhatTheChainDoesNotProve(t *testing.T) {
	e, node := chainSetup(t)
	ok := depositEvent(testTreasury, "r1", "emergency-rent", "10000", "umec")
	node.txs[hash('1')] = txBody(5, ok)                                                                                                       // failed tx
	node.txs[hash('2')] = txBody(0, depositEvent("me1someothercontractxxxxxxxxxxxxxxxxxxxxxxxxxxxx", "r", "emergency-rent", "10000", "umec")) // another contract's event
	node.txs[hash('3')] = txBody(0)                                                                                                           // no deposit at all
	node.txs[hash('4')] = txBody(0, ok, ok)                                                                                                   // two deposits
	node.txs[hash('5')] = txBody(0, depositEvent(testTreasury, "r", "emergency-rent", "10000", "uatom"))                                      // wrong coin
	node.txs[hash('6')] = txBody(0, depositEvent(testTreasury, "r", "emergency-rent", "10001", "umec"))                                       // part of a cent
	node.txs[hash('7')] = txBody(0, depositEvent(testTreasury, "r", "no-such-program", "10000", "umec"))                                      // no rule
	node.txs[hash('8')] = txBody(0, depositEvent(testTreasury, "r", "emergency-rent", "0", "umec"))                                           // nothing
	for c, want := range map[byte]int{'1': 422, '2': 422, '3': 422, '4': 422, '5': 422, '6': 422, '7': 422, '8': 422, '9': 404} {
		code, out := e.call("POST", "/v1/donations/chain", nil, map[string]any{"tx_hash": hash(c)})
		if code != want {
			t.Errorf("hash %c: got %d %v, want %d", c, code, out, want)
		}
	}
	for name, h := range map[string]string{"short": "ABC", "not hex": strings.Repeat("Z", 64), "empty": "", "injection": hash('A')[:60] + "?x=1"} {
		if code, _ := e.call("POST", "/v1/donations/chain", nil, map[string]any{"tx_hash": h}); code != 400 {
			t.Errorf("%s: %d", name, code)
		}
	}
	var n int
	e.queryRow(`SELECT count(*) FROM donations`, &n)
	if n != 0 {
		t.Fatalf("%d donations were recorded from transactions that proved nothing", n)
	}
	// An unreadable ref is dropped, not trusted.
	node.txs[hash('B')] = txBody(0, depositEvent(testTreasury, "bad ref\nx", "emergency-rent", "20000", "umec"))
	if code, out := e.call("POST", "/v1/donations/chain", nil, map[string]any{"tx_hash": hash('B')}); code != 201 {
		t.Fatalf("odd ref: %d %v", code, out)
	}
	var donor string
	e.queryRow(`SELECT COALESCE(donor_ref,'') FROM donations`, &donor)
	if donor != "" {
		t.Fatalf("stored %q", donor)
	}
	// The node being down is a 502, not a recorded gift.
	node.mu.Lock()
	node.down = true
	node.mu.Unlock()
	if code, _ := e.call("POST", "/v1/donations/chain", nil, map[string]any{"tx_hash": hash('C')}); code != 502 {
		t.Fatalf("node down: %d", code)
	}
}

func TestMECDonationNeedsTheChainConfigured(t *testing.T) {
	e := setup(t)
	code, out := e.call("GET", "/v1/donations/chain", nil, nil)
	e.expect(200, code, out, "info")
	if out["enabled"] != false {
		t.Fatalf("%v", out)
	}
	if code, _ := e.call("POST", "/v1/donations/chain", nil, map[string]any{"tx_hash": hash('A')}); code != 503 {
		t.Fatalf("not configured: %d", code)
	}
}

func TestMECDonationLookupsAreRateLimited(t *testing.T) {
	e, _ := chainSetup(t)
	chainDonLimit = newRateLimiter(3, time.Minute)
	var last int
	for i := 0; i < 5; i++ {
		last, _ = e.call("POST", "/v1/donations/chain", nil, map[string]any{"tx_hash": hash('A')})
	}
	if last != 429 {
		t.Fatalf("after 5 lookups: %d", last)
	}
}
