package interop

import (
	"bytes"
	"context"
	"testing"

	wasmtypes "github.com/CosmWasm/wasmd/x/wasm/types"
	"github.com/btcsuite/btcd/btcutil/bech32"
	"github.com/cosmos/gogoproto/proto"
)

// MsgUpdateAdmin parses with wasmd's own type, says what was meant, and re-encodes to the same bytes.
func TestUpdateAdminAgainstOfficialTypes(t *testing.T) {
	setPrefix()
	c := client(t, "http://unused")
	contract, _ := bech32.EncodeFromBase256(prefix, bytes.Repeat([]byte{0x31}, 32))
	multisig, _ := bech32.EncodeFromBase256(prefix, bytes.Repeat([]byte{0x32}, 32))
	txBytes, err := c.BuildUpdateAdminTx(context.Background(), contract, multisig, accNum, seq)
	if err != nil {
		t.Fatal(err)
	}
	a := verifyEnvelope(t, txBytes, c)
	if want := "/" + proto.MessageName(&wasmtypes.MsgUpdateAdmin{}); a.TypeUrl != want || a.TypeUrl != "/cosmwasm.wasm.v1.MsgUpdateAdmin" {
		t.Fatalf("type url %s vs official %s", a.TypeUrl, want)
	}
	var m wasmtypes.MsgUpdateAdmin
	if err := m.Unmarshal(a.Value); err != nil {
		t.Fatal(err)
	}
	if m.Sender != c.Address() || m.NewAdmin != multisig || m.Contract != contract {
		t.Fatalf("%+v", m)
	}
	if err := m.ValidateBasic(); err != nil {
		t.Fatalf("official validation: %v", err)
	}
	if re, _ := m.Marshal(); !bytes.Equal(re, a.Value) {
		t.Fatal("MsgUpdateAdmin is not canonical")
	}
	// the builder refuses what would clear the admin
	if _, err := c.BuildUpdateAdminTx(context.Background(), contract, "", accNum, seq); err == nil {
		t.Fatal("an empty new admin must be refused")
	}
}
