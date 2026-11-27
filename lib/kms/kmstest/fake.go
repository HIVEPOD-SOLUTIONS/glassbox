// Package kmstest is an in-memory stand-in for AWS KMS that follows the real service's rules
// for the operations Glassbox uses (key spec vs algorithm vs message type, the 4096-byte RAW
// limit, encryption-context matching on Decrypt, DER ECDSA signatures). Tests use it so nothing
// ever calls AWS.
package kmstest

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/asn1"
	"errors"
	"fmt"
	"math/big"
	"sync"

	"github.com/decred/dcrd/dcrec/secp256k1/v4"
	"github.com/decred/dcrd/dcrec/secp256k1/v4/ecdsa"

	"glassbox/lib/kms"
)

type key struct {
	spec  string
	ed    ed25519.PrivateKey
	secp  *secp256k1.PrivateKey
	aes   []byte // symmetric
	arn   string
	usage string
}

// Fake implements kms.Client.
type Fake struct {
	mu    sync.Mutex
	keys  map[string]*key // by id, ARN and alias
	calls map[string]int

	// ReturnHighS makes secp256k1 signatures come back with s in the upper half (KMS does not
	// normalise s), so tests can prove the client flips it.
	ReturnHighS bool
	// FailNext, when set, is returned by the next Sign call.
	FailNext error
	// SignedMessages records every message passed to Sign (Ed25519 and digests alike).
	SignedMessages [][]byte
}

// New returns an empty fake.
func New() *Fake { return &Fake{keys: map[string]*key{}, calls: map[string]int{}} }

func (f *Fake) add(id string, k *key) {
	k.arn = "arn:aws:kms:eu-west-1:111122223333:key/" + id
	if k.usage == "" {
		k.usage = kms.UsageSignVerify
	}
	f.keys[id], f.keys[k.arn] = k, k
}

// AddEd25519 registers an ECC_NIST_EDWARDS25519 key under id.
func (f *Fake) AddEd25519(id string) ed25519.PublicKey {
	f.mu.Lock()
	defer f.mu.Unlock()
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	f.add(id, &key{spec: kms.SpecEd25519, ed: priv})
	return pub
}

// AddSecp256k1 registers an ECC_SECG_P256K1 key and returns its compressed public key.
func (f *Fake) AddSecp256k1(id string) []byte {
	f.mu.Lock()
	defer f.mu.Unlock()
	priv, _ := secp256k1.GeneratePrivateKey()
	f.add(id, &key{spec: kms.SpecSecp256k1, secp: priv})
	return priv.PubKey().SerializeCompressed()
}

// AddSymmetric registers a SYMMETRIC_DEFAULT key.
func (f *Fake) AddSymmetric(id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	k := make([]byte, 32)
	_, _ = rand.Read(k)
	f.add(id, &key{spec: "SYMMETRIC_DEFAULT", aes: k, usage: "ENCRYPT_DECRYPT"})
}

// AddAlias makes alias (e.g. "alias/glassbox-log") resolve to an existing key.
func (f *Fake) AddAlias(alias, id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.keys[alias] = f.keys[id]
}

// SetUsage overrides a key's KeyUsage (to test the wrong-usage refusal).
func (f *Fake) SetUsage(id, usage string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.keys[id].usage = usage
}

// Calls reports how many times an operation ("Sign", "GetPublicKey", "Decrypt", "GenerateDataKey") ran.
func (f *Fake) Calls(op string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[op]
}

func (f *Fake) lookup(id, op string) (*key, error) {
	f.calls[op]++
	k, ok := f.keys[id]
	if !ok {
		return nil, fmt.Errorf("NotFoundException: key %q does not exist", id)
	}
	return k, nil
}

func (f *Fake) GetPublicKey(_ context.Context, keyID string) (kms.PublicKeyInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	k, err := f.lookup(keyID, "GetPublicKey")
	if err != nil {
		return kms.PublicKeyInfo{}, err
	}
	info := kms.PublicKeyInfo{KeyID: k.arn, KeySpec: k.spec, KeyUsage: k.usage}
	switch k.spec {
	case kms.SpecEd25519:
		info.SigningAlgorithms = []string{kms.AlgEd25519SHA512, "ED25519_PH_SHA_512"}
		info.SPKI, _ = x509.MarshalPKIXPublicKey(k.ed.Public())
	case kms.SpecSecp256k1:
		info.SigningAlgorithms = []string{kms.AlgECDSASHA256}
		info.SPKI = secpSPKI(k.secp.PubKey())
	default:
		return kms.PublicKeyInfo{}, errors.New("UnsupportedOperationException: symmetric keys have no public key")
	}
	return info, nil
}

func secpSPKI(pub *secp256k1.PublicKey) []byte {
	type algID struct {
		Algorithm  asn1.ObjectIdentifier
		Parameters asn1.ObjectIdentifier
	}
	der, _ := asn1.Marshal(struct {
		Algorithm algID
		PublicKey asn1.BitString
	}{algID{asn1.ObjectIdentifier{1, 2, 840, 10045, 2, 1}, asn1.ObjectIdentifier{1, 3, 132, 0, 10}},
		asn1.BitString{Bytes: pub.SerializeUncompressed(), BitLength: 8 * 65}})
	return der
}

func (f *Fake) Sign(_ context.Context, in kms.SignInput) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	k, err := f.lookup(in.KeyID, "Sign")
	if err != nil {
		return nil, err
	}
	if f.FailNext != nil {
		err := f.FailNext
		f.FailNext = nil
		return nil, err
	}
	f.SignedMessages = append(f.SignedMessages, append([]byte(nil), in.Message...))
	switch k.spec {
	case kms.SpecEd25519:
		if in.Algorithm != kms.AlgEd25519SHA512 || in.MessageType != kms.MessageRaw {
			return nil, errors.New("ValidationException: ED25519_SHA_512 requires MessageType RAW")
		}
		if len(in.Message) > kms.MaxRawMessage {
			return nil, errors.New("ValidationException: message is longer than 4096 bytes")
		}
		return ed25519.Sign(k.ed, in.Message), nil
	case kms.SpecSecp256k1:
		if in.Algorithm != kms.AlgECDSASHA256 || in.MessageType != kms.MessageDigest || len(in.Message) != 32 {
			return nil, errors.New("ValidationException: ECDSA_SHA_256 on this key needs a 32-byte DIGEST")
		}
		sig := ecdsa.Sign(k.secp, in.Message)
		r, s := sig.R(), sig.S()
		rb, sb := r.Bytes(), s.Bytes()
		sBig := new(big.Int).SetBytes(sb[:])
		if f.ReturnHighS {
			sBig.Sub(secp256k1.S256().Params().N, sBig)
		}
		return asn1.Marshal(struct{ R, S *big.Int }{new(big.Int).SetBytes(rb[:]), sBig})
	}
	return nil, errors.New("InvalidKeyUsageException: not a signing key")
}

func aad(ec map[string]string) []byte {
	// asn1 cannot marshal maps; a sorted key=value encoding is enough for a fake.
	keys := make([]string, 0, len(ec))
	for k := range ec {
		keys = append(keys, k)
	}
	for i := range keys {
		for j := i + 1; j < len(keys); j++ {
			if keys[j] < keys[i] {
				keys[i], keys[j] = keys[j], keys[i]
			}
		}
	}
	var b bytes.Buffer
	for _, k := range keys {
		fmt.Fprintf(&b, "%d:%s=%d:%s;", len(k), k, len(ec[k]), ec[k])
	}
	return b.Bytes()
}

func (f *Fake) seal(k *key, plaintext []byte, ec map[string]string) []byte {
	block, _ := aes.NewCipher(k.aes)
	g, _ := cipher.NewGCM(block)
	nonce := make([]byte, g.NonceSize())
	_, _ = rand.Read(nonce)
	return g.Seal(nonce, nonce, plaintext, aad(ec))
}

func (f *Fake) GenerateDataKey(_ context.Context, keyID string, n int32, ec map[string]string) ([]byte, []byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	k, err := f.lookup(keyID, "GenerateDataKey")
	if err != nil {
		return nil, nil, err
	}
	if k.aes == nil {
		return nil, nil, errors.New("InvalidKeyUsageException: not an encryption key")
	}
	pt := make([]byte, n)
	_, _ = rand.Read(pt)
	return pt, f.seal(k, pt, ec), nil
}

func (f *Fake) Decrypt(_ context.Context, keyID string, ct []byte, ec map[string]string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	k, err := f.lookup(keyID, "Decrypt")
	if err != nil {
		return nil, err
	}
	if k.aes == nil {
		return nil, errors.New("InvalidKeyUsageException: not an encryption key")
	}
	block, _ := aes.NewCipher(k.aes)
	g, _ := cipher.NewGCM(block)
	if len(ct) < g.NonceSize() {
		return nil, errors.New("InvalidCiphertextException")
	}
	pt, err := g.Open(nil, ct[:g.NonceSize()], ct[g.NonceSize():], aad(ec))
	if err != nil {
		// Real KMS reports a wrong key or a wrong encryption context the same way.
		return nil, errors.New("InvalidCiphertextException: ciphertext, key or encryption context does not match")
	}
	return pt, nil
}

var _ kms.Client = (*Fake)(nil)
