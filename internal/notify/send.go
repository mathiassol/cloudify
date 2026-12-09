package notify

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/smtp"
	"net/url"
	"strings"
	"syscall"
	"time"
)

// Channel types.
const (
	TypeDiscord  = "discord"
	TypeSlack    = "slack"
	TypeTelegram = "telegram"
	TypeNtfy     = "ntfy"
	TypeWebhook  = "webhook"
	TypeEmail    = "email"
)

// Message is what a channel delivers.
type Message struct {
	Kind     string    `json:"event"`
	Severity string    `json:"severity"`
	Title    string    `json:"title"`
	Text     string    `json:"message,omitempty"`
	Resolved bool      `json:"resolved,omitempty"`
	Cluster  string    `json:"cluster,omitempty"`
	Node     string    `json:"node,omitempty"`
	Resource string    `json:"resource,omitempty"`
	URL      string    `json:"url,omitempty"`
	Time     time.Time `json:"time"`
}

// target is a channel's decrypted configuration.
type target struct {
	Type string
	// Public settings.
	ChatID   string // telegram
	SMTPHost string
	SMTPPort string
	SMTPUser string
	SMTPTLS  string // starttls | tls | none
	From     string
	To       []string
	// Secrets.
	URL      string // discord, slack, ntfy topic, webhook
	Token    string // telegram bot token, ntfy access token
	Password string // smtp
	Signing  string // webhook HMAC secret
}

var httpClient = &http.Client{Timeout: 15 * time.Second}

func icon(m Message) string {
	switch {
	case m.Resolved:
		return "✅"
	case m.Severity == "critical":
		return "🔴"
	case m.Severity == "warning":
		return "🟠"
	default:
		return "🔵"
	}
}

func color(m Message) int {
	switch {
	case m.Resolved:
		return 0x2ea043
	case m.Severity == "critical":
		return 0xd1242f
	case m.Severity == "warning":
		return 0xd4a72c
	default:
		return 0x6d72f6
	}
}

func footer(m Message) string {
	var parts []string
	if m.Cluster != "" {
		parts = append(parts, m.Cluster)
	}
	if m.Node != "" {
		parts = append(parts, "reported by "+m.Node)
	}
	return strings.Join(parts, " · ")
}

// send delivers m through t.
func send(ctx context.Context, t target, m Message) error {
	switch t.Type {
	case TypeDiscord:
		embed := map[string]any{"title": icon(m) + " " + m.Title, "description": m.Text, "color": color(m), "timestamp": m.Time.Format(time.RFC3339)}
		if m.URL != "" {
			embed["url"] = m.URL
		}
		if f := footer(m); f != "" {
			embed["footer"] = map[string]string{"text": f}
		}
		return postJSON(ctx, t.URL, map[string]any{"username": "Cloudify", "embeds": []any{embed}}, nil)
	case TypeSlack:
		text := fmt.Sprintf("%s *%s*", icon(m), m.Title)
		if m.Text != "" {
			text += "\n" + m.Text
		}
		if m.URL != "" {
			text += fmt.Sprintf("\n<%s|Open in Cloudify>", m.URL)
		}
		if f := footer(m); f != "" {
			text += "\n_" + f + "_"
		}
		return postJSON(ctx, t.URL, map[string]any{"text": text}, nil)
	case TypeTelegram:
		text := fmt.Sprintf("%s <b>%s</b>", icon(m), html.EscapeString(m.Title))
		if m.Text != "" {
			text += "\n" + html.EscapeString(m.Text)
		}
		if m.URL != "" {
			text += fmt.Sprintf("\n<a href=\"%s\">Open in Cloudify</a>", html.EscapeString(m.URL))
		}
		if f := footer(m); f != "" {
			text += "\n<i>" + html.EscapeString(f) + "</i>"
		}
		base := "https://api.telegram.org"
		if t.URL != "" {
			base = strings.TrimRight(t.URL, "/") // tests / self-hosted Bot API
		}
		return postJSON(ctx, base+"/bot"+t.Token+"/sendMessage",
			map[string]any{"chat_id": t.ChatID, "text": text, "parse_mode": "HTML", "disable_web_page_preview": true}, nil)
	case TypeNtfy:
		body := m.Text
		if body == "" {
			body = m.Title
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, t.URL, strings.NewReader(body))
		if err != nil {
			return err
		}
		tags, prio := "information_source", "default"
		switch {
		case m.Resolved:
			tags = "white_check_mark"
		case m.Severity == "critical":
			tags, prio = "rotating_light", "urgent"
		case m.Severity == "warning":
			tags, prio = "warning", "high"
		}
		req.Header.Set("Title", m.Title)
		req.Header.Set("Tags", tags)
		req.Header.Set("Priority", prio)
		if m.URL != "" {
			req.Header.Set("Click", m.URL)
		}
		if t.Token != "" {
			req.Header.Set("Authorization", "Bearer "+t.Token)
		}
		return do(req)
	case TypeWebhook:
		b, _ := json.Marshal(m)
		hdr := map[string]string{}
		if t.Signing != "" {
			mac := hmac.New(sha256.New, []byte(t.Signing))
			mac.Write(b)
			hdr["X-Cloudify-Signature"] = "sha256=" + hex.EncodeToString(mac.Sum(nil))
		}
		return postRaw(ctx, t.URL, b, hdr)
	case TypeEmail:
		return sendEmail(ctx, t, m)
	}
	return fmt.Errorf("unknown channel type %q", t.Type)
}

func postJSON(ctx context.Context, u string, v any, hdr map[string]string) error {
	b, _ := json.Marshal(v)
	return postRaw(ctx, u, b, hdr)
}

func postRaw(ctx context.Context, u string, b []byte, hdr map[string]string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "Cloudify")
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	return do(req)
}

func do(req *http.Request) error {
	resp, err := clientFor(req.Context()).Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			return fmt.Errorf("could not reach %s: %v", req.URL.Host, ue.Err)
		}
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("%s answered HTTP %d: %s", req.URL.Host, resp.StatusCode, strings.TrimSpace(string(b)))
	}
	return nil
}

func sendEmail(ctx context.Context, t target, m Message) error {
	if t.SMTPHost == "" || t.From == "" || len(t.To) == 0 {
		return errors.New("email channel needs an SMTP server, a sender and at least one recipient")
	}
	port := t.SMTPPort
	if port == "" {
		port = map[string]string{"tls": "465", "none": "25"}[t.SMTPTLS]
		if port == "" {
			port = "587"
		}
	}
	addr := net.JoinHostPort(t.SMTPHost, port)
	var body strings.Builder
	fmt.Fprintf(&body, "From: Cloudify <%s>\r\nTo: %s\r\nSubject: %s %s\r\nDate: %s\r\nMIME-Version: 1.0\r\nContent-Type: text/plain; charset=utf-8\r\n\r\n",
		t.From, strings.Join(t.To, ", "), icon(m), m.Title, m.Time.Format(time.RFC1123Z))
	if m.Text != "" {
		body.WriteString(m.Text + "\r\n\r\n")
	}
	if m.URL != "" {
		body.WriteString(m.URL + "\r\n\r\n")
	}
	if f := footer(m); f != "" {
		body.WriteString("-- \r\n" + f + "\r\n")
	}
	d := net.Dialer{Timeout: 15 * time.Second}
	var conn net.Conn
	var err error
	tlsCfg := &tls.Config{ServerName: t.SMTPHost}
	if t.SMTPTLS == "tls" {
		conn, err = tls.DialWithDialer(&d, "tcp", addr, tlsCfg)
	} else {
		conn, err = d.DialContext(ctx, "tcp", addr)
	}
	if err != nil {
		return fmt.Errorf("could not reach %s: %v", addr, err)
	}
	_ = conn.SetDeadline(time.Now().Add(30 * time.Second))
	c, err := smtp.NewClient(conn, t.SMTPHost)
	if err != nil {
		conn.Close()
		return err
	}
	defer c.Close()
	if t.SMTPTLS == "" || t.SMTPTLS == "starttls" {
		if ok, _ := c.Extension("STARTTLS"); !ok {
			return errors.New("the SMTP server does not offer STARTTLS; choose TLS or no encryption")
		}
		if err := c.StartTLS(tlsCfg); err != nil {
			return err
		}
	}
	if t.SMTPUser != "" {
		if err := c.Auth(smtp.PlainAuth("", t.SMTPUser, t.Password, t.SMTPHost)); err != nil {
			return fmt.Errorf("SMTP login failed: %v", err)
		}
	}
	if err := c.Mail(t.From); err != nil {
		return err
	}
	for _, r := range t.To {
		if err := c.Rcpt(r); err != nil {
			return fmt.Errorf("recipient %s refused: %v", r, err)
		}
	}
	w, err := c.Data()
	if err != nil {
		return err
	}
	if _, err := io.WriteString(w, body.String()); err != nil {
		return err
	}
	if err := w.Close(); err != nil {
		return err
	}
	return c.Quit()
}

// Personal channels are set up by people without admin rights, so their
// webhooks may only reach public addresses: never the servers themselves,
// their private networks or cloud metadata services.
var (
	publicClient = &http.Client{Timeout: 15 * time.Second, Transport: &http.Transport{
		Proxy:               nil,
		DialContext:         (&net.Dialer{Timeout: 10 * time.Second, Control: publicOnly}).DialContext,
		TLSHandshakeTimeout: 10 * time.Second,
		MaxIdleConns:        4,
		IdleConnTimeout:     30 * time.Second,
	}}
	// allowPrivate lets tests deliver to servers on this machine.
	allowPrivate = false
)

type clientKey struct{}

// publicOnlyCtx makes sends under ctx use the public-only client.
func publicOnlyCtx(ctx context.Context) context.Context {
	return context.WithValue(ctx, clientKey{}, publicClient)
}

func clientFor(ctx context.Context) *http.Client {
	if c, ok := ctx.Value(clientKey{}).(*http.Client); ok {
		return c
	}
	return httpClient
}

// publicOnly refuses connections to addresses that are not on the public
// internet. It runs for the address actually dialed, after DNS.
func publicOnly(_, address string, _ syscall.RawConn) error {
	if allowPrivate {
		return nil
	}
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return err
	}
	ip := net.ParseIP(host)
	if ip == nil || !isPublic(ip) {
		return fmt.Errorf("%s is not a public address (personal notifications only go to the internet)", host)
	}
	return nil
}

var nonPublic = func() []*net.IPNet {
	var out []*net.IPNet
	for _, c := range []string{"100.64.0.0/10", "192.0.0.0/24", "192.0.2.0/24", "198.18.0.0/15", "198.51.100.0/24", "203.0.113.0/24", "240.0.0.0/4", "64:ff9b::/96", "2001:db8::/32"} {
		_, n, _ := net.ParseCIDR(c)
		out = append(out, n)
	}
	return out
}()

func isPublic(ip net.IP) bool {
	if v4 := ip.To4(); v4 != nil {
		ip = v4
	}
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsInterfaceLocalMulticast() ||
		ip.IsMulticast() || ip.IsUnspecified() {
		return false
	}
	for _, n := range nonPublic {
		if n.Contains(ip) {
			return false
		}
	}
	return true
}
