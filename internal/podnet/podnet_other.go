//go:build !linux

package podnet

import (
	"errors"
	"net"
)

var errUnsupported = errors.New("pod networking requires Linux")

// Network is a stub on non-Linux hosts.
type Network struct {
	Bridge  string
	Subnet  *net.IPNet
	Gateway net.IP
	Cluster *net.IPNet
}

func New(bridge, subnet, cluster string) (*Network, error) {
	_, sn, err := net.ParseCIDR(subnet)
	if err != nil {
		return nil, err
	}
	_, cl, _ := net.ParseCIDR(cluster)
	gw := append(net.IP(nil), sn.IP.To4()...)
	gw[3] = 1
	return &Network{Bridge: bridge, Subnet: sn, Gateway: gw, Cluster: cl}, nil
}
func (n *Network) PrefixLen() int                        { o, _ := n.Subnet.Mask.Size(); return o }
func (n *Network) Ensure() error                         { return errUnsupported }
func (n *Network) Attach(string, net.IP) (string, error) { return "", errUnsupported }
func (n *Network) Detach(string) error                   { return nil }
func (n *Network) SetPeers([][]net.IP) error             { return nil }
func (n *Network) CreateTap(string) (string, error)      { return "", errUnsupported }
func (n *Network) DeleteTap(string) error                { return nil }
func NetnsPath(name string) string                       { return "" }

func (n *Network) Traffic(string) (rx, tx uint64, ok bool) { return 0, 0, false }
