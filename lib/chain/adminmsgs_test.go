package chain_test

import (
	"bytes"
	"encoding/base64"
	"testing"

	"glassbox/lib/chain"
)

func TestAdminMsgsExactBytes(t *testing.T) {
	key := bytes.Repeat([]byte{1}, 32)
	b64 := base64.StdEncoding.EncodeToString(key)
	for _, c := range []struct {
		name string
		got  func() ([]byte, error)
		want string
	}{
		{"pause", chain.TreasuryPauseMsg, `{"pause":{}}`},
		{"unpause", chain.TreasuryUnpauseMsg, `{"unpause":{}}`},
		{"propose_rules_key", func() ([]byte, error) { return chain.ProposeRulesKeyMsg(key) }, `{"propose_rules_key":{"pubkey":"` + b64 + `"}}`},
		{"cancel_rules_key", chain.CancelRulesKeyMsg, `{"cancel_rules_key":{}}`},
		{"apply_rules_key", chain.ApplyRulesKeyMsg, `{"apply_rules_key":{}}`},
		{"propose_sweep", func() ([]byte, error) { return chain.ProposeSweepMsg("1000000") }, `{"propose_sweep":{"amount":"1000000"}}`},
		{"cancel_sweep", chain.CancelSweepMsg, `{"cancel_sweep":{}}`},
		{"execute_sweep", chain.ExecuteSweepMsg, `{"execute_sweep":{}}`},
		{"set_global_cap", func() ([]byte, error) { return chain.SetGlobalCapMsg(5, 6) }, `{"set_global_cap":{"cap_cents":5,"window_secs":6}}`},
		{"propose_global_cap", func() ([]byte, error) { return chain.ProposeGlobalCapMsg(5, 6) }, `{"propose_global_cap":{"cap_cents":5,"window_secs":6}}`},
		{"apply_global_cap", chain.ApplyGlobalCapMsg, `{"apply_global_cap":{}}`},
		{"cancel_global_cap", chain.CancelGlobalCapMsg, `{"cancel_global_cap":{}}`},
		{"propose_rate", func() ([]byte, error) { return chain.ProposeRateMsg("10500") }, `{"propose_rate":{"units_per_cent":"10500"}}`},
		{"apply_rate", chain.ApplyRateMsg, `{"apply_rate":{}}`},
		{"cancel_rate", chain.CancelRateMsg, `{"cancel_rate":{}}`},
		{"propose_admin", func() ([]byte, error) { return chain.ProposeAdminMsg("me1abc") }, `{"propose_admin":{"new_admin":"me1abc"}}`},
		{"accept_admin", chain.AcceptAdminMsg, `{"accept_admin":{}}`},
		{"update_operators", func() ([]byte, error) { return chain.UpdateOperatorsMsg([]string{"a"}, nil) }, `{"update_operators":{"add":["a"],"remove":[]}}`},
		{"update_operators remove", func() ([]byte, error) { return chain.UpdateOperatorsMsg(nil, []string{"b"}) }, `{"update_operators":{"add":[],"remove":["b"]}}`},
		{"update_admins", func() ([]byte, error) { return chain.UpdateAdminsMsg([]string{"a", "b"}, []string{"c"}) }, `{"update_admins":{"add":["a","b"],"remove":["c"]}}`},
		{"propose_log_key", func() ([]byte, error) { return chain.ProposeLogKeyMsg(key) }, `{"propose_log_key":{"pubkey":"` + b64 + `"}}`},
		{"apply_log_key", chain.ApplyLogKeyMsg, `{"apply_log_key":{}}`},
		{"cancel_log_key", chain.CancelLogKeyMsg, `{"cancel_log_key":{}}`},
	} {
		got, err := c.got()
		if err != nil || string(got) != c.want {
			t.Errorf("%s: %q, %v; want %q", c.name, got, err, c.want)
		}
	}
}

func TestAdminMsgsRejectBadInput(t *testing.T) {
	bad := map[string]func() ([]byte, error){
		"short rules key": func() ([]byte, error) { return chain.ProposeRulesKeyMsg(make([]byte, 31)) },
		"short log key":   func() ([]byte, error) { return chain.ProposeLogKeyMsg(nil) },
		"sweep zero":      func() ([]byte, error) { return chain.ProposeSweepMsg("0") },
		"sweep negative":  func() ([]byte, error) { return chain.ProposeSweepMsg("-5") },
		"sweep decimal":   func() ([]byte, error) { return chain.ProposeSweepMsg("1.5") },
		"sweep leading 0": func() ([]byte, error) { return chain.ProposeSweepMsg("01") },
		"sweep 2^128":     func() ([]byte, error) { return chain.ProposeSweepMsg("340282366920938463463374607431768211456") },
		"rate zero":       func() ([]byte, error) { return chain.ProposeRateMsg("0") },
		"rate empty":      func() ([]byte, error) { return chain.ProposeRateMsg("") },
		"cap zero":        func() ([]byte, error) { return chain.SetGlobalCapMsg(0, 5) },
		"window zero":     func() ([]byte, error) { return chain.ProposeGlobalCapMsg(5, 0) },
		"empty new admin": func() ([]byte, error) { return chain.ProposeAdminMsg("") },
		"empty operators": func() ([]byte, error) { return chain.UpdateOperatorsMsg(nil, nil) },
		"empty admins":    func() ([]byte, error) { return chain.UpdateAdminsMsg([]string{}, []string{}) },
	}
	for name, f := range bad {
		if b, err := f(); err == nil {
			t.Errorf("%s was accepted: %s", name, b)
		}
	}
	if _, err := chain.ProposeSweepMsg("340282366920938463463374607431768211455"); err != nil {
		t.Errorf("2^128-1 refused: %v", err)
	}
}
