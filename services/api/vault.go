package main

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"strings"

	"glassbox/lib"
	"glassbox/lib/kms"
)

// Vault encrypts personal data at rest with AES-256-GCM.
//
// Production: the data key is generated once by KMS (keyctl wrap-vault-key), stored only as the
// KMS-wrapped blob in GLASSBOX_VAULT_KEY_CIPHERTEXT, and unwrapped once at start with kms:Decrypt
// under the encryption context {"app":"glassbox","purpose":"vault"}. The plaintext key then lives
// in process memory only; it is never in the environment or on disk.
//
// Development: DATA_KEY (base64, 32 bytes) or GLASSBOX_DEV_KEYS=1.
type Vault struct {
	aead cipher.AEAD
	hkey []byte // derived from the data key: lets a value be found again (an email address) without keeping it in the clear
}

// Environment variables for the KMS-wrapped data key.
const (
	envVaultKMSKey     = "GLASSBOX_VAULT_KMS_KEY"
	envVaultCiphertext = "GLASSBOX_VAULT_KEY_CIPHERTEXT"
)

// VaultEncryptionContext is shared with keyctl wrap-vault-key.
func VaultEncryptionContext() map[string]string { return lib.VaultEncryptionContext() }

func NewVault() (*Vault, error) {
	return NewVaultFrom(context.Background(), os.Getenv, nil)
}

// NewVaultFrom is NewVault with the environment and the KMS client injected (tests). A nil
// client means the process-wide AWS client.
func NewVaultFrom(ctx context.Context, getenv func(string) string, kc kms.Client) (*Vault, error) {
	provider, err := kms.Selected(getenv)
	if err != nil {
		return nil, err
	}
	kmsKey := strings.TrimSpace(getenv(envVaultKMSKey))
	var key []byte
	switch {
	case provider || kmsKey != "":
		// One source of truth: no plaintext key and no dev key alongside KMS.
		if getenv("DATA_KEY") != "" {
			return nil, errors.New("DATA_KEY is set but the vault key comes from KMS: remove it, the data key must not be in the environment")
		}
		if getenv("GLASSBOX_DEV_KEYS") == "1" {
			return nil, fmt.Errorf("GLASSBOX_DEV_KEYS=1 is refused when the vault key comes from KMS")
		}
		ctB64 := strings.TrimSpace(getenv(envVaultCiphertext))
		if kmsKey == "" {
			return nil, fmt.Errorf("%s=%s but %s is not set", kms.EnvProvider, kms.ProviderAWSKMS, envVaultKMSKey)
		}
		if ctB64 == "" {
			return nil, fmt.Errorf("%s is not set (generate it once with keyctl wrap-vault-key)", envVaultCiphertext)
		}
		ct, err := base64.StdEncoding.DecodeString(ctB64)
		if err != nil || len(ct) == 0 {
			return nil, fmt.Errorf("%s is not base64", envVaultCiphertext)
		}
		if kc == nil {
			if kc, err = kms.Default(ctx); err != nil {
				return nil, err
			}
		}
		if key, err = kc.Decrypt(ctx, kmsKey, ct, VaultEncryptionContext()); err != nil {
			return nil, fmt.Errorf("unwrap vault key: %w", err)
		}
		if len(key) != 32 {
			return nil, errors.New("unwrapped vault key is not 32 bytes")
		}
		defer func() {
			for i := range key {
				key[i] = 0 // the cipher keeps its own copy of the key schedule
			}
		}()
	case getenv("DATA_KEY") != "":
		k, err := base64.StdEncoding.DecodeString(getenv("DATA_KEY"))
		if err != nil || len(k) != 32 {
			return nil, errors.New("DATA_KEY must be base64 of 32 bytes")
		}
		key = k
	case getenv("GLASSBOX_DEV_KEYS") == "1":
		h := sha256.Sum256([]byte("glassbox-dev-data-key"))
		key = h[:]
	default:
		return nil, errors.New("DATA_KEY is not set (or set GLASSBOX_DEV_KEYS=1 for local development)")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	hk := sha256.Sum256(append([]byte("glassbox-vault-lookup:"), key...))
	return &Vault{aead: aead, hkey: hk[:]}, nil
}

// Seal encrypts plaintext; aad binds the ciphertext to its row (for example the recipient id).
func (v *Vault) Seal(plaintext []byte, aad string) []byte {
	nonce := make([]byte, v.aead.NonceSize())
	_, _ = rand.Read(nonce)
	return v.aead.Seal(nonce, nonce, plaintext, []byte(aad))
}

// Hash is a keyed hash of s for one purpose: the same input always gives the same answer, so a sealed value can be looked up, but
// without the vault key it cannot be tried against a list of likely values.
func (v *Vault) Hash(purpose, s string) string {
	m := hmac.New(sha256.New, v.hkey)
	m.Write([]byte(purpose + "\x00" + s))
	return hex.EncodeToString(m.Sum(nil))
}

func (v *Vault) Open(sealed []byte, aad string) ([]byte, error) {
	n := v.aead.NonceSize()
	if len(sealed) < n {
		return nil, fmt.Errorf("ciphertext too short")
	}
	return v.aead.Open(nil, sealed[:n], sealed[n:], []byte(aad))
}
