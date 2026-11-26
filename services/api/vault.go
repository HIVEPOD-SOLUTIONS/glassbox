package main

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
)

// Vault encrypts personal data at rest with AES-256-GCM. In production the data key is wrapped
// by a KMS and unwrapped at start; here it is read from DATA_KEY (base64, 32 bytes).
type Vault struct{ aead cipher.AEAD }

func NewVault() (*Vault, error) {
	var key []byte
	if v := os.Getenv("DATA_KEY"); v != "" {
		k, err := base64.StdEncoding.DecodeString(v)
		if err != nil || len(k) != 32 {
			return nil, errors.New("DATA_KEY must be base64 of 32 bytes")
		}
		key = k
	} else if os.Getenv("GLASSBOX_DEV_KEYS") == "1" {
		h := sha256.Sum256([]byte("glassbox-dev-data-key"))
		key = h[:]
	} else {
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
	return &Vault{aead: aead}, nil
}

// Seal encrypts plaintext; aad binds the ciphertext to its row (for example the recipient id).
func (v *Vault) Seal(plaintext []byte, aad string) []byte {
	nonce := make([]byte, v.aead.NonceSize())
	_, _ = rand.Read(nonce)
	return v.aead.Seal(nonce, nonce, plaintext, []byte(aad))
}

func (v *Vault) Open(sealed []byte, aad string) ([]byte, error) {
	n := v.aead.NonceSize()
	if len(sealed) < n {
		return nil, fmt.Errorf("ciphertext too short")
	}
	return v.aead.Open(nil, sealed[:n], sealed[n:], []byte(aad))
}
