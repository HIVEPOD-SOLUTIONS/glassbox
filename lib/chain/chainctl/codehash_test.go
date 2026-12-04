package chainctl

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"glassbox/lib/chain"
	"glassbox/lib/chain/chaintest"
)

// pauseCosmosMsg is the CosmosMsg of a proposal that pauses target.
func pauseCosmosMsg(t *testing.T, target string) json.RawMessage {
	t.Helper()
	m, err := chain.WasmExecuteCosmosMsg(target, []byte(`{"pause":{}}`))
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// serveProposals makes the multisig at addr answer the cw3 `proposal` query for proposal id with msgs.
func serveProposals(n *chaintest.Node, addr string, id uint64, msgs []json.RawMessage) {
	n.SetSmart(addr, func(q []byte) ([]byte, error) {
		var m map[string]struct {
			ID uint64 `json:"proposal_id"`
		}
		if err := json.Unmarshal(q, &m); err != nil {
			return nil, err
		}
		if p, ok := m["proposal"]; !ok || p.ID != id {
			return nil, errors.New("proposal not found")
		}
		return json.Marshal(map[string]any{"id": id, "title": "the title", "description": "the description", "msgs": msgs, "status": "open"})
	})
}

// codeRig is a rig whose chain stores code 1 (lower-case hash) and code 2 (another).
func codeRig(t *testing.T) (r *rig, target, msgFile, sha1, sha2 string) {
	r = adminRig(t)
	target = otherAddr(t, 41)
	sha1, sha2 = strings.Repeat("0a", 32), strings.Repeat("f1", 32)
	r.node.SetCode(1, sha1)
	r.node.SetCode(2, sha2)
	msgFile = filepath.Join(t.TempDir(), "migrate.json")
	if err := os.WriteFile(msgFile, []byte(`{}`), 0o644); err != nil {
		t.Fatal(err)
	}
	return
}

func TestMigrateAndProposeNeedTheCodeHash(t *testing.T) {
	r, target, msgFile, sha1, sha2 := codeRig(t)
	ms := otherAddr(t, 42)
	migrate := func(codeID, hash string) []string {
		a := []string{"migrate", "--contract", target, "--code-id", codeID, "--msg-file", msgFile}
		if hash != "" {
			a = append(a, "--code-sha256", hash)
		}
		return a
	}
	propose := func(codeID, hash string) []string {
		a := []string{"multisig", "propose", "--contract", ms, "--migrate-contract", target, "--code-id", codeID, "--msg-file", msgFile}
		if hash != "" {
			a = append(a, "--code-sha256", hash)
		}
		return a
	}
	refused := map[string]struct {
		args []string
		want string
	}{
		"migrate: flag missing":    {migrate("1", ""), "--code-sha256 is required"},
		"migrate: too short":       {migrate("1", sha1[:62]), "64 hex"},
		"migrate: not hex":         {migrate("1", strings.Repeat("zz", 32)), "64 hex"},
		"migrate: unknown code":    {migrate("9", sha1), "does not exist"},
		"migrate: another code":    {migrate("1", sha2), "holds sha256 " + sha1},
		"propose: flag missing":    {propose("1", ""), "--code-sha256 is required"},
		"propose: too long":        {propose("1", sha1+"00"), "64 hex"},
		"propose: unknown code":    {propose("9", sha1), "does not exist"},
		"propose: another code":    {propose("2", sha1), "holds sha256 " + sha2},
		"propose: hash on execute": {[]string{"multisig", "propose", "--contract", ms, "--execute-contract", target, "--code-sha256", sha1, "--msg-file", msgFile}, "only for --migrate-contract"},
	}
	for name, c := range refused {
		_, errOut, err := r.run(c.args...)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err %v, want %q", name, err, c.want)
		}
		if strings.Contains(errOut, "matches --code-sha256") {
			t.Errorf("%s: the plan claims a match:\n%s", name, errOut)
		}
	}
	// the hash is checked before the plan is printed or the chain id gate runs
	r.noYes = true
	if _, errOut, err := r.run(migrate("1", sha2)...); err == nil || strings.Contains(err.Error(), "not sent") || strings.Contains(errOut, "plan:") {
		t.Errorf("a wrong hash must stop before the plan: %v\n%s", err, errOut)
	}
	r.noYes = false
	if n := len(r.node.Submitted()); n != 0 {
		t.Fatalf("%d transactions were sent after refusals", n)
	}

	// the right hash, in either case, is built and sent through the node
	for name, hash := range map[string]string{"lower": sha1, "upper": strings.ToUpper(sha1)} {
		out, errOut, err := r.run(migrate("1", hash)...)
		if err != nil {
			t.Fatalf("migrate %s: %v %s", name, err, errOut)
		}
		if want := "code: id 1, sha256 " + sha1 + " (matches --code-sha256)"; !strings.Contains(errOut, want) {
			t.Errorf("migrate %s: plan lacks %q:\n%s", name, want, errOut)
		}
		tx := r.node.Submitted()[len(r.node.Submitted())-1]
		if tx.Kind != "migrate" || tx.CodeID != 1 || tx.Contract != target || strings.TrimSpace(out) != tx.Hash {
			t.Errorf("migrate %s sent %+v", name, tx)
		}
		_, errOut, err = r.run(propose("2", strings.ToUpper(sha2))...)
		if err != nil {
			t.Fatalf("propose %s: %v %s", name, err, errOut)
		}
		if want := "code: id 2, sha256 " + sha2 + " (matches --code-sha256)"; !strings.Contains(errOut, want) {
			t.Errorf("propose %s: output lacks %q:\n%s", name, want, errOut)
		}
		tx = r.node.Submitted()[len(r.node.Submitted())-1]
		mig, _ := chain.WasmMigrateCosmosMsg(target, 2, []byte(`{}`))
		want, _ := chain.MultisigProposeMsg("migrate "+target+" to code 2", `{}`, mig)
		if tx.Contract != ms || string(tx.Msg) != string(want) {
			t.Errorf("propose %s sent %s to %s", name, tx.Msg, tx.Contract)
		}
	}
	if p := r.node.Problems(); len(p) != 0 {
		t.Fatal(p)
	}
	// the chain-id gate still applies after a matching hash
	r.env["ME_EXPECT_CHAIN_ID"] = "mainnet-1"
	n := len(r.node.Submitted())
	if _, _, err := r.run(migrate("1", sha1)...); err == nil || !strings.Contains(err.Error(), "ME_CHAIN_ID is") || len(r.node.Submitted()) != n {
		t.Fatalf("chain id gate: %v", err)
	}
	// a node that cannot list the codes refuses too
	r.env["ME_EXPECT_CHAIN_ID"] = "test-chain-1"
	r.node.CodeListStatus = 500
	if _, _, err := r.run(migrate("1", sha1)...); err == nil || !strings.Contains(err.Error(), "cannot read the checksum") || len(r.node.Submitted()) != n {
		t.Fatalf("code list down: %v", err)
	}
}

func TestVoteAndExecuteShowTheProposal(t *testing.T) {
	r := adminRig(t)
	ms, target := otherAddr(t, 43), otherAddr(t, 44)
	r.node.SetCode(5, strings.Repeat("9e", 32))
	mig, _ := chain.WasmMigrateCosmosMsg(target, 5, []byte(`{"x": 1}`))
	unknown := json.RawMessage(`{"bank":{"send":{"to_address":"someone","amount":[]}}}`)
	badB64 := json.RawMessage(`{"wasm":{"execute":{"contract_addr":"` + target + `","msg":"!!notbase64","funds":[]}}}`)
	serveProposals(r.node, ms, 3, []json.RawMessage{pauseCosmosMsg(t, target), mig, unknown, badB64})

	for _, sub := range [][]string{{"vote", "--vote", "yes"}, {"execute"}} {
		args := append([]string{"multisig", sub[0], "--contract", ms, "--proposal", "3"}, sub[1:]...)
		_, errOut, err := r.run(args...)
		if err != nil {
			t.Fatalf("%s: %v %s", sub[0], err, errOut)
		}
		for _, want := range []string{
			`proposal: 3 "the title", status open`,
			"execute on " + target + ` with {"pause":{}}`,
			"migrate " + target + ` to code 5 with {"x":1}`,
			"code: id 5, sha256 " + strings.Repeat("9e", 32),
			"(not decoded) " + string(unknown),
			"(not decoded) " + string(badB64),
		} {
			if !strings.Contains(errOut, want) {
				t.Errorf("%s: plan lacks %q:\n%s", sub[0], want, errOut)
			}
		}
	}
	if n := len(r.node.Submitted()); n != 2 {
		t.Fatalf("%d transactions, want 2", n)
	}

	// a proposal that cannot be read is never voted on blind
	n := len(r.node.Submitted())
	other := otherAddr(t, 45)
	for name, args := range map[string][]string{
		"vote, no such proposal":    {"multisig", "vote", "--contract", ms, "--proposal", "4", "--vote", "yes"},
		"execute, no such proposal": {"multisig", "execute", "--contract", ms, "--proposal", "4"},
		"vote, no such contract":    {"multisig", "vote", "--contract", other, "--proposal", "3", "--vote", "yes"},
		"execute, no such contract": {"multisig", "execute", "--contract", other, "--proposal", "3"},
	} {
		if _, _, err := r.run(args...); err == nil || !strings.Contains(err.Error(), "cannot read proposal") {
			t.Errorf("%s: %v", name, err)
		}
	}
	r.node.SetSmart(ms, func([]byte) ([]byte, error) { return []byte(`{"unexpected":true}`), nil })
	if _, _, err := r.run("multisig", "vote", "--contract", ms, "--proposal", "3", "--vote", "yes"); err == nil || !strings.Contains(err.Error(), "unreadable proposal") {
		t.Errorf("garbled answer: %v", err)
	}
	if len(r.node.Submitted()) != n {
		t.Fatal("a vote or execute was sent without its proposal")
	}
}
