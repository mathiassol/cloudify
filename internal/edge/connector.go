package edge

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"log/slog"
	"os"
	"os/exec"
	"strings"
	"time"
)

// connector runs cloudflared for the cluster tunnel.
type connector interface {
	start(ctx context.Context)
	stop()   // stop for good (token changed / tunnel removed)
	detach() // daemon is exiting: a systemd-managed connector keeps running
	status() map[string]any
	tokenIs(string) bool
}

func (s *supervisor) detach()               { s.stop() }
func (s *supervisor) tokenIs(t string) bool { return s.token == t }

// newConnector prefers a dedicated systemd unit so the console stays
// reachable through the tunnel while cloudifyd restarts (e.g. during updates);
// without systemd it supervises cloudflared as a child process.
func newConnector(log *slog.Logger, bin, token, hashFile, unit string) connector {
	if _, err := os.Stat("/run/systemd/system"); err == nil {
		if _, err := exec.LookPath("systemd-run"); err == nil {
			return &systemdConnector{log: log, bin: bin, token: token, hashFile: hashFile, unit: unit}
		}
	}
	return newSupervisor(log, bin, token)
}

const tunnelUnit = "cloudify-tunnel"

// nodeTunnelUnit runs this node's own tunnel (mesh relay).
const nodeTunnelUnit = "cloudify-node-tunnel"

type systemdConnector struct {
	log      *slog.Logger
	bin      string
	token    string
	hashFile string
	unit     string
}

func tokenHash(t string) string {
	h := sha256.Sum256([]byte(t))
	return hex.EncodeToString(h[:])
}

func unitActive(unit string) bool {
	return exec.Command("systemctl", "is-active", "--quiet", unit+".service").Run() == nil
}

func (c *systemdConnector) start(ctx context.Context) {
	if b, err := os.ReadFile(c.hashFile); err == nil && strings.TrimSpace(string(b)) == tokenHash(c.token) && unitActive(c.unit) {
		c.log.Info("adopted running tunnel connector", "unit", c.unit)
		return
	}
	_ = exec.Command("systemctl", "stop", c.unit+".service").Run()
	_ = exec.Command("systemctl", "reset-failed", c.unit+".service").Run()
	args := []string{"--unit", c.unit, "--description", "Cloudify Cloudflare tunnel connector",
		"--property=Restart=always", "--property=RestartSec=2", "--setenv=TUNNEL_TOKEN=" + c.token,
		c.bin, "tunnel", "--no-autoupdate", "--metrics", "127.0.0.1:0", "run"}
	if out, err := exec.CommandContext(ctx, "systemd-run", args...).CombinedOutput(); err != nil {
		c.log.Error("starting tunnel unit failed", "err", err, "out", strings.TrimSpace(string(out)))
		return
	}
	_ = os.WriteFile(c.hashFile, []byte(tokenHash(c.token)), 0o600)
}

func (c *systemdConnector) stop() {
	_ = exec.Command("systemctl", "stop", c.unit+".service").Run()
	_ = os.Remove(c.hashFile)
}

func (c *systemdConnector) detach() {}

func (c *systemdConnector) tokenIs(t string) bool { return c.token == t }

func (c *systemdConnector) status() map[string]any {
	st := map[string]any{"running": unitActive(c.unit), "managedBy": "systemd"}
	if out, err := exec.Command("systemctl", "show", "-p", "NRestarts", "--value", c.unit+".service").Output(); err == nil {
		st["restarts"] = strings.TrimSpace(string(out))
	}
	if out, err := exec.Command("systemctl", "show", "-p", "ActiveEnterTimestamp", "--value", c.unit+".service").Output(); err == nil {
		if t, err := time.Parse("Mon 2006-01-02 15:04:05 MST", strings.TrimSpace(string(out))); err == nil {
			st["since"] = t
		}
	}
	return st
}
