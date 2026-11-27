package chainctl

import (
	"strings"
	"testing"

	"glassbox/lib/chain"
	"glassbox/lib/kms"
	"glassbox/lib/kms/kmstest"
)

func TestConfigFromEnvKMS(t *testing.T) {
	f := kmstest.New()
	pub := f.AddSecp256k1("alias/glassbox-admin")
	kms.SetDefault(f)
	t.Cleanup(func() { kms.SetDefault(nil) })
	r := newRig(t)
	delete(r.env, "ME_ADMIN_KEY_HEX")
	r.env["ME_ADMIN_KMS_KEY"] = "alias/glassbox-admin"
	cfg, _, err := configFromEnv(func(k string) string { return r.env[k] })
	if err != nil {
		t.Fatal(err)
	}
	c, err := chain.NewClient(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if want, _ := chain.AddressFromPubKey("tst", pub); c.Address() != want {
		t.Fatal("admin address is not derived from the KMS key")
	}
	// A full command signs through KMS and the node accepts the signature.
	r.node.AddAccount(c.Address(), 4, 0)
	if _, _, err := r.run("revoke-delegation", "--id", "dlg_1"); err != nil {
		t.Fatal(err)
	}
	if p := r.node.Problems(); len(p) != 0 || len(r.node.Submitted()) != 1 {
		t.Fatalf("problems %v, submitted %d", p, len(r.node.Submitted()))
	}
	// Both set: refused, without repeating the key.
	r.env["ME_ADMIN_KEY_HEX"] = adminKey
	if _, _, err := r.run("revoke-delegation", "--id", "dlg_1"); err == nil || !strings.Contains(err.Error(), "ME_ADMIN_KEY_HEX") || strings.Contains(err.Error(), adminKey) {
		t.Fatalf("both set: %v", err)
	}
	if len(r.node.Submitted()) != 1 {
		t.Fatal("a transaction was sent with an ambiguous key configuration")
	}
}
