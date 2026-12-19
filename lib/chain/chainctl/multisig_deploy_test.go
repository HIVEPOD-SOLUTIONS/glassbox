package chainctl

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// msConfig edits the drig's deploy.json into one with a 2-of-3 multisig (the deployer is one member).
func (r *drig) msConfig(t *testing.T, edit func(m map[string]any)) string {
	t.Helper()
	raw, _ := os.ReadFile(r.cfg)
	var m map[string]any
	json.Unmarshal(raw, &m)
	delete(m, "admin") // set by the multisig
	m["contracts"].(map[string]any)["multisig"] = map[string]any{"wasm": "multisig.wasm"}
	m["multisig"] = map[string]any{
		"members":            []map[string]any{{"address": r.addr, "weight": 1}, {"address": otherAddr(t, 11), "weight": 1}, {"address": otherAddr(t, 12), "weight": 1}},
		"threshold":          2,
		"voting_period_secs": 259200,
	}
	m["treasury"].(map[string]any)["pausers"] = []string{otherAddr(t, 13)}
	m["treasury"].(map[string]any)["delay_secs"] = 3600
	m["treasury"].(map[string]any)["sweep_delay_secs"] = 7200
	if edit != nil {
		edit(m)
	}
	if err := os.WriteFile(filepath.Join(r.dir, "multisig.wasm"), []byte("\x00asm\x01\x00\x00\x00multisig"), 0o644); err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(m)
	p := filepath.Join(r.dir, "ms-deploy.json")
	os.WriteFile(p, b, 0o644)
	return p
}

func TestDeployWithAMultisigDeploysItFirstAndMakesItTheAdmin(t *testing.T) {
	r := newDRig(t)
	r.cfg = r.msConfig(t, nil)
	out, err := r.deploy("--expect-chain-id", dChain, "--yes")
	if err != nil {
		t.Fatal(err, out)
	}
	if p := r.node.Problems(); len(p) != 0 {
		t.Fatal(p)
	}
	txs := r.node.Submitted()
	if len(txs) != 8 {
		t.Fatalf("%d txs, want 4 uploads and 4 instantiations", len(txs))
	}
	kinds := []string{"store_code", "store_code", "store_code", "store_code", "instantiate", "instantiate", "instantiate", "instantiate"}
	for i, tx := range txs {
		if tx.Kind != kinds[i] || tx.Sequence != uint64(i) {
			t.Fatalf("tx %d: %+v", i, tx)
		}
	}
	// the multisig is uploaded and instantiated first, and its own code has no migrate admin
	w, _ := os.ReadFile(filepath.Join(r.dir, "multisig.wasm"))
	if txs[0].WasmSHA256 == "" || txs[4].CodeID != 1 || txs[4].Admin != "" {
		t.Fatalf("multisig upload/instantiate: %+v %+v", txs[0], txs[4])
	}
	_ = w
	var ms struct {
		Voters []struct {
			Addr   string `json:"addr"`
			Weight uint64 `json:"weight"`
		} `json:"voters"`
		Threshold struct {
			AbsoluteCount struct {
				Weight uint64 `json:"weight"`
			} `json:"absolute_count"`
		} `json:"threshold"`
		Period struct {
			Time uint64 `json:"time"`
		} `json:"max_voting_period"`
	}
	if err := json.Unmarshal(txs[4].Msg, &ms); err != nil || len(ms.Voters) != 3 || ms.Voters[0].Addr != r.addr || ms.Threshold.AbsoluteCount.Weight != 2 || ms.Period.Time != 259200 {
		t.Fatalf("multisig init: %s (%v)", txs[4].Msg, err)
	}
	msAddr := txs[4].Contract
	// the multisig is the CosmWasm admin of the three, and the admin inside each
	for _, i := range []int{5, 6, 7} {
		if txs[i].Admin != msAddr {
			t.Fatalf("instantiate %d: admin %q, want the multisig %s", i, txs[i].Admin, msAddr)
		}
	}
	var an struct {
		Admin string `json:"admin"`
	}
	json.Unmarshal(txs[5].Msg, &an)
	var dm struct{ Admins []string }
	json.Unmarshal(txs[6].Msg, &dm)
	var tm struct {
		Admin     string   `json:"admin"`
		Pausers   []string `json:"pausers"`
		DelaySecs uint64   `json:"delay_secs"`
	}
	json.Unmarshal(txs[7].Msg, &tm)
	if an.Admin != msAddr || tm.Admin != msAddr || len(tm.Pausers) != 1 || tm.DelaySecs != 3600 {
		t.Fatalf("anchor %s / treasury %s", txs[5].Msg, txs[7].Msg)
	}
	if len(dm.Admins) != 2 || dm.Admins[0] != msAddr || dm.Admins[1] != r.addr {
		t.Fatalf("delegations admins %v: want the multisig and the listed admin", dm.Admins)
	}
	raw, _ := os.ReadFile(filepath.Join(r.dir, "deployment.json"))
	var d Deployment
	json.Unmarshal(raw, &d)
	if !d.Complete || d.Admin != msAddr || d.Contracts["multisig"].Address != msAddr || d.Env["ME_MULTISIG_CONTRACT"] != msAddr ||
		d.Contracts["multisig"].CodeID != 1 || d.Contracts["treasury"].CodeID != 4 {
		t.Fatalf("deployment: %s", raw)
	}
	if !strings.Contains(out, "multisig") {
		t.Fatalf("the plan does not mention the multisig:\n%s", out)
	}
}

func TestDeployWithAMultisigAndNoListedDelegationsAdmins(t *testing.T) {
	r := newDRig(t)
	r.cfg = r.msConfig(t, func(m map[string]any) { m["delegations"] = map[string]any{"admins": []string{}} })
	if out, err := r.deploy("--expect-chain-id", dChain, "--yes"); err != nil {
		t.Fatal(err, out)
	}
	var dm struct{ Admins []string }
	json.Unmarshal(r.node.Submitted()[6].Msg, &dm)
	if len(dm.Admins) != 1 || dm.Admins[0] != r.node.Submitted()[4].Contract {
		t.Fatalf("delegations admins %v: want only the multisig", dm.Admins)
	}
}

func TestMultisigDeployDryRunSendsNothing(t *testing.T) {
	r := newDRig(t)
	r.cfg = r.msConfig(t, nil)
	out, err := r.deploy("--expect-chain-id", dChain, "--dry-run")
	if err != nil {
		t.Fatal(err, out)
	}
	if r.sent() != 0 || !strings.Contains(out, "multisig") {
		t.Fatalf("sent %d\n%s", r.sent(), out)
	}
	if !strings.Contains(out, "not migratable") || !strings.Contains(out, "locked for good") {
		t.Fatalf("the plan does not warn that the multisig is fixed:\n%s", out)
	}
	if _, err := r.deploy("--expect-chain-id", dChain); err == nil {
		t.Fatal("deploy without --yes did not stop")
	}
	if r.sent() != 0 {
		t.Fatal("sent")
	}
}

func TestMultisigDeployConfigValidation(t *testing.T) {
	r := newDRig(t)
	other := otherAddr(t, 11)
	cases := map[string]func(m map[string]any){
		"explicit admin":          func(m map[string]any) { m["admin"] = r.addr },
		"explicit treasury admin": func(m map[string]any) { m["treasury"].(map[string]any)["admin"] = r.addr },
		"explicit anchor admin":   func(m map[string]any) { m["anchor"].(map[string]any)["admin"] = r.addr },
		"no wasm":                 func(m map[string]any) { m["contracts"].(map[string]any)["multisig"] = map[string]any{} },
		"no members":              func(m map[string]any) { m["multisig"].(map[string]any)["members"] = []any{} },
		"threshold zero":          func(m map[string]any) { m["multisig"].(map[string]any)["threshold"] = 0 },
		"threshold above total":   func(m map[string]any) { m["multisig"].(map[string]any)["threshold"] = 4 },
		"threshold below half":    func(m map[string]any) { m["multisig"].(map[string]any)["threshold"] = 1 },
		"threshold exactly half": func(m map[string]any) {
			m["multisig"].(map[string]any)["members"] = []map[string]any{{"address": r.addr, "weight": 1}, {"address": other, "weight": 1}}
			m["multisig"].(map[string]any)["threshold"] = 1
		},
		"no voting period": func(m map[string]any) { m["multisig"].(map[string]any)["voting_period_secs"] = 0 },
		"zero weight": func(m map[string]any) {
			m["multisig"].(map[string]any)["members"] = []map[string]any{{"address": r.addr, "weight": 0}, {"address": other, "weight": 2}}
		},
		"duplicate member": func(m map[string]any) {
			m["multisig"].(map[string]any)["members"] = []map[string]any{{"address": r.addr, "weight": 1}, {"address": r.addr, "weight": 1}}
		},
		"member wrong prefix": func(m map[string]any) {
			m["multisig"].(map[string]any)["members"] = []map[string]any{{"address": "cosmos1qypqxpq9qcrsszg2pvxq6rs0zqg3yyc5lzv7xu", "weight": 1}}
			m["multisig"].(map[string]any)["threshold"] = 1
		},
		"unknown field": func(m map[string]any) { m["multisig"].(map[string]any)["quorum"] = 2 },
		"pausers without admin are fine with a multisig but a bad one is not": func(m map[string]any) {
			m["treasury"].(map[string]any)["pausers"] = []string{"nobody"}
		},
	}
	for name, f := range cases {
		p := r.msConfig(t, f)
		if _, err := LoadDeployConfig(p, "tst"); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	// a threshold of half or less is accepted only with the acknowledgement
	if _, err := LoadDeployConfig(r.msConfig(t, func(m map[string]any) {
		ms := m["multisig"].(map[string]any)
		ms["threshold"], ms["allow_low_threshold"] = 1, true
	}), "tst"); err != nil {
		t.Fatalf("acknowledged low threshold: %v", err)
	}
	// valid
	if _, err := LoadDeployConfig(r.msConfig(t, nil), "tst"); err != nil {
		t.Fatal(err)
	}
	// a multisig wasm without the section
	raw, _ := os.ReadFile(r.cfg)
	var m map[string]any
	json.Unmarshal(raw, &m)
	m["contracts"].(map[string]any)["multisig"] = map[string]any{"wasm": "multisig.wasm"}
	b, _ := json.Marshal(m)
	p := filepath.Join(r.dir, "nosection.json")
	os.WriteFile(p, b, 0o644)
	if _, err := LoadDeployConfig(p, "tst"); err == nil {
		t.Error("contracts.multisig without a multisig section accepted")
	}
}

func TestDeployConfigMeIDOptions(t *testing.T) {
	r := newDRig(t)
	edit := func(f func(tr map[string]any)) string {
		raw, _ := os.ReadFile(r.cfg)
		var m map[string]any
		json.Unmarshal(raw, &m)
		f(m["treasury"].(map[string]any))
		b, _ := json.Marshal(m)
		p := filepath.Join(r.dir, "meid.json")
		os.WriteFile(p, b, 0o644)
		return p
	}
	init := func(p string) map[string]any {
		cfg, err := LoadDeployConfig(p, "tst")
		if err != nil {
			t.Fatal(err)
		}
		b, _ := cfg.treasuryInit("tst1x", "")
		var m map[string]any
		json.Unmarshal(b, &m)
		return m
	}
	// absent: the instantiate message is exactly as before
	m := init(r.cfg)
	if _, ok := m["require_me_id"]; ok {
		t.Fatalf("require_me_id sent when not configured: %v", m)
	}
	if _, ok := m["min_kyc"]; ok {
		t.Fatalf("min_kyc sent when not configured: %v", m)
	}
	// required, default level (left to the contract's default of 1)
	m = init(edit(func(tr map[string]any) { tr["require_me_id"] = true }))
	if m["require_me_id"] != true || m["min_kyc"] != nil {
		t.Fatalf("%v", m)
	}
	// explicit levels, including 0 and 5
	for _, k := range []float64{0, 3, 5} {
		m = init(edit(func(tr map[string]any) { tr["require_me_id"] = true; tr["min_kyc"] = k }))
		if m["require_me_id"] != true || m["min_kyc"] != k {
			t.Fatalf("min_kyc %v: %v", k, m)
		}
	}
	for name, f := range map[string]func(tr map[string]any){
		"kyc above five":       func(tr map[string]any) { tr["require_me_id"] = true; tr["min_kyc"] = 6 },
		"kyc without required": func(tr map[string]any) { tr["min_kyc"] = 2 },
		"kyc negative":         func(tr map[string]any) { tr["require_me_id"] = true; tr["min_kyc"] = -1 },
	} {
		if _, err := LoadDeployConfig(edit(f), "tst"); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

// With an administrator and no delays, a change is proposed and applied in the same block: the
// delays protect nothing. Deploying that has to be said out loud.
func TestDeployRefusesAnAdministeredTreasuryWithZeroDelays(t *testing.T) {
	cases := map[string]func(m map[string]any){
		"no delay":       func(m map[string]any) { delete(m["treasury"].(map[string]any), "delay_secs") },
		"no sweep delay": func(m map[string]any) { delete(m["treasury"].(map[string]any), "sweep_delay_secs") },
		"both zero": func(m map[string]any) {
			delete(m["treasury"].(map[string]any), "delay_secs")
			delete(m["treasury"].(map[string]any), "sweep_delay_secs")
		},
	}
	for name, edit := range cases {
		t.Run(name, func(t *testing.T) {
			r := newDRig(t)
			r.cfg = r.msConfig(t, edit)
			out, err := r.deploy("--expect-chain-id", dChain, "--yes")
			if err == nil || !strings.Contains(err.Error()+out, "must be above zero") {
				t.Fatalf("want a refusal naming the delays: %v %s", err, out)
			}
			if len(r.node.Submitted()) != 0 {
				t.Fatal("something was sent for a refused configuration")
			}
		})
	}
	t.Run("acknowledged", func(t *testing.T) {
		r := newDRig(t)
		r.cfg = r.msConfig(t, func(m map[string]any) {
			tr := m["treasury"].(map[string]any)
			delete(tr, "delay_secs")
			delete(tr, "sweep_delay_secs")
			tr["allow_zero_delays"] = true
		})
		if out, err := r.deploy("--expect-chain-id", dChain, "--yes"); err != nil {
			t.Fatal(err, out)
		}
	})
}
