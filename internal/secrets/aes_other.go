//go:build !windows

package secrets

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"os"
	"path/filepath"
)

// On systems without DPAPI, values are sealed with AES-256-GCM under a key file readable only by this user.
// BlondieBuilder targets Windows; this keeps development and tests working elsewhere.
type aesGCM struct{ aead cipher.AEAD }

func newProtector(entropy []byte, dataDir string) (Protector, error) {
	keyPath := filepath.Join(dataDir, "vault.key")
	key, err := os.ReadFile(keyPath)
	if err != nil || len(key) != 32 {
		key = make([]byte, 32)
		if _, err := rand.Read(key); err != nil {
			return nil, err
		}
		if err := os.WriteFile(keyPath, key, 0o600); err != nil {
			return nil, err
		}
	}
	sum := sha256.Sum256(append(key, entropy...))
	block, err := aes.NewCipher(sum[:])
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return aesGCM{aead}, nil
}

func (a aesGCM) Protect(plain []byte) ([]byte, error) {
	nonce := make([]byte, a.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	return a.aead.Seal(nonce, nonce, plain, nil), nil
}

func (a aesGCM) Unprotect(b []byte) ([]byte, error) {
	n := a.aead.NonceSize()
	if len(b) < n {
		return nil, errors.New("blob too short")
	}
	return a.aead.Open(nil, b[:n], b[n:], nil)
}
