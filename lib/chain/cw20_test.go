package chain

import (
	"strings"
	"testing"
)

func TestCw20Messages(t *testing.T) {
	got, err := Cw20TransferMsg("me1abc", "2500000")
	if err != nil || string(got) != `{"transfer":{"recipient":"me1abc","amount":"2500000"}}` {
		t.Fatalf("transfer: %s %v", got, err)
	}
	got, err = Cw20MintMsg("me1abc", "1")
	if err != nil || string(got) != `{"mint":{"recipient":"me1abc","amount":"1"}}` {
		t.Fatalf("mint: %s %v", got, err)
	}
	// The hook travels as base64 of the treasury's own deposit message.
	got, err = TreasuryTokenDepositMsg("me1treasury", "1000000", "don_1", "relief")
	want := `{"send":{"contract":"me1treasury","amount":"1000000","msg":"eyJkZXBvc2l0Ijp7ImRvbmF0aW9uX3JlZiI6ImRvbl8xIiwicHJvZ3JhbSI6InJlbGllZiJ9fQ=="}}`
	if err != nil || string(got) != want {
		t.Fatalf("send:\n got %s\nwant %s (%v)", got, want, err)
	}
}

func TestCw20MessagesRefuseBadInput(t *testing.T) {
	for name, f := range map[string]func() ([]byte, error){
		"no recipient": func() ([]byte, error) { return Cw20TransferMsg("", "1") },
		"zero":         func() ([]byte, error) { return Cw20TransferMsg("me1a", "0") },
		"negative":     func() ([]byte, error) { return Cw20TransferMsg("me1a", "-5") },
		"decimal":      func() ([]byte, error) { return Cw20MintMsg("me1a", "1.5") },
		"leading zero": func() ([]byte, error) { return Cw20MintMsg("me1a", "007") },
		"too big":      func() ([]byte, error) { return Cw20MintMsg("me1a", "340282366920938463463374607431768211456") },
		"no contract":  func() ([]byte, error) { return Cw20SendMsg("", "1", []byte(`{}`)) },
		"bad hook":     func() ([]byte, error) { return Cw20SendMsg("me1a", "1", []byte(`nope`)) },
		"no ref":       func() ([]byte, error) { return TreasuryTokenDepositMsg("me1a", "1", "", "relief") },
	} {
		if _, err := f(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := Cw20TransferMsg("me1a", strings.Repeat("9", 38)); err != nil {
		t.Errorf("the largest 38-digit amount fits in 128 bits: %v", err)
	}
}
