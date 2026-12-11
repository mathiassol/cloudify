//go:build linux

// Package podnet manages the node's pod network: a Linux bridge with a /24,
// per-pod network namespaces wired with veth pairs, tap devices for VMs, and
// nftables rules for NAT egress and isolation.
package podnet

import (
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/vishvananda/netlink"
	"github.com/vishvananda/netns"
)

// NetnsDir is where named network namespaces live.
const NetnsDir = "/var/run/netns"

// Network is the node-local pod network.
type Network struct {
	Bridge  string
	Subnet  *net.IPNet
	Gateway net.IP
	// Cluster is the whole pod range (for NAT exclusion), e.g. 10.89.0.0/16.
	Cluster *net.IPNet

	mu          sync.Mutex
	peers       []string // "a . b" pairs allowed to talk
	peersKey    string
	peersLoaded bool
}

// New parses the node subnet (e.g. "10.89.1.0/24").
func New(bridge, subnet, cluster string) (*Network, error) {
	_, sn, err := net.ParseCIDR(subnet)
	if err != nil {
		return nil, err
	}
	_, cl, err := net.ParseCIDR(cluster)
	if err != nil {
		return nil, err
	}
	gw := make(net.IP, 4)
	copy(gw, sn.IP.To4())
	gw[3] = 1
	return &Network{Bridge: bridge, Subnet: sn, Gateway: gw, Cluster: cl}, nil
}

// PrefixLen returns the subnet mask length.
func (n *Network) PrefixLen() int { ones, _ := n.Subnet.Mask.Size(); return ones }

// Ensure creates the bridge, assigns the gateway address, enables forwarding
// and installs nftables rules. Idempotent.
func (n *Network) Ensure() error {
	br, err := netlink.LinkByName(n.Bridge)
	if err != nil {
		la := netlink.NewLinkAttrs()
		la.Name = n.Bridge
		if err := netlink.LinkAdd(&netlink.Bridge{LinkAttrs: la}); err != nil && !os.IsExist(err) {
			return fmt.Errorf("create bridge: %w", err)
		}
		if br, err = netlink.LinkByName(n.Bridge); err != nil {
			return err
		}
	}
	addr := &netlink.Addr{IPNet: &net.IPNet{IP: n.Gateway, Mask: n.Subnet.Mask}}
	addrs, _ := netlink.AddrList(br, netlink.FAMILY_V4)
	has := false
	for _, a := range addrs {
		if a.IP.Equal(n.Gateway) {
			has = true
		}
	}
	if !has {
		if err := netlink.AddrAdd(br, addr); err != nil && !os.IsExist(err) {
			return fmt.Errorf("bridge addr: %w", err)
		}
	}
	if err := netlink.LinkSetUp(br); err != nil {
		return err
	}
	_ = os.WriteFile("/proc/sys/net/ipv4/ip_forward", []byte("1"), 0o644)
	// Pods sit on isolated bridge ports. With proxy ARP (private-VLAN style)
	// the host answers for other pods, so pod-to-pod traffic is routed
	// through the host, where the firewall lets project members through.
	for _, k := range []string{"proxy_arp", "proxy_arp_pvlan"} {
		_ = os.WriteFile(filepath.Join("/proc/sys/net/ipv4/conf", n.Bridge, k), []byte("1"), 0o644)
	}
	if err := n.applyFirewall(); err != nil {
		return err
	}
	return n.loadPeers()
}

// SetPeers allows traffic between every two addresses of each group (the
// pods of one project environment, on any server). Everything else between
// pods stays blocked.
func (n *Network) SetPeers(groups [][]net.IP) error {
	var pairs []string
	for _, g := range groups {
		for _, a := range g {
			for _, b := range g {
				if a.Equal(b) || a.To4() == nil || b.To4() == nil {
					continue
				}
				pairs = append(pairs, a.String()+" . "+b.String())
			}
		}
	}
	sort.Strings(pairs)
	key := strings.Join(pairs, ",")
	n.mu.Lock()
	defer n.mu.Unlock()
	if key == n.peersKey && n.peersLoaded {
		return nil
	}
	n.peers, n.peersKey = pairs, key
	if err := n.writePeers(); err != nil {
		return err
	}
	n.peersLoaded = true
	return nil
}

func (n *Network) loadPeers() error {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.writePeers()
}

func (n *Network) writePeers() error {
	var b strings.Builder
	b.WriteString("flush set inet cloudify peers\n")
	if len(n.peers) > 0 {
		b.WriteString("add element inet cloudify peers { ")
		b.WriteString(strings.Join(n.peers, ", "))
		b.WriteString(" }\n")
	}
	cmd := exec.Command("nft", "-f", "-")
	cmd.Stdin = strings.NewReader(b.String())
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("nft peers: %v: %s", err, out)
	}
	return nil
}

// applyFirewall installs the pod network's rules. Pods may not reach
// link-local addresses: a cloud's metadata service (169.254.169.254) hands
// out the server's credentials and setup scripts. Nothing of Cloudify's
// lives there (a pod's gateway and name service are in the pod subnet).
func (n *Network) applyFirewall() error {
	rules := fmt.Sprintf(`table inet cloudify
delete table inet cloudify
table inet cloudify {
  chain postrouting {
    type nat hook postrouting priority srcnat; policy accept;
    ip saddr %[1]s ip daddr != %[2]s masquerade
  }
  set peers { type ipv4_addr . ipv4_addr; }
  chain forward {
    type filter hook forward priority filter - 5; policy accept;
    ip saddr . ip daddr @peers accept
    iifname "%[3]s" oifname "%[3]s" drop
    iifname "%[3]s" oifname "cfymesh" drop
    iifname "cfymesh" oifname "%[3]s" drop
    iifname "%[3]s" ip daddr 169.254.0.0/16 drop
    iifname "%[3]s" ip6 daddr fe80::/10 drop
    iifname "%[3]s" accept
    oifname "%[3]s" ct state established,related accept
  }
  chain input {
    type filter hook input priority filter - 5; policy accept;
    iifname "%[3]s" ct state established,related accept
    iifname "%[3]s" udp dport 67 accept
    iifname "%[3]s" ip daddr %[4]s udp dport 53 accept
    iifname "%[3]s" ip daddr %[4]s tcp dport 53 accept
    iifname "%[3]s" drop
  }
}
`, n.Subnet.String(), n.Cluster.String(), n.Bridge, n.Gateway.String())
	cmd := exec.Command("nft", "-f", "-")
	cmd.Stdin = strings.NewReader(rules)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("nft: %v: %s", err, out)
	}
	// Docker and friends set FORWARD policy DROP in iptables; allow our bridge.
	if _, err := exec.LookPath("iptables"); err == nil {
		for _, args := range [][]string{
			{"-C", "FORWARD", "-i", n.Bridge, "-j", "ACCEPT"},
			{"-C", "FORWARD", "-o", n.Bridge, "-j", "ACCEPT"},
		} {
			if exec.Command("iptables", args...).Run() != nil {
				args[0] = "-I"
				_ = exec.Command("iptables", args...).Run()
			}
		}
	}
	return nil
}

// hostIfName derives a stable ≤15 char interface name.
func hostIfName(prefix, name string) string {
	h := sha1.Sum([]byte(name))
	return prefix + hex.EncodeToString(h[:])[:15-len(prefix)]
}

// NetnsPath returns the namespace path for a pod.
func NetnsPath(name string) string { return filepath.Join(NetnsDir, "cfy-"+name) }

// Attach creates the pod netns and veth wiring with a static IP. Idempotent.
func (n *Network) Attach(name string, ip net.IP) (string, error) {
	nsName := "cfy-" + name
	path := NetnsPath(name)
	if _, err := os.Stat(path); err != nil {
		if out, err := exec.Command("ip", "netns", "add", nsName).CombinedOutput(); err != nil {
			return "", fmt.Errorf("netns add: %v: %s", err, out)
		}
	}
	nsh, err := netns.GetFromPath(path)
	if err != nil {
		return "", err
	}
	defer nsh.Close()
	inner, err := netlink.NewHandleAt(nsh)
	if err != nil {
		return "", err
	}
	defer inner.Close()

	if l, err := inner.LinkByName("eth0"); err == nil {
		// Already wired: make sure the address is right.
		addrs, _ := inner.AddrList(l, netlink.FAMILY_V4)
		for _, a := range addrs {
			if a.IP.Equal(ip) {
				return path, nil
			}
		}
		_ = inner.LinkDel(l)
	}
	hostName := hostIfName("cfv", name)
	if old, err := netlink.LinkByName(hostName); err == nil {
		_ = netlink.LinkDel(old)
	}
	br, err := netlink.LinkByName(n.Bridge)
	if err != nil {
		return "", fmt.Errorf("bridge missing: %w", err)
	}
	la := netlink.NewLinkAttrs()
	la.Name = hostName
	la.MTU = br.Attrs().MTU
	peerTmp := hostIfName("cfp", name)
	veth := &netlink.Veth{LinkAttrs: la, PeerName: peerTmp}
	if err := netlink.LinkAdd(veth); err != nil {
		return "", fmt.Errorf("veth add: %w", err)
	}
	host, err := netlink.LinkByName(hostName)
	if err != nil {
		return "", err
	}
	if err := netlink.LinkSetMaster(host, br); err != nil {
		return "", err
	}
	// Pods cannot talk to each other directly (bridge port isolation).
	_ = netlink.LinkSetIsolated(host, true)
	if err := netlink.LinkSetUp(host); err != nil {
		return "", err
	}
	peer, err := netlink.LinkByName(peerTmp)
	if err != nil {
		return "", err
	}
	if err := netlink.LinkSetNsFd(peer, int(nsh)); err != nil {
		return "", err
	}
	peer, err = inner.LinkByName(peerTmp)
	if err != nil {
		return "", err
	}
	if err := inner.LinkSetName(peer, "eth0"); err != nil {
		return "", err
	}
	if err := inner.AddrAdd(peer, &netlink.Addr{IPNet: &net.IPNet{IP: ip, Mask: n.Subnet.Mask}}); err != nil {
		return "", err
	}
	if err := inner.LinkSetUp(peer); err != nil {
		return "", err
	}
	if lo, err := inner.LinkByName("lo"); err == nil {
		_ = inner.LinkSetUp(lo)
	}
	if err := inner.RouteAdd(&netlink.Route{LinkIndex: peer.Attrs().Index, Gw: n.Gateway}); err != nil && !os.IsExist(err) {
		return "", fmt.Errorf("default route: %w", err)
	}
	return path, nil
}

// Detach removes the pod netns and its veth.
func (n *Network) Detach(name string) error {
	if l, err := netlink.LinkByName(hostIfName("cfv", name)); err == nil {
		_ = netlink.LinkDel(l)
	}
	if _, err := os.Stat(NetnsPath(name)); err == nil {
		if out, err := exec.Command("ip", "netns", "del", "cfy-"+name).CombinedOutput(); err != nil {
			return fmt.Errorf("netns del: %v: %s", err, out)
		}
	}
	return nil
}

// CreateTap creates an isolated tap device on the bridge for a VM.
func (n *Network) CreateTap(name string) (string, error) {
	tapName := hostIfName("cft", name)
	if _, err := netlink.LinkByName(tapName); err == nil {
		return tapName, nil
	}
	la := netlink.NewLinkAttrs()
	la.Name = tapName
	tap := &netlink.Tuntap{LinkAttrs: la, Mode: netlink.TUNTAP_MODE_TAP, Flags: netlink.TUNTAP_DEFAULTS | netlink.TUNTAP_NO_PI}
	if err := netlink.LinkAdd(tap); err != nil {
		return "", fmt.Errorf("tap add: %w", err)
	}
	l, err := netlink.LinkByName(tapName)
	if err != nil {
		return "", err
	}
	br, err := netlink.LinkByName(n.Bridge)
	if err != nil {
		return "", err
	}
	if err := netlink.LinkSetMaster(l, br); err != nil {
		return "", err
	}
	_ = netlink.LinkSetIsolated(l, true)
	return tapName, netlink.LinkSetUp(l)
}

// DeleteTap removes a VM tap device.
func (n *Network) DeleteTap(name string) error {
	l, err := netlink.LinkByName(hostIfName("cft", name))
	if err != nil {
		var nf netlink.LinkNotFoundError
		if errors.As(err, &nf) {
			return nil
		}
		return nil
	}
	return netlink.LinkDel(l)
}

// Traffic returns the bytes a pod received and sent so far (counted on the
// host side of its veth or tap, where they are reversed).
func (n *Network) Traffic(name string) (rx, tx uint64, ok bool) {
	for _, prefix := range []string{"cfv", "cft"} {
		dir := filepath.Join("/sys/class/net", hostIfName(prefix, name), "statistics")
		hostRx, err1 := readCounter(filepath.Join(dir, "rx_bytes"))
		hostTx, err2 := readCounter(filepath.Join(dir, "tx_bytes"))
		if err1 == nil && err2 == nil {
			return hostTx, hostRx, true
		}
	}
	return 0, 0, false
}

func readCounter(p string) (uint64, error) {
	b, err := os.ReadFile(p)
	if err != nil {
		return 0, err
	}
	return strconv.ParseUint(strings.TrimSpace(string(b)), 10, 64)
}
