package chainctl

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// scConfig edits the drig's deploy.json into one that also deploys a test stablecoin the treasury holds.
func (r *drig) scConfig(t *testing.T, edit func(m map[string]any)) string {
	t.Helper()
	raw, _ := os.ReadFile(r.cfg)
	var m map[string]any
	json.Unmarshal(raw, &m)
	m["contracts"].(map[string]any)["stablecoin"] = map[string]any{"wasm": "stablecoin.wasm"}
	m["stablecoin"] = map[string]any{
		"name": "Glassbox Test Dollar", "symbol": "tUSD", "minter": r.addr, "cap": "1000000000000",
		"initial_balances": []map[string]string{{"address": otherAddr(t, 21), "amount": "5000000"}},
	}
	t2 := m["treasury"].(map[string]any)
	delete(t2, "denom")
	if edit != nil {
		edit(m)
	}
	if err := os.WriteFile(filepath.Join(r.dir, "stablecoin.wasm"), []byte("\x00asm\x01\x00\x00\x00stablecoin"), 0o644); err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(m)
	p := filepath.Join(r.dir, "sc-deploy.json")
	os.WriteFile(p, b, 0o644)
	return p
}

func TestDeployWithAStablecoinDeploysTheTokenBeforeATreasuryThatHoldsIt(t *testing.T) {
	r := newDRig(t)
	r.cfg = r.scConfig(t, nil)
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
	// order: anchor, delegations, stablecoin, treasury
	token := txs[6]
	var tok struct {
		Symbol   string `json:"symbol"`
		Decimals int    `json:"decimals"`
		Mint     struct {
			Minter string `json:"minter"`
			Cap    string `json:"cap"`
		} `json:"mint"`
	}
	if err := json.Unmarshal(token.Msg, &tok); err != nil || tok.Symbol != "tUSD" || tok.Decimals != 6 || tok.Mint.Minter != r.addr || tok.Mint.Cap != "1000000000000" {
		t.Fatalf("token init: %s (%v)", token.Msg, err)
	}
	var tr struct {
		Denom        string `json:"denom"`
		Cw20         string `json:"cw20"`
		UnitsPerCent string `json:"units_per_cent"`
	}
	if err := json.Unmarshal(txs[7].Msg, &tr); err != nil || tr.Denom != "tUSD" || tr.UnitsPerCent != "10000" || tr.Cw20 == "" {
		t.Fatalf("treasury init: %s (%v)", txs[7].Msg, err)
	}
	raw, _ := os.ReadFile(filepath.Join(r.dir, "deployment.json"))
	var d Deployment
	if err := json.Unmarshal(raw, &d); err != nil {
		t.Fatal(err)
	}
	if tr.Cw20 != d.Contracts["stablecoin"].Address || d.Env["ME_STABLECOIN_CONTRACT"] != tr.Cw20 {
		t.Fatalf("the treasury names %q, the deployment recorded %q / %q", tr.Cw20, d.Contracts["stablecoin"].Address, d.Env["ME_STABLECOIN_CONTRACT"])
	}
}

func TestStablecoinDeployConfigValidation(t *testing.T) {
	for name, tc := range map[string]struct {
		edit func(m map[string]any)
		want string
	}{
		"wrong rate":       {func(m map[string]any) { m["treasury"].(map[string]any)["units_per_cent"] = "1" }, "units_per_cent must be 10000"},
		"denom is not sym": {func(m map[string]any) { m["treasury"].(map[string]any)["denom"] = "USDC" }, "not the stablecoin's symbol"},
		"two tokens":       {func(m map[string]any) { m["treasury"].(map[string]any)["cw20"] = otherAddr(t, 5) }, "use one"},
		"no minter":        {func(m map[string]any) { m["stablecoin"].(map[string]any)["minter"] = "" }, "stablecoin.minter"},
		"no cap":           {func(m map[string]any) { m["stablecoin"].(map[string]any)["cap"] = "0" }, "stablecoin.cap"},
		"short symbol":     {func(m map[string]any) { m["stablecoin"].(map[string]any)["symbol"] = "US" }, "symbol"},
		"supply over cap":  {func(m map[string]any) { m["stablecoin"].(map[string]any)["cap"] = "100" }, "more than stablecoin.cap"},
		"bad grant address": {func(m map[string]any) {
			m["stablecoin"].(map[string]any)["initial_balances"] = []map[string]string{{"address": "nope", "amount": "1"}}
		}, "initial_balances"},
	} {
		r := newDRig(t)
		r.cfg = r.scConfig(t, tc.edit)
		out, err := r.deploy("--expect-chain-id", dChain, "--yes")
		if err == nil || !strings.Contains(err.Error()+out, tc.want) {
			t.Errorf("%s: got %v %s, want %q", name, err, out, tc.want)
		}
		if n := len(r.node.Submitted()); n != 0 {
			t.Errorf("%s: %d transactions sent", name, n)
		}
	}
}

func TestADeployedTokenWithoutAStablecoinSectionNeedsADenomAndAnAddress(t *testing.T) {
	r := newDRig(t)
	raw, _ := os.ReadFile(r.cfg)
	var m map[string]any
	json.Unmarshal(raw, &m)
	m["treasury"].(map[string]any)["cw20"] = "nope"
	b, _ := json.Marshal(m)
	os.WriteFile(r.cfg, b, 0o644)
	if out, err := r.deploy("--expect-chain-id", dChain, "--yes"); err == nil || !strings.Contains(err.Error()+out, "treasury.cw20") {
		t.Fatalf("a bad cw20 address was accepted: %v %s", err, out)
	}
	m["treasury"].(map[string]any)["cw20"] = otherAddr(t, 6)
	b, _ = json.Marshal(m)
	os.WriteFile(r.cfg, b, 0o644)
	out, err := r.deploy("--expect-chain-id", dChain, "--yes")
	if err != nil {
		t.Fatal(err, out)
	}
	var tr struct {
		Cw20 string `json:"cw20"`
	}
	json.Unmarshal(r.node.Submitted()[5].Msg, &tr)
	if tr.Cw20 != m["treasury"].(map[string]any)["cw20"] {
		t.Fatalf("treasury init: %s", r.node.Submitted()[5].Msg)
	}
}
