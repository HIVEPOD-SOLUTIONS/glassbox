package chain_test

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"

	"glassbox/lib"
	"glassbox/lib/chain"
)

func TestAnchorMsg(t *testing.T) {
	s := lib.DevSigner(lib.RoleLog)
	cp := lib.SignCheckpoint(s, "glassbox", 13, bytes.Repeat([]byte{0xab}, 32), "2026-12-01T01:00:00Z")
	raw, err := chain.AnchorMsg(cp)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]map[string]any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&m); err != nil {
		t.Fatal(err)
	}
	a := m["anchor"]
	if len(m) != 1 || len(a) != 5 {
		t.Fatalf("unexpected shape: %s", raw)
	}
	if a["log_id"] != "glassbox" || a["size"].(json.Number).String() != "13" || a["root"] != cp.Root || a["signed_note"] != cp.Note {
		t.Fatalf("fields: %s", raw)
	}
	sig, err := base64.StdEncoding.DecodeString(a["sig"].(string))
	if err != nil || len(sig) != 64 {
		t.Fatalf("sig must be 64 raw bytes in std base64: %v len=%d", err, len(sig))
	}
	if "ed25519:"+base64.StdEncoding.EncodeToString(sig) != cp.Sig {
		t.Fatal("sig differs from the checkpoint's")
	}
	for _, bad := range []string{"", "ed25519:!!!", "ed25519:" + base64.StdEncoding.EncodeToString([]byte("short")), "rsa:xx"} {
		c := cp
		c.Sig = bad
		if _, err := chain.AnchorMsg(c); err == nil {
			t.Errorf("sig %q accepted", bad)
		}
	}
}

func TestRegisterAndRevokeMsg(t *testing.T) {
	exp := time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC)
	raw, err := chain.RegisterMsg("del_1", "cosmwasm1agent", "sha256:"+strings.Repeat("ab", 32), chain.Caps{PerTxCents: 50000, PerPeriodCents: 100000, PeriodSecs: 86400}, exp)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"register":{"id":"del_1","agent":"cosmwasm1agent","token_hash":"sha256:` + strings.Repeat("ab", 32) +
		`","caps":{"per_tx_cents":50000,"per_period_cents":100000,"period_secs":86400},"expires":"1798859045000000000"}}`
	if string(raw) != want {
		t.Fatalf("got  %s\nwant %s", raw, want)
	}
	raw, _ = chain.RevokeMsg("del_1")
	if string(raw) != `{"revoke":{"id":"del_1"}}` {
		t.Fatalf("got %s", raw)
	}
	if _, err := chain.RegisterMsg("x", "a", "h", chain.Caps{}, time.Time{}); err == nil {
		t.Fatal("zero expiry accepted")
	}
}

func approval(t *testing.T, usd float64) lib.Approval {
	salt := []byte("0123456789abcdef")
	ap := lib.Approval{ChainID: "test-chain-1", Treasury: tTreasury, CaseID: "case_42", AmountUSD: usd, RecipientCommitment: chain.RecipientCommitment(salt, "cosmwasm1rcpt", "case_42"),
		DecisionLeaf: "sha256:" + strings.Repeat("01", 32), Expires: "2026-12-01T12:00:00Z"}
	if err := ap.Sign(lib.DevSigner(lib.RoleRules)); err != nil {
		t.Fatal(err)
	}
	return ap
}

func TestPayMsg(t *testing.T) {
	salt := []byte("0123456789abcdef")
	ap := approval(t, 180.5)
	raw, err := chain.PayMsg(ap, "cosmwasm1rcpt", salt, "case_42", "del_1")
	if err != nil {
		t.Fatal(err)
	}
	// The amount must appear as the bare number lexeme 180.5 inside a string, twice.
	if strings.Count(string(raw), `"amount_usd":"180.5"`) != 2 {
		t.Fatalf("amount lexeme: %s", raw)
	}
	var m struct {
		Pay struct {
			CaseID       string `json:"case_id"`
			AmountUSD    string `json:"amount_usd"`
			Recipient    string `json:"recipient"`
			Salt         []byte `json:"salt"`
			DelegationID string `json:"delegation_id"`
			Approval     struct {
				CaseID              string `json:"case_id"`
				AmountUSD           string `json:"amount_usd"`
				RecipientCommitment string `json:"recipient_commitment"`
				DecisionLeaf        string `json:"decision_leaf"`
				Expires             string `json:"expires"`
				Sig                 []byte `json:"sig"`
			} `json:"approval"`
		} `json:"pay"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&m); err != nil {
		t.Fatal(err)
	}
	if m.Pay.CaseID != "case_42" || m.Pay.Recipient != "cosmwasm1rcpt" || !bytes.Equal(m.Pay.Salt, salt) || m.Pay.DelegationID != "del_1" || len(m.Pay.Approval.Sig) != 64 {
		t.Fatalf("fields: %s", raw)
	}
}

// The lexeme sent to the contract must be byte for byte the number inside the canonical bytes the
// rules key signed, otherwise the contract's signature check fails.
func TestAmountLexemeMatchesSigningBytes(t *testing.T) {
	for _, usd := range []float64{1, 0.5, 0.05, 180, 180.5, 249.99, 1000, 12345.67, 0.1 + 0.2 - 0.2} {
		ap := approval(t, usd)
		lex, err := chain.AmountLexeme(usd)
		if err != nil {
			if usd == 0.1+0.2-0.2 {
				continue // 0.10000000000000003: more than 2 decimals, must be refused
			}
			t.Fatalf("%v: %v", usd, err)
		}
		sb, err := ap.SigningBytes()
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(sb), `"amount_usd":`+lex+`,`) {
			t.Errorf("lexeme %s not in signing bytes %s", lex, sb)
		}
		raw, err := chain.PayMsg(ap, "r", []byte("s"), ap.CaseID, "d")
		if err != nil || !strings.Contains(string(raw), `"amount_usd":"`+lex+`"`) {
			t.Errorf("%v: %v %s", usd, err, raw)
		}
	}
	for _, usd := range []float64{0, -5, 1.005, 1e21, 0.0000001} {
		if _, err := chain.AmountLexeme(usd); err == nil {
			t.Errorf("%v accepted", usd)
		}
	}
}

func TestRecipientCommitment(t *testing.T) {
	// sha256("a" || "b" || "c") = sha256("abc")
	if got := chain.RecipientCommitment([]byte("a"), "b", "c"); got != "sha256:ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad" {
		t.Fatal(got)
	}
}

// The amounts the chain accepts, to the cent: the Go side must write exactly what the contract reads.
func TestAmountLexemeBoundaries(t *testing.T) {
	ok := map[float64]string{0.01: "0.01", 0.1: "0.1", 0.29: "0.29", 4.35: "4.35", 19.99: "19.99", 100: "100", 499.99: "499.99", 1234.56: "1234.56", 1e9: "1000000000"}
	for usd, want := range ok {
		if got, err := chain.AmountLexeme(usd); err != nil || got != want {
			t.Errorf("%v: %q, %v; want %q", usd, got, err, want)
		}
	}
	for _, usd := range []float64{0, -1, 0.004, 0.001, 1.005, 100.005, 1e9 + 1, 1.9e17, 1e19, 1e21, math.NaN(), math.Inf(1)} {
		if got, err := chain.AmountLexeme(usd); err == nil {
			t.Errorf("%v must be refused, got %q", usd, got)
		}
	}
}
