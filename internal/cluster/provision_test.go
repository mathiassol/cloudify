package cluster

import (
	"strings"
	"testing"
)

// The setup script keeps its join token out of the log, which only root
// can read.
func TestProvisionScriptKeepsTokenOutOfLog(t *testing.T) {
	s := ProvisionScript("https://c.example", "cfy_join_SECRET", "home")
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
