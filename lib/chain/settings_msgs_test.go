package chain

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestSettingsMessagesAreOneVariantObjects(t *testing.T) {
	m := func(b []byte, err error) string {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	cases := []struct{ got, want string }{
		{m(TreasuryUpdatePausersMsg([]string{"a"}, nil)), `{"update_pausers":{"add":["a"],"remove":[]}}`},
		{m(TreasuryUpdatePausersMsg(nil, []string{"b"})), `{"update_pausers":{"add":[],"remove":["b"]}}`},
		{m(ProposeReserveMsg("r")), `{"propose_reserve":{"address":"r"}}`},
		{m(ApplyReserveMsg()), `{"apply_reserve":{}}`},
		{m(CancelReserveMsg()), `{"cancel_reserve":{}}`},
		{m(ProposeDelaysMsg(3600, 604800)), `{"propose_delays":{"delay_secs":3600,"sweep_delay_secs":604800}}`},
		{m(ApplyDelaysMsg()), `{"apply_delays":{}}`},
		{m(CancelDelaysMsg()), `{"cancel_delays":{}}`},
		{m(ProposeMeIDPolicyMsg(true, 2)), `{"propose_me_id_policy":{"require":true,"min_kyc":2}}`},
		{m(ProposeMeIDPolicyMsg(false, 0)), `{"propose_me_id_policy":{"require":false,"min_kyc":0}}`},
		{m(ApplyMeIDPolicyMsg()), `{"apply_me_id_policy":{}}`},
		{m(CancelMeIDPolicyMsg()), `{"cancel_me_id_policy":{}}`},
		{string(MigrateMsgBytes()), `{}`},
	}
	for _, c := range cases {
		if c.got != c.want {
			t.Errorf("got %s, want %s", c.got, c.want)
		}
	}
}

func TestSettingsMessagesRefuseBadInput(t *testing.T) {
	if _, err := TreasuryUpdatePausersMsg(nil, nil); err == nil {
		t.Error("empty pauser update accepted")
	}
	if _, err := ProposeReserveMsg(""); err == nil {
		t.Error("empty reserve accepted")
	}
	if _, err := ProposeMeIDPolicyMsg(true, MaxKYC+1); err == nil {
		t.Error("kyc above five accepted")
	}
	if _, err := ProposeMeIDPolicyMsg(true, MaxKYC); err != nil {
		t.Error(err)
	}
}

func TestMigrateMessageEncoding(t *testing.T) {
	b := encodeMsgMigrate("me1sender", "me1contract", 300, []byte(`{}`))
	// sender=1, contract=2, code_id=3 (varint 300 = ac 02), msg=4
	want := []byte{0x0a, 9}
	want = append(want, "me1sender"...)
	want = append(want, 0x12, 11)
	want = append(want, "me1contract"...)
	want = append(want, 0x18, 0xac, 0x02, 0x22, 2, '{', '}')
	if string(b) != string(want) {
		t.Fatalf("got % x\nwant % x", b, want)
	}
	c, err := NewClient(Config{RESTURL: "http://x.invalid", ChainID: "c", Bech32Prefix: "me", FeeDenom: "u", FeeAmount: "1", GasLimit: 1, PrivateKey: make([]byte, 31)})
	if err == nil {
		t.Fatalf("short key accepted: %v", c)
	}
	k := make([]byte, 32)
	k[31] = 1
	c, err = NewClient(Config{RESTURL: "http://x.invalid", ChainID: "c", Bech32Prefix: "me", FeeDenom: "u", FeeAmount: "1", GasLimit: 1, PrivateKey: k})
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []struct {
		contract string
		id       uint64
		msg      string
	}{{"", 1, `{}`}, {"me1c", 0, `{}`}, {"me1c", 1, `{nope`}} {
		if _, err := c.migrateMsg(bad.contract, bad.id, []byte(bad.msg)); err == nil {
			t.Errorf("accepted %+v", bad)
		}
	}
	if _, err := c.migrateMsg("me1c", 1, []byte(`{}`)); err != nil {
		t.Fatal(err)
	}
}

func TestMultisigMessages(t *testing.T) {
	m := func(b []byte, err error) string {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	got := m(MultisigInstantiateMsg([]MultisigVoter{{"a", 1}, {"b", 1}, {"c", 2}}, 3, 86400))
	want := `{"max_voting_period":{"time":86400},"threshold":{"absolute_count":{"weight":3}},"voters":[{"addr":"a","weight":1},{"addr":"b","weight":1},{"addr":"c","weight":2}]}`
	if got != want {
		t.Errorf("instantiate:\n got %s\nwant %s", got, want)
	}
	for name, f := range map[string]func() error{
		"no voters":       func() error { _, e := MultisigInstantiateMsg(nil, 1, 1); return e },
		"zero weight":     func() error { _, e := MultisigInstantiateMsg([]MultisigVoter{{"a", 0}}, 1, 1); return e },
		"duplicate":       func() error { _, e := MultisigInstantiateMsg([]MultisigVoter{{"a", 1}, {"a", 1}}, 1, 1); return e },
		"threshold zero":  func() error { _, e := MultisigInstantiateMsg([]MultisigVoter{{"a", 1}}, 0, 1); return e },
		"threshold large": func() error { _, e := MultisigInstantiateMsg([]MultisigVoter{{"a", 1}}, 2, 1); return e },
		"no period":       func() error { _, e := MultisigInstantiateMsg([]MultisigVoter{{"a", 1}}, 1, 0); return e },
		"overflow": func() error {
			_, e := MultisigInstantiateMsg([]MultisigVoter{{"a", 1 << 63}, {"b", 1 << 63}}, 1, 1)
			return e
		},
		"empty vote":     func() error { _, e := MultisigVoteMsg(1, ""); return e },
		"bad vote":       func() error { _, e := MultisigVoteMsg(1, "maybe"); return e },
		"no title":       func() error { _, e := MultisigProposeMsg(" ", "d", []byte(`{}`)); return e },
		"no messages":    func() error { _, e := MultisigProposeMsg("t", "d"); return e },
		"exec no target": func() error { _, e := WasmExecuteCosmosMsg("", []byte(`{}`)); return e },
		"exec bad json":  func() error { _, e := WasmExecuteCosmosMsg("c", []byte(`{`)); return e },
		"migrate no id":  func() error { _, e := WasmMigrateCosmosMsg("c", 0, []byte(`{}`)); return e },
	} {
		if f() == nil {
			t.Errorf("%s accepted", name)
		}
	}

	exec, err := WasmExecuteCosmosMsg("me1treasury", []byte(`{"pause":{}}`))
	if err != nil {
		t.Fatal(err)
	}
	var cm struct {
		Wasm struct {
			Execute struct {
				Contract string          `json:"contract_addr"`
				Msg      []byte          `json:"msg"`
				Funds    json.RawMessage `json:"funds"`
			} `json:"execute"`
		} `json:"wasm"`
	}
	if err := json.Unmarshal(exec, &cm); err != nil || cm.Wasm.Execute.Contract != "me1treasury" || string(cm.Wasm.Execute.Msg) != `{"pause":{}}` || string(cm.Wasm.Execute.Funds) != "[]" {
		t.Fatalf("execute CosmosMsg %s (%v)", exec, err)
	}
	if !strings.Contains(string(exec), base64.StdEncoding.EncodeToString([]byte(`{"pause":{}}`))) {
		t.Fatal("msg is not standard base64")
	}
	mig, _ := WasmMigrateCosmosMsg("me1c", 7, []byte(`{}`))
	if string(mig) != `{"wasm":{"migrate":{"contract_addr":"me1c","msg":"e30=","new_code_id":7}}}` {
		t.Fatalf("migrate CosmosMsg %s", mig)
	}
	if p := m(MultisigProposeMsg("t", "d", exec)); !strings.HasPrefix(p, `{"propose":{"title":"t","description":"d","msgs":[{"wasm"`) {
		t.Fatalf("propose %s", p)
	}
	if v := m(MultisigVoteMsg(3, "veto")); v != `{"vote":{"proposal_id":3,"vote":"veto"}}` {
		t.Fatal(v)
	}
	if v := m(MultisigExecuteMsg(3)); v != `{"execute":{"proposal_id":3}}` {
		t.Fatal(v)
	}
	if v := m(MultisigCloseMsg(3)); v != `{"close":{"proposal_id":3}}` {
		t.Fatal(v)
	}
}

func TestProposeMeIDPolicyRegions(t *testing.T) {
	m := func(b []byte, err error) string {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	// no list: the field is left out, so a contract that predates regions still understands it
	if got := m(ProposeMeIDPolicyRegionsMsg(true, 1, nil)); got != `{"propose_me_id_policy":{"require":true,"min_kyc":1}}` {
		t.Fatal(got)
	}
	if got := m(ProposeMeIDPolicyRegionsMsg(true, 1, []string{"me_earth", "kenya-2"})); got != `{"propose_me_id_policy":{"require":true,"min_kyc":1,"allowed_regions":["me_earth","kenya-2"]}}` {
		t.Fatal(got)
	}
	many := make([]string, MaxRegions+1)
	for i := range many {
		many[i] = fmt.Sprintf("r%d", i)
	}
	for _, bad := range [][]string{{""}, {"Kenya"}, {"me earth"}, {strings.Repeat("x", 65)}, {"a", "a"}, many, {"é"}} {
		if _, err := ProposeMeIDPolicyRegionsMsg(true, 1, bad); err == nil {
			t.Errorf("%q must be refused", bad)
		}
	}
	if _, err := ProposeMeIDPolicyRegionsMsg(true, MaxKYC+1, nil); err == nil {
		t.Error("kyc above the maximum must be refused")
	}
	for in, want := range map[string][]string{"": nil, "  ": nil, "a": {"a"}, " a , b ": {"a", "b"}} {
		got, err := ParseRegions(in)
		if err != nil || strings.Join(got, "|") != strings.Join(want, "|") {
			t.Errorf("%q: %v %v", in, got, err)
		}
	}
	for _, bad := range []string{"a,", ",a", "a,,b"} {
		if _, err := ParseRegions(bad); err == nil {
			t.Errorf("%q must be an error", bad)
		}
	}
}
