package chainctl

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"glassbox/lib"
	"glassbox/lib/chain"
	"glassbox/lib/chain/chaintest"
)

const (
	dChain = "testnet-9"
	dKey   = "7a5b3c1d9e8f0a1b2c3d4e5f60718293a4b5c6d7e8f9011223344556677889aa"
)

type drig struct {
	t    *testing.T
	node *chaintest.Node
	env  map[string]string
	dir  string
	addr string
	cfg  string
}

func newDRig(t *testing.T) *drig {
	t.Helper()
	n := chaintest.New(dChain, "tst", "utok", "0", 1)
	t.Cleanup(n.Close)
	n.SetLimits("store_code", 5_000_000, "100000")
	n.SetLimits("instantiate", 500_000, "10000")
	n.SetMinGasPrice("0.02")
	env := map[string]string{"ME_REST_URL": n.URL, "ME_CHAIN_ID": dChain, "ME_BECH32_PREFIX": "tst", "ME_FEE_DENOM": "utok", "ME_DEPLOYER_KEY_HEX": dKey}
	cl, _, err := deployerClient(func(k string) string { return env[k] }, 1, "0")
	if err != nil {
		t.Fatal(err)
	}
	n.AddAccount(cl.Address(), 3, 0)
	n.SetBalance(cl.Address(), "utok", "10000000")
	dir := t.TempDir()
	for _, f := range []string{"anchor", "delegations", "treasury"} {
		if err := os.WriteFile(filepath.Join(dir, f+".wasm"), []byte("\x00asm\x01\x00\x00\x00"+f), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	logPub := lib.DevSigner(lib.RoleLog).DID
	rulesPub := hex.EncodeToString(must(lib.PubFromDID(lib.DevSigner(lib.RoleRules).DID)))
	cfg := map[string]any{
		"contracts":    map[string]any{"anchor": map[string]any{"wasm": "anchor.wasm"}, "delegations": map[string]any{"wasm": "delegations.wasm"}, "treasury": map[string]any{"wasm": "treasury.wasm"}},
		"anchor":       map[string]any{"operators": []string{cl.Address()}, "log_pubkey": logPub},
		"delegations":  map[string]any{"admins": []string{cl.Address()}},
		"treasury":     map[string]any{"denom": "utok", "rules_pubkey": rulesPub, "units_per_cent": "10000"},
		"label_prefix": "gb-test",
		"admin":        cl.Address(),
		"gas":          map[string]any{"store_code": map[string]any{"gas_limit": 5_000_000, "fee": "100000"}, "instantiate": map[string]any{"gas_limit": 500_000, "fee": "10000"}},
	}
	b, _ := json.Marshal(cfg)
	path := filepath.Join(dir, "deploy.json")
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatal(err)
	}
	return &drig{t: t, node: n, env: env, dir: dir, addr: cl.Address(), cfg: path}
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

func (r *drig) run(args ...string) (string, string, error) {
	var o, e bytes.Buffer
	err := run(context.Background(), args, func(k string) string { return r.env[k] }, &o, &e)
	return o.String(), e.String(), err
}

func (r *drig) deploy(extra ...string) (string, error) {
	out, _, err := r.run(append([]string{"deploy", "--config", r.cfg, "--out", filepath.Join(r.dir, "deployment.json")}, extra...)...)
	return out, err
}

func (r *drig) sent() int { return len(r.node.Submitted()) }

func TestDeployDryRunSendsNothing(t *testing.T) {
	r := newDRig(t)
	out, err := r.deploy("--expect-chain-id", dChain, "--dry-run")
	if err != nil {
		t.Fatal(err, out)
	}
	for _, want := range []string{"PLAN", dChain, r.addr, "anchor", "delegations", "treasury", "sha256", "bytes", "total fees:    330000utok", "dry run complete: nothing was broadcast"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if r.sent() != 0 {
		t.Fatalf("dry run sent %d transactions", r.sent())
	}
	if _, err := os.Stat(filepath.Join(r.dir, "deployment.json")); err == nil {
		t.Fatal("dry run wrote deployment.json")
	}
	if a := r.node.Accounts[r.addr]; a.Sequence != 0 {
		t.Fatal("dry run consumed a sequence number")
	}
}

func TestDeployNeedsYes(t *testing.T) {
	r := newDRig(t)
	out, err := r.deploy("--expect-chain-id", dChain)
	if err == nil || !strings.Contains(err.Error(), "--yes") || !strings.Contains(out, "Nothing was sent") {
		t.Fatalf("err=%v out=%s", err, out)
	}
	if r.sent() != 0 {
		t.Fatal("sent without --yes")
	}
}

func TestDeployPreflightRefusals(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(r *drig)
		args   []string
		want   string
	}{
		{"no expect-chain-id", func(r *drig) {}, nil, "--expect-chain-id is required"},
		{"wrong expected chain", func(r *drig) {}, []string{"--expect-chain-id", "other-1"}, "ME_CHAIN_ID"},
		{"node reports another chain", func(r *drig) { r.node.NodeNetwork = "mainnet-1" }, []string{"--expect-chain-id", dChain}, `reports chain id "mainnet-1"`},
		{"account missing", func(r *drig) { delete(r.node.Accounts, r.addr) }, []string{"--expect-chain-id", dChain}, "does not exist"},
		{"balance too low", func(r *drig) { r.node.SetBalance(r.addr, "utok", "329999") }, []string{"--expect-chain-id", dChain}, "does not cover the fees"},
		{"fee below min gas price", func(r *drig) { r.node.SetMinGasPrice("0.03") }, []string{"--expect-chain-id", dChain}, "below the node's minimum gas price"},
		{"gas below the per-byte cost of the transaction", func(r *drig) { r.node.SetTxSizeCost("100000000") }, []string{"--expect-chain-id", dChain}, "size alone"},
		{"upload nobody", func(r *drig) { r.node.SetUpload("Nobody") }, []string{"--expect-chain-id", dChain}, "not allowed to upload"},
		{"upload other addresses", func(r *drig) { r.node.SetUpload("AnyOfAddresses", "tst1else") }, []string{"--expect-chain-id", dChain}, "not allowed to upload"},
		{"yes and dry-run", func(r *drig) {}, []string{"--expect-chain-id", dChain, "--yes", "--dry-run"}, "mutually exclusive"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := newDRig(t)
			tc.mutate(r)
			args := append(append([]string{}, tc.args...), "--yes")
			if tc.name == "yes and dry-run" {
				args = tc.args
			}
			_, err := r.deploy(args...)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
			if r.sent() != 0 {
				t.Fatalf("%d transactions sent despite refusal", r.sent())
			}
		})
	}
	// An upload allow-list that names the deployer passes.
	r := newDRig(t)
	r.node.SetUpload("AnyOfAddresses", r.addr)
	if _, err := r.deploy("--expect-chain-id", dChain, "--dry-run"); err != nil {
		t.Fatal(err)
	}
}

func TestDeployEndToEnd(t *testing.T) {
	r := newDRig(t)
	out, err := r.deploy("--expect-chain-id", dChain, "--yes")
	if err != nil {
		t.Fatal(err, out)
	}
	if p := r.node.Problems(); len(p) != 0 {
		t.Fatal(p)
	}
	txs := r.node.Submitted()
	if len(txs) != 6 {
		t.Fatalf("%d txs", len(txs))
	}
	kinds := []string{"store_code", "store_code", "store_code", "instantiate", "instantiate", "instantiate"}
	for i, tx := range txs {
		if tx.Kind != kinds[i] || tx.Sender != r.addr || tx.Sequence != uint64(i) {
			t.Fatalf("tx %d: %+v", i, tx)
		}
	}
	for i, name := range contractOrder {
		w, _ := os.ReadFile(filepath.Join(r.dir, name+".wasm"))
		if txs[i].WasmSHA256 != chain.WasmSHA256(w) {
			t.Fatalf("stored the wrong bytes for %s", name)
		}
	}
	raw, err := os.ReadFile(filepath.Join(r.dir, "deployment.json"))
	if err != nil {
		t.Fatal(err)
	}
	var d Deployment
	if err := json.Unmarshal(raw, &d); err != nil {
		t.Fatal(err)
	}
	if !d.Complete || d.ChainID != dChain || d.Deployer != r.addr || d.Env["ME_TREASURY_CONTRACT"] != d.Contracts["treasury"].Address {
		t.Fatalf("deployment: %s", raw)
	}
	for i, name := range contractOrder {
		c := d.Contracts[name]
		if c.CodeID != uint64(i+1) || c.StoreTx != txs[i].Hash || c.InstantiateTx != txs[3+i].Hash || c.Address != txs[3+i].Contract ||
			c.Label != "gb-test-"+name || len(c.WasmSHA256) != 64 || c.WasmSize == 0 || txs[3+i].Admin != r.addr || txs[3+i].CodeID != c.CodeID {
			t.Fatalf("%s: %+v", name, c)
		}
	}
	// instantiate messages
	var am struct {
		Operators []string `json:"operators"`
		LogPubkey []byte   `json:"log_pubkey"`
	}
	json.Unmarshal(txs[3].Msg, &am)
	if len(am.Operators) != 1 || am.Operators[0] != r.addr || !bytes.Equal(am.LogPubkey, lib.DevSigner(lib.RoleLog).Priv.Public().(ed25519.PublicKey)) {
		t.Fatalf("anchor init: %s", txs[3].Msg)
	}
	var dm struct{ Admins []string }
	json.Unmarshal(txs[4].Msg, &dm)
	if len(dm.Admins) != 1 {
		t.Fatalf("delegations init: %s", txs[4].Msg)
	}
	var tm struct {
		Denom        string `json:"denom"`
		RulesPubkey  []byte `json:"rules_pubkey"`
		Delegations  string `json:"delegations"`
		UnitsPerCent string `json:"units_per_cent"`
	}
	json.Unmarshal(txs[5].Msg, &tm)
	if tm.Delegations != d.Contracts["delegations"].Address || tm.Denom != "utok" || tm.UnitsPerCent != "10000" ||
		!bytes.Equal(tm.RulesPubkey, lib.DevSigner(lib.RoleRules).Priv.Public().(ed25519.PublicKey)) {
		t.Fatalf("treasury init: %s", txs[5].Msg)
	}
	if strings.Contains(out, dKey) || strings.Contains(string(raw), dKey) {
		t.Fatal("key leaked")
	}
	// A second run refuses to overwrite the result.
	r.node.AddAccount(r.addr, 3, 6)
	before := r.sent()
	if _, err := r.deploy("--expect-chain-id", dChain, "--yes"); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("overwrite: %v", err)
	}
	if r.sent() != before {
		t.Fatal("second deploy sent transactions")
	}
}

func TestDeployFailurePartwayKeepsProgress(t *testing.T) {
	r := newDRig(t)
	r.node.OnAccept = func(n *chaintest.Node, tx chaintest.Tx) {
		if tx.Kind == "instantiate" && tx.CodeID == 3 {
			n.DeliverCode, n.DeliverLog = 5, "out of gas in location: wasm contract"
		}
	}
	// The failing tx is the third instantiate: the first two contracts exist.
	_, err := r.deploy("--expect-chain-id", dChain, "--yes")
	if err == nil || !strings.Contains(err.Error(), "instantiate treasury") || !strings.Contains(err.Error(), "deployment.json") {
		t.Fatalf("err = %v", err)
	}
	raw, _ := os.ReadFile(filepath.Join(r.dir, "deployment.json"))
	var d Deployment
	json.Unmarshal(raw, &d)
	if d.Complete || d.Contracts["treasury"].CodeID != 3 || d.Contracts["treasury"].Address != "" || d.Contracts["delegations"].Address == "" ||
		d.Contracts["treasury"].InstantiateTx == "" {
		t.Fatalf("partial result: %s", raw)
	}
}

func TestDeploySimulate(t *testing.T) {
	r := newDRig(t)
	r.node.SetSimulateGas(3_492_447)
	out, err := r.deploy("--expect-chain-id", dChain, "--simulate")
	if err != nil || strings.Count(out, "simulated gas, store-code") != 3 || !strings.Contains(out, "3492447") {
		t.Fatalf("%v\n%s", err, out)
	}
	if r.sent() != 0 {
		t.Fatal("simulate sent transactions")
	}
}

func TestDeployConfigValidation(t *testing.T) {
	r := newDRig(t)
	raw, _ := os.ReadFile(r.cfg)
	var base map[string]any
	json.Unmarshal(raw, &base)
	edit := func(f func(m map[string]any)) string {
		var m map[string]any
		json.Unmarshal(raw, &m)
		f(m)
		b, _ := json.Marshal(m)
		p := filepath.Join(r.dir, "edited.json")
		os.WriteFile(p, b, 0o644)
		return p
	}
	cases := map[string]func(m map[string]any){
		"unknown field": func(m map[string]any) { m["surprise"] = 1 },
		"wrong prefix": func(m map[string]any) {
			m["anchor"].(map[string]any)["operators"] = []string{"cosmos1qypqxpq9qcrsszg2pvxq6rs0zqg3yyc5lzv7xu"}
		},
		"no operators": func(m map[string]any) { m["anchor"].(map[string]any)["operators"] = []string{} },
		"short key": func(m map[string]any) {
			m["anchor"].(map[string]any)["log_pubkey"] = base64.StdEncoding.EncodeToString([]byte("short"))
		},
		"zero units":     func(m map[string]any) { m["treasury"].(map[string]any)["units_per_cent"] = "0" },
		"no label":       func(m map[string]any) { m["label_prefix"] = "" },
		"no gas":         func(m map[string]any) { m["gas"] = map[string]any{} },
		"fractional fee": func(m map[string]any) { m["gas"].(map[string]any)["store_code"].(map[string]any)["fee"] = "1.5" },
		"bad admin":      func(m map[string]any) { m["admin"] = "nonsense" },
		"missing wasm":   func(m map[string]any) { m["contracts"].(map[string]any)["anchor"] = map[string]any{} },
	}
	for name, f := range cases {
		if _, err := LoadDeployConfig(edit(f), "tst"); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	// A pinned checksum that does not match refuses before any request.
	p := edit(func(m map[string]any) {
		m["contracts"].(map[string]any)["anchor"] = map[string]any{"wasm": "anchor.wasm", "sha256": strings.Repeat("0", 64)}
	})
	_, _, err := r.run("deploy", "--config", p, "--expect-chain-id", dChain, "--dry-run")
	if err == nil || !strings.Contains(err.Error(), "pins") {
		t.Fatalf("pin: %v", err)
	}
	if r.sent() != 0 {
		t.Fatal("sent")
	}
}

func TestStoreCodeAndInstantiateCommands(t *testing.T) {
	r := newDRig(t)
	wasm := filepath.Join(r.dir, "anchor.wasm")
	base := []string{"store-code", "--wasm", wasm, "--gas-limit", "5000000", "--fee", "100000"}
	// refusals
	if _, _, err := r.run(append(base, "--yes")...); err == nil || !strings.Contains(err.Error(), "--expect-chain-id") {
		t.Fatalf("%v", err)
	}
	if _, _, err := r.run(append(base, "--expect-chain-id", dChain)...); err == nil || !strings.Contains(err.Error(), "--yes") {
		t.Fatalf("%v", err)
	}
	if _, _, err := r.run("store-code", "--wasm", wasm, "--expect-chain-id", dChain, "--yes"); err == nil {
		t.Fatal("no gas-limit accepted")
	}
	low := []string{"store-code", "--wasm", wasm, "--gas-limit", "5000000", "--fee", "1000", "--expect-chain-id", dChain, "--yes"}
	if _, _, err := r.run(low...); err == nil || !strings.Contains(err.Error(), "minimum gas price") {
		t.Fatalf("%v", err)
	}
	out, _, err := r.run(append(base, "--expect-chain-id", dChain, "--dry-run")...)
	if err != nil || !strings.Contains(out, "NOT sent") || r.sent() != 0 {
		t.Fatalf("dry run: %v %s sent=%d", err, out, r.sent())
	}
	out, _, err = r.run(append(base, "--expect-chain-id", dChain, "--yes")...)
	if err != nil {
		t.Fatal(err, out)
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	var res struct {
		CodeID uint64 `json:"code_id"`
		Tx     string `json:"tx"`
	}
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &res); err != nil || res.CodeID != 1 || res.Tx != r.node.Submitted()[0].Hash {
		t.Fatalf("result line %q: %v", lines[len(lines)-1], err)
	}

	msgFile := filepath.Join(r.dir, "init.json")
	os.WriteFile(msgFile, []byte(`{"admins":["`+r.addr+`"]}`), 0o644)
	inst := []string{"instantiate", "--code-id", "1", "--label", "mine", "--msg-file", msgFile, "--gas-limit", "500000", "--fee", "10000", "--expect-chain-id", dChain}
	if _, _, err := r.run(append(append([]string{}, inst...), "--admin", "nonsense", "--yes")...); err == nil {
		t.Fatal("bad admin accepted")
	}
	out, _, err = r.run(append(inst, "--yes")...)
	if err != nil {
		t.Fatal(err, out)
	}
	lines = strings.Split(strings.TrimSpace(out), "\n")
	var ir struct{ Contract, Tx string }
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &ir); err != nil || !strings.HasPrefix(ir.Contract, "tst1") {
		t.Fatalf("%q %v", lines[len(lines)-1], err)
	}
	r.node.SetSimulateGas(1234)
	out, _, err = r.run(append(inst, "--simulate")...)
	if err != nil || !strings.Contains(out, "simulated gas for instantiate: 1234") || r.sent() != 2 {
		t.Fatalf("simulate: %v %s", err, out)
	}
}

func TestAddressCommand(t *testing.T) {
	r := newDRig(t)
	out, _, err := r.run("address")
	if err != nil || strings.TrimSpace(out) != r.addr {
		t.Fatalf("%q %v (want %s)", out, err, r.addr)
	}
	if strings.Contains(out, dKey) {
		t.Fatal("key printed")
	}
	delete(r.env, "ME_BECH32_PREFIX")
	if _, _, err := r.run("address"); err == nil {
		t.Fatal("no prefix accepted")
	}
	if r.sent() != 0 {
		t.Fatal("address sent something")
	}
}

func TestDeployerClientPollSettings(t *testing.T) {
	base := map[string]string{"ME_REST_URL": "http://127.0.0.1:1", "ME_CHAIN_ID": dChain, "ME_BECH32_PREFIX": "tst", "ME_FEE_DENOM": "utok", "ME_DEPLOYER_KEY_HEX": dKey}
	with := func(kv ...string) func(string) string {
		m := map[string]string{}
		for k, v := range base {
			m[k] = v
		}
		for i := 0; i+1 < len(kv); i += 2 {
			m[kv[i]] = kv[i+1]
		}
		return func(k string) string { return m[k] }
	}
	_, cfg, err := deployerClient(with(), 1, "0")
	if err != nil || cfg.PollTimeout != 0 || cfg.HTTPClient != nil {
		t.Fatalf("defaults must be untouched: %v %+v", err, cfg)
	}
	_, cfg, err = deployerClient(with("ME_TX_POLL_TIMEOUT_SECONDS", " 300 ", "ME_HTTP_TIMEOUT_SECONDS", "120"), 1, "0")
	if err != nil || cfg.PollTimeout != 300*time.Second || cfg.HTTPClient == nil || cfg.HTTPClient.Timeout != 120*time.Second {
		t.Fatalf("%v %+v", err, cfg)
	}
	for _, bad := range []string{"0", "-5", "abc", "1.5", "3601"} {
		for _, name := range []string{"ME_TX_POLL_TIMEOUT_SECONDS", "ME_HTTP_TIMEOUT_SECONDS"} {
			if _, _, err := deployerClient(with(name, bad), 1, "0"); err == nil || !strings.Contains(err.Error(), name) {
				t.Errorf("%s=%q accepted: %v", name, bad, err)
			}
		}
	}
}

// A node that is slow to return a transaction (a store-code tx carries the whole wasm) must not make an included
// transaction look lost: with the request limit above the node's delay the upload is confirmed, and with it below
// the delay the settings are what decides, not a hard-coded 20 s.
func TestStoreCodeOnASlowNode(t *testing.T) {
	r := newDRig(t)
	target, _ := url.Parse(r.node.URL)
	rp := httputil.NewSingleHostReverseProxy(target)
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		if q.Method == http.MethodGet && strings.HasPrefix(q.URL.Path, "/cosmos/tx/v1beta1/txs/") {
			time.Sleep(1500 * time.Millisecond)
		}
		rp.ServeHTTP(w, q)
	}))
	t.Cleanup(slow.Close)
	r.env["ME_REST_URL"] = slow.URL
	args := []string{"store-code", "--wasm", filepath.Join(r.dir, "anchor.wasm"), "--gas-limit", "5000000", "--fee", "100000", "--expect-chain-id", dChain, "--yes"}

	r.env["ME_HTTP_TIMEOUT_SECONDS"], r.env["ME_TX_POLL_TIMEOUT_SECONDS"] = "1", "3"
	if _, _, err := r.run(args...); err == nil || !strings.Contains(err.Error(), "not included within 3s") {
		t.Fatalf("a request limit below the node's delay must show as not included: %v", err)
	}
	r.env["ME_HTTP_TIMEOUT_SECONDS"], r.env["ME_TX_POLL_TIMEOUT_SECONDS"] = "10", "30"
	out, _, err := r.run(args...)
	if err != nil || !strings.Contains(out, `"code_id"`) {
		t.Fatalf("a generous limit must confirm the upload: %v %s", err, out)
	}
}
