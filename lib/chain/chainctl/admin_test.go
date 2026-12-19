package chainctl

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"glassbox/lib/chain"
)

const (
	treasuryAddr = "tst1treasurycontract"
	anchorAddr   = "tst1anchorcontract"
)

func adminRig(t *testing.T) *rig {
	r := newRig(t)
	r.env["ME_TREASURY_CONTRACT"] = treasuryAddr
	r.env["ME_ANCHOR_CONTRACT"] = anchorAddr
	// A native treasury: its config has no cw20 field. A test of a token treasury installs its own answer.
	r.node.SetSmart(treasuryAddr, func([]byte) ([]byte, error) { return []byte(`{"denom":"` + r.env["ME_FEE_DENOM"] + `"}`), nil })
	return r
}

// otherAddr is a valid tst address that is not the rig's.
func otherAddr(t *testing.T, seed byte) string {
	t.Helper()
	k := bytes.Repeat([]byte{seed}, 32)
	s, err := chain.LocalSigner(k)
	if err != nil {
		t.Fatal(err)
	}
	a, err := chain.AddressFromPubKey("tst", s.PubKey())
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func TestAdminCommandsSendTheExactMessages(t *testing.T) {
	key := bytes.Repeat([]byte{5}, 32)
	keyHex := hex.EncodeToString(key)
	keyB64 := base64.StdEncoding.EncodeToString(key)
	a1, a2, a3 := otherAddr(t, 1), otherAddr(t, 2), otherAddr(t, 3)
	m := func(b []byte, err error) string {
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	cases := []struct {
		args     []string
		contract string
		want     string
	}{
		{[]string{"treasury", "pause"}, treasuryAddr, m(chain.TreasuryPauseMsg())},
		{[]string{"treasury", "unpause"}, treasuryAddr, m(chain.TreasuryUnpauseMsg())},
		{[]string{"treasury", "propose-rules-key", "--pubkey", keyHex}, treasuryAddr, m(chain.ProposeRulesKeyMsg(key))},
		{[]string{"treasury", "propose-rules-key", "--pubkey", keyB64}, treasuryAddr, m(chain.ProposeRulesKeyMsg(key))},
		{[]string{"treasury", "cancel-rules-key"}, treasuryAddr, m(chain.CancelRulesKeyMsg())},
		{[]string{"treasury", "apply-rules-key"}, treasuryAddr, m(chain.ApplyRulesKeyMsg())},
		{[]string{"treasury", "propose-sweep", "--amount", "1000000"}, treasuryAddr, m(chain.ProposeSweepMsg("1000000"))},
		{[]string{"treasury", "cancel-sweep"}, treasuryAddr, m(chain.CancelSweepMsg())},
		{[]string{"treasury", "execute-sweep"}, treasuryAddr, m(chain.ExecuteSweepMsg())},
		{[]string{"treasury", "propose-rate", "--units-per-cent", "10500"}, treasuryAddr, m(chain.ProposeRateMsg("10500"))},
		{[]string{"treasury", "apply-rate"}, treasuryAddr, m(chain.ApplyRateMsg())},
		{[]string{"treasury", "cancel-rate"}, treasuryAddr, m(chain.CancelRateMsg())},
		{[]string{"treasury", "set-global-cap", "--cap-cents", "60000", "--window-secs", "86400"}, treasuryAddr, m(chain.SetGlobalCapMsg(60000, 86400))},
		{[]string{"treasury", "propose-global-cap", "--cap-cents", "500000", "--window-secs", "172800"}, treasuryAddr, m(chain.ProposeGlobalCapMsg(500000, 172800))},
		{[]string{"treasury", "apply-global-cap"}, treasuryAddr, m(chain.ApplyGlobalCapMsg())},
		{[]string{"treasury", "cancel-global-cap"}, treasuryAddr, m(chain.CancelGlobalCapMsg())},
		{[]string{"treasury", "propose-admin", "--new-admin", a1}, treasuryAddr, m(chain.ProposeAdminMsg(a1))},
		{[]string{"treasury", "accept-admin"}, treasuryAddr, m(chain.AcceptAdminMsg())},
		{[]string{"anchor", "propose-admin", "--new-admin", a1}, anchorAddr, m(chain.ProposeAdminMsg(a1))},
		{[]string{"anchor", "accept-admin"}, anchorAddr, m(chain.AcceptAdminMsg())},
		{[]string{"anchor", "update-operators", "--add", a1 + "," + a2, "--remove", a3}, anchorAddr, m(chain.UpdateOperatorsMsg([]string{a1, a2}, []string{a3}))},
		{[]string{"anchor", "update-operators", "--add", a1, "--add", a2}, anchorAddr, m(chain.UpdateOperatorsMsg([]string{a1, a2}, nil))},
		{[]string{"anchor", "propose-log-key", "--pubkey", keyHex}, anchorAddr, m(chain.ProposeLogKeyMsg(key))},
		{[]string{"anchor", "apply-log-key"}, anchorAddr, m(chain.ApplyLogKeyMsg())},
		{[]string{"anchor", "cancel-log-key"}, anchorAddr, m(chain.CancelLogKeyMsg())},
		{[]string{"delegations", "update-admins", "--add", a1, "--remove", a2}, contract, m(chain.UpdateAdminsMsg([]string{a1}, []string{a2}))},
	}
	r := adminRig(t)
	for _, c := range cases {
		before := len(r.node.Submitted())
		out, errOut, err := r.run(c.args...)
		if err != nil {
			t.Fatalf("%v: %v %s", c.args, err, errOut)
		}
		txs := r.node.Submitted()
		if len(txs) != before+1 {
			t.Fatalf("%v: %d transactions sent", c.args, len(txs)-before)
		}
		tx := txs[len(txs)-1]
		if string(tx.Msg) != c.want || tx.Contract != c.contract || tx.Sender != r.addr || strings.TrimSpace(out) != tx.Hash {
			t.Errorf("%v:\n sent %s to %s from %s (out %q)\n want %s to %s", c.args, tx.Msg, tx.Contract, tx.Sender, out, c.want, c.contract)
		}
	}
	if len(r.node.Problems()) != 0 {
		t.Fatalf("the node found problems with the transactions: %v", r.node.Problems())
	}
}

func TestAdminCommandsRefuseBadInputWithoutSending(t *testing.T) {
	r := adminRig(t)
	a1 := otherAddr(t, 1)
	cases := map[string][]string{
		"no flags":                {"treasury", "propose-rules-key"},
		"short key":               {"treasury", "propose-rules-key", "--pubkey", "abcd"},
		"sweep without amount":    {"treasury", "propose-sweep"},
		"sweep zero":              {"treasury", "propose-sweep", "--amount", "0"},
		"sweep negative":          {"treasury", "propose-sweep", "--amount", "-1"},
		"rate decimal":            {"treasury", "propose-rate", "--units-per-cent", "1.5"},
		"cap without window":      {"treasury", "set-global-cap", "--cap-cents", "5"},
		"propose cap zero":        {"treasury", "propose-global-cap", "--cap-cents", "0", "--window-secs", "5"},
		"admin address missing":   {"treasury", "propose-admin"},
		"admin address wrong hrp": {"treasury", "propose-admin", "--new-admin", "cosmos1qqqsyqcyq5rqwzqfpg9scrgwpugpzysnzs23v9"},
		"admin not bech32":        {"treasury", "propose-admin", "--new-admin", "nobody"},
		"operators empty":         {"anchor", "update-operators"},
		"operator typo":           {"anchor", "update-operators", "--add", a1[:len(a1)-1] + "x"},
		"extra arg":               {"treasury", "pause", "now"},
		"unknown":                 {"treasury", "drain"},
		"unknown flag":            {"treasury", "pause", "--force"},
		"no subcommand":           {"anchor"},
	}
	for name, args := range cases {
		if _, _, err := r.run(args...); err == nil {
			t.Errorf("%s: accepted %v", name, args)
		}
	}
	if n := len(r.node.Submitted()); n != 0 {
		t.Fatalf("%d transactions were sent", n)
	}
}

func TestAdminCommandsNeedTheirContractAndKey(t *testing.T) {
	r := newRig(t) // no treasury or anchor contract in the environment
	for _, args := range [][]string{{"treasury", "pause"}, {"anchor", "apply-log-key"}} {
		_, _, err := r.run(args...)
		if err == nil || !strings.Contains(err.Error(), "_CONTRACT is required") {
			t.Errorf("%v: %v", args, err)
		}
	}
	r = adminRig(t)
	delete(r.env, "ME_ADMIN_KEY_HEX")
	if _, _, err := r.run("treasury", "pause"); err == nil {
		t.Fatal("pause was signed without an admin key")
	}
	// both a KMS key and a hex key set is refused, as for the other commands
	r = adminRig(t)
	r.env["ME_ADMIN_KMS_KEY"] = "alias/x"
	_, _, err := r.run("treasury", "pause")
	if err == nil || strings.Contains(err.Error(), adminKey) {
		t.Fatalf("both keys set: %v", err)
	}
	if len(r.node.Submitted()) != 0 {
		t.Fatal("sent")
	}
}

func TestAdminCommandFailureIsReported(t *testing.T) {
	r := adminRig(t)
	r.node.DeliverCode, r.node.DeliverLog = 5, "unauthorized: only the admin may do this"
	_, _, err := r.run("treasury", "unpause")
	if err == nil || !strings.Contains(err.Error(), "only the admin") {
		t.Fatalf("%v", err)
	}
	var ni *chain.NotIncludedError
	if errors.As(err, &ni) {
		t.Fatal("a failed transaction was reported as not included")
	}
}

func TestStatusIsReadOnlyAndNeedsNoKey(t *testing.T) {
	r := adminRig(t)
	delete(r.env, "ME_ADMIN_KEY_HEX")
	delete(r.env, "ME_FEE_AMOUNT")
	delete(r.env, "ME_GAS_LIMIT")
	r.node.SetSmart(treasuryAddr, func(q []byte) ([]byte, error) {
		switch string(q) {
		case `{"config":{}}`:
			return []byte(`{"admin":"tst1admin","paused":true,"pending_rate":null}`), nil
		case `{"global_spent":{}}`:
			return []byte(`{"spent_cents":5,"cap_cents":10,"window_secs":86400}`), nil
		case `{"balance":{}}`:
			return []byte(`{"denom":"utok","amount":"42"}`), nil
		}
		return nil, errors.New("unexpected query " + string(q))
	})
	out, errOut, err := r.run("treasury", "status")
	if err != nil {
		t.Fatal(err, errOut)
	}
	var got map[string]map[string]any
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, out)
	}
	if got["config"]["paused"] != true || got["config"]["admin"] != "tst1admin" || got["global_spent"]["spent_cents"] != float64(5) || got["balance"]["amount"] != "42" {
		t.Fatalf("status: %s", out)
	}
	if len(r.node.Submitted()) != 0 {
		t.Fatal("status sent a transaction")
	}
	// an instance that does not answer the query says so, and still sends nothing
	r.node.SetSmart(anchorAddr, func(q []byte) ([]byte, error) { return nil, errors.New("unknown variant `config`") })
	_, _, err = r.run("anchor", "status")
	if err == nil || !strings.Contains(err.Error(), "before admin controls") {
		t.Fatalf("%v", err)
	}
	if _, _, err := r.run("treasury", "status", "extra"); err == nil {
		t.Fatal("extra argument accepted")
	}
}

// ---- deploy.json: the optional admin fields ----

func TestDeployWithAdminControlsInstantiatesThem(t *testing.T) {
	r := newDRig(t)
	raw, _ := os.ReadFile(r.cfg)
	var cfg map[string]any
	json.Unmarshal(raw, &cfg)
	other := otherAddr(t, 9)
	cfg["treasury"].(map[string]any)["admin"] = r.addr
	cfg["treasury"].(map[string]any)["pausers"] = []string{other}
	cfg["treasury"].(map[string]any)["reserve"] = otherAddr(t, 8)
	cfg["treasury"].(map[string]any)["delay_secs"] = 86400
	cfg["treasury"].(map[string]any)["sweep_delay_secs"] = 604800
	cfg["treasury"].(map[string]any)["global_cap_cents"] = 120000
	cfg["treasury"].(map[string]any)["global_window_secs"] = 86400
	cfg["treasury"].(map[string]any)["max_rate_change_bps"] = 500
	cfg["anchor"].(map[string]any)["admin"] = r.addr
	cfg["anchor"].(map[string]any)["delay_secs"] = 3600
	b, _ := json.Marshal(cfg)
	p := filepath.Join(r.dir, "admin.json")
	os.WriteFile(p, b, 0o644)
	r.cfg = p
	if out, err := r.deploy("--expect-chain-id", dChain, "--yes"); err != nil {
		t.Fatal(err, out)
	}
	txs := r.node.Submitted()
	var tm, am map[string]any
	json.Unmarshal(txs[5].Msg, &tm)
	json.Unmarshal(txs[3].Msg, &am)
	for k, want := range map[string]any{"admin": r.addr, "delay_secs": 86400.0, "sweep_delay_secs": 604800.0, "global_cap_cents": 120000.0,
		"global_window_secs": 86400.0, "max_rate_change_bps": 500.0} {
		if tm[k] != want {
			t.Errorf("treasury %s = %v, want %v", k, tm[k], want)
		}
	}
	if ps, _ := tm["pausers"].([]any); len(ps) != 1 || ps[0] != other || tm["reserve"] == nil {
		t.Errorf("pausers/reserve: %s", txs[5].Msg)
	}
	if am["admin"] != r.addr || am["delay_secs"] != 3600.0 {
		t.Errorf("anchor init: %s", txs[3].Msg)
	}
	if p := r.node.Problems(); len(p) != 0 {
		t.Fatal(p)
	}
}

func TestDeployWithoutAdminControlsInstantiatesExactlyAsBefore(t *testing.T) {
	r := newDRig(t)
	if out, err := r.deploy("--expect-chain-id", dChain, "--yes"); err != nil {
		t.Fatal(err, out)
	}
	txs := r.node.Submitted()
	for _, i := range []int{3, 5} {
		var m map[string]any
		json.Unmarshal(txs[i].Msg, &m)
		for _, k := range []string{"admin", "pausers", "reserve", "delay_secs", "sweep_delay_secs", "global_cap_cents", "global_window_secs", "max_rate_change_bps"} {
			if _, ok := m[k]; ok {
				t.Errorf("tx %d carries %s although deploy.json did not set it: %s", i, k, txs[i].Msg)
			}
		}
	}
}

func TestDeployConfigValidatesAdminControls(t *testing.T) {
	r := newDRig(t)
	raw, _ := os.ReadFile(r.cfg)
	edit := func(f func(tr, an map[string]any)) string {
		var m map[string]any
		json.Unmarshal(raw, &m)
		f(m["treasury"].(map[string]any), m["anchor"].(map[string]any))
		b, _ := json.Marshal(m)
		p := filepath.Join(r.dir, "edited.json")
		os.WriteFile(p, b, 0o644)
		return p
	}
	good := r.addr
	cases := map[string]func(tr, an map[string]any){
		"pausers without admin":    func(tr, an map[string]any) { tr["pausers"] = []string{good} },
		"cap without window":       func(tr, an map[string]any) { tr["admin"] = good; tr["global_cap_cents"] = 5 },
		"window without cap":       func(tr, an map[string]any) { tr["admin"] = good; tr["global_window_secs"] = 5 },
		"reserve without admin":    func(tr, an map[string]any) { tr["reserve"] = good },
		"delay without admin":      func(tr, an map[string]any) { tr["delay_secs"] = 5 },
		"rate bound without admin": func(tr, an map[string]any) { tr["max_rate_change_bps"] = 5 },
		"bad treasury admin":       func(tr, an map[string]any) { tr["admin"] = "nobody" },
		"wrong-prefix reserve": func(tr, an map[string]any) {
			tr["admin"] = good
			tr["reserve"] = "cosmos1qypqxpq9qcrsszg2pvxq6rs0zqg3yyc5lzv7xu"
		},
		"bad pauser":                 func(tr, an map[string]any) { tr["admin"] = good; tr["pausers"] = []string{"x"} },
		"bad anchor admin":           func(tr, an map[string]any) { an["admin"] = "nope" },
		"anchor delay without admin": func(tr, an map[string]any) { an["delay_secs"] = 5 },
	}
	for name, f := range cases {
		if _, err := LoadDeployConfig(edit(f), "tst"); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	// a cap-only treasury without an admin is valid: a fixed treasury-wide cap
	if _, err := LoadDeployConfig(edit(func(tr, an map[string]any) { tr["global_cap_cents"] = 5; tr["global_window_secs"] = 86400 }), "tst"); err != nil {
		t.Errorf("fixed cap without admin refused: %v", err)
	}
}

// A deposit carries its money as funds on the transaction; the message names the donation and program.
func TestTreasuryDepositSendsFundsWithTheMessage(t *testing.T) {
	r := adminRig(t)
	want, err := chain.TreasuryDepositMsg("don_42", "emergency-rent")
	if err != nil {
		t.Fatal(err)
	}
	out, errOut, err := r.run("treasury", "deposit", "--amount", "5000000", "--donation-ref", "don_42", "--program", "emergency-rent")
	if err != nil {
		t.Fatalf("%v %s", err, errOut)
	}
	txs := r.node.Submitted()
	if len(txs) != 1 {
		t.Fatalf("%d transactions sent", len(txs))
	}
	tx := txs[0]
	if string(tx.Msg) != string(want) || tx.Contract != treasuryAddr || strings.TrimSpace(out) != tx.Hash {
		t.Fatalf("sent %s to %s (out %q), want %s to %s", tx.Msg, tx.Contract, out, want, treasuryAddr)
	}
	if len(tx.Funds) != 1 || tx.Funds[0].Amount != "5000000" || tx.Funds[0].Denom != r.env["ME_FEE_DENOM"] {
		t.Fatalf("funds = %+v, want 5000000 %s", tx.Funds, r.env["ME_FEE_DENOM"])
	}
	if len(r.node.Problems()) != 0 {
		t.Fatal(r.node.Problems())
	}
}

// A treasury that holds a bank-denom stablecoin (not the fee coin) is sent that coin as funds, and the fee is still paid in the fee coin.
func TestTreasuryDepositToANativeStablecoinTreasuryUsesThatDenom(t *testing.T) {
	r := adminRig(t)
	r.node.SetSmart(treasuryAddr, func([]byte) ([]byte, error) { return []byte(`{"denom":"uusd"}`), nil })
	if out, errOut, err := r.run("treasury", "deposit", "--amount", "2500000", "--donation-ref", "don_8", "--program", "relief"); err != nil {
		t.Fatalf("%v %s %s", err, errOut, out)
	}
	txs := r.node.Submitted()
	if len(txs) != 1 || txs[0].Contract != treasuryAddr || len(txs[0].Funds) != 1 || txs[0].Funds[0].Denom != "uusd" || txs[0].Funds[0].Amount != "2500000" {
		t.Fatalf("sent %+v", txs)
	}
}

// A treasury that holds a token is deposited into with the token's Send: the transaction goes to the token
// contract, carries no funds, and the hook is the treasury's own deposit message.
func TestTreasuryDepositToATokenTreasuryUsesTheTokensSend(t *testing.T) {
	r := adminRig(t)
	const token = "tst1stablecoincontract"
	r.node.SetSmart(treasuryAddr, func([]byte) ([]byte, error) {
		return []byte(`{"denom":"tUSD","cw20":"` + token + `"}`), nil
	})
	want, err := chain.TreasuryTokenDepositMsg(treasuryAddr, "2500000", "don_7", "relief")
	if err != nil {
		t.Fatal(err)
	}
	out, errOut, err := r.run("treasury", "deposit", "--amount", "2500000", "--donation-ref", "don_7", "--program", "relief")
	if err != nil {
		t.Fatalf("%v %s", err, errOut)
	}
	txs := r.node.Submitted()
	if len(txs) != 1 {
		t.Fatalf("%d transactions sent", len(txs))
	}
	tx := txs[0]
	if tx.Contract != token || string(tx.Msg) != string(want) || len(tx.Funds) != 0 || strings.TrimSpace(out) != tx.Hash {
		t.Fatalf("sent %s to %s with funds %+v (out %q), want %s to %s with none", tx.Msg, tx.Contract, tx.Funds, out, want, token)
	}
}

func TestTreasuryDepositRefusesBadInputWithoutSending(t *testing.T) {
	r := adminRig(t)
	for name, args := range map[string][]string{
		"no amount":  {"treasury", "deposit", "--donation-ref", "d", "--program", "p"},
		"zero":       {"treasury", "deposit", "--amount", "0", "--donation-ref", "d", "--program", "p"},
		"negative":   {"treasury", "deposit", "--amount", "-5", "--donation-ref", "d", "--program", "p"},
		"decimal":    {"treasury", "deposit", "--amount", "1.5", "--donation-ref", "d", "--program", "p"},
		"leading 0":  {"treasury", "deposit", "--amount", "05", "--donation-ref", "d", "--program", "p"},
		"no ref":     {"treasury", "deposit", "--amount", "5", "--program", "p"},
		"no program": {"treasury", "deposit", "--amount", "5", "--donation-ref", "d"},
		"extra arg":  {"treasury", "deposit", "--amount", "5", "--donation-ref", "d", "--program", "p", "now"},
	} {
		if _, _, err := r.run(args...); err == nil {
			t.Errorf("%s: accepted %v", name, args)
		}
	}
	if n := len(r.node.Submitted()); n != 0 {
		t.Fatalf("%d transactions were sent", n)
	}
}
