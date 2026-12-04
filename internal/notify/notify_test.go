package notify

import (
	"bufio"
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	mrand "math/rand"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mathiassol/cloudify/internal/auth"
	"github.com/mathiassol/cloudify/internal/core"
	"github.com/mathiassol/cloudify/internal/keyring"
	"github.com/mathiassol/cloudify/internal/nodes"
	"github.com/mathiassol/cloudify/internal/pods"
	"github.com/mathiassol/cloudify/internal/store"
)

// recorder is a fake webhook receiver.
type recorder struct {
	mu   sync.Mutex
	reqs []*http.Request
	body [][]byte
	fail int // fail this many requests first
	srv  *httptest.Server
}

func newRecorder(t *testing.T) *recorder {
	r := &recorder{}
	r.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		b, _ := io.ReadAll(req.Body)
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.fail > 0 {
			r.fail--
			http.Error(w, "boom", 500)
			return
		}
		r.reqs = append(r.reqs, req)
		r.body = append(r.body, b)
	}))
	t.Cleanup(r.srv.Close)
	return r
}

func (r *recorder) count() int { r.mu.Lock(); defer r.mu.Unlock(); return len(r.body) }
func (r *recorder) last() (*http.Request, []byte) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.reqs[len(r.reqs)-1], r.body[len(r.body)-1]
}

func msg() Message {
	return Message{Kind: "pod.crashed", Severity: "critical", Title: "Pod mc crashed", Text: "exit 1", Cluster: "console.example.dev",
		Node: "srv1", URL: "https://console.example.dev/pods/mc", Time: time.Now()}
}

func TestSendFormats(t *testing.T) {
	rec := newRecorder(t)
	ctx := context.Background()

	if err := send(ctx, target{Type: TypeDiscord, URL: rec.srv.URL}, msg()); err != nil {
		t.Fatal(err)
	}
	_, b := rec.last()
	var d struct {
		Embeds []struct {
			Title string `json:"title"`
			URL   string `json:"url"`
			Color int    `json:"color"`
		} `json:"embeds"`
	}
	_ = json.Unmarshal(b, &d)
	if len(d.Embeds) != 1 || !strings.Contains(d.Embeds[0].Title, "Pod mc crashed") || d.Embeds[0].Color != 0xd1242f || d.Embeds[0].URL == "" {
		t.Fatalf("discord %s", b)
	}

	if err := send(ctx, target{Type: TypeSlack, URL: rec.srv.URL}, msg()); err != nil {
		t.Fatal(err)
	}
	if _, b := rec.last(); !strings.Contains(string(b), "*Pod mc crashed*") || !strings.Contains(string(b), "Open in Cloudify") {
		t.Fatalf("slack %s", b)
	}

	if err := send(ctx, target{Type: TypeTelegram, URL: rec.srv.URL, Token: "123:abc", ChatID: "42"}, msg()); err != nil {
		t.Fatal(err)
	}
	req0, b0 := rec.last()
	var tg struct {
		ChatID    string `json:"chat_id"`
		Text      string `json:"text"`
		ParseMode string `json:"parse_mode"`
	}
	_ = json.Unmarshal(b0, &tg)
	if req0.URL.Path != "/bot123:abc/sendMessage" || tg.ChatID != "42" || tg.ParseMode != "HTML" || !strings.Contains(tg.Text, "<b>Pod mc crashed</b>") {
		t.Fatalf("telegram %s %s", req0.URL.Path, b0)
	}

	if err := send(ctx, target{Type: TypeNtfy, URL: rec.srv.URL + "/alerts", Token: "tk"}, msg()); err != nil {
		t.Fatal(err)
	}
	if req, b := rec.last(); req.Header.Get("Title") != "Pod mc crashed" || req.Header.Get("Priority") != "urgent" ||
		req.Header.Get("Authorization") != "Bearer tk" || req.Header.Get("Click") == "" || string(b) != "exit 1" {
		t.Fatalf("ntfy %v %s", req.Header, b)
	}

	if err := send(ctx, target{Type: TypeWebhook, URL: rec.srv.URL, Signing: "s3cret"}, msg()); err != nil {
		t.Fatal(err)
	}
	req, b := rec.last()
	mac := hmac.New(sha256.New, []byte("s3cret"))
	mac.Write(b)
	if req.Header.Get("X-Cloudify-Signature") != "sha256="+hex.EncodeToString(mac.Sum(nil)) || !strings.Contains(string(b), `"event":"pod.crashed"`) {
		t.Fatalf("webhook %v %s", req.Header, b)
	}

	rec.fail = 1
	if err := send(ctx, target{Type: TypeSlack, URL: rec.srv.URL}, msg()); err == nil || !strings.Contains(err.Error(), "HTTP 500") {
		t.Fatalf("error not reported: %v", err)
	}
}

// fakeSMTP accepts one plain-text session and records the message.
func fakeSMTP(t *testing.T) (addr string, got chan string) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	got = make(chan string, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		r := bufio.NewReader(c)
		w := func(s string) { fmt.Fprintf(c, "%s\r\n", s) }
		w("220 fake ESMTP")
		var data bytes.Buffer
		inData := false
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				return
			}
			if inData {
				if line == ".\r\n" {
					inData = false
					w("250 queued")
					got <- data.String()
					continue
				}
				data.WriteString(line)
				continue
			}
			switch cmd := strings.ToUpper(strings.TrimSpace(line)); {
			case strings.HasPrefix(cmd, "EHLO"), strings.HasPrefix(cmd, "HELO"):
				w("250-fake")
				w("250 8BITMIME")
			case strings.HasPrefix(cmd, "DATA"):
				inData = true
				w("354 go ahead")
			case strings.HasPrefix(cmd, "QUIT"):
				w("221 bye")
				return
			default:
				w("250 ok")
			}
		}
	}()
	return ln.Addr().String(), got
}

func TestSendEmail(t *testing.T) {
	addr, got := fakeSMTP(t)
	host, port, _ := net.SplitHostPort(addr)
	err := send(context.Background(), target{Type: TypeEmail, SMTPHost: host, SMTPPort: port, SMTPTLS: "none", From: "cloudify@example.dev", To: []string{"me@example.dev"}}, msg())
	if err != nil {
		t.Fatal(err)
	}
	select {
	case m := <-got:
		if !strings.Contains(m, "Subject: 🔴 Pod mc crashed") || !strings.Contains(m, "To: me@example.dev") || !strings.Contains(m, "https://console.example.dev/pods/mc") {
			t.Fatalf("email:\n%s", m)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no email received")
	}
	// STARTTLS is required by default; a server without it is refused clearly.
	addr2, _ := fakeSMTP(t)
	h2, p2, _ := net.SplitHostPort(addr2)
	err = send(context.Background(), target{Type: TypeEmail, SMTPHost: h2, SMTPPort: p2, From: "a@b.c", To: []string{"d@e.f"}}, msg())
	if err == nil || !strings.Contains(err.Error(), "STARTTLS") {
		t.Fatalf("missing STARTTLS: %v", err)
	}
}

type env struct {
	c   *core.Core
	m   *Module
	tok string
	srv *httptest.Server
}

func newEnv(t *testing.T) *env {
	t.Helper()
	st, err := store.OpenMemory(fmt.Sprintf("notify%d", mrand.Int63()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	k, _ := keyring.New(keyring.Generate())
	c := core.New(core.Config{NodeID: "n1", NodeName: "srv1", DataDir: t.TempDir()}, st, nil)
	c.Keys = k
	am, nm, m := auth.New(), nodes.New(), New()
	m.Retry = []time.Duration{10 * time.Millisecond}
	c.Register(am, nm, m)
	if err := c.Init(); err != nil {
		t.Fatal(err)
	}
	_ = nm.Collection().Put("n1", nodes.Node{ID: "n1", Name: "srv1", SubnetIndex: 1, LastSeen: time.Now()})
	u, _ := am.CreateUser(auth.CreateUserInput{Username: "owner", Password: "supersecret123", Owner: true})
	_, tok, _ := am.CreatePAT(u.ID, "t", time.Hour, nil)
	srv := httptest.NewServer(c.Handler())
	t.Cleanup(srv.Close)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	if err := m.Start(ctx); err != nil {
		t.Fatal(err)
	}
	return &env{c: c, m: m, tok: tok, srv: srv}
}

func (e *env) call(t *testing.T, method, path string, body any) (int, map[string]any) {
	t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, e.srv.URL+"/api/v1"+path, rd)
	req.Header.Set("Authorization", "Bearer "+e.tok)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

func waitCount(t *testing.T, r *recorder, n int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for r.count() < n && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if r.count() != n {
		t.Fatalf("deliveries = %d, want %d", r.count(), n)
	}
}

func TestChannelsAPIAndDelivery(t *testing.T) {
	e := newEnv(t)
	rec := newRecorder(t)

	// Validation: a Discord channel must use a Discord webhook URL.
	if st, out := e.call(t, "POST", "/notifications/channels", map[string]any{"type": "discord", "secrets": map[string]string{"url": "https://example.com/x"}}); st != 400 {
		t.Fatalf("bad discord url accepted: %d %v", st, out)
	}
	st, out := e.call(t, "POST", "/notifications/channels", map[string]any{"type": "webhook", "name": "ops", "secrets": map[string]string{"url": rec.srv.URL + "/hook/abcdef"},
		"categories": []string{"pods", "servers"}})
	if st != 201 {
		t.Fatalf("create %d %v", st, out)
	}
	ch := out["channel"].(map[string]any)
	if _, leaked := ch["secret"]; leaked || strings.Contains(fmt.Sprint(out), "abcdef") || !strings.Contains(ch["target"].(string), "…cdef") {
		t.Fatalf("secret leaked or target unmasked: %v", ch)
	}
	id := ch["id"].(string)

	// Test message.
	if st, _ := e.call(t, "POST", "/notifications/channels/"+id+"/test", nil); st != 200 {
		t.Fatalf("test %d", st)
	}
	waitCount(t, rec, 1)

	// Alerts: filtered by category and severity, de-duplicated, resolved once.
	e.c.RaiseAlert(core.Alert{Kind: "disk.low", Severity: core.SeverityCritical, Key: "disk:n1", Title: "disk"}) // category not subscribed
	e.c.RaiseAlert(core.Alert{Kind: "pod.crashed", Severity: core.SeverityInfo, Key: "x", Title: "too minor"})   // below warning
	e.c.RaiseAlert(core.Alert{Kind: "pod.crashed", Severity: core.SeverityWarning, Key: "pod:mc", Title: "mc crashed"})
	waitCount(t, rec, 2)
	e.c.RaiseAlert(core.Alert{Kind: "pod.crashed", Severity: core.SeverityWarning, Key: "pod:mc", Title: "mc crashed again"})     // cooldown
	e.c.RaiseAlert(core.Alert{Kind: "pod.crashloop", Severity: core.SeverityCritical, Key: "pod:mc", Title: "mc keeps crashing"}) // escalation
	waitCount(t, rec, 3)
	e.c.RaiseAlert(core.Alert{Kind: "pod.recovered", Severity: core.SeverityInfo, Key: "pod:mc", Resolved: true, Title: "mc ok"})
	waitCount(t, rec, 4)
	e.c.RaiseAlert(core.Alert{Kind: "pod.recovered", Severity: core.SeverityInfo, Key: "pod:mc", Resolved: true, Title: "mc ok"}) // nothing open
	e.c.RaiseAlert(core.Alert{Kind: "node.online", Severity: core.SeverityInfo, Key: "node:never", Resolved: true, Title: "never down"})
	time.Sleep(200 * time.Millisecond)
	waitCount(t, rec, 4)
	_, last := rec.last()
	if !strings.Contains(string(last), `"resolved":true`) {
		t.Fatalf("last delivery should be the recovery: %s", last)
	}

	// Retries: one failure, then success.
	rec.mu.Lock()
	rec.fail = 1
	rec.mu.Unlock()
	e.c.RaiseAlert(core.Alert{Kind: "node.offline", Severity: core.SeverityCritical, Key: "node:n2", Title: "n2 offline"})
	waitCount(t, rec, 5)

	// History lists them with delivery results; disabled channels get nothing.
	_, ov := e.call(t, "GET", "/notifications", nil)
	hist := ov["history"].([]any)
	if len(hist) < 5 {
		t.Fatalf("history %d entries", len(hist))
	}
	if first := hist[0].(map[string]any); first["kind"] != "node.offline" || !first["deliveries"].([]any)[0].(map[string]any)["ok"].(bool) {
		t.Fatalf("history head %v", first)
	}
	e.call(t, "PATCH", "/notifications/channels/"+id, map[string]any{"enabled": false})
	e.c.RaiseAlert(core.Alert{Kind: "node.offline", Severity: core.SeverityCritical, Key: "node:n3", Title: "n3 offline"})
	time.Sleep(200 * time.Millisecond)
	waitCount(t, rec, 5)
	// The URL survives an update that does not resend it.
	_, ov = e.call(t, "GET", "/notifications", nil)
	if !strings.Contains(fmt.Sprint(ov["channels"]), "…cdef") {
		t.Fatal("secret lost on update")
	}
}

func TestPodCrashDetection(t *testing.T) {
	e := newEnv(t)
	rec := newRecorder(t)
	e.call(t, "POST", "/notifications/channels", map[string]any{"type": "webhook", "secrets": map[string]string{"url": rec.srv.URL}})
	col := store.NewCollection[pods.Pod](e.c.Store, "pods")
	_ = col.Put("mc", pods.Pod{ID: "mc", Name: "mc", Node: "n1", Desired: pods.DesiredRunning})
	status := func(phase string, restarts, exit int) {
		e.c.Bus.Publish(core.Event{Type: "pod.status", Data: map[string]any{"pod": "mc", "status": pods.Status{Phase: phase, Restarts: restarts, ExitCode: exit}}})
		time.Sleep(30 * time.Millisecond)
	}
	status(pods.PhaseRunning, 0, 0) // baseline
	status(pods.PhaseStarting, 1, 137)
	waitCount(t, rec, 1)
	if _, b := rec.last(); !strings.Contains(string(b), "Pod mc crashed") || !strings.Contains(string(b), "exit code 137") {
		t.Fatalf("crash alert %s", b)
	}
	status(pods.PhaseRunning, 1, 0)
	status(pods.PhaseStarting, 2, 1)
	status(pods.PhaseStarting, 3, 1) // third crash within 10 minutes: crash loop (escalates)
	waitCount(t, rec, 2)
	if _, b := rec.last(); !strings.Contains(string(b), "keeps crashing") || !strings.Contains(string(b), `"severity":"critical"`) {
		t.Fatalf("crash loop alert %s", b)
	}
	// A pod the user stopped is never reported.
	_ = col.Patch("mc", map[string]any{"desired": pods.DesiredStopped})
	status(pods.PhaseExited, 3, 1)
	time.Sleep(200 * time.Millisecond)
	waitCount(t, rec, 2)
}

func TestResponsibleServer(t *testing.T) {
	e := newEnv(t)
	nm := e.c.Module("nodes").(*nodes.Module)
	if !e.m.responsible() {
		t.Fatal("alone: should be responsible")
	}
	_ = nm.Collection().Put("a0", nodes.Node{ID: "a0", Name: "other", SubnetIndex: 2, LastSeen: time.Now()})
	if e.m.responsible() {
		t.Fatal("a lower online id should be responsible")
	}
	_ = nm.Collection().Patch("a0", map[string]any{"lastSeen": time.Now().Add(-time.Hour)})
	if !e.m.responsible() {
		t.Fatal("offline lower id must not block")
	}
}

func TestQuietHours(t *testing.T) {
	q := &QuietHours{Start: "22:00", End: "07:00", TimeZone: "Europe/Oslo"}
	if err := q.validate(); err != nil {
		t.Fatal(err)
	}
	at := func(s string) time.Time { v, _ := time.Parse(time.RFC3339, s); return v }
	// Oslo is UTC+1 in December.
	for ts, want := range map[string]bool{
		"2026-12-04T20:59:00Z": false, // 21:59 local
		"2026-12-04T21:00:00Z": true,  // 22:00
		"2026-12-05T02:00:00Z": true,  // 03:00
		"2026-12-05T05:59:00Z": true,  // 06:59
		"2026-12-05T06:00:00Z": false, // 07:00
	} {
		if got := q.Active(at(ts)); got != want {
			t.Errorf("%s: active = %v", ts, got)
		}
	}
	day := &QuietHours{Start: "09:00", End: "17:00", TimeZone: "UTC"}
	if !day.Active(at("2026-12-04T12:00:00Z")) || day.Active(at("2026-12-04T18:00:00Z")) {
		t.Error("same-day window")
	}
	var none *QuietHours
	if none.Active(time.Now()) {
		t.Error("nil window active")
	}
	for _, bad := range []QuietHours{{Start: "25:00", End: "07:00"}, {Start: "22:00", End: "22:00"}, {Start: "22:00", End: "07:00", TimeZone: "Mars/Base"}} {
		if bad.validate() == nil {
			t.Errorf("accepted %+v", bad)
		}
	}
}
