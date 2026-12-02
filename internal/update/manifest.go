// Package update implements Cloudify's release format, verification, version
// storage and the update/rollback engine used by cloudifyd and the CLI.
package update

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Priorities.
const (
	PriorityLow      = "low"
	PriorityNormal   = "normal"
	PriorityHigh     = "high"
	PriorityCritical = "critical"
)

// Pod impact levels declared by a release.
const (
	PodsNone      = "none"       // pods keep running
	PodsVMRestart = "vm-restart" // KVM VM pods restart
	PodsRestart   = "restart"    // every pod restarts
)

// Impact describes what applying a release does to a running cluster.
type Impact struct {
	// Pods: none | vm-restart | restart.
	Pods string `json:"pods"`
	// StateMigration means the release changes stored data in a way older
	// versions may not read; the database is backed up before switching and
	// restored on rollback.
	StateMigration bool `json:"stateMigration,omitempty"`
	// ExtraDowntimeSeconds is console downtime beyond a normal restart
	// (e.g. a slow migration), per server.
	ExtraDowntimeSeconds int `json:"extraDowntimeSeconds,omitempty"`
	// Notes explain the impact in plain words.
	Notes string `json:"notes,omitempty"`
}

// Asset is one downloadable file of a release.
type Asset struct {
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

// Manifest describes a release. It is published as manifest.json together
// with manifest.json.sig (Ed25519 signature over the exact bytes).
type Manifest struct {
	Schema         int              `json:"schema"`
	Version        string           `json:"version"` // without leading "v"
	Channel        string           `json:"channel"` // stable | beta
	PublishedAt    time.Time        `json:"publishedAt"`
	Priority       string           `json:"priority"`
	Security       bool             `json:"security,omitempty"`
	Summary        string           `json:"summary"`
	Notes          string           `json:"notes,omitempty"` // markdown
	MinUpgradeFrom string           `json:"minUpgradeFrom,omitempty"`
	Impact         Impact           `json:"impact"`
	Assets         map[string]Asset `json:"assets"`
}

// Validate checks required fields.
func (m *Manifest) Validate() error {
	if m.Schema != 1 {
		return fmt.Errorf("unsupported manifest schema %d", m.Schema)
	}
	if _, err := ParseVersion(m.Version); err != nil {
		return err
	}
	switch m.Priority {
	case PriorityLow, PriorityNormal, PriorityHigh, PriorityCritical:
	default:
		return fmt.Errorf("invalid priority %q", m.Priority)
	}
	switch m.Impact.Pods {
	case PodsNone, PodsVMRestart, PodsRestart:
	default:
		return fmt.Errorf("invalid impact.pods %q", m.Impact.Pods)
	}
	if len(m.Assets) == 0 {
		return errors.New("manifest lists no assets")
	}
	return nil
}

// PublicKeys are the release signing keys trusted by this build (base64).
// Several keys allow rotation: sign with the new key while old builds still
// trust the old one.
var PublicKeys = []string{releasePublicKey}

// Verify checks sig over data against the trusted keys plus extra keys
// (extra comes from root-owned node config, used for private/test channels).
func Verify(data []byte, sigB64 string, extra ...string) error {
	sig, err := base64.StdEncoding.DecodeString(strings.TrimSpace(sigB64))
	if err != nil || len(sig) != ed25519.SignatureSize {
		return errors.New("malformed release signature")
	}
	for _, k := range append(append([]string{}, PublicKeys...), extra...) {
		pk, err := base64.StdEncoding.DecodeString(strings.TrimSpace(k))
		if err != nil || len(pk) != ed25519.PublicKeySize {
			continue
		}
		if ed25519.Verify(ed25519.PublicKey(pk), data, sig) {
			return nil
		}
	}
	return errors.New("release signature is not valid for any trusted key")
}

// ParseSigned verifies and decodes a manifest.
func ParseSigned(data []byte, sig string, extra ...string) (*Manifest, error) {
	if err := Verify(data, sig, extra...); err != nil {
		return nil, err
	}
	var m Manifest
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, fmt.Errorf("manifest: %w", err)
	}
	if err := m.Validate(); err != nil {
		return nil, err
	}
	return &m, nil
}

// Sign signs data with a base64 Ed25519 private key (release tooling).
func Sign(data []byte, privB64 string) (string, error) {
	k, err := base64.StdEncoding.DecodeString(strings.TrimSpace(privB64))
	if err != nil || len(k) != ed25519.PrivateKeySize {
		return "", errors.New("invalid signing key")
	}
	return base64.StdEncoding.EncodeToString(ed25519.Sign(ed25519.PrivateKey(k), data)), nil
}

// Version is a parsed semantic version.
type Version struct {
	Major, Minor, Patch int
	Pre                 string
}

// ParseVersion parses "1.2.3", "v1.2.3" or "1.2.3-beta.1".
func ParseVersion(s string) (Version, error) {
	s = strings.TrimPrefix(strings.TrimSpace(s), "v")
	var v Version
	core, pre, _ := strings.Cut(s, "-")
	v.Pre = pre
	parts := strings.Split(core, ".")
	if len(parts) != 3 {
		return v, fmt.Errorf("invalid version %q", s)
	}
	nums := []*int{&v.Major, &v.Minor, &v.Patch}
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return v, fmt.Errorf("invalid version %q", s)
		}
		*nums[i] = n
	}
	return v, nil
}

func (v Version) String() string {
	s := fmt.Sprintf("%d.%d.%d", v.Major, v.Minor, v.Patch)
	if v.Pre != "" {
		s += "-" + v.Pre
	}
	return s
}

// Compare returns -1, 0 or 1. Pre-releases sort before their release.
func Compare(a, b string) int {
	va, ea := ParseVersion(a)
	vb, eb := ParseVersion(b)
	switch {
	case ea != nil && eb != nil:
		return strings.Compare(a, b)
	case ea != nil:
		return -1 // "dev" and other unparsable versions are oldest
	case eb != nil:
		return 1
	}
	for _, d := range [][2]int{{va.Major, vb.Major}, {va.Minor, vb.Minor}, {va.Patch, vb.Patch}} {
		if d[0] != d[1] {
			if d[0] < d[1] {
				return -1
			}
			return 1
		}
	}
	switch {
	case va.Pre == vb.Pre:
		return 0
	case va.Pre == "":
		return 1
	case vb.Pre == "":
		return -1
	}
	return strings.Compare(va.Pre, vb.Pre)
}

// Normalize strips a leading v.
func Normalize(v string) string { return strings.TrimPrefix(strings.TrimSpace(v), "v") }
