package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"glassbox/lib"
)

// The full lifecycle with a real Postgres-backed API and a real log service: the binaries are built
// and started here, the gateway runs in process (its real handlers), and only the payout provider
// is a fake. Needs TEST_DATABASE_URL (an empty database), psql and go on PATH.
type stack struct {
	t       *testing.T
	api     string
	logURL  string
	seed    map[string]any
	staffH  map[string]string
	gwToken string
}

func freeAddr(t *testing.T) string {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().String()
}

func startStack(t *testing.T) *stack {
	t.Helper()
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	if _, err := exec.LookPath("psql"); err != nil {
		t.Skip("psql not installed")
	}
	if out, err := exec.Command("psql", dbURL, "-c", "DROP SCHEMA public CASCADE; CREATE SCHEMA public").CombinedOutput(); err != nil {
		t.Fatalf("resetting the database: %v %s", err, out)
	}
	root, _ := filepath.Abs("../..")
	work := t.TempDir()
	for _, s := range []string{"log", "api"} {
		cmd := exec.Command("go", "build", "-o", filepath.Join(work, s), ".")
		cmd.Dir = filepath.Join(root, "services", s)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("building %s: %v\n%s", s, err, out)
		}
	}
	cmd := exec.Command("go", "build", "-o", filepath.Join(work, "seed"), "./cmd/seed")
	cmd.Dir = filepath.Join(root, "services", "api")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("building seed: %v\n%s", err, out)
	}
	logAddr, apiAddr := freeAddr(t), freeAddr(t)
	st := &stack{t: t, api: "http://" + apiAddr, logURL: "http://" + logAddr, staffH: map[string]string{"Authorization": "Bearer stf", "X-Staff-Id": "stf_reviewer"}}
	env := append(os.Environ(), "GLASSBOX_DEV_KEYS=1", "DONATION_MODE=demo", "INTERNAL_TOKEN=int", "STAFF_TOKEN=stf", "SPECS_DIR="+filepath.Join(root, "specs"), "TOOLS_DIR="+filepath.Join(root, "services/gateway/tools"),
		"LOG_ADDR="+logAddr, "API_ADDR="+apiAddr, "LOG_URL="+st.logURL, "API_URL="+st.api, "LOG_DATA_DIR="+filepath.Join(work, "logdata"), "DATABASE_URL="+dbURL)
	start := func(name string, dir string) {
		c := exec.Command(filepath.Join(work, name))
		c.Env, c.Dir = env, dir
		var buf bytes.Buffer
		c.Stdout, c.Stderr = &buf, &buf
		if err := c.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			c.Process.Kill()
			c.Wait()
			if t.Failed() {
				t.Logf("%s output:\n%s", name, buf.String())
			}
		})
	}
	waitHTTP := func(u string) {
		for i := 0; i < 80; i++ {
			if resp, err := http.Get(u); err == nil {
				resp.Body.Close()
				return
			}
			time.Sleep(250 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for %s", u)
	}
	run := filepath.Join(work, "run")
	os.MkdirAll(run, 0o755)
	start("log", work)
	waitHTTP(st.logURL + "/healthz")
	start("api", work)
	waitHTTP(st.api + "/healthz")
	seed := exec.Command(filepath.Join(work, "seed"))
	seed.Env, seed.Dir = env, run
	if out, err := seed.CombinedOutput(); err != nil {
		t.Fatalf("seed: %v\n%s", err, out)
	}
	b, err := os.ReadFile(filepath.Join(run, "secrets", "seed.json"))
	if err != nil {
		t.Fatal(err)
	}
	json.Unmarshal(b, &st.seed)
	st.gwToken = st.seed["payout"].(map[string]any)["token"].(string)
	return st
}

func (s *stack) do(method, url string, hdr map[string]string, body any) (int, map[string]any) {
	s.t.Helper()
	var rdr io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rdr = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, url, rdr)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		s.t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

// approvedCase takes a new applicant (phone +254700000000) to a signed approval.
func (s *stack) approvedCase() (caseID string, access map[string]string, approval map[string]any) {
	s.t.Helper()
	code, app := s.do("POST", s.api+"/v1/applications", nil, map[string]any{"program": "emergency-rent", "channel": "web", "phone": "+254700000000", "name": "Test Person",
		"facts": map[string]any{"monthly_income_usd": 150, "arrears_months": 2, "arrears_usd": 180, "household_size": 3}})
	if code != 201 {
		s.t.Fatalf("application: %d %v", code, app)
	}
	caseID = app["id"].(string)
	access = map[string]string{"X-Access-Token": app["access_token"].(string)}
	if code, out := s.do("POST", s.api+"/v1/applications/"+caseID+"/confirm", access, map[string]any{}); code != 200 {
		s.t.Fatalf("confirm: %d %v", code, out)
	}
	if code, out := s.do("POST", s.api+"/v1/evaluate/"+caseID, access, nil); code != 200 || out["outcome"] != "approved" {
		s.t.Fatalf("evaluate: %d %v", code, out)
	}
	if code, out := s.do("POST", s.api+"/v1/applications/"+caseID+"/verify-identity", s.staffH, nil); code/100 != 2 {
		s.t.Fatalf("verify identity: %d %v", code, out)
	}
	hash := s.seed["payout"].(map[string]any)["token_hash"].(string)
	_, pc := s.do("POST", s.api+"/internal/payout-context", map[string]string{"Authorization": "Bearer int"}, map[string]any{"case_id": caseID, "token_hash": hash})
	approval, _ = pc["approval"].(map[string]any)
	if approval == nil {
		s.t.Fatalf("no approval: %v", pc)
	}
	return
}

func (s *stack) gateway(conn PayoutConnector, mobile *MobileRail) *httptest.Server {
	t := s.t
	t.Setenv("GLASSBOX_DEV_KEYS", "1")
	signer, _ := lib.SignerFromEnv(lib.RoleGateway)
	payer, _ := lib.SignerFromEnv(lib.RolePayout)
	manifests, err := LoadManifests("tools")
	if err != nil {
		t.Fatal(err)
	}
	led := lib.NewLogClient(s.logURL, "int")
	g := &Gateway{manifests: manifests, signer: signer, payer: payer, internal: "int", ledger: led, apiURL: s.api, httpc: &http.Client{Timeout: 20 * time.Second},
		now: time.Now, revoked: map[string]time.Time{}, revokeTTL: 5 * time.Second}
	if mobile != nil {
		mobile.g = g
	}
	g.runner = NewBuiltinRunner(map[string]ToolFunc{"treasury.pay": g.treasuryPay(conn, payer), "approval.pending": g.pendingApprovals})
	if _, _, err := g.keys(context.Background()); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.Handle("/", g.Routes())
	if mobile != nil {
		mobile.Mount(mux)
	}
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func (s *stack) pay(gw *httptest.Server, ap map[string]any) (int, map[string]any) {
	return s.do("POST", gw.URL+"/mcp/treasury", map[string]string{"Authorization": "Biscuit " + s.gwToken}, map[string]any{"tool": "treasury.pay",
		"args": map[string]any{"case_id": ap["case_id"], "amount_usd": ap["amount_usd"], "recipient_commitment": ap["recipient_commitment"], "approval": ap}})
}

func (s *stack) logTypes(caseID string) []string {
	_, out := s.do("GET", s.logURL+"/v1/entries?subject="+caseID, nil, nil)
	var types []string
	for _, e := range out["entries"].([]any) {
		types = append(types, e.(map[string]any)["record"].(map[string]any)["type"].(string))
	}
	return types
}

func (s *stack) caseStatus(caseID string, access map[string]string) string {
	_, out := s.do("GET", s.api+"/v1/applications/"+caseID, access, nil)
	return fmt.Sprint(out["status"])
}

func TestLifecycleFakePaystackAgainstPostgresAPI(t *testing.T) {
	st := startStack(t)
	f := newFakePaystack(t)
	routes := []Route{{Prefix: "+254", Provider: "paystack", Currency: "KES", Network: "MPESA"}}
	fx, _ := parseFX(`{"KES":"129.50"}`, time.Now().UTC().Format(time.RFC3339), "24")
	mr := NewMobileRail(nil, []Provider{f.newProvider("", time.Now)}, routes, fx, limitsFor("paystack", "KES", "10", "150000"))
	gw := st.gateway(mr, mr)
	mr.pollBase, mr.confirmedGrace = time.Millisecond, 0

	caseID, access, ap := st.approvedCase()
	code, out := st.pay(gw, ap)
	if code != 200 || out["status"] != "pending" {
		t.Fatalf("pay: %d %v", code, out)
	}
	if o := f.last(); o == nil || o.phone != "0700000000" || o.cur != "KES" || o.minor != int64(ap["amount_usd"].(float64)*129.5*100) {
		t.Fatalf("the provider got %+v", o)
	}
	if st.caseStatus(caseID, access) == "paid" {
		t.Fatal("a pending payout must not mark the case paid")
	}
	if types := st.logTypes(caseID); contains(types, "payout.sent") {
		t.Fatalf("payout.sent written before the provider confirmed: %v", types)
	}
	// The agent retries while the payout is in flight: no second provider request.
	if code, out := st.pay(gw, ap); code != 200 || out["already_in_flight"] != true || f.submits() != 1 {
		t.Fatalf("retry: %d %v submits=%d", code, out, f.submits())
	}
	// A third party's attempt to settle by guessing a callback fails.
	o := f.last()
	if code := postRaw(gw.URL+"/webhooks/paystack", map[string]string{"x-paystack-signature": strings.Repeat("0", 128)}, jsonBody(map[string]any{"event": "transfer.success", "data": map[string]any{"reference": o.wire}})); code < 400 {
		t.Fatalf("forged webhook: %d", code)
	}
	f.finish(true)
	path, hdr, body := f.callback(o, true, o.minor, true)
	if code := postRaw(gw.URL+path, hdr, body); code != 200 {
		t.Fatalf("webhook: %d", code)
	}
	mr.Wait()
	for i := 0; i < 40 && st.caseStatus(caseID, access) != "paid"; i++ {
		time.Sleep(100 * time.Millisecond)
	}
	if st.caseStatus(caseID, access) != "paid" {
		t.Fatalf("case not paid after the provider confirmed; events %v", st.logTypes(caseID))
	}
	types := st.logTypes(caseID)
	if !contains(types, "payout.sent") || !contains(types, "agent.action") {
		t.Fatalf("log: %v", types)
	}
	_, ents := st.do("GET", st.logURL+"/v1/entries?subject="+caseID+"&type=payout.sent", nil, nil)
	b := ents["entries"].([]any)[0].(map[string]any)["record"].(map[string]any)["body"].(map[string]any)
	if b["provider"] != "paystack" || b["currency"] != "KES" || b["fx_rate"] != "129.50" || b["recipient_commitment"] != ap["recipient_commitment"] || strings.Contains(fmt.Sprint(b), "700000000") {
		t.Fatalf("payout.sent body: %v", b)
	}
	// Spent: the approval cannot be used again, by the same call or by another settlement.
	if code, _ := st.pay(gw, ap); code != http.StatusForbidden {
		t.Fatalf("second pay: %d", code)
	}
	mr.ReconcileOnce(context.Background())
	if n := countOf(st.logTypes(caseID), "payout.sent"); n != 1 || f.submits() != 1 {
		t.Fatalf("payout.sent %d, provider requests %d", n, f.submits())
	}
}

func TestLifecycleSimulatedAsyncAgainstPostgresAPI(t *testing.T) {
	st := startStack(t)
	sim := &SimulatedAsync{Delay: 300 * time.Millisecond, Secret: src("int")}
	mr := NewMobileRail(nil, []Provider{sim}, nil, &FX{}, nil)
	gw := st.gateway(mr, mr)
	sim.CallbackURL = gw.URL + "/webhooks/simulated-async"
	caseID, access, ap := st.approvedCase()
	code, out := st.pay(gw, ap)
	if code != 200 || out["status"] != "pending" {
		t.Fatalf("pay: %d %v", code, out)
	}
	if st.caseStatus(caseID, access) == "paid" {
		t.Fatal("must be pending first")
	}
	for i := 0; i < 60 && st.caseStatus(caseID, access) != "paid"; i++ {
		time.Sleep(100 * time.Millisecond)
	}
	if st.caseStatus(caseID, access) != "paid" || countOf(st.logTypes(caseID), "payout.sent") != 1 {
		t.Fatalf("simulated async did not settle: %v", st.logTypes(caseID))
	}
}

// With polling alone (no callback), the settlement worker finishes the payout.
func TestLifecycleSimulatedAsyncSettledByWorkerAlone(t *testing.T) {
	st := startStack(t)
	sim := &SimulatedAsync{Delay: 200 * time.Millisecond, Secret: src("int")} // no CallbackURL
	mr := NewMobileRail(nil, []Provider{sim}, nil, &FX{}, nil)
	mr.pollBase, mr.pollCap, mr.confirmedGrace = 50*time.Millisecond, 50*time.Millisecond, 0
	gw := st.gateway(mr, mr)
	_ = gw
	caseID, access, ap := st.approvedCase()
	if code, out := st.pay(gw, ap); code != 200 {
		t.Fatalf("%d %v", code, out)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go mr.Run(ctx, 100*time.Millisecond)
	for i := 0; i < 80 && st.caseStatus(caseID, access) != "paid"; i++ {
		time.Sleep(100 * time.Millisecond)
	}
	if st.caseStatus(caseID, access) != "paid" {
		t.Fatal("the worker did not settle the payout")
	}
}

func postRaw(url string, hdr map[string]string, body []byte) int {
	req, _ := http.NewRequest("POST", url, bytes.NewReader(body))
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0
	}
	resp.Body.Close()
	return resp.StatusCode
}

func contains(ss []string, s string) bool { return countOf(ss, s) > 0 }
func countOf(ss []string, s string) int {
	n := 0
	for _, x := range ss {
		if x == s {
			n++
		}
	}
	return n
}
