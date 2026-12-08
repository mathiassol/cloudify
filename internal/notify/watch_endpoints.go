package notify

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"time"

	"github.com/mathiassol/cloudify/internal/core"
	"github.com/mathiassol/cloudify/internal/edge"
	"github.com/mathiassol/cloudify/internal/pods"
)

// Endpoint probing: one server checks every active endpoint the way a
// visitor reaches it (HTTPS through Cloudflare, or a TCP connection to the
// public address) and alerts after several failures in a row.

var (
	// EndpointInterval is the time between probe rounds (shortened in tests).
	EndpointInterval = 2 * time.Minute
	// EndpointFailures is how many failed probes in a row raise an alert.
	EndpointFailures = 3
)

func (m *Module) watchEndpoints(ctx context.Context) {
	if m.edge == nil {
		return
	}
	t := time.NewTicker(EndpointInterval)
	defer t.Stop()
	fails := map[string]int{}
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if !m.responsible() {
			continue
		}
		seen := map[string]bool{}
		for _, e := range m.edge.List() {
			seen[e.ID] = true
			if e.Status.State != edge.StateActive || !m.podRunning(e.Pod) {
				fails[e.ID] = 0
				continue
			}
			err, ok := m.probeEndpoint(ctx, e)
			if !ok {
				continue // cannot be checked from here
			}
			key := "endpoint:" + e.ID
			if err == nil {
				if fails[e.ID] >= EndpointFailures && m.isOpen(key) {
					m.c.RaiseAlert(core.Alert{Kind: "endpoint.reachable", Key: key, Resolved: true, Resource: "pod:" + e.Pod, Link: "/pods/" + e.Pod,
						Title: e.Host + " answers again"})
				}
				fails[e.ID] = 0
				continue
			}
			fails[e.ID]++
			if fails[e.ID] == EndpointFailures {
				m.c.RaiseAlert(core.Alert{Kind: "endpoint.unreachable", Severity: core.SeverityWarning, Key: key, Resource: "pod:" + e.Pod,
					Link: "/pods/" + e.Pod, Title: e.Host + " is unreachable",
					Message: fmt.Sprintf("%s (checked %d times over %s). The pod %s is running.", err, EndpointFailures, EndpointInterval*time.Duration(EndpointFailures-1), e.Pod)})
			}
		}
		for id := range fails {
			if !seen[id] {
				delete(fails, id)
			}
		}
	}
}

func (m *Module) podRunning(name string) bool {
	pm, _ := m.c.Module("pods").(*pods.Module)
	if pm == nil {
		return false
	}
	p, ok := pm.Get(name)
	return ok && p.Desired == pods.DesiredRunning && p.Status.Phase == pods.PhaseRunning
}

var probeClient = &http.Client{
	Timeout: 15 * time.Second,
	Transport: &http.Transport{Proxy: nil, DisableKeepAlives: true, TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12},
		DialContext: (&net.Dialer{Timeout: 10 * time.Second}).DialContext},
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// probeEndpoint checks one endpoint. ok is false when it cannot be checked
// reliably from this server.
func (m *Module) probeEndpoint(ctx context.Context, e edge.Endpoint) (err error, ok bool) {
	switch e.Kind {
	case edge.KindHTTP:
		ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+e.Host+"/", nil)
		req.Header.Set("User-Agent", "Cloudify-EndpointCheck/1")
		resp, err := probeClient.Do(req)
		if err != nil {
			return probeErr(err), true
		}
		resp.Body.Close()
		// Any answer from the app counts, also 404 or 401. Gateway errors
		// mean the request reached Cloudflare but not the app.
		if resp.StatusCode == 502 || resp.StatusCode == 503 || resp.StatusCode == 504 || (resp.StatusCode >= 520 && resp.StatusCode <= 530) {
			return fmt.Errorf("HTTP %d from Cloudflare: the app behind it does not answer", resp.StatusCode), true
		}
		return nil, true
	case edge.KindTCP:
		ip := e.Status.PublicIP
		if ip == "" || e.PublicPort == 0 {
			return nil, false
		}
		// A server behind the same router as the address cannot see it from
		// outside (hairpin NAT). Then another server with a different public
		// address checks it; with none, the endpoint is skipped.
		addr := net.JoinHostPort(ip, strconv.Itoa(e.PublicPort))
		if !e.Status.Direct && m.publicIP() == ip {
			node, ok := m.outsider(ip)
			if !ok {
				return nil, false
			}
			err := m.dialFrom(ctx, node, addr)
			if errors.Is(err, errOutsiderDown) {
				return nil, false
			}
			return err, true
		}
		var d net.Dialer
		cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		c, err := d.DialContext(cctx, "tcp", addr)
		if err != nil {
			return probeErr(err), true
		}
		_ = c.Close()
		return nil, true
	}
	return nil, false // UDP cannot be checked without speaking the protocol
}

func probeErr(err error) error {
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return errors.New("no answer within 10 seconds")
	}
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return fmt.Errorf("DNS lookup failed: %s", dnsErr.Err)
	}
	return err
}

// publicIP is this server's public address.
func (m *Module) publicIP() string {
	if n, ok := m.nodes.Get(m.c.NodeID); ok {
		if n.PublicIP != "" {
			return n.PublicIP
		}
		return n.Hardware.PublicIP
	}
	return ""
}
