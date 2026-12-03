package chainctl

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"glassbox/lib/chain/chaintest"
)

func runUpdateAdminCmd(env map[string]string, args ...string) (string, string, error) {
	var o, e bytes.Buffer
	err := Run(context.Background(), append([]string{"update-admin"}, args...), func(k string) string { return env[k] }, &o, &e)
	return strings.TrimSpace(o.String()), e.String(), err
}

func TestUpdateAdminIsGatedAndHandsOverTheCosmWasmAdmin(t *testing.T) {
	n, env, _, funder := fundRig(t)
	env["ME_ADMIN_KEY_HEX"] = funderKey // any key: the rig's node accepts the account it knows
	delete(env, "ME_FUNDER_KEY_HEX")
	contract, multisig := otherAddrPrefix(t, "tst", 3), otherAddrPrefix(t, "tst", 4)

	n.SetContractInfo(multisig, chaintest.ContractInfoFact{CodeID: 9, Creator: funder, Label: "multisig"})

	// without --yes nothing is sent
	if _, errOut, err := runUpdateAdminCmd(env, "--contract", contract, "--new-admin", multisig, "--confirm-new-admin", multisig); err == nil || !strings.Contains(errOut+err.Error(), "--yes") {
		t.Fatalf("must refuse without --yes: %v %q", err, errOut)
	}
	if len(n.Submitted()) != 0 {
		t.Fatal("a transaction was sent without --yes")
	}
	hash, _, err := runUpdateAdminCmd(env, "--contract", contract, "--new-admin", multisig, "--confirm-new-admin", multisig, "--yes")
	if err != nil || len(hash) != 64 {
		t.Fatalf("%q %v", hash, err)
	}
	tx := n.Submitted()[0]
	if tx.Kind != "update_admin" || tx.Sender != funder || tx.Contract != contract || tx.Admin != multisig {
		t.Fatalf("%+v", tx)
	}
	if p := n.Problems(); len(p) != 0 {
		t.Fatal(p)
	}
}

func TestUpdateAdminRefusesBadInputWithoutSending(t *testing.T) {
	n, env, _, funder := fundRig(t)
	env["ME_ADMIN_KEY_HEX"] = funderKey
	delete(env, "ME_FUNDER_KEY_HEX")
	contract, multisig := otherAddrPrefix(t, "tst", 3), otherAddrPrefix(t, "tst", 4)
	n.SetContractInfo(multisig, chaintest.ContractInfoFact{CodeID: 9, Creator: funder, Label: "multisig"})
	plain := otherAddrPrefix(t, "tst", 5) // an account, not a contract
	for name, args := range map[string][]string{
		"no contract":        {"--new-admin", multisig, "--confirm-new-admin", multisig, "--yes"},
		"no new admin":       {"--contract", contract, "--yes"},
		"empty new admin":    {"--contract", contract, "--new-admin", "", "--confirm-new-admin", "", "--yes"},
		"bad new admin":      {"--contract", contract, "--new-admin", multisig[:len(multisig)-1] + "q", "--confirm-new-admin", multisig[:len(multisig)-1] + "q", "--yes"},
		"wrong prefix":       {"--contract", contract, "--new-admin", otherAddrPrefix(t, "me", 4), "--confirm-new-admin", otherAddrPrefix(t, "me", 4), "--yes"},
		"to itself":          {"--contract", contract, "--new-admin", funder, "--confirm-new-admin", funder, "--yes"},
		"no confirmation":    {"--contract", contract, "--new-admin", multisig, "--yes"},
		"wrong confirmation": {"--contract", contract, "--new-admin", multisig, "--confirm-new-admin", plain, "--yes"},
		"not a contract":     {"--contract", contract, "--new-admin", plain, "--confirm-new-admin", plain, "--yes"},
	} {
		if _, _, err := runUpdateAdminCmd(env, args...); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	if len(n.Submitted()) != 0 {
		t.Fatalf("%d transactions were sent", len(n.Submitted()))
	}
}
