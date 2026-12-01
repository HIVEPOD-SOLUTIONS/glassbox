package delegation

import (
	"crypto/ed25519"
	"testing"
	"time"
)

func i64(v int64) *int64 { return &v }

func TestPayoutTokenChecks(t *testing.T) {
	pub, priv := newKey()
	exp := time.Now().Add(24 * time.Hour)
	tok, err := Issue(priv, "did:key:z6MkAgent", Caps{Tools: []string{"treasury.pay"}, PerTxCents: 25000, PerPeriodCents: 500000, PeriodSecs: 604800}, exp)
	if err != nil {
		t.Fatal(err)
	}
	ok := Request{Tool: "treasury.pay", Now: time.Now(), AmountCents: i64(18000), PeriodTotalCents: i64(18000), ApprovalValid: true, RecipientVerified: true}
	if v := Authorize(pub, tok, ok); v.Err != nil || v.Agent != "did:key:z6MkAgent" {
		t.Fatalf("expected allow, got %+v", v)
	}
	cases := map[string]func(r *Request){
		"amount_cap":         func(r *Request) { r.AmountCents = i64(25001) },
		"period_cap":         func(r *Request) { r.PeriodTotalCents = i64(500001) },
		"approval_valid":     func(r *Request) { r.ApprovalValid = false },
		"recipient_verified": func(r *Request) { r.RecipientVerified = false },
		"expired":            func(r *Request) { r.Now = exp.Add(time.Second) },
		"no_matching_right":  func(r *Request) { r.Tool = "sms.send" },
	}
	for want, mutate := range cases {
		r := ok
		mutate(&r)
		if v := Authorize(pub, tok, r); v.Err == nil || v.FailedCheck != want {
			t.Errorf("%s: got %+v", want, v)
		}
	}
	// A token signed by another root key is rejected.
	other, _ := newKey()
	if v := Authorize(other, tok, ok); v.Err == nil || v.FailedCheck != "token_signature" {
		t.Errorf("foreign root accepted: %+v", v)
	}
	if v := Authorize(pub, []byte("garbage"), ok); v.Err == nil {
		t.Error("garbage token accepted")
	}
}

func TestNonMoneyToken(t *testing.T) {
	pub, priv := newKey()
	tok, err := Issue(priv, "did:key:z6MkIntake", Caps{Tools: []string{"sms.send", "application.read"}}, time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if v := Authorize(pub, tok, Request{Tool: "sms.send", Now: time.Now()}); v.Err != nil {
		t.Fatalf("sms.send: %+v", v)
	}
	if v := Authorize(pub, tok, Request{Tool: "treasury.pay", Now: time.Now(), ApprovalValid: true, RecipientVerified: true, AmountCents: i64(1), PeriodTotalCents: i64(1)}); v.Err == nil {
		t.Fatal("intake token must not be able to pay")
	}
}

// A token that names a treasury tool but carries no caps is not a money token, and a non-money
// token skips the amount cap, the approval check and the recipient check. It must never be issued.
func TestATreasuryToolAlwaysNeedsCaps(t *testing.T) {
	_, priv, _ := ed25519.GenerateKey(nil)
	exp := time.Now().Add(time.Hour)
	for _, caps := range []Caps{
		{Tools: []string{"treasury.pay"}},
		{Tools: []string{"treasury.pay"}, PerTxCents: 0, PerPeriodCents: 5000, PeriodSecs: 3600},
		{Tools: []string{"sms.send", "treasury.other"}},
	} {
		if _, err := Issue(priv, "did:key:z6Mk", caps, exp); err == nil {
			t.Errorf("a treasury tool without a per-payout cap was issued: %+v", caps)
		}
	}
	if _, err := Issue(priv, "did:key:z6Mk", Caps{Tools: []string{"treasury.pay"}, PerTxCents: 100, PerPeriodCents: 5000, PeriodSecs: 3600}, exp); err != nil {
		t.Errorf("a proper money token: %v", err)
	}
	if _, err := Issue(priv, "did:key:z6Mk", Caps{Tools: []string{"sms.send"}}, exp); err != nil {
		t.Errorf("a token that moves no money: %v", err)
	}
}
