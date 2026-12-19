package chainctl

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"glassbox/lib/chain"
)

// deploy/stablecoin-testnet.deploy.example.json is what the runbook tells the owner to copy. It must keep loading as the schema moves: with its
// placeholders filled in (and stub wasm files in place of the real ones), the config loads and names the stablecoin as the treasury's asset.
func TestTheStablecoinTestnetTemplateLoads(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "deploy", "stablecoin-testnet.deploy.example.json"))
	if err != nil {
		t.Fatal(err)
	}
	addr := func(seed byte) string {
		s, err := chain.LocalSigner(bytes.Repeat([]byte{seed}, 32))
		if err != nil {
			t.Fatal(err)
		}
		a, err := chain.AddressFromPubKey("me", s.PubKey())
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	dir := t.TempDir()
	text := string(raw)
	for ph, v := range map[string]string{
		"<ANCHOR_OPERATOR_ADDRESS>":  addr(1),
		"<DELEGATION_ADMIN_ADDRESS>": addr(2),
		"<MINTER_ADDRESS>":           addr(3),
		"<DEPLOYER_ADDRESS>":         addr(4),
		"<MIGRATE_ADMIN_ADDRESS>":    addr(5),
		"<LOG_SIGNER_DID>":           strings.Repeat("ab", 32),
		"<RULES_SIGNER_DID>":         strings.Repeat("cd", 32),
	} {
		if !strings.Contains(text, ph) {
			t.Fatalf("the template lost its placeholder %s", ph)
		}
		text = strings.ReplaceAll(text, ph, v)
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(text), &m); err != nil {
		t.Fatal(err)
	}
	for name, c := range m["contracts"].(map[string]any) {
		stub := filepath.Join(dir, name+".wasm")
		if err := os.WriteFile(stub, []byte("\x00asm\x01\x00\x00\x00"+name), 0o644); err != nil {
			t.Fatal(err)
		}
		c.(map[string]any)["wasm"] = stub
		delete(c.(map[string]any), "sha256")
	}
	b, _ := json.Marshal(m)
	p := filepath.Join(dir, "deploy.json")
	if err := os.WriteFile(p, b, 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadDeployConfig(p, "me")
	if err != nil {
		t.Fatalf("the template does not load: %v", err)
	}
	if cfg.Stablecoin == nil || cfg.Treasury.Denom != "tUSD" || cfg.Treasury.UnitsPerCent != "10000" {
		t.Fatalf("treasury %+v stablecoin %+v", cfg.Treasury, cfg.Stablecoin)
	}
	if got := strings.Join(cfg.order(), ","); got != "anchor,delegations,stablecoin,treasury" {
		t.Fatalf("deploy order %s", got)
	}
	// Both fees clear the Hub's minimum gas price (0.02 umec per gas) and the per-byte upload cost of the largest contract (435 KB at 100 gas a byte).
	if cfg.Gas.StoreCode.GasLimit < 435_370*100+5_000_000 || cfg.Gas.StoreCode.Fee != "1200000" {
		t.Fatalf("store gas %+v", cfg.Gas.StoreCode)
	}
}
