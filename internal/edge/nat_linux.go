//go:build linux

package edge

import (
	"fmt"
	"os/exec"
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

// applyDNAT atomically replaces the endpoint NAT table.
func applyDNAT(rules []dnatRule) error {
	if _, err := exec.LookPath("nft"); err != nil {
		return err
	}
	sort.Slice(rules, func(i, j int) bool { return rules[i].Port < rules[j].Port })
	var pre, out strings.Builder
	for _, r := range rules {
		fmt.Fprintf(&pre, "    %s dport %d dnat ip to %s:%d\n", r.Proto, r.Port, r.PodIP, r.PodPrt)
		fmt.Fprintf(&out, "    fib daddr type local ip daddr != 127.0.0.0/8 %s dport %d dnat ip to %s:%d\n", r.Proto, r.Port, r.PodIP, r.PodPrt)
	}
	script := fmt.Sprintf(`table ip %[1]s
delete table ip %[1]s
table ip %[1]s {
  chain prerouting {
    type nat hook prerouting priority dstnat; policy accept;
%[2]s  }
  chain output {
    type nat hook output priority -100; policy accept;
%[3]s  }
}
`, natTable, pre.String(), out.String())
	cmd := exec.Command("nft", "-f", "-")
	cmd.Stdin = strings.NewReader(script)
	if b, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("nft: %v: %s", err, b)
	}
	return nil
}
