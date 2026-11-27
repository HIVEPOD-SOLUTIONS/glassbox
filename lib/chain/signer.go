package chain

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/decred/dcrd/dcrec/secp256k1/v4"
	"github.com/decred/dcrd/dcrec/secp256k1/v4/ecdsa"

	"glassbox/lib/kms"
)

// Signer signs Cosmos transactions for one account. Implementations: a local key (LocalSigner,
// for tests and development) and an AWS KMS key (kms.Secp256k1Key, via Config.KMSKeyID).
type Signer interface {
	// PubKey is the 33-byte compressed secp256k1 public key.
	PubKey() []byte
	// SignDigest signs a 32-byte SHA-256 digest of the SignDoc and returns 64 bytes r||s with s in
	// the low half of the curve order.
	SignDigest(ctx context.Context, digest []byte) ([]byte, error)
}

var _ Signer = (*kms.Secp256k1Key)(nil)

type localSigner struct {
	key *secp256k1.PrivateKey
	pub []byte
}

// LocalSigner wraps a 32-byte secp256k1 private key. Development and tests only.
func LocalSigner(priv []byte) (Signer, error) {
	if len(priv) != 32 {
		return nil, fmt.Errorf("chain config: PrivateKey must be 32 bytes, got %d", len(priv))
	}
	var s secp256k1.ModNScalar
	if overflow := s.SetByteSlice(priv); overflow || s.IsZero() {
		return nil, errors.New("chain config: PrivateKey is not a valid secp256k1 key")
	}
	k := secp256k1.PrivKeyFromBytes(priv)
	return &localSigner{key: k, pub: k.PubKey().SerializeCompressed()}, nil
}

func (l *localSigner) PubKey() []byte { return append([]byte(nil), l.pub...) }

func (l *localSigner) SignDigest(_ context.Context, digest []byte) ([]byte, error) {
	sig := ecdsa.Sign(l.key, digest)
	r, s := sig.R(), sig.S()
	if s.IsOverHalfOrder() { // defensive: the library already normalises to low-S
		s.Negate()
	}
	rb, sb := r.Bytes(), s.Bytes()
	return append(rb[:], sb[:]...), nil
}

// resolveSigner picks the one configured signing source and refuses an ambiguous configuration.
func (c Config) resolveSigner() (Signer, error) {
	n := 0
	if len(c.PrivateKey) > 0 {
		n++
	}
	if c.KMSKeyID != "" {
		n++
	}
	if c.Signer != nil {
		n++
	}
	if n > 1 {
		return nil, errors.New("chain config: set only one of PrivateKey, KMSKeyID and Signer")
	}
	switch {
	case c.Signer != nil:
		return c.Signer, nil
	case c.KMSKeyID != "":
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		kc := c.KMS
		if kc == nil {
			var err error
			if kc, err = kms.Default(ctx); err != nil {
				return nil, fmt.Errorf("chain config: %w", err)
			}
		}
		k, err := kms.NewSecp256k1Key(ctx, kc, c.KMSKeyID)
		if err != nil {
			return nil, fmt.Errorf("chain config: %w", err)
		}
		return k, nil
	default:
		return LocalSigner(c.PrivateKey)
	}
}
