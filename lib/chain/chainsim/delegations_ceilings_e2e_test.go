package chainsim

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"glassbox/lib"
	"glassbox/lib/chain"
)

// testnetCeilings is the migrate message the testnet delegations contract is upgraded with: one delegation may carry at
// most $1,000 per payout and $10,000 per period, and may last at most 90 days.
const testnetCeilings = `{"max_per_tx_cents":100000,"max_per_period_cents":1000000,"max_lifetime_secs":7776000}`

// TestDelegationsCeilingsOnTheRealChain rehearses, on the real wasmd 0.43 / wasmvm 1.4.1 chain with the built wasm, the exact
// upgrade of the delegations contract: a contract that already holds a delegation with huge caps is migrated with the ceilings
// above, after which Register is bounded by each of them, the earlier delegation is untouched, and a delegations admin can
// tighten the ceilings but never raise them.
func TestDelegationsCeilingsOnTheRealChain(t *testing.T) {
	s := newSX(t, []string{"deployer", "operator", "agent", "tadmin", "aadmin", "dadmin", "pauser", "reserve", "funder", "stranger"})
	acc := s.acc
	cfg := s.baseConfig(lib.DevSigner(lib.RoleRules), lib.DevSigner(lib.RoleLog), "glassbox-ceilings-sim")
	cfg["admin"] = acc["deployer"].Addr // the CosmWasm migrate admin of all three
	cfg["anchor"].(map[string]any)["admin"] = acc["aadmin"].Addr
	cfg["treasury"].(map[string]any)["admin"] = acc["tadmin"].Addr
	cfg["treasury"].(map[string]any)["delay_secs"] = 3600
	cfg["treasury"].(map[string]any)["sweep_delay_secs"] = 7200
	cfg["anchor"].(map[string]any)["delay_secs"] = 3600
	cfg["treasury"].(map[string]any)["pausers"] = []string{acc["pauser"].Addr}
	cfg["treasury"].(map[string]any)["reserve"] = acc["reserve"].Addr
	s.deploy(cfg, false)
	delegations := s.addr("delegations")
	exp := func(d time.Duration) string { return s.c.Now().Add(d).UTC().Format(time.RFC3339) }
	hash := func(b string) string { return "sha256:" + strings.Repeat(b, 32) }
	register := func(who, id, hashByte string, perTx, perPeriod int, expires string) (string, error) {
		return s.as(who, "register-delegation", "--id", id, "--agent-address", acc["agent"].Addr, "--token-hash", hash(hashByte),
			"--per-tx-cents", fmt.Sprint(perTx), "--per-period-cents", fmt.Sprint(perPeriod), "--period-secs", "86400", "--expires", expires)
	}
	registerRefused := func(who, id, hashByte string, perTx, perPeriod int, expires, want string) {
		t.Helper()
		_, err := register(who, id, hashByte, perTx, perPeriod, expires)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("register %s: want an error containing %q, got %v", id, want, err)
		}
	}
	ceilings := func() map[string]any {
		t.Helper()
		raw, err := clientFor(t, s.c, "deployer", execGas).SmartQuery(ctx(t), delegations, []byte(`{"ceilings":{}}`))
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]any
		if err := json.Unmarshal(raw, &m); err != nil {
			t.Fatal(err)
		}
		return m
	}

	// Before: the contract as deployed. No ceilings, so any caps and any expiry register.
	if out, err := register("dadmin", "dlg_old", "01", 5_000_000, 50_000_000, exp(5*365*24*time.Hour)); err != nil {
		t.Fatalf("before the upgrade, huge caps register: %v\n%s", err, out)
	}
	if c := ceilings(); c["max_per_tx_cents"] != nil || c["max_per_period_cents"] != nil || c["max_lifetime_secs"] != nil {
		t.Fatalf("a contract that was never migrated has ceilings: %v", c)
	}

	// The upgrade: store the new code, migrate with the exact message, pinned to the code's hash.
	wasm := workingArtifact(t, "glassbox_delegations.wasm")
	dep := clientFor(t, s.c, "deployer", storeGas)
	codeID, _, err := dep.StoreCode(ctx(t), wasm)
	if err != nil {
		t.Fatal(err)
	}
	msg := filepath.Join(s.e.dir, "ceilings-migrate.json")
	if err := os.WriteFile(msg, []byte(testnetCeilings+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	migrate := func(who string) (string, error) {
		return s.as(who, "migrate", "--contract", delegations, "--code-id", fmt.Sprint(codeID), "--code-sha256", chain.WasmSHA256(wasm), "--msg-file", msg)
	}
	// Only the CosmWasm admin can set ceilings: a delegations admin cannot raise or set them through migrate.
	for _, who := range []string{"dadmin", "stranger"} {
		if _, err := migrate(who); err == nil || !strings.Contains(err.Error(), "unauthorized") {
			t.Fatalf("migrate as %s: %v", who, err)
		}
	}
	s.ok("migrate delegations with the ceilings", "deployer", "migrate", "--contract", delegations, "--code-id", fmt.Sprint(codeID), "--code-sha256", chain.WasmSHA256(wasm), "--msg-file", msg)
	if id, _ := s.contractInfo(delegations); id != codeID {
		t.Fatalf("code id %d after the migration, want %d", id, codeID)
	}
	c := ceilings()
	if c["max_per_tx_cents"] != float64(100000) || c["max_per_period_cents"] != float64(1000000) || c["max_lifetime_secs"] != float64(7776000) {
		t.Fatalf("ceilings after the migration: %v", c)
	}

	// After: Register is bounded by each ceiling, exactly at the ceiling is fine, and the old delegation is untouched.
	registerRefused("dadmin", "dlg_tx", "02", 100_001, 500_000, exp(24*time.Hour), "exceeds the ceiling")
	registerRefused("dadmin", "dlg_period", "03", 50_000, 1_000_001, exp(24*time.Hour), "exceeds the ceiling")
	registerRefused("dadmin", "dlg_life", "04", 50_000, 500_000, exp(91*24*time.Hour), "ceiling of 7776000 seconds")
	if out, err := register("dadmin", "dlg_edge", "05", 100_000, 1_000_000, exp(89*24*time.Hour)); err != nil {
		t.Fatalf("exactly at the ceilings must register: %v\n%s", err, out)
	}
	raw, err := clientFor(t, s.c, "deployer", execGas).SmartQuery(ctx(t), delegations, []byte(`{"get":{"id":"dlg_old"}}`))
	if err != nil || !strings.Contains(string(raw), `"per_tx_cents":"5000000"`) && !strings.Contains(string(raw), `"per_tx_cents":5000000`) {
		t.Fatalf("the delegation registered before the upgrade changed: %s %v", raw, err)
	}

	// A delegations admin can tighten but never raise or remove a ceiling.
	tighten := func(who, body string) error {
		_, err := clientFor(t, s.c, who, execGas).ExecuteTx(ctx(t), delegations, []byte(body), nil)
		return err
	}
	for _, body := range []string{`{"tighten_ceilings":{"max_per_tx_cents":200000}}`, `{"tighten_ceilings":{"max_per_tx_cents":100000}}`, `{"tighten_ceilings":{"max_lifetime_secs":0}}`, `{"tighten_ceilings":{}}`} {
		if err := tighten("dadmin", body); err == nil {
			t.Fatalf("%s must be refused", body)
		}
	}
	if err := tighten("stranger", `{"tighten_ceilings":{"max_per_tx_cents":1}}`); err == nil {
		t.Fatal("a stranger tightened the ceilings")
	}
	if err := tighten("dadmin", `{"tighten_ceilings":{"max_per_tx_cents":50000}}`); err != nil {
		t.Fatalf("tightening: %v", err)
	}
	registerRefused("dadmin", "dlg_tight", "06", 50_001, 500_000, exp(24*time.Hour), "exceeds the ceiling")
	if out, err := register("dadmin", "dlg_tight_ok", "07", 50_000, 500_000, exp(24*time.Hour)); err != nil {
		t.Fatalf("at the tightened ceiling: %v\n%s", err, out)
	}
}
