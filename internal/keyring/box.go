package keyring

import (
	"crypto/rand"
	"errors"
	"fmt"
	"os"

	"golang.org/x/crypto/curve25519"
)

// BoxKey is a server's own X25519 key pair (keys/box.key). Its public half
// is published in the server's node record so other servers can seal a new
// master key generation to it (nacl box SealAnonymous).
type BoxKey struct {
	Public, Private [32]byte
}

// LoadOrCreateBoxKey reads the private key at path or creates it (0600).
func LoadOrCreateBoxKey(path string) (*BoxKey, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		b = make([]byte, 32)
		if _, err := rand.Read(b); err != nil {
			return nil, err
		}
		if err := Save(path, b); err != nil {
			return nil, err
		}
	} else if err != nil {
		return nil, err
	}
	if len(b) != 32 {
		return nil, fmt.Errorf("keyring: %s must hold 32 bytes", path)
	}
	k := &BoxKey{}
	copy(k.Private[:], b)
	pub, err := curve25519.X25519(k.Private[:], curve25519.Basepoint)
	if err != nil {
		return nil, err
	}
	copy(k.Public[:], pub)
	return k, nil
}
