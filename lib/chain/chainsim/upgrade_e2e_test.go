package chainsim

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"glassbox/lib"
	"glassbox/lib/chain"
)

// TestUpgradesSettingsAndMeIDOnTheRealChain drives, on the real wasmd 0.43 / wasmvm 1.4.1 chain,
// what used to be impossible to change: migrating each contract to another code id, the pauser
// list, the reserve address, the delays and the ME ID policy; and shows that a treasury that
// requires an ME ID refuses closed here, because stock wasmd has no ME DID module.
func TestUpgradesSettingsAndMeIDOnTheRealChain(t *testing.T) {
	const (
		delay      = 3600
		sweepDelay = 7200
	)
	s := newSX(t, []string{"deployer", "operator", "agent", "tadmin", "aadmin", "dadmin", "pauser", "pauser2", "reserve", "reserve2", "funder", "stranger"})
	acc := s.acc
	rules := lib.DevSigner(lib.RoleRules)
	cfg := s.baseConfig(rules, lib.DevSigner(lib.RoleLog), "glassbox-upgrade-sim")
	cfg["admin"] = acc["deployer"].Addr // the CosmWasm migrate admin of all three
	cfg["anchor"].(map[string]any)["admin"] = acc["aadmin"].Addr
	cfg["anchor"].(map[string]any)["delay_secs"] = delay
	cfg["treasury"].(map[string]any)["admin"] = acc["tadmin"].Addr
	cfg["treasury"].(map[string]any)["pausers"] = []string{acc["pauser"].Addr}
	cfg["treasury"].(map[string]any)["reserve"] = acc["reserve"].Addr
	cfg["treasury"].(map[string]any)["delay_secs"] = delay
	cfg["treasury"].(map[string]any)["sweep_delay_secs"] = sweepDelay
	s.deploy(cfg, false)
	treasury := s.addr("treasury")
	pay := s.payFixture()

	// ---- migrate ----
	t.Run("migrate: every contract moves to a second code id and keeps its state", func(t *testing.T) {
		for _, n := range []string{"anchor", "delegations", "treasury"} {
			if _, admin := s.contractInfo(s.addr(n)); admin != acc["deployer"].Addr {
				t.Fatalf("%s: the chain records admin %q, want the deployer", n, admin)
			}
		}
		dep := clientFor(t, s.c, "deployer", storeGas)
		second := map[string]uint64{}
		secondSHA := map[uint64]string{} // what chainctl migrate pins each code id to
		for _, n := range []string{"anchor", "delegations", "treasury"} {
			wasm := workingArtifact(t, "glassbox_"+n+".wasm")
			id, _, err := dep.StoreCode(ctx(t), wasm)
			if err != nil {
				t.Fatalf("second store-code %s: %v", n, err)
			}
			second[n] = id
			secondSHA[id] = chain.WasmSHA256(wasm)
			if first := s.dep.Contracts[n].CodeID; id == first {
				t.Fatalf("%s: second store-code returned the same code id", n)
			}
		}
		msgFile := filepath.Join(s.e.dir, "migrate.json")
		if err := os.WriteFile(msgFile, []byte("{}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		migrate := func(label, who, name string, codeID uint64) string {
			return s.ok(label, who, "migrate", "--contract", s.addr(name), "--code-id", fmt.Sprint(codeID), "--code-sha256", secondSHA[codeID], "--msg-file", msgFile)
		}
		migrateRefused := func(who, name string, codeID uint64, want string) {
			t.Helper()
			_, err := s.as(who, "migrate", "--contract", s.addr(name), "--code-id", fmt.Sprint(codeID), "--code-sha256", secondSHA[codeID], "--msg-file", msgFile)
			if err == nil || !strings.Contains(err.Error(), "failed in block") || !strings.Contains(err.Error(), want) {
				t.Fatalf("migrate %s as %s: want %q, got %v", name, who, want, err)
			}
		}

		// who may migrate: only the CosmWasm admin, not the contract's own admin
		migrateRefused("tadmin", "treasury", second["treasury"], "unauthorized")
		migrateRefused("stranger", "treasury", second["treasury"], "unauthorized")
		// a contract cannot be migrated onto another contract's code: its own cw2 name is checked
		migrateRefused("deployer", "treasury", second["anchor"], "the stored contract is")
		migrateRefused("deployer", "anchor", second["treasury"], "the stored contract is")
		if id, _ := s.contractInfo(treasury); id != s.dep.Contracts["treasury"].CodeID {
			t.Fatalf("a refused migration changed the code id to %d", id)
		}

		for _, n := range []string{"anchor", "delegations", "treasury"} {
			h := strings.Fields(migrate("migrate "+n+" to a second code id", "deployer", n, second[n]))[0]
			if id, _ := s.contractInfo(s.addr(n)); id != second[n] {
				t.Fatalf("%s: code id %d after migrate, want %d", n, id, second[n])
			}
			tx := getTx(t, s.c, h)
			if v, _ := tx.Attr("wasm", "action"); v != "migrate" {
				t.Fatalf("%s: migrate event %+v", n, tx.Events)
			}
			// The anchor (an admin handover) and the treasury (it can hold a token) have their own 0.2.0; the delegations contract is still at the workspace's.
			want := "0.1.0"
			if n == "anchor" || n == "treasury" {
				want = "0.2.0"
			}
			if from, _ := tx.Attr("wasm", "from_version"); from != want {
				t.Fatalf("%s: from_version %q, want %q", n, from, want)
			}
			if _, admin := s.contractInfo(s.addr(n)); admin != acc["deployer"].Addr {
				t.Fatalf("%s: the CosmWasm admin changed to %q", n, admin)
			}
		}
		// migrating again to the same code is allowed (same version) and the state is intact:
		migrate("migrate treasury again (same version)", "deployer", "treasury", second["treasury"])
		c := s.tconfig()
		if c.Admin != acc["tadmin"].Addr || c.Reserve != acc["reserve"].Addr || c.DelaySecs != delay {
			t.Fatalf("treasury state changed by migration: %+v", c)
		}
		// a payment after the migration works against the migrated code
		pay.ok("treasury pay (after migrating all three)", "case_m1", 10, rules)
	})

	// ---- pausers ----
	t.Run("update-pausers", func(t *testing.T) {
		s.refused("stranger", "only the admin may do this", "treasury", "update-pausers", "--add", acc["pauser2"].Addr)
		s.refused("pauser", "only the admin may do this", "treasury", "update-pausers", "--add", acc["pauser2"].Addr)
		s.refused("pauser2", "only the admin or a pauser may do this", "treasury", "pause")
		s.ok("treasury update-pausers (add)", "tadmin", "treasury", "update-pausers", "--add", acc["pauser2"].Addr)
		if c := s.tconfig(); len(c.Pausers) != 2 {
			t.Fatalf("pausers %v", c.Pausers)
		}
		s.ok("treasury pause (by the added pauser)", "pauser2", "treasury", "pause")
		pay.refused("case_p1", 10, rules, "payments are paused")
		s.refused("pauser2", "only the admin may do this", "treasury", "unpause")
		s.ok("", "tadmin", "treasury", "unpause")
		s.ok("treasury update-pausers (remove)", "tadmin", "treasury", "update-pausers", "--remove", acc["pauser"].Addr)
		s.refused("pauser", "only the admin or a pauser may do this", "treasury", "pause")
		s.refused("tadmin", "is not a pauser", "treasury", "update-pausers", "--remove", acc["stranger"].Addr)
	})

	// ---- reserve ----
	t.Run("the reserve changes only after the sweep delay and the next sweep pays the new one", func(t *testing.T) {
		s.refused("stranger", "only the admin may do this", "treasury", "propose-reserve", "--address", acc["reserve2"].Addr)
		proposedAfter := uint64(s.c.Now().Unix())
		s.ok("treasury propose-reserve", "tadmin", "treasury", "propose-reserve", "--address", acc["reserve2"].Addr)
		pr := s.tconfig().PendingReserve
		// the SWEEP delay (7200), not the general delay (3600), counted from the block the proposal landed in
		if pr == nil || pr.EffectiveAt < proposedAfter+sweepDelay || pr.EffectiveAt > proposedAfter+sweepDelay+30 {
			t.Fatalf("pending reserve %+v (proposed at ~%d)", pr, proposedAfter)
		}
		s.refused("tadmin", "already pending", "treasury", "propose-reserve", "--address", acc["reserve2"].Addr)
		s.refused("stranger", "not effective until", "treasury", "apply-reserve")
		s.advance(sweepDelay - 60) // just short of it
		s.refused("stranger", "not effective until", "treasury", "apply-reserve")
		s.advance(120)
		s.ok("treasury apply-reserve (by a stranger, once due)", "stranger", "treasury", "apply-reserve")
		if c := s.tconfig(); c.Reserve != acc["reserve2"].Addr || c.PendingReserve != nil {
			t.Fatalf("reserve after apply: %+v", c)
		}
		before, oldBefore := s.bal(acc["reserve2"].Addr), s.bal(acc["reserve"].Addr)
		s.ok("", "tadmin", "treasury", "propose-sweep", "--amount", "1000000")
		s.advance(sweepDelay + 60)
		s.ok("", "stranger", "treasury", "execute-sweep")
		if got := new(bigInt).Sub(s.bal(acc["reserve2"].Addr), before); got.String() != "1000000" {
			t.Fatalf("the new reserve received %s", got)
		}
		if s.bal(acc["reserve"].Addr).Cmp(oldBefore) != 0 {
			t.Fatal("the old reserve was paid")
		}
		// proposing and cancelling
		s.ok("", "tadmin", "treasury", "propose-reserve", "--address", acc["reserve"].Addr)
		s.ok("treasury cancel-reserve", "tadmin", "treasury", "cancel-reserve")
		s.refused("tadmin", "no reserve change is pending", "treasury", "cancel-reserve")
	})

	// ---- delays ----
	t.Run("delays: shortening waits the current delay, nothing is instant", func(t *testing.T) {
		s.refused("stranger", "only the admin may do this", "treasury", "propose-delays", "--delay-secs", "60", "--sweep-delay-secs", "60")
		now := uint64(s.c.Now().Unix())
		s.ok("treasury propose-delays (shorter)", "tadmin", "treasury", "propose-delays", "--delay-secs", "60", "--sweep-delay-secs", fmt.Sprint(sweepDelay))
		pd := s.tconfig().PendingDelays
		// the wait is the CURRENT delay_secs (3600), and the proposal is recorded at block time
		if pd == nil || pd.EffectiveAt < now+delay || pd.EffectiveAt > now+delay+30 {
			t.Fatalf("pending delays %+v (proposed at ~%d, current delay %d)", pd, now, delay)
		}
		// a rules-key change proposed meanwhile still waits the OLD delay
		s.ok("", "tadmin", "treasury", "propose-rules-key", "--pubkey", lib.DevSigner(lib.RoleLog).DID)
		pk := s.tconfig().PendingRulesKey
		if pk == nil || pk.EffectiveAt < uint64(s.c.Now().Unix())+delay-30 {
			t.Fatalf("rules-key proposal does not wait the old delay: %+v", pk)
		}
		s.ok("", "tadmin", "treasury", "cancel-rules-key")
		s.advance(delay / 2)
		s.refused("stranger", "not effective until", "treasury", "apply-delays")
		s.advance(delay/2 + 60)
		s.ok("treasury apply-delays", "stranger", "treasury", "apply-delays")
		if c := s.tconfig(); c.DelaySecs != 60 || c.SweepDelaySecs != sweepDelay {
			t.Fatalf("delays after apply: %+v", c)
		}
		s.ok("treasury propose-delays (longer)", "tadmin", "treasury", "propose-delays", "--delay-secs", "7200", "--sweep-delay-secs", "14400")
		s.ok("treasury cancel-delays", "tadmin", "treasury", "cancel-delays")
		s.refused("tadmin", "no delays change is pending", "treasury", "cancel-delays")
		s.refused("tadmin", "may not exceed", "treasury", "propose-delays", "--delay-secs", fmt.Sprint(366*86400), "--sweep-delay-secs", "60")
	})

	// ---- ME ID ----
	t.Run("ME ID: a treasury that requires it refuses closed on a chain with no DID module", func(t *testing.T) {
		s.refused("stranger", "only the admin may do this", "treasury", "propose-me-id-policy", "--require", "true", "--min-kyc", "1")
		s.ok("treasury propose-me-id-policy", "tadmin", "treasury", "propose-me-id-policy", "--require", "true", "--min-kyc", "1")
		s.refused("stranger", "not effective until", "treasury", "apply-me-id-policy")
		s.advance(120)
		s.ok("treasury apply-me-id-policy", "stranger", "treasury", "apply-me-id-policy")
		if c := s.tconfig(); !c.RequireMeID || c.MinKYC != 1 {
			t.Fatalf("policy after apply: %+v", c)
		}
		// stock wasmd has no ME DID module, so the stargate query cannot be answered: Pay is refused.
		// (It might instead be the whitelist that refuses the path; either way the payment fails closed.)
		res, err := pay.raw("case_id1", 10, rules)
		wantFail(t, s.c, res, err, "ME ID check failed: the DID query was refused or failed")
		t.Logf("REAL CHAIN ERROR for a Pay that requires an ME ID: %v", err)
		pay.refused("case_id2", 10, rules, "ME ID check failed")
		// the same payment with the policy off
		s.ok("", "tadmin", "treasury", "propose-me-id-policy", "--require", "false", "--min-kyc", "1")
		s.advance(120)
		s.ok("", "stranger", "treasury", "apply-me-id-policy")
		if c := s.tconfig(); c.RequireMeID {
			t.Fatal("policy still on")
		}
		pay.ok("treasury pay (ME ID not required)", "case_id1", 10, rules)
		pay.ok("", "case_id2", 10, rules)
		s.ok("treasury cancel-me-id-policy (after a proposal)", "tadmin", "treasury", "propose-me-id-policy", "--require", "true", "--min-kyc", "5")
		s.ok("treasury cancel-me-id-policy", "tadmin", "treasury", "cancel-me-id-policy")
	})

	// ---- the other two contracts still work after their migration ----
	t.Run("anchor and delegations still work after migrating", func(t *testing.T) {
		s.ok("anchor update-operators (after migrate)", "aadmin", "anchor", "update-operators", "--add", acc["stranger"].Addr)
		s.ok("delegations update-admins (after migrate)", "dadmin", "delegations", "update-admins", "--add", acc["stranger"].Addr)
	})
}
