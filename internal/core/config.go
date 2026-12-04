package core

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/mathiassol/cloudify/internal/fsutil"
)

// DefaultConfigPath is where cloudifyd reads its node-local config.
const DefaultConfigPath = "/etc/cloudify/cloudifyd.json"

// Config is node-local configuration. Cluster-wide settings live in the
// replicated store (collection "settings").
type Config struct {
	NodeID   string `json:"nodeId"`
	NodeName string `json:"nodeName"`
	DataDir  string `json:"dataDir"`
	// Listen is the ingress HTTP address cloudflared connects to.
	Listen string `json:"listen"`
	// PeerListen is the mTLS peer address.
	PeerListen string `json:"peerListen"`
	// AdvertiseAddrs are addresses peers may dial (host:port), LAN first.
	AdvertiseAddrs []string `json:"advertiseAddrs,omitempty"`
	// SubnetIndex is the node pod subnet (10.89.N.0/24) assigned at join.
	SubnetIndex int `json:"subnetIndex,omitempty"`
	// MeshPort is the WireGuard mesh UDP port (default 51820).
	MeshPort int `json:"meshPort,omitempty"`
	// MeshRelayHost is a public HTTPS hostname that reaches this node's HTTP
	// port (your own reverse proxy). It serves as this node's mesh relay when
	// Cloudflare is not configured; otherwise Cloudify creates one itself.
	MeshRelayHost string `json:"meshRelayHost,omitempty"`
	// UpdateURL overrides the release source (static mirror: <url>/index.json).
	UpdateURL string `json:"updateUrl,omitempty"`
	// UpdateKeys are extra trusted release signing keys (base64 Ed25519).
	UpdateKeys []string `json:"updateKeys,omitempty"`
	// UpdateProbationSeconds shortens/lengthens post-update health checking (default 240).
	UpdateProbationSeconds int `json:"updateProbationSeconds,omitempty"`
	// UpdateChannel is stable (default) or beta.
	UpdateChannel string `json:"updateChannel,omitempty"`
	// Dev disables Cloudflare and serves the console on Listen for any host.
	Dev bool `json:"dev,omitempty"`
	// Path is where this config was loaded from (not serialised).
	Path string `json:"-"`
}

// Defaults fills unset fields.
func (c *Config) Defaults() {
	if c.DataDir == "" {
		c.DataDir = "/var/lib/cloudify"
	}
	if c.Listen == "" {
		c.Listen = "127.0.0.1:7080"
	}
	if c.PeerListen == "" {
		c.PeerListen = ":7443"
	}
	if c.NodeName == "" {
		c.NodeName, _ = os.Hostname()
	}
}

// LoadConfig reads a config file.
func LoadConfig(path string) (Config, error) {
	var c Config
	b, err := os.ReadFile(path)
	if err != nil {
		return c, err
	}
	if len(bytes.TrimSpace(b)) == 0 {
		return c, fmt.Errorf("%s is empty: setup was interrupted (e.g. a crash right after installing); run the setup or join command again", path)
	}
	if err := json.Unmarshal(b, &c); err != nil {
		return c, err
	}
	c.Path = path
	c.Defaults()
	if c.NodeID == "" {
		return c, errors.New("config: nodeId missing")
	}
	return c, nil
}

// Save writes the config atomically with 0600 permissions.
func (c Config) Save(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	return fsutil.WriteFile(path, b, 0o600)
}

// Path joins elements under the data directory.
func (c Config) DataPath(elem ...string) string {
	return filepath.Join(append([]string{c.DataDir}, elem...)...)
}
