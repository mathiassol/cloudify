//go:build linux

package access

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestLinuxHostKeyFile(t *testing.T) {
	h := linuxHost{}
	a := account{Name: "test", Home: t.TempDir(), UID: os.Getuid(), GID: os.Getgid()}
	if c, err := h.readKeys(a); err != nil || c != "" {
		t.Fatalf("missing file: %q %v", c, err)
	}
	line, _ := newKey(t, "x")
	if err := h.writeKeys(a, line+"\n"); err != nil {
		t.Fatal(err)
	}
	if c, _ := h.readKeys(a); c != line+"\n" {
		t.Fatalf("read back %q", c)
	}
	st, _ := os.Stat(filepath.Join(a.Home, ".ssh"))
	fst, _ := os.Stat(filepath.Join(a.Home, ".ssh", "authorized_keys"))
	if st.Mode().Perm() != 0o700 || fst.Mode().Perm() != 0o600 {
		t.Fatalf("modes dir=%v file=%v", st.Mode().Perm(), fst.Mode().Perm())
	}
	if len(h.accounts()) == 0 || h.accounts()[0].Name != "root" {
		t.Fatal("accounts must start with root")
	}
	// Real sshd and journal, when present, must parse without errors.
	if out, err := h.sshdConfig(); err == nil && out != "" {
		cfg := parseSSHDConfig(out)
		t.Logf("sshd: port=%s passwordauthentication=%s permitrootlogin=%s", cfg["port"], cfg["passwordauthentication"], cfg["permitrootlogin"])
		if cfg["port"] == "" {
			t.Fatalf("sshd -T not parsed: %.200s", out)
		}
	}
	if _, err := h.authLog(time.Now().Add(-time.Hour), "Accepted "); err != nil {
		t.Logf("journal: %v", err)
	}
}

// TestLinuxPasswordLoginDropIn changes the machine's sshd configuration, so it
// only runs when CLOUDIFY_TEST_SSHD=1 (throwaway machines).
func TestLinuxPasswordLoginDropIn(t *testing.T) {
	if os.Getenv("CLOUDIFY_TEST_SSHD") != "1" || sshdBinary() == "" {
		t.Skip("set CLOUDIFY_TEST_SSHD=1 on a throwaway machine with sshd")
	}
	h := linuxHost{}
	pw := func() string {
		out, err := h.sshdConfig()
		if err != nil {
			t.Fatalf("sshd -T: %v %s", err, out)
		}
		return parseSSHDConfig(out)["passwordauthentication"]
	}
	before := pw()
	t.Cleanup(func() { _, _ = h.setPasswordLogin(false) })
	if ch, err := h.setPasswordLogin(true); err != nil || !ch {
		t.Fatalf("disable: %v %v", ch, err)
	}
	if got := pw(); got != "no" {
		t.Fatalf("after disable passwordauthentication=%s", got)
	}
	if ch, _ := h.setPasswordLogin(true); ch {
		t.Fatal("second disable reported a change")
	}
	if ch, err := h.setPasswordLogin(false); err != nil || !ch {
		t.Fatalf("enable: %v %v", ch, err)
	}
	if got := pw(); got != before {
		t.Fatalf("not restored: %s (was %s)", got, before)
	}
}
