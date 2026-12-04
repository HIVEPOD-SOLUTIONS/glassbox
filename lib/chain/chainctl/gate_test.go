package chainctl

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// gatedCommands are one invocation of each kind of raw sending command (all valid, all would send).
func gatedCommands(t *testing.T, r *rig) map[string][]string {
	dir := t.TempDir()
	msg := filepath.Join(dir, "m.json")
	if err := os.WriteFile(msg, []byte(`{}`), 0o644); err != nil {
		t.Fatal(err)
	}
	target := otherAddr(t, 31)
	r.node.SetCode(1, strings.Repeat("ab", 32))
	serveProposals(r.node, target, 1, []json.RawMessage{pauseCosmosMsg(t, target)})
	return map[string][]string{
		"register-delegation": r.registerArgs(nil),
		"revoke-delegation":   {"revoke-delegation", "--id", "dlg_1"},
		"treasury pause":      {"treasury", "pause"},
		"anchor":              {"anchor", "cancel-log-key"},
		"treasury deposit":    {"treasury", "deposit", "--amount", "5", "--donation-ref", "d", "--program", "p"},
		"migrate":             {"migrate", "--contract", target, "--code-id", "1", "--code-sha256", strings.Repeat("ab", 32), "--msg-file", msg},
		"multisig vote":       {"multisig", "vote", "--contract", target, "--proposal", "1", "--vote", "yes"},
		"multisig propose":    {"multisig", "propose", "--contract", target, "--execute-contract", target, "--msg-file", msg},
	}
}

func TestGatedCommandsSendNothingWithoutYes(t *testing.T) {
	r := adminRig(t)
	r.noYes = true
	for name, args := range gatedCommands(t, r) {
		_, errOut, err := r.run(args...)
		if err == nil || !strings.Contains(err.Error(), "not sent: add --yes") {
			t.Fatalf("%s: err %v", name, err)
		}
		for _, want := range []string{"chain id: test-chain-1", "sender:   " + r.addr} {
			if !strings.Contains(errOut, want) {
				t.Fatalf("%s: plan lacks %q:\n%s", name, want, errOut)
			}
		}
	}
	if n := len(r.node.Submitted()); n != 0 {
		t.Fatalf("%d transactions reached the node without --yes", n)
	}
}

func TestGatedCommandsRefuseTheWrongChain(t *testing.T) {
	for _, withYes := range []bool{false, true} {
		for _, tc := range []struct{ name, want string }{
			{"missing expectation", "ME_EXPECT_CHAIN_ID is required"},
			{"expectation differs from ME_CHAIN_ID", "ME_CHAIN_ID is"},
			{"node reports another network", "reports chain id"},
		} {
			r := adminRig(t)
			r.noYes = true
			switch tc.name {
			case "missing expectation":
				delete(r.env, "ME_EXPECT_CHAIN_ID")
			case "expectation differs from ME_CHAIN_ID":
				r.env["ME_EXPECT_CHAIN_ID"] = "mainnet-1"
			default: // the variables agree with each other but not with the node
				r.env["ME_EXPECT_CHAIN_ID"], r.env["ME_CHAIN_ID"] = "other-chain-9", "other-chain-9"
			}
			for name, args := range gatedCommands(t, r) {
				if withYes {
					args = append(append([]string{}, args...), "--yes")
				}
				if _, _, err := r.run(args...); err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("%s / %s (yes=%v): %v", name, tc.name, withYes, err)
				}
			}
			if n := len(r.node.Submitted()); n != 0 {
				t.Fatalf("%s: %d transactions sent on the wrong chain", tc.name, n)
			}
		}
	}
}

func TestGatedCommandsSendWithYes(t *testing.T) {
	r := adminRig(t)
	if _, errOut, err := r.run("treasury", "pause"); err != nil { // run adds --yes
		t.Fatal(err, errOut)
	}
	if _, errOut, err := r.run("revoke-delegation", "--id", "dlg_1"); err != nil {
		t.Fatal(err, errOut)
	}
	if n := len(r.node.Submitted()); n != 2 {
		t.Fatalf("%d transactions, want 2", n)
	}
}

func TestAddressNeedsNoYesOrExpectation(t *testing.T) {
	r := adminRig(t)
	r.noYes = true
	delete(r.env, "ME_EXPECT_CHAIN_ID")
	r.env["ME_DEPLOYER_KEY_HEX"] = adminKey
	if _, errOut, err := r.run("address"); err != nil {
		t.Fatal(err, errOut)
	}
	// status (TestStatusIsReadOnlyAndNeedsNoKey) and multisig status run with no --yes through r.run.
}

func TestFundAndFeegrantGate(t *testing.T) {
	n, env, gw, _ := fundRig(t)
	env["FEEGRANT_MAX_UMEC"] = "5000000"
	call := func(args ...string) error {
		var o, e strings.Builder
		return Run(context.Background(), args, func(k string) string { return env[k] }, &o, &e)
	}
	fundArgs := []string{"fund", "--to", gw, "--amount", "7000"}
	if err := call(fundArgs...); err == nil || !strings.Contains(err.Error(), "not sent: add --yes") {
		t.Fatal(err)
	}
	env["ME_EXPECT_CHAIN_ID"] = "other-chain-9"
	if err := call(append(fundArgs, "--yes")...); err == nil || !strings.Contains(err.Error(), "ME_CHAIN_ID is") {
		t.Fatal(err)
	}
	delete(env, "ME_EXPECT_CHAIN_ID")
	if err := call("feegrant", "revoke", "--grantee", otherAddrPrefix(t, "tst", 7), "--yes"); err == nil || !strings.Contains(err.Error(), "ME_EXPECT_CHAIN_ID is required") {
		t.Fatal(err)
	}
	if len(n.Submitted()) != 0 {
		t.Fatal("a transaction was sent")
	}
	env["ME_EXPECT_CHAIN_ID"] = "test-chain-1"
	if err := call(append(fundArgs, "--yes")...); err != nil {
		t.Fatal(err)
	}
	if len(n.Submitted()) != 1 {
		t.Fatalf("%d transactions, want 1", len(n.Submitted()))
	}
}
