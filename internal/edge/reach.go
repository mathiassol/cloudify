package edge

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/mathiassol/cloudify/internal/hardware"
	"github.com/mathiassol/cloudify/internal/nodes"
)

// exposePort decides how a raw (TCP/UDP) endpoint whose pod runs on this node
// is reached from the internet, points DNS there and records the outcome:
//
//  1. directly, when this server has its public IP itself (VPS, dedicated);
//  2. through the router, when it accepts a UPnP port mapping;
//  3. through another server of the cluster that is directly reachable (TCP
//     and UDP):
//     it accepts the connections and forwards them over the mesh;
//  4. otherwise it needs a manual port forward (private access always works
//     with `cloudify forward`).
func (m *Module) exposePort(e Endpoint) {
	proto := strings.ToUpper(e.Kind)
	ip := m.publicIPFor(m.c.NodeID)
	// IPv6 rarely passes a router's NAT: a server with a global IPv6 is
	// reachable on it directly.
	defer func() {
		if st, ok, _ := m.endpoints.Get(e.ID); ok && st.Status.Via == "" {
			m.pointAAAA(e, m.selfIPv6())
		}
	}()
	if ip != "" && m.isLocal(ip) {
		m.pointA(e, ip)
		m.setStatus(e.ID, EndpointStatus{State: StateActive, Direct: true, PublicIP: ip,
			Message: "This server has its own public IP, so no port forwarding is needed. If it cannot be reached, check your provider's firewall (security group)."})
		return
	}
	lan := hardware.PrimaryIPv4()
	upnpErr := m.mapPort(proto, e.PublicPort, lan, "cloudify "+e.Host)
	if upnpErr == nil {
		m.pointA(e, ip)
		m.setStatus(e.ID, EndpointStatus{State: StateActive, UPnP: true, PublicIP: ip, Message: "Port opened automatically on your router (UPnP)."})
		return
	}
	if gw, ok := m.gatewayNode(e.Kind); ok {
		if err := m.pointA(e, gw.PublicIP); err == nil {
			m.pointAAAA(e, gw.PublicIPv6)
			m.setStatus(e.ID, EndpointStatus{State: StateActive, PublicIP: gw.PublicIP, Via: gw.ID, ViaName: gw.Name,
				Message: fmt.Sprintf("This server cannot accept incoming connections, so %s (public IP) accepts them and forwards them over the mesh.", gw.Name)})
			return
		}
	}
	m.log.Info("no automatic way in for endpoint", "endpoint", e.Host, "upnp", upnpErr)
	m.pointA(e, ip)
	msg := "Your router did not accept an automatic port mapping (UPnP), and no other server in this cluster has a public IP to act as a gateway."
	m.setStatus(e.ID, EndpointStatus{State: StateNeedsForward, PublicIP: ip, Message: msg,
		ForwardHint: fmt.Sprintf("Forward %s port %d on your router to %s:%d", proto, e.PublicPort, lan, e.PublicPort)})
}

func (m *Module) isLocal(ip string) bool {
	if m.IsLocalIP != nil {
		return m.IsLocalIP(ip)
	}
	return hardware.IsLocalIP(ip)
}

func (m *Module) mapPort(proto string, port int, lan, desc string) error {
	if m.PortMapper != nil {
		return m.PortMapper(proto, port, lan, desc)
	}
	return m.upnpClient().Map(proto, port, lan, desc)
}

// gatewayNode picks another online server that is directly reachable (for
// UDP, one whose version relays UDP).
func (m *Module) gatewayNode(kind string) (nodes.Node, bool) {
	for _, n := range m.nodes.List() {
		if kind == KindUDP && !n.Has(nodes.FeatureUDPGateway) {
			continue
		}
		if n.ID != m.c.NodeID && n.PublicDirect && n.PublicIP != "" && !n.Cordoned && m.nodes.IsOnline(n.ID) {
			return n, true
		}
	}
	return nodes.Node{}, false
}

// pointA makes the endpoint's A record point at ip (no-op when it already does
// or Cloudflare is not configured).
func (m *Module) pointA(e Endpoint, ip string) error {
	if ip == "" || e.ZoneID == "" || !m.Configured() || e.Status.PublicIP == ip {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := m.updateA(ctx, e, ip); err != nil {
		m.log.Warn("point endpoint DNS", "host", e.Host, "ip", ip, "err", err)
		return err
	}
	return nil
}
