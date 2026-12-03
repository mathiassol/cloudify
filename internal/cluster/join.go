package cluster

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	_ "embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"golang.org/x/crypto/nacl/box"

	"github.com/mathiassol/cloudify/internal/api"
	"github.com/mathiassol/cloudify/internal/auth"
	"github.com/mathiassol/cloudify/internal/authz"
	"github.com/mathiassol/cloudify/internal/hardware"
	"github.com/mathiassol/cloudify/internal/ids"
	"github.com/mathiassol/cloudify/internal/nodes"
	"github.com/mathiassol/cloudify/internal/update"
	"github.com/mathiassol/cloudify/internal/version"
)

type nodeRef = nodes.Node

// JoinTokenPrefix prefixes node join tokens.
const JoinTokenPrefix = "cfy_join_"

// InstallScript is the installer, embedded so join scripts can be served by
// any node (set by the daemon package).
var InstallScript []byte

// JoinToken is a one-time node join credential.
type JoinToken struct {
	ID        string     `json:"id"` // sha256 of token
	CreatedBy string     `json:"createdBy"`
	CreatedAt time.Time  `json:"createdAt"`
	ExpiresAt time.Time  `json:"expiresAt"`
	UsedAt    *time.Time `json:"usedAt,omitempty"`
	UsedBy    string     `json:"usedBy,omitempty"`
}

func tokenID(tok string) string {
	h := sha256.Sum256([]byte(tok))
	return hex.EncodeToString(h[:])
}

// JoinRequest is sent by a joining node.
type JoinRequest struct {
	Token     string        `json:"token"`
	NodeID    string        `json:"nodeId"`
	Name      string        `json:"name"`
	PublicKey string        `json:"publicKey"` // base64 ed25519
	BoxKey    string        `json:"boxKey"`    // base64 X25519 for the sealed reply
	Addresses []string      `json:"addresses"`
	Hardware  hardware.Info `json:"hardware"`
	// Mesh identity (optional; older joiners omit it).
	WGPublicKey   string   `json:"wgPublicKey,omitempty"`
	MeshEndpoints []string `json:"meshEndpoints,omitempty"`
}

// JoinBundle is the sealed reply.
type JoinBundle struct {
	NodeID      string     `json:"nodeId"`
	CACert      string     `json:"caCert"`
	CAKey       string     `json:"caKey"`
	NodeCert    string     `json:"nodeCert"`
	MasterKey   string     `json:"masterKey"` // base64
	SubnetIndex int        `json:"subnetIndex"`
	Peers       []PeerInfo `json:"peers"`
	ConsoleHost string     `json:"consoleHost,omitempty"`
}

// PeerInfo lists an existing node.
type PeerInfo struct {
	ID            string   `json:"id"`
	Name          string   `json:"name"`
	Addresses     []string `json:"addresses"`
	SubnetIndex   int      `json:"subnetIndex,omitempty"`
	WGPublicKey   string   `json:"wgPublicKey,omitempty"`
	MeshEndpoints []string `json:"meshEndpoints,omitempty"`
	RelayHost     string   `json:"relayHost,omitempty"`
}

// Routes mounts the authenticated cluster API.
func (m *Module) Routes(r chi.Router) {
	r.Route("/cluster", func(r chi.Router) {
		r.Post("/join", api.Handler(m.handleJoin)) // token-authenticated
		r.Group(func(r chi.Router) {
			r.Use(authz.Authenticated)
			r.With(authz.Require(nodes.ActNodesManage, authz.Any)).Post("/join-tokens", api.Handler(m.handleCreateToken))
			r.With(authz.Require(nodes.ActNodesView, authz.Any)).Get("/peers", api.Handler(m.handlePeers))
			if m.edge != nil {
				r.Get("/", api.Handler(m.edge.HandleCluster))
				r.With(authz.Require("settings.manage", authz.Any)).Put("/cloudflare", api.Handler(m.edge.HandleSetCloudflare))
			}
			r.With(authz.Require(nodes.ActNodesManage, authz.Any)).Delete("/nodes/{id}", api.Handler(m.handleRemoveNode))
		})
	})
}

// PublicRoutes serves join scripts.
func (m *Module) PublicRoutes(r chi.Router) {
	r.Get("/join/{token}", m.handleJoinScript)
	r.Get("/dl/{name}", m.handleDownload)
	r.Get("/install.sh", m.handleInstallScript)
	r.Get("/cli.sh", m.handleCLIShell)
	r.Get("/cli.ps1", m.handleCLIPowerShell)
}

func (m *Module) handleCreateToken(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		ExpiresInMinutes int `json:"expiresInMinutes"`
	}
	_ = api.Decode(r, &in)
	if in.ExpiresInMinutes <= 0 {
		in.ExpiresInMinutes = 60
	}
	if in.ExpiresInMinutes > 24*60 {
		return api.BadRequest("join tokens can last at most 24 hours")
	}
	tok := ids.Secret(JoinTokenPrefix, 20)
	jt := JoinToken{ID: tokenID(tok), CreatedBy: authz.From(r.Context()).UserID, CreatedAt: time.Now().UTC(),
		ExpiresAt: time.Now().UTC().Add(time.Duration(in.ExpiresInMinutes) * time.Minute)}
	if err := m.tokens.Put(jt.ID, jt); err != nil {
		return err
	}
	base := m.baseURL(r)
	cmd := fmt.Sprintf("curl -fsSL %s/join/%s | sudo bash", base, tok)
	api.JSON(w, http.StatusCreated, map[string]any{"token": tok, "command": cmd, "expiresAt": jt.ExpiresAt})
	return nil
}

func (m *Module) baseURL(r *http.Request) string {
	if m.edge != nil {
		if h := m.edge.Settings().ConsoleHost; h != "" {
			return "https://" + h
		}
	}
	return auth.BaseURL(r)
}

func (m *Module) validToken(tok string) (*JoinToken, error) {
	jt, ok, _ := m.tokens.Get(tokenID(tok))
	if !ok || jt.UsedAt != nil || time.Now().After(jt.ExpiresAt) {
		return nil, api.E(http.StatusGone, "join_token_invalid", "this join command is invalid, used or expired; generate a new one in the console")
	}
	return &jt, nil
}

func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// handleJoinScript returns the installer preconfigured to join this cluster.
func (m *Module) handleJoinScript(w http.ResponseWriter, r *http.Request) {
	tok := chi.URLParam(r, "token")
	w.Header().Set("Content-Type", "text/x-shellscript; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if _, err := m.validToken(tok); err != nil {
		w.WriteHeader(http.StatusGone)
		fmt.Fprintf(w, "#!/bin/sh\necho 'Cloudify: this join command is invalid, used or expired. Generate a new one in the console.' >&2\nexit 1\n")
		return
	}
	var peers []string
	for _, n := range m.nodes.List() {
		peers = append(peers, n.Addresses...)
	}
	var b bytes.Buffer
	fmt.Fprintf(&b, "#!/bin/sh\n# Cloudify join script — adds this server to the cluster as an equal peer.\n")
	fmt.Fprintf(&b, "CLOUDIFY_URL=%s\nCLOUDIFY_JOIN_TOKEN=%s\nCLOUDIFY_CA_FP=%s\nCLOUDIFY_PEERS=%s\n",
		shellQuote(m.baseURL(r)), shellQuote(tok), shellQuote(m.pki.CAFingerprint()), shellQuote(strings.Join(peers, ",")))
	// LAN-mode clusters (no Cloudflare) listen on all interfaces; joiners inherit it.
	listen := ""
	if h, _, err := net.SplitHostPort(m.c.Cfg.Listen); err == nil && h != "127.0.0.1" && h != "localhost" && h != "::1" {
		listen = m.c.Cfg.Listen
	}
	fmt.Fprintf(&b, "CLOUDIFY_LISTEN=%s\n", shellQuote(listen))
	// Private/test release channels: joiners trust the same extra keys.
	fmt.Fprintf(&b, "CLOUDIFY_EXTRA_KEYS=%s\nexport CLOUDIFY_EXTRA_KEYS\n", shellQuote(strings.Join(m.c.Cfg.UpdateKeys, " ")))
	fmt.Fprintf(&b, "export CLOUDIFY_URL CLOUDIFY_JOIN_TOKEN CLOUDIFY_CA_FP CLOUDIFY_PEERS CLOUDIFY_LISTEN\n")
	b.Write(InstallScript)
	_, _ = w.Write(b.Bytes())
}

// handleJoin admits a node. It is reachable on the peer port (TLS pinned by
// the joiner) and through the console (via Cloudflare); either way the
// response is sealed to the joiner's ephemeral key.
func (m *Module) handleJoin(w http.ResponseWriter, r *http.Request) error {
	var req JoinRequest
	if err := api.Decode(r, &req); err != nil {
		return err
	}
	if !api.ValidName(strings.ToLower(req.NodeID)) || req.NodeID == m.c.NodeID {
		return api.BadRequest("invalid node id")
	}
	if _, exists := m.nodes.Get(req.NodeID); exists {
		return api.Conflict("node id already in use")
	}
	pubRaw, err := base64.StdEncoding.DecodeString(req.PublicKey)
	if err != nil || len(pubRaw) != ed25519.PublicKeySize {
		return api.BadRequest("invalid public key")
	}
	boxRaw, err := base64.StdEncoding.DecodeString(req.BoxKey)
	if err != nil || len(boxRaw) != 32 {
		return api.BadRequest("invalid box key")
	}
	joinMu.Lock()
	jt, err := m.validToken(req.Token)
	if err != nil {
		joinMu.Unlock()
		return err
	}
	now := time.Now().UTC()
	if err := m.tokens.Patch(jt.ID, map[string]any{"usedAt": now, "usedBy": req.NodeID}); err != nil {
		joinMu.Unlock()
		return err
	}
	subnet := m.nodes.FreeSubnet()
	n := nodes.Node{ID: req.NodeID, Name: strings.TrimSpace(req.Name), Hardware: req.Hardware, SubnetIndex: subnet,
		Addresses: req.Addresses, Version: "", JoinedAt: now, LastSeen: now,
		WGPublicKey: req.WGPublicKey, MeshEndpoints: req.MeshEndpoints}
	if n.Name == "" {
		n.Name = req.NodeID
	}
	if err := m.nodes.Collection().Put(n.ID, n); err != nil {
		joinMu.Unlock()
		return err
	}
	joinMu.Unlock()
	var ips []net.IP
	for _, a := range req.Addresses {
		if h, _, err := net.SplitHostPort(hostPort(a)); err == nil {
			if ip := net.ParseIP(h); ip != nil {
				ips = append(ips, ip)
			}
		}
	}
	certPEM, err := IssueNodeCert(m.pki.CACert, m.pki.CAKey, req.NodeID, ed25519.PublicKey(pubRaw), ips)
	if err != nil {
		return err
	}
	bundle := JoinBundle{NodeID: req.NodeID, CACert: string(m.pki.CAPEM), CAKey: string(m.pki.CAKeyPEM()), NodeCert: string(certPEM),
		MasterKey: base64.StdEncoding.EncodeToString(m.c.Keys.Master()), SubnetIndex: subnet}
	for _, p := range m.nodes.List() {
		if p.ID != req.NodeID {
			bundle.Peers = append(bundle.Peers, PeerInfo{ID: p.ID, Name: p.Name, Addresses: p.Addresses,
				SubnetIndex: p.SubnetIndex, WGPublicKey: p.WGPublicKey, MeshEndpoints: p.MeshEndpoints, RelayHost: p.RelayHost})
		}
	}
	if m.edge != nil {
		bundle.ConsoleHost = m.edge.Settings().ConsoleHost
	}
	plain, _ := json.Marshal(bundle)
	var pk [32]byte
	copy(pk[:], boxRaw)
	sealed, err := box.SealAnonymous(nil, plain, &pk, rand.Reader)
	if err != nil {
		return err
	}
	m.log.Info("node joined", "node", req.NodeID, "name", n.Name, "subnet", subnet)
	api.OK(w, map[string]any{"sealed": base64.StdEncoding.EncodeToString(sealed)})
	return nil
}

func (m *Module) handlePeers(w http.ResponseWriter, r *http.Request) error {
	type pv struct {
		ID        string     `json:"id"`
		Name      string     `json:"name"`
		Connected bool       `json:"connected"`
		LastSync  *time.Time `json:"lastSync,omitempty"`
		Address   string     `json:"address,omitempty"`
	}
	out := []pv{}
	for _, n := range m.nodes.List() {
		if n.ID == m.c.NodeID {
			continue
		}
		c, ls := m.PeerStatus(n.ID)
		v := pv{ID: n.ID, Name: n.Name, Connected: c}
		if !ls.IsZero() {
			v.LastSync = &ls
		}
		m.mu.Lock()
		v.Address = m.lastAddr[n.ID]
		m.mu.Unlock()
		out = append(out, v)
	}
	api.OK(w, map[string]any{"self": m.c.NodeID, "peers": out, "caFingerprint": m.pki.CAFingerprint()})
	return nil
}

func (m *Module) handleRemoveNode(w http.ResponseWriter, r *http.Request) error {
	id := chi.URLParam(r, "id")
	if id == m.c.NodeID {
		return api.BadRequest("remove this node from another node")
	}
	n, ok := m.nodes.Get(id)
	if !ok {
		return api.ErrNotFound
	}
	if err := m.nodes.Collection().Patch(n.ID, map[string]any{"removed": true}); err != nil {
		return err
	}
	m.mu.Lock()
	for s := range m.sessions[id] {
		s.close()
	}
	m.mu.Unlock()
	api.OK(w, map[string]any{"ok": true})
	return nil
}

// ---- joining side ----

// JoinOptions configures `cloudifyd join`.
type JoinOptions struct {
	URL       string
	Token     string
	CAFP      string
	Peers     []string
	NodeID    string
	Name      string
	Addresses []string
	// Mesh identity sent to the cluster (optional).
	WGPublicKey   string
	MeshEndpoints []string
}

// JoinResult is what a joining node needs to persist.
type JoinResult struct {
	Bundle  JoinBundle
	NodeKey []byte // PEM
}

// Join contacts the cluster (peers first, then the console URL) and returns
// the decrypted bundle.
func Join(ctx context.Context, o JoinOptions) (*JoinResult, error) {
	keyPEM, pub, err := NewNodeKey()
	if err != nil {
		return nil, err
	}
	boxPub, boxPriv, err := box.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	req := JoinRequest{Token: o.Token, NodeID: o.NodeID, Name: o.Name, PublicKey: base64.StdEncoding.EncodeToString(pub),
		BoxKey: base64.StdEncoding.EncodeToString(boxPub[:]), Addresses: o.Addresses, Hardware: hardware.Detect(ctx),
		WGPublicKey: o.WGPublicKey, MeshEndpoints: o.MeshEndpoints}
	body, _ := json.Marshal(req)
	var lastErr error
	try := func(url string, client *http.Client) (*JoinResult, error) {
		hreq, _ := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
		hreq.Header.Set("Content-Type", "application/json")
		resp, err := client.Do(hreq)
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		if resp.StatusCode != 200 {
			var e api.ErrorBody
			if json.Unmarshal(b, &e) == nil && e.Error.Message != "" {
				return nil, &permanentErr{fmt.Errorf("%s", e.Error.Message), resp.StatusCode}
			}
			return nil, fmt.Errorf("join failed: HTTP %d", resp.StatusCode)
		}
		var out struct {
			Sealed string `json:"sealed"`
		}
		if err := json.Unmarshal(b, &out); err != nil {
			return nil, err
		}
		sealed, err := base64.StdEncoding.DecodeString(out.Sealed)
		if err != nil {
			return nil, err
		}
		plain, ok := box.OpenAnonymous(nil, sealed, boxPub, boxPriv)
		if !ok {
			return nil, errors.New("could not decrypt join bundle")
		}
		var bundle JoinBundle
		if err := json.Unmarshal(plain, &bundle); err != nil {
			return nil, err
		}
		if o.CAFP != "" {
			if fp := pemFingerprint(bundle.CACert); fp != o.CAFP {
				return nil, errors.New("cluster CA fingerprint mismatch; refusing to join")
			}
		}
		return &JoinResult{Bundle: bundle, NodeKey: keyPEM}, nil
	}
	for _, p := range o.Peers {
		hp := hostPort(p)
		if hp == "" {
			continue
		}
		c := &http.Client{Timeout: 20 * time.Second, Transport: &http.Transport{TLSClientConfig: PinnedTLS(o.CAFP),
			DialContext: (&net.Dialer{Timeout: 5 * time.Second}).DialContext}}
		res, err := try("https://"+hp+"/peer/join", c)
		if err == nil {
			return res, nil
		}
		var pe *permanentErr
		if errors.As(err, &pe) {
			return nil, err
		}
		lastErr = err
	}
	if o.URL != "" {
		res, err := try(strings.TrimRight(o.URL, "/")+"/api/v1/cluster/join", &http.Client{Timeout: 30 * time.Second})
		if err == nil {
			return res, nil
		}
		lastErr = err
	}
	if lastErr == nil {
		lastErr = errors.New("no peers or URL to join")
	}
	return nil, lastErr
}

type permanentErr struct {
	err    error
	status int
}

func (e *permanentErr) Error() string { return e.err.Error() }

func pemFingerprint(p string) string {
	certs, err := parsePEMCerts([]byte(p))
	if err != nil || len(certs) == 0 {
		return ""
	}
	return Fingerprint(certs[0].Raw)
}

func parsePEMCerts(b []byte) ([]*x509.Certificate, error) {
	var out []*x509.Certificate
	for {
		var blk *pemBlock
		blk, b = decodePEM(b)
		if blk == nil {
			break
		}
		c, err := x509.ParseCertificate(blk.Bytes)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, nil
}

// DefaultPeerPort is the peer listener port.
const DefaultPeerPort = 7443

// AdvertiseAddrs returns the LAN address peers should dial.
func AdvertiseAddrs(port int) []string {
	if ip := hardware.PrimaryIPv4(); ip != "" {
		return []string{net.JoinHostPort(ip, strconv.Itoa(port))}
	}
	return nil
}

// DistDir holds downloadable binaries (CLI for every platform, daemon).
var DistDir = "/usr/local/lib/cloudify/dist"

// handleDownload serves binaries for joining nodes and CLI installs.
func (m *Module) handleDownload(w http.ResponseWriter, r *http.Request) {
	name := chi.URLParam(r, "name")
	if strings.ContainsAny(name, "/\\") || !(strings.HasPrefix(name, "cloudify") || name == "manifest.json" || name == "manifest.json.sig") {
		http.NotFound(w, r)
		return
	}
	// Released builds: serve the running version's own files, everything else
	// straight from the matching GitHub release so downloads always match the
	// cluster version (also after updates).
	if v := version.Version; v != "dev" {
		if _, err := update.ParseVersion(v); err == nil {
			local := filepath.Join(m.c.Cfg.DataPath("versions", update.Normalize(v)), strings.TrimSuffix(strings.TrimSuffix(name, "-linux-"+runtime.GOARCH), ".exe"))
			if name == "manifest.json" || name == "manifest.json.sig" {
				local = filepath.Join(m.c.Cfg.DataPath("versions", update.Normalize(v)), name)
			}
			if name == "cloudifyd-linux-"+runtime.GOARCH || name == "cloudify-linux-"+runtime.GOARCH || name == "manifest.json" || name == "manifest.json.sig" {
				if _, err := os.Stat(local); err == nil {
					w.Header().Set("Content-Disposition", "attachment; filename="+name)
					http.ServeFile(w, r, local)
					return
				}
			}
			http.Redirect(w, r, "https://github.com/"+update.DefaultRepo+"/releases/download/v"+update.Normalize(v)+"/"+name, http.StatusFound)
			return
		}
	}
	path := filepath.Join(DistDir, name)
	if _, err := os.Stat(path); err != nil {
		// Fall back to our own executable for the daemon on our architecture.
		if name == "cloudifyd-linux-"+runtime.GOARCH {
			if exe, err := os.Executable(); err == nil {
				path = exe
			}
		}
	}
	f, err := os.Open(path)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()
	st, _ := f.Stat()
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", "attachment; filename="+name)
	http.ServeContent(w, r, name, st.ModTime(), f)
}

func (m *Module) handleInstallScript(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/x-shellscript; charset=utf-8")
	fmt.Fprintf(w, "#!/bin/sh\nCLOUDIFY_URL=%s\nexport CLOUDIFY_URL\n", shellQuote(m.baseURL(r)))
	_, _ = w.Write(InstallScript)
}

// MeshPeers returns the peers that have a mesh identity.
func (b JoinBundle) MeshPeers() []PeerInfo {
	var out []PeerInfo
	for _, p := range b.Peers {
		if p.WGPublicKey != "" && p.SubnetIndex > 0 {
			out = append(out, p)
		}
	}
	return out
}
