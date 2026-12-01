package chainctl

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"glassbox/lib/chain"
	"glassbox/lib/chain/chaintest"
)

const (
	adminKey  = "c9afa9d845ba75166b5c215767b1d6934e50c3db36e89b127b8a622b120f6721"
	contract  = "tst1delegationscontract"
	tokenHash = "sha256:" + "ab12ab12ab12ab12ab12ab12ab12ab12ab12ab12ab12ab12ab12ab12ab12ab12"
)

type rig struct {
	node *chaintest.Node
	env  map[string]string
	addr string // admin address
	// noYes stops run adding --yes, so a test can see the gate itself.
	noYes bool
}

func newRig(t *testing.T) *rig {
	t.Helper()
	n := chaintest.New("test-chain-1", "tst", "utok", "2500", 300000)
	t.Cleanup(n.Close)
	env := map[string]string{"ME_REST_URL": n.URL, "ME_CHAIN_ID": "test-chain-1", "ME_EXPECT_CHAIN_ID": "test-chain-1", "ME_BECH32_PREFIX": "tst", "ME_FEE_DENOM": "utok",
		"ME_FEE_AMOUNT": "2500", "ME_GAS_LIMIT": "300000", "ME_DELEGATIONS_CONTRACT": contract, "ME_ADMIN_KEY_HEX": adminKey}
	cfg, _, err := configFromEnv(func(k string) string { return env[k] })
	if err != nil {
		t.Fatal(err)
	}
	c, err := chain.NewClient(cfg)
	if err != nil {
		t.Fatal(err)
	}
	n.AddAccount(c.Address(), 4, 0)
	return &rig{node: n, env: env, addr: c.Address()}
}

func (r *rig) run(args ...string) (stdout, stderr string, err error) {
	var o, e bytes.Buffer
	if !r.noYes && !readOnlyArgs(args) {
		args = append(append([]string{}, args...), "--yes")
	}
	err = run(context.Background(), args, func(k string) string { return r.env[k] }, &o, &e)
	return o.String(), e.String(), err
}

// readOnlyArgs reports invocations that never send (so need no --yes).
func readOnlyArgs(args []string) bool {
	for _, a := range args {
		switch a {
		case "status", "address", "--help", "-h", "help":
			return true
		}
	}
	return false
}

func (r *rig) registerArgs(over map[string]string) []string {
	flags := map[string]string{"--id": "dlg_1", "--agent-address": r.addr, "--token-hash": tokenHash, "--per-tx-cents": "25000",
		"--per-period-cents": "500000", "--period-secs": "604800", "--expires": time.Now().Add(48 * time.Hour).UTC().Format(time.RFC3339)}
	for k, v := range over {
		if v == "-" {
			delete(flags, k)
		} else {
			flags[k] = v
		}
	}
	args := []string{"register-delegation"}
	for k, v := range flags {
		args = append(args, k, v)
	}
	return args
}

func TestRegisterAndRevoke(t *testing.T) {
	r := newRig(t)
	exp := time.Now().Add(48 * time.Hour).UTC().Truncate(time.Second)
	out, errOut, err := r.run(r.registerArgs(map[string]string{"--expires": exp.Format(time.RFC3339)})...)
	if err != nil {
		t.Fatal(err, errOut)
	}
	txs := r.node.Submitted()
	if len(txs) != 1 || strings.TrimSpace(out) != txs[0].Hash {
		t.Fatalf("output %q, txs %d", out, len(txs))
	}
	want, _ := chain.RegisterMsg("dlg_1", r.addr, tokenHash, chain.Caps{PerTxCents: 25000, PerPeriodCents: 500000, PeriodSecs: 604800}, exp)
	if string(txs[0].Msg) != string(want) || txs[0].Contract != contract || txs[0].Sender != r.addr {
		t.Fatalf("tx %+v\nwant msg %s", txs[0], want)
	}

	out, errOut, err = r.run("revoke-delegation", "--id", "dlg_1")
	if err != nil {
		t.Fatal(err, errOut)
	}
	txs = r.node.Submitted()
	wantRevoke, _ := chain.RevokeMsg("dlg_1")
	if len(txs) != 2 || string(txs[1].Msg) != string(wantRevoke) || strings.TrimSpace(out) != txs[1].Hash {
		t.Fatalf("revoke: %q %+v", out, txs)
	}
	if p := r.node.Problems(); len(p) != 0 {
		t.Fatal(p)
	}
	var m map[string]any
	if json.Unmarshal(txs[1].Msg, &m) != nil || m["revoke"] == nil {
		t.Fatalf("not a revoke: %s", txs[1].Msg)
	}
}

func TestBadFlagsSendNothing(t *testing.T) {
	r := newRig(t)
	bad := map[string][]string{
		"no id":                r.registerArgs(map[string]string{"--id": "-"}),
		"empty id":             r.registerArgs(map[string]string{"--id": " "}),
		"no agent":             r.registerArgs(map[string]string{"--agent-address": "-"}),
		"agent not bech32":     r.registerArgs(map[string]string{"--agent-address": "tst1notvalid"}),
		"agent other chain":    r.registerArgs(map[string]string{"--agent-address": "cosmos1qypqxpq9qcrsszg2pvxq6rs0zqg3yyc5lzv7xu"}),
		"token hash no prefix": r.registerArgs(map[string]string{"--token-hash": strings.TrimPrefix(tokenHash, "sha256:")}),
		"token hash upper":     r.registerArgs(map[string]string{"--token-hash": strings.ToUpper(tokenHash)}),
		"zero per tx":          r.registerArgs(map[string]string{"--per-tx-cents": "0"}),
		"missing period":       r.registerArgs(map[string]string{"--period-secs": "-"}),
		"tx above period":      r.registerArgs(map[string]string{"--per-tx-cents": "600000"}),
		"negative cents":       r.registerArgs(map[string]string{"--per-tx-cents": "-5"}),
		"expiry not rfc3339":   r.registerArgs(map[string]string{"--expires": "tomorrow"}),
		"expiry in the past":   r.registerArgs(map[string]string{"--expires": "2020-01-01T00:00:00Z"}),
		"missing expiry":       r.registerArgs(map[string]string{"--expires": "-"}),
		"unknown flag":         append(r.registerArgs(nil), "--frobnicate"),
		"stray argument":       append(r.registerArgs(nil), "extra"),
		"revoke without id":    {"revoke-delegation"},
		"unknown subcommand":   {"burn-everything"},
		"no subcommand":        {},
	}
	for name, args := range bad {
		t.Run(name, func(t *testing.T) {
			out, _, err := r.run(args...)
			if err == nil || out != "" {
				t.Fatalf("accepted: err=%v out=%q", err, out)
			}
		})
	}
	if n := len(r.node.Submitted()); n != 0 {
		t.Fatalf("%d transactions were sent", n)
	}
}

func TestMissingOrBadEnv(t *testing.T) {
	r := newRig(t)
	for _, name := range []string{"ME_REST_URL", "ME_CHAIN_ID", "ME_BECH32_PREFIX", "ME_FEE_DENOM", "ME_FEE_AMOUNT", "ME_GAS_LIMIT", "ME_DELEGATIONS_CONTRACT", "ME_ADMIN_KEY_HEX"} {
		saved := r.env[name]
		delete(r.env, name)
		_, _, err := r.run("revoke-delegation", "--id", "dlg_1")
		if err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("without %s: %v", name, err)
		}
		r.env[name] = saved
	}
	for _, bad := range []string{"nothex", adminKey[:60], strings.Repeat("00", 32)} {
		r.env["ME_ADMIN_KEY_HEX"] = bad
		_, errOut, err := r.run("revoke-delegation", "--id", "dlg_1")
		if err == nil || strings.Contains(err.Error()+errOut, bad) {
			t.Errorf("bad key %q: %v", bad, err)
		}
	}
	r.env["ME_ADMIN_KEY_HEX"] = adminKey
	r.env["ME_GAS_LIMIT"] = "lots"
	if _, _, err := r.run("revoke-delegation", "--id", "dlg_1"); err == nil {
		t.Error("bad gas accepted")
	}
	if len(r.node.Submitted()) != 0 {
		t.Fatal("transaction sent despite bad env")
	}
}

func TestChainFailureIsAnErrorWithoutTheKey(t *testing.T) {
	r := newRig(t)
	r.node.BroadcastCode, r.node.BroadcastLog = 13, "insufficient fee"
	out, errOut, err := r.run("revoke-delegation", "--id", "dlg_1")
	if err == nil || out != "" || !strings.Contains(err.Error(), "insufficient fee") {
		t.Fatalf("out=%q err=%v", out, err)
	}
	r.node.BroadcastCode = 0
	r.node.DeliverCode, r.node.DeliverLog = 5, "unauthorized: not an admin"
	out, errOut2, err2 := r.run("revoke-delegation", "--id", "dlg_1")
	if err2 == nil || out != "" {
		t.Fatalf("failed in block yet success: %q %v", out, err2)
	}
	for _, s := range []string{errOut, errOut2, err.Error(), err2.Error()} {
		if strings.Contains(s, adminKey) {
			t.Fatal("key in output")
		}
	}
}

func TestKeyNeverAppearsInOutput(t *testing.T) {
	r := newRig(t)
	var all strings.Builder
	for _, args := range [][]string{r.registerArgs(nil), {"revoke-delegation", "--id", "dlg_1"}, {"--help"}, {"register-delegation", "-h"}, {"revoke-delegation", "--id", ""}, {}} {
		out, errOut, err := r.run(args...)
		all.WriteString(out + errOut)
		if err != nil {
			all.WriteString(err.Error())
		}
	}
	if s := all.String(); strings.Contains(s, adminKey) || strings.Contains(s, strings.ToUpper(adminKey)) {
		t.Fatal("the admin key appeared in output")
	}
}

func TestHelpWarnsAboutTheAdminKey(t *testing.T) {
	r := newRig(t)
	_, errOut, err := r.run("--help")
	if err == nil || !strings.Contains(errOut, "must NOT be set on the API server") && !strings.Contains(errOut, "must NOT") {
		t.Fatalf("help: %v\n%s", err, errOut)
	}
	if !strings.Contains(errOut, "own machine") {
		t.Fatalf("help should say it runs on the admin's own machine:\n%s", errOut)
	}
}
