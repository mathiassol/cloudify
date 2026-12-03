// Package access manages SSH access to the servers themselves: users' public
// keys (installed on every server for people with the Server login
// permission), a cluster-wide view of every key found on every server with
// its last logins, and the servers' password-login policy.
package access

import (
	"bufio"
	"encoding/base64"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
)

// Markers around the block Cloudify owns in authorized_keys. Lines outside
// the block are never rewritten, except on an explicit removal request or
// when the same key is also managed (adopted keys).
const (
	blockBegin = "# >>> cloudify managed keys: edit them in the Cloudify console >>>"
	blockEnd   = "# <<< cloudify managed keys <<<"
)

// ManagedKey is a key Cloudify installs.
type ManagedKey struct {
	Key     string // "type base64"
	Comment string
}

type keyLine struct {
	raw     string
	key     ssh.PublicKey
	comment string
	options []string
	managed bool
}

// parseKeyFile splits an authorized_keys file into lines, parsing keys.
func parseKeyFile(content string) []keyLine {
	var out []keyLine
	in := false
	sc := bufio.NewScanner(strings.NewReader(content))
	sc.Buffer(make([]byte, 64*1024), 1<<20)
	for sc.Scan() {
		raw := sc.Text()
		t := strings.TrimSpace(raw)
		switch t {
		case blockBegin:
			in = true
			out = append(out, keyLine{raw: raw, managed: true})
			continue
		case blockEnd:
			in = false
			out = append(out, keyLine{raw: raw, managed: true})
			continue
		}
		l := keyLine{raw: raw, managed: in}
		if t != "" && !strings.HasPrefix(t, "#") {
			if k, comment, opts, _, err := ssh.ParseAuthorizedKey([]byte(t)); err == nil {
				l.key, l.comment, l.options = k, comment, opts
			}
		}
		out = append(out, l)
	}
	return out
}

// FoundKey is a key present on a server.
type FoundKey struct {
	Account     string `json:"account"`
	Key         string `json:"key"` // "type base64" (public, safe to replicate)
	Fingerprint string `json:"fingerprint"`
	Type        string `json:"type"`
	Comment     string `json:"comment,omitempty"`
	Managed     bool   `json:"managed,omitempty"`
	Restricted  bool   `json:"restricted,omitempty"` // has options such as command= or from=
}

func keysIn(account, content string) []FoundKey {
	var out []FoundKey
	for _, l := range parseKeyFile(content) {
		if l.key == nil {
			continue
		}
		out = append(out, FoundKey{Account: account, Key: authorizedLine(l.key), Fingerprint: ssh.FingerprintSHA256(l.key),
			Type: l.key.Type(), Comment: l.comment, Managed: l.managed, Restricted: len(l.options) > 0})
	}
	return out
}

func authorizedLine(k ssh.PublicKey) string {
	return k.Type() + " " + base64.StdEncoding.EncodeToString(k.Marshal())
}

// renderKeyFile returns the new file content: the managed block replaced by
// want (dropped when empty), unmanaged lines kept except those whose
// fingerprint is in remove or whose key is also managed. changed reports
// whether anything differs; removed counts unmanaged lines dropped by remove.
func renderKeyFile(content string, want []ManagedKey, remove map[string]bool) (out string, changed bool, removed int) {
	managed := map[string]bool{}
	for _, k := range want {
		managed[k.Key] = true
	}
	var b strings.Builder
	for _, l := range parseKeyFile(content) {
		if l.managed {
			continue // the block is rewritten below
		}
		if l.key != nil {
			if remove[ssh.FingerprintSHA256(l.key)] {
				removed++
				continue
			}
			if managed[authorizedLine(l.key)] && len(l.options) == 0 {
				continue // now provided by the managed block
			}
		}
		b.WriteString(l.raw)
		b.WriteByte('\n')
	}
	body := strings.TrimRight(b.String(), "\n")
	if len(want) > 0 {
		var blk strings.Builder
		blk.WriteString(blockBegin + "\n")
		for _, k := range want {
			line := k.Key
			if k.Comment != "" {
				line += " " + k.Comment
			}
			blk.WriteString(line + "\n")
		}
		blk.WriteString(blockEnd + "\n")
		if body != "" {
			body += "\n\n"
		}
		body += blk.String()
	} else if body != "" {
		body += "\n"
	}
	return body, body != content, removed
}

// ParsePublicKey validates a user-supplied public key and normalises it.
func ParsePublicKey(s string) (key, typ, fingerprint, comment string, err error) {
	s = strings.TrimSpace(s)
	if strings.Contains(s, "PRIVATE KEY") {
		return "", "", "", "", errors.New("that is a private key; paste the public key (the .pub file) instead")
	}
	k, c, _, _, perr := ssh.ParseAuthorizedKey([]byte(s))
	if perr != nil {
		return "", "", "", "", errors.New("not an SSH public key (expected something like \"ssh-ed25519 AAAA… you@laptop\")")
	}
	switch k.Type() {
	case ssh.KeyAlgoED25519, ssh.KeyAlgoECDSA256, ssh.KeyAlgoECDSA384, ssh.KeyAlgoECDSA521, ssh.KeyAlgoSKED25519, ssh.KeyAlgoSKECDSA256:
	case ssh.KeyAlgoRSA:
		if ck, ok := k.(ssh.CryptoPublicKey); ok {
			if rk, ok := ck.CryptoPublicKey().(interface{ Size() int }); ok && rk.Size()*8 < 2048 {
				return "", "", "", "", errors.New("RSA keys must be at least 2048 bits")
			}
		}
	default:
		return "", "", "", "", fmt.Errorf("key type %s is not supported", k.Type())
	}
	return authorizedLine(k), k.Type(), ssh.FingerprintSHA256(k), c, nil
}

// ---- sshd logs ----

// Login is a successful SSH login seen in a server's logs.
type Login struct {
	Time        time.Time `json:"time"`
	Account     string    `json:"account"`
	From        string    `json:"from"`
	Method      string    `json:"method"` // publickey | password | keyboard-interactive/pam
	Fingerprint string    `json:"fingerprint,omitempty"`
}

var (
	acceptedRe = regexp.MustCompile(`Accepted (\S+) for (\S+) from (\S+) port \d+(?: [^\s:]+)?(?:: \S+ (SHA256:[A-Za-z0-9+/=]+))?`)
	failedRe   = regexp.MustCompile(`(?:Failed \S+ for (?:invalid user )?\S+|Invalid user \S* ?) from (\S+)`)
	isoLayouts = []string{"2006-01-02T15:04:05-0700", "2006-01-02T15:04:05-07:00", "2006-01-02T15:04:05Z07:00"}
)

// parseLogins reads `journalctl -o short-iso` lines with accepted logins.
func parseLogins(out string) []Login {
	var res []Login
	for _, line := range strings.Split(out, "\n") {
		m := acceptedRe.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		l := Login{Method: m[1], Account: m[2], From: m[3], Fingerprint: m[4]}
		if f := strings.Fields(line); len(f) > 0 {
			for _, layout := range isoLayouts {
				if t, err := time.Parse(layout, f[0]); err == nil {
					l.Time = t.UTC()
					break
				}
			}
		}
		res = append(res, l)
	}
	return res
}

// countFailures counts failed attempts and distinct source addresses.
func countFailures(out string) (attempts, sources int) {
	ips := map[string]bool{}
	for _, line := range strings.Split(out, "\n") {
		if m := failedRe.FindStringSubmatch(line); m != nil {
			attempts++
			ips[m[1]] = true
		}
	}
	return attempts, len(ips)
}

// parseSSHDConfig reads `sshd -T` output (lowercase "key value" lines).
func parseSSHDConfig(out string) map[string]string {
	cfg := map[string]string{}
	for _, line := range strings.Split(out, "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(line), " ")
		if ok {
			if _, seen := cfg[k]; !seen {
				cfg[k] = strings.TrimSpace(v)
			}
		}
	}
	return cfg
}
