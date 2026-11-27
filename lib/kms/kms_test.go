package kms_test

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/asn1"
	"errors"
	"math/big"
	"strings"
	"testing"

	"github.com/decred/dcrd/dcrec/secp256k1/v4"
	"github.com/decred/dcrd/dcrec/secp256k1/v4/ecdsa"

	"glassbox/lib/kms"
	"glassbox/lib/kms/kmstest"
)

func TestSelected(t *testing.T) {
	get := func(v string) func(string) string {
		return func(string) string { return v }
	}
	for in, want := range map[string]bool{"": false, "local": false, "aws-kms": true, " aws-kms ": true} {
		got, err := kms.Selected(get(in))
		if err != nil || got != want {
			t.Errorf("%q: got %v, %v", in, got, err)
		}
	}
	if _, err := kms.Selected(get("awskms")); err == nil || !strings.Contains(err.Error(), "GLASSBOX_KEY_PROVIDER") {
		t.Fatalf("typo must be an error naming the variable, got %v", err)
	}
}

func TestEd25519Key(t *testing.T) {
	f := kmstest.New()
	want := f.AddEd25519("k1")
	f.AddAlias("alias/glassbox-log", "k1")
	k, err := kms.NewEd25519Key(context.Background(), f, "alias/glassbox-log")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(k.Public(), want) {
		t.Fatal("public key mismatch")
	}
	msg := []byte("hello")
	sig, err := k.Sign(context.Background(), msg)
	if err != nil || !ed25519.Verify(want, msg, sig) {
		t.Fatalf("sig %v", err)
	}
	// The limit is exactly 4096.
	if _, err := k.Sign(context.Background(), make([]byte, kms.MaxRawMessage)); err != nil {
		t.Fatalf("4096 bytes must sign: %v", err)
	}
	calls := f.Calls("Sign")
	_, err = k.Sign(context.Background(), make([]byte, kms.MaxRawMessage+1))
	if !errors.Is(err, kms.ErrMessageTooLarge) || f.Calls("Sign") != calls {
		t.Fatalf("4097 bytes must be refused locally with ErrMessageTooLarge, got %v", err)
	}
}

func TestEd25519KeyRefusals(t *testing.T) {
	f := kmstest.New()
	f.AddSecp256k1("chain")
	f.AddEd25519("ed")
	f.AddSymmetric("sym")
	f.SetUsage("ed", "ENCRYPT_DECRYPT")
	for name, id := range map[string]string{"wrong spec": "chain", "wrong usage": "ed", "missing": "nope", "symmetric": "sym"} {
		if _, err := kms.NewEd25519Key(context.Background(), f, id); err == nil {
			t.Errorf("%s: want error", name)
		}
	}
}

func TestEd25519RejectsBadSignature(t *testing.T) {
	// A KMS (or a man in the middle) answering with someone else's signature must not pass.
	f := kmstest.New()
	f.AddEd25519("a")
	k, _ := kms.NewEd25519Key(context.Background(), f, "a")
	other := &wrongSigner{f}
	k2, err := kms.NewEd25519Key(context.Background(), other, "a")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := k2.Sign(context.Background(), []byte("m")); err == nil || !strings.Contains(err.Error(), "does not verify") {
		t.Fatalf("got %v", err)
	}
	_ = k
}

type wrongSigner struct{ *kmstest.Fake }

func (w *wrongSigner) Sign(ctx context.Context, in kms.SignInput) ([]byte, error) {
	sig, err := w.Fake.Sign(ctx, in)
	if err == nil {
		sig[0] ^= 1
	}
	return sig, err
}

func TestSecp256k1Key(t *testing.T) {
	f := kmstest.New()
	want := f.AddSecp256k1("c")
	k, err := kms.NewSecp256k1Key(context.Background(), f, "c")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(k.PubKey(), want) || len(want) != 33 {
		t.Fatal("compressed public key mismatch")
	}
	pub, _ := secp256k1.ParsePubKey(want)
	for _, high := range []bool{false, true} {
		f.ReturnHighS = high
		for i := 0; i < 40; i++ { // covers 31/32/33-byte r and s
			d := sha256.Sum256([]byte{byte(i), byte(i >> 4)})
			sig, err := k.SignDigest(context.Background(), d[:])
			if err != nil {
				t.Fatal(err)
			}
			if len(sig) != 64 {
				t.Fatalf("len %d", len(sig))
			}
			var r, s secp256k1.ModNScalar
			r.SetByteSlice(sig[:32])
			s.SetByteSlice(sig[32:])
			if s.IsOverHalfOrder() {
				t.Fatalf("high-S escaped (KMS high=%v)", high)
			}
			if !ecdsa.NewSignature(&r, &s).Verify(d[:], pub) {
				t.Fatal("does not verify")
			}
		}
	}
	if _, err := k.SignDigest(context.Background(), make([]byte, 31)); err == nil {
		t.Fatal("short digest accepted")
	}
	f.AddEd25519("ed")
	if _, err := kms.NewSecp256k1Key(context.Background(), f, "ed"); err == nil {
		t.Fatal("ed25519 key accepted as secp256k1")
	}
}

func der(r, s *big.Int) []byte {
	b, _ := asn1.Marshal(struct{ R, S *big.Int }{r, s})
	return b
}

func TestDERToCompactEdgeCases(t *testing.T) {
	n := secp256k1.S256().Params().N
	half := new(big.Int).Rsh(n, 1)
	short := big.NewInt(0x1234)                         // r needs left padding to 32 bytes
	highBit := new(big.Int).Lsh(big.NewInt(0x80), 8*31) // 0x80 00..00: DER adds a leading 0x00 (33 bytes)
	lowS := new(big.Int).Sub(half, big.NewInt(5))       // already low
	highS := new(big.Int).Add(half, big.NewInt(5))      // must flip to N-s
	atHalf := new(big.Int).Set(half)                    // exactly N/2 is low
	oneOver := new(big.Int).Add(half, big.NewInt(1))    // N/2+1 is high
	cases := []struct {
		name         string
		r, s         *big.Int
		wantR, wantS *big.Int
		derLenR      int // expected DER content length of r, to prove the case really exercises it
	}{
		{"short r", short, lowS, short, lowS, 2},
		{"r with high bit (33-byte DER)", highBit, lowS, highBit, lowS, 33},
		{"short s", highBit, big.NewInt(7), highBit, big.NewInt(7), 33},
		{"high s flipped", short, highS, short, new(big.Int).Sub(n, highS), 2},
		{"s exactly N/2 kept", short, atHalf, short, atHalf, 2},
		{"s N/2+1 flipped", short, oneOver, short, new(big.Int).Sub(n, oneOver), 2},
		{"s = N-1 flips to 1", short, new(big.Int).Sub(n, big.NewInt(1)), short, big.NewInt(1), 2},
	}
	for _, c := range cases {
		got, err := kms.DERToCompact(der(c.r, c.s))
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if len(got) != 64 {
			t.Fatalf("%s: len %d", c.name, len(got))
		}
		wantR := make([]byte, 32)
		c.wantR.FillBytes(wantR)
		wantS := make([]byte, 32)
		c.wantS.FillBytes(wantS)
		if !bytes.Equal(got[:32], wantR) || !bytes.Equal(got[32:], wantS) {
			t.Errorf("%s: wrong r||s", c.name)
		}
	}
	// Sanity: the 33-byte case really is 33 bytes in DER (leading zero).
	if d := der(highBit, big.NewInt(1)); d[3] != 33 || d[4] != 0 {
		t.Fatalf("test setup: r is not encoded with a leading zero: % x", d[:6])
	}
	if d := der(short, big.NewInt(1)); d[3] != 2 {
		t.Fatal("test setup: short r not short")
	}
}

func TestDERToCompactRejects(t *testing.T) {
	n := secp256k1.S256().Params().N
	one := big.NewInt(1)
	good := der(one, one)
	for name, b := range map[string][]byte{
		"empty":         nil,
		"garbage":       {1, 2, 3},
		"trailing data": append(append([]byte{}, good...), 0),
		"zero r":        der(big.NewInt(0), one),
		"zero s":        der(one, big.NewInt(0)),
		"negative r":    der(big.NewInt(-5), one),
		"r = N":         der(n, one),
		"s = N":         der(one, n),
		"r > N":         der(new(big.Int).Add(n, one), one),
	} {
		if _, err := kms.DERToCompact(b); err == nil {
			t.Errorf("%s: want error", name)
		}
	}
}

func TestSecp256k1Refusals(t *testing.T) {
	// A KMS that answers with a signature from another key must be caught.
	f := kmstest.New()
	f.AddSecp256k1("a")
	f.AddSecp256k1("b")
	k, _ := kms.NewSecp256k1Key(context.Background(), &swap{f, "b"}, "a")
	d := sha256.Sum256([]byte("x"))
	if _, err := k.SignDigest(context.Background(), d[:]); err == nil || !strings.Contains(err.Error(), "does not verify") {
		t.Fatalf("got %v", err)
	}
}

// swap signs with another key id than asked.
type swap struct {
	*kmstest.Fake
	with string
}

func (s *swap) Sign(ctx context.Context, in kms.SignInput) ([]byte, error) {
	in.KeyID = s.with
	return s.Fake.Sign(ctx, in)
}

func TestDecryptEncryptionContext(t *testing.T) {
	f := kmstest.New()
	f.AddSymmetric("sym")
	ec := map[string]string{"app": "glassbox", "purpose": "vault"}
	pt, ct, err := f.GenerateDataKey(context.Background(), "sym", 32, ec)
	if err != nil || len(pt) != 32 {
		t.Fatal(err)
	}
	got, err := f.Decrypt(context.Background(), "sym", ct, ec)
	if err != nil || !bytes.Equal(got, pt) {
		t.Fatal("round trip failed")
	}
	if _, err := f.Decrypt(context.Background(), "sym", ct, map[string]string{"app": "glassbox", "purpose": "other"}); err == nil {
		t.Fatal("wrong encryption context accepted")
	}
}
