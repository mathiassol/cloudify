//go:build linux

package edge

import (
	"fmt"
	"os/exec"
	"strings"
)

// applyDNAT atomically replaces the endpoint NAT table.
func applyDNAT(rules []dnatRule) error {
	if _, err := exec.LookPath("nft"); err != nil {
		return err
	}
	script := natScript(rules)
	cmd := exec.Command("nft", "-f", "-")
	cmd.Stdin = strings.NewReader(script)
	if b, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("nft: %v: %s", err, b)
	}
	return nil
}
