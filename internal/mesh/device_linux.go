//go:build linux

package mesh

import (
	"fmt"
	"log/slog"
	"net"
	"os"

	"github.com/vishvananda/netlink"
	"golang.zx2c4.com/wireguard/device"
	"golang.zx2c4.com/wireguard/tun"
)

// startDevice creates the mesh TUN interface, addresses it and routes the
// whole pod range (10.89.0.0/16) into it; the local pod subnet keeps its more
// specific route on the pod bridge.
func startDevice(b *magicBind, meshIP string, log *slog.Logger) (*device.Device, error) {
	if meshIP == "" {
		return nil, fmt.Errorf("node has no mesh address yet")
	}
	if _, err := os.Stat("/dev/net/tun"); err != nil {
		return nil, fmt.Errorf("/dev/net/tun missing: %w", err)
	}
	if l, err := netlink.LinkByName(Interface); err == nil {
		_ = netlink.LinkDel(l) // stale interface from a previous run
	}
	tdev, err := tun.CreateTUN(Interface, MTU)
	if err != nil {
		return nil, fmt.Errorf("create %s: %w", Interface, err)
	}
	level := device.LogLevelError
	if os.Getenv("CLOUDIFY_MESH_DEBUG") != "" {
		level = device.LogLevelVerbose
	}
	dev := device.NewDevice(tdev, b, device.NewLogger(level, "mesh: "))
	link, err := netlink.LinkByName(Interface)
	if err != nil {
		dev.Close()
		return nil, err
	}
	addr, err := netlink.ParseAddr(meshIP + "/16")
	if err != nil {
		dev.Close()
		return nil, err
	}
	if err := netlink.AddrReplace(link, addr); err != nil {
		dev.Close()
		return nil, fmt.Errorf("address %s: %w", meshIP, err)
	}
	if err := netlink.LinkSetUp(link); err != nil {
		dev.Close()
		return nil, err
	}
	_, pods, _ := net.ParseCIDR("10.89.0.0/16")
	if err := netlink.RouteReplace(&netlink.Route{LinkIndex: link.Attrs().Index, Dst: pods, Src: net.ParseIP(meshIP)}); err != nil {
		log.Warn("route to remote pod subnets", "err", err)
	}
	return dev, nil
}
