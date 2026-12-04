package pods

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/mathiassol/cloudify/internal/api"
	"github.com/mathiassol/cloudify/internal/core"
	"github.com/mathiassol/cloudify/internal/pods/rt"
)

func coreEvent(t string, p *Pod) core.Event {
	return core.Event{Type: t, Resource: p.Resource(), Data: map[string]any{"pod": p.Name}}
}

// ExecRequest is the non-interactive exec body.
type ExecRequest struct {
	Cmd     []string `json:"cmd"`
	Shell   string   `json:"shell,omitempty"` // alternative: run through sh -c
	Stdin   string   `json:"stdin,omitempty"`
	Env     []string `json:"env,omitempty"`
	WorkDir string   `json:"workDir,omitempty"`
	Timeout int      `json:"timeoutSeconds,omitempty"`
}

// ExecResult is returned by non-interactive exec.
type ExecResult struct {
	ExitCode  int    `json:"exitCode"`
	Stdout    string `json:"stdout"`
	Stderr    string `json:"stderr"`
	Truncated bool   `json:"truncated,omitempty"`
	TimedOut  bool   `json:"timedOut,omitempty"`
	Duration  string `json:"duration"`
}

const execOutputLimit = 4 << 20

// capWriter keeps at most limit bytes.
type capWriter struct {
	mu        sync.Mutex
	buf       bytes.Buffer
	limit     int
	truncated bool
}

func (c *capWriter) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if room := c.limit - c.buf.Len(); room > 0 {
		if len(p) > room {
			c.buf.Write(p[:room])
			c.truncated = true
		} else {
			c.buf.Write(p)
		}
	} else if len(p) > 0 {
		c.truncated = true
	}
	return len(p), nil
}

func (c *capWriter) String() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.buf.String()
}

func (m *Module) handleExec(w http.ResponseWriter, r *http.Request) error {
	p, err := m.getPod(r)
	if err != nil {
		return err
	}
	rtm, handled, err := m.runtimeFor(w, r, p)
	if handled || err != nil {
		return err
	}
	var req ExecRequest
	if err := api.Decode(r, &req); err != nil {
		return err
	}
	if req.Shell != "" {
		req.Cmd = []string{"/bin/sh", "-c", req.Shell}
	}
	if len(req.Cmd) == 0 {
		return api.BadRequest("cmd or shell is required")
	}
	timeout := time.Duration(req.Timeout) * time.Second
	if timeout <= 0 {
		timeout = 60 * time.Second
	}
	if timeout > 30*time.Minute {
		timeout = 30 * time.Minute
	}
	ctx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()
	stdout := &capWriter{limit: execOutputLimit}
	stderr := &capWriter{limit: execOutputLimit}
	start := time.Now()
	proc, err := rtm.Exec(ctx, p.Name, rt.ExecRequest{Cmd: req.Cmd, Env: req.Env, WorkDir: req.WorkDir,
		Stdin: strings.NewReader(req.Stdin), Stdout: stdout, Stderr: stderr})
	if errors.Is(err, rt.ErrNotRunning) {
		return api.E(http.StatusConflict, "not_running", "pod is not running")
	}
	if err != nil {
		return api.E(http.StatusBadGateway, "exec_failed", "%v", err)
	}
	code, err := proc.Wait(ctx)
	res := ExecResult{ExitCode: code, Duration: time.Since(start).Round(time.Millisecond).String()}
	if errors.Is(err, context.DeadlineExceeded) {
		_ = proc.Kill(context.Background())
		res.TimedOut, res.ExitCode = true, -1
	} else if err != nil {
		return api.E(http.StatusBadGateway, "exec_failed", "%v", err)
	}
	res.Stdout, res.Stderr = stdout.buf.String(), stderr.buf.String()
	res.Truncated = stdout.truncated || stderr.truncated
	api.OK(w, res)
	return nil
}

// control is a JSON text frame on the terminal socket.
type control struct {
	Type    string `json:"type"`
	Cols    uint16 `json:"cols,omitempty"`
	Rows    uint16 `json:"rows,omitempty"`
	Code    int    `json:"code,omitempty"`
	Message string `json:"message,omitempty"`
}

// defaultShell starts the best available login shell.
var defaultShell = []string{"/bin/sh", "-c", "if command -v bash >/dev/null 2>&1; then exec bash -l; else exec sh -l; fi"}

// handleTerminal upgrades to a WebSocket carrying an interactive PTY.
// Binary frames carry terminal data in both directions; text frames carry
// control messages: {"type":"resize","cols":..,"rows":..} from the client and
// {"type":"exit","code":..} / {"type":"error","message":..} from the server.
func (m *Module) handleTerminal(w http.ResponseWriter, r *http.Request) error {
	p, err := m.getPod(r)
	if err != nil {
		return err
	}
	rtm, handled, err := m.runtimeFor(w, r, p)
	if handled || err != nil {
		return err
	}
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{CompressionMode: websocket.CompressionContextTakeover})
	if err != nil {
		return nil
	}
	defer conn.CloseNow()
	defer m.beginSession(r, p.Name, "terminal")()
	conn.SetReadLimit(1 << 20)
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()

	cols, rows := uint16(120), uint16(32)
	if c := parseU16(r.URL.Query().Get("cols")); c > 0 {
		cols = c
	}
	if rr := parseU16(r.URL.Query().Get("rows")); rr > 0 {
		rows = rr
	}
	cmd := defaultShell
	if q := r.URL.Query().Get("cmd"); q != "" {
		cmd = []string{"/bin/sh", "-c", q}
	}
	stdinR, stdinW := io.Pipe()
	out := &wsWriter{ctx: ctx, c: conn}
	proc, err := rtm.Exec(ctx, p.Name, rt.ExecRequest{Cmd: cmd, TTY: true, Cols: cols, Rows: rows, Stdin: stdinR, Stdout: out})
	if err != nil {
		msg := err.Error()
		if errors.Is(err, rt.ErrNotRunning) {
			msg = "pod is not running"
		}
		_ = writeControl(ctx, conn, control{Type: "error", Message: msg})
		conn.Close(websocket.StatusNormalClosure, "")
		return nil
	}
	go func() {
		defer stdinW.Close()
		for {
			typ, data, err := conn.Read(ctx)
			if err != nil {
				_ = proc.Kill(context.Background())
				cancel()
				return
			}
			if typ == websocket.MessageBinary {
				if _, err := stdinW.Write(data); err != nil {
					return
				}
				continue
			}
			var c control
			if json.Unmarshal(data, &c) == nil && c.Type == "resize" && c.Cols > 0 && c.Rows > 0 {
				_ = proc.Resize(ctx, c.Cols, c.Rows)
			}
		}
	}()
	code, _ := proc.Wait(ctx)
	_ = writeControl(context.Background(), conn, control{Type: "exit", Code: code})
	conn.Close(websocket.StatusNormalClosure, "process exited")
	return nil
}

type wsWriter struct {
	ctx context.Context
	c   *websocket.Conn
	mu  sync.Mutex
}

func (w *wsWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := w.c.Write(w.ctx, websocket.MessageBinary, p); err != nil {
		return 0, err
	}
	return len(p), nil
}

func writeControl(ctx context.Context, c *websocket.Conn, v control) error {
	b, _ := json.Marshal(v)
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return c.Write(ctx, websocket.MessageText, b)
}

func parseU16(s string) uint16 {
	var n int
	for _, ch := range s {
		if ch < '0' || ch > '9' {
			return 0
		}
		n = n*10 + int(ch-'0')
		if n > 1000 {
			return 0
		}
	}
	return uint16(n)
}

// ExecLocal runs a shell command inside a pod on this server. stdin may be
// nil; stdout, if nil, is captured together with stderr. It returns the tail
// of the captured output and the exit code. Used by backup hooks (database
// dumps and imports, flushing game worlds).
func (m *Module) ExecLocal(ctx context.Context, podName, shell string, stdin io.Reader, stdout io.Writer, timeout time.Duration) (string, int, error) {
	p, ok := m.Get(podName)
	if !ok {
		return "", -1, api.ErrNotFound
	}
	if p.Node != m.c.NodeID {
		return "", -1, fmt.Errorf("pod %s runs on another server", podName)
	}
	rtm, err := m.runtime(p.Isolation)
	if err != nil {
		return "", -1, err
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	out := &capWriter{limit: 16 << 10}
	req := rt.ExecRequest{Cmd: []string{"/bin/sh", "-c", shell}, Stdout: out, Stderr: out}
	if stdin != nil {
		req.Stdin = stdin
	}
	if stdout != nil {
		req.Stdout = stdout
	}
	proc, err := rtm.Exec(ctx, p.Name, req)
	if err != nil {
		return "", -1, err
	}
	code, err := proc.Wait(ctx)
	if ctx.Err() == context.DeadlineExceeded {
		_ = proc.Kill(context.Background())
		return out.String(), -1, fmt.Errorf("timed out after %s", timeout)
	}
	return out.String(), code, err
}

// PodDir is where a pod's data (volumes, VM disk) lives on this server.
func (m *Module) PodDir(name string) string { return filepath.Join(m.podDir, name) }

// LocalStats reads the resource counters of a pod on this server.
func (m *Module) LocalStats(ctx context.Context, name string) (rt.Stats, error) {
	p, ok := m.Get(name)
	if !ok || p.Node != m.c.NodeID {
		return rt.Stats{}, rt.ErrNotRunning
	}
	r, err := m.runtime(p.Isolation)
	if err != nil {
		return rt.Stats{}, err
	}
	return r.Stats(ctx, name)
}

// ConsoleLog returns the console log file of a pod on this server, and
// whether it may be truncated once read (its writers append, so truncating
// does not leave holes; true for containers and sandboxes, not VMs).
func (m *Module) ConsoleLog(name string) (path string, truncatable bool, ok bool) {
	p, found := m.Get(name)
	if !found || p.Node != m.c.NodeID {
		return "", false, false
	}
	r, err := m.runtime(p.Isolation)
	if err != nil {
		return "", false, false
	}
	return r.LogPath(name), p.Isolation != rt.IsolationVM, true
}
