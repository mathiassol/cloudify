package edge

import (
	"strings"
	"testing"
)

func TestNATOnlyCatchesTrafficForThisServer(t *testing.T) {
	s := natScript([]dnatRule{{Proto: "udp", Port: 27015, PodIP: "10.89.1.5", PodPrt: 27015}})
	pre := s[strings.Index(s, "chain prerouting"):strings.Index(s, "chain output")]
	// Traffic passing through (pods' own outbound connections) is not ours.
	if !strings.Contains(pre, "fib daddr type local udp dport 27015 dnat ip to 10.89.1.5:27015") {
		t.Fatalf("prerouting rule does not check the destination:\n%s", pre)
	}
	// The mesh and pods talking to their gateway or each other come first.
	mesh, bridge, rule := strings.Index(pre, `iifname "cfymesh" return`), strings.Index(pre, `iifname "cfy0" ip daddr { 10.89.0.0/16, 10.88.0.0/16 } return`), strings.Index(pre, "dport 27015")
	if mesh < 0 || bridge < 0 || mesh > rule || bridge > rule {
		t.Fatalf("mesh and pod bridge traffic not excluded first:\n%s", pre)
	}
}
