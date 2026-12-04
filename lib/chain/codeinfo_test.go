package chain_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"glassbox/lib/chain"
)

func TestCodeChecksum(t *testing.T) {
	n, cl, _ := setupPay(t)
	hash := func(id int) string { return fmt.Sprintf("%064x", id) }
	// more codes than one page, so the pagination key is followed
	for id := 1; id <= 250; id++ {
		n.SetCode(uint64(id), hash(id))
	}
	for _, id := range []int{250, 151, 100, 1} {
		got, err := cl.CodeChecksum(context.Background(), uint64(id))
		if err != nil || got != hash(id) {
			t.Fatalf("code %d: %q %v", id, got, err)
		}
	}
	// the node lists upper-case hex; the answer is lower-case
	n.SetCode(251, strings.Repeat("AB", 32))
	if got, err := cl.CodeChecksum(context.Background(), 251); err != nil || got != strings.Repeat("ab", 32) {
		t.Fatalf("%q %v", got, err)
	}
	for _, id := range []uint64{252, 9999} {
		if _, err := cl.CodeChecksum(context.Background(), id); !errors.Is(err, chain.ErrNoSuchCode) {
			t.Fatalf("code %d: %v", id, err)
		}
	}
	if _, err := cl.CodeChecksum(context.Background(), 0); err == nil {
		t.Fatal("code id 0 must be refused")
	}
	n.CodeListStatus = 500
	if _, err := cl.CodeChecksum(context.Background(), 1); err == nil || errors.Is(err, chain.ErrNoSuchCode) {
		t.Fatalf("a failing node is not a missing code: %v", err)
	}
}

func TestParseProposal(t *testing.T) {
	exec, _ := chain.WasmExecuteCosmosMsg("tst1target", []byte(`{"pause":{}}`))
	mig, _ := chain.WasmMigrateCosmosMsg("tst1target", 9, []byte(`{}`))
	raw := fmt.Sprintf(`{"id":4,"title":"T","description":"D","status":"open","msgs":[%s,%s,{"bank":{}},{"wasm":{"execute":{"contract_addr":"x","msg":"%%%%"}}}]}`, exec, mig)
	p, err := chain.ParseProposal([]byte(raw))
	if err != nil || p.ID != 4 || p.Title != "T" || p.Description != "D" || p.Status != "open" || len(p.Msgs) != 4 {
		t.Fatalf("%+v %v", p, err)
	}
	if m := p.Msgs[0]; m.Kind != "execute" || m.Contract != "tst1target" || string(m.Msg) != `{"pause":{}}` {
		t.Fatalf("%+v", m)
	}
	if m := p.Msgs[1]; m.Kind != "migrate" || m.Contract != "tst1target" || m.CodeID != 9 || string(m.Msg) != `{}` {
		t.Fatalf("%+v", m)
	}
	for _, m := range p.Msgs[2:] {
		if m.Kind != "other" || len(m.Raw) == 0 {
			t.Fatalf("%+v", m)
		}
	}
	for _, bad := range []string{``, `[]`, `{}`, `{"id":0}`} {
		if _, err := chain.ParseProposal([]byte(bad)); err == nil {
			t.Fatalf("%q accepted", bad)
		}
	}
}
