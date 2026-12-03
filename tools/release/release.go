package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/mathiassol/cloudify/internal/update"
)

const dist = "dist"

// targets are the published binaries.
var targets = []struct{ name, pkg, goos, goarch string }{
	{"cloudifyd-linux-amd64", "./cmd/cloudifyd", "linux", "amd64"},
	{"cloudifyd-linux-arm64", "./cmd/cloudifyd", "linux", "arm64"},
	{"cloudify-linux-amd64", "./cmd/cloudify", "linux", "amd64"},
	{"cloudify-linux-arm64", "./cmd/cloudify", "linux", "arm64"},
	{"cloudify-darwin-amd64", "./cmd/cloudify", "darwin", "amd64"},
	{"cloudify-darwin-arm64", "./cmd/cloudify", "darwin", "arm64"},
	{"cloudify-windows-amd64.exe", "./cmd/cloudify", "windows", "amd64"},
	{"cloudify-windows-arm64.exe", "./cmd/cloudify", "windows", "arm64"},
}

func build(version string) error {
	version = update.Normalize(version)
	if _, err := update.ParseVersion(version); err != nil {
		return err
	}
	if err := os.MkdirAll(dist, 0o755); err != nil {
		return err
	}
	if _, err := os.Stat("internal/console/dist/index.html"); err != nil {
		return errors.New("console not built: run (cd web && npm ci && npm run build) first")
	}
	commit, _ := exec.Command("git", "rev-parse", "--short", "HEAD").Output()
	ld := fmt.Sprintf("-s -w -X github.com/mathiassol/cloudify/internal/version.Version=%s -X github.com/mathiassol/cloudify/internal/version.Commit=%s",
		version, strings.TrimSpace(string(commit)))
	if f := os.Getenv("CLOUDIFY_TEST_FAULT"); f != "" {
		ld += " -X github.com/mathiassol/cloudify/internal/version.TestFault=" + f
	}
	for _, t := range selected() {
		cmd := exec.Command("go", "build", "-trimpath", "-ldflags", ld, "-o", filepath.Join(dist, t.name), t.pkg)
		cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS="+t.goos, "GOARCH="+t.goarch)
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		fmt.Println("building", t.name)
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("build %s: %w", t.name, err)
		}
	}
	return stampInstaller(version)
}

// notes is the maintainer-written release description (release/notes/vX.Y.Z.yaml).
type notes struct {
	Priority       string        `yaml:"priority"`
	Security       bool          `yaml:"security"`
	Channel        string        `yaml:"channel"`
	Summary        string        `yaml:"summary"`
	Notes          string        `yaml:"notes"`
	MinUpgradeFrom string        `yaml:"minUpgradeFrom"`
	Impact         update.Impact `yaml:"impact"`
}

func fileSHA(path string) (string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	return hex.EncodeToString(h.Sum(nil)), n, err
}

func manifest(version, notesPath string) error {
	version = update.Normalize(version)
	b, err := os.ReadFile(notesPath)
	if err != nil {
		return fmt.Errorf("release notes: %w", err)
	}
	var n notes
	if err := yaml.Unmarshal(b, &n); err != nil {
		return fmt.Errorf("parse %s: %w", notesPath, err)
	}
	if n.Channel == "" {
		n.Channel = "stable"
		if v, _ := update.ParseVersion(version); v.Pre != "" {
			n.Channel = "beta"
		}
	}
	if n.Impact.Pods == "" {
		n.Impact.Pods = update.PodsNone
	}
	m := update.Manifest{Schema: 1, Version: version, Channel: n.Channel, PublishedAt: time.Now().UTC().Truncate(time.Second),
		Priority: n.Priority, Security: n.Security, Summary: strings.TrimSpace(n.Summary), Notes: strings.TrimSpace(n.Notes),
		MinUpgradeFrom: update.Normalize(n.MinUpgradeFrom), Impact: n.Impact, Assets: map[string]update.Asset{}}
	for _, t := range selected() {
		sum, size, err := fileSHA(filepath.Join(dist, t.name))
		if err != nil {
			return fmt.Errorf("%s: %w (run build first)", t.name, err)
		}
		m.Assets[t.name] = update.Asset{SHA256: sum, Size: size}
	}
	if sum, size, err := fileSHA(filepath.Join(dist, "install.sh")); err == nil {
		m.Assets["install.sh"] = update.Asset{SHA256: sum, Size: size}
	}
	if err := m.Validate(); err != nil {
		return err
	}
	out, _ := json.MarshalIndent(m, "", "  ")
	if err := os.WriteFile(filepath.Join(dist, "manifest.json"), out, 0o644); err != nil {
		return err
	}
	// Human-readable checksums too.
	var lines []string
	for name, a := range m.Assets {
		lines = append(lines, a.SHA256+"  "+name)
	}
	sort.Strings(lines)
	if err := os.WriteFile(filepath.Join(dist, "SHA256SUMS"), []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		return err
	}
	return writeNotes(m)
}

func sign() error {
	key := os.Getenv("CLOUDIFY_RELEASE_KEY")
	if key == "" {
		if p := os.Getenv("CLOUDIFY_RELEASE_KEY_FILE"); p != "" {
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			key = string(b)
		}
	}
	if key == "" {
		return errors.New("set CLOUDIFY_RELEASE_KEY or CLOUDIFY_RELEASE_KEY_FILE")
	}
	data, err := os.ReadFile(filepath.Join(dist, "manifest.json"))
	if err != nil {
		return err
	}
	sig, err := update.Sign(data, key)
	if err != nil {
		return err
	}
	if err := update.Verify(data, sig); err != nil && os.Getenv("CLOUDIFY_SKIP_EMBEDDED_CHECK") == "" {
		return fmt.Errorf("signature does not verify with the public key embedded in this build: %w", err)
	}
	return os.WriteFile(filepath.Join(dist, "manifest.json.sig"), []byte(sig+"\n"), 0o644)
}

func verify() error {
	data, err := os.ReadFile(filepath.Join(dist, "manifest.json"))
	if err != nil {
		return err
	}
	sig, err := os.ReadFile(filepath.Join(dist, "manifest.json.sig"))
	if err != nil {
		return err
	}
	m, err := update.ParseSigned(data, string(sig))
	if err != nil {
		return err
	}
	for name, a := range m.Assets {
		sum, _, err := fileSHA(filepath.Join(dist, name))
		if err != nil {
			return err
		}
		if sum != a.SHA256 {
			return fmt.Errorf("%s checksum mismatch", name)
		}
	}
	fmt.Printf("release %s verified (%d assets, priority %s, pods: %s)\n", m.Version, len(m.Assets), m.Priority, m.Impact.Pods)
	return nil
}

// writeNotes renders dist/RELEASE_NOTES.md for the GitHub release page.
func writeNotes(m update.Manifest) error {
	var b strings.Builder
	tag := strings.ToUpper(m.Priority[:1]) + m.Priority[1:] + " priority"
	if m.Security {
		tag = "**Security update** · " + tag
	}
	fmt.Fprintf(&b, "%s\n\n%s\n\n", tag, m.Summary)
	if m.Notes != "" {
		fmt.Fprintf(&b, "%s\n\n", m.Notes)
	}
	pods := map[string]string{update.PodsNone: "Pods keep running.", update.PodsVMRestart: "KVM VM pods restart once.", update.PodsRestart: "All pods restart once."}[m.Impact.Pods]
	fmt.Fprintf(&b, "### Downtime\n\n- %s\n- Console: no downtime on clusters with 2+ servers (rolling update); about %ds on a single server.\n",
		pods, 3+m.Impact.ExtraDowntimeSeconds)
	if m.Impact.StateMigration {
		b.WriteString("- Migrates stored data; the state is backed up first and restored automatically on rollback.\n")
	}
	if m.Impact.Notes != "" {
		fmt.Fprintf(&b, "- %s\n", m.Impact.Notes)
	}
	if m.MinUpgradeFrom != "" {
		fmt.Fprintf(&b, "\nRequires Cloudify %s or newer to update directly.\n", m.MinUpgradeFrom)
	}
	b.WriteString("\n### Update\n\nConsole → Settings → Updates, or `cloudify system update " + m.Version + "`. ")
	b.WriteString("Every update is signature-checked, health-checked and rolled back automatically if something is clearly wrong.\n\n")
	b.WriteString("### Install on a new server\n\n```sh\ncurl -fsSL https://github.com/mathiassol/cloudify/releases/latest/download/install.sh | sudo bash\n```\n\n")
	b.WriteString("This version exactly: `curl -fsSL https://github.com/mathiassol/cloudify/releases/download/v" + m.Version + "/install.sh | sudo bash`\n")
	return os.WriteFile(filepath.Join(dist, "RELEASE_NOTES.md"), []byte(b.String()), 0o644)
}

// selected filters targets with CLOUDIFY_TARGETS (comma-separated name
// suffixes, e.g. "linux-amd64") for quick local test builds.
func selected() []struct{ name, pkg, goos, goarch string } {
	f := os.Getenv("CLOUDIFY_TARGETS")
	if f == "" {
		return targets
	}
	var out []struct{ name, pkg, goos, goarch string }
	for _, t := range targets {
		for _, s := range strings.Split(f, ",") {
			if strings.HasSuffix(strings.TrimSuffix(t.name, ".exe"), strings.TrimSpace(s)) {
				out = append(out, t)
			}
		}
	}
	return out
}

// stampInstaller writes dist/install.sh pinned to this release.
func stampInstaller(version string) error {
	b, err := os.ReadFile("scripts/install.sh")
	if err != nil {
		return err
	}
	s := strings.Replace(string(b), `CFY_RELEASE_VERSION=""`, `CFY_RELEASE_VERSION="`+version+`"`, 1)
	if s == string(b) {
		return errors.New("scripts/install.sh has no CFY_RELEASE_VERSION placeholder")
	}
	return os.WriteFile(filepath.Join(dist, "install.sh"), []byte(s), 0o755)
}
