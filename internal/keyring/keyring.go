// Package keyring holds the cluster master key and derives purpose keys for
// sealing secrets and signing tokens.
package keyring

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"golang.org/x/crypto/chacha20poly1305"
	"golang.org/x/crypto/hkdf"

	"github.com/mathiassol/cloudify/internal/fsutil"
)

// KeySize is the master key length.
const KeySize = 32

// Keyring derives keys from the cluster master key.
type Keyring struct {
	master []byte
	seal   []byte
	mac    []byte
}

// New builds a keyring from raw master key bytes.
func New(master []byte) (*Keyring, error) {
	if len(master) != KeySize {
		return nil, fmt.Errorf("keyring: master key must be %d bytes", KeySize)
	}
	k := &Keyring{master: append([]byte(nil), master...)}
	k.seal = derive(master, "cloudify/seal/v1")
	k.mac = derive(master, "cloudify/mac/v1")
	return k, nil
}

func derive(master []byte, info string) []byte {
	out := make([]byte, 32)
	if _, err := io.ReadFull(hkdf.New(sha256.New, master, nil, []byte(info)), out); err != nil {
		panic(err)
	}
	return out
}

// Generate returns a new random master key.
func Generate() []byte {
	b := make([]byte, KeySize)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return b
}

// LoadOrCreate reads path or creates a new key file (0600).
func LoadOrCreate(path string) (*Keyring, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		b = Generate()
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return nil, err
		}
		if err := fsutil.WriteFile(path, b, 0o600); err != nil {
			return nil, err
		}
	} else if err != nil {
		return nil, err
	}
	return New(b)
}

// Save writes master key bytes to path (used on join).
func Save(path string, master []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return fsutil.WriteFile(path, master, 0o600)
}

// Master returns a copy of the master key (for join transfer only).
func (k *Keyring) Master() []byte { return append([]byte(nil), k.master...) }

// Seal encrypts plaintext with associated data, returning base64url.
func (k *Keyring) Seal(plaintext, ad []byte) (string, error) {
	aead, err := chacha20poly1305.NewX(k.seal)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	out := aead.Seal(nonce, nonce, plaintext, ad)
	return base64.RawURLEncoding.EncodeToString(out), nil
}

// Open decrypts a Seal output.
func (k *Keyring) Open(sealed string, ad []byte) ([]byte, error) {
	raw, err := base64.RawURLEncoding.DecodeString(sealed)
	if err != nil {
		return nil, err
	}
	aead, err := chacha20poly1305.NewX(k.seal)
	if err != nil {
		return nil, err
	}
	if len(raw) < aead.NonceSize() {
		return nil, errors.New("keyring: ciphertext too short")
	}
	return aead.Open(nil, raw[:aead.NonceSize()], raw[aead.NonceSize():], ad)
}

// MAC returns HMAC-SHA256 of data under the derived MAC key.
func (k *Keyring) MAC(data []byte) []byte {
	m := hmac.New(sha256.New, k.mac)
	m.Write(data)
	return m.Sum(nil)
}

// Verify checks a MAC in constant time.
func (k *Keyring) Verify(data, mac []byte) bool { return hmac.Equal(k.MAC(data), mac) }
