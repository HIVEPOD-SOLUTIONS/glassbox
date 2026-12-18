package chain

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestTheUpdateAdminCosmosMsgHasTheWasmdShape(t *testing.T) {
	m, err := WasmUpdateAdminCosmosMsg("me1contract", "me1newadmin")
	if err != nil {
		t.Fatal(err)
	}
	// CosmosMsg::Wasm(WasmMsg::UpdateAdmin { contract_addr, admin }), in cosmwasm-std's snake_case JSON.
	if got, want := string(m), `{"wasm":{"update_admin":{"admin":"me1newadmin","contract_addr":"me1contract"}}}`; got != want {
		t.Fatalf("got %s want %s", got, want)
	}
	for name, f := range map[string]func() error{
		"no contract":        func() error { _, e := WasmUpdateAdminCosmosMsg("", "me1new"); return e },
		"clearing the admin": func() error { _, e := WasmUpdateAdminCosmosMsg("me1c", ""); return e },
	} {
		if err := f(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestAProposalWithAnUpdateAdminIsDecodedForDisplay(t *testing.T) {
	upd, _ := WasmUpdateAdminCosmosMsg("me1contract", "me1newadmin")
	exe, _ := WasmExecuteCosmosMsg("me1contract", []byte(`{"pause":{}}`))
	both := json.RawMessage(`{"wasm":{"update_admin":{"contract_addr":"a","admin":"b"},"execute":{"contract_addr":"a","msg":"e30=","funds":[]}}}`)
	raw, _ := json.Marshal(map[string]any{"id": 4, "title": "t", "description": "d", "status": "open", "msgs": []json.RawMessage{upd, exe, both}})
	p, err := ParseProposal(raw)
	if err != nil || len(p.Msgs) != 3 {
		t.Fatalf("%v %+v", err, p)
	}
	if m := p.Msgs[0]; m.Kind != "update_admin" || m.Contract != "me1contract" || m.NewAdmin != "me1newadmin" {
		t.Fatalf("update_admin decoded as %+v", m)
	}
	if p.Msgs[1].Kind != "execute" {
		t.Fatalf("execute decoded as %+v", p.Msgs[1])
	}
	// A message that carries two kinds at once is shown raw, never as the harmless one.
	if m := p.Msgs[2]; m.Kind != "other" || !strings.Contains(string(m.Raw), "update_admin") {
		t.Fatalf("an ambiguous message was decoded as %+v", m)
	}
}
