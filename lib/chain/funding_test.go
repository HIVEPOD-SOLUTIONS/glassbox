package chain_test

import (
	"context"
	"errors"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"glassbox/lib/chain"
	"glassbox/lib/kms/kmstest"
)

func other(t *testing.T, seed byte) string {
	t.Helper()
	key := make([]byte, 32)
	key[31], key[0] = seed, 1
	s, err := chain.LocalSigner(key)
	if err != nil {
		t.Fatal(err)
	}
	a, _ := chain.AddressFromPubKey(prefix, s.PubKey())
	return a
}

func fundingEnv(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func TestFundingPolicyFromEnv(t *testing.T) {
	gw, extra := other(t, 1), other(t, 2)
	good := map[string]string{"FUND_MIN_UMEC": "100", "FUND_TOPUP_UMEC": "500", "FUND_DAILY_BUDGET_UMEC": "1000", "FUND_FUNDER_RESERVE_UMEC": "0", "FUND_ADDRESSES": extra + ", " + gw + ",,"}
	p, err := chain.FundingPolicyFromEnv(fundingEnv(good), denom, prefix, gw)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Allowed) != 2 || p.Allowed[0] != gw || p.Allowed[1] != extra || p.Reserve.Sign() != 0 || !p.IsAllowed(extra) || p.IsAllowed(other(t, 3)) {
		t.Fatalf("policy: %+v", p)
	}
	for _, name := range []string{"FUND_MIN_UMEC", "FUND_TOPUP_UMEC", "FUND_DAILY_BUDGET_UMEC", "FUND_FUNDER_RESERVE_UMEC"} {
		m := map[string]string{}
		for k, v := range good {
			m[k] = v
		}
		delete(m, name)
		if _, err := chain.FundingPolicyFromEnv(fundingEnv(m), denom, prefix, gw); err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("missing %s: %v", name, err)
		}
		m[name] = "-1"
		if _, err := chain.FundingPolicyFromEnv(fundingEnv(m), denom, prefix, gw); err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("bad %s: %v", name, err)
		}
	}
	m := map[string]string{"FUND_MIN_UMEC": "1", "FUND_TOPUP_UMEC": "2000", "FUND_DAILY_BUDGET_UMEC": "1000", "FUND_FUNDER_RESERVE_UMEC": "0"}
	if _, err := chain.FundingPolicyFromEnv(fundingEnv(m), denom, prefix, gw); err == nil || !strings.Contains(err.Error(), "FUND_TOPUP_UMEC") {
		t.Errorf("topup above budget: %v", err)
	}
	good["FUND_ADDRESSES"] = "cosmos1notmyprefix"
	if _, err := chain.FundingPolicyFromEnv(fundingEnv(good), denom, prefix, gw); err == nil || !strings.Contains(err.Error(), "FUND_ADDRESSES") {
		t.Errorf("bad address: %v", err)
	}
}

type fakeBank struct {
	addr string
	bal  map[string]*big.Int
	fee  string
	sent []string
	fail error
}

func (f *fakeBank) Address() string { return f.addr }
func (f *fakeBank) Fee() chain.Coin { return chain.Coin{Denom: denom, Amount: f.fee} }
func (f *fakeBank) Balance(_ context.Context, a, _ string) (*big.Int, error) {
	if b, ok := f.bal[a]; ok {
		return new(big.Int).Set(b), nil
	}
	return new(big.Int), nil
}
func (f *fakeBank) Send(_ context.Context, to string, amt []chain.Coin) (*chain.TxResult, error) {
	if f.fail != nil {
		return nil, f.fail
	}
	n, _ := new(big.Int).SetString(amt[0].Amount, 10)
	f.bal[f.addr] = new(big.Int).Sub(f.bal[f.addr], n)
	cur := f.bal[to]
	if cur == nil {
		cur = new(big.Int)
	}
	f.bal[to] = new(big.Int).Add(cur, n)
	f.sent = append(f.sent, to+":"+amt[0].Amount)
	return &chain.TxResult{Hash: strings.Repeat("AB", 32)}, nil
}

func newFunder(t *testing.T, dir string, funderBal int64, now *time.Time) (*chain.Funder, *fakeBank, string) {
	gw := other(t, 1)
	l, err := chain.OpenLedger(dir)
	if err != nil {
		t.Fatal(err)
	}
	fb := &fakeBank{addr: other(t, 9), bal: map[string]*big.Int{}, fee: "10"}
	fb.bal[fb.addr] = big.NewInt(funderBal)
	return &chain.Funder{Client: fb, Ledger: l, Now: func() time.Time { return *now },
		Policy: chain.FundingPolicy{Denom: denom, Min: big.NewInt(100), TopUp: big.NewInt(500), DailyBudget: big.NewInt(1200), Reserve: big.NewInt(300), Allowed: []string{gw}}}, fb, gw
}

func TestFunderRules(t *testing.T) {
	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	dir := t.TempDir()
	f, fb, gw := newFunder(t, dir, 5000, &now)
	ctx := context.Background()

	// not on the allowlist: refused before anything is read or signed
	if _, err := f.Fund(ctx, other(t, 5), big.NewInt(1)); !errors.Is(err, chain.ErrNotAllowlisted) || len(fb.sent) != 0 {
		t.Fatalf("%v", err)
	}
	// a healthy target needs nothing
	fb.bal[gw] = big.NewInt(100)
	if p, err := f.PlanTopUp(ctx, gw, new(big.Int)); err != nil || p.Send || p.Err != nil {
		t.Fatalf("plan: %+v %v", p, err)
	}
	fb.bal[gw] = big.NewInt(99)
	p, err := f.PlanTopUp(ctx, gw, new(big.Int))
	if err != nil || !p.Send || p.Amount.Int64() != 500 {
		t.Fatalf("plan: %+v %v", p, err)
	}
	if _, err := f.Fund(ctx, gw, p.Amount); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Fund(ctx, gw, p.Amount); err != nil { // 1000 of 1200
		t.Fatal(err)
	}
	// the budget: 1000 used, another 500 would be 1500 > 1200
	if _, err := f.Fund(ctx, gw, big.NewInt(500)); !errors.Is(err, chain.ErrBudgetExceeded) {
		t.Fatalf("budget: %v", err)
	}
	// and it survives a restart: a new Funder over the same directory sees it
	f2, _, _ := newFunder(t, dir, 5000, &now)
	if used, _ := f2.Ledger.Used(now); used.Int64() != 1000 {
		t.Fatalf("used after restart: %v", used)
	}
	fb.bal[gw] = big.NewInt(0)
	if p, _ := f2.PlanTopUp(ctx, gw, new(big.Int)); p.Send || !errors.Is(p.Err, chain.ErrBudgetExceeded) {
		t.Fatalf("plan after restart: %+v", p)
	}
	// 24 hours later it is free again
	now = now.Add(24*time.Hour + time.Second)
	if used, _ := f2.Ledger.Used(now); used.Sign() != 0 {
		t.Fatalf("used a day later: %v", used)
	}
}

func TestFunderReserveCountsFee(t *testing.T) {
	now := time.Now()
	f, fb, gw := newFunder(t, t.TempDir(), 809, &now) // 500 + fee 10 + reserve 300 = 810
	if _, err := f.Fund(context.Background(), gw, big.NewInt(500)); !errors.Is(err, chain.ErrReserveBreached) || len(fb.sent) != 0 {
		t.Fatalf("%v", err)
	}
	fb.bal[fb.addr] = big.NewInt(810)
	if _, err := f.Fund(context.Background(), gw, big.NewInt(500)); err != nil {
		t.Fatal(err)
	}
}

func TestFunderFailedSendDoesNotSpendBudget(t *testing.T) {
	for name, err := range map[string]error{
		"never left (account unreadable)": &chain.NotSentError{Err: errors.New("account does not exist")},
		"refused for a fee":               &chain.TxFailedError{Rejected: true, Code: 13, Codespace: "sdk", Log: "insufficient fee"},
		"refused for a signature":         &chain.TxFailedError{Rejected: true, Code: 4, Codespace: "sdk", Log: "signature verification failed"},
	} {
		t.Run(name, func(t *testing.T) {
			now := time.Now()
			f, fb, gw := newFunder(t, t.TempDir(), 5000, &now)
			fb.fail = err
			if _, e := f.Fund(context.Background(), gw, big.NewInt(500)); e == nil {
				t.Fatal("expected an error")
			}
			if used, _ := f.Ledger.Used(now); used.Sign() != 0 {
				t.Fatalf("a send that never reached the chain was counted: %v", used)
			}
		})
	}
}

// An error with no hash does not prove the node never took the transaction. Each ambiguous error
// stays counted, so a run of them cannot spend past the budget by each looking like nothing happened.
func TestFunderAmbiguousErrorsStayCountedAgainstTheBudget(t *testing.T) {
	for name, err := range map[string]error{
		"a timeout or dropped connection": errors.New("broadcast: context deadline exceeded"),
		"already in the node's cache":     &chain.TxFailedError{Rejected: true, Code: 19, Codespace: "sdk", Log: "tx already exists in cache"},
		"a sequence mismatch":             &chain.TxFailedError{Rejected: true, Code: 32, Codespace: "sdk", Log: "account sequence mismatch"},
	} {
		t.Run(name, func(t *testing.T) {
			now := time.Now()
			f, fb, gw := newFunder(t, t.TempDir(), 5000, &now) // budget 1200, 500 per send
			fb.fail = err
			for i := 0; i < 2; i++ {
				if _, e := f.Fund(context.Background(), gw, big.NewInt(500)); e == nil {
					t.Fatal("expected an error")
				}
			}
			if used, _ := f.Ledger.Used(now); used.Int64() != 1000 {
				t.Fatalf("two ambiguous errors must stay counted (1000), used %v", used)
			}
			if _, e := f.Fund(context.Background(), gw, big.NewInt(500)); !errors.Is(e, chain.ErrBudgetExceeded) {
				t.Fatalf("the third send would pass the budget and must be refused: %v", e)
			}
		})
	}
}

func TestLedgerDamagedFileRefusesToSend(t *testing.T) {
	now := time.Now()
	dir := t.TempDir()
	f, fb, gw := newFunder(t, dir, 5000, &now)
	if err := os.WriteFile(filepath.Join(dir, chain.LedgerFile), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Fund(context.Background(), gw, big.NewInt(1)); err == nil || !strings.Contains(err.Error(), "unreadable") || len(fb.sent) != 0 {
		t.Fatalf("%v", err)
	}
}

func TestGatewayAddressFromEnv(t *testing.T) {
	key := "c9afa9d845ba75166b5c215767b1d6934e50c3db36e89b127b8a622b120f6721"
	s, _ := chain.LocalSigner(mustHex(key))
	derived, _ := chain.AddressFromPubKey(prefix, s.PubKey())
	ctx := context.Background()
	got, err := chain.GatewayAddressFromEnv(ctx, fundingEnv(map[string]string{"ME_AGENT_KEY_HEX": key}), prefix, nil)
	if err != nil || got != derived {
		t.Fatalf("%v %v", got, err)
	}
	got, err = chain.GatewayAddressFromEnv(ctx, fundingEnv(map[string]string{"ME_GATEWAY_ADDRESS": derived}), prefix, nil)
	if err != nil || got != derived {
		t.Fatalf("%v %v", got, err)
	}
	if _, err := chain.GatewayAddressFromEnv(ctx, fundingEnv(map[string]string{"ME_GATEWAY_ADDRESS": other(t, 4), "ME_AGENT_KEY_HEX": key}), prefix, nil); err == nil || strings.Contains(err.Error(), key) {
		t.Fatalf("a disagreeing address and key must be refused without echoing the key: %v", err)
	}
	if _, err := chain.GatewayAddressFromEnv(ctx, fundingEnv(nil), prefix, nil); err == nil || !strings.Contains(err.Error(), "ME_GATEWAY_ADDRESS") {
		t.Fatalf("%v", err)
	}
	if _, err := chain.GatewayAddressFromEnv(ctx, fundingEnv(map[string]string{"ME_GATEWAY_ADDRESS": "cosmos1abc"}), prefix, nil); err == nil {
		t.Fatal("wrong prefix accepted")
	}
}

func mustHex(s string) []byte {
	b := make([]byte, len(s)/2)
	for i := range b {
		var v byte
		for _, c := range s[2*i : 2*i+2] {
			v <<= 4
			switch {
			case c >= '0' && c <= '9':
				v |= byte(c - '0')
			default:
				v |= byte(c-'a') + 10
			}
		}
		b[i] = v
	}
	return b
}

// The gateway's address is derived from its KMS public key without a single Sign call.
func TestGatewayAddressFromKMSNeedsNoSign(t *testing.T) {
	f := kmstest.New()
	pub := f.AddSecp256k1("agent-key")
	want, _ := chain.AddressFromPubKey(prefix, pub)
	got, err := chain.GatewayAddressFromEnv(context.Background(), fundingEnv(map[string]string{"ME_AGENT_KMS_KEY": "agent-key", "GLASSBOX_KEY_PROVIDER": "aws-kms"}), prefix, f)
	if err != nil || got != want {
		t.Fatalf("%v %v", got, err)
	}
	if f.Calls("Sign") != 0 || f.Calls("GetPublicKey") != 1 {
		t.Fatalf("sign=%d getpublickey=%d", f.Calls("Sign"), f.Calls("GetPublicKey"))
	}
	// with KMS selected, a private key variable is refused (the existing one-source-of-truth rule)
	if _, err := chain.GatewayAddressFromEnv(context.Background(), fundingEnv(map[string]string{"ME_AGENT_KMS_KEY": "agent-key", "ME_AGENT_KEY_HEX": "00", "GLASSBOX_KEY_PROVIDER": "aws-kms"}), prefix, f); err == nil {
		t.Fatal("both sources accepted")
	}
}
