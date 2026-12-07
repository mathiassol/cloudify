package edge

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/mathiassol/cloudify/internal/cloudflare"
	"github.com/mathiassol/cloudify/internal/ids"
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
	st, host, ok := m.provisionNodeTunnel(ctx, s)
	if !ok {
		return
	}
	m.runNodeTunnel(ctx, st, host)
}

// provisionNodeTunnel creates (or resumes creating) this node's relay tunnel
// and its DNS record in Cloudflare.
func (m *Module) provisionNodeTunnel(ctx context.Context, s ClusterSettings) (nodeTunnelState, string, bool) {
	var st nodeTunnelState
	if b, ok := m.c.Store.GetMeta("node-tunnel"); ok {
		_ = json.Unmarshal(b, &st)
	}
	cf, err := m.CF()
	if err != nil {
		return st, "", false
	}
	host := relayHostFor(m.c.NodeID, s.ZoneName)
	save := func() {
		b, _ := json.Marshal(st)
		_ = m.c.Store.SetMeta("node-tunnel", b)
	}
	if st.TunnelID != "" && st.Zone == s.ZoneID {
		if _, err := cf.GetTunnel(ctx, s.AccountID, st.TunnelID); err != nil {
			var ae *cloudflare.APIError
			if errors.As(err, &ae) && ae.Status == http.StatusNotFound {
				st = nodeTunnelState{} // deleted in Cloudflare: make a new one
			}
		}
	}
	// Each step is saved as soon as it succeeds so a failure part-way resumes
	// instead of creating a second tunnel. The random suffix avoids name
	// clashes with tunnels left behind by an earlier install.
	if st.TunnelID == "" || st.Zone != s.ZoneID {
		t, err := cf.CreateTunnel(ctx, s.AccountID, "cloudify-node-"+m.c.NodeID+"-"+ids.Random(2))
		if err != nil {
			m.log.Warn("node relay tunnel not created; mesh relay fallback unavailable", "err", err)
			return st, "", false
		}
		st = nodeTunnelState{TunnelID: t.ID, Host: host, Zone: s.ZoneID}
		save()
	}
	if st.Token == "" {
		if err := cf.PutTunnelConfig(ctx, s.AccountID, st.TunnelID, []cloudflare.IngressRule{{Service: "http://127.0.0.1:7080"}}); err != nil {
			m.log.Warn("node relay tunnel config", "err", err)
			return st, "", false
		}
		tok, err := cf.TunnelToken(ctx, s.AccountID, st.TunnelID)
		if err != nil {
			m.log.Warn("node relay tunnel token", "err", err)
			return st, "", false
		}
		sealed, err := m.c.Keys.Seal([]byte(tok), []byte("node-tunnel-token"))
		if err != nil {
			return st, "", false
		}
		st.Token = sealed
		save()
	}
	proxied := true
	if _, err := cf.UpsertDNS(ctx, s.ZoneID, cloudflare.DNSRecord{Type: "CNAME", Name: host, Content: cloudflare.TunnelTarget(st.TunnelID),
		Proxied: &proxied, TTL: 1, Comment: "Cloudify node relay " + m.c.NodeID}); err != nil {
		m.log.Warn("node relay DNS", "err", err)
		return st, "", false
	}
	return st, host, true
}

// runNodeTunnel runs the relay tunnel's connector.
func (m *Module) runNodeTunnel(ctx context.Context, st nodeTunnelState, host string) {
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

// NodeTunnelHealthy asks Cloudflare whether another node's relay tunnel is
// connected: a witness for failover between two servers that cannot reach
// each other (a server whose tunnel is up is alive, just cut off from us).
func (m *Module) NodeTunnelHealthy(ctx context.Context, nodeID string) (bool, error) {
	s := m.Settings()
	if s.CFToken == "" || s.ZoneID == "" || s.AccountID == "" {
		return false, errors.New("cloudflare is not configured")
	}
	cf, err := m.CF()
	if err != nil {
		return false, err
	}
	recs, err := cf.ListDNS(ctx, s.ZoneID, relayHostFor(nodeID, s.ZoneName), "CNAME")
	if err != nil {
		return false, err
	}
	if len(recs) == 0 {
		return false, errors.New("that server has no relay tunnel")
	}
	id := strings.TrimSuffix(recs[0].Content, ".cfargotunnel.com")
	t, err := cf.GetTunnel(ctx, s.AccountID, id)
	if err != nil {
		return false, err
	}
	return t.Status == "healthy" || t.Status == "degraded", nil
}
