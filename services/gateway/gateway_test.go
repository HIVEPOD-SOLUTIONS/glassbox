package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"glassbox/lib"
	"glassbox/lib/delegation"
)

// fakeAPI plays the case API: it holds the trusted facts the gateway relies on.
type fakeAPI struct {
	mu           sync.Mutex
	charity      *lib.Signer
	rules        *lib.Signer
	approvals    map[string]lib.Approval // by case
	delegations  map[string]*delState    // by token hash
	verified     map[string]bool
	periodSpent  int64
	payouts      map[string]string // case -> status
	pendingAge   map[string]int64  // case -> seconds a pending payout has been pending (the real API reports it)
	pendingTotal map[string]int64  // case -> seconds since the pending episode began (never reset by a resume)
	log          []lib.Record
	audits       int

	recipients map[string]chainRec // case -> what GET /internal/payouts/chain-recipient reveals
	chainToken string              // the bearer the endpoint requires; "" disables the check
	chainCalls int
	chainErr   *struct {
		code int
		body string
	} // when set, the chain-recipient endpoint answers this (the ME ID refusals)
	failReasons map[string]string // case -> the reason sent with a failed payout completion
	statusCalls int               // how many times /internal/delegation-status was asked
}

type chainRec struct {
	Recipient string `json:"recipient"`
	Salt      string `json:"salt"`
}

type delState struct {
	id      string
	revoked bool
}

func (f *fakeAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var in map[string]any
	json.NewDecoder(r.Body).Decode(&in)
	str := func(k string) string { s, _ := in[k].(string); return s }
	switch r.URL.Path {
	case "/v1/charity":
		lib.WriteJSON(w, 200, map[string]string{"root_did": f.charity.DID, "rules_did": f.rules.DID})
	case "/v1/entries":
		var rec lib.Record
		b, _ := json.Marshal(in)
		json.Unmarshal(b, &rec)
		if rec.VerifySignature() != nil {
			http.Error(w, "bad", 400)
			return
		}
		f.log = append(f.log, rec)
		lib.WriteJSON(w, 201, lib.AppendResult{Index: uint64(len(f.log) - 1)})
	case "/internal/delegation-status":
		f.statusCalls++
		d := f.delegations[str("token_hash")]
		lib.WriteJSON(w, 200, map[string]any{"known": d != nil, "revoked": d != nil && d.revoked, "delegation_id": idOf(d)})
	case "/internal/payout-context":
		d := f.delegations[str("token_hash")]
		pc := map[string]any{"delegation_known": d != nil, "delegation_id": idOf(d), "revoked": d != nil && d.revoked,
			"recipient_verified": f.verified[str("case_id")], "period_total_cents": f.periodSpent}
		if ap, ok := f.approvals[str("case_id")]; ok {
			pc["approval"] = ap
			pc["approval_valid"] = f.payouts[str("case_id")] != "sent"
		} else {
			pc["approval_problem"] = "no approval exists for this case"
		}
		lib.WriteJSON(w, 200, pc)
	case "/internal/payouts/reserve":
		c := str("case_id")
		if st := f.payouts[c]; st != "" {
			lib.WriteJSON(w, 200, map[string]any{"payout_id": "pay_" + c, "status": st, "existing": true, "tx_ref": "TX-OLD", "pending_age_secs": f.pendingAge[c], "pending_total_secs": f.pendingTotal[c]})
			return
		}
		f.payouts[c] = "pending"
		lib.WriteJSON(w, 200, map[string]any{"payout_id": "pay_" + c, "status": "pending"})
	case "/internal/payouts/chain-recipient":
		f.chainCalls++
		if f.chainToken != "" && r.Header.Get("Authorization") != "Bearer "+f.chainToken {
			http.Error(w, `{"error":"unauthorized"}`, 401)
			return
		}
		if f.chainErr != nil {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(f.chainErr.code)
			w.Write([]byte(f.chainErr.body))
			return
		}
		rec, ok := f.recipients[r.URL.Query().Get("case_id")]
		if !ok || f.payouts[r.URL.Query().Get("case_id")] == "sent" {
			http.Error(w, `{"error":"not found"}`, 404)
			return
		}
		lib.WriteJSON(w, 200, rec)
	case "/internal/agent-actions":
		f.audits++
		w.WriteHeader(204)
	default:
		if strings.HasSuffix(r.URL.Path, "/complete") {
			c := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/internal/payouts/pay_"), "/complete")
			f.payouts[c] = str("status")
			if f.failReasons == nil {
				f.failReasons = map[string]string{}
			}
			f.failReasons[c] = str("reason")
			w.Write([]byte("{}"))
			return
		}
		http.NotFound(w, r)
	}
}

func idOf(d *delState) string {
	if d == nil {
		return ""
	}
	return d.id
}

type rig struct {
	t     *testing.T
	api   *fakeAPI
	gw    *httptest.Server
	g     *Gateway
	agent *lib.Signer
	token string
	hash  string
	now   time.Time
}

func newRig(t *testing.T, caps delegation.Caps) *rig {
	t.Helper()
	return newRigConn(t, caps, func(string) PayoutConnector { return SimulatedConnector{} })
}

// newRigConn builds the rig with the payout connector mk makes from the fake API's URL.
func newRigConn(t *testing.T, caps delegation.Caps, mk func(apiURL string) PayoutConnector) *rig {
	t.Helper()
	api := &fakeAPI{recipients: map[string]chainRec{}, charity: lib.DevSigner("charity"), rules: lib.DevSigner("rules"), approvals: map[string]lib.Approval{},
		delegations: map[string]*delState{}, verified: map[string]bool{}, payouts: map[string]string{}, pendingAge: map[string]int64{}, pendingTotal: map[string]int64{}}
	as := httptest.NewServer(api)
	t.Cleanup(as.Close)
	manifests, err := LoadManifests("tools")
	if err != nil {
		t.Fatal(err)
	}
	r := &rig{t: t, api: api, agent: lib.DevSigner("payout-agent"), now: time.Now()}
	g := &Gateway{manifests: manifests, signer: lib.DevSigner("gateway"), ledger: lib.NewLogClient(as.URL, ""), apiURL: as.URL,
		httpc: http.DefaultClient, now: func() time.Time { return r.now }, revoked: map[string]time.Time{}, revokeTTL: 5 * time.Second}
	outbox := &SMSOutbox{}
	g.runner = NewBuiltinRunner(map[string]ToolFunc{"treasury.pay": g.treasuryPay(mk(as.URL), lib.DevSigner("payout")), "sms.send": outbox.send})
	r.g = g
	r.gw = httptest.NewServer(g.Routes())
	t.Cleanup(r.gw.Close)

	tok, err := delegation.Issue(api.charity.Priv, r.agent.DID, caps, r.now.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	r.token = base64.URLEncoding.EncodeToString(tok)
	r.hash = lib.SHA256Hex(tok)
	api.delegations[r.hash] = &delState{id: "dlg_1"}
	return r
}

var payCaps = delegation.Caps{Tools: []string{"treasury.pay"}, PerTxCents: 25000, PerPeriodCents: 500000, PeriodSecs: 604800}

func (r *rig) approve(caseID string, usd float64, commitment string) lib.Approval {
	ap := lib.Approval{ChainID: meChainID, Treasury: meContract, CaseID: caseID, AmountUSD: usd, RecipientCommitment: commitment, DecisionLeaf: "sha256:" + strings.Repeat("a", 64),
		Expires: r.now.Add(time.Hour).UTC().Format(time.RFC3339)}
	if err := ap.Sign(r.api.rules); err != nil {
		r.t.Fatal(err)
	}
	r.api.approvals[caseID] = ap
	r.api.verified[caseID] = true
	return ap
}

func (r *rig) call(token, server string, body any) (int, map[string]any) {
	b, _ := json.Marshal(body)
	req, _ := http.NewRequest("POST", r.gw.URL+"/mcp/"+server, bytes.NewReader(b))
	if token != "" {
		req.Header.Set("Authorization", "Biscuit "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		r.t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

func payArgs(ap lib.Approval) map[string]any {
	return map[string]any{"tool": "treasury.pay", "args": map[string]any{
		"case_id": ap.CaseID, "amount_usd": ap.AmountUSD, "recipient_commitment": ap.RecipientCommitment, "approval": ap}}
}

func (r *rig) lastBlock() map[string]any {
	for i := len(r.api.log) - 1; i >= 0; i-- {
		if r.api.log[i].Type == "gateway.block" {
			return r.api.log[i].Body
		}
	}
	return nil
}

func (r *rig) types() []string {
	var out []string
	for _, rec := range r.api.log {
		out = append(out, rec.Type)
	}
	return out
}

func TestRejectsCallWithoutToken(t *testing.T) {
	r := newRig(t, payCaps)
	if code, _ := r.call("", "treasury", payArgs(lib.Approval{})); code != http.StatusUnauthorized {
		t.Fatalf("want 401, got %d", code)
	}
	if code, _ := r.call("not-a-token!", "treasury", payArgs(lib.Approval{})); code != http.StatusUnauthorized {
		t.Fatalf("malformed token: want 401, got %d", code)
	}
}

func TestPayWithValidApprovalIsAllowedAndLogged(t *testing.T) {
	r := newRig(t, payCaps)
	ap := r.approve("case_1", 180, "sha256:"+strings.Repeat("c", 64))
	code, out := r.call(r.token, "treasury", payArgs(ap))
	if code != 200 || out["status"] != "sent" || !strings.HasPrefix(out["tx_ref"].(string), "SIM-") {
		t.Fatalf("pay: %d %v", code, out)
	}
	if got := r.types(); len(got) != 2 || got[0] != "payout.sent" || got[1] != "agent.action" {
		t.Fatalf("log: %v", got)
	}
	// Paying the same case again must not move money twice.
	code, out = r.call(r.token, "treasury", payArgs(ap))
	if code != http.StatusForbidden || r.lastBlock()["failed_check"] != "approval_valid" {
		t.Fatalf("second pay: %d %v / %v", code, out, r.lastBlock())
	}
}

// The injection scenario from the spec: the agent is talked into paying someone else.
func TestInjectionAttemptsAreBlockedAndLogged(t *testing.T) {
	good := "sha256:" + strings.Repeat("c", 64)
	attacker := "sha256:" + strings.Repeat("d", 64)
	cases := map[string]struct {
		mutate func(a map[string]any)
		check  string
	}{
		"different recipient": {func(a map[string]any) { a["recipient_commitment"] = attacker }, "args_match_approval"},
		"bigger amount":       {func(a map[string]any) { a["amount_usd"] = 5000.0 }, "args_match_approval"},
		"different case":      {func(a map[string]any) { a["case_id"] = "case_other" }, "approval_valid"},
		"forged approval blob": {func(a map[string]any) {
			a["approval"] = lib.Approval{CaseID: "case_1", AmountUSD: 5000, RecipientCommitment: attacker, Expires: "2999-01-01T00:00:00Z", Sig: "ed25519:AAAA"}
		}, "args_match_approval"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, payCaps)
			ap := r.approve("case_1", 180, good)
			req := payArgs(ap)
			tc.mutate(req["args"].(map[string]any))
			code, out := r.call(r.token, "treasury", req)
			if code != http.StatusForbidden || out["failed_check"] != tc.check {
				t.Fatalf("got %d %v, want 403 %s", code, out, tc.check)
			}
			if _, ok := out["log_index"]; !ok {
				t.Fatalf("denial carries no log index: %v", out)
			}
			if b := r.lastBlock(); b == nil || b["decision"] != "deny" || b["failed_check"] != tc.check {
				t.Fatalf("no gateway.block record: %v", b)
			}
			for _, ty := range r.types() {
				if ty == "payout.sent" {
					t.Fatal("money moved")
				}
			}
			if r.api.payouts["case_1"] != "" {
				t.Fatal("a payout row was reserved for a denied call")
			}
		})
	}
}

func TestDelegationChecks(t *testing.T) {
	com := "sha256:" + strings.Repeat("c", 64)
	t.Run("approval signed by the wrong key", func(t *testing.T) {
		r := newRig(t, payCaps)
		ap := lib.Approval{CaseID: "case_1", AmountUSD: 100, RecipientCommitment: com, Expires: r.now.Add(time.Hour).UTC().Format(time.RFC3339)}
		ap.Sign(lib.DevSigner("attacker"))
		r.api.approvals["case_1"], r.api.verified["case_1"] = ap, true
		if code, out := r.call(r.token, "treasury", payArgs(ap)); code != 403 || out["failed_check"] != "approval_valid" {
			t.Fatalf("%d %v", code, out)
		}
	})
	t.Run("approval over the per-tx cap", func(t *testing.T) {
		r := newRig(t, payCaps)
		ap := r.approve("case_1", 250.01, com)
		if code, out := r.call(r.token, "treasury", payArgs(ap)); code != 403 || out["failed_check"] != "amount_cap" {
			t.Fatalf("%d %v", code, out)
		}
	})
	t.Run("period cap counts what was already spent", func(t *testing.T) {
		r := newRig(t, payCaps)
		r.api.periodSpent = 490000
		ap := r.approve("case_1", 200, com)
		if code, out := r.call(r.token, "treasury", payArgs(ap)); code != 403 || out["failed_check"] != "period_cap" {
			t.Fatalf("%d %v", code, out)
		}
	})
	t.Run("recipient not verified", func(t *testing.T) {
		r := newRig(t, payCaps)
		ap := r.approve("case_1", 100, com)
		r.api.verified["case_1"] = false
		if code, out := r.call(r.token, "treasury", payArgs(ap)); code != 403 || out["failed_check"] != "recipient_verified" {
			t.Fatalf("%d %v", code, out)
		}
	})
	t.Run("expired approval", func(t *testing.T) {
		r := newRig(t, payCaps)
		ap := r.approve("case_1", 100, com)
		r.now = r.now.Add(2 * time.Hour) // approval and token both expire after an hour
		if code, out := r.call(r.token, "treasury", payArgs(ap)); code != 403 || (out["failed_check"] != "approval_valid" && out["failed_check"] != "expired") {
			t.Fatalf("%d %v", code, out)
		}
	})
	t.Run("revoked delegation is refused at once", func(t *testing.T) {
		r := newRig(t, payCaps)
		ap := r.approve("case_1", 100, com)
		r.api.delegations[r.hash].revoked = true
		if code, out := r.call(r.token, "treasury", payArgs(ap)); code != 403 || out["failed_check"] != "token_revoked" {
			t.Fatalf("%d %v", code, out)
		}
	})
	t.Run("token from another charity", func(t *testing.T) {
		r := newRig(t, payCaps)
		ap := r.approve("case_1", 100, com)
		forged, _ := delegation.Issue(lib.DevSigner("evil").Priv, r.agent.DID, payCaps, r.now.Add(time.Hour))
		if code, out := r.call(base64.URLEncoding.EncodeToString(forged), "treasury", payArgs(ap)); code != 403 || out["failed_check"] != "token_signature" {
			t.Fatalf("%d %v", code, out)
		}
	})
	t.Run("intake token cannot pay", func(t *testing.T) {
		r := newRig(t, payCaps)
		intake, _ := delegation.Issue(r.api.charity.Priv, "did:key:z6MkIntake", delegation.Caps{Tools: []string{"sms.send"}}, r.now.Add(time.Hour))
		r.api.delegations[lib.SHA256Hex(intake)] = &delState{id: "dlg_intake"}
		ap := r.approve("case_1", 100, com)
		code, out := r.call(base64.URLEncoding.EncodeToString(intake), "treasury", payArgs(ap))
		if code != 403 || out["failed_check"] != "no_matching_right" {
			t.Fatalf("%d %v", code, out)
		}
		// but it can send an SMS
		if code, out = r.call(base64.URLEncoding.EncodeToString(intake), "sms", map[string]any{"tool": "sms.send", "args": map[string]any{"to": "+254700000000", "text": "Hello"}}); code != 200 || out["queued"] != true {
			t.Fatalf("sms: %d %v", code, out)
		}
	})
	t.Run("unregistered tool", func(t *testing.T) {
		r := newRig(t, payCaps)
		if code, out := r.call(r.token, "shell", map[string]any{"tool": "shell.exec", "args": map[string]any{"cmd": "id"}}); code != 403 || out["failed_check"] != "tool_not_registered" {
			t.Fatalf("%d %v", code, out)
		}
	})
}

func TestJSONRPCToolsCall(t *testing.T) {
	r := newRig(t, payCaps)
	ap := r.approve("case_1", 100, "sha256:"+strings.Repeat("c", 64))
	code, out := r.call(r.token, "treasury", map[string]any{"jsonrpc": "2.0", "id": 7, "method": "tools/call",
		"params": map[string]any{"name": "pay", "arguments": payArgs(ap)["args"]}})
	if code != 200 || out["result"] == nil || out["error"] != nil {
		t.Fatalf("rpc: %d %v", code, out)
	}
}

func TestToolTimeoutAndSecretScoping(t *testing.T) {
	m := Manifest{Tool: "x.slow", TimeoutS: 1, Secrets: []string{"alpha"}}
	t.Setenv("GLASSBOX_SECRET_ALPHA", "a")
	t.Setenv("GLASSBOX_SECRET_BETA", "b")
	if s := secretsFor(m); len(s) != 1 || s["alpha"] != "a" {
		t.Fatalf("secrets leaked beyond the manifest: %v", s)
	}
	run := NewBuiltinRunner(map[string]ToolFunc{"x.slow": func(ctx context.Context, c Call) (any, error) { time.Sleep(3 * time.Second); return 1, nil }})
	start := time.Now()
	if _, err := run.Run(context.Background(), Call{Tool: "x.slow", Manifest: m}); err == nil || time.Since(start) > 2*time.Second {
		t.Fatalf("timeout not enforced: %v after %s", err, time.Since(start))
	}
}

func TestAReadOnlyPollIsNotWrittenToThePublicLogButARefusedOneIs(t *testing.T) {
	r := newRig(t, payCaps)
	r.g.runner = NewBuiltinRunner(map[string]ToolFunc{"approval.pending": func(context.Context, Call) (any, error) { return map[string]any{"pending": []any{}}, nil }})
	tok, err := delegation.Issue(r.api.charity.Priv, r.agent.DID, delegation.Caps{Tools: []string{"approval.pending"}}, r.now.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	reader := base64.URLEncoding.EncodeToString(tok)
	r.api.delegations[lib.SHA256Hex(tok)] = &delState{id: "dlg_reader"}
	poll := map[string]any{"tool": "approval.pending", "args": map[string]any{}}

	// Allowed polls: the answer comes back, and nothing is written to the log or the audit table.
	for i := 0; i < 3; i++ {
		if code, out := r.call(reader, "approval", poll); code != http.StatusOK || out["pending"] == nil {
			t.Fatalf("poll %d: %d %v", i, code, out)
		}
	}
	if len(r.api.log) != 0 || r.api.audits != 0 {
		t.Fatalf("allowed polls wrote %d log records and %d audit rows", len(r.api.log), r.api.audits)
	}

	// A token without the permission is refused, and that IS recorded.
	if code, _ := r.call(r.token, "approval", poll); code != http.StatusForbidden || r.lastBlock() == nil {
		t.Fatalf("a refused poll: %d, block %v", code, r.lastBlock())
	}
	// And a tool that does not opt out still logs its allowed calls (payments are covered by TestPayWithValidApprovalIsAllowedAndLogged).
	if m := r.g.manifests["treasury.pay"]; !m.logsAllowedCalls() {
		t.Fatal("treasury.pay no longer logs its allowed calls")
	}
	if m := r.g.manifests["approval.pending"]; m.logsAllowedCalls() {
		t.Fatal("approval.pending should be the one tool that does not")
	}
}
