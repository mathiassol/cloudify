package cluster

import (
	"strings"
	"testing"
)

// The setup script keeps its join token out of the log, which only root
// can read.
func TestProvisionScriptKeepsTokenOutOfLog(t *testing.T) {
	s := ProvisionScript("https://c.example/join/cfy_join_SECRET", "", "home")
	lines := 0
	for _, l := range strings.Split(s, "\n") {
		if strings.Contains(l, "SECRET") {
			lines++
			if !strings.Contains(l, "> /etc/cloudify/setup-url") {
				t.Errorf("token outside the url file: %q", l)
			}
		}
		if _, after, ok := strings.Cut(l, "echo "); ok && strings.Contains(after, "$url") {
			t.Errorf("log line shows the url: %q", l)
		}
	}
	if lines != 1 {
		t.Errorf("token on %d lines", lines)
	}
	for _, want := range []string{`shown="${url%/join/*}/join/..."`, "chmod 0600 /var/log/cloudify-setup.log"} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %q", want)
		}
	}
	if i, j := strings.Index(s, "chmod 0600 /var/log/cloudify-setup.log"), strings.Index(s, "exec >>/var/log/cloudify-setup.log"); i < 0 || j < i {
		t.Error("log made private only after writing to it")
	}
}

// In LAN mode the join command and the setup script fetch over TLS pinned to
// the server's key, never over plain HTTP.
func TestLANJoinIsPinned(t *testing.T) {
	cmd := joinCommand("https://192.168.1.10:7443/join/cfy_join_SECRET", "abc+/=")
	if !strings.Contains(cmd, "--pinnedpubkey 'sha256//abc+/='") || !strings.Contains(cmd, "https://192.168.1.10:7443/") {
		t.Fatalf("command: %s", cmd)
	}
	if strings.Contains(joinCommand("https://c.example/join/x", ""), "pinned") {
		t.Fatal("a Cloudflare join command needs no pin")
	}
	s := ProvisionScript("https://192.168.1.10:7443/join/cfy_join_SECRET", "abc+/=", "")
	for _, want := range []string{"echo 'abc+/=' > /etc/cloudify/setup-pin", `copt="--pinnedpubkey sha256//$(cat /etc/cloudify/setup-pin) -k"`,
		`curl -fsS $copt --retry 3`, `[ -z "$copt" ] && command -v wget`, "rm -f /etc/cloudify/setup-url /etc/cloudify/setup-pin"} {
		if !strings.Contains(s, want) {
			t.Errorf("setup script missing %q", want)
		}
	}
	if strings.Contains(ProvisionScript("https://c.example/join/x", "", ""), "> /etc/cloudify/setup-pin") {
		t.Error("a Cloudflare setup script writes no pin")
	}
}
