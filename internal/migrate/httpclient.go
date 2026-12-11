package migrate

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"syscall"
	"time"
	"unicode"
)

// Imports talk to addresses users type in (and to addresses those servers
// hand back). Servers on the LAN are a normal source, so private ranges are
// fine; this server itself and link-local addresses (cloud metadata
// services) are not.

// blockedIP reports whether imports may not connect to ip.
func blockedIP(ip netip.Addr) bool {
	ip = ip.Unmap()
	return !ip.IsValid() || ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsUnspecified()
}

// dialControl checks the resolved address of every connection, so names
// that resolve to a blocked address and redirects are covered too.
func dialControl(_, address string, _ syscall.RawConn) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return err
	}
	ip, err := netip.ParseAddr(host)
	if err != nil || blockedIP(ip) {
		return fmt.Errorf("connecting to %s is not allowed", host)
	}
	return nil
}

// newHTTPClient is the client for other platforms' APIs and downloads.
func newHTTPClient(timeout time.Duration) *http.Client {
	d := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second, Control: dialControl}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.DialContext = d.DialContext
	return &http.Client{Timeout: timeout, Transport: tr, CheckRedirect: checkRedirect}
}

// checkRedirect refuses https→http downgrades and keeps API keys from
// following a redirect to another host (Go only drops Authorization and
// cookies by itself).
func checkRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return errors.New("too many redirects")
	}
	prev := via[len(via)-1]
	if prev.URL.Scheme == "https" && req.URL.Scheme != "https" {
		return fmt.Errorf("refusing a redirect from https to %s", req.URL.Scheme)
	}
	if req.URL.Host != via[0].URL.Host {
		req.Header.Del("X-Api-Key")
		req.Header.Del("Authorization")
	}
	return nil
}

// answerError describes a failed API answer: the status and, when the body
// is a JSON error, its short message. Bodies are never echoed whole: the
// address may not be the API it claims to be.
func answerError(what string, status int, body []byte) error {
	msg := ""
	var j struct {
		Message any `json:"message"`
		Error   any `json:"error"`
		Errors  []struct {
			Detail string `json:"detail"`
		} `json:"errors"`
	}
	if json.Unmarshal(body, &j) == nil {
		switch {
		case len(j.Errors) > 0:
			msg = j.Errors[0].Detail
		case j.Message != nil:
			msg, _ = j.Message.(string)
		case j.Error != nil:
			msg, _ = j.Error.(string)
		}
	}
	msg = sanitize(msg, 120)
	if msg == "" {
		return fmt.Errorf("%s answered %d %s", what, status, http.StatusText(status))
	}
	return fmt.Errorf("%s answered %d: %s", what, status, msg)
}

// sanitize keeps printable characters and cuts s to n runes.
func sanitize(s string, n int) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsPrint(r) {
			return r
		}
		return ' '
	}, s)
	s = strings.TrimSpace(s)
	if r := []rune(s); len(r) > n {
		s = string(r[:n]) + "…"
	}
	return s
}
