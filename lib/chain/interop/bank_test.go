package interop

import (
	"bytes"
	"context"
	"testing"

	"github.com/btcsuite/btcd/btcutil/bech32"
	sdk "github.com/cosmos/cosmos-sdk/types"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	"github.com/cosmos/gogoproto/proto"

	"glassbox/lib/chain"
)

func TestSendAgainstOfficialTypes(t *testing.T) {
	setPrefix()
	c := client(t, "http://unused")
	to, err := bech32.EncodeFromBase256(prefix, bytes.Repeat([]byte{0x17}, 20))
	if err != nil {
		t.Fatal(err)
	}
	for _, amount := range [][]chain.Coin{{{Denom: "uatom", Amount: "2500000"}}, {{Denom: "uaaa", Amount: "1"}, {Denom: "ubbb", Amount: "340282366920938463463374607431768211455"}}} {
		txBytes, err := c.BuildSendTx(context.Background(), to, amount, accNum, seq)
		if err != nil {
			t.Fatal(err)
		}
		a := verifyEnvelope(t, txBytes, c)
		if want := "/" + proto.MessageName(&banktypes.MsgSend{}); a.TypeUrl != want || a.TypeUrl != "/cosmos.bank.v1beta1.MsgSend" {
			t.Fatalf("type url %s vs official %s", a.TypeUrl, want)
		}
		var m banktypes.MsgSend
		if err := m.Unmarshal(a.Value); err != nil {
			t.Fatal(err)
		}
		if m.FromAddress != c.Address() || m.ToAddress != to || len(m.Amount) != len(amount) {
			t.Fatalf("MsgSend: %+v", m)
		}
		for i, f := range amount {
			if m.Amount[i].Denom != f.Denom || m.Amount[i].Amount.String() != f.Amount {
				t.Fatalf("coin %d: %v", i, m.Amount[i])
			}
		}
		if re, _ := m.Marshal(); !bytes.Equal(re, a.Value) {
			t.Fatal("MsgSend is not canonical")
		}
		if err := sdk.Coins(m.Amount).Validate(); err != nil {
			t.Fatalf("official coin validation: %v", err)
		}
	}
}
