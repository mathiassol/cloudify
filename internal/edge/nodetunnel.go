package edge

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"time"

	"github.com/mathiassol/cloudify/internal/cloudflare"
)

// Every node gets its own small Cloudflare tunnel and hostname
// (cfy-<node>.<zone>) so other nodes can reach it specifically. The mesh uses
// it as a fallback relay when no direct WireGuard path works.

type nodeTunnelState struct {
	TunnelID string `json:"tunnelId"`
	Token    string `json:"token"` // sealed
	Host     string `json:"host"`
	Zone     string `json:"zoneId"`
}

var nodeTunnelMu sync.Mutex

// NodeRelayHost returns this node's relay hostname ("" until created). The
// Cloudflare-managed one wins over a configured meshRelayHost.
func (m *Module) NodeRelayHost() string {
	m.statusMu.Lock()
	defer m.statusMu.Unlock()
	if m.relayHost == "" {
		return strings.ToLower(strings.TrimSpace(m.c.Cfg.MeshRelayHost))
	}
	return m.relayHost
}

// relayHostFor is the hostname of a node's relay tunnel.
func relayHostFor(nodeID, zone string) string { return "cfy-" + strings.ToLower(nodeID) + "." + zone }

// ensureNodeTunnel creates (once) and runs this node's relay tunnel.
func (m *Module) ensureNodeTunnel(ctx context.Context) {
	if m.NoTunnel {
		return
	}
	s := m.Settings()
	if s.CFToken == "" || s.ZoneID == "" || s.AccountID == "" {
		return
	}
	nodeTunnelMu.Lock()
	defer nodeTunnelMu.Unlock()
	var st nodeTunnelState
	if b, ok := m.c.Store.GetMeta("node-tunnel"); ok {
		_ = json.Unmarshal(b, &st)
	}
	cf, err := m.CF()
	if err != nil {
		return
	}
	host := relayHostFor(m.c.NodeID, s.ZoneName)
	if st.TunnelID == "" || st.Zone != s.ZoneID {
		t, err := cf.CreateTunnel(ctx, s.AccountID, "cloudify-node-"+m.c.NodeID)
		if err != nil {
			m.log.Warn("node relay tunnel not created; mesh relay fallback unavailable", "err", err)
			return
		}
		if err := cf.PutTunnelConfig(ctx, s.AccountID, t.ID, []cloudflare.IngressRule{{Service: "http://127.0.0.1:7080"}}); err != nil {
			m.log.Warn("node relay tunnel config", "err", err)
			return
		}
		tok, err := cf.TunnelToken(ctx, s.AccountID, t.ID)
		if err != nil {
			return
		}
		sealed, _ := m.c.Keys.Seal([]byte(tok), []byte("node-tunnel-token"))
		st = nodeTunnelState{TunnelID: t.ID, Token: sealed, Host: host, Zone: s.ZoneID}
		b, _ := json.Marshal(st)
		_ = m.c.Store.SetMeta("node-tunnel", b)
	}
	proxied := true
	if _, err := cf.UpsertDNS(ctx, s.ZoneID, cloudflare.DNSRecord{Type: "CNAME", Name: host, Content: cloudflare.TunnelTarget(st.TunnelID),
		Proxied: &proxied, TTL: 1, Comment: "Cloudify node relay " + m.c.NodeID}); err != nil {
		m.log.Warn("node relay DNS", "err", err)
		return
	}
	tok, err := m.c.Keys.Open(st.Token, []byte("node-tunnel-token"))
	if err != nil {
		return
	}
	if m.nodeTunnel == nil || !m.nodeTunnel.tokenIs(string(tok)) {
		bin, err := m.cloudflaredPath(ctx)
		if err != nil {
			return
		}
		if m.nodeTunnel != nil {
			m.nodeTunnel.stop()
		}
		m.nodeTunnel = newConnector(m.log, bin, string(tok), m.c.Cfg.DataPath("node-tunnel.sha256"), nodeTunnelUnit)
		m.nodeTunnel.start(ctx)
	}
	m.statusMu.Lock()
	m.relayHost = host
	m.statusMu.Unlock()
}

// nodeTunnelLoop keeps the relay tunnel present (retries after failures and
// picks up Cloudflare being configured later).
func (m *Module) nodeTunnelLoop(ctx context.Context) {
	for {
		m.ensureNodeTunnel(ctx)
		select {
		case <-ctx.Done():
			return
		case <-time.After(5 * time.Minute):
		}
	}
}
