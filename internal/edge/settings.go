// Package edge connects the cluster to the internet: Cloudflare tunnel and
// DNS management, the host-routing ingress proxy, public endpoints (HTTP via
// the tunnel, raw TCP/UDP via DNS + port forwarding/UPnP) and dynamic DNS.
package edge

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/mathiassol/cloudify/internal/api"
	"github.com/mathiassol/cloudify/internal/authz"
	"github.com/mathiassol/cloudify/internal/cloudflare"
	"github.com/mathiassol/cloudify/internal/core"
	"github.com/mathiassol/cloudify/internal/ids"
	"github.com/mathiassol/cloudify/internal/nodes"
	"github.com/mathiassol/cloudify/internal/pods"
	"github.com/mathiassol/cloudify/internal/store"
	"github.com/mathiassol/cloudify/internal/templates"
)

// Grant actions.
const (
	ActView   = "endpoints.view"
	ActManage = "endpoints.manage"
)

// ClusterSettings is the replicated settings/cluster document.
type ClusterSettings struct {
	Name          string    `json:"name"`
	ConsoleHost   string    `json:"consoleHost"`
	ZoneID        string    `json:"zoneId"`
	ZoneName      string    `json:"zoneName"`
	AccountID     string    `json:"accountId"`
	TunnelID      string    `json:"tunnelId"`
	TunnelToken   string    `json:"tunnelToken"` // sealed
	CFToken       string    `json:"cfToken"`     // sealed
	ConfiguredAt  time.Time `json:"configuredAt"`
	IngressTarget string    `json:"ingressTarget"` // e.g. http://127.0.0.1:7080
}

// PodDialer opens a connection to a pod port on another node (cluster module).
type PodDialer func(ctx context.Context, nodeID, network, addr string) (net.Conn, error)

// Module implements core.Module.
type Module struct {
	c         *core.Core
	log       *slog.Logger
	pods      *pods.Module
	nodes     *nodes.Module
	endpoints store.Collection[Endpoint]

	// PortMapper and IsLocalIP override UPnP and interface checks (tests).
	PortMapper func(proto string, port int, lan, desc string) error
	IsLocalIP  func(ip string) bool
	// RemoteDial reaches pods hosted on other nodes.
	RemoteDial PodDialer
	// DirectPorts moves the direct HTTPS ports (tests).
	DirectPorts func(port int) string
	// PeerAlive reports whether another server answers on the peer API
	// (cluster module).
	PeerAlive func(ctx context.Context, nodeID string) bool
	// CFBase overrides the Cloudflare API base URL (tests).
	CFBase string
	// NoTunnel prevents starting cloudflared (setup wizard).
	NoTunnel bool
	// Cloudflared is the cloudflared binary.
	Cloudflared string

	mu          sync.RWMutex
	byHost      map[string][]Endpoint // longest path first
	dir         direct                // HTTPS without Cloudflare on this server
	listeners   map[string]io2Closer  // key proto:port
	exposed     map[string]bool       // endpoints whose port was exposed (UPnP)
	natSig      string
	noKernelNAT bool
	tunnel      connector
	tunnelMu    sync.Mutex
	statusMu    sync.Mutex
	tunnelErr   string
	nodeTunnel  connector
	relayHost   string
	runCtx      context.Context
	cancel      context.CancelFunc
	wg          sync.WaitGroup
	upnp        *upnpClient
}

type io2Closer interface{ Close() error }

// New returns the module.
func New() *Module {
	return &Module{byHost: map[string][]Endpoint{}, listeners: map[string]io2Closer{}, exposed: map[string]bool{}, Cloudflared: "cloudflared"}
}

func (m *Module) Name() string { return "edge" }

func (m *Module) Init(c *core.Core) error {
	m.c, m.log = c, c.Log.With("module", "edge")
	m.endpoints = store.NewCollection[Endpoint](c.Store, "endpoints")
	m.pods, _ = c.Module("pods").(*pods.Module)
	m.nodes, _ = c.Module("nodes").(*nodes.Module)
	if m.pods == nil || m.nodes == nil {
		return errors.New("edge: pods and nodes modules required")
	}
	c.WrapFront(m.hostRouter)
	m.hookTemplates()
	return nil
}

func (m *Module) Grants() []authz.Def {
	return []authz.Def{
		{Action: ActView, Group: "Endpoints", Label: "View endpoints", Description: "See public domains and ports", Kind: "pod"},
		{Action: ActManage, Group: "Endpoints", Label: "Manage endpoints", Description: "Publish pods on your domains", Kind: "pod"},
	}
}

func (m *Module) Start(ctx context.Context) error {
	ctx, m.cancel = context.WithCancel(ctx)
	m.runCtx = ctx
	m.refresh()
	m.wg.Add(2)
	go m.watch(ctx)
	go m.dynDNSLoop(ctx)
	go m.ensureTunnel(ctx)
	go m.nodeTunnelLoop(ctx)
	go m.directLoop(ctx)
	go m.livenessLoop(ctx)
	return nil
}

func (m *Module) Stop(ctx context.Context) error {
	if m.cancel != nil {
		m.cancel()
	}
	if m.tunnel != nil {
		m.tunnel.detach() // a systemd-managed connector keeps running across restarts
	}
	if m.nodeTunnel != nil {
		m.nodeTunnel.detach()
	}
	m.mu.Lock()
	for k, l := range m.listeners {
		_ = l.Close()
		delete(m.listeners, k)
	}
	m.mu.Unlock()
	m.wg.Wait()
	return nil
}

// Settings returns the cluster settings.
func (m *Module) Settings() ClusterSettings {
	var s ClusterSettings
	if raw, ok, _ := m.c.Store.GetRaw("settings", "cluster"); ok {
		_ = jsonUnmarshal(raw, &s)
	}
	return s
}

// Configured reports whether Cloudflare is set up.
func (m *Module) Configured() bool { s := m.Settings(); return s.TunnelID != "" && s.CFToken != "" }

// CF returns an API client using the stored token.
func (m *Module) CF() (*cloudflare.Client, error) {
	s := m.Settings()
	if s.CFToken == "" {
		return nil, api.E(http.StatusPreconditionFailed, "cloudflare_not_configured", "Cloudflare is not configured for this cluster")
	}
	tok, err := m.c.Keys.Open(s.CFToken, []byte("cf-token"))
	if err != nil {
		return nil, err
	}
	c := cloudflare.New(string(tok))
	if m.CFBase != "" {
		c.Base = m.CFBase
	}
	return c, nil
}

// SaveToken verifies and stores a Cloudflare token (setup step 1).
func (m *Module) SaveToken(ctx context.Context, token string) (*cloudflare.Client, error) {
	c := cloudflare.New(token)
	if m.CFBase != "" {
		c.Base = m.CFBase
	}
	if err := c.Verify(ctx); err != nil {
		return nil, fmt.Errorf("token rejected: %w", err)
	}
	sealed, err := m.c.Keys.Seal([]byte(strings.TrimSpace(token)), []byte("cf-token"))
	if err != nil {
		return nil, err
	}
	return c, m.c.Store.Put("settings", "cluster", map[string]any{"cfToken": sealed})
}

// Configure creates (or reuses) the cluster tunnel, routes consoleHost to it
// and starts cloudflared. Idempotent.
func (m *Module) Configure(ctx context.Context, consoleHost string) error {
	consoleHost = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(consoleHost), "."))
	cf, err := m.CF()
	if err != nil {
		return err
	}
	zones, err := cf.Zones(ctx)
	if err != nil {
		return fmt.Errorf("list zones: %w", err)
	}
	zone, ok := cloudflare.ZoneFor(zones, consoleHost)
	if !ok {
		return fmt.Errorf("%s is not in any zone this token can manage", consoleHost)
	}
	s := m.Settings()
	accountID := zone.Account.ID
	if accountID == "" {
		accts, err := cf.Accounts(ctx)
		if err != nil || len(accts) == 0 {
			return fmt.Errorf("cannot determine Cloudflare account: %v", err)
		}
		accountID = accts[0].ID
	}
	tunnelID := s.TunnelID
	if tunnelID != "" {
		if _, err := cf.GetTunnel(ctx, accountID, tunnelID); err != nil {
			tunnelID = ""
		}
	}
	if tunnelID == "" {
		name := "cloudify-" + strings.ReplaceAll(consoleHost, ".", "-") + "-" + ids.Random(2)
		t, err := cf.CreateTunnel(ctx, accountID, name)
		if err != nil {
			return fmt.Errorf("create tunnel: %w", err)
		}
		tunnelID = t.ID
	}
	target := "http://127.0.0.1:7080"
	if err := cf.PutTunnelConfig(ctx, accountID, tunnelID, []cloudflare.IngressRule{
		{Service: target, OriginRequest: map[string]any{"noTLSVerify": false}},
	}); err != nil {
		return fmt.Errorf("configure tunnel: %w", err)
	}
	tok, err := cf.TunnelToken(ctx, accountID, tunnelID)
	if err != nil {
		return fmt.Errorf("tunnel token: %w", err)
	}
	proxied := true
	if _, err := cf.UpsertDNS(ctx, zone.ID, cloudflare.DNSRecord{Type: "CNAME", Name: consoleHost, Content: cloudflare.TunnelTarget(tunnelID),
		Proxied: &proxied, TTL: 1, Comment: "Cloudify console"}); err != nil {
		return fmt.Errorf("console DNS: %w", err)
	}
	sealedTok, err := m.c.Keys.Seal([]byte(tok), []byte("tunnel-token"))
	if err != nil {
		return err
	}
	if err := m.c.Store.Put("settings", "cluster", map[string]any{
		"consoleHost": consoleHost, "zoneId": zone.ID, "zoneName": zone.Name, "accountId": accountID,
		"tunnelId": tunnelID, "tunnelToken": sealedTok, "configuredAt": time.Now().UTC(), "ingressTarget": target,
	}); err != nil {
		return err
	}
	// Start the connector in the background (may download cloudflared).
	go m.ensureTunnel(m.backgroundCtx())
	return nil
}

// ensureTunnel starts cloudflared if configured and not running.
func (m *Module) ensureTunnel(ctx context.Context) {
	s := m.Settings()
	if m.NoTunnel || s.TunnelToken == "" {
		return
	}
	tok, err := m.c.Keys.Open(s.TunnelToken, []byte("tunnel-token"))
	if err != nil {
		m.setTunnelErr("tunnel token unreadable: " + err.Error())
		m.log.Error("tunnel token unreadable", "err", err)
		return
	}
	m.tunnelMu.Lock()
	defer m.tunnelMu.Unlock()
	if m.tunnel != nil && m.tunnel.tokenIs(string(tok)) {
		return
	}
	if m.tunnel != nil {
		m.tunnel.stop()
		m.tunnel = nil
	}
	bin, err := m.cloudflaredPath(ctx)
	if err != nil {
		m.setTunnelErr(err.Error())
		m.log.Error("cloudflared unavailable; public access unavailable", "err", err)
		// Retry later (e.g. network was down during download).
		go func() {
			select {
			case <-ctx.Done():
			case <-time.After(time.Minute):
				m.ensureTunnel(ctx)
			}
		}()
		return
	}
	m.setTunnelErr("")
	m.tunnel = newConnector(m.log, bin, string(tok), m.c.Cfg.DataPath("tunnel.sha256"), tunnelUnit)
	m.tunnel.start(ctx)
	m.log.Info("cloudflare tunnel connector started", "tunnel", s.TunnelID)
}

func (m *Module) setTunnelErr(s string) {
	m.statusMu.Lock()
	m.tunnelErr = s
	m.statusMu.Unlock()
}

// cloudflaredPath finds cloudflared, downloading the official release into
// the data dir when it is not installed.
func (m *Module) cloudflaredPath(ctx context.Context) (string, error) {
	if p, err := exec.LookPath(m.Cloudflared); err == nil {
		return p, nil
	}
	local := m.c.Cfg.DataPath("bin", "cloudflared")
	if st, err := os.Stat(local); err == nil && st.Size() > 0 {
		return local, nil
	}
	m.setTunnelErr("downloading cloudflared…")
	url := "https://github.com/cloudflare/cloudflared/releases/latest/download/cloudflared-linux-" + runtime.GOARCH
	dctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	req, _ := http.NewRequestWithContext(dctx, http.MethodGet, url, nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("cloudflared is not installed and could not be downloaded: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("cloudflared is not installed and the download failed (HTTP %d)", resp.StatusCode)
	}
	if err := os.MkdirAll(filepath.Dir(local), 0o755); err != nil {
		return "", err
	}
	f, err := os.OpenFile(local+".part", os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return "", err
	}
	if _, err := io.Copy(f, resp.Body); err != nil {
		f.Close()
		os.Remove(local + ".part")
		return "", fmt.Errorf("download cloudflared: %w", err)
	}
	f.Close()
	if err := os.Rename(local+".part", local); err != nil {
		return "", err
	}
	m.log.Info("downloaded cloudflared", "path", local)
	return local, nil
}

// TunnelStatus reports the local connector state.
func (m *Module) TunnelStatus() map[string]any {
	m.statusMu.Lock()
	errMsg := m.tunnelErr
	m.statusMu.Unlock()
	m.tunnelMu.Lock()
	t := m.tunnel
	m.tunnelMu.Unlock()
	if t == nil {
		if errMsg == "" && m.Settings().TunnelToken != "" {
			errMsg = "connector not started"
		}
		return map[string]any{"running": false, "lastError": errMsg}
	}
	st := t.status()
	if errMsg != "" {
		st["lastError"] = errMsg
	}
	return st
}

// ---- cloudflared supervisor ----

type supervisor struct {
	log      *slog.Logger
	bin      string
	token    string
	mu       sync.Mutex
	running  bool
	restarts int
	lastErr  string
	since    time.Time
	cancel   context.CancelFunc
}

func newSupervisor(log *slog.Logger, bin, token string) *supervisor {
	return &supervisor{log: log, bin: bin, token: token}
}

func (s *supervisor) start(parent context.Context) {
	ctx, cancel := context.WithCancel(parent)
	s.cancel = cancel
	go func() {
		backoff := time.Second
		for ctx.Err() == nil {
			cmd := exec.CommandContext(ctx, s.bin, "tunnel", "--no-autoupdate", "--metrics", "127.0.0.1:0", "run")
			cmd.Env = append(os.Environ(), "TUNNEL_TOKEN="+s.token)
			s.mu.Lock()
			s.running, s.since = true, time.Now()
			s.mu.Unlock()
			out, err := cmd.CombinedOutput()
			s.mu.Lock()
			s.running = false
			s.restarts++
			if err != nil {
				s.lastErr = lastLine(string(out))
			}
			s.mu.Unlock()
			if ctx.Err() != nil {
				return
			}
			s.log.Warn("cloudflared exited; restarting", "err", err, "detail", lastLine(string(out)), "in", backoff)
			select {
			case <-time.After(backoff):
			case <-ctx.Done():
				return
			}
			if backoff < time.Minute {
				backoff *= 2
			}
		}
	}()
}

func lastLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.LastIndexByte(s, '\n'); i >= 0 {
		s = s[i+1:]
	}
	if len(s) > 300 {
		s = s[:300]
	}
	return s
}

func (s *supervisor) stop() {
	if s.cancel != nil {
		s.cancel()
	}
}

func (s *supervisor) status() map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	return map[string]any{"running": s.running, "restarts": s.restarts, "lastError": s.lastErr, "since": s.since}
}

// ---- API: cluster settings & zones ----

func (m *Module) Routes(r chi.Router) {
	r.Route("/endpoints", func(r chi.Router) {
		r.Use(authz.Authenticated)
		r.Get("/", api.Handler(m.handleList))
		r.Post("/", api.Handler(m.handleCreate))
		r.Delete("/{id}", api.Handler(m.handleDelete))
		r.Patch("/{id}", api.Handler(m.handleUpdate))
	})
	r.With(authz.Authenticated).Get("/zones", api.Handler(m.handleZones))
	m.dnsRoutes(r)
	m.directRoutes(r)
}

func (m *Module) handleCluster(w http.ResponseWriter, r *http.Request) error {
	s := m.Settings()
	api.OK(w, map[string]any{
		"name": s.Name, "consoleHost": s.ConsoleHost, "zone": s.ZoneName, "cloudflare": s.CFToken != "",
		"tunnel": map[string]any{"id": s.TunnelID, "local": m.TunnelStatus()}, "node": m.c.NodeID,
		"requiredScopes": cloudflare.RequiredScopes,
	})
	return nil
}

func (m *Module) handleSetCloudflare(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Token       string `json:"token"`
		ConsoleHost string `json:"consoleHost"`
	}
	if err := api.Decode(r, &in); err != nil {
		return err
	}
	if in.Token != "" {
		if _, err := m.SaveToken(r.Context(), in.Token); err != nil {
			return api.BadRequest("%v", err)
		}
	}
	if in.ConsoleHost != "" {
		if err := m.Configure(r.Context(), in.ConsoleHost); err != nil {
			return api.BadRequest("%v", err)
		}
	}
	return m.handleCluster(w, r)
}

var zoneCache struct {
	sync.Mutex
	at    time.Time
	zones []cloudflare.Zone
}

// Zones returns cached zones (60s).
func (m *Module) Zones(ctx context.Context) ([]cloudflare.Zone, error) {
	zoneCache.Lock()
	defer zoneCache.Unlock()
	if time.Since(zoneCache.at) < time.Minute && zoneCache.zones != nil {
		return zoneCache.zones, nil
	}
	cf, err := m.CF()
	if err != nil {
		return nil, err
	}
	z, err := cf.Zones(ctx)
	if err != nil {
		return nil, err
	}
	zoneCache.zones, zoneCache.at = z, time.Now()
	return z, nil
}

func (m *Module) handleZones(w http.ResponseWriter, r *http.Request) error {
	z, err := m.Zones(r.Context())
	if err != nil {
		return err
	}
	type zv struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	}
	out := []zv{}
	for _, x := range z {
		if x.Status == "" || x.Status == "active" || x.Status == "pending" {
			out = append(out, zv{x.ID, x.Name})
		}
	}
	api.OK(w, map[string]any{"zones": out})
	return nil
}

// hookTemplates lets template deploys create endpoints.
func (m *Module) hookTemplates() {
	tm, ok := m.c.Module("templates").(*templates.Module)
	if !ok {
		return
	}
	tm.OnDeployed = func(ctx context.Context, r *http.Request, pod *pods.Pod, req templates.DeployRequest) ([]any, error) {
		return m.CreateFromDeploy(ctx, r, pod, req.Endpoints)
	}
}

// HandleCluster serves GET /cluster (mounted by the cluster module).
func (m *Module) HandleCluster(w http.ResponseWriter, r *http.Request) error {
	return m.handleCluster(w, r)
}

// HandleSetCloudflare serves PUT /cluster/cloudflare (mounted by the cluster module).
func (m *Module) HandleSetCloudflare(w http.ResponseWriter, r *http.Request) error {
	return m.handleSetCloudflare(w, r)
}

// backgroundCtx is the module's lifetime context (request contexts end too early).
func (m *Module) backgroundCtx() context.Context {
	if m.runCtx != nil {
		return m.runCtx
	}
	return context.Background()
}
