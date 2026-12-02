// Package ids generates random and time-sortable identifiers.
package ids

import (
	"crypto/rand"
	"encoding/base32"
	"encoding/binary"
	"strings"
	"time"
)

var enc = base32.NewEncoding("0123456789abcdefghjkmnpqrstvwxyz").WithPadding(base32.NoPadding)

// New returns a random 16-char lowercase id (80 bits).
func New() string { return Random(10) }

// Random returns base32 of n random bytes.
func Random(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return enc.EncodeToString(b)
}

// Sortable returns a time-ordered id (48-bit ms prefix + 64 random bits).
func Sortable() string {
	b := make([]byte, 14)
	binary.BigEndian.PutUint64(b[:8], uint64(time.Now().UnixMilli())<<16)
	if _, err := rand.Read(b[6:]); err != nil {
		panic(err)
	}
	return enc.EncodeToString(b)
}

// Secret returns a URL-safe random secret with prefix (e.g. "cfy_inv_").
func Secret(prefix string, n int) string { return prefix + Random(n) }

// Short returns a short human code like "WXYZ-K7QP".
func Short() string {
	s := strings.ToUpper(Random(5))
	return s[:4] + "-" + s[4:]
}
