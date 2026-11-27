// Package kms is Glassbox's thin layer over AWS KMS. Production keys live in KMS and are used
// only through kms:Sign (record, checkpoint, approval and chain-transaction signatures) or, for
// the two secrets that must exist in process memory, kms:Decrypt of a wrapped blob (the vault
// data key and the Biscuit root seed).
//
// Everything above this package talks to the small Client interface, so tests inject a fake
// (see package kmstest) and nothing in this repository ever calls AWS from a test.
package kms

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
)

// Environment names shared by every service.
const (
	// EnvProvider selects where keys come from. Unset (or "local") is today's behaviour: seeds in
	// GLASSBOX_<ROLE>_KEY, or dev keys. "aws-kms" puts every private key in AWS KMS.
	EnvProvider    = "GLASSBOX_KEY_PROVIDER"
	ProviderLocal  = "local"
	ProviderAWSKMS = "aws-kms"
)

// Key specs, signing algorithms and message types, as AWS spells them.
const (
	SpecEd25519   = "ECC_NIST_EDWARDS25519"
	SpecSecp256k1 = "ECC_SECG_P256K1"

	AlgEd25519SHA512 = "ED25519_SHA_512" // pure Ed25519 (RFC 8032), the signature lib.VerifySig checks
	AlgECDSASHA256   = "ECDSA_SHA_256"

	MessageRaw    = "RAW"
	MessageDigest = "DIGEST"

	UsageSignVerify = "SIGN_VERIFY"
)

// MaxRawMessage is KMS's limit for a RAW message: "Messages can be 0-4096 bytes". Larger inputs
// are rejected by KMS itself; the Ed25519 key refuses them first with ErrMessageTooLarge.
const MaxRawMessage = 4096

// ErrMessageTooLarge means a message cannot be signed with an Ed25519 KMS key because KMS only
// accepts RAW messages up to MaxRawMessage bytes. There is deliberately no fallback (hashing
// first would change the signature, and signing locally would need a key outside KMS).
var ErrMessageTooLarge = errors.New("message exceeds the 4096-byte AWS KMS RAW signing limit")

// Selected reports whether keys come from AWS KMS. An unknown provider is an error, so a typo
// can never silently select local keys.
func Selected(getenv func(string) string) (bool, error) {
	switch p := strings.TrimSpace(getenv(EnvProvider)); p {
	case "", ProviderLocal:
		return false, nil
	case ProviderAWSKMS:
		return true, nil
	default:
		return false, fmt.Errorf("%s must be %q or %q, got %q", EnvProvider, ProviderAWSKMS, ProviderLocal, p)
	}
}

// SignInput is one kms:Sign request.
type SignInput struct {
	KeyID       string
	Algorithm   string // Alg*
	MessageType string // Message*
	Message     []byte
}

// PublicKeyInfo is what kms:GetPublicKey returns, reduced to what we check.
type PublicKeyInfo struct {
	KeyID             string // the key's ARN
	KeySpec           string
	KeyUsage          string
	SigningAlgorithms []string
	SPKI              []byte // DER SubjectPublicKeyInfo
}

// Client is the subset of KMS that Glassbox uses. Note what is absent: no CreateKey, no
// ScheduleKeyDeletion, no key policy calls and no Encrypt (wrapped blobs come from
// GenerateDataKey).
type Client interface {
	Sign(ctx context.Context, in SignInput) ([]byte, error)
	GetPublicKey(ctx context.Context, keyID string) (PublicKeyInfo, error)
	Decrypt(ctx context.Context, keyID string, ciphertext []byte, encryptionContext map[string]string) ([]byte, error)
	GenerateDataKey(ctx context.Context, keyID string, numBytes int32, encryptionContext map[string]string) (plaintext, ciphertext []byte, err error)
}

var (
	defMu sync.Mutex
	def   Client
)

// Default returns the process-wide AWS client, created on first use from the default credential
// chain (environment, shared config, IRSA web identity, ECS or EC2 role).
func Default(ctx context.Context) (Client, error) {
	defMu.Lock()
	defer defMu.Unlock()
	if def != nil {
		return def, nil
	}
	c, err := NewAWS(ctx)
	if err != nil {
		return nil, err
	}
	def = c
	return def, nil
}

// SetDefault replaces the process-wide client (tests; nil resets it).
func SetDefault(c Client) {
	defMu.Lock()
	def = c
	defMu.Unlock()
}
