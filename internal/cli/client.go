// Package cli implements the cloudify command-line client.
package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/coder/websocket"
)

// Server is a saved login.
type Server struct {
	URL   string `json:"url"`
	Token string `json:"token"`
	User  string `json:"user,omitempty"`
}

// Config is ~/.config/cloudify/config.json.
type Config struct {
	Current string             `json:"current"`
	Servers map[string]*Server `json:"servers"`
	path    string
}

// ConfigPath returns the config location (CLOUDIFY_CONFIG overrides).
func ConfigPath() string {
	if p := os.Getenv("CLOUDIFY_CONFIG"); p != "" {
		return p
	}
	dir, err := os.UserConfigDir()
	if err != nil {
		dir = "."
	}
	return filepath.Join(dir, "cloudify", "config.json")
}

// LoadConfig reads the config (empty if missing).
func LoadConfig() (*Config, error) {
	c := &Config{Servers: map[string]*Server{}, path: ConfigPath()}
	b, err := os.ReadFile(c.path)
	if errors.Is(err, os.ErrNotExist) {
		return c, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, c); err != nil {
		return nil, fmt.Errorf("parse %s: %w", c.path, err)
	}
	if c.Servers == nil {
		c.Servers = map[string]*Server{}
	}
	return c, nil
}

// Save writes the config with 0600 permissions.
func (c *Config) Save() error {
	if err := os.MkdirAll(filepath.Dir(c.path), 0o700); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(c, "", "  ")
	return os.WriteFile(c.path, b, 0o600)
}

// Client calls the Cloudify API.
type Client struct {
	Base  string
	Token string
	HTTP  *http.Client
}

// APIError is a typed API error.
type APIError struct {
	Status  int
	Code    string
	Message string
	Details json.RawMessage
}

func (e *APIError) Error() string {
	if e.Message != "" {
		return e.Message
	}
	return fmt.Sprintf("HTTP %d", e.Status)
}

func newClient(base, token string) *Client {
	return &Client{Base: strings.TrimRight(base, "/"), Token: token, HTTP: &http.Client{Timeout: 0}}
}

func (c *Client) req(ctx context.Context, method, path string, body io.Reader, ctype string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.Base+"/api/v1"+path, body)
	if err != nil {
		return nil, err
	}
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	if ctype != "" {
		req.Header.Set("Content-Type", ctype)
	}
	req.Header.Set("User-Agent", "cloudify-cli/"+runtime.GOOS)
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 300 {
		defer resp.Body.Close()
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		var e struct {
			Error struct {
				Code    string          `json:"code"`
				Message string          `json:"message"`
				Details json.RawMessage `json:"details"`
			} `json:"error"`
		}
		ae := &APIError{Status: resp.StatusCode}
		if json.Unmarshal(b, &e) == nil {
			ae.Code, ae.Message, ae.Details = e.Error.Code, e.Error.Message, e.Error.Details
		} else {
			ae.Message = strings.TrimSpace(string(b))
		}
		return nil, ae
	}
	return resp, nil
}

// Do sends JSON and decodes JSON.
func (c *Client) Do(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	resp, err := c.req(ctx, method, path, body, "application/json")
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	lastRaw = raw
	if out == nil || len(raw) == 0 {
		return nil
	}
	return json.Unmarshal(raw, out)
}

// Raw performs a request with a raw body and returns the response.
func (c *Client) Raw(ctx context.Context, method, path string, body io.Reader) (*http.Response, error) {
	return c.req(ctx, method, path, body, "application/octet-stream")
}

// WS opens a WebSocket to path.
func (c *Client) WS(ctx context.Context, path string) (*websocket.Conn, error) {
	u, err := url.Parse(c.Base + "/api/v1" + path)
	if err != nil {
		return nil, err
	}
	if u.Scheme == "https" {
		u.Scheme = "wss"
	} else {
		u.Scheme = "ws"
	}
	hdr := http.Header{}
	hdr.Set("Authorization", "Bearer "+c.Token)
	hdr.Set("Origin", c.Base)
	dctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	conn, resp, err := websocket.Dial(dctx, u.String(), &websocket.DialOptions{HTTPHeader: hdr})
	if err != nil {
		if resp != nil && resp.StatusCode >= 300 {
			b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
			var e struct {
				Error struct{ Message string } `json:"error"`
			}
			if json.Unmarshal(b, &e) == nil && e.Error.Message != "" {
				return nil, errors.New(e.Error.Message)
			}
		}
		return nil, err
	}
	conn.SetReadLimit(16 << 20)
	return conn, nil
}

// lastRaw holds the most recent JSON response body so --json can print the
// server's full response rather than the CLI's partial view of it.
var lastRaw []byte
