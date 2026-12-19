package chainsim

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"glassbox/lib"
	"glassbox/lib/chain"
)

// TestMultisigHoldsAdminAuthorityOnTheRealChain deploys the three contracts with a 2-of-3
// multisig as the admin of everything (through deploy.json) and drives the admin actions through
// it with chainctl on the real wasmd 0.43 / wasmvm 1.4.1 chain.
func TestMultisigHoldsAdminAuthorityOnTheRealChain(t *testing.T) {
	const (
		delay        = 3600
		sweepDelay   = 7200
		votingPeriod = 3 * 86400
	)
	s := newSX(t, []string{"deployer", "m1", "m2", "m3", "outsider", "operator", "agent", "dadmin", "pauser", "reserve", "funder", "stranger", "newoperator"})
	acc := s.acc
	rulesOld := lib.DevSigner(lib.RoleRules)
	rulesNew := lib.NewSignerFromSeed(bytes.Repeat([]byte{0x42}, 32))
	cfg := s.baseConfig(rulesOld, lib.DevSigner(lib.RoleLog), "glassbox-multisig-sim")
	cfg["contracts"].(map[string]any)["multisig"] = s.art("glassbox_multisig.wasm")
	// The anchor is deployed from the code as it was before it had an admin handover (testdata/glassbox_anchor_v0.1.0.wasm, built from the
	// last commit that had no handover), so the upgrade tested at the end is the real one: v0.1.0 state, migrated to the current code.
	oldAnchor, err := filepath.Abs(filepath.Join("testdata", "glassbox_anchor_v0.1.0.wasm"))
	if err != nil {
		t.Fatal(err)
	}
	oldAnchorBytes, err := os.ReadFile(oldAnchor)
	if err != nil {
		t.Fatalf("the v0.1.0 anchor fixture: %v", err)
	}
	cfg["contracts"].(map[string]any)["anchor"] = map[string]any{"wasm": oldAnchor, "sha256": chain.WasmSHA256(oldAnchorBytes)}
	// The treasury likewise starts as v0.1.0 (a native coin only, no `cw20` in its config) and is migrated to the token-capable code below, with
	// its settings and payouts intact: this is the upgrade an already-deployed treasury goes through.
	oldTreasury, err := filepath.Abs(filepath.Join("testdata", "glassbox_treasury_v0.1.0.wasm"))
	if err != nil {
		t.Fatal(err)
	}
	oldTreasuryBytes, err := os.ReadFile(oldTreasury)
	if err != nil {
		t.Fatalf("the v0.1.0 treasury fixture: %v", err)
	}
	cfg["contracts"].(map[string]any)["treasury"] = map[string]any{"wasm": oldTreasury, "sha256": chain.WasmSHA256(oldTreasuryBytes)}
	cfg["multisig"] = map[string]any{
		"members":            []map[string]any{{"address": acc["m1"].Addr, "weight": 1}, {"address": acc["m2"].Addr, "weight": 1}, {"address": acc["m3"].Addr, "weight": 1}},
		"threshold":          2,
		"voting_period_secs": votingPeriod,
	}
	cfg["anchor"].(map[string]any)["delay_secs"] = delay
	cfg["treasury"].(map[string]any)["pausers"] = []string{acc["pauser"].Addr}
	cfg["treasury"].(map[string]any)["reserve"] = acc["reserve"].Addr
	cfg["treasury"].(map[string]any)["delay_secs"] = delay
	cfg["treasury"].(map[string]any)["sweep_delay_secs"] = sweepDelay
	s.deploy(cfg, true)
	ms, treasury := s.addr("multisig"), s.addr("treasury")
	s.gas.add("store-code multisig", s.c.GasUsed(s.dep.Contracts["multisig"].StoreTx), storeGas)
	s.gas.add("instantiate multisig (2-of-3)", s.c.GasUsed(s.dep.Contracts["multisig"].InstantiateTx), instGas)
	pay := s.payFixture()

	// fileOf(name)(msg, err) writes a message to <name>.json and returns the path
	fileOf := func(name string) func([]byte, error) string {
		return func(b []byte, err error) string {
			t.Helper()
			if err != nil {
				t.Fatal(err)
			}
			p := filepath.Join(s.e.dir, name+".json")
			if err := os.WriteFile(p, b, 0o644); err != nil {
				t.Fatal(err)
			}
			return p
		}
	}
	// propose / vote / execute / close through chainctl, signing as a member
	propose := func(label, who, target string, msgFile string) string {
		t.Helper()
		out := s.ok(label, who, "multisig", "propose", "--execute-contract", target, "--msg-file", msgFile)
		var id string
		for _, f := range strings.Fields(out) {
			if v, ok := strings.CutPrefix(f, "proposal_id="); ok {
				id = v
			}
		}
		if id == "" {
			t.Fatalf("no proposal id in %q", out)
		}
		return id
	}
	vote := func(label, who, id, v string) {
		t.Helper()
		s.ok(label, who, "multisig", "vote", "--proposal", id, "--vote", v)
	}
	execute := func(label, who, id string) string {
		t.Helper()
		return strings.Fields(s.ok(label, who, "multisig", "execute", "--proposal", id))[0]
	}
	refusedMs := func(who, want string, args ...string) {
		t.Helper()
		s.refused(who, want, append([]string{"multisig"}, args...)...)
	}
	proposalStatus := func(id string) string {
		t.Helper()
		out, err := s.e.ctl("multisig", "status", "--proposal", id)
		if err != nil {
			t.Fatal(err)
		}
		var m struct {
			Proposal struct {
				Status string `json:"status"`
			} `json:"proposal"`
		}
		if err := json.Unmarshal([]byte(out), &m); err != nil {
			t.Fatal(err)
		}
		return m.Proposal.Status
	}
	pauseMsg := fileOf("pause")(chain.TreasuryPauseMsg())
	unpauseMsg := fileOf("unpause")(chain.TreasuryUnpauseMsg())

	t.Run("the deployment made the multisig the admin of everything", func(t *testing.T) {
		if id, admin := s.contractInfo(ms); admin != "" || id == 0 {
			t.Fatalf("multisig: code %d, CosmWasm admin %q (its own code must be fixed)", id, admin)
		}
		for _, n := range []string{"anchor", "delegations", "treasury"} {
			if _, admin := s.contractInfo(s.addr(n)); admin != ms {
				t.Fatalf("%s: the chain records CosmWasm admin %q, want the multisig %s", n, admin, ms)
			}
		}
		if s.dep.Admin != ms || s.dep.Env["ME_MULTISIG_CONTRACT"] != ms {
			t.Fatalf("deployment.json: admin %q, env %v", s.dep.Admin, s.dep.Env)
		}
		if c := s.tconfig(); c.Admin != ms || c.Paused {
			t.Fatalf("treasury admin %q, want the multisig", c.Admin)
		}
		out, err := s.e.ctl("anchor", "status")
		if err != nil || !strings.Contains(out, ms) {
			t.Fatalf("anchor admin is not the multisig: %v %s", err, out)
		}
		out, err = s.e.ctl("delegations", "status")
		if err != nil || !strings.Contains(out, ms) || !strings.Contains(out, acc["dadmin"].Addr) {
			t.Fatalf("delegations admins are not the multisig and the listed admin: %v %s", err, out)
		}
		out, err = s.e.ctl("multisig", "status")
		if err != nil || !strings.Contains(out, `"weight": 2`) || !strings.Contains(out, acc["m3"].Addr) {
			t.Fatalf("multisig status: %v %s", err, out)
		}
	})

	t.Run("a pause proposed by one member does nothing alone, executes after two votes", func(t *testing.T) {
		id := propose("multisig propose (treasury pause)", "m1", treasury, pauseMsg)
		if st := proposalStatus(id); st != "open" {
			t.Fatalf("status %q, want open", st)
		}
		if s.tconfig().Paused {
			t.Fatal("paused by a single proposal")
		}
		refusedMs("m1", "must have passed", "execute", "--proposal", id)
		if s.tconfig().Paused {
			t.Fatal("paused")
		}
		pay.ok("", "case_ms0", 10, rulesOld) // payments still flow
		vote("multisig vote (yes)", "m2", id, "yes")
		if st := proposalStatus(id); st != "passed" {
			t.Fatalf("status %q, want passed", st)
		}
		if s.tconfig().Paused {
			t.Fatal("voting alone must not execute")
		}
		h := execute("multisig execute (treasury pause)", "outsider", id) // anyone may send it
		if !s.tconfig().Paused {
			t.Fatal("not paused after execution")
		}
		// the treasury saw the MULTISIG as the admin that paused it, not the member or the sender
		tx := getTx(t, s.c, h)
		if by, _ := tx.Attr("wasm-glassbox_admin", "by"); by != ms {
			t.Fatalf("the admin event says the pause was by %q, want the multisig %s", by, ms)
		}
		if st := proposalStatus(id); st != "executed" {
			t.Fatalf("status %q, want executed", st)
		}
		pay.refused("case_ms1", 10, rulesOld, "payments are paused")
		refusedMs("m1", "must have passed", "execute", "--proposal", id) // not twice
	})

	t.Run("an outsider cannot propose or vote, a member cannot vote twice", func(t *testing.T) {
		refusedMs("outsider", "Unauthorized", "propose", "--execute-contract", treasury, "--msg-file", unpauseMsg)
		refusedMs("deployer", "Unauthorized", "propose", "--execute-contract", treasury, "--msg-file", unpauseMsg)
		id := propose("", "m1", treasury, unpauseMsg)
		refusedMs("outsider", "Unauthorized", "vote", "--proposal", id, "--vote", "yes")
		refusedMs("m1", "Already voted", "vote", "--proposal", id, "--vote", "yes")
		// two members voting no and abstain do not reach the threshold: see the next test
		vote("", "m2", id, "no")
		vote("", "m3", id, "abstain")
		if st := proposalStatus(id); st != "open" {
			t.Fatalf("status %q, want open", st)
		}
		refusedMs("m1", "must have passed", "execute", "--proposal", id)
		// it cannot be closed while it could still pass...
		refusedMs("outsider", "must expire", "close", "--proposal", id)
		// ...and once it has expired it can no longer be voted on or executed, only closed
		s.advance(votingPeriod + 60)
		refusedMs("m1", "must have passed", "execute", "--proposal", id)
		refusedMs("m2", "expired", "vote", "--proposal", id, "--vote", "yes")
		s.ok("multisig close (expired, below threshold)", "outsider", "multisig", "close", "--proposal", id)
		if st := proposalStatus(id); st != "rejected" {
			t.Fatalf("status %q, want rejected", st)
		}
		if !s.tconfig().Paused {
			t.Fatal("a rejected unpause unpaused the treasury")
		}
	})

	t.Run("an expired proposal with no votes cannot execute", func(t *testing.T) {
		id := propose("", "m3", treasury, unpauseMsg)
		s.advance(votingPeriod + 60)
		refusedMs("m1", "expired", "vote", "--proposal", id, "--vote", "yes")
		refusedMs("m3", "must have passed", "execute", "--proposal", id)
		if !s.tconfig().Paused {
			t.Fatal("unpaused")
		}
	})

	t.Run("unpause needs the multisig; the pauser alone may pause", func(t *testing.T) {
		s.refused("m1", "only the admin may do this", "treasury", "unpause") // a member alone is nothing
		s.refused("pauser", "only the admin may do this", "treasury", "unpause")
		id := propose("", "m2", treasury, unpauseMsg)
		vote("", "m3", id, "yes")
		execute("multisig execute (treasury unpause)", "m1", id)
		if s.tconfig().Paused {
			t.Fatal("still paused")
		}
		pay.ok("treasury pay (through a multisig-governed treasury)", "case_ms2", 10, rulesOld)
		s.ok("treasury pause (by a pauser, no vote needed)", "pauser", "treasury", "pause")
		pay.refused("case_ms3", 10, rulesOld, "payments are paused")
		id = propose("", "m1", treasury, unpauseMsg)
		vote("", "m3", id, "yes")
		execute("", "stranger", id)
	})

	t.Run("a member alone has no authority over anything", func(t *testing.T) {
		for _, m := range []string{"m1", "m2", "m3"} {
			s.refused(m, "only the admin may do this", "treasury", "propose-sweep", "--amount", "1")
			s.refused(m, "only the admin may do this", "treasury", "propose-rules-key", "--pubkey", rulesNew.DID)
			s.refused(m, "only the admin or a pauser may do this", "treasury", "pause")
			s.refused(m, "only the admin may do this", "treasury", "update-pausers", "--add", acc["m1"].Addr)
		}
		s.refused("m1", "unauthorized", "anchor", "update-operators", "--add", acc["newoperator"].Addr)
		s.refused("m1", "unauthorized", "migrate", "--contract", treasury, "--code-id", fmt.Sprint(s.dep.Contracts["treasury"].CodeID), "--code-sha256", s.dep.Contracts["treasury"].WasmSHA256, "--msg-file", unpauseMsg)
	})

	t.Run("rules key rotation governed by the multisig, then applied by anyone", func(t *testing.T) {
		rot := fileOf("propose-rules-key")(chain.ProposeRulesKeyMsg(mustB2(lib.PubFromDID(rulesNew.DID))))
		id := propose("multisig propose (treasury propose-rules-key)", "m3", treasury, rot)
		vote("", "m1", id, "yes")
		execute("multisig execute (treasury propose-rules-key)", "stranger", id)
		if pk := s.tconfig().PendingRulesKey; pk == nil {
			t.Fatal("no pending rules key after the multisig executed the proposal")
		}
		s.refused("stranger", "not effective until", "treasury", "apply-rules-key")
		s.advance(delay + 60)
		s.ok("treasury apply-rules-key (open to anyone, once due)", "stranger", "treasury", "apply-rules-key")
		pay.refused("case_ms4", 10, rulesOld, "signature")
		pay.ok("", "case_ms4", 10, rulesNew)
	})

	t.Run("a sweep governed by the multisig pays only the reserve, after the delay", func(t *testing.T) {
		sw := fileOf("propose-sweep")(chain.ProposeSweepMsg("2500000"))
		before := s.bal(acc["reserve"].Addr)
		id := propose("multisig propose (treasury propose-sweep)", "m1", treasury, sw)
		vote("", "m2", id, "yes")
		execute("multisig execute (treasury propose-sweep)", "m1", id)
		s.refused("stranger", "not effective until", "treasury", "execute-sweep")
		s.advance(sweepDelay + 60)
		s.ok("treasury execute-sweep (open to anyone, once due)", "stranger", "treasury", "execute-sweep")
		if got := new(bigInt).Sub(s.bal(acc["reserve"].Addr), before); got.String() != "2500000" {
			t.Fatalf("the reserve received %s", got)
		}
	})

	t.Run("anchor operators are changed through the multisig too", func(t *testing.T) {
		m := fileOf("update-operators")(chain.UpdateOperatorsMsg([]string{acc["newoperator"].Addr}, nil))
		id := propose("multisig propose (anchor update-operators)", "m1", s.addr("anchor"), m)
		vote("", "m3", id, "yes")
		execute("multisig execute (anchor update-operators)", "m2", id)
		out, err := s.e.ctl("anchor", "status")
		if err != nil || !strings.Contains(out, acc["newoperator"].Addr) {
			t.Fatalf("operator not added: %v %s", err, out)
		}
	})

	t.Run("the multisig migrates a contract (it is the CosmWasm admin)", func(t *testing.T) {
		dep := clientFor(t, s.c, "deployer", storeGas)
		wasm := workingArtifact(t, "glassbox_treasury.wasm")
		newSHA := chain.WasmSHA256(wasm)
		newCode, _, err := dep.StoreCode(ctx(t), wasm)
		if err != nil {
			t.Fatal(err)
		}
		mig := fileOf("migrate-msg")([]byte("{}"), nil)
		out := s.ok("multisig propose --migrate-contract (treasury)", "m1", "multisig", "propose", "--migrate-contract", treasury, "--code-id", fmt.Sprint(newCode), "--code-sha256", newSHA, "--msg-file", mig)
		id := strings.TrimPrefix(strings.Fields(out)[1], "proposal_id=")
		// the deployer is no longer the migrate admin
		s.refused("deployer", "unauthorized", "migrate", "--contract", treasury, "--code-id", fmt.Sprint(newCode), "--code-sha256", newSHA, "--msg-file", mig)
		vote("", "m2", id, "yes")
		execute("multisig execute (migrate treasury)", "outsider", id)
		if got, admin := s.contractInfo(treasury); got != newCode || admin != ms {
			t.Fatalf("treasury: code %d admin %q after the multisig migrated it", got, admin)
		}
		// The old config has no token field: it reads back as a native treasury, and the balance and settings are unchanged.
		raw, err := clientFor(t, s.c, "stranger", execGas).SmartQuery(ctx(t), treasury, []byte(`{"config":{}}`))
		if err != nil {
			t.Fatal(err)
		}
		var cf struct {
			Denom string  `json:"denom"`
			Cw20  *string `json:"cw20"`
		}
		if err := json.Unmarshal(raw, &cf); err != nil || cf.Denom != HubFeeDenom || cf.Cw20 != nil {
			t.Fatalf("after the upgrade the config reads %s (%v)", raw, err)
		}
		pay.ok("", "case_ms5", 10, rulesNew) // state survived
	})
	t.Run("the multisig hands the CosmWasm admin to a new multisig, and the new one governs", func(t *testing.T) {
		// A second multisig with other members (acting as the three new holders), instantiated from the stored multisig code.
		dep := clientFor(t, s.c, "deployer", instGas)
		init, err := chain.MultisigInstantiateMsg([]chain.MultisigVoter{{Addr: acc["stranger"].Addr, Weight: 1}, {Addr: acc["funder"].Addr, Weight: 1}, {Addr: acc["outsider"].Addr, Weight: 1}}, 2, votingPeriod)
		if err != nil {
			t.Fatal(err)
		}
		newMs, _, err := dep.Instantiate(ctx(t), s.dep.Contracts["multisig"].CodeID, "new multisig", init, "", nil)
		if err != nil {
			t.Fatal(err)
		}
		// chainctl refuses these itself, before a transaction exists, so nothing reaches the chain.
		beforeSending := func(who, want string, args ...string) {
			t.Helper()
			n := s.c.Height()
			if _, err := s.as(who, args...); err == nil || strings.Contains(err.Error(), "failed in block") || !strings.Contains(err.Error(), want) {
				t.Fatalf("%s as %s: want chainctl to refuse with %q before sending, got: %v", strings.Join(args, " "), who, want, err)
			}
			if s.c.Height() != n {
				t.Fatalf("a block was produced by a refused command")
			}
		}
		// Refused before any vote: a new admin that is a plain account, and a contract the multisig does not administer.
		beforeSending("m1", "not a contract on this chain", "multisig", "propose", "--update-admin-contract", treasury, "--new-admin", acc["stranger"].Addr, "--confirm-new-admin", acc["stranger"].Addr)
		beforeSending("m1", "is not the CosmWasm admin", "multisig", "propose", "--update-admin-contract", newMs, "--new-admin", treasury, "--confirm-new-admin", treasury)
		beforeSending("m1", "--confirm-new-admin must equal", "multisig", "propose", "--update-admin-contract", treasury, "--new-admin", newMs, "--confirm-new-admin", ms)

		out := s.ok("multisig propose --update-admin-contract (treasury)", "m1", "multisig", "propose", "--update-admin-contract", treasury, "--new-admin", newMs, "--confirm-new-admin", newMs)
		id := strings.TrimPrefix(strings.Fields(out)[1], "proposal_id=")
		if _, admin := s.contractInfo(treasury); admin != ms {
			t.Fatalf("one vote changed the admin to %q", admin)
		}
		vote("", "m2", id, "yes")
		execute("multisig execute (hand the treasury to the new multisig)", "outsider", id)
		if _, admin := s.contractInfo(treasury); admin != newMs {
			t.Fatalf("the chain records CosmWasm admin %q, want the new multisig %s", admin, newMs)
		}

		// The old multisig can no longer migrate the treasury, and the new one can.
		wasm := workingArtifact(t, "glassbox_treasury.wasm")
		newSHA := chain.WasmSHA256(wasm)
		code, _, err := clientFor(t, s.c, "deployer", storeGas).StoreCode(ctx(t), wasm)
		if err != nil {
			t.Fatal(err)
		}
		mig := fileOf("migrate-after-handover")([]byte("{}"), nil)
		// The old multisig may still propose a migration, but the chain refuses it at execution: it is no longer the admin.
		oldOut := s.ok("", "m1", "multisig", "propose", "--migrate-contract", treasury, "--code-id", fmt.Sprint(code), "--code-sha256", newSHA, "--msg-file", mig)
		oldID := strings.TrimPrefix(strings.Fields(oldOut)[1], "proposal_id=")
		vote("", "m2", oldID, "yes")
		s.refused("outsider", "unauthorized", "multisig", "execute", "--proposal", oldID)
		if _, admin := s.contractInfo(treasury); admin != newMs {
			t.Fatalf("admin %q", admin)
		}
		// The new multisig, voting with its own members, migrates the treasury: the authority really moved.
		nout := s.ok("", "stranger", "multisig", "propose", "--contract", newMs, "--migrate-contract", treasury, "--code-id", fmt.Sprint(code), "--code-sha256", newSHA, "--msg-file", mig)
		nid := strings.TrimPrefix(strings.Fields(nout)[1], "proposal_id=")
		s.ok("", "funder", "multisig", "vote", "--contract", newMs, "--proposal", nid, "--vote", "yes")
		s.ok("", "outsider", "multisig", "execute", "--contract", newMs, "--proposal", nid)
		if got, admin := s.contractInfo(treasury); got != code || admin != newMs {
			t.Fatalf("treasury: code %d admin %q after the new multisig migrated it", got, admin)
		}
		pay.ok("", "case_ms6", 10, rulesNew) // the treasury and its settings are untouched by the handover
	})
	t.Run("an anchor deployed before the handover existed is upgraded by the multisig, then handed to a new multisig", func(t *testing.T) {
		anchor := s.addr("anchor")
		oldCode, _ := s.contractInfo(anchor)
		dep := clientFor(t, s.c, "deployer", instGas)
		init, err := chain.MultisigInstantiateMsg([]chain.MultisigVoter{{Addr: acc["stranger"].Addr, Weight: 1}, {Addr: acc["funder"].Addr, Weight: 1}, {Addr: acc["outsider"].Addr, Weight: 1}}, 2, votingPeriod)
		if err != nil {
			t.Fatal(err)
		}
		newMs, _, err := dep.Instantiate(ctx(t), s.dep.Contracts["multisig"].CodeID, "new multisig for the anchor", init, "", nil)
		if err != nil {
			t.Fatal(err)
		}
		propose2 := func(who, ms2, target, msgFile string) string {
			t.Helper()
			out := s.ok("", who, "multisig", "propose", "--contract", ms2, "--execute-contract", target, "--msg-file", msgFile)
			return strings.TrimPrefix(strings.Fields(out)[1], "proposal_id=")
		}

		// The old code has no handover: the proposal can be made, and the chain refuses it at execution.
		handover := fileOf("anchor-propose-admin")(chain.ProposeAdminMsg(newMs))
		id := propose("anchor propose-admin on the OLD code", "m1", anchor, handover)
		vote("", "m2", id, "yes")
		s.refused("outsider", "unknown variant", "multisig", "execute", "--proposal", id)

		// Upgrade: store the current code and migrate the anchor to it through the multisig.
		wasm := workingArtifact(t, "glassbox_anchor.wasm")
		newSHA := chain.WasmSHA256(wasm)
		newCode, _, err := clientFor(t, s.c, "deployer", storeGas).StoreCode(ctx(t), wasm)
		if err != nil {
			t.Fatal(err)
		}
		mig := fileOf("anchor-migrate")([]byte("{}"), nil)
		out := s.ok("multisig propose --migrate-contract (anchor)", "m1", "multisig", "propose", "--migrate-contract", anchor, "--code-id", fmt.Sprint(newCode), "--code-sha256", newSHA, "--msg-file", mig)
		mid := strings.TrimPrefix(strings.Fields(out)[1], "proposal_id=")
		vote("", "m2", mid, "yes")
		execute("multisig execute (migrate anchor)", "outsider", mid)
		if got, admin := s.contractInfo(anchor); got != newCode || got == oldCode || admin != ms {
			t.Fatalf("anchor: code %d (was %d), CosmWasm admin %q", got, oldCode, admin)
		}
		// Everything the old code stored survived: the operators (including the one added earlier through the multisig) and the admin.
		status, err := s.e.ctl("anchor", "status")
		if err != nil || !strings.Contains(status, acc["operator"].Addr) || !strings.Contains(status, acc["newoperator"].Addr) || !strings.Contains(status, ms) {
			t.Fatalf("anchor state after the upgrade: %v %s", err, status)
		}

		// Now the handover works: the old multisig proposes, the new multisig accepts, each by a vote.
		id = propose("anchor propose-admin", "m1", anchor, handover)
		vote("", "m3", id, "yes")
		execute("multisig execute (anchor propose-admin)", "outsider", id)
		if status, _ := s.e.ctl("anchor", "status"); !strings.Contains(status, `"pending_admin": "`+newMs+`"`) || !strings.Contains(status, ms) {
			t.Fatalf("after the proposal: %s", status)
		}
		// Nothing has moved yet: the proposed address has no power, and the old multisig still does.
		accept := fileOf("anchor-accept-admin")(chain.AcceptAdminMsg())
		addOp := fileOf("anchor-add-operator")(chain.UpdateOperatorsMsg([]string{acc["stranger"].Addr}, nil))
		sid := propose2("stranger", newMs, anchor, addOp)
		s.ok("", "funder", "multisig", "vote", "--contract", newMs, "--proposal", sid, "--vote", "yes")
		s.refused("outsider", "only the admin", "multisig", "execute", "--contract", newMs, "--proposal", sid)

		aid := propose2("stranger", newMs, anchor, accept)
		s.ok("", "funder", "multisig", "vote", "--contract", newMs, "--proposal", aid, "--vote", "yes")
		s.ok("multisig execute (anchor accept-admin)", "outsider", "multisig", "execute", "--contract", newMs, "--proposal", aid)
		status, err = s.e.ctl("anchor", "status")
		if err != nil || !strings.Contains(status, `"admin": "`+newMs+`"`) || strings.Contains(status, `"pending_admin": "`) {
			t.Fatalf("after the handover: %v %s", err, status)
		}

		// Authority moved: the old multisig can no longer change the operators, the new one can.
		stale := fileOf("anchor-stale-update")(chain.UpdateOperatorsMsg(nil, []string{acc["newoperator"].Addr}))
		oid := propose("anchor update-operators by the OLD multisig", "m1", anchor, stale)
		vote("", "m2", oid, "yes")
		s.refused("outsider", "only the admin", "multisig", "execute", "--proposal", oid)
		// The earlier add-operator proposal (voted before the new multisig was the admin) now executes, because the new multisig is the admin.
		s.ok("multisig execute (anchor update-operators by the new multisig)", "outsider", "multisig", "execute", "--contract", newMs, "--proposal", sid)
		if status, err := s.e.ctl("anchor", "status"); err != nil || !strings.Contains(status, acc["stranger"].Addr) {
			t.Fatalf("the new multisig could not change the operators: %v %s", err, status)
		}
	})
}

func mustB2[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}
