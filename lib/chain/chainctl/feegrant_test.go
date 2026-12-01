package chainctl

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"glassbox/lib/chain"
)

func runFeegrantCmd(env map[string]string, args ...string) (string, string, error) {
	var o, e bytes.Buffer
	// every call but the explicit "without --yes" ones below sends
	err := Run(context.Background(), append([]string{"feegrant"}, args...), func(k string) string { return env[k] }, &o, &e)
	return strings.TrimSpace(o.String()), e.String(), err
}

func TestFeegrantGrantAndRevoke(t *testing.T) {
	n, env, _, funder := fundRig(t)
	env["FEEGRANT_MAX_UMEC"] = "5000000"
	grantee := otherAddrPrefix(t, "tst", 7)

	// without --yes nothing is sent
	if _, errOut, err := runFeegrantCmd(env, "grant", "--grantee", grantee, "--limit", "1000000", "--expires-in", "720h"); err == nil || !strings.Contains(err.Error(), "not sent: add --yes") || !strings.Contains(errOut, "chain id") {
		t.Fatalf("%v %q", err, errOut)
	}
	if len(n.Submitted()) != 0 {
		t.Fatal("a transaction was sent without --yes")
	}

	hash, _, err := runFeegrantCmd(env, "grant", "--grantee", grantee, "--limit", "1000000", "--expires-in", "720h", "--yes")
	if err != nil || len(hash) != 64 {
		t.Fatalf("%q %v", hash, err)
	}
	tx := n.Submitted()[0]
	want := time.Now().Add(720 * time.Hour).Unix()
	if tx.Kind != "grant_fee" || tx.Sender != funder || tx.To != grantee || tx.Amount[0].Amount != "1000000" || tx.Amount[0].Denom != "utok" || tx.Expires < want-60 || tx.Expires > want+60 {
		t.Fatalf("%+v", tx)
	}

	if hash, _, err = runFeegrantCmd(env, "revoke", "--grantee", grantee, "--yes"); err != nil || len(hash) != 64 {
		t.Fatalf("%q %v", hash, err)
	}
	if tx := n.Submitted()[1]; tx.Kind != "revoke_fee" || tx.Sender != funder || tx.To != grantee {
		t.Fatalf("%+v", tx)
	}
	if p := n.Problems(); len(p) != 0 {
		t.Fatal(p)
	}
}

func TestFeegrantRefusesBadInputWithoutSending(t *testing.T) {
	n, env, _, _ := fundRig(t)
	env["FEEGRANT_MAX_UMEC"] = "5000000"
	g := otherAddrPrefix(t, "tst", 7)
	noMax := map[string]string{}
	for k, v := range env {
		if k != "FEEGRANT_MAX_UMEC" {
			noMax[k] = v
		}
	}
	for name, c := range map[string]struct {
		env  map[string]string
		args []string
	}{
		"no subcommand":      {env, nil},
		"no grantee":         {env, []string{"grant", "--limit", "1", "--expires-in", "1h", "--yes"}},
		"bad grantee":        {env, []string{"grant", "--grantee", g[:len(g)-1] + "q", "--limit", "1", "--expires-in", "1h", "--yes"}},
		"wrong prefix":       {env, []string{"grant", "--grantee", otherAddrPrefix(t, "me", 7), "--limit", "1", "--expires-in", "1h", "--yes"}},
		"no limit":           {env, []string{"grant", "--grantee", g, "--expires-in", "1h", "--yes"}},
		"zero limit":         {env, []string{"grant", "--grantee", g, "--limit", "0", "--expires-in", "1h", "--yes"}},
		"leading zero":       {env, []string{"grant", "--grantee", g, "--limit", "01", "--expires-in", "1h", "--yes"}},
		"above the cap":      {env, []string{"grant", "--grantee", g, "--limit", "5000001", "--expires-in", "1h", "--yes"}},
		"no cap configured":  {noMax, []string{"grant", "--grantee", g, "--limit", "1", "--expires-in", "1h", "--yes"}},
		"no expiry":          {env, []string{"grant", "--grantee", g, "--limit", "1", "--yes"}},
		"expiry too long":    {env, []string{"grant", "--grantee", g, "--limit", "1", "--expires-in", "9000h", "--yes"}},
		"expiry in the past": {env, []string{"grant", "--grantee", g, "--limit", "1", "--expires-in", "-1h", "--yes"}},
		"revoke with limit":  {env, []string{"revoke", "--grantee", g, "--limit", "1", "--yes"}},
	} {
		if _, _, err := runFeegrantCmd(c.env, c.args...); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	if len(n.Submitted()) != 0 {
		t.Fatalf("%d transactions were sent", len(n.Submitted()))
	}
}

func TestFeegrantCannotGrantToItself(t *testing.T) {
	n, env, _, funder := fundRig(t)
	env["FEEGRANT_MAX_UMEC"] = "5000000"
	if _, _, err := runFeegrantCmd(env, "grant", "--grantee", funder, "--limit", "1", "--expires-in", "1h", "--yes"); err == nil {
		t.Fatal("a grant to the granter must be refused")
	}
	if len(n.Submitted()) != 0 {
		t.Fatal("sent")
	}
	_ = chain.MaxFeeGrantTerm
}

func otherAddrPrefix(t *testing.T, prefix string, seed byte) string {
	t.Helper()
	s, err := chain.LocalSigner(bytes.Repeat([]byte{seed}, 32))
	if err != nil {
		t.Fatal(err)
	}
	a, err := chain.AddressFromPubKey(prefix, s.PubKey())
	if err != nil {
		t.Fatal(err)
	}
	return a
}
