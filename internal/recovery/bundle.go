// Package recovery exports a cluster's identity and state (CA, master key,
// replicated store) as one encrypted file, and rebuilds a cluster from it on
// a fresh server. Together with off-site backups of pod data, this means a
// cluster survives losing every server.
package recovery

import (
	"bytes"
	"compress/gzip"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"golang.org/x/crypto/argon2"
	"golang.org/x/crypto/chacha20poly1305"

	"github.com/mathiassol/cloudify/internal/keyring"
	"github.com/mathiassol/cloudify/internal/store"
)

// magic starts every bundle file; the version follows.
const magic = "CLOUDIFY-RECOVERY-1\n"

// Bundle is the decrypted content.
type Bundle struct {
	Format      int       `json:"format"`
	CreatedAt   time.Time `json:"createdAt"`
	ClusterName string    `json:"clusterName"`
	FromNode    string    `json:"fromNode"`
	Version     string    `json:"version"`
	MasterKey   []byte    `json:"masterKey"` // the current generation
	// Keys holds every master key generation (files from before key rotation
	// have only MasterKey, which is then generation 1).
	Keys   *keyring.Export     `json:"keys,omitempty"`
	CACert []byte              `json:"caCert"`
	CAKey  []byte              `json:"caKey"`
	Docs   []store.ExportedDoc `json:"docs"`
	// Servers the cluster had, so a restore can say what is gone.
	Servers []Server `json:"servers"`
}

// FormatFor is the bundle format for a key set: 1 while the cluster has only
// its original key (any version restores it), 2 once there are more
// generations. Versions without key rotation refuse format 2 ("format 2 is
// not supported by this version") instead of restoring the current key as
// if it were the original one and failing to open everything else.
func FormatFor(ks keyring.Export) int {
	if len(ks.Generations) > 1 {
		return 2
	}
	return 1
}

// Server is a member of the exported cluster.
type Server struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// skip lists collections that describe servers or sessions of the old
// cluster, not its configuration: they do not apply to the rebuilt one.
var skip = map[string]bool{
	"nodes":                 true, // the old servers (listed in Bundle.Servers instead)
	"join_tokens":           true,
	"join_requests":         true,
	"ssh_hosts":             true, // per-server scan results
	"ssh_removals":          true,
	"snapshots":             true, // archives lived on the old servers' disks
	"pod_sessions":          true,
	"notify_state":          true,
	"update_progress":       true, // per-server update state
	"update_nodes":          true,
	"device_codes":          true, // pending CLI logins
	"key_rotations":         true, // the old servers' rotation progress (Bundle.Keys holds the result)
	"key_rotation_requests": true,
	"key_deliveries":        true,
}

// Keep reports whether a collection belongs in a bundle.
func Keep(col string) bool {
	return !strings.HasPrefix(col, "local.") && !skip[col]
}

// argon2id parameters; stored in the file so they can change later.
type kdf struct {
	Time    uint32 `json:"t"`
	Memory  uint32 `json:"m"` // KiB
	Threads uint8  `json:"p"`
	Salt    []byte `json:"salt"`
}

type header struct {
	KDF   kdf    `json:"kdf"`
	Nonce []byte `json:"nonce"`
}

// MinPassphrase is the shortest passphrase accepted for an export.
const MinPassphrase = 12

// Seal compresses and encrypts b with a key derived from passphrase.
func Seal(b *Bundle, passphrase string) ([]byte, error) {
	if len(passphrase) < MinPassphrase {
		return nil, fmt.Errorf("the passphrase must be at least %d characters", MinPassphrase)
	}
	var plain bytes.Buffer
	zw := gzip.NewWriter(&plain)
	if err := json.NewEncoder(zw).Encode(b); err != nil {
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	h := header{KDF: kdf{Time: 3, Memory: 64 * 1024, Threads: 4, Salt: random(16)}, Nonce: random(chacha20poly1305.NonceSizeX)}
	aead, err := chacha20poly1305.NewX(deriveKey(passphrase, h.KDF))
	if err != nil {
		return nil, err
	}
	hb, _ := json.Marshal(h)
	var out bytes.Buffer
	out.WriteString(magic)
	out.Write(hb)
	out.WriteByte('\n')
	// The header is authenticated as associated data.
	out.Write(aead.Seal(nil, h.Nonce, plain.Bytes(), hb))
	return out.Bytes(), nil
}

// ErrWrongPassphrase means the file is intact but the passphrase does not open it.
var ErrWrongPassphrase = errors.New("the passphrase does not open this recovery file")

// Open decrypts a bundle file.
func Open(data []byte, passphrase string) (*Bundle, error) {
	if !bytes.HasPrefix(data, []byte(magic)) {
		return nil, errors.New("this is not a Cloudify recovery file")
	}
	rest := data[len(magic):]
	i := bytes.IndexByte(rest, '\n')
	if i < 0 {
		return nil, errors.New("recovery file is damaged (no header)")
	}
	hb, sealed := rest[:i], rest[i+1:]
	var h header
	if err := json.Unmarshal(hb, &h); err != nil || len(h.Nonce) != chacha20poly1305.NonceSizeX || len(h.KDF.Salt) == 0 {
		return nil, errors.New("recovery file is damaged (bad header)")
	}
	if h.KDF.Memory > 1<<21 || h.KDF.Time > 20 || h.KDF.Threads == 0 {
		return nil, errors.New("recovery file asks for unreasonable key derivation settings")
	}
	aead, err := chacha20poly1305.NewX(deriveKey(passphrase, h.KDF))
	if err != nil {
		return nil, err
	}
	plain, err := aead.Open(nil, h.Nonce, sealed, hb)
	if err != nil {
		return nil, ErrWrongPassphrase
	}
	zr, err := gzip.NewReader(bytes.NewReader(plain))
	if err != nil {
		return nil, err
	}
	var b Bundle
	if err := json.NewDecoder(io.LimitReader(zr, 1<<30)).Decode(&b); err != nil {
		return nil, fmt.Errorf("recovery file content: %w", err)
	}
	if b.Format != 1 && b.Format != 2 {
		return nil, fmt.Errorf("recovery file format %d is not supported by this version", b.Format)
	}
	if len(b.MasterKey) == 0 || len(b.CACert) == 0 || len(b.CAKey) == 0 {
		return nil, errors.New("recovery file has no cluster keys")
	}
	return &b, nil
}

func deriveKey(passphrase string, k kdf) []byte {
	return argon2.IDKey([]byte(passphrase), k.Salt, k.Time, k.Memory, k.Threads, chacha20poly1305.KeySize)
}

func random(n int) []byte {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return b
}
