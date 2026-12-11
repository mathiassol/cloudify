package edge

import (
	"fmt"
	"sort"
	"strings"
)

// dnatRule forwards a public port to a pod in the kernel. Kernel forwarding
// keeps game/TCP/UDP connections alive while cloudifyd restarts (updates).
type dnatRule struct {
	Proto  string // tcp | udp
	Port   int
	PodIP  string
	PodPrt int
}

const natTable = "cloudify-endpoints"

// The pod bridge and mesh interface and their address ranges (see
// pods.Module and the mesh package).
const (
	podBridge   = "cfy0"
	meshIface   = "cfymesh"
	podCIDR     = "10.89.0.0/16"
	meshCIDR    = "10.88.0.0/16"
	natPrologue = `    iifname "` + meshIface + `" return
    iifname "` + podBridge + `" ip daddr { ` + podCIDR + `, ` + meshCIDR + ` } return
`
)

// natScript is the nft script for rules. Only traffic addressed to this
// server is forwarded: never traffic passing through it (pods' outbound
// connections), nor pods talking to their gateway (DNS, DHCP) or the mesh.
// Pods may still reach an endpoint through the server's own addresses.
func natScript(rules []dnatRule) string {
	sort.Slice(rules, func(i, j int) bool { return rules[i].Port < rules[j].Port })
	var pre, out strings.Builder
	for _, r := range rules {
		fmt.Fprintf(&pre, "    fib daddr type local %s dport %d dnat ip to %s:%d\n", r.Proto, r.Port, r.PodIP, r.PodPrt)
		fmt.Fprintf(&out, "    fib daddr type local ip daddr != 127.0.0.0/8 %s dport %d dnat ip to %s:%d\n", r.Proto, r.Port, r.PodIP, r.PodPrt)
	}
	return fmt.Sprintf(`table ip %[1]s
delete table ip %[1]s
table ip %[1]s {
  chain prerouting {
    type nat hook prerouting priority dstnat; policy accept;
%[4]s%[2]s  }
  chain output {
    type nat hook output priority -100; policy accept;
    ip daddr { %[5]s, %[6]s } return
%[3]s  }
}
`, natTable, pre.String(), out.String(), natPrologue, podCIDR, meshCIDR)
}
