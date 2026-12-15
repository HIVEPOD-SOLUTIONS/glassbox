package lib

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"math/big"
	"os"
	"strings"
	"time"

	"glassbox/lib/kms"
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

// Signer holds an Ed25519 identity: a did:key plus either a local private key (Priv) or a KMS key
// that signs remotely (Priv is then nil and the private key never exists in this process).
type Signer struct {
	Priv ed25519.PrivateKey
	DID  string

	remote remoteSigner // set for KMS-backed signers
}

type remoteSigner interface {
	Sign(ctx context.Context, msg []byte) ([]byte, error)
}

// signTimeout bounds a remote signature that arrives with no deadline.
const signTimeout = 15 * time.Second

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

// Sign returns ed25519:<base64> over msg. It exists for local keys (tests, development); it
// panics for a KMS-backed signer, which can fail. Production code uses SignE.
func (s *Signer) Sign(msg []byte) string {
	if s.remote != nil {
		panic("lib: Signer.Sign called on a KMS-backed signer; use SignE")
	}
	return "ed25519:" + base64.StdEncoding.EncodeToString(ed25519.Sign(s.Priv, msg))
}

// SignE is Sign with an error: KMS can be unreachable, deny the call or refuse a message
// (kms.ErrMessageTooLarge above 4096 bytes). Local keys never fail and produce the same bytes
// as Sign.
func (s *Signer) SignE(msg []byte) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), signTimeout)
	defer cancel()
	return s.SignContext(ctx, msg)
}

// SignContext is SignE with a caller-supplied context.
func (s *Signer) SignContext(ctx context.Context, msg []byte) (string, error) {
	if s.remote == nil {
		if len(s.Priv) != ed25519.PrivateKeySize {
			return "", errors.New("signer has no key")
		}
		return s.Sign(msg), nil
	}
	sig, err := s.remote.Sign(ctx, msg)
	if err != nil {
		return "", fmt.Errorf("sign as %s: %w", s.DID, err)
	}
	return "ed25519:" + base64.StdEncoding.EncodeToString(sig), nil
}

// IsRemote reports whether the private key lives in KMS.
func (s *Signer) IsRemote() bool { return s.remote != nil }

// VerifySig checks a record signature by the did:key signer: ed25519:<base64> for an ed25519 key, or
// webauthn-es256:<base64> for a passkey (see webauthnsig.go).
func VerifySig(did, sig string, msg []byte) error {
	if strings.HasPrefix(sig, WebAuthnSigPrefix) {
		return verifyWebAuthnES256(did, sig, msg)
	}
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

// MainnetChainID is the ME mainnet's chain id. Keys held in the environment (dev keys, seed
// variables, raw hex chain keys) are refused when ME_CHAIN_ID equals it: mainnet keys live in KMS.
const MainnetChainID = "me-chain"

// onMainnet reports whether the environment is configured for the ME mainnet.
func onMainnet(getenv func(string) string) bool {
	return strings.TrimSpace(getenv("ME_CHAIN_ID")) == MainnetChainID
}

// OnMainnet is onMainnet for other packages.
func OnMainnet(getenv func(string) string) bool { return onMainnet(getenv) }

// devKeysRefused says why GLASSBOX_DEV_KEYS=1 cannot be used with this configuration. Dev keys are
// derived from the role name, so anyone can compute them and sign a payout approval; they are for a
// local stack and for testnets. They are refused wherever real money is configured: a mobile-money
// provider in production mode, or the ME mainnet.
func devKeysRefused(getenv func(string) string) error {
	for _, v := range []string{"MPESA_ENV", "MTN_ENV", "FLW_ENV", "PAYSTACK_ENV"} {
		if strings.TrimSpace(getenv(v)) == "production" {
			return fmt.Errorf("GLASSBOX_DEV_KEYS=1 is refused when %s=production: dev keys are public, so anyone could sign a payout approval", v)
		}
	}
	if onMainnet(getenv) {
		return errors.New("GLASSBOX_DEV_KEYS=1 is refused when ME_CHAIN_ID is the ME mainnet (me-chain): dev keys are public")
	}
	return nil
}

// SignerFromEnv builds the signer for a role.
//
// With GLASSBOX_KEY_PROVIDER unset it loads GLASSBOX_<ROLE>_KEY (base64 32-byte seed); with
// GLASSBOX_DEV_KEYS=1 and no key set, a deterministic dev key is derived so a local stack agrees
// on identities. Never use dev keys outside local development.
//
// With GLASSBOX_KEY_PROVIDER=aws-kms the key is GLASSBOX_<ROLE>_KMS_KEY and every local source is
// refused; see SignerFromConfig.
func SignerFromEnv(role string) (*Signer, error) {
	return SignerFromConfig(context.Background(), role, os.Getenv, nil)
}

// SignerFromConfig is SignerFromEnv with the environment and the KMS client injected (tests).
// A nil client means the process-wide AWS client.
func SignerFromConfig(ctx context.Context, role string, getenv func(string) string, kc kms.Client) (*Signer, error) {
	up := strings.ToUpper(role)
	keyVar, kmsVar := "GLASSBOX_"+up+"_KEY", "GLASSBOX_"+up+"_KMS_KEY"
	useKMS, err := kms.Selected(getenv)
	if err != nil {
		return nil, err
	}
	if !useKMS {
		if getenv(kmsVar) != "" {
			return nil, fmt.Errorf("%s is set but %s is not %q: refusing to ignore it and fall back to a local key", kmsVar, kms.EnvProvider, kms.ProviderAWSKMS)
		}
		if v := getenv(keyVar); v != "" {
			if onMainnet(getenv) {
				return nil, fmt.Errorf("%s is refused when ME_CHAIN_ID is the ME mainnet (%s): use AWS KMS (%s=%s and %s)", keyVar, MainnetChainID, kms.EnvProvider, kms.ProviderAWSKMS, kmsVar)
			}
			seed, err := base64.StdEncoding.DecodeString(v)
			if err != nil || len(seed) != ed25519.SeedSize {
				return nil, fmt.Errorf("%s must be a base64 32-byte seed", keyVar)
			}
			return NewSignerFromSeed(seed), nil
		}
		if getenv("GLASSBOX_DEV_KEYS") == "1" {
			if err := devKeysRefused(getenv); err != nil {
				return nil, err
			}
			return DevSigner(role), nil
		}
		return nil, fmt.Errorf("no key for %s: set %s or GLASSBOX_DEV_KEYS=1 for local development", role, keyVar)
	}

	// KMS mode: one source of truth, no fallback of any kind.
	if getenv("GLASSBOX_DEV_KEYS") == "1" {
		return nil, fmt.Errorf("GLASSBOX_DEV_KEYS=1 is refused when %s=%s: dev keys are public", kms.EnvProvider, kms.ProviderAWSKMS)
	}
	if getenv(keyVar) != "" {
		return nil, fmt.Errorf("%s is set but %s=%s: remove it, private keys must not be in the environment", keyVar, kms.EnvProvider, kms.ProviderAWSKMS)
	}
	keyID := strings.TrimSpace(getenv(kmsVar))
	if keyID == "" {
		return nil, fmt.Errorf("%s=%s but %s is not set for role %s", kms.EnvProvider, kms.ProviderAWSKMS, kmsVar, role)
	}
	if kc == nil {
		if kc, err = kms.Default(ctx); err != nil {
			return nil, err
		}
	}
	if role == RoleCharity {
		// The Biscuit library signs only with an in-memory ed25519 key, so this one key is KMS
		// envelope-encrypted at rest instead (see CharitySignerFromKMS).
		ct := strings.TrimSpace(getenv(EnvCharitySeedCiphertext))
		if ct == "" {
			return nil, fmt.Errorf("%s=%s but %s is not set (generate it with keyctl wrap-charity-seed)", kms.EnvProvider, kms.ProviderAWSKMS, EnvCharitySeedCiphertext)
		}
		return CharitySignerFromKMS(ctx, kc, keyID, ct)
	}
	return NewKMSSigner(ctx, kc, keyID)
}

// NewKMSSigner builds an Ed25519 signer whose private key lives in KMS. The did:key comes from
// the key's public key, fetched once here; it fails if the key is unreadable or not an Ed25519
// signing key.
func NewKMSSigner(ctx context.Context, kc kms.Client, keyID string) (*Signer, error) {
	k, err := kms.NewEd25519Key(ctx, kc, keyID)
	if err != nil {
		return nil, err
	}
	return &Signer{DID: DIDFromPub(k.Public()), remote: k}, nil
}

// VaultEncryptionContext is bound to the wrapped vault data key (services/api/vault.go); a blob
// wrapped for another purpose, or by another application, will not decrypt as the vault key.
func VaultEncryptionContext() map[string]string {
	return map[string]string{"app": "glassbox", "purpose": "vault"}
}

// EnvCharitySeedCiphertext holds the KMS-wrapped charity root seed (base64).
const EnvCharitySeedCiphertext = "GLASSBOX_CHARITY_SEED_CIPHERTEXT"

// CharityEncryptionContext is bound to the wrapped charity seed; a blob wrapped for any other
// purpose will not decrypt.
func CharityEncryptionContext() map[string]string {
	return map[string]string{"app": "glassbox", "purpose": "charity-root-seed"}
}

// CharitySignerFromKMS unwraps the charity root seed with kms:Decrypt and returns a local
// signer. The Biscuit root key must be an in-memory ed25519 key (biscuit-go signs with
// ed25519.Sign on a concrete key), so for this one key KMS protects the seed at rest but the
// seed is in process memory while the service runs.
func CharitySignerFromKMS(ctx context.Context, kc kms.Client, keyID, ciphertextB64 string) (*Signer, error) {
	ct, err := base64.StdEncoding.DecodeString(ciphertextB64)
	if err != nil || len(ct) == 0 {
		return nil, fmt.Errorf("%s is not base64", EnvCharitySeedCiphertext)
	}
	seed, err := kc.Decrypt(ctx, keyID, ct, CharityEncryptionContext())
	if err != nil {
		return nil, fmt.Errorf("unwrap charity seed: %w", err)
	}
	defer func() {
		for i := range seed {
			seed[i] = 0
		}
	}()
	if len(seed) != ed25519.SeedSize {
		return nil, errors.New("unwrapped charity seed is not 32 bytes")
	}
	return NewSignerFromSeed(seed), nil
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
	RoleChainSync = "chainsync" // services/chainsync, signs treasury.admin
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
