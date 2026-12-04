package chainctl

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"glassbox/lib/chain"
	"glassbox/lib/chain/chaintest"
)

func TestSettingsCommandsSendTheExactMessages(t *testing.T) {
	a1 := otherAddr(t, 1)
	m := func(b []byte, err error) string {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	cases := []struct {
		args []string
		want string
	}{
		{[]string{"treasury", "update-pausers", "--add", a1}, m(chain.TreasuryUpdatePausersMsg([]string{a1}, nil))},
		{[]string{"treasury", "update-pausers", "--remove", a1}, m(chain.TreasuryUpdatePausersMsg(nil, []string{a1}))},
		{[]string{"treasury", "propose-reserve", "--address", a1}, m(chain.ProposeReserveMsg(a1))},
		{[]string{"treasury", "apply-reserve"}, m(chain.ApplyReserveMsg())},
		{[]string{"treasury", "cancel-reserve"}, m(chain.CancelReserveMsg())},
		{[]string{"treasury", "propose-delays", "--delay-secs", "3600", "--sweep-delay-secs", "604800"}, m(chain.ProposeDelaysMsg(3600, 604800))},
		{[]string{"treasury", "propose-delays", "--delay-secs", "0", "--sweep-delay-secs", "0"}, m(chain.ProposeDelaysMsg(0, 0))},
		{[]string{"treasury", "apply-delays"}, m(chain.ApplyDelaysMsg())},
		{[]string{"treasury", "cancel-delays"}, m(chain.CancelDelaysMsg())},
		{[]string{"treasury", "propose-me-id-policy", "--require", "true", "--min-kyc", "2"}, m(chain.ProposeMeIDPolicyMsg(true, 2))},
		{[]string{"treasury", "propose-me-id-policy", "--require", "false", "--min-kyc", "0"}, m(chain.ProposeMeIDPolicyMsg(false, 0))},
		{[]string{"treasury", "propose-me-id-policy", "--require", "true", "--min-kyc", "5"}, m(chain.ProposeMeIDPolicyMsg(true, 5))},
		{[]string{"treasury", "propose-me-id-policy", "--require", "true", "--min-kyc", "1", "--regions", "me_earth, kenya"}, m(chain.ProposeMeIDPolicyRegionsMsg(true, 1, []string{"me_earth", "kenya"}))},
		{[]string{"treasury", "apply-me-id-policy"}, m(chain.ApplyMeIDPolicyMsg())},
		{[]string{"treasury", "cancel-me-id-policy"}, m(chain.CancelMeIDPolicyMsg())},
	}
	r := adminRig(t)
	for _, c := range cases {
		before := len(r.node.Submitted())
		out, errOut, err := r.run(c.args...)
		if err != nil {
			t.Fatalf("%v: %v %s", c.args, err, errOut)
		}
		txs := r.node.Submitted()
		if len(txs) != before+1 {
			t.Fatalf("%v: %d transactions sent", c.args, len(txs)-before)
		}
		tx := txs[len(txs)-1]
		if string(tx.Msg) != c.want || tx.Contract != treasuryAddr || tx.Sender != r.addr || strings.TrimSpace(out) != tx.Hash {
			t.Errorf("%v:\n sent %s to %s (out %q)\n want %s", c.args, tx.Msg, tx.Contract, out, c.want)
		}
	}
	if p := r.node.Problems(); len(p) != 0 {
		t.Fatal(p)
	}
}

func TestSettingsCommandsRefuseBadInputWithoutSending(t *testing.T) {
	r := adminRig(t)
	a1 := otherAddr(t, 1)
	cases := map[string][]string{
		"pausers empty":         {"treasury", "update-pausers"},
		"pauser typo":           {"treasury", "update-pausers", "--add", a1[:len(a1)-1] + "x"},
		"reserve missing":       {"treasury", "propose-reserve"},
		"reserve wrong hrp":     {"treasury", "propose-reserve", "--address", "cosmos1qqqsyqcyq5rqwzqfpg9scrgwpugpzysnzs23v9"},
		"delays missing both":   {"treasury", "propose-delays"},
		"delays missing sweep":  {"treasury", "propose-delays", "--delay-secs", "5"},
		"delays negative":       {"treasury", "propose-delays", "--delay-secs", "-1", "--sweep-delay-secs", "5"},
		"delays fractional":     {"treasury", "propose-delays", "--delay-secs", "1.5", "--sweep-delay-secs", "5"},
		"policy no flags":       {"treasury", "propose-me-id-policy"},
		"policy bad require":    {"treasury", "propose-me-id-policy", "--require", "yes", "--min-kyc", "1"},
		"policy missing kyc":    {"treasury", "propose-me-id-policy", "--require", "true"},
		"policy kyc above five": {"treasury", "propose-me-id-policy", "--require", "true", "--min-kyc", "6"},
		"policy kyc negative":   {"treasury", "propose-me-id-policy", "--require", "true", "--min-kyc", "-1"},
		"policy region caps":    {"treasury", "propose-me-id-policy", "--require", "true", "--min-kyc", "1", "--regions", "Kenya"},
		"policy region empty":   {"treasury", "propose-me-id-policy", "--require", "true", "--min-kyc", "1", "--regions", "a,,b"},
		"policy region twice":   {"treasury", "propose-me-id-policy", "--require", "true", "--min-kyc", "1", "--regions", "a,a"},
	}
	for name, args := range cases {
		if _, _, err := r.run(args...); err == nil {
			t.Errorf("%s: accepted %v", name, args)
		}
	}
	if n := len(r.node.Submitted()); n != 0 {
		t.Fatalf("%d transactions were sent", n)
	}
}

func TestMigrateCommand(t *testing.T) {
	r := adminRig(t)
	target := otherAddr(t, 21)
	cfg, err := adminChainConfig(func(k string) string { return r.env[k] })
	if err != nil {
		t.Fatal(err)
	}
	cl, err := chain.NewClient(cfg)
	if err != nil {
		t.Fatal(err)
	}
	wasm := []byte("\x00asm\x01\x00\x00\x00new")
	id, _, err := cl.StoreCode(context.Background(), wasm)
	if err != nil {
		t.Fatal(err)
	}
	sha := chain.WasmSHA256(wasm)
	dir := t.TempDir()
	msgFile := filepath.Join(dir, "migrate.json")
	os.WriteFile(msgFile, []byte(" {}\n"), 0o644)
	badFile := filepath.Join(dir, "bad.json")
	os.WriteFile(badFile, []byte("{nope"), 0o644)
	before := len(r.node.Submitted())

	out, errOut, err := r.run("migrate", "--contract", target, "--code-id", itoa(id), "--code-sha256", sha, "--msg-file", msgFile)
	if err != nil {
		t.Fatal(err, errOut)
	}
	if want := "code: id " + itoa(id) + ", sha256 " + sha + " (matches --code-sha256)"; !strings.Contains(errOut, want) {
		t.Fatalf("plan lacks %q:\n%s", want, errOut)
	}
	txs := r.node.Submitted()
	if len(txs) != before+1 {
		t.Fatalf("%d transactions", len(txs)-before)
	}
	tx := txs[len(txs)-1]
	if tx.Kind != "migrate" || tx.Contract != target || tx.CodeID != id || string(tx.Msg) != "{}" || tx.Sender != r.addr || strings.TrimSpace(out) != tx.Hash {
		t.Fatalf("tx %+v out %q", tx, out)
	}
	if p := r.node.Problems(); len(p) != 0 {
		t.Fatal(p)
	}

	// refusals send nothing
	n := len(r.node.Submitted())
	bad := map[string][]string{
		"no contract":      {"migrate", "--code-id", "1", "--msg-file", msgFile},
		"contract typo":    {"migrate", "--contract", "nobody", "--code-id", "1", "--msg-file", msgFile},
		"code id missing":  {"migrate", "--contract", target, "--msg-file", msgFile},
		"code id zero":     {"migrate", "--contract", target, "--code-id", "0", "--msg-file", msgFile},
		"no msg file":      {"migrate", "--contract", target, "--code-id", "1"},
		"msg file missing": {"migrate", "--contract", target, "--code-id", "1", "--msg-file", filepath.Join(dir, "none.json")},
		"msg not JSON":     {"migrate", "--contract", target, "--code-id", "1", "--msg-file", badFile},
		"extra argument":   {"migrate", "--contract", target, "--code-id", "1", "--msg-file", msgFile, "now"},
	}
	for name, args := range bad {
		if _, _, err := r.run(args...); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	if len(r.node.Submitted()) != n {
		t.Fatal("a refused migrate was sent")
	}
	// a code id the chain does not have is refused before anything is signed
	if _, _, err := r.run("migrate", "--contract", target, "--code-id", "99", "--code-sha256", sha, "--msg-file", msgFile); err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("unknown code id: %v", err)
	}
	if len(r.node.Submitted()) != n {
		t.Fatal("a migrate to an unknown code was sent")
	}
	// without an admin key there is nothing to sign with
	delete(r.env, "ME_ADMIN_KEY_HEX")
	if _, _, err := r.run("migrate", "--contract", target, "--code-id", itoa(id), "--code-sha256", sha, "--msg-file", msgFile); err == nil {
		t.Fatal("migrate without a key")
	}
}

func itoa(n uint64) string { b, _ := json.Marshal(n); return string(b) }

func TestMultisigCommands(t *testing.T) {
	r := adminRig(t)
	msAddr := otherAddr(t, 22)
	target := otherAddr(t, 23)
	r.node.ExtraEvents = func(tx chaintest.Tx) []chaintest.Event {
		if tx.Contract == msAddr && strings.Contains(string(tx.Msg), `"propose"`) {
			return []chaintest.Event{{Type: "wasm", Attributes: []chaintest.Attribute{{Key: "_contract_address", Value: msAddr}, {Key: "proposal_id", Value: "7"}}}}
		}
		return nil
	}
	dir := t.TempDir()
	pause := filepath.Join(dir, "pause.json")
	os.WriteFile(pause, []byte("{\"pause\": {}}\n"), 0o644)
	migr := filepath.Join(dir, "migrate.json")
	os.WriteFile(migr, []byte(`{}`), 0o644)

	serveProposals(r.node, msAddr, 7, []json.RawMessage{pauseCosmosMsg(t, target)})
	last := func() chaintest.Tx { txs := r.node.Submitted(); return txs[len(txs)-1] }
	run := func(args ...string) string {
		t.Helper()
		out, errOut, err := r.run(args...)
		if err != nil {
			t.Fatalf("%v: %v %s", args, err, errOut)
		}
		return out
	}

	// propose: the message the multisig will execute is wrapped as a CosmosMsg, the target is named
	out := run("multisig", "propose", "--contract", msAddr, "--execute-contract", target, "--msg-file", pause)
	exec, _ := chain.WasmExecuteCosmosMsg(target, []byte(`{"pause":{}}`))
	want, _ := chain.MultisigProposeMsg("execute pause on "+target, `{"pause":{}}`, exec)
	tx := last()
	if string(tx.Msg) != string(want) || tx.Contract != msAddr || tx.Sender != r.addr {
		t.Fatalf("propose sent %s\nwant %s", tx.Msg, want)
	}
	if lines := strings.Fields(out); len(lines) != 2 || lines[0] != tx.Hash || lines[1] != "proposal_id=7" {
		t.Fatalf("propose output %q", out)
	}
	// a title and description
	run("multisig", "propose", "--contract", msAddr, "--execute-contract", target, "--msg-file", pause, "--title", "Stop", "--description", "incident 4")
	want, _ = chain.MultisigProposeMsg("Stop", "incident 4", exec)
	if string(last().Msg) != string(want) {
		t.Fatalf("custom title: %s", last().Msg)
	}
	// the contract comes from the environment when there is no flag
	r.env["ME_MULTISIG_CONTRACT"] = msAddr
	run("multisig", "vote", "--proposal", "7", "--vote", "yes")
	delete(r.env, "ME_MULTISIG_CONTRACT")
	wantVote, _ := chain.MultisigVoteMsg(7, "yes")
	if string(last().Msg) != string(wantVote) || last().Contract != msAddr {
		t.Fatalf("vote: %+v", last())
	}
	run("multisig", "vote", "--contract", msAddr, "--proposal", "7", "--vote", "no")
	run("multisig", "execute", "--contract", msAddr, "--proposal", "7")
	wantExec, _ := chain.MultisigExecuteMsg(7)
	if string(last().Msg) != string(wantExec) {
		t.Fatalf("execute: %s", last().Msg)
	}
	run("multisig", "close", "--contract", msAddr, "--proposal", "7")
	wantClose, _ := chain.MultisigCloseMsg(7)
	if string(last().Msg) != string(wantClose) {
		t.Fatalf("close: %s", last().Msg)
	}
	// a migration proposal
	r.node.SetCode(3, strings.Repeat("cd", 32))
	run("multisig", "propose", "--contract", msAddr, "--migrate-contract", target, "--code-id", "3", "--code-sha256", strings.Repeat("cd", 32), "--msg-file", migr)
	mig, _ := chain.WasmMigrateCosmosMsg(target, 3, []byte(`{}`))
	want, _ = chain.MultisigProposeMsg("migrate "+target+" to code 3", `{}`, mig)
	if string(last().Msg) != string(want) {
		t.Fatalf("migrate proposal: %s", last().Msg)
	}
	if p := r.node.Problems(); len(p) != 0 {
		t.Fatal(p)
	}

	// refusals send nothing
	n := len(r.node.Submitted())
	bad := map[string][]string{
		"no contract":              {"multisig", "vote", "--proposal", "1", "--vote", "yes"},
		"contract wrong hrp":       {"multisig", "vote", "--contract", "cosmos1qqqsyqcyq5rqwzqfpg9scrgwpugpzysnzs23v9", "--proposal", "1", "--vote", "yes"},
		"propose no target":        {"multisig", "propose", "--contract", msAddr, "--msg-file", pause},
		"propose both targets":     {"multisig", "propose", "--contract", msAddr, "--execute-contract", target, "--migrate-contract", target, "--code-id", "1", "--code-sha256", strings.Repeat("cd", 32), "--msg-file", pause},
		"propose no msg":           {"multisig", "propose", "--contract", msAddr, "--execute-contract", target},
		"propose bad target":       {"multisig", "propose", "--contract", msAddr, "--execute-contract", "nobody", "--msg-file", pause},
		"propose code id on exec":  {"multisig", "propose", "--contract", msAddr, "--execute-contract", target, "--code-id", "1", "--msg-file", pause},
		"migrate proposal no code": {"multisig", "propose", "--contract", msAddr, "--migrate-contract", target, "--msg-file", migr},
		"vote no proposal":         {"multisig", "vote", "--contract", msAddr, "--vote", "yes"},
		"vote no vote":             {"multisig", "vote", "--contract", msAddr, "--proposal", "1"},
		"vote nonsense":            {"multisig", "vote", "--contract", msAddr, "--proposal", "1", "--vote", "maybe"},
		"execute no proposal":      {"multisig", "execute", "--contract", msAddr},
		"unknown subcommand":       {"multisig", "add-member", "--contract", msAddr},
		"no subcommand":            {"multisig"},
		"extra argument":           {"multisig", "execute", "--contract", msAddr, "--proposal", "1", "now"},
	}
	for name, args := range bad {
		if _, _, err := r.run(args...); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	if len(r.node.Submitted()) != n {
		t.Fatal("a refused multisig command was sent")
	}
}

func TestMultisigStatusReadsOnly(t *testing.T) {
	const msAddr = "tst1multisigcontract"
	r := newRig(t)
	delete(r.env, "ME_ADMIN_KEY_HEX") // status needs no key
	r.node.SetSmart(msAddr, func(q []byte) ([]byte, error) {
		var m map[string]json.RawMessage
		if err := json.Unmarshal(q, &m); err != nil {
			return nil, err
		}
		switch {
		case m["threshold"] != nil:
			return []byte(`{"absolute_count":{"weight":2,"total_weight":3}}`), nil
		case m["list_voters"] != nil:
			return []byte(`{"voters":[{"addr":"a","weight":1}]}`), nil
		case m["reverse_proposals"] != nil:
			return []byte(`{"proposals":[]}`), nil
		case m["proposal"] != nil:
			return []byte(`{"id":7,"status":"passed"}`), nil
		case m["list_votes"] != nil:
			return []byte(`{"votes":[]}`), nil
		}
		return nil, os.ErrInvalid
	})
	out, errOut, err := r.run("multisig", "status", "--contract", msAddr)
	if err != nil {
		t.Fatal(err, errOut)
	}
	var got map[string]json.RawMessage
	if err := json.Unmarshal([]byte(out), &got); err != nil || got["threshold"] == nil || got["voters"] == nil || got["recent_proposals"] == nil {
		t.Fatalf("status output %q (%v)", out, err)
	}
	out, errOut, err = r.run("multisig", "status", "--contract", msAddr, "--proposal", "7")
	if err != nil {
		t.Fatal(err, errOut)
	}
	got = nil
	if err := json.Unmarshal([]byte(out), &got); err != nil || !strings.Contains(string(got["proposal"]), `"passed"`) || got["votes"] == nil {
		t.Fatalf("proposal status %q", out)
	}
	if _, _, err := r.run("multisig", "status", "--contract", msAddr, "--proposal", "0"); err == nil {
		t.Fatal("proposal 0 accepted")
	}
	if n := len(r.node.Submitted()); n != 0 {
		t.Fatalf("status sent %d transactions", n)
	}
}
