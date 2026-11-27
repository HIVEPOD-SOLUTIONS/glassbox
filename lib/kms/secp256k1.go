package kms

import (
	"context"
	"encoding/asn1"
	"errors"
	"fmt"
	"math/big"

	"github.com/decred/dcrd/dcrec/secp256k1/v4"
	"github.com/decred/dcrd/dcrec/secp256k1/v4/ecdsa"
)

var (
	oidECPublicKey = asn1.ObjectIdentifier{1, 2, 840, 10045, 2, 1}
	oidSecp256k1   = asn1.ObjectIdentifier{1, 3, 132, 0, 10}
)

// Secp256k1Key signs 32-byte digests with an ECC_SECG_P256K1 KMS key (ECDSA_SHA_256, DIGEST).
type Secp256k1Key struct {
	c          Client
	keyID      string
	pub        *secp256k1.PublicKey
	compressed []byte
}

// NewSecp256k1Key fetches the key's public half and checks spec, usage and encoding.
func NewSecp256k1Key(ctx context.Context, c Client, keyID string) (*Secp256k1Key, error) {
	info, err := c.GetPublicKey(ctx, keyID)
	if err != nil {
		return nil, fmt.Errorf("fetch public key for %s: %w", keyID, err)
	}
	if info.KeySpec != SpecSecp256k1 {
		return nil, fmt.Errorf("KMS key %s has spec %q, want %s", keyID, info.KeySpec, SpecSecp256k1)
	}
	if info.KeyUsage != UsageSignVerify {
		return nil, fmt.Errorf("KMS key %s has usage %q, want %s", keyID, info.KeyUsage, UsageSignVerify)
	}
	pub, err := ParseSecp256k1SPKI(info.SPKI)
	if err != nil {
		return nil, fmt.Errorf("KMS key %s: %w", keyID, err)
	}
	return &Secp256k1Key{c: c, keyID: keyID, pub: pub, compressed: pub.SerializeCompressed()}, nil
}

// ParseSecp256k1SPKI reads a DER SubjectPublicKeyInfo holding a secp256k1 EC point.
func ParseSecp256k1SPKI(der []byte) (*secp256k1.PublicKey, error) {
	var spki struct {
		Algorithm struct {
			Algorithm  asn1.ObjectIdentifier
			Parameters asn1.ObjectIdentifier
		}
		PublicKey asn1.BitString
	}
	rest, err := asn1.Unmarshal(der, &spki)
	if err != nil || len(rest) != 0 {
		return nil, errors.New("malformed SubjectPublicKeyInfo")
	}
	if !spki.Algorithm.Algorithm.Equal(oidECPublicKey) || !spki.Algorithm.Parameters.Equal(oidSecp256k1) {
		return nil, errors.New("public key is not a secp256k1 EC key")
	}
	pub, err := secp256k1.ParsePubKey(spki.PublicKey.RightAlign())
	if err != nil {
		return nil, fmt.Errorf("bad secp256k1 point: %w", err)
	}
	return pub, nil
}

// PubKey is the 33-byte compressed public key.
func (k *Secp256k1Key) PubKey() []byte { return append([]byte(nil), k.compressed...) }

// KeyID is the identifier the key was configured with.
func (k *Secp256k1Key) KeyID() string { return k.keyID }

// SignDigest signs a 32-byte digest and returns the 64-byte r||s form Cosmos wants, with s in the
// low half of the curve order. The result is verified against the cached public key.
func (k *Secp256k1Key) SignDigest(ctx context.Context, digest []byte) ([]byte, error) {
	if len(digest) != 32 {
		return nil, fmt.Errorf("digest must be 32 bytes, got %d", len(digest))
	}
	der, err := k.c.Sign(ctx, SignInput{KeyID: k.keyID, Algorithm: AlgECDSASHA256, MessageType: MessageDigest, Message: digest})
	if err != nil {
		return nil, err
	}
	compact, err := DERToCompact(der)
	if err != nil {
		return nil, fmt.Errorf("KMS signature: %w", err)
	}
	var r, s secp256k1.ModNScalar
	r.SetByteSlice(compact[:32])
	s.SetByteSlice(compact[32:])
	if !ecdsa.NewSignature(&r, &s).Verify(digest, k.pub) {
		return nil, errors.New("KMS returned a signature that does not verify against the key's public key")
	}
	return compact, nil
}

// DERToCompact converts an ASN.1 DER ECDSA signature (SEQUENCE { INTEGER r, INTEGER s }) into
// 64 bytes r||s, each left-padded to 32 bytes, flipping s to N-s when it is in the upper half of
// the curve order (Cosmos rejects high-S signatures). DER integers carry a leading 0x00 when the
// top bit is set and drop leading zeros, so r and s may be 31 to 33 bytes on the wire.
func DERToCompact(der []byte) ([]byte, error) {
	var sig struct{ R, S *big.Int }
	rest, err := asn1.Unmarshal(der, &sig)
	if err != nil || len(rest) != 0 {
		return nil, errors.New("signature is not a DER SEQUENCE of two integers")
	}
	n := secp256k1.S256().Params().N
	if sig.R == nil || sig.S == nil || sig.R.Sign() <= 0 || sig.S.Sign() <= 0 || sig.R.Cmp(n) >= 0 || sig.S.Cmp(n) >= 0 {
		return nil, errors.New("signature components out of range")
	}
	s := new(big.Int).Set(sig.S)
	if s.Cmp(new(big.Int).Rsh(n, 1)) > 0 {
		s.Sub(n, s)
	}
	out := make([]byte, 64)
	sig.R.FillBytes(out[:32])
	s.FillBytes(out[32:])
	return out, nil
}
