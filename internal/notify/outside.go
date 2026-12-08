package notify

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/mathiassol/cloudify/internal/cluster"
)

// Outside-in checks: a port forwarded on a home router cannot be tested from
// behind that router (hairpin NAT), so another server of the cluster with a
// different public address dials it from the internet and reports back.

// PeerRoutes lets other servers ask this one to dial an address.
func (m *Module) PeerRoutes(r chi.Router) {
	r.Get("/peer/notify/dial", func(w http.ResponseWriter, r *http.Request) {
		addr := r.URL.Query().Get("addr")
		host, port, err := net.SplitHostPort(addr)
		if err != nil || net.ParseIP(host) == nil || port == "" {
			http.Error(w, "bad address", http.StatusBadRequest)
			return
		}
		ip := net.ParseIP(host)
		if ip.IsLoopback() || ip.IsUnspecified() {
			http.Error(w, "not an address to check", http.StatusBadRequest)
			return
		}
		res := map[string]any{"ok": true}
		var d net.Dialer
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		defer cancel()
		if c, err := d.DialContext(ctx, "tcp", addr); err != nil {
			res = map[string]any{"ok": false, "error": probeErr(err).Error()}
		} else {
			_ = c.Close()
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(res)
	})
}

// outsider returns a server whose public address differs from ip (so it
// reaches ip from the internet), preferring one with the address on its
// own interface.
func (m *Module) outsider(ip string) (string, bool) {
	best := ""
	for _, n := range m.nodes.List() {
		pub := n.PublicIP
		if pub == "" {
			pub = n.Hardware.PublicIP
		}
		if n.ID == m.c.NodeID || n.Removed || pub == "" || pub == ip || !m.nodes.IsOnline(n.ID) {
			continue
		}
		if best == "" || n.PublicDirect {
			best = n.ID
		}
	}
	return best, best != ""
}

// dialFrom asks another server to open a TCP connection to addr.
func (m *Module) dialFrom(ctx context.Context, node, addr string) error {
	cl, _ := m.c.Module("cluster").(*cluster.Module)
	if cl == nil {
		return errors.New("no cluster")
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	resp, err := cl.PeerDo(ctx, node, http.MethodGet, "/peer/notify/dial?addr="+url.QueryEscape(addr), nil)
	if err != nil {
		return errOutsiderDown
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return errOutsiderDown // an older server
	}
	var out struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(resp.Body).Decode(&out) != nil {
		return errOutsiderDown
	}
	if !out.OK {
		return errors.New(strings.TrimSpace(out.Error))
	}
	return nil
}

// errOutsiderDown means the check could not be made (not that it failed).
var errOutsiderDown = errors.New("the checking server did not answer")
