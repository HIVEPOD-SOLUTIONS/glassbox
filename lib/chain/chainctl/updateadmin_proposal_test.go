package chainctl

import (
	"encoding/json"
	"strings"
	"testing"

	"glassbox/lib/chain"
	"glassbox/lib/chain/chaintest"
)

// updateAdminRig has a multisig that is the CosmWasm admin of target, and a second multisig that could take over.
func updateAdminRig(t *testing.T) (r *rig, ms, target, newMs string) {
	r = adminRig(t)
	ms, target, newMs = otherAddr(t, 61), otherAddr(t, 62), otherAddr(t, 63)
	r.node.SetContractInfo(target, chaintest.ContractInfoFact{CodeID: 4, Admin: ms, Label: "treasury"})
	r.node.SetContractInfo(newMs, chaintest.ContractInfoFact{CodeID: 9, Label: "new multisig"})
	r.node.SetContractInfo(ms, chaintest.ContractInfoFact{CodeID: 9, Label: "old multisig"})
	return
}

func proposeUpdateAdmin(ms, target, newAdmin, confirm string, extra ...string) []string {
	a := []string{"multisig", "propose", "--contract", ms, "--update-admin-contract", target, "--new-admin", newAdmin, "--confirm-new-admin", confirm}
	return append(a, extra...)
}

func TestProposingToHandOverTheCosmWasmAdminSendsExactlyThatProposal(t *testing.T) {
	r, ms, target, newMs := updateAdminRig(t)
	out, errOut, err := r.run(proposeUpdateAdmin(ms, target, newMs, newMs)...)
	if err != nil {
		t.Fatalf("%v\n%s", err, errOut)
	}
	subs := r.node.Submitted()
	if len(subs) != 1 {
		t.Fatalf("%d transactions", len(subs))
	}
	cosmos, _ := chain.WasmUpdateAdminCosmosMsg(target, newMs)
	title := "hand the CosmWasm admin of " + target + " to " + newMs
	want, _ := chain.MultisigProposeMsg(title, "IRREVERSIBLE: after this the multisig can no longer migrate "+target+"; only "+newMs+" can.", cosmos)
	if subs[0].Contract != ms || string(subs[0].Msg) != string(want) || strings.TrimSpace(out) != subs[0].Hash {
		t.Fatalf("sent %s to %s", subs[0].Msg, subs[0].Contract)
	}
	if !strings.Contains(errOut, "cannot be undone") {
		t.Fatalf("the plan does not say it is permanent:\n%s", errOut)
	}
	// What the chain was asked to carry is a CosmWasm update_admin, nothing more.
	var sent struct {
		Propose struct {
			Msgs []json.RawMessage `json:"msgs"`
		} `json:"propose"`
	}
	if err := json.Unmarshal(subs[0].Msg, &sent); err != nil || len(sent.Propose.Msgs) != 1 {
		t.Fatalf("%v %s", err, subs[0].Msg)
	}
	if got := string(sent.Propose.Msgs[0]); got != string(cosmos) || !strings.Contains(got, `"update_admin":{"admin":"`+newMs+`","contract_addr":"`+target+`"}`) {
		t.Fatalf("message %s", got)
	}
	if p := r.node.Problems(); len(p) != 0 {
		t.Fatal(p)
	}
}

func TestAHandoverProposalThatCouldGoWrongIsRefusedBeforeAnyVote(t *testing.T) {
	r, ms, target, newMs := updateAdminRig(t)
	account := otherAddr(t, 64)     // an account, not a contract
	someoneElse := otherAddr(t, 65) // the admin of another contract
	r.node.SetContractInfo(someoneElse, chaintest.ContractInfoFact{CodeID: 9, Label: "other multisig"})
	notMine := otherAddr(t, 66)
	r.node.SetContractInfo(notMine, chaintest.ContractInfoFact{CodeID: 4, Admin: someoneElse, Label: "another treasury"})
	immutable := otherAddr(t, 67)
	r.node.SetContractInfo(immutable, chaintest.ContractInfoFact{CodeID: 4, Label: "immutable"})

	for name, c := range map[string]struct {
		args []string
		want string
	}{
		"no confirmation":           {proposeUpdateAdmin(ms, target, newMs, ""), "--confirm-new-admin must equal"},
		"wrong confirmation":        {proposeUpdateAdmin(ms, target, newMs, account), "--confirm-new-admin must equal"},
		"empty new admin":           {proposeUpdateAdmin(ms, target, "", ""), "--new-admin"},
		"new admin not a contract":  {proposeUpdateAdmin(ms, target, account, account), "not a contract on this chain"},
		"new admin is the multisig": {proposeUpdateAdmin(ms, target, ms, ms), "that changes nothing"},
		"new admin is the contract": {proposeUpdateAdmin(ms, target, target, target), "the contract itself"},
		"bad contract address":      {proposeUpdateAdmin(ms, target[:len(target)-1]+"q", newMs, newMs), "--update-admin-contract"},
		"wrong prefix":              {proposeUpdateAdmin(ms, target, "me1abc", "me1abc"), "--new-admin"},
		"multisig is not admin":     {proposeUpdateAdmin(ms, notMine, newMs, newMs), "is not the CosmWasm admin"},
		"contract is immutable":     {proposeUpdateAdmin(ms, immutable, newMs, newMs), "none (the contract is immutable)"},
		"unknown contract":          {proposeUpdateAdmin(ms, otherAddr(t, 68), newMs, newMs), "cannot read --update-admin-contract"},
		"with a msg file":           {proposeUpdateAdmin(ms, target, newMs, newMs, "--msg-file", "x.json"), "stands alone"},
		"with a code id":            {proposeUpdateAdmin(ms, target, newMs, newMs, "--code-id", "3"), "stands alone"},
		"with execute":              {proposeUpdateAdmin(ms, target, newMs, newMs, "--execute-contract", target), "stands alone"},
		"new admin alone":           {[]string{"multisig", "propose", "--contract", ms, "--execute-contract", target, "--new-admin", newMs, "--msg-file", "x.json"}, "only for --update-admin-contract"},
	} {
		_, _, err := r.run(c.args...)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err %v, want %q", name, err, c.want)
		}
	}
	if n := len(r.node.Submitted()); n != 0 {
		t.Fatalf("%d transactions were sent after refusals", n)
	}
}

func TestVotingOnAHandoverShowsWhatIsBeingGivenAway(t *testing.T) {
	r, ms, target, newMs := updateAdminRig(t)
	account := otherAddr(t, 64)
	good, _ := chain.WasmUpdateAdminCosmosMsg(target, newMs)
	bad, _ := chain.WasmUpdateAdminCosmosMsg(target, account)
	serveProposals(r.node, ms, 7, []json.RawMessage{good, bad})
	_, errOut, err := r.run("multisig", "vote", "--contract", ms, "--proposal", "7", "--vote", "yes")
	if err != nil {
		t.Fatalf("%v %s", err, errOut)
	}
	for _, want := range []string{
		"hand the CosmWasm admin of " + target + " to " + newMs + " (cannot be undone",
		`new admin: a contract (code 9, label "new multisig")`,
		"hand the CosmWasm admin of " + target + " to " + account,
		"NOT A CONTRACT ON THIS CHAIN",
	} {
		if !strings.Contains(errOut, want) {
			t.Errorf("the vote plan lacks %q:\n%s", want, errOut)
		}
	}
}
