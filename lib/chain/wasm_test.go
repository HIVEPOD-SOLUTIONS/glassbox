package chain_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"glassbox/lib/chain"
	"glassbox/lib/chain/chaintest"
)

func TestStoreCodeAndInstantiate(t *testing.T) {
	n, c := setup(t)
	n.AddAccount(c.Address(), 9, 0)
	n.SetLimits("store_code", 2_000_000, "50000")
	n.SetLimits("instantiate", 400_000, "9000")
	sc, err := c.WithLimits(2_000_000, "50000")
	if err != nil {
		t.Fatal(err)
	}
	wasm := []byte("\x00asm\x01\x00\x00\x00 pretend module")
	id, hash, err := sc.StoreCode(context.Background(), wasm)
	if err != nil || id != 1 || len(hash) != 64 {
		t.Fatalf("store: %d %q %v", id, hash, err)
	}
	ic, _ := c.WithLimits(400_000, "9000")
	msg := []byte(`{"admins":["tst1x"]}`)
	addr, ihash, err := ic.Instantiate(context.Background(), id, "my-label", msg, c.Address(), nil)
	if err != nil || !strings.HasPrefix(addr, "tst1") || len(ihash) != 64 {
		t.Fatalf("instantiate: %q %q %v", addr, ihash, err)
	}
	if p := n.Problems(); len(p) != 0 {
		t.Fatal(p)
	}
	txs := n.Submitted()
	if len(txs) != 2 || txs[0].Kind != "store_code" || txs[0].WasmSHA256 != chain.WasmSHA256(wasm) || txs[0].WasmSize != len(wasm) ||
		txs[1].Kind != "instantiate" || txs[1].CodeID != 1 || txs[1].Label != "my-label" || txs[1].Admin != c.Address() || string(txs[1].Msg) != string(msg) || txs[1].Sequence != 1 {
		t.Fatalf("decoded: %+v", txs)
	}
	// A second contract gets a different address; an unknown code id is refused by the node.
	addr2, _, err := ic.Instantiate(context.Background(), id, "second", msg, "", nil)
	if err != nil || addr2 == addr {
		t.Fatalf("second address %q %v", addr2, err)
	}
	if _, _, err := ic.Instantiate(context.Background(), 77, "x", msg, "", nil); err == nil {
		t.Fatal("unknown code id accepted")
	}
	// client-side validation
	if _, _, err := sc.StoreCode(context.Background(), nil); err == nil {
		t.Fatal("empty wasm accepted")
	}
	if _, _, err := ic.Instantiate(context.Background(), 0, "x", msg, "", nil); err == nil {
		t.Fatal("code id 0 accepted")
	}
	if _, _, err := ic.Instantiate(context.Background(), 1, "", msg, "", nil); err == nil {
		t.Fatal("empty label accepted")
	}
	if _, _, err := ic.Instantiate(context.Background(), 1, "x", []byte("{bad"), "", nil); err == nil {
		t.Fatal("bad json accepted")
	}
}

func TestSmartQuery(t *testing.T) {
	n, c := setup(t)
	var got []byte
	n.SetSmart("tst1contract", func(q []byte) ([]byte, error) {
		got = append([]byte(nil), q...)
		if strings.Contains(string(q), "boom") {
			return nil, errors.New("contract says no")
		}
		return []byte(`{"hello":"world"}`), nil
	})
	// This query's base64 contains characters that differ between the standard and URL alphabets.
	q := []byte(`{"payout":{"case_id":"???>>>~~~ case"}}`)
	out, err := c.SmartQuery(context.Background(), "tst1contract", q)
	if err != nil || string(out) != `{"hello":"world"}` || string(got) != string(q) {
		t.Fatalf("%s %v got=%s", out, err, got)
	}
	_, err = c.SmartQuery(context.Background(), "tst1contract", []byte(`{"boom":{}}`))
	var qe *chain.QueryError
	if !errors.As(err, &qe) || !strings.Contains(qe.Message, "contract says no") {
		t.Fatalf("error: %v", err)
	}
	if _, err := c.SmartQuery(context.Background(), "tst1nope", []byte(`{}`)); err == nil {
		t.Fatal("unknown contract answered")
	}
}

func TestSimulate(t *testing.T) {
	n, c := setup(t)
	n.AddAccount(c.Address(), 1, 3)
	n.SetSimulateGas(777_000)
	g, err := c.SimulateStoreCode(context.Background(), []byte("wasm"))
	if err != nil || g != 777_000 {
		t.Fatalf("%d %v", g, err)
	}
	if g, err = c.SimulateInstantiate(context.Background(), 1, "l", []byte(`{}`), "", nil); err != nil || g != 777_000 {
		t.Fatal(g, err)
	}
	if g, err = c.SimulateExecute(context.Background(), "tst1c", []byte(`{}`), nil); err != nil || g != 777_000 {
		t.Fatal(g, err)
	}
	if len(n.Submitted()) != 0 {
		t.Fatal("simulate broadcast a transaction")
	}
	if a := n.Accounts[c.Address()]; a.Sequence != 3 {
		t.Fatal("simulate consumed a sequence number")
	}
}

func TestReadOnlyQueries(t *testing.T) {
	n, c := setup(t)
	n.AddAccount(c.Address(), 1, 0)
	ctx := context.Background()
	ni, err := c.NodeInfo(ctx)
	if err != nil || ni.Network != chainID {
		t.Fatal(ni, err)
	}
	n.SetMinGasPrice("0.02")
	p, err := c.MinGasPrice(ctx, denom)
	if err != nil || p.FloatString(2) != "0.02" {
		t.Fatal(p, err)
	}
	if p, _ = c.MinGasPrice(ctx, "other"); p.Sign() != 0 {
		t.Fatal("price for another denom")
	}
	n.SetBalance(c.Address(), denom, "12345")
	if b, err := c.Balance(ctx, c.Address(), denom); err != nil || b.String() != "12345" {
		t.Fatal(b, err)
	}
	for _, tc := range []struct {
		perm  string
		addrs []string
		want  bool
	}{{"Everybody", nil, true}, {"ACCESS_TYPE_EVERYBODY", nil, true}, {"Nobody", nil, false}, {"ACCESS_TYPE_NOBODY", nil, false},
		{"AnyOfAddresses", []string{c.Address()}, true}, {"ACCESS_TYPE_ANY_OF_ADDRESSES", []string{"tst1other"}, false}, {"Unspecified", nil, false}} {
		n.SetUpload(tc.perm, tc.addrs...)
		if ok, perm, err := c.CodeUploadAllowed(ctx, c.Address()); err != nil || ok != tc.want || perm != tc.perm {
			t.Errorf("%s %v: ok=%v perm=%q err=%v", tc.perm, tc.addrs, ok, perm, err)
		}
	}
}

func TestFindTxsAndNotIncluded(t *testing.T) {
	n, c := setup(t)
	n.AddAccount(c.Address(), 1, 0)
	ctx := context.Background()
	pay := []byte(`{"pay":{"case_id":"case_7","recipient":"tst1rcpt"}}`)
	if _, err := c.Execute(ctx, "tst1treasury", pay, nil); err != nil {
		t.Fatal(err)
	}
	// A custom wasm event type has a hyphen: the SDK's REST search cannot express it.
	if _, _, err := c.FindTxsByEvent(ctx, "wasm-glassbox_payout", "case_id", "case_7", 1, 100); !errors.Is(err, chain.ErrEventSearchUnsupported) {
		t.Fatalf("hyphenated event type: %v", err)
	}
	// ... so the contract's executions are searched and the custom event matched locally.
	got, err := c.FindContractTxs(ctx, "tst1treasury", "wasm-glassbox_payout", "case_id", "case_7")
	if err != nil || len(got) != 1 {
		t.Fatalf("found %d: %v", len(got), err)
	}
	if v, ok := got[0].Attr("wasm-glassbox_payout", "recipient"); !ok || v != "tst1rcpt" {
		t.Fatal(v, ok)
	}
	if got, _ = c.FindContractTxs(ctx, "tst1treasury", "wasm-glassbox_payout", "case_id", "case_8"); len(got) != 0 {
		t.Fatal("matched another case")
	}
	if got, _ = c.FindContractTxs(ctx, "tst1other", "wasm-glassbox_payout", "case_id", "case_7"); len(got) != 0 {
		t.Fatal("matched another contract")
	}
	for _, bad := range []string{"x' OR 1", "a b", ""} {
		if _, _, err := c.FindTxsByEvent(ctx, "execute", "_contract_address", bad, 1, 100); err == nil {
			t.Fatalf("value %q accepted", bad)
		}
	}
	// paging: many executions of one contract are all scanned
	for i := 0; i < 5; i++ {
		if _, err := c.Execute(ctx, "tst1treasury", []byte(fmt.Sprintf(`{"pay":{"case_id":"many_%d","recipient":"r"}}`, i)), nil); err != nil {
			t.Fatal(err)
		}
	}
	if all, err := c.FindContractTxs(ctx, "tst1treasury", "", "", ""); err != nil || len(all) != 6 {
		t.Fatalf("all executions: %d %v", len(all), err)
	}
	if txs, raw, err := c.FindTxsByEvent(ctx, "execute", "_contract_address", "tst1treasury", 2, 4); err != nil || len(txs) != 2 || raw != 2 {
		t.Fatalf("page 2 of 4: %d %d %v", len(txs), raw, err)
	}

	// A transaction the node accepted but never reports: a typed error carrying the hash, and the
	// search does not see it either.
	n.SetNeverInclude(true)
	hash, err := c.Execute(ctx, "tst1treasury", []byte(`{"pay":{"case_id":"case_9","recipient":"tst1rcpt"}}`), nil)
	var ni *chain.NotIncludedError
	if !errors.As(err, &ni) || ni.Hash != hash || hash == "" {
		t.Fatalf("err %v hash %q", err, hash)
	}
	if got, _ = c.FindContractTxs(ctx, "tst1treasury", "wasm-glassbox_payout", "case_id", "case_9"); len(got) != 0 {
		t.Fatal("search saw an unincluded tx")
	}
	n.SetNeverInclude(false)
	if got, _ = c.FindContractTxs(ctx, "tst1treasury", "wasm-glassbox_payout", "case_id", "case_9"); len(got) != 1 || got[0].Hash != hash {
		t.Fatalf("after inclusion: %v", got)
	}
}

var _ = chaintest.New

// The ME Hub's node parses the search as written and refuses the bare value with a parse error, where vanilla SDK 0.47 refuses the
// quoted one. The client finds out which by trying, and remembers.
func TestSearchAdaptsToTheNodesQuoting(t *testing.T) {
	n, c := setup(t)
	n.AddAccount(c.Address(), 1, 0)
	ctx := context.Background()
	if _, err := c.Execute(ctx, "tst1treasury", []byte(`{"pause":{}}`), nil); err != nil {
		t.Fatal(err)
	}
	n.SetQuotedSearch(true)
	before := len(n.Searches)
	got, _, err := c.FindTxsByEvent(ctx, "execute", "_contract_address", "tst1treasury", 1, 100)
	if err != nil || len(got) != 1 {
		t.Fatalf("against a node that wants quotes: %d txs, %v", len(got), err)
	}
	if n.Searches[before] != "execute._contract_address=tst1treasury" || n.Searches[before+1] != "execute._contract_address='tst1treasury'" {
		t.Fatalf("expected the bare form then the quoted one, saw %v", n.Searches[before:])
	}
	// Remembered: the next search goes straight to the quoted form.
	before = len(n.Searches)
	if _, _, err := c.FindTxsByEvent(ctx, "execute", "_contract_address", "tst1treasury", 1, 100); err != nil {
		t.Fatal(err)
	}
	if len(n.Searches)-before != 1 || !strings.Contains(n.Searches[before], "'") {
		t.Fatalf("second search: %v", n.Searches[before:])
	}
	// A node that is happy with the bare form is never sent a quoted one.
	n2, c2 := setup(t)
	n2.AddAccount(c2.Address(), 1, 0)
	if _, err := c2.Execute(ctx, "tst1treasury", []byte(`{"pause":{}}`), nil); err != nil {
		t.Fatal(err)
	}
	if _, _, err := c2.FindTxsByEvent(ctx, "execute", "_contract_address", "tst1treasury", 1, 100); err != nil {
		t.Fatal(err)
	}
	for _, s := range n2.Searches {
		if strings.Contains(s, "'") {
			t.Fatalf("vanilla node was sent a quoted value: %v", n2.Searches)
		}
	}
}
