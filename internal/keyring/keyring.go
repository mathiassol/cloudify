// Package keyring holds the cluster master key and derives purpose keys for
// sealing secrets and signing tokens.
//
// The master key has generations. Generation 1 is the cluster's original key
// (keys/master.key); a key rotation adds generation 2, 3, ... (keys/master-N.key).
// Seal always uses the current generation and tags its output with it
// ("g2.<base64>"); generation 1 output stays untagged, exactly as before, so
// servers on older versions keep reading it. Open picks the generation from
// the tag, so values sealed under any held generation stay readable.
//
// MAC uses the current generation. Verify accepts the current one, a pending
// one (held, about to become current) and, during a transition, the previous
// one: from MACFloor up. Once every server uses the new generation the floor
// moves up and the old key stops verifying anything.
package keyring

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"golang.org/x/crypto/chacha20poly1305"
	"golang.org/x/crypto/hkdf"

	"github.com/mathiassol/cloudify/internal/fsutil"
)

// KeySize is the master key length.
const KeySize = 32

// stateFile records which generation is current (no key material).
const stateFile = "keyring.json"

// Generation is one master key and its number (key material: never log it).
type Generation struct {
	Gen int    `json:"gen"`
	Key []byte `json:"key"`
}

// Export is everything another server needs to hold the same keys: every
// generation and which one is current. It contains key material and only
// travels sealed (join bundles, recovery files).
type Export struct {
	Generations []Generation `json:"generations"`
	Current     int          `json:"current"`
	Pending     int          `json:"pending,omitempty"`
	MACFloor    int          `json:"macFloor,omitempty"`
}

type state struct {
	Current  int `json:"current"`
	Pending  int `json:"pending,omitempty"`
	MACFloor int `json:"macFloor"`
}

type gen struct {
	n      int
	master []byte
	seal   []byte
	mac    []byte
	id     string
}

func newGen(n int, master []byte) (*gen, error) {
	if len(master) != KeySize {
		return nil, fmt.Errorf("keyring: master key must be %d bytes", KeySize)
	}
	m := append([]byte(nil), master...)
	return &gen{n: n, master: m, seal: derive(m, "cloudify/seal/v1"), mac: derive(m, "cloudify/mac/v1"), id: KeyID(m)}, nil
}

// Keyring derives keys from the cluster master key generations. It is safe
// for concurrent use; rotation changes it in place.
type Keyring struct {
	mu      sync.RWMutex
	dir     string // keys folder ("" = memory only)
	gens    map[int]*gen
	current int
	pending int // held, not yet current (0 = none)
	floor   int // lowest generation Verify accepts
	epoch   atomic.Uint64
}

// New builds an in-memory keyring holding master as generation 1.
func New(master []byte) (*Keyring, error) {
	g, err := newGen(1, master)
	if err != nil {
		return nil, err
	}
	return &Keyring{gens: map[int]*gen{1: g}, current: 1, floor: 1}, nil
}

func derive(master []byte, info string) []byte {
	out := make([]byte, 32)
	if _, err := io.ReadFull(hkdf.New(sha256.New, master, nil, []byte(info)), out); err != nil {
		panic(err)
	}
	return out
}

// KeyID is a short public fingerprint of a master key (not key material), so
// servers can tell whether they hold the same key.
func KeyID(master []byte) string { return hex.EncodeToString(derive(master, "cloudify/key-id/v1")[:8]) }

// Generate returns a new random master key.
func Generate() []byte {
	b := make([]byte, KeySize)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return b
}

func genFile(dir string, n int) string {
	if n == 1 {
		return filepath.Join(dir, "master.key")
	}
	return filepath.Join(dir, "master-"+strconv.Itoa(n)+".key")
}

// LoadOrCreate reads the keys folder holding path (keys/master.key), creating
// generation 1 (0600) when it does not exist, and loads every generation.
func LoadOrCreate(path string) (*Keyring, error) {
	dir := filepath.Dir(path)
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		b = Generate()
		if err := Save(path, b); err != nil {
			return nil, err
		}
	} else if err != nil {
		return nil, err
	}
	k, err := New(b)
	if err != nil {
		return nil, err
	}
	k.dir = dir
	files, _ := filepath.Glob(filepath.Join(dir, "master-*.key"))
	for _, f := range files {
		n, err := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(filepath.Base(f), "master-"), ".key"))
		if err != nil || n < 2 {
			continue
		}
		raw, err := os.ReadFile(f)
		if err != nil {
			return nil, err
		}
		g, err := newGen(n, raw)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", f, err)
		}
		k.gens[n] = g
	}
	if raw, err := os.ReadFile(filepath.Join(dir, stateFile)); err == nil {
		var s state
		if err := json.Unmarshal(raw, &s); err != nil {
			return nil, fmt.Errorf("keyring: %s: %w", stateFile, err)
		}
		if k.gens[s.Current] == nil {
			return nil, fmt.Errorf("keyring: generation %d is current but %s is missing", s.Current, filepath.Base(genFile(dir, s.Current)))
		}
		k.current, k.floor = s.Current, s.MACFloor
		if s.Pending == s.Current+1 && k.gens[s.Pending] != nil {
			k.pending = s.Pending
		}
		if k.floor < 1 || k.floor > k.current {
			k.floor = k.current
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	return k, nil
}

// Save writes master key bytes to path (0600).
func Save(path string, master []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return fsutil.WriteFile(path, master, 0o600)
}

// WriteExport writes every generation of e and its state into a keys folder
// (a server joining or being restored from a recovery file).
func WriteExport(dir string, e Export) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	held := map[int]bool{}
	for _, g := range e.Generations {
		if g.Gen < 1 || len(g.Key) != KeySize {
			return fmt.Errorf("keyring: invalid generation %d", g.Gen)
		}
		if err := fsutil.WriteFile(genFile(dir, g.Gen), g.Key, 0o600); err != nil {
			return err
		}
		held[g.Gen] = true
	}
	if !held[1] || !held[e.Current] {
		return errors.New("keyring: the key set lacks generation 1 or its current generation")
	}
	s := state{Current: e.Current, MACFloor: e.MACFloor}
	if e.Pending == e.Current+1 && held[e.Pending] {
		s.Pending = e.Pending
	}
	if s.MACFloor < 1 || s.MACFloor > s.Current {
		s.MACFloor = s.Current
	}
	b, _ := json.Marshal(s)
	return fsutil.WriteFile(filepath.Join(dir, stateFile), b, 0o600)
}

// persist writes the state file (callers hold k.mu).
func (k *Keyring) persist() error {
	if k.dir == "" {
		return nil
	}
	b, _ := json.Marshal(state{Current: k.current, Pending: k.pending, MACFloor: k.floor})
	return fsutil.WriteFile(filepath.Join(k.dir, stateFile), b, 0o600)
}

// Master returns a copy of the current generation's key. Only for handing the
// key to a joining server on an older version (it knows one key only).
func (k *Keyring) Master() []byte {
	k.mu.RLock()
	defer k.mu.RUnlock()
	return append([]byte(nil), k.gens[k.current].master...)
}

// Root returns a copy of the oldest held key (generation 1), for values that
// must stay the same across rotations (the SSH gateway's host key).
func (k *Keyring) Root() []byte {
	k.mu.RLock()
	defer k.mu.RUnlock()
	low := 0
	for n := range k.gens {
		if low == 0 || n < low {
			low = n
		}
	}
	return append([]byte(nil), k.gens[low].master...)
}

// Export returns every generation and the current state (key material).
func (k *Keyring) Export() Export {
	k.mu.RLock()
	defer k.mu.RUnlock()
	e := Export{Current: k.current, Pending: k.pending, MACFloor: k.floor}
	for _, g := range k.sortedLocked() {
		e.Generations = append(e.Generations, Generation{Gen: g.n, Key: append([]byte(nil), g.master...)})
	}
	return e
}

func (k *Keyring) sortedLocked() []*gen {
	out := make([]*gen, 0, len(k.gens))
	for _, g := range k.gens {
		out = append(out, g)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].n < out[j].n })
	return out
}

// Key returns a copy of generation n's key and its id (key material).
func (k *Keyring) Key(n int) ([]byte, string, bool) {
	k.mu.RLock()
	defer k.mu.RUnlock()
	g := k.gens[n]
	if g == nil {
		return nil, "", false
	}
	return append([]byte(nil), g.master...), g.id, true
}

// Current returns the current generation and its key id.
func (k *Keyring) Current() (int, string) {
	k.mu.RLock()
	defer k.mu.RUnlock()
	return k.current, k.gens[k.current].id
}

// Pending returns the pending generation and its key id (0, "" when none).
func (k *Keyring) Pending() (int, string) {
	k.mu.RLock()
	defer k.mu.RUnlock()
	if k.pending == 0 {
		return 0, ""
	}
	return k.pending, k.gens[k.pending].id
}

// MACFloor returns the lowest generation Verify accepts.
func (k *Keyring) MACFloor() int {
	k.mu.RLock()
	defer k.mu.RUnlock()
	return k.floor
}

// Epoch changes whenever the keyring does (callers caching derived keys).
func (k *Keyring) Epoch() uint64 { return k.epoch.Load() }

// AddPending stores key as generation n, the one after the current, without
// making it current: Verify accepts it, Seal and MAC do not use it yet. A
// different key for the same pending generation replaces it (a restarted
// rotation): nothing was ever sealed or signed with a pending key.
func (k *Keyring) AddPending(n int, key []byte) error {
	g, err := newGen(n, key)
	if err != nil {
		return err
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	if n != k.current+1 {
		return fmt.Errorf("keyring: generation %d cannot follow the current generation %d", n, k.current)
	}
	if old := k.gens[n]; old == nil || old.id != g.id {
		if k.dir != "" {
			if err := fsutil.WriteFile(genFile(k.dir, n), key, 0o600); err != nil {
				return err
			}
		}
		k.gens[n] = g
	}
	if k.pending == n {
		return nil
	}
	k.pending = n
	defer k.epoch.Add(1)
	return k.persist()
}

// Promote makes the pending generation n current. Verify keeps accepting the
// previous one until Settle.
func (k *Keyring) Promote(n int) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	if n == k.current {
		return nil
	}
	if n != k.pending {
		return fmt.Errorf("keyring: generation %d is not pending", n)
	}
	k.current, k.pending = n, 0
	defer k.epoch.Add(1)
	return k.persist()
}

// Settle ends a transition: Verify accepts only generation n (the current one)
// and later ones from then on.
func (k *Keyring) Settle(n int) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	if n != k.current || k.floor >= n {
		return nil
	}
	k.floor = n
	defer k.epoch.Add(1)
	return k.persist()
}

// tag prefixes sealed values of generation 2 and later. Base64url never
// contains '.', so untagged (generation 1) values are unambiguous.
func tag(n int) string { return "g" + strconv.Itoa(n) + "." }

// GenOf returns the generation a sealed value was made with (0 if malformed).
func GenOf(sealed string) int {
	n, _, ok := splitTag(sealed)
	if !ok {
		return 0
	}
	return n
}

func splitTag(sealed string) (int, string, bool) {
	dot := strings.IndexByte(sealed, '.')
	if dot < 0 {
		return 1, sealed, true
	}
	if !strings.HasPrefix(sealed, "g") {
		return 0, "", false
	}
	n, err := strconv.Atoi(sealed[1:dot])
	if err != nil || n < 2 {
		return 0, "", false
	}
	return n, sealed[dot+1:], true
}

// Seal encrypts plaintext with associated data under the current generation.
func (k *Keyring) Seal(plaintext, ad []byte) (string, error) {
	k.mu.RLock()
	g := k.gens[k.current]
	k.mu.RUnlock()
	aead, err := chacha20poly1305.NewX(g.seal)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	out := base64.RawURLEncoding.EncodeToString(aead.Seal(nonce, nonce, plaintext, ad))
	if g.n > 1 {
		out = tag(g.n) + out
	}
	return out, nil
}

// ErrUnknownGeneration: the value was sealed with a key this server lacks.
var ErrUnknownGeneration = errors.New("keyring: sealed with a key generation this server does not hold")

// Open decrypts a Seal output of any held generation.
func (k *Keyring) Open(sealed string, ad []byte) ([]byte, error) {
	n, body, ok := splitTag(sealed)
	if !ok {
		return nil, errors.New("keyring: malformed sealed value")
	}
	k.mu.RLock()
	g := k.gens[n]
	k.mu.RUnlock()
	if g == nil {
		return nil, ErrUnknownGeneration
	}
	raw, err := base64.RawURLEncoding.DecodeString(body)
	if err != nil {
		return nil, err
	}
	aead, err := chacha20poly1305.NewX(g.seal)
	if err != nil {
		return nil, err
	}
	if len(raw) < aead.NonceSize() {
		return nil, errors.New("keyring: ciphertext too short")
	}
	return aead.Open(nil, raw[:aead.NonceSize()], raw[aead.NonceSize():], ad)
}

func mac(key, data []byte) []byte {
	m := hmac.New(sha256.New, key)
	m.Write(data)
	return m.Sum(nil)
}

// MAC returns HMAC-SHA256 of data under the current generation's MAC key.
func (k *Keyring) MAC(data []byte) []byte {
	k.mu.RLock()
	g := k.gens[k.current]
	k.mu.RUnlock()
	return mac(g.mac, data)
}

// acceptedLocked lists the generations Verify accepts, current first.
func (k *Keyring) acceptedLocked() []*gen {
	out := []*gen{k.gens[k.current]}
	if k.pending != 0 {
		out = append(out, k.gens[k.pending])
	}
	for n := k.current - 1; n >= k.floor; n-- {
		if g := k.gens[n]; g != nil {
			out = append(out, g)
		}
	}
	return out
}

// MACs returns the MAC of data under every accepted generation, the current
// one first (for protocols that cache a derived key, like mesh discovery).
func (k *Keyring) MACs(data []byte) [][]byte {
	k.mu.RLock()
	gs := k.acceptedLocked()
	k.mu.RUnlock()
	out := make([][]byte, 0, len(gs))
	for _, g := range gs {
		out = append(out, mac(g.mac, data))
	}
	return out
}

// Verify checks a MAC in constant time against every accepted generation.
func (k *Keyring) Verify(data, sum []byte) bool {
	ok := false
	for _, m := range k.MACs(data) {
		if hmac.Equal(m, sum) {
			ok = true
		}
	}
	return ok
}
