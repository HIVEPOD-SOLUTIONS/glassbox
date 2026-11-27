package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"glassbox/lib"
	"glassbox/lib/chain"
	"glassbox/lib/chain/chaintest"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

const goodTx = `{"tx_response":{"txhash":"ABC123","code":0,"timestamp":"2026-12-01T01:02:03Z","events":[
 {"type":"message","attributes":[{"key":"action","value":"/cosmwasm.wasm.v1.MsgExecuteContract"}]},
 {"type":"wasm-glassbox_anchor","attributes":[{"key":"_contract_address","value":"me1x"},{"key":"log_id","value":"glassbox"},{"key":"size","value":"13"},{"key":"root","value":"sha256:7c07"}]}]}}`

func fakeChain(t *testing.T) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/cosmos/tx/v1beta1/txs/ABC123":
			w.Write([]byte(goodTx))
		case "/cosmos/tx/v1beta1/txs/FAILED":
			w.Write([]byte(`{"tx_response":{"code":5,"timestamp":"2026-12-01T01:02:03Z","events":[]}}`))
		case "/cosmos/tx/v1beta1/txs/NOEVENT":
			w.Write([]byte(`{"tx_response":{"code":0,"timestamp":"t","events":[{"type":"transfer","attributes":[]}]}}`))
		case "/cosmos/tx/v1beta1/txs/BADSIZE":
			w.Write([]byte(`{"tx_response":{"code":0,"timestamp":"t","events":[{"type":"wasm-glassbox_anchor","attributes":[{"key":"_contract_address","value":"me1x"},{"key":"log_id","value":"g"},{"key":"size","value":"x"},{"key":"root","value":"r"}]}]}}`))
		case "/cosmos/tx/v1beta1/txs/GRPC404":
			w.WriteHeader(404)
			w.Write([]byte(`{"code":5,"message":"tx not found: GRPC404","details":[]}`))
		case "/cosmos/tx/v1beta1/txs/NOTFOUND500":
			w.WriteHeader(500)
			w.Write([]byte(`{"code":2,"message":"rpc error: tx not found"}`))
		case "/cosmos/tx/v1beta1/txs/BROKEN":
			w.WriteHeader(502)
			w.Write([]byte("bad gateway"))
		default:
			w.WriteHeader(404)
		}
	}))
}

func TestMELookup(t *testing.T) {
	srv := fakeChain(t)
	defer srv.Close()
	a := MEAnchorer{RESTURL: srv.URL + "/", Contract: "me1x"}
	ctx := context.Background()

	rec, ok, err := a.Lookup(ctx, "ABC123")
	if err != nil || !ok {
		t.Fatalf("lookup: ok=%v err=%v", ok, err)
	}
	want := ChainRecord{Chain: "me-testnet", Tx: "ABC123", LogID: "glassbox", Size: 13, Root: "sha256:7c07", At: "2026-12-01T01:02:03Z"}
	if rec != want {
		t.Fatalf("got %+v want %+v", rec, want)
	}

	for _, tx := range []string{"MISSING", "GRPC404", "NOTFOUND500", "FAILED", "NOEVENT", "", "a/b"} {
		if _, ok, err := a.Lookup(ctx, tx); ok || err != nil {
			t.Errorf("%q: want not found without error, got ok=%v err=%v", tx, ok, err)
		}
	}
	for _, tx := range []string{"BROKEN", "BADSIZE"} {
		if _, ok, err := a.Lookup(ctx, tx); ok || err == nil {
			t.Errorf("%q: want an error, got ok=%v err=%v", tx, ok, err)
		}
	}
}

func TestMELookupUnconfigured(t *testing.T) {
	if _, ok, err := (MEAnchorer{}).Lookup(context.Background(), "X"); ok || err == nil || !strings.Contains(err.Error(), "not configured") {
		t.Fatalf("ok=%v err=%v", ok, err)
	}
}

func TestMEAnchorNotConfigured(t *testing.T) {
	// Without a signing client Anchor must refuse rather than pretend: it never returns a tx hash.
	tx, err := MEAnchorer{RESTURL: "http://x", Contract: "c"}.Anchor(context.Background(), lib.Checkpoint{})
	if err == nil || tx != "" || !strings.Contains(err.Error(), "not configured to submit") {
		t.Fatalf("tx=%q err=%v", tx, err)
	}
}

const testKeyHex = "c9afa9d845ba75166b5c215767b1d6934e50c3db36e89b127b8a622b120f6721"

func testClient(t *testing.T, n *chaintest.Node) *chain.Client {
	key, _ := hex.DecodeString(testKeyHex)
	c, err := chain.NewClient(chain.Config{RESTURL: n.URL, ChainID: "test-chain-1", Bech32Prefix: "tst", FeeDenom: "utok", FeeAmount: "2500",
		GasLimit: 300000, PrivateKey: key, PollInterval: 5 * time.Millisecond, PollTimeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// Anchor submits a real signed transaction to the (fake) node, and Lookup reads the anchor event
// back for the returned hash: the same path a browser's check takes.
func TestMEAnchorSubmitsAndLookupFindsIt(t *testing.T) {
	n := chaintest.New("test-chain-1", "tst", "utok", "2500", 300000)
	defer n.Close()
	c := testClient(t, n)
	n.AddAccount(c.Address(), 9, 0)
	a := MEAnchorer{RESTURL: n.URL, Contract: "tst1anchorcontract", Client: c}

	root := sha256.Sum256([]byte("root"))
	cp := lib.SignCheckpoint(lib.DevSigner(lib.RoleLog), "glassbox", 13, root[:], "2026-12-01T01:00:00Z")
	tx, err := a.Anchor(context.Background(), cp)
	if err != nil {
		t.Fatal(err)
	}
	if p := n.Problems(); len(p) != 0 {
		t.Fatalf("node rejected the tx: %v", p)
	}
	txs := n.Submitted()
	want, _ := chain.AnchorMsg(cp)
	if len(txs) != 1 || txs[0].Hash != tx || txs[0].Contract != "tst1anchorcontract" || string(txs[0].Msg) != string(want) {
		t.Fatalf("submitted: %+v (tx %s)", txs, tx)
	}

	rec, ok, err := a.Lookup(context.Background(), tx)
	if err != nil || !ok {
		t.Fatalf("lookup: ok=%v err=%v", ok, err)
	}
	if rec.Tx != tx || rec.LogID != "glassbox" || rec.Size != 13 || rec.Root != cp.Root || rec.Chain != "me-testnet" {
		t.Fatalf("record: %+v", rec)
	}
}

func TestMEAnchorFailuresReturnNoHash(t *testing.T) {
	n := chaintest.New("test-chain-1", "tst", "utok", "2500", 300000)
	defer n.Close()
	c := testClient(t, n)
	a := MEAnchorer{RESTURL: n.URL, Contract: "tst1c", Client: c}
	cp := lib.SignCheckpoint(lib.DevSigner(lib.RoleLog), "glassbox", 1, make([]byte, 32), "t")

	if tx, err := a.Anchor(context.Background(), cp); err == nil || tx != "" { // account not funded
		t.Fatalf("unknown account: tx=%q err=%v", tx, err)
	}
	n.AddAccount(c.Address(), 1, 0)
	n.DeliverCode, n.DeliverLog = 5, "unauthorized: sender is not an operator"
	tx, err := a.Anchor(context.Background(), cp)
	if err == nil || tx != "" || !strings.Contains(err.Error(), "not an operator") {
		t.Fatalf("failed tx: tx=%q err=%v", tx, err)
	}
}

func TestMEAnchorerFromEnv(t *testing.T) {
	full := map[string]string{
		"ME_REST_URL": "http://node.example", "ME_CHAIN_ID": "c-1", "ME_BECH32_PREFIX": "tst", "ME_FEE_DENOM": "utok",
		"ME_FEE_AMOUNT": "2500", "ME_GAS_LIMIT": "300000", "ME_ANCHOR_CONTRACT": "tst1c", "ME_OPERATOR_KEY_HEX": testKeyHex,
	}
	get := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	a, err := meAnchorerFromEnv(get(full))
	if err != nil || a.Client == nil || a.Contract != "tst1c" || !strings.HasPrefix(a.Client.Address(), "tst1") {
		t.Fatalf("full config: %+v %v", a, err)
	}
	for name := range full {
		m := map[string]string{}
		for k, v := range full {
			if k != name {
				m[k] = v
			}
		}
		if _, err := meAnchorerFromEnv(get(m)); err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("missing %s: err=%v", name, err)
		}
	}
	for name, bad := range map[string]string{"ME_GAS_LIMIT": "x", "ME_OPERATOR_KEY_HEX": "abcd", "ME_FEE_AMOUNT": "1.5"} {
		m := map[string]string{}
		for k, v := range full {
			m[k] = v
		}
		m[name] = bad
		_, err := meAnchorerFromEnv(get(m))
		if err == nil {
			t.Errorf("%s=%q accepted", name, bad)
		} else if strings.Contains(err.Error(), bad) && name == "ME_OPERATOR_KEY_HEX" {
			t.Errorf("error repeats the key value: %v", err)
		}
	}
}

// The REST responses below were captured from the in-process wasmd v0.43.0 / cosmos-sdk v0.47.13 chain
// (lib/chain/chainsim, CHAINSIM_WRITE_FIXTURES=1): a real successful anchor transaction and a real one
// the contract rejected. Lookup must read the first and ignore the second.
func TestMELookupOnRealChainResponses(t *testing.T) {
	dir := "../../lib/chain/chainsim/testdata/"
	good, err := os.ReadFile(dir + "real-anchor-tx.json")
	if err != nil {
		t.Skipf("no captured chain response: %v", err)
	}
	bad, err := os.ReadFile(dir + "real-failed-anchor-tx.json")
	if err != nil {
		t.Skip(err)
	}
	var parsed txResponse
	if err := json.Unmarshal(good, &parsed); err != nil {
		t.Fatal(err)
	}
	var contract string
	for _, ev := range parsed.TxResponse.Events {
		if ev.Type == anchorEventType {
			for _, at := range ev.Attributes {
				if at.Key == "_contract_address" {
					contract = at.Value
				}
			}
		}
	}
	if contract == "" {
		t.Fatal("captured response has no anchor event")
	}
	hash := parsed.TxResponse.TxHash
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/cosmos/tx/v1beta1/txs/" + hash:
			w.Write(good)
		case "/cosmos/tx/v1beta1/txs/FAILEDONCHAIN":
			w.Write(bad)
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	a := MEAnchorer{RESTURL: srv.URL, Contract: contract}
	rec, ok, err := a.Lookup(context.Background(), hash)
	if err != nil || !ok || rec.LogID != "glassbox" || rec.Size != 13 || !strings.HasPrefix(rec.Root, "sha256:") || rec.Tx != hash || rec.At != parsed.TxResponse.Timestamp {
		t.Fatalf("lookup on the real response: ok=%v err=%v rec=%+v", ok, err, rec)
	}
	if _, ok, err := a.Lookup(context.Background(), "FAILEDONCHAIN"); ok || err != nil {
		t.Fatalf("a transaction the contract rejected anchored nothing: ok=%v err=%v", ok, err)
	}
	// An anchor event from a different contract is not an anchor.
	other := MEAnchorer{RESTURL: srv.URL, Contract: "me1someothercontract"}
	if _, ok, err := other.Lookup(context.Background(), hash); ok || err != nil {
		t.Fatalf("event from another contract accepted: ok=%v err=%v", ok, err)
	}
}
