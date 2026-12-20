package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func resetNetworkCache() {
	networkLive.mu.Lock()
	networkLive.at = time.Time{}
	networkLive.mu.Unlock()
}

func TestTheNetworkPageSaysWhatIsConfiguredAndReadsTheChain(t *testing.T) {
	e := setup(t)
	resetNetworkCache()
	t.Cleanup(resetNetworkCache)

	// No chain configured: it says so, and nothing is invented.
	t.Setenv("ME_REST_URL", "")
	t.Setenv("ME_CHAIN_ID", "")
	code, out := e.call("GET", "/v1/network", nil, nil)
	e.expect(200, code, out, "no chain")
	if out["chain"] != nil || out["payout_rail"] != "simulated" || out["anchor_chain"] != "mock" {
		t.Fatalf("a deployment with no chain: %v", out)
	}

	// A node that answers.
	node := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/cosmos/base/tendermint/v1beta1/blocks/latest" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{"block":{"header":{"height":"5945578","time":"2026-12-20T10:00:00Z"}}}`))
	}))
	defer node.Close()
	t.Setenv("ME_REST_URL", node.URL)
	t.Setenv("ME_CHAIN_ID", "mechain_400-1")
	t.Setenv("ME_TREASURY_CONTRACT", "me1treasury")
	t.Setenv("ME_STABLECOIN_CONTRACT", "me1token")
	t.Setenv("PAYOUT_RAIL", "me")
	t.Setenv("ANCHOR_CHAIN", "me")
	resetNetworkCache()
	code, out = e.call("GET", "/v1/network", nil, nil)
	e.expect(200, code, out, "with a chain")
	ch, _ := out["chain"].(map[string]any)
	if ch == nil || ch["chain_id"] != "mechain_400-1" || ch["reachable"] != true || ch["height"] != float64(5945578) || out["payout_rail"] != "me" {
		t.Fatalf("the chain: %v", out)
	}
	cs := ch["contracts"].([]any)
	if len(cs) != 2 || cs[0].(map[string]any)["role"] != "Treasury" || cs[1].(map[string]any)["address"] != "me1token" {
		t.Fatalf("contracts %v", cs)
	}

	// A node that is down is reported as not reachable, not as an error.
	node.Close()
	resetNetworkCache()
	code, out = e.call("GET", "/v1/network", nil, nil)
	e.expect(200, code, out, "node down")
	if ch, _ := out["chain"].(map[string]any); ch == nil || ch["reachable"] != false || ch["height"] != nil {
		t.Fatalf("a node that is down: %v", out["chain"])
	}
}
