// Package interop checks the hand-rolled protobuf in glassbox/lib/chain against the OFFICIAL
// Cosmos SDK and wasmd types. It lives in its own Go module so the main modules do not depend on
// cosmos-sdk. Run with: cd lib/chain/interop && GOWORK=off go test ./...
package interop

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"cosmossdk.io/x/feegrant"
	cosmossigning "cosmossdk.io/x/tx/signing"
	wasmtypes "github.com/CosmWasm/wasmd/x/wasm/types"
	"github.com/btcsuite/btcd/btcutil/bech32"
	"github.com/cosmos/cosmos-sdk/codec"
	"github.com/cosmos/cosmos-sdk/codec/address"
	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	cryptocodec "github.com/cosmos/cosmos-sdk/crypto/codec"
	"github.com/cosmos/cosmos-sdk/crypto/keys/secp256k1"
	sdk "github.com/cosmos/cosmos-sdk/types"
	sdktx "github.com/cosmos/cosmos-sdk/types/tx"
	"github.com/cosmos/cosmos-sdk/types/tx/signing"
	authtx "github.com/cosmos/cosmos-sdk/x/auth/tx"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	"github.com/cosmos/gogoproto/proto"

	"glassbox/lib/chain"
)

const (
	chainID = "interop-chain-7"
	prefix  = "wasm"
	denom   = "uatom"
	gasLim  = uint64(420000)
	accNum  = uint64(98765)
	seq     = uint64(321)
)

var key = func() []byte {
	b, _ := hex.DecodeString("0f2a1b3c4d5e6f708192a3b4c5d6e7f8091a2b3c4d5e6f708192a3b4c5d6e7f8")
	return b
}()

func client(t *testing.T, restURL string) *chain.Client {
	t.Helper()
	c, err := chain.NewClient(chain.Config{RESTURL: restURL, ChainID: chainID, Bech32Prefix: prefix, FeeDenom: denom, FeeAmount: "12345",
		GasLimit: gasLim, PrivateKey: key, PollInterval: 5 * time.Millisecond, PollTimeout: 2 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func contractAddr(t *testing.T) string {
	a, err := bech32.EncodeFromBase256(prefix, bytes.Repeat([]byte{0x42}, 32))
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// verifyOfficially decodes txBytes with the SDK's own decoder and checks every property.
func verifyOfficially(t *testing.T, txBytes []byte, wantMsg []byte, wantFunds []chain.Coin, c *chain.Client, contract string) {
	t.Helper()

	// 1. The SDK's TxRaw / TxBody / AuthInfo / SignDoc unmarshal cleanly and re-marshal to the very
	//    same bytes (a node rejects TxRaw that is not canonical, ADR-027).
	var raw sdktx.TxRaw
	if err := raw.Unmarshal(txBytes); err != nil {
		t.Fatalf("TxRaw: %v", err)
	}
	if re, _ := raw.Marshal(); !bytes.Equal(re, txBytes) {
		t.Fatal("TxRaw does not re-marshal to the same bytes")
	}
	var body sdktx.TxBody
	if err := body.Unmarshal(raw.BodyBytes); err != nil {
		t.Fatalf("TxBody: %v", err)
	}
	if re, _ := body.Marshal(); !bytes.Equal(re, raw.BodyBytes) {
		t.Fatal("TxBody is not canonical")
	}
	var auth sdktx.AuthInfo
	if err := auth.Unmarshal(raw.AuthInfoBytes); err != nil {
		t.Fatalf("AuthInfo: %v", err)
	}
	if re, _ := auth.Marshal(); !bytes.Equal(re, raw.AuthInfoBytes) {
		t.Fatal("AuthInfo is not canonical")
	}

	// 2. The Any unpacks to wasmd's MsgExecuteContract with the right fields.
	if len(body.Messages) != 1 || body.Messages[0].TypeUrl != "/cosmwasm.wasm.v1.MsgExecuteContract" {
		t.Fatalf("messages: %+v", body.Messages)
	}
	if want := "/" + proto.MessageName(&wasmtypes.MsgExecuteContract{}); body.Messages[0].TypeUrl != want {
		t.Fatalf("type url %s vs official %s", body.Messages[0].TypeUrl, want)
	}
	var msg wasmtypes.MsgExecuteContract
	if err := msg.Unmarshal(body.Messages[0].Value); err != nil {
		t.Fatalf("MsgExecuteContract: %v", err)
	}
	if msg.Sender != c.Address() || msg.Contract != contract || !bytes.Equal(msg.Msg, wantMsg) {
		t.Fatalf("msg fields: sender=%s contract=%s msg=%s", msg.Sender, msg.Contract, msg.Msg)
	}
	if len(msg.Funds) != len(wantFunds) {
		t.Fatalf("funds: %v", msg.Funds)
	}
	for i, f := range wantFunds {
		if msg.Funds[i].Denom != f.Denom || msg.Funds[i].Amount.String() != f.Amount {
			t.Fatalf("fund %d: %v", i, msg.Funds[i])
		}
	}
	if err := msg.ValidateBasic(); err != nil {
		t.Fatalf("official ValidateBasic: %v", err)
	}

	// 3. Fee, gas, signer info and mode.
	if len(auth.SignerInfos) != 1 {
		t.Fatalf("signer infos: %d", len(auth.SignerInfos))
	}
	si := auth.SignerInfos[0]
	if si.Sequence != seq || si.ModeInfo.GetSingle() == nil || si.ModeInfo.GetSingle().Mode != signing.SignMode_SIGN_MODE_DIRECT {
		t.Fatalf("signer info: %+v", si)
	}
	if auth.Fee.GasLimit != gasLim || len(auth.Fee.Amount) != 1 || auth.Fee.Amount[0].Denom != denom || auth.Fee.Amount[0].Amount.String() != "12345" {
		t.Fatalf("fee: %+v", auth.Fee)
	}
	if si.PublicKey.TypeUrl != "/"+proto.MessageName(&secp256k1.PubKey{}) {
		t.Fatalf("pubkey type url %s", si.PublicKey.TypeUrl)
	}
	var pk secp256k1.PubKey
	if err := pk.Unmarshal(si.PublicKey.Value); err != nil {
		t.Fatalf("PubKey: %v", err)
	}

	// 4. The SDK derives the same address from the public key, and from the private key.
	addr, err := bech32.EncodeFromBase256(prefix, pk.Address())
	if err != nil || addr != c.Address() {
		t.Fatalf("official address %s (%v) vs client %s", addr, err, c.Address())
	}
	priv := &secp256k1.PrivKey{Key: key}
	if !priv.PubKey().Equals(&pk) {
		t.Fatal("tx public key is not the configured key's public key")
	}

	// 5. The SDK's secp256k1 verifies the signature over the official SignDoc bytes.
	sd, err := (&sdktx.SignDoc{BodyBytes: raw.BodyBytes, AuthInfoBytes: raw.AuthInfoBytes, ChainId: chainID, AccountNumber: accNum}).Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if len(raw.Signatures) != 1 || !pk.VerifySignature(sd, raw.Signatures[0]) {
		t.Fatal("official secp256k1 does not verify the signature")
	}
	// Wrong chain id / account number must NOT verify (the check is not vacuous).
	for _, bad := range []*sdktx.SignDoc{
		{BodyBytes: raw.BodyBytes, AuthInfoBytes: raw.AuthInfoBytes, ChainId: chainID + "x", AccountNumber: accNum},
		{BodyBytes: raw.BodyBytes, AuthInfoBytes: raw.AuthInfoBytes, ChainId: chainID, AccountNumber: accNum + 1},
	} {
		b, _ := bad.Marshal()
		if pk.VerifySignature(b, raw.Signatures[0]) {
			t.Fatal("signature verifies over a different SignDoc")
		}
	}

	// 6. The SDK's default tx decoder (what a node runs, including the canonical-TxRaw check) accepts it.
	registry, err := codectypes.NewInterfaceRegistryWithOptions(codectypes.InterfaceRegistryOptions{
		ProtoFiles: proto.HybridResolver,
		SigningOptions: cosmossigning.Options{
			AddressCodec:          address.NewBech32Codec(prefix),
			ValidatorAddressCodec: address.NewBech32Codec(prefix + "valoper"),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	cryptocodec.RegisterInterfaces(registry)
	wasmtypes.RegisterInterfaces(registry)
	decoded, err := authtx.DefaultTxDecoder(codec.NewProtoCodec(registry))(txBytes)
	if err != nil {
		t.Fatalf("official TxDecoder: %v", err)
	}
	if ms := decoded.GetMsgs(); len(ms) != 1 {
		t.Fatalf("decoder messages: %d", len(ms))
	} else if em, ok := ms[0].(*wasmtypes.MsgExecuteContract); !ok || em.Sender != c.Address() {
		t.Fatalf("decoder message: %T", ms[0])
	}
}

func setPrefix() {
	cfg := sdk.GetConfig()
	cfg.SetBech32PrefixForAccount(prefix, prefix+"pub")
}

func TestBuildSignedTxAgainstOfficialTypes(t *testing.T) {
	setPrefix()
	c := client(t, "http://unused")
	contract := contractAddr(t)
	msg := []byte(`{"anchor":{"log_id":"glassbox","size":13,"root":"sha256:00","signed_note":"a\nb\n","sig":"AAAA"}}`)
	for _, funds := range [][]chain.Coin{nil, {{Denom: "uatom", Amount: "1000"}}, {{Denom: "uaaa", Amount: "1"}, {Denom: "ubbb", Amount: "2"}}} {
		txBytes, err := c.BuildSignedTx(contract, msg, funds, accNum, seq)
		if err != nil {
			t.Fatal(err)
		}
		verifyOfficially(t, txBytes, msg, funds, c, contract)
	}
}

// Execute against a throwaway node that does nothing but record what was broadcast, then check
// that recorded transaction with the official types.
func TestExecuteBroadcastAgainstOfficialTypes(t *testing.T) {
	setPrefix()
	var posted []byte
	var mode string
	var srv *httptest.Server
	var hash string
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.Contains(r.URL.Path, "/cosmos/auth/v1beta1/accounts/"):
			_ = json.NewEncoder(w).Encode(map[string]any{"account": map[string]any{"@type": "/cosmos.auth.v1beta1.BaseAccount",
				"account_number": "98765", "sequence": "321"}})
		case r.Method == http.MethodPost && r.URL.Path == "/cosmos/tx/v1beta1/txs":
			var req struct{ TxBytes, Mode string }
			var in map[string]string
			_ = json.NewDecoder(r.Body).Decode(&in)
			req.TxBytes, req.Mode = in["tx_bytes"], in["mode"]
			posted, _ = base64.StdEncoding.DecodeString(req.TxBytes)
			mode = req.Mode
			sum := sha256.Sum256(posted)
			hash = strings.ToUpper(hex.EncodeToString(sum[:]))
			_ = json.NewEncoder(w).Encode(map[string]any{"tx_response": map[string]any{"txhash": hash, "code": 0}})
		case strings.HasPrefix(r.URL.Path, "/cosmos/tx/v1beta1/txs/"):
			_ = json.NewEncoder(w).Encode(map[string]any{"tx_response": map[string]any{"txhash": hash, "code": 0}})
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()

	c := client(t, srv.URL)
	contract := contractAddr(t)
	msg := []byte(`{"revoke":{"id":"del_1"}}`)
	h, err := c.Execute(context.Background(), contract, msg, nil)
	if err != nil {
		t.Fatal(err)
	}
	if mode != "BROADCAST_MODE_SYNC" || h != hash {
		t.Fatalf("mode %q hash %s vs %s", mode, h, hash)
	}
	verifyOfficially(t, posted, msg, nil, c, contract)
}

// verifyEnvelope checks everything about a transaction except its single message: canonical
// re-marshalling, fee and gas, signer info, address, signature, and the SDK's default tx decoder
// (which resolves the message's Any with wasmd's registered types). It returns the message Any.
func verifyEnvelope(t *testing.T, txBytes []byte, c *chain.Client) *codectypes.Any {
	t.Helper()
	var raw sdktx.TxRaw
	if err := raw.Unmarshal(txBytes); err != nil {
		t.Fatalf("TxRaw: %v", err)
	}
	if re, _ := raw.Marshal(); !bytes.Equal(re, txBytes) {
		t.Fatal("TxRaw is not canonical")
	}
	var body sdktx.TxBody
	if err := body.Unmarshal(raw.BodyBytes); err != nil {
		t.Fatal(err)
	}
	if re, _ := body.Marshal(); !bytes.Equal(re, raw.BodyBytes) {
		t.Fatal("TxBody is not canonical")
	}
	var auth sdktx.AuthInfo
	if err := auth.Unmarshal(raw.AuthInfoBytes); err != nil {
		t.Fatal(err)
	}
	if re, _ := auth.Marshal(); !bytes.Equal(re, raw.AuthInfoBytes) {
		t.Fatal("AuthInfo is not canonical")
	}
	if len(body.Messages) != 1 || len(auth.SignerInfos) != 1 {
		t.Fatalf("messages %d signers %d", len(body.Messages), len(auth.SignerInfos))
	}
	si := auth.SignerInfos[0]
	if si.Sequence != seq || si.ModeInfo.GetSingle().Mode != signing.SignMode_SIGN_MODE_DIRECT {
		t.Fatalf("signer info %+v", si)
	}
	if auth.Fee.GasLimit != gasLim || len(auth.Fee.Amount) != 1 || auth.Fee.Amount[0].Amount.String() != "12345" {
		t.Fatalf("fee %+v", auth.Fee)
	}
	var pk secp256k1.PubKey
	if err := pk.Unmarshal(si.PublicKey.Value); err != nil {
		t.Fatal(err)
	}
	if addr, err := bech32.EncodeFromBase256(prefix, pk.Address()); err != nil || addr != c.Address() {
		t.Fatalf("address %s %v", addr, err)
	}
	sd, _ := (&sdktx.SignDoc{BodyBytes: raw.BodyBytes, AuthInfoBytes: raw.AuthInfoBytes, ChainId: chainID, AccountNumber: accNum}).Marshal()
	if !pk.VerifySignature(sd, raw.Signatures[0]) {
		t.Fatal("official secp256k1 does not verify the signature")
	}
	registry, err := codectypes.NewInterfaceRegistryWithOptions(codectypes.InterfaceRegistryOptions{
		ProtoFiles: proto.HybridResolver,
		SigningOptions: cosmossigning.Options{
			AddressCodec:          address.NewBech32Codec(prefix),
			ValidatorAddressCodec: address.NewBech32Codec(prefix + "valoper"),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	cryptocodec.RegisterInterfaces(registry)
	wasmtypes.RegisterInterfaces(registry)
	banktypes.RegisterInterfaces(registry)
	feegrant.RegisterInterfaces(registry)
	if _, err := authtx.DefaultTxDecoder(codec.NewProtoCodec(registry))(txBytes); err != nil {
		t.Fatalf("official TxDecoder: %v", err)
	}
	return body.Messages[0]
}

func TestStoreCodeAndInstantiateAgainstOfficialTypes(t *testing.T) {
	setPrefix()
	c := client(t, "http://unused")
	ctx := context.Background()

	wasm := append([]byte("\x00asm\x01\x00\x00\x00"), bytes.Repeat([]byte{0x5a}, 3000)...)
	txBytes, err := c.BuildStoreCodeTx(ctx, wasm, accNum, seq)
	if err != nil {
		t.Fatal(err)
	}
	any1 := verifyEnvelope(t, txBytes, c)
	if want := "/" + proto.MessageName(&wasmtypes.MsgStoreCode{}); any1.TypeUrl != want || any1.TypeUrl != "/cosmwasm.wasm.v1.MsgStoreCode" {
		t.Fatalf("type url %s vs official %s", any1.TypeUrl, want)
	}
	var sc wasmtypes.MsgStoreCode
	if err := sc.Unmarshal(any1.Value); err != nil {
		t.Fatal(err)
	}
	if sc.Sender != c.Address() || !bytes.Equal(sc.WASMByteCode, wasm) || sc.InstantiatePermission != nil {
		t.Fatalf("MsgStoreCode: sender=%s len=%d perm=%v", sc.Sender, len(sc.WASMByteCode), sc.InstantiatePermission)
	}
	if re, _ := sc.Marshal(); !bytes.Equal(re, any1.Value) {
		t.Fatal("MsgStoreCode is not canonical")
	}
	if err := sc.ValidateBasic(); err != nil {
		t.Fatalf("official ValidateBasic: %v", err)
	}

	msg := []byte(`{"operators":["wasm1abc"],"log_pubkey":"AAAA"}`)
	for _, tc := range []struct {
		admin string
		funds []chain.Coin
	}{{"", nil}, {c.Address(), []chain.Coin{{Denom: "uatom", Amount: "77"}, {Denom: "ubbb", Amount: "5"}}}} {
		txBytes, err = c.BuildInstantiateTx(ctx, 42, "glassbox-anchor", msg, tc.admin, tc.funds, accNum, seq)
		if err != nil {
			t.Fatal(err)
		}
		any2 := verifyEnvelope(t, txBytes, c)
		if want := "/" + proto.MessageName(&wasmtypes.MsgInstantiateContract{}); any2.TypeUrl != want || any2.TypeUrl != "/cosmwasm.wasm.v1.MsgInstantiateContract" {
			t.Fatalf("type url %s vs official %s", any2.TypeUrl, want)
		}
		var ic wasmtypes.MsgInstantiateContract
		if err := ic.Unmarshal(any2.Value); err != nil {
			t.Fatal(err)
		}
		if ic.Sender != c.Address() || ic.Admin != tc.admin || ic.CodeID != 42 || ic.Label != "glassbox-anchor" || !bytes.Equal(ic.Msg, msg) || len(ic.Funds) != len(tc.funds) {
			t.Fatalf("MsgInstantiateContract: %+v", ic)
		}
		for i, f := range tc.funds {
			if ic.Funds[i].Denom != f.Denom || ic.Funds[i].Amount.String() != f.Amount {
				t.Fatalf("fund %d: %v", i, ic.Funds[i])
			}
		}
		if re, _ := ic.Marshal(); !bytes.Equal(re, any2.Value) {
			t.Fatal("MsgInstantiateContract is not canonical")
		}
		if err := ic.ValidateBasic(); err != nil {
			t.Fatalf("official ValidateBasic: %v", err)
		}
	}
}
