package pods

import (
	"context"
	"io"
	"net"
	"net/http"
	"strconv"
	"time"

	"github.com/coder/websocket"

	"github.com/mathiassol/cloudify/internal/api"
)

// handleForward tunnels one TCP connection to a pod port over a WebSocket
// (`cloudify forward`): private access to any port, no public endpoint needed.
// Requests for pods on other servers are forwarded there by runtimeFor.
func (m *Module) handleForward(w http.ResponseWriter, r *http.Request) error {
	p, err := m.getPod(r)
	if err != nil {
		return err
	}
	port, err := strconv.Atoi(r.URL.Query().Get("port"))
	if err != nil || port < 1 || port > 65535 {
		return api.BadRequest("port must be 1-65535")
	}
	_, handled, err := m.runtimeFor(w, r, p)
	if handled || err != nil {
		return err
	}
	if p.Status.IP == "" {
		return api.E(http.StatusConflict, "not_running", "pod %s is not running", p.Name)
	}
	d := net.Dialer{Timeout: 10 * time.Second}
	up, err := d.DialContext(r.Context(), "tcp", net.JoinHostPort(p.Status.IP, strconv.Itoa(port)))
	if err != nil {
		return api.E(http.StatusBadGateway, "dial_failed", "nothing is listening on port %d in pod %s", port, p.Name)
	}
	defer up.Close()
	ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{})
	if err != nil {
		return nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c := websocket.NetConn(ctx, ws, websocket.MessageBinary)
	defer c.Close()
	done := make(chan struct{}, 2)
	go func() { _, _ = io.Copy(up, c); closeWrite(up); done <- struct{}{} }()
	go func() { _, _ = io.Copy(c, up); done <- struct{}{} }()
	<-done
	return nil
}

func closeWrite(c net.Conn) {
	if cw, ok := c.(interface{ CloseWrite() error }); ok {
		_ = cw.CloseWrite()
	}
}
