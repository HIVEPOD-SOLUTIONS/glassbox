package lib

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"math/big"
	"os"
	"strings"
)

// Hash helpers. Hashes are written sha256:<hex>.
func SHA256Hex(b []byte) string {
	h := sha256.Sum256(b)
	return "sha256:" + fmt.Sprintf("%x", h[:])
}

// ParseHash turns sha256:<hex> into raw bytes.
func ParseHash(s string) ([]byte, error) {
	hexs, ok := strings.CutPrefix(s, "sha256:")
	if !ok || len(hexs) != 64 {
		return nil, fmt.Errorf("bad hash %q", s)
	}
	out := make([]byte, 32)
	for i := 0; i < 32; i++ {
		var v byte
		if _, err := fmt.Sscanf(hexs[2*i:2*i+2], "%02x", &v); err != nil {
			return nil, fmt.Errorf("bad hash %q", s)
		}
		out[i] = v
	}
	return out, nil
}

func HashString(b []byte) string { return fmt.Sprintf("sha256:%x", b) }

// Signer holds an Ed25519 key and its did:key.
type Signer struct {
	Priv ed25519.PrivateKey
	DID  string
}

func NewSignerFromSeed(seed []byte) *Signer {
	priv := ed25519.NewKeyFromSeed(seed)
	return &Signer{Priv: priv, DID: DIDFromPub(priv.Public().(ed25519.PublicKey))}
}

func GenerateSigner() (*Signer, error) {
	_, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		return nil, err
	}
	return &Signer{Priv: priv, DID: DIDFromPub(priv.Public().(ed25519.PublicKey))}, nil
}

// Sign returns ed25519:<base64> over msg.
func (s *Signer) Sign(msg []byte) string {
	return "ed25519:" + base64.StdEncoding.EncodeToString(ed25519.Sign(s.Priv, msg))
}

// VerifySig checks an ed25519:<base64> signature by the did:key signer.
func VerifySig(did, sig string, msg []byte) error {
	pub, err := PubFromDID(did)
	if err != nil {
		return err
	}
	raw, ok := strings.CutPrefix(sig, "ed25519:")
	if !ok {
		return errors.New("signature must start with ed25519:")
	}
	b, err := base64.StdEncoding.DecodeString(raw)
	if err != nil {
		return fmt.Errorf("bad signature encoding: %w", err)
	}
	if !ed25519.Verify(pub, msg, b) {
		return errors.New("signature does not verify")
	}
	return nil
}

// SignerFromEnv loads GLASSBOX_<ROLE>_KEY (base64 32-byte seed). With GLASSBOX_DEV_KEYS=1 and no
// key set, a deterministic dev key is derived so a local stack agrees on identities. Never use
// dev keys outside local development.
func SignerFromEnv(role string) (*Signer, error) {
	if v := os.Getenv("GLASSBOX_" + strings.ToUpper(role) + "_KEY"); v != "" {
		seed, err := base64.StdEncoding.DecodeString(v)
		if err != nil || len(seed) != ed25519.SeedSize {
			return nil, fmt.Errorf("GLASSBOX_%s_KEY must be a base64 32-byte seed", strings.ToUpper(role))
		}
		return NewSignerFromSeed(seed), nil
	}
	if os.Getenv("GLASSBOX_DEV_KEYS") == "1" {
		return DevSigner(role), nil
	}
	return nil, fmt.Errorf("no key for %s: set GLASSBOX_%s_KEY or GLASSBOX_DEV_KEYS=1 for local development", role, strings.ToUpper(role))
}

// DevSigner derives an insecure, deterministic key for a role. Local development only.
func DevSigner(role string) *Signer {
	seed := sha256.Sum256([]byte("glassbox-dev-key/" + role))
	return NewSignerFromSeed(seed[:])
}

// Roles used across services.
const (
	RoleLog       = "log"
	RoleAPI       = "api"       // signs donation and appeal records
	RoleRules     = "rules"     // signs decisions and payout approvals
	RoleGateway   = "gateway"   // signs agent.action and gateway.block
	RoleAnchor    = "anchor"    // signs checkpoint.anchor
	RolePayout    = "payout"    // payout connector, signs payout.sent
	RoleCharity   = "charity"   // charity root key, signs delegations (and Biscuit tokens)
	RoleProgLead  = "proglead"  // demo programme lead (rule approver)
	RoleInference = "inference" // inference service, signs inference.receipt
	RolePublisher = "publisher" // model publisher, signs model.manifest
)

// did:key for Ed25519: multibase base58btc of 0xed01 || pubkey.
var b58 = []byte("123456789ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz")

func DIDFromPub(pub ed25519.PublicKey) string {
	return "did:key:z" + base58Encode(append([]byte{0xed, 0x01}, pub...))
}

func PubFromDID(did string) (ed25519.PublicKey, error) {
	rest, ok := strings.CutPrefix(did, "did:key:z")
	if !ok {
		return nil, fmt.Errorf("unsupported DID %q: only did:key (ed25519) is accepted", did)
	}
	raw, err := base58Decode(rest)
	if err != nil || len(raw) != 34 || raw[0] != 0xed || raw[1] != 0x01 {
		return nil, fmt.Errorf("DID %q is not an ed25519 did:key", did)
	}
	return ed25519.PublicKey(raw[2:]), nil
}

func base58Encode(in []byte) string {
	x := new(big.Int).SetBytes(in)
	base := big.NewInt(58)
	mod := new(big.Int)
	var out []byte
	for x.Sign() > 0 {
		x.DivMod(x, base, mod)
		out = append(out, b58[mod.Int64()])
	}
	for _, c := range in {
		if c != 0 {
			break
		}
		out = append(out, b58[0])
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return string(out)
}

func base58Decode(s string) ([]byte, error) {
	x := new(big.Int)
	base := big.NewInt(58)
	for _, c := range []byte(s) {
		i := strings.IndexByte(string(b58), c)
		if i < 0 {
			return nil, errors.New("bad base58")
		}
		x.Mul(x, base)
		x.Add(x, big.NewInt(int64(i)))
	}
	out := x.Bytes()
	zeros := 0
	for zeros < len(s) && s[zeros] == '1' {
		zeros++
	}
	return append(make([]byte, zeros), out...), nil
}
