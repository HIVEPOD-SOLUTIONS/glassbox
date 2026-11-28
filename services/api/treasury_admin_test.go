package main

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"glassbox/lib/chain"
)

// fakeTreasury stands in for the chain: it answers the treasury's config query and records what is sent.
type fakeTreasury struct {
	mu      sync.Mutex
	addr    string
	admin   *string
	pausers []string
	sent    [][]byte
	err     error
	delay   time.Duration
}

func (f *fakeTreasury) Address() string { return f.addr }
func (f *fakeTreasury) SmartQuery(_ context.Context, _ string, q []byte) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch string(q) {
	case `{"config":{}}`:
		return json.Marshal(map[string]any{"denom": "umec", "admin": f.admin, "pausers": f.pausers, "paused": false})
	case `{"balance":{}}`:
		return []byte(`{"denom":"umec","amount":"50000000"}`), nil
	case `{"global_spent":{}}`:
		return []byte(`{"spent_cents":0}`), nil
	}
	return nil, errors.New("unexpected query " + string(q))
}
func (f *fakeTreasury) Execute(_ context.Context, _ string, msg []byte, _ []chain.Coin) (string, error) {
	time.Sleep(f.delay)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return "", f.err
	}
	f.sent = append(f.sent, msg)
	return strings.ToUpper("tx" + strings.Repeat("ab", 30)), nil
}
func (f *fakeTreasury) sentCount() int { f.mu.Lock(); defer f.mu.Unlock(); return len(f.sent) }

const adminAddr = "me1adminadminadminadminadminadminadminadm"

func treasuryEnv(t *testing.T) (*env, *fakeTreasury) {
	e := setup(t)
	if _, err := e.app.db.Exec(context.Background(), `SELECT set_config('app.charity_id','charity_demo',false)`); err != nil {
		t.Fatal(err)
	}
	if _, err := e.app.db.Exec(context.Background(), `INSERT INTO staff (id, charity_id, display_name, role) VALUES ('stf_admin2','charity_demo','Second Admin','admin')`); err != nil {
		t.Fatal(err)
	}
	admin := adminAddr
	f := &fakeTreasury{addr: adminAddr, admin: &admin}
	e.app.tadmin = &treasuryAdmin{chain: f, contract: "me1treasury", prefix: "me", canSign: true}
	return e, f
}

func (e *env) act(who, action string, params map[string]any) (int, map[string]any) {
	return e.call("POST", "/v1/treasury/actions", staffH(who), map[string]any{"action": action, "params": params})
}

func TestTreasuryControlsOffWithoutAContract(t *testing.T) {
	e := setup(t)
	code, out := e.call("GET", "/v1/treasury/chain", staffH("stf_admin"), nil)
	if code != 200 || out["configured"] != false {
		t.Fatalf("%d %v", code, out)
	}
	if code, _ := e.act("stf_admin", "pause", nil); code != 503 {
		t.Fatalf("pause with the feature off: %d", code)
	}
}

func TestTreasuryCatalogAndAccess(t *testing.T) {
	e, _ := treasuryEnv(t)
	list := e.list("/v1/treasury/catalog", staffH("stf_rev"))
	if len(list) != len(chain.TreasuryActions()) || list[0]["name"] == "" {
		t.Fatalf("catalog: %v", list)
	}
	if code, _ := e.call("GET", "/v1/treasury/catalog", nil, nil); code != 401 {
		t.Fatalf("catalog without sign-in: %d", code)
	}
	if code, _ := e.act("stf_rev", "pause", nil); code != 403 {
		t.Fatalf("a reviewer requested a treasury action: %d", code)
	}
	code, out := e.call("GET", "/v1/treasury/chain", staffH("stf_rev"), nil)
	if code != 200 || out["configured"] != true || out["controls_enabled"] != true || out["signer_is_admin"] != true || out["require_second_approver"] != true {
		t.Fatalf("status: %d %v", code, out)
	}
}

// A change that loosens something waits for a different administrator, and only then does anything reach the chain.
func TestTreasuryActionNeedsASecondAdministrator(t *testing.T) {
	e, f := treasuryEnv(t)
	params := map[string]any{"cap_cents": 500000, "window_secs": 172800}
	code, out := e.act("stf_admin", "propose-global-cap", params)
	if code != 201 || out["status"] != "pending" || f.sentCount() != 0 {
		t.Fatalf("request: %d %v (sent %d)", code, out, f.sentCount())
	}
	id := out["id"].(string)
	want, _ := chain.ProposeGlobalCapMsg(500000, 172800)
	if raw, _ := json.Marshal(out["msg"]); string(raw) != string(want) {
		t.Fatalf("stored message %s, want %s", raw, want)
	}
	// The requester cannot approve their own request; neither can a reviewer.
	if code, out := e.call("POST", "/v1/treasury/actions/"+id+"/approve", staffH("stf_admin"), nil); code != 403 || f.sentCount() != 0 {
		t.Fatalf("self approval: %d %v", code, out)
	}
	if code, _ := e.call("POST", "/v1/treasury/actions/"+id+"/approve", staffH("stf_rev"), nil); code != 403 {
		t.Fatalf("a reviewer approved: %d", code)
	}
	// An identical request cannot be queued twice.
	if code, _ := e.act("stf_admin2", "propose-global-cap", params); code != 409 {
		t.Fatalf("duplicate request: %d", code)
	}
	code, out = e.call("POST", "/v1/treasury/actions/"+id+"/approve", staffH("stf_admin2"), nil)
	if code != 200 || out["status"] != "executed" || out["tx_hash"] == "" || f.sentCount() != 1 {
		t.Fatalf("approve: %d %v (sent %d)", code, out, f.sentCount())
	}
	if string(f.sent[0]) != string(want) {
		t.Fatalf("sent %s, want %s", f.sent[0], want)
	}
	if by := out["decided_by"].(map[string]any); by["id"] != "stf_admin2" {
		t.Fatalf("decided_by: %v", by)
	}
	// It cannot be approved, rejected or sent again.
	for _, p := range []string{"approve", "reject"} {
		if code, _ := e.call("POST", "/v1/treasury/actions/"+id+"/"+p, staffH("stf_admin2"), nil); code != 409 {
			t.Fatalf("%s after execution: %d", p, code)
		}
	}
	if f.sentCount() != 1 {
		t.Fatal("sent twice")
	}
}

// Safety actions go out on one administrator's word.
func TestTreasurySafetyActionsAreImmediate(t *testing.T) {
	e, f := treasuryEnv(t)
	code, out := e.act("stf_admin", "pause", nil)
	if code != 201 || out["status"] != "executed" || f.sentCount() != 1 {
		t.Fatalf("pause: %d %v", code, out)
	}
	want, _ := chain.TreasuryPauseMsg()
	if string(f.sent[0]) != string(want) {
		t.Fatalf("sent %s", f.sent[0])
	}
	// Resuming is not a safety action: it waits for approval.
	code, out = e.act("stf_admin", "unpause", nil)
	if code != 201 || out["status"] != "pending" || f.sentCount() != 1 {
		t.Fatalf("unpause: %d %v", code, out)
	}
}

func TestTreasuryRejectAndWithdraw(t *testing.T) {
	e, f := treasuryEnv(t)
	_, out := e.act("stf_admin", "propose-sweep", map[string]any{"amount": "1000000"})
	id := out["id"].(string)
	code, out := e.call("POST", "/v1/treasury/actions/"+id+"/reject", staffH("stf_admin2"), nil)
	if code != 200 || out["status"] != "rejected" {
		t.Fatalf("reject: %d %v", code, out)
	}
	if code, _ := e.call("POST", "/v1/treasury/actions/"+id+"/approve", staffH("stf_admin2"), nil); code != 409 {
		t.Fatalf("approve after reject: %d", code)
	}
	// The requester may withdraw their own request, and the same request may then be made again.
	_, out = e.act("stf_admin", "propose-sweep", map[string]any{"amount": "1000000"})
	if code, out := e.call("POST", "/v1/treasury/actions/"+out["id"].(string)+"/reject", staffH("stf_admin"), nil); code != 200 || out["status"] != "rejected" {
		t.Fatalf("withdraw: %d %v", code, out)
	}
	if f.sentCount() != 0 {
		t.Fatal("something was sent")
	}
	if rows := e.list("/v1/treasury/actions", staffH("stf_rev")); len(rows) != 2 {
		t.Fatalf("history: %v", rows)
	}
}

func TestTreasuryBadRequestsStoreNothing(t *testing.T) {
	e, f := treasuryEnv(t)
	for name, c := range map[string]struct {
		action string
		params map[string]any
	}{
		"unknown action":   {"drain", nil},
		"missing field":    {"propose-global-cap", map[string]any{"cap_cents": 5}},
		"fraction":         {"propose-rate", map[string]any{"units_per_cent": 1.5}},
		"unknown field":    {"pause", map[string]any{"force": true}},
		"wrong prefix":     {"propose-reserve", map[string]any{"address": "cosmos1qqqsyqcyq5rqwzqfpg9scrgwpugpzysnzs23v9"}},
		"kyc out of range": {"propose-me-id-policy", map[string]any{"require": true, "min_kyc": 9}},
	} {
		if code, out := e.act("stf_admin", c.action, c.params); code != 400 {
			t.Errorf("%s: %d %v", name, code, out)
		}
	}
	if rows := e.list("/v1/treasury/actions", staffH("stf_admin")); len(rows) != 0 || f.sentCount() != 0 {
		t.Fatalf("stored or sent something: %v", rows)
	}
}

// The API refuses early when its chain key could not do the action, and says why.
func TestTreasuryRefusesWhenTheKeyIsNotTheAdmin(t *testing.T) {
	e, f := treasuryEnv(t)
	f.admin = nil
	if code, out := e.act("stf_admin", "pause", nil); code != 409 || !strings.Contains(out["error"].(string), "without admin controls") {
		t.Fatalf("no admin on chain: %d %v", code, out)
	}
	other := "me1someoneelse"
	f.admin = &other
	if code, out := e.act("stf_admin", "pause", nil); code != 409 || !strings.Contains(out["error"].(string), "is not the treasury's admin") {
		t.Fatalf("different admin: %d %v", code, out)
	}
	// A pauser may pause but nothing else.
	f.pausers = []string{adminAddr}
	if code, out := e.act("stf_admin", "pause", nil); code != 201 || out["status"] != "executed" {
		t.Fatalf("pauser pause: %d %v", code, out)
	}
	if code, _ := e.act("stf_admin", "unpause", nil); code != 409 {
		t.Fatalf("pauser unpause: %d", code)
	}
	// Without a key the server can show the treasury and change nothing.
	e.app.tadmin.canSign = false
	if code, _ := e.act("stf_admin", "pause", nil); code != 503 {
		t.Fatalf("no key: %d", code)
	}
	if code, out := e.call("GET", "/v1/treasury/chain", staffH("stf_admin"), nil); code != 200 || out["can_sign"] != false || out["signer_address"] != nil {
		t.Fatalf("read-only status: %d %v", code, out)
	}
}

func TestTreasuryChainFailureIsRecorded(t *testing.T) {
	e, f := treasuryEnv(t)
	f.err = errors.New("broadcast rejected (code 5): insufficient funds")
	code, out := e.act("stf_admin", "pause", nil)
	if code != 201 || out["status"] != "failed" || !strings.Contains(out["error"].(string), "insufficient funds") {
		t.Fatalf("failed send: %d %v", code, out)
	}
	f.err = &chain.NotIncludedError{Hash: "ABC"}
	_, out = e.act("stf_admin", "propose-sweep", map[string]any{"amount": "5"})
	code, out = e.call("POST", "/v1/treasury/actions/"+out["id"].(string)+"/approve", staffH("stf_admin2"), nil)
	if code != 200 || (out["status"] != "unconfirmed" && out["status"] != "failed") {
		t.Fatalf("not included: %d %v", code, out)
	}
}

// Two approvals arriving together send the transaction once.
func TestTreasuryApprovalIsSentOnce(t *testing.T) {
	e, f := treasuryEnv(t)
	f.delay = 150 * time.Millisecond
	_, out := e.act("stf_admin", "propose-rate", map[string]any{"units_per_cent": 10100})
	id := out["id"].(string)
	var wg sync.WaitGroup
	codes := make(chan int, 4)
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			code, _ := e.call("POST", "/v1/treasury/actions/"+id+"/approve", staffH("stf_admin2"), nil)
			codes <- code
		}()
	}
	wg.Wait()
	close(codes)
	ok := 0
	for c := range codes {
		if c == 200 {
			ok++
		}
	}
	if ok != 1 || f.sentCount() != 1 {
		t.Fatalf("%d approvals succeeded and %d transactions were sent, want 1 and 1", ok, f.sentCount())
	}
}

func TestTreasurySelfApprovalOnlyWhenAllowed(t *testing.T) {
	e, f := treasuryEnv(t)
	e.app.tadmin.selfOK = true
	_, out := e.act("stf_admin", "propose-global-cap", map[string]any{"cap_cents": 1000, "window_secs": 86400})
	code, out := e.call("POST", "/v1/treasury/actions/"+out["id"].(string)+"/approve", staffH("stf_admin"), nil)
	if code != 200 || out["status"] != "executed" || f.sentCount() != 1 {
		t.Fatalf("%d %v", code, out)
	}
	if code, st := e.call("GET", "/v1/treasury/chain", staffH("stf_admin"), nil); code != 200 || st["require_second_approver"] != false {
		t.Fatalf("%d %v", code, st)
	}
}

func TestInitTreasuryAdmin(t *testing.T) {
	env := map[string]string{}
	get := func(k string) string { return env[k] }
	if ta, err := initTreasuryAdmin(get); ta != nil || err != nil {
		t.Fatalf("no contract: %v %v", ta, err)
	}
	env["ME_TREASURY_CONTRACT"] = "me1treasury"
	if _, err := initTreasuryAdmin(get); err == nil {
		t.Fatal("a contract without chain settings was accepted")
	}
}
