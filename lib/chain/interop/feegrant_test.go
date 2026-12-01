package interop

import (
	"bytes"
	"context"
	"testing"
	"time"

	"cosmossdk.io/x/feegrant"
	"github.com/btcsuite/btcd/btcutil/bech32"
	"github.com/cosmos/gogoproto/proto"

	"glassbox/lib/chain"
)

// The grant and revoke messages parse with the official feegrant types, say what was meant and
// re-encode to the same bytes (a node refuses a TxRaw that does not).
func TestFeeGrantAgainstOfficialTypes(t *testing.T) {
	setPrefix()
	c := client(t, "http://unused")
	to, err := bech32.EncodeFromBase256(prefix, bytes.Repeat([]byte{0x29}, 20))
	if err != nil {
		t.Fatal(err)
	}
	expires := time.Now().Add(48 * time.Hour).Truncate(time.Second)
	limit := chain.Coin{Denom: "uatom", Amount: "5000000"}
	txBytes, err := c.BuildGrantFeeTx(context.Background(), to, limit, expires, accNum, seq)
	if err != nil {
		t.Fatal(err)
	}
	a := verifyEnvelope(t, txBytes, c)
	if want := "/" + proto.MessageName(&feegrant.MsgGrantAllowance{}); a.TypeUrl != want {
		t.Fatalf("type url %s vs official %s", a.TypeUrl, want)
	}
	var m feegrant.MsgGrantAllowance
	if err := m.Unmarshal(a.Value); err != nil {
		t.Fatal(err)
	}
	if m.Granter != c.Address() || m.Grantee != to {
		t.Fatalf("%+v", m)
	}
	if want := "/" + proto.MessageName(&feegrant.BasicAllowance{}); m.Allowance.TypeUrl != want {
		t.Fatalf("allowance type %s vs official %s", m.Allowance.TypeUrl, want)
	}
	var al feegrant.BasicAllowance
	if err := al.Unmarshal(m.Allowance.Value); err != nil {
		t.Fatal(err)
	}
	if len(al.SpendLimit) != 1 || al.SpendLimit[0].Denom != "uatom" || al.SpendLimit[0].Amount.String() != "5000000" {
		t.Fatalf("spend limit %v", al.SpendLimit)
	}
	if al.Expiration == nil || !al.Expiration.Equal(expires) {
		t.Fatalf("expiration %v want %v", al.Expiration, expires)
	}
	if err := al.ValidateBasic(); err != nil {
		t.Fatalf("official validation: %v", err)
	}
	if re, _ := m.Marshal(); !bytes.Equal(re, a.Value) {
		t.Fatal("MsgGrantAllowance is not canonical")
	}
}

func TestFeeRevokeAgainstOfficialTypes(t *testing.T) {
	setPrefix()
	// revoke has no builder that returns bytes without sending, so the message is checked through
	// the grant's sibling encoder via the exported test hook
	c := client(t, "http://unused")
	to, _ := bech32.EncodeFromBase256(prefix, bytes.Repeat([]byte{0x29}, 20))
	b := chain.EncodeRevokeFeeForTest(c.Address(), to)
	var m feegrant.MsgRevokeAllowance
	if err := m.Unmarshal(b); err != nil {
		t.Fatal(err)
	}
	if m.Granter != c.Address() || m.Grantee != to {
		t.Fatalf("%+v", m)
	}
	if re, _ := m.Marshal(); !bytes.Equal(re, b) {
		t.Fatal("MsgRevokeAllowance is not canonical")
	}
	if chain.RevokeFeeTypeURLForTest != "/"+proto.MessageName(&feegrant.MsgRevokeAllowance{}) {
		t.Fatalf("type url %s", chain.RevokeFeeTypeURLForTest)
	}
}
