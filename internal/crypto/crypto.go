// Package crypto holds the installation key and seals provider credentials.
package crypto

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const KeyFile = "installation.key"

var ErrKeyMissing = errors.New("installation key not found")

// Keyring seals and opens values with AES-256-GCM.
type Keyring struct{ aead cipher.AEAD }

func newKeyring(key []byte) (*Keyring, error) {
	b, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	a, err := cipher.NewGCM(b)
	return &Keyring{a}, err
}

// Load reads the key from dir. It returns ErrKeyMissing if there is none.
func Load(dir string) (*Keyring, error) {
	b, err := os.ReadFile(filepath.Join(dir, KeyFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrKeyMissing
	}
	if err != nil {
		return nil, err
	}
	key, err := hex.DecodeString(strings.TrimSpace(string(b)))
	if err != nil || len(key) != 32 {
		return nil, fmt.Errorf("%s is not a 32-byte hex key", KeyFile)
	}
	return newKeyring(key)
}

// Generate writes a new random key to dir, replacing any existing key.
func Generate(dir string) (*Keyring, error) {
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return nil, err
	}
	tmp := filepath.Join(dir, KeyFile+".tmp")
	if err := os.WriteFile(tmp, []byte(hex.EncodeToString(key)+"\n"), 0o600); err != nil {
		return nil, err
	}
	if err := os.Rename(tmp, filepath.Join(dir, KeyFile)); err != nil {
		return nil, err
	}
	return newKeyring(key)
}

// Seal encrypts plaintext with a fresh nonce. aad binds the value to its
// table and column, for example "connections.key".
func (k *Keyring) Seal(plaintext []byte, aad string) ([]byte, error) {
	nonce := make([]byte, k.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	return k.aead.Seal(nonce, nonce, plaintext, []byte(aad)), nil
}

// Open decrypts a value from Seal. It fails if the data or aad changed.
func (k *Keyring) Open(sealed []byte, aad string) ([]byte, error) {
	n := k.aead.NonceSize()
	if len(sealed) < n {
		return nil, errors.New("ciphertext too short")
	}
	return k.aead.Open(nil, sealed[:n], sealed[n:], []byte(aad))
}
