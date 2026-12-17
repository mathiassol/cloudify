package pods

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"

	"github.com/mathiassol/cloudify/internal/pods/rt"
)

// hostSigner derives a cluster-wide SSH host key from the master key so the
// host key is identical on every node (no known_hosts churn). It uses the
// first key generation, so a key rotation does not change it (clients pin
// it with StrictHostKeyChecking=accept-new; see docs/ROADMAP.md).
func (m *Module) hostSigner() (ssh.Signer, error) {
	seed := sha256.Sum256(append([]byte("cloudify/ssh-host/v1:"), m.c.Keys.Root()...))
	return ssh.NewSignerFromKey(ed25519.NewKeyFromSeed(seed[:]))
}

// handleSSH speaks the SSH protocol over a WebSocket. The WebSocket request is
// already authenticated (session cookie or access token) and authorised for
// pods.terminal on this pod, so the SSH layer accepts "none" auth.
func (m *Module) handleSSH(w http.ResponseWriter, r *http.Request) error {
	p, err := m.getPod(r)
	if err != nil {
		return err
	}
	rtm, handled, err := m.runtimeFor(w, r, p)
	if handled || err != nil {
		return err
	}
	signer, err := m.hostSigner()
	if err != nil {
		return err
	}
	ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{})
	if err != nil {
		return nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	conn := websocket.NetConn(ctx, ws, websocket.MessageBinary)
	defer conn.Close()
	cfg := &ssh.ServerConfig{NoClientAuth: true, ServerVersion: "SSH-2.0-Cloudify"}
	cfg.AddHostKey(signer)
	sc, chans, reqs, err := ssh.NewServerConn(conn, cfg)
	if err != nil {
		return nil
	}
	defer sc.Close()
	defer m.beginSession(r, p.Name, "ssh")()
	go ssh.DiscardRequests(reqs)
	for nc := range chans {
		switch nc.ChannelType() {
		case "session":
			ch, creqs, err := nc.Accept()
			if err != nil {
				continue
			}
			go m.sshSession(ctx, p, rtm, ch, creqs)
		case "direct-tcpip":
			go m.sshForward(ctx, p, nc)
		default:
			_ = nc.Reject(ssh.UnknownChannelType, "unsupported channel")
		}
	}
	return nil
}

type ptyReq struct {
	Term       string
	Cols, Rows uint32
	W, H       uint32
	Modes      string
}

func (m *Module) sshSession(ctx context.Context, p *Pod, rtm rt.Runtime, ch ssh.Channel, reqs <-chan *ssh.Request) {
	defer ch.Close()
	var pty *ptyReq
	var env []string
	var proc rt.Process
	var procMu sync.Mutex
	exit := func(code int) {
		b := make([]byte, 4)
		binary.BigEndian.PutUint32(b, uint32(code))
		_, _ = ch.SendRequest("exit-status", false, b)
	}
	start := func(cmd []string) {
		req := rt.ExecRequest{Cmd: cmd, Env: env, Stdin: ch, Stdout: ch, Stderr: ch.Stderr()}
		if pty != nil {
			req.TTY, req.Cols, req.Rows = true, uint16(pty.Cols), uint16(pty.Rows)
		}
		pr, err := rtm.Exec(ctx, p.Name, req)
		if err != nil {
			fmt.Fprintf(ch.Stderr(), "cloudify: %v\r\n", err)
			exit(255)
			ch.Close()
			return
		}
		procMu.Lock()
		proc = pr
		procMu.Unlock()
		go func() {
			code, _ := pr.Wait(ctx)
			exit(code)
			ch.Close()
		}()
	}
	for req := range reqs {
		switch req.Type {
		case "pty-req":
			var pr ptyReq
			if ssh.Unmarshal(req.Payload, &pr) == nil {
				pty = &pr
			}
			_ = req.Reply(true, nil)
		case "env":
			var kv struct{ K, V string }
			if ssh.Unmarshal(req.Payload, &kv) == nil && !strings.ContainsAny(kv.K, "=\x00") {
				env = append(env, kv.K+"="+kv.V)
			}
			_ = req.Reply(true, nil)
		case "shell":
			_ = req.Reply(true, nil)
			start(defaultShell)
		case "exec":
			var c struct{ Cmd string }
			_ = ssh.Unmarshal(req.Payload, &c)
			_ = req.Reply(true, nil)
			start([]string{"/bin/sh", "-c", c.Cmd})
		case "subsystem":
			var s struct{ Name string }
			_ = ssh.Unmarshal(req.Payload, &s)
			if s.Name != "sftp" {
				_ = req.Reply(false, nil)
				continue
			}
			_ = req.Reply(true, nil)
			go func() {
				m.serveSFTP(ctx, p, rtm, ch)
				exit(0)
				ch.Close()
			}()
		case "window-change":
			var wc struct{ Cols, Rows, W, H uint32 }
			if ssh.Unmarshal(req.Payload, &wc) == nil {
				procMu.Lock()
				if proc != nil {
					_ = proc.Resize(ctx, uint16(wc.Cols), uint16(wc.Rows))
				}
				procMu.Unlock()
			}
		default:
			if req.WantReply {
				_ = req.Reply(false, nil)
			}
		}
	}
}

// sshForward implements `ssh -L` to services inside the pod. Loopback
// targets are mapped to the pod IP (services must listen on 0.0.0.0).
func (m *Module) sshForward(ctx context.Context, p *Pod, nc ssh.NewChannel) {
	var d struct {
		Host       string
		Port       uint32
		OriginHost string
		OriginPort uint32
	}
	if err := ssh.Unmarshal(nc.ExtraData(), &d); err != nil || p.Status.IP == "" {
		_ = nc.Reject(ssh.ConnectionFailed, "pod not reachable")
		return
	}
	host := d.Host
	if host == "localhost" || host == "127.0.0.1" || host == "::1" || host == p.Name {
		host = p.Status.IP
	}
	if host != p.Status.IP {
		_ = nc.Reject(ssh.Prohibited, "only ports of this pod can be forwarded")
		return
	}
	up, err := net.DialTimeout("tcp", net.JoinHostPort(host, strconv.Itoa(int(d.Port))), 10*time.Second)
	if err != nil {
		_ = nc.Reject(ssh.ConnectionFailed, err.Error())
		return
	}
	ch, reqs, err := nc.Accept()
	if err != nil {
		up.Close()
		return
	}
	go ssh.DiscardRequests(reqs)
	go func() { _, _ = io.Copy(ch, up); ch.CloseWrite() }()
	_, _ = io.Copy(up, ch)
	up.Close()
	ch.Close()
}

// ---- SFTP over the pod filesystem ----

func (m *Module) serveSFTP(ctx context.Context, p *Pod, rtm rt.Runtime, ch ssh.Channel) {
	fsys, err := m.openFS(ctx, p, rtm)
	if err != nil {
		fmt.Fprintf(ch.Stderr(), "cloudify: %v\n", err)
		return
	}
	defer fsys.Close()
	h := &sftpHandler{fs: fsys}
	// Do not let the SFTP server close the channel: exit-status must be sent first.
	srv := sftp.NewRequestServer(noCloseRW{ch}, sftp.Handlers{FileGet: h, FilePut: h, FileCmd: h, FileList: h})
	_ = srv.Serve()
	srv.Close()
}

type sftpHandler struct{ fs podFS }

type fileInfoOS struct{ f FileInfo }

func (i fileInfoOS) Name() string       { return i.f.Name }
func (i fileInfoOS) Size() int64        { return i.f.Size }
func (i fileInfoOS) ModTime() time.Time { return i.f.ModTime }
func (i fileInfoOS) IsDir() bool        { return i.f.Dir }
func (i fileInfoOS) Sys() any           { return nil }
func (i fileInfoOS) Mode() os.FileMode {
	if i.f.Dir {
		return os.ModeDir | 0o755
	}
	return 0o644
}

func (h *sftpHandler) Fileread(r *sftp.Request) (io.ReaderAt, error) {
	f, err := h.fs.Open(r.Filepath)
	if err != nil {
		return nil, err
	}
	if ra, ok := f.(io.ReaderAt); ok {
		return ra, nil
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, 1<<30))
	return bytes.NewReader(b), err
}

// tempWriter buffers an upload to a temp file and commits it on Close.
type tempWriter struct {
	*os.File
	commit func(io.Reader) error
}

func (t *tempWriter) Close() error {
	defer os.Remove(t.File.Name())
	defer t.File.Close()
	if _, err := t.File.Seek(0, io.SeekStart); err != nil {
		return err
	}
	return t.commit(t.File)
}

func (h *sftpHandler) Filewrite(r *sftp.Request) (io.WriterAt, error) {
	tmp, err := os.CreateTemp("", "cfy-sftp-*")
	if err != nil {
		return nil, err
	}
	p := r.Filepath
	return &tempWriter{File: tmp, commit: func(rd io.Reader) error { return h.fs.Write(p, rd) }}, nil
}

func (h *sftpHandler) Filecmd(r *sftp.Request) error {
	switch r.Method {
	case "Setstat":
		return nil
	case "Rename", "PosixRename":
		return h.fs.Rename(r.Filepath, r.Target)
	case "Rmdir", "Remove":
		return h.fs.Remove(r.Filepath)
	case "Mkdir":
		return h.fs.Mkdir(r.Filepath)
	}
	return errors.New("unsupported operation")
}

type listerat []os.FileInfo

func (l listerat) ListAt(out []os.FileInfo, off int64) (int, error) {
	if off >= int64(len(l)) {
		return 0, io.EOF
	}
	n := copy(out, l[off:])
	if n+int(off) >= len(l) {
		return n, io.EOF
	}
	return n, nil
}

func (h *sftpHandler) Filelist(r *sftp.Request) (sftp.ListerAt, error) {
	switch r.Method {
	case "List":
		items, err := h.fs.List(r.Filepath)
		if err != nil {
			return nil, err
		}
		out := make(listerat, 0, len(items))
		for _, it := range items {
			out = append(out, fileInfoOS{it})
		}
		return out, nil
	case "Stat", "Lstat":
		st, err := h.fs.Stat(r.Filepath)
		if err != nil {
			return nil, err
		}
		if st.Name == "" {
			st.Name = path.Base(r.Filepath)
		}
		return listerat{fileInfoOS{st}}, nil
	}
	return nil, errors.New("unsupported")
}

type noCloseRW struct{ ssh.Channel }

func (noCloseRW) Close() error { return nil }
