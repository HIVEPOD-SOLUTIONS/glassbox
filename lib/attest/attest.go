// Package attest verifies AWS Nitro Enclaves attestation documents and Glassbox "aws-nitro"
// inference receipts. It is the Go twin of crates/attest: the two are written independently, share
// the JSON request and verdict, and must agree on every case in testdata/attest-vectors.json.
//
// Trust chain: the pinned AWS Nitro root certificate (G1; SHA-256 fingerprint published by AWS)
// signs the document's cabundle, which signs the leaf certificate, which signs the COSE_Sign1
// attestation document. The document carries the enclave's ed25519 public key and the hash of the
// output it attests, and the enclave key signs the inference. Verify checks all of it, plus the PCRs
// and freshness a model manifest's attestation_policy demands. See docs/attestation.md.
package attest

import (
	"crypto/sha256"
	_ "embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"fmt"
	"strings"
)

// AWSRootSHA256 is the SHA-256 of the DER of the AWS Nitro Enclaves root certificate (G1) as
// published at https://docs.aws.amazon.com/enclaves/latest/user/verify-root.html
const AWSRootSHA256 = "641a0321a3e244efe456463195d606317ed7cdcc3c1756e09893f3c68f79bb5b"

//go:embed aws_nitro_root_g1.crt
var awsRootPEM []byte

// Limits, shared with the Rust verifier.
const (
	MaxBlob           = 1024
	MaxCABundle       = 8
	MaxModuleID       = 256
	MaxDocument       = 64 * 1024
	PCRLen            = 48
	MaxFutureSkewSecs = 300
	// ReceiptDomain separates the enclave's signature over an inference from any other signature.
	ReceiptDomain = "glassbox-nitro-receipt-v1"
)

// Error is a verification failure: a stable Code (the same set as the Rust crate) and a Detail.
type Error struct {
	Code   string `json:"error"`
	Detail string `json:"detail"`
}

func (e *Error) Error() string { return e.Code + ": " + e.Detail }

func fail(code, format string, args ...any) *Error {
	return &Error{Code: code, Detail: fmt.Sprintf(format, args...)}
}

// Policy is a model manifest's attestation_policy.
type Policy struct {
	Type          string  `json:"type"`
	PCR0          string  `json:"pcr0"`
	PCR1          string  `json:"pcr1"`
	PCR2          string  `json:"pcr2"`
	PCR8          *string `json:"pcr8,omitempty"`
	MaxAgeSeconds uint64  `json:"max_age_seconds"`
}

// Attestation is the small, fixed-size part of an aws-nitro receipt.
type Attestation struct {
	Type       string  `json:"type"`
	Digest     string  `json:"digest"`
	EnclaveKey string  `json:"enclave_key"`
	EnclaveSig string  `json:"enclave_sig"`
	PCR0       string  `json:"pcr0"`
	PCR1       string  `json:"pcr1"`
	PCR2       string  `json:"pcr2"`
	PCR8       *string `json:"pcr8,omitempty"`
}

// Receipt holds the fields of an inference receipt the attestation binds.
type Receipt struct {
	ModelDigest string      `json:"model_digest"`
	InputHash   string      `json:"input_hash"`
	OutputHash  string      `json:"output_hash"`
	Attestation Attestation `json:"attestation"`
}

// Expect are extra values to compare with the document, for callers with no receipt.
type Expect struct {
	UserDataHex  *string `json:"user_data_hex,omitempty"`
	PublicKeyHex *string `json:"public_key_hex,omitempty"`
	NonceHex     *string `json:"nonce_hex,omitempty"`
}

// Request is one verification, as JSON the browser and the vectors share.
type Request struct {
	DocumentB64 string `json:"document_b64"`
	// RootPEM is the trusted root. Nil means the pinned AWS Nitro root; set it only in tests.
	RootPEM *string `json:"root_pem,omitempty"`
	// Now is Unix seconds: the moment the document is judged at (certificate validity, freshness).
	Now     int64    `json:"now"`
	Policy  *Policy  `json:"policy,omitempty"`
	Receipt *Receipt `json:"receipt,omitempty"`
	Expect  *Expect  `json:"expect,omitempty"`
}

// Summary is what a successful verification established, and which checks ran.
type Summary struct {
	ModuleID       string            `json:"module_id"`
	TimestampMS    uint64            `json:"timestamp_ms"`
	PCRs           map[string]string `json:"pcrs"`
	PublicKeyHex   *string           `json:"public_key_hex"`
	UserDataHex    *string           `json:"user_data_hex"`
	NonceHex       *string           `json:"nonce_hex"`
	DocumentDigest string            `json:"document_digest"`
	RootSHA256     string            `json:"root_sha256"`
	ChainChecked   bool              `json:"chain_checked"`
	PolicyChecked  bool              `json:"policy_checked"`
	ReceiptChecked bool              `json:"receipt_checked"`
}

// PEMToDER returns the DER of the first certificate in pemText.
func PEMToDER(pemText []byte) ([]byte, error) {
	for {
		var b *pem.Block
		b, pemText = pem.Decode(pemText)
		if b == nil {
			return nil, fmt.Errorf("no CERTIFICATE block")
		}
		if b.Type == "CERTIFICATE" {
			return b.Bytes, nil
		}
	}
}

// PinnedRootDER is the embedded AWS Nitro root, after checking it against the published fingerprint.
func PinnedRootDER() ([]byte, error) {
	der, err := PEMToDER(awsRootPEM)
	if err != nil {
		return nil, fail("root_pin_failed", "embedded root is not valid PEM")
	}
	sum := sha256.Sum256(der)
	if hex.EncodeToString(sum[:]) != AWSRootSHA256 {
		return nil, fail("root_pin_failed", "embedded root does not match the published fingerprint")
	}
	return der, nil
}

// PinnedRootPEM is the PEM text of the embedded AWS root (for display and tests).
func PinnedRootPEM() string { return string(awsRootPEM) }

// DigestOf is the content address of a COSE document: sha256:<hex>.
func DigestOf(doc []byte) string {
	s := sha256.Sum256(doc)
	return "sha256:" + hex.EncodeToString(s[:])
}

// ReceiptMessage is what the enclave key signs: it binds model, input and output.
func ReceiptMessage(r Receipt) []byte {
	return []byte(ReceiptDomain + "\n" + r.ModelDigest + "\n" + r.InputHash + "\n" + r.OutputHash)
}

func unhex(s string) ([]byte, bool) {
	b, err := hex.DecodeString(s)
	return b, err == nil && hex.EncodeToString(b) == s
}

func b64(s string) ([]byte, error) { return base64.StdEncoding.DecodeString(strings.TrimSpace(s)) }
