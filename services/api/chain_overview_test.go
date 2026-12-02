package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"glassbox/lib/chain"
)

const (
	msAddr  = "me1multisigmultisigmultisigmultisigmultisigmu"
	treAddr = "me1treasury"
)

// fakeAuthorityChain answers the treasury's and the multisig's queries and reports contract info, like the
// chain does after the admin roles were handed to a multisig.
type fakeAuthorityChain struct {
	fakeTreasury
	cosmwasmAdmin string
}

func (f *fakeAuthorityChain) SmartQuery(ctx context.Context, contract string, q []byte) ([]byte, error) {
	if contract == msAddr {
		switch string(q) {
		case `{"threshold":{}}`:
			return []byte(`{"absolute_count":{"weight":2,"total_weight":3}}`), nil
		case `{"list_voters":{}}`:
			return []byte(`{"voters":[{"addr":"me1a","weight":1},{"addr":"me1b","weight":1},{"addr":"me1c","weight":1}]}`), nil
		case `{"reverse_proposals":{"limit":10}}`:
			return []byte(`{"proposals":[{"id":2,"title":"No-op migrate","status":"executed"},{"id":1,"title":"Accept the treasury admin role","status":"executed"}]}`), nil
		}
		return nil, errors.New("unexpected multisig query " + string(q))
	}
	return f.fakeTreasury.SmartQuery(ctx, contract, q)
}

func (f *fakeAuthorityChain) ContractInfo(_ context.Context, contract string) (*chain.ContractInfo, error) {
	if contract == msAddr {
		return &chain.ContractInfo{CodeID: 67, Label: "multisig"}, nil // no CosmWasm admin of its own
	}
	return &chain.ContractInfo{CodeID: 66, Admin: f.cosmwasmAdmin, Label: "treasury"}, nil
}

// authorityEnv is a treasury whose on-chain admin is adminOnChain, with the multisig configured.
func authorityEnv(t *testing.T, adminOnChain string, withMultisig bool) (*env, *fakeAuthorityChain) {
	e := setup(t)
	if _, err := e.app.db.Exec(context.Background(), `INSERT INTO staff (id, charity_id, display_name, role) VALUES ('stf_admin2','charity_demo','Second Admin','admin')`); err != nil {
		t.Fatal(err)
	}
	f := &fakeAuthorityChain{cosmwasmAdmin: msAddr}
	f.addr, f.admin = "me1someoneelse", &adminOnChain
	ta := &treasuryAdmin{chain: f, contract: treAddr, prefix: "me", canSign: false}
	if withMultisig {
		ta.multisig = msAddr
	}
	e.app.tadmin = ta
	return e, f
}

func TestChainStatusShowsWhoHoldsTheAdminPowers(t *testing.T) {
	e, _ := authorityEnv(t, msAddr, true)
	code, out := e.call("GET", "/v1/treasury/chain", staffH("stf_rev"), nil)
	e.expect(200, code, out, "status")
	ci, _ := out["contract_info"].(map[string]any)
	if ci["code_id"] != float64(66) || ci["admin"] != msAddr {
		t.Fatalf("the CosmWasm admin is the multisig: %v", out["contract_info"])
	}
	if out["admin_is_multisig"] != true {
		t.Fatalf("the contract admin is the multisig: %v", out)
	}
	ms, _ := out["multisig"].(map[string]any)
	if ms["contract"] != msAddr {
		t.Fatalf("%v", ms)
	}
	var thr struct {
		AbsoluteCount struct {
			Weight      int `json:"weight"`
			TotalWeight int `json:"total_weight"`
		} `json:"absolute_count"`
	}
	b, _ := json.Marshal(ms["threshold"])
	if json.Unmarshal(b, &thr) != nil || thr.AbsoluteCount.Weight != 2 || thr.AbsoluteCount.TotalWeight != 3 {
		t.Fatalf("threshold %s", b)
	}
	if !strings.Contains(string(mustJSON(ms["voters"])), "me1b") || !strings.Contains(string(mustJSON(ms["proposals"])), "Accept the treasury admin role") {
		t.Fatalf("voters or proposals missing: %v", ms)
	}
	if mi, _ := ms["info"].(map[string]any); mi["admin"] != "" || mi["code_id"] != float64(67) {
		t.Fatalf("the multisig has no CosmWasm admin of its own: %v", ms["info"])
	}

	// the admin is someone else: the multisig is shown but is not the admin
	e2, _ := authorityEnv(t, "me1oldsinglekeyadmin", true)
	_, out = e2.call("GET", "/v1/treasury/chain", staffH("stf_rev"), nil)
	if out["admin_is_multisig"] != false || out["multisig"] == nil {
		t.Fatalf("%v", out)
	}

	// no multisig configured: nothing about one is claimed
	e3, _ := authorityEnv(t, msAddr, false)
	_, out = e3.call("GET", "/v1/treasury/chain", staffH("stf_rev"), nil)
	if _, has := out["multisig"]; has {
		t.Fatalf("no multisig is configured: %v", out["multisig"])
	}
	if _, has := out["admin_is_multisig"]; has {
		t.Fatalf("no multisig is configured: %v", out["admin_is_multisig"])
	}
}

func mustJSON(v any) []byte { b, _ := json.Marshal(v); return b }

func TestMultisigCommandBuildsTheExactMessageAndSendsNothing(t *testing.T) {
	e, f := authorityEnv(t, msAddr, true)
	params := map[string]any{"require": true, "min_kyc": 1, "regions": "me_earth,kenya"}
	code, out := e.call("POST", "/v1/treasury/multisig-command", staffH("stf_admin"), map[string]any{"action": "propose-me-id-policy", "params": params})
	e.expect(200, code, out, "build")
	want, err := chain.ProposeMeIDPolicyRegionsMsg(true, 1, []string{"me_earth", "kenya"})
	if err != nil {
		t.Fatal(err)
	}
	var wantV, gotV any
	_ = json.Unmarshal(want, &wantV)
	_ = json.Unmarshal(mustJSON(out["message"]), &gotV)
	if !reflect.DeepEqual(gotV, wantV) {
		t.Fatalf("the message must be what the signing path would send:\n got %s\nwant %s", mustJSON(out["message"]), want)
	}
	cmds, _ := out["commands"].([]any)
	if len(cmds) != 4 {
		t.Fatalf("commands: %v", out["commands"])
	}
	joined := fmt.Sprint(cmds)
	for _, must := range []string{"chainctl multisig propose --contract " + msAddr, "--execute-contract " + treAddr, "chainctl multisig vote", "chainctl multisig execute", "PROPOSAL_ID"} {
		if !strings.Contains(joined, must) {
			t.Errorf("the commands lack %q: %s", must, joined)
		}
	}
	if f.sentCount() != 0 {
		t.Fatal("the server must not send anything")
	}

	// invalid parameters are refused with the builder's own reason
	code, out = e.call("POST", "/v1/treasury/multisig-command", staffH("stf_admin"), map[string]any{"action": "propose-me-id-policy", "params": map[string]any{"require": true, "min_kyc": 9}})
	e.expect(400, code, out, "min_kyc above the maximum")
	code, out = e.call("POST", "/v1/treasury/multisig-command", staffH("stf_admin"), map[string]any{"action": "not-an-action"})
	e.expect(400, code, out, "unknown action")
	// only an administrator may ask for these
	code, out = e.call("POST", "/v1/treasury/multisig-command", staffH("stf_rev"), map[string]any{"action": "pause"})
	if code != 403 {
		t.Fatalf("a reviewer must be refused: %d %v", code, out)
	}
	// without a multisig configured there is nothing to propose to
	e2, _ := authorityEnv(t, msAddr, false)
	code, out = e2.call("POST", "/v1/treasury/multisig-command", staffH("stf_admin"), map[string]any{"action": "pause"})
	e2.expect(503, code, out, "no multisig")
}

func TestCaseChainCheckComparesThePayoutWithTheChain(t *testing.T) {
	e := setup(t)
	e.publishRent()
	ft := &fakeTreasuryQuery{}
	srv := httptest.NewServer(ft)
	defer srv.Close()
	v, err := chainVerifierFromEnv(func(k string) string {
		return map[string]string{"ME_REST_URL": srv.URL, "ME_TREASURY_CONTRACT": treAddr}[k]
	})
	if err != nil || v == nil {
		t.Fatalf("%v %v", v, err)
	}
	e.app.chainVerify = v
	e.donateUSD(1000)
	addr := testAddr
	caseID, hdr := e.applyWithAmount(&addr, 2.37)
	e.decide(caseID, hdr)
	code, r1 := e.reserve(caseID, "k", "me-treasury")
	e.expect(200, code, r1, "reserve")
	pid := r1["payout_id"].(string)

	paid := func(cents int64, to string) string {
		b, _ := json.Marshal(map[string]any{"amount_cents": cents, "amount": "x", "recipient": to, "delegation_id": "d", "time": "1"})
		return string(b)
	}
	check := func() map[string]any {
		code, out := e.call("GET", "/v1/cases/"+caseID+"/chain-check", staffH("stf_rev"), nil)
		e.expect(200, code, out, "chain check")
		return out
	}
	ft.say(200, "null")
	if out := check(); out["on_chain"] != false || out["matches"] != false || out["amount_usd"] != 2.37 {
		t.Fatalf("the chain has no payout: %v", out)
	}
	ft.say(200, paid(237, addr))
	if out := check(); out["on_chain"] != true || out["matches"] != true || out["chain_amount_cents"] != float64(237) || out["chain_recipient"] != addr {
		t.Fatalf("the chain shows exactly 237 cents: %v", out)
	}
	ft.say(200, paid(238, addr))
	if out := check(); out["matches"] != false || out["chain_amount_cents"] != float64(238) {
		t.Fatalf("one cent different must not match: %v", out)
	}
	ft.say(500, "")
	code, out := e.call("GET", "/v1/cases/"+caseID+"/chain-check", staffH("stf_rev"), nil)
	e.expect(502, code, out, "the chain cannot be asked: an error, never 'no payout'")
	if msg, _ := out["error"].(string); !strings.Contains(msg, "did not answer") || strings.Contains(msg, "http") || strings.Contains(msg, srv.URL) {
		t.Fatalf("the message must say the chain did not answer and leak no URL: %q", msg)
	}
	_ = pid

	// not on the chain rail
	code, out = e.call("GET", "/v1/cases/case_nonexistent/chain-check", staffH("stf_rev"), nil)
	e.expect(404, code, out, "no payout for that case")
	e.app.chainVerify = nil
	code, out = e.call("GET", "/v1/cases/"+caseID+"/chain-check", staffH("stf_rev"), nil)
	if code != 200 || out["configured"] != false {
		t.Fatalf("without a chain configured the check says so: %d %v", code, out)
	}
}

// applyWithAmount is applyWith for a case that owes an exact amount (so the award has cents).
func (e *env) applyWithAmount(addr *string, owed float64) (caseID string, hdr map[string]string) {
	e.t.Helper()
	body := map[string]any{"program": "emergency-rent", "channel": "web", "phone": "+254700000000", "name": "Test Person", "facts": facts(150, 2, owed)}
	if addr != nil {
		body["payout_address"] = *addr
	}
	code, out := e.call("POST", "/v1/applications", nil, body)
	e.expect(201, code, out, "create application")
	return out["id"].(string), map[string]string{"X-Access-Token": out["access_token"].(string)}
}
