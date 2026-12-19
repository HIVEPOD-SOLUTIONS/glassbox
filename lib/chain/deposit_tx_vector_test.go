package chain

import (
	"encoding/hex"
	"encoding/json"
	"os"
	"testing"
)

// The web app can send a treasury deposit itself from a key the donor holds (web/src/lib/me-wallet.ts). It builds the
// transaction with CosmJS; the chain accepts what this package builds, so its bytes must be the same. This file is the
// shared fixture: Go checks it here, the web tests check CosmJS against it.
const depositTxVectorPath = "testdata/deposit_tx_vector.json"

type depositTxVector struct {
	Sender        string `json:"sender"`
	Contract      string `json:"contract"`
	Msg           string `json:"msg"`
	Denom         string `json:"denom"`
	Amount        string `json:"amount"`
	FeeAmount     string `json:"fee_amount"`
	GasLimit      uint64 `json:"gas_limit"`
	PubKeyHex     string `json:"pubkey_hex"`
	Sequence      uint64 `json:"sequence"`
	AccountNumber uint64 `json:"account_number"`
	ChainID       string `json:"chain_id"`
	BodyHex       string `json:"body_hex"`
	AuthInfoHex   string `json:"auth_info_hex"`
	SignDocHex    string `json:"sign_doc_hex"`
}

func buildDepositVector() depositTxVector {
	v := depositTxVector{
		Sender:        "me1hcnnnvjqhk3z0shx8m3h0kd5q8vjytl0m7a3wz",
		Contract:      "me1f0twcr8dszsc37397wnggqvfsj0xx5ts6s7cjnnjkdcvjq3a723swhesmq",
		Msg:           `{"deposit":{"donation_ref":"web_98c6efce02cf","program":"emergency-rent"}}`,
		Denom:         "umec",
		Amount:        "10000000",
		FeeAmount:     "10000",
		GasLimit:      400000,
		PubKeyHex:     "02a1633cafcc01ebfb6d78e39f687a1f0995c62fc95f51ead10a02ee0be551b5dc",
		Sequence:      7,
		AccountNumber: 1234,
		ChainID:       "mechain_400-1",
	}
	pub, _ := hex.DecodeString(v.PubKeyHex)
	funds := []Coin{{Denom: v.Denom, Amount: v.Amount}}
	body := encodeTxBody(encodeAny(typeURLExecute, encodeMsgExecute(v.Sender, v.Contract, []byte(v.Msg), funds)))
	auth := encodeAuthInfo(pub, v.Sequence, []Coin{{Denom: v.Denom, Amount: v.FeeAmount}}, v.GasLimit, "")
	v.BodyHex = hex.EncodeToString(body)
	v.AuthInfoHex = hex.EncodeToString(auth)
	v.SignDocHex = hex.EncodeToString(encodeSignDoc(body, auth, v.ChainID, v.AccountNumber))
	return v
}

func TestDepositTxVector(t *testing.T) {
	fresh := buildDepositVector()
	if os.Getenv("GLASSBOX_WRITE_VECTORS") == "1" {
		b, _ := json.MarshalIndent(fresh, "", "  ")
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(depositTxVectorPath, append(b, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	raw, err := os.ReadFile(depositTxVectorPath)
	if err != nil {
		t.Fatalf("%v (run with GLASSBOX_WRITE_VECTORS=1 to generate)", err)
	}
	var stored depositTxVector
	if err := json.Unmarshal(raw, &stored); err != nil {
		t.Fatal(err)
	}
	if stored != fresh {
		t.Fatalf("the deposit transaction layout changed: regenerate with GLASSBOX_WRITE_VECTORS=1 and check web/src/lib/me-wallet.test.ts still agrees")
	}
}
