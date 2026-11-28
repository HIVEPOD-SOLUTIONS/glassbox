package chain

import (
	"bytes"
	"strings"
	"testing"
)

func testAddr(t *testing.T, seed byte) string {
	t.Helper()
	s, err := LocalSigner(bytes.Repeat([]byte{seed}, 32))
	if err != nil {
		t.Fatal(err)
	}
	a, err := AddressFromPubKey("tst", s.PubKey())
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// Every action builds exactly the message the contract's own builder builds.
func TestTreasuryActionsBuildTheContractMessages(t *testing.T) {
	m := func(b []byte, err error) string {
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	a1, a2 := testAddr(t, 1), testAddr(t, 2)
	key := bytes.Repeat([]byte{9}, 32)
	cases := []struct {
		action string
		params map[string]any
		want   string
	}{
		{"pause", nil, m((TreasuryPauseMsg()))},
		{"unpause", nil, m((TreasuryUnpauseMsg()))},
		{"set-global-cap", map[string]any{"cap_cents": 60000.0, "window_secs": "86400"}, m((SetGlobalCapMsg(60000, 86400)))},
		{"propose-global-cap", map[string]any{"cap_cents": 500000.0, "window_secs": 172800.0}, m((ProposeGlobalCapMsg(500000, 172800)))},
		{"apply-global-cap", nil, m((ApplyGlobalCapMsg()))},
		{"cancel-global-cap", nil, m((CancelGlobalCapMsg()))},
		{"propose-rate", map[string]any{"units_per_cent": 10500.0}, m((ProposeRateMsg("10500")))},
		{"apply-rate", nil, m((ApplyRateMsg()))},
		{"cancel-rate", nil, m((CancelRateMsg()))},
		{"propose-rules-key", map[string]any{"pubkey": "0909090909090909090909090909090909090909090909090909090909090909"}, m((ProposeRulesKeyMsg(key)))},
		{"apply-rules-key", nil, m((ApplyRulesKeyMsg()))},
		{"cancel-rules-key", nil, m((CancelRulesKeyMsg()))},
		{"propose-delays", map[string]any{"delay_secs": 86400.0, "sweep_delay_secs": 259200.0}, m((ProposeDelaysMsg(86400, 259200)))},
		{"apply-delays", nil, m((ApplyDelaysMsg()))},
		{"cancel-delays", nil, m((CancelDelaysMsg()))},
		{"update-pausers", map[string]any{"add": []any{a1, a2}, "remove": ""}, m((TreasuryUpdatePausersMsg([]string{a1, a2}, nil)))},
		{"update-pausers", map[string]any{"add": a1 + ", " + a2}, m((TreasuryUpdatePausersMsg([]string{a1, a2}, nil)))},
		{"propose-reserve", map[string]any{"address": a1}, m((ProposeReserveMsg(a1)))},
		{"apply-reserve", nil, m((ApplyReserveMsg()))},
		{"cancel-reserve", nil, m((CancelReserveMsg()))},
		{"propose-sweep", map[string]any{"amount": "1000000"}, m((ProposeSweepMsg("1000000")))},
		{"execute-sweep", nil, m((ExecuteSweepMsg()))},
		{"cancel-sweep", nil, m((CancelSweepMsg()))},
		{"propose-me-id-policy", map[string]any{"require": true, "min_kyc": 2.0}, m((ProposeMeIDPolicyMsg(true, 2)))},
		{"apply-me-id-policy", nil, m((ApplyMeIDPolicyMsg()))},
		{"cancel-me-id-policy", nil, m((CancelMeIDPolicyMsg()))},
	}
	seen := map[string]bool{}
	for _, c := range cases {
		a, ok := FindTreasuryAction(c.action)
		if !ok {
			t.Fatalf("no action %q", c.action)
		}
		seen[c.action] = true
		got, err := a.Build(c.params, "tst")
		if err != nil || string(got) != c.want {
			t.Errorf("%s %v: got %s, %v; want %s", c.action, c.params, got, err, c.want)
		}
	}
	for _, a := range TreasuryActions() {
		if !seen[a.Name] {
			t.Errorf("action %q has no test case", a.Name)
		}
	}
}

func TestTreasuryActionsRefuseBadParameters(t *testing.T) {
	a1 := testAddr(t, 1)
	bad := []struct {
		action string
		params map[string]any
	}{
		{"pause", map[string]any{"x": 1.0}},                                               // takes none
		{"set-global-cap", map[string]any{"cap_cents": 5.0}},                              // window missing
		{"set-global-cap", map[string]any{"cap_cents": 5.5, "window_secs": 10.0}},         // fraction
		{"set-global-cap", map[string]any{"cap_cents": -5.0, "window_secs": 10.0}},        // negative
		{"set-global-cap", map[string]any{"cap_cents": "5", "window_secs": 10.0, "z": 1}}, // unknown field
		{"propose-rate", map[string]any{"units_per_cent": "0"}},
		{"propose-rate", map[string]any{"units_per_cent": "010"}},
		{"propose-sweep", map[string]any{"amount": "-1"}},
		{"propose-rules-key", map[string]any{"pubkey": "abcd"}},
		{"propose-reserve", map[string]any{"address": "cosmos1qqqsyqcyq5rqwzqfpg9scrgwpugpzysnzs23v9"}}, // wrong prefix
		{"propose-reserve", map[string]any{"address": "nobody"}},
		{"update-pausers", map[string]any{}},                            // nothing to do
		{"update-pausers", map[string]any{"add": a1[:len(a1)-1] + "x"}}, // typo
		{"propose-me-id-policy", map[string]any{"require": true, "min_kyc": 6.0}},
		{"propose-me-id-policy", map[string]any{"require": "yes", "min_kyc": 1.0}},
		{"propose-delays", map[string]any{"delay_secs": 1.0}},
	}
	for _, c := range bad {
		a, _ := FindTreasuryAction(c.action)
		if got, err := a.Build(c.params, "tst"); err == nil {
			t.Errorf("%s %v was accepted: %s", c.action, c.params, got)
		}
	}
	if _, ok := FindTreasuryAction("drain"); ok {
		t.Error("an action outside the catalog was found")
	}
}

// One administrator may send only what makes the treasury safer or undoes a pending change.
func TestOnlySafetyActionsAreImmediate(t *testing.T) {
	want := map[string]bool{"pause": true, "set-global-cap": true, "cancel-global-cap": true, "cancel-rate": true, "cancel-rules-key": true,
		"cancel-delays": true, "cancel-reserve": true, "cancel-sweep": true, "cancel-me-id-policy": true}
	for _, a := range TreasuryActions() {
		if a.Immediate != want[a.Name] {
			t.Errorf("%s: Immediate = %v, want %v", a.Name, a.Immediate, want[a.Name])
		}
		if a.Label == "" || a.Description == "" || a.Timing == "" {
			t.Errorf("%s is missing its label, description or timing", a.Name)
		}
		if strings.Contains(a.Name, " ") {
			t.Errorf("%s: bad name", a.Name)
		}
	}
}
