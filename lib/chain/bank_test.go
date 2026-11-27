package chain_test

import (
	"context"
	"strings"
	"testing"

	"glassbox/lib/chain"
)

func TestSendAndBalance(t *testing.T) {
	n, c := setup(t)
	n.AddAccount(c.Address(), 9, 0)
	n.SetBalance(c.Address(), denom, "1000000")
	to := "tst1recipient"
	res, err := c.Send(context.Background(), to, []chain.Coin{{Denom: denom, Amount: "4000"}})
	if err != nil {
		t.Fatal(err)
	}
	if res.Hash == "" || len(res.Hash) != 64 {
		t.Fatalf("hash %q", res.Hash)
	}
	if p := n.Problems(); len(p) != 0 {
		t.Fatalf("node found problems: %v", p)
	}
	tx := n.Submitted()[0]
	if tx.Kind != "send" || tx.Sender != c.Address() || tx.To != to || len(tx.Amount) != 1 || tx.Amount[0].Amount != "4000" || tx.Sequence != 0 {
		t.Fatalf("decoded tx: %+v", tx)
	}
	if b, err := c.Balance(context.Background(), to, denom); err != nil || b.String() != "4000" {
		t.Fatalf("recipient balance %v %v", b, err)
	}
	if b, _ := c.Balance(context.Background(), c.Address(), denom); b.String() != "996000" {
		t.Fatalf("sender balance %v", b)
	}
	// the next send uses the next sequence
	if _, err := c.Send(context.Background(), to, []chain.Coin{{Denom: denom, Amount: "1"}}); err != nil {
		t.Fatal(err)
	}
	if n.Submitted()[1].Sequence != 1 {
		t.Fatal("sequence did not advance")
	}
}

func TestSendRefusesBadInput(t *testing.T) {
	n, c := setup(t)
	n.AddAccount(c.Address(), 9, 0)
	for name, tc := range map[string]struct {
		to  string
		amt []chain.Coin
		msg string
	}{
		"no recipient": {"", []chain.Coin{{Denom: denom, Amount: "1"}}, "recipient"},
		"no amount":    {"tst1x", nil, "amount"},
		"zero":         {"tst1x", []chain.Coin{{Denom: denom, Amount: "0"}}, "above zero"},
		"negative":     {"tst1x", []chain.Coin{{Denom: denom, Amount: "-5"}}, "integer"},
		"no denom":     {"tst1x", []chain.Coin{{Amount: "5"}}, "denom"},
	} {
		if _, err := c.Send(context.Background(), tc.to, tc.amt); err == nil || !strings.Contains(err.Error(), tc.msg) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if len(n.Submitted()) != 0 {
		t.Fatal("something was sent")
	}
}

func TestSendInsufficientFundsIsReported(t *testing.T) {
	n, c := setup(t)
	n.AddAccount(c.Address(), 9, 0)
	n.SetBalance(c.Address(), denom, "10")
	if _, err := c.Send(context.Background(), "tst1x", []chain.Coin{{Denom: denom, Amount: "11"}}); err == nil || !strings.Contains(err.Error(), "insufficient") {
		t.Fatalf("%v", err)
	}
}
