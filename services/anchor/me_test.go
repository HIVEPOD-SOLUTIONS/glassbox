package main

import (
	"context"
	"glassbox/lib"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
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
			w.Write([]byte(`{"tx_response":{"code":0,"timestamp":"t","events":[{"type":"wasm-glassbox_anchor","attributes":[{"key":"log_id","value":"g"},{"key":"size","value":"x"},{"key":"root","value":"r"}]}]}}`))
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
	a := MEAnchorer{RPCURL: srv.URL + "/", Contract: "me1x"}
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

func TestMEAnchorStillUnimplemented(t *testing.T) {
	_, err := MEAnchorer{RPCURL: "http://x", Contract: "c"}.Anchor(context.Background(), lib.Checkpoint{})
	if err == nil || !strings.Contains(err.Error(), "cannot submit yet") {
		t.Fatalf("err=%v", err)
	}
}
