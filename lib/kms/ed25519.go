package kms

import (
	"context"
	"crypto/ed25519"
	"crypto/x509"
	"errors"
	"fmt"
)

// Ed25519Key signs with an ECC_NIST_EDWARDS25519 KMS key. The private key never leaves KMS.
type Ed25519Key struct {
	c     Client
	keyID string
	pub   ed25519.PublicKey
}

// NewEd25519Key fetches and checks the key's public half. It fails if the key cannot be read, is
// not an Ed25519 signing key, or its public key is malformed, so a wrong configuration stops the
// service at start, not at the first signature.
func NewEd25519Key(ctx context.Context, c Client, keyID string) (*Ed25519Key, error) {
	info, err := c.GetPublicKey(ctx, keyID)
	if err != nil {
		return nil, fmt.Errorf("fetch public key for %s: %w", keyID, err)
	}
	if info.KeySpec != SpecEd25519 {
		return nil, fmt.Errorf("KMS key %s has spec %q, want %s", keyID, info.KeySpec, SpecEd25519)
	}
	if info.KeyUsage != UsageSignVerify {
		return nil, fmt.Errorf("KMS key %s has usage %q, want %s", keyID, info.KeyUsage, UsageSignVerify)
	}
	pk, err := x509.ParsePKIXPublicKey(info.SPKI)
	if err != nil {
		return nil, fmt.Errorf("KMS key %s: bad SPKI: %w", keyID, err)
	}
	pub, ok := pk.(ed25519.PublicKey)
	if !ok || len(pub) != ed25519.PublicKeySize {
		return nil, fmt.Errorf("KMS key %s: public key is not Ed25519", keyID)
	}
	return &Ed25519Key{c: c, keyID: keyID, pub: pub}, nil
}

// Public is the raw 32-byte public key (cached from start).
func (k *Ed25519Key) Public() ed25519.PublicKey { return append(ed25519.PublicKey(nil), k.pub...) }

// KeyID is the identifier the key was configured with.
func (k *Ed25519Key) KeyID() string { return k.keyID }

// Sign returns a 64-byte Ed25519 signature over msg (RAW, ED25519_SHA_512). Messages over
// MaxRawMessage fail with ErrMessageTooLarge. The signature is checked against the cached public
// key before it is returned, so a mismatched or corrupted answer is an error, never a bad record.
func (k *Ed25519Key) Sign(ctx context.Context, msg []byte) ([]byte, error) {
	if len(msg) > MaxRawMessage {
		return nil, fmt.Errorf("%w (message is %d bytes)", ErrMessageTooLarge, len(msg))
	}
	sig, err := k.c.Sign(ctx, SignInput{KeyID: k.keyID, Algorithm: AlgEd25519SHA512, MessageType: MessageRaw, Message: msg})
	if err != nil {
		return nil, err
	}
	if len(sig) != ed25519.SignatureSize || !ed25519.Verify(k.pub, msg, sig) {
		return nil, errors.New("KMS returned a signature that does not verify against the key's public key")
	}
	return sig, nil
}
