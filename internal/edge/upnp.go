package edge

import (
	"errors"
	"sync"
	"time"

	"github.com/huin/goupnp/dcps/internetgateway2"
)

// portMapper is implemented by WANIPConnection1/2 and WANPPPConnection1 clients.
type portMapper interface {
	AddPortMapping(remoteHost string, externalPort uint16, protocol string, internalPort uint16,
		internalClient string, enabled bool, description string, leaseDuration uint32) error
}

type upnpClient struct {
	mu      sync.Mutex
	clients []portMapper
	scanned time.Time
	scanErr error
}

func newUPnP() *upnpClient { return &upnpClient{} }

func (u *upnpClient) discover() ([]portMapper, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if time.Since(u.scanned) < 10*time.Minute {
		return u.clients, u.scanErr
	}
	u.scanned = time.Now()
	u.clients, u.scanErr = nil, nil
	done := make(chan struct{})
	go func() {
		defer close(done)
		if cs, _, err := internetgateway2.NewWANIPConnection2Clients(); err == nil {
			for _, c := range cs {
				u.clients = append(u.clients, c)
			}
		}
		if cs, _, err := internetgateway2.NewWANIPConnection1Clients(); err == nil {
			for _, c := range cs {
				u.clients = append(u.clients, c)
			}
		}
		if cs, _, err := internetgateway2.NewWANPPPConnection1Clients(); err == nil {
			for _, c := range cs {
				u.clients = append(u.clients, c)
			}
		}
	}()
	select {
	case <-done:
	case <-time.After(8 * time.Second):
		u.scanErr = errors.New("UPnP discovery timed out")
		return nil, u.scanErr
	}
	if len(u.clients) == 0 {
		u.scanErr = errors.New("no UPnP internet gateway found on the network")
	}
	return u.clients, u.scanErr
}

// Map forwards external port to lanIP:port on every gateway that accepts it.
func (u *upnpClient) Map(proto string, port int, lanIP, desc string) error {
	clients, err := u.discover()
	if err != nil {
		return err
	}
	var last error
	for _, c := range clients {
		// Some routers reject infinite leases; fall back to one day (renewed by refresh).
		if err := c.AddPortMapping("", uint16(port), proto, uint16(port), lanIP, true, desc, 0); err == nil {
			return nil
		} else if err2 := c.AddPortMapping("", uint16(port), proto, uint16(port), lanIP, true, desc, 86400); err2 == nil {
			return nil
		} else {
			last = err2
		}
	}
	if last == nil {
		last = errors.New("gateway refused the mapping")
	}
	return last
}

var upnpInit sync.Mutex

func (m *Module) upnpClient() *upnpClient {
	upnpInit.Lock()
	defer upnpInit.Unlock()
	if m.upnp == nil {
		m.upnp = newUPnP()
	}
	return m.upnp
}

// MapUDP asks the router (UPnP) to forward a UDP port to this server; the
// mesh uses it so other sites can reach this node directly.
func (m *Module) MapUDP(port int, lanIP, desc string) error {
	return m.upnpClient().Map("UDP", port, lanIP, desc)
}
