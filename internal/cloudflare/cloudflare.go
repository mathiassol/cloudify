// Package cloudflare is a minimal Cloudflare API v4 client covering exactly
// what Cloudify needs: token verification, accounts, zones, DNS records and
// remotely-managed tunnels.
package cloudflare

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// DefaultBase is the production API base URL.
const DefaultBase = "https://api.cloudflare.com/client/v4"

// RequiredScopes are shown to the user when asking for a token.
var RequiredScopes = []string{
	"Zone → Zone → Read",
	"Zone → DNS → Edit",
	"Account → Cloudflare Tunnel → Edit",
}

// TokenTemplateURL opens the Cloudflare dashboard with the token form
// pre-filled (permissions Cloudflare does not recognise are dropped, so the
// scopes are also listed for the user to check).
const TokenTemplateURL = "https://dash.cloudflare.com/profile/api-tokens?permissionGroupKeys=" +
	"%5B%7B%22key%22%3A%22zone%22%2C%22type%22%3A%22read%22%7D%2C%7B%22key%22%3A%22dns%22%2C%22type%22%3A%22edit%22%7D%2C%7B%22key%22%3A%22argotunnel%22%2C%22type%22%3A%22edit%22%7D%5D" +
	"&accountId=*&zoneId=all&name=Cloudify"

// Client talks to the Cloudflare API with an API token.
type Client struct {
	Token string
	Base  string
	HTTP  *http.Client
}

// New returns a client for token.
func New(token string) *Client {
	return &Client{Token: strings.TrimSpace(token), Base: DefaultBase, HTTP: &http.Client{Timeout: 30 * time.Second}}
}

// APIError is a Cloudflare error response.
type APIError struct {
	Status int
	Errors []struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	}
}

func (e *APIError) Error() string {
	var parts []string
	for _, x := range e.Errors {
		parts = append(parts, fmt.Sprintf("%d: %s", x.Code, x.Message))
	}
	if len(parts) == 0 {
		return fmt.Sprintf("cloudflare: HTTP %d", e.Status)
	}
	return "cloudflare: " + strings.Join(parts, "; ")
}

type envelope struct {
	Success    bool            `json:"success"`
	Errors     json.RawMessage `json:"errors"`
	Result     json.RawMessage `json:"result"`
	ResultInfo *struct {
		Page       int `json:"page"`
		TotalPages int `json:"total_pages"`
	} `json:"result_info"`
}

func (c *Client) do(ctx context.Context, method, path string, body, out any) (*envelope, error) {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.Base+path, rd)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "cloudify")
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	var env envelope
	if err := json.Unmarshal(b, &env); err != nil {
		return nil, fmt.Errorf("cloudflare: HTTP %d: %s", resp.StatusCode, truncate(string(b), 200))
	}
	if !env.Success || resp.StatusCode >= 300 {
		ae := &APIError{Status: resp.StatusCode}
		_ = json.Unmarshal(env.Errors, &ae.Errors)
		return nil, ae
	}
	if out != nil && len(env.Result) > 0 {
		if err := json.Unmarshal(env.Result, out); err != nil {
			return nil, fmt.Errorf("cloudflare: decode %s: %w", path, err)
		}
	}
	return &env, nil
}

func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n] + "…"
	}
	return s
}

// Verify checks the token is valid and active.
func (c *Client) Verify(ctx context.Context) error {
	var r struct {
		Status string `json:"status"`
	}
	if _, err := c.do(ctx, http.MethodGet, "/user/tokens/verify", nil, &r); err != nil {
		return err
	}
	if r.Status != "active" {
		return fmt.Errorf("cloudflare: token status is %q", r.Status)
	}
	return nil
}

// Account is a Cloudflare account.
type Account struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// Accounts lists accounts the token can see.
func (c *Client) Accounts(ctx context.Context) ([]Account, error) {
	var out []Account
	_, err := c.do(ctx, http.MethodGet, "/accounts?per_page=50", nil, &out)
	return out, err
}

// Zone is a DNS zone.
type Zone struct {
	ID      string  `json:"id"`
	Name    string  `json:"name"`
	Status  string  `json:"status"`
	Account Account `json:"account"`
}

// Zones lists all zones (paginated).
func (c *Client) Zones(ctx context.Context) ([]Zone, error) {
	var all []Zone
	for page := 1; page < 50; page++ {
		var out []Zone
		env, err := c.do(ctx, http.MethodGet, fmt.Sprintf("/zones?per_page=50&page=%d", page), nil, &out)
		if err != nil {
			return nil, err
		}
		all = append(all, out...)
		if env.ResultInfo == nil || page >= env.ResultInfo.TotalPages {
			break
		}
	}
	return all, nil
}

// DNSRecord is a DNS record.
type DNSRecord struct {
	ID      string         `json:"id,omitempty"`
	Type    string         `json:"type"`
	Name    string         `json:"name"`
	Content string         `json:"content,omitempty"`
	Proxied *bool          `json:"proxied,omitempty"`
	TTL     int            `json:"ttl,omitempty"`
	Comment string         `json:"comment,omitempty"`
	Data    map[string]any `json:"data,omitempty"`
	// Priority is for MX records (lower is preferred).
	Priority *int `json:"priority,omitempty"`
}

// ListDNS returns records with an exact name (and optional type).
func (c *Client) ListDNS(ctx context.Context, zoneID, name, typ string) ([]DNSRecord, error) {
	q := url.Values{"name": {name}, "per_page": {"100"}}
	if typ != "" {
		q.Set("type", typ)
	}
	var out []DNSRecord
	_, err := c.do(ctx, http.MethodGet, "/zones/"+zoneID+"/dns_records?"+q.Encode(), nil, &out)
	return out, err
}

// ListZoneDNS returns every record in a zone (paginated).
func (c *Client) ListZoneDNS(ctx context.Context, zoneID string) ([]DNSRecord, error) {
	var all []DNSRecord
	for page := 1; page < 100; page++ {
		var out []DNSRecord
		env, err := c.do(ctx, http.MethodGet, fmt.Sprintf("/zones/%s/dns_records?per_page=500&page=%d", zoneID, page), nil, &out)
		if err != nil {
			return nil, err
		}
		all = append(all, out...)
		if env.ResultInfo == nil || page >= env.ResultInfo.TotalPages {
			break
		}
	}
	return all, nil
}

// CreateDNS creates a record.
func (c *Client) CreateDNS(ctx context.Context, zoneID string, r DNSRecord) (DNSRecord, error) {
	var out DNSRecord
	_, err := c.do(ctx, http.MethodPost, "/zones/"+zoneID+"/dns_records", r, &out)
	return out, err
}

// UpdateDNS replaces a record.
func (c *Client) UpdateDNS(ctx context.Context, zoneID, id string, r DNSRecord) (DNSRecord, error) {
	var out DNSRecord
	_, err := c.do(ctx, http.MethodPut, "/zones/"+zoneID+"/dns_records/"+id, r, &out)
	return out, err
}

// DeleteDNS deletes a record.
func (c *Client) DeleteDNS(ctx context.Context, zoneID, id string) error {
	_, err := c.do(ctx, http.MethodDelete, "/zones/"+zoneID+"/dns_records/"+id, nil, nil)
	return err
}

// UpsertDNS creates or updates the single record of (name, type), returning it.
func (c *Client) UpsertDNS(ctx context.Context, zoneID string, r DNSRecord) (DNSRecord, error) {
	existing, err := c.ListDNS(ctx, zoneID, r.Name, r.Type)
	if err != nil {
		return DNSRecord{}, err
	}
	if len(existing) > 0 {
		return c.UpdateDNS(ctx, zoneID, existing[0].ID, r)
	}
	return c.CreateDNS(ctx, zoneID, r)
}

// Tunnel is a cloudflared tunnel.
type Tunnel struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Status string `json:"status"`
}

// CreateTunnel creates a remotely-managed tunnel.
func (c *Client) CreateTunnel(ctx context.Context, accountID, name string) (Tunnel, error) {
	var out Tunnel
	_, err := c.do(ctx, http.MethodPost, "/accounts/"+accountID+"/cfd_tunnel", map[string]any{"name": name, "config_src": "cloudflare"}, &out)
	return out, err
}

// GetTunnel fetches a tunnel.
func (c *Client) GetTunnel(ctx context.Context, accountID, id string) (Tunnel, error) {
	var out Tunnel
	_, err := c.do(ctx, http.MethodGet, "/accounts/"+accountID+"/cfd_tunnel/"+id, nil, &out)
	return out, err
}

// TunnelToken returns the connector token used by `cloudflared tunnel run --token`.
func (c *Client) TunnelToken(ctx context.Context, accountID, id string) (string, error) {
	var out string
	_, err := c.do(ctx, http.MethodGet, "/accounts/"+accountID+"/cfd_tunnel/"+id+"/token", nil, &out)
	return out, err
}

// IngressRule is one tunnel ingress rule.
type IngressRule struct {
	Hostname      string         `json:"hostname,omitempty"`
	Service       string         `json:"service"`
	OriginRequest map[string]any `json:"originRequest,omitempty"`
}

// PutTunnelConfig sets the remote ingress configuration.
func (c *Client) PutTunnelConfig(ctx context.Context, accountID, id string, ingress []IngressRule) error {
	_, err := c.do(ctx, http.MethodPut, "/accounts/"+accountID+"/cfd_tunnel/"+id+"/configurations",
		map[string]any{"config": map[string]any{"ingress": ingress}}, nil)
	return err
}

// TunnelTarget is the CNAME target for a tunnel.
func TunnelTarget(tunnelID string) string { return tunnelID + ".cfargotunnel.com" }

// ZoneFor finds the zone that owns host (longest suffix match).
func ZoneFor(zones []Zone, host string) (Zone, bool) {
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	var best Zone
	found := false
	for _, z := range zones {
		if host == z.Name || strings.HasSuffix(host, "."+z.Name) {
			if !found || len(z.Name) > len(best.Name) {
				best, found = z, true
			}
		}
	}
	return best, found
}

// Access summarises what a token can do.
type Access struct {
	Zones      []Zone
	ZonesErr   error
	TunnelsErr error // nil when tunnels can be listed
}

// CheckAccess verifies the token and probes each required permission.
func (c *Client) CheckAccess(ctx context.Context) (*Access, error) {
	if err := c.Verify(ctx); err != nil {
		return nil, err
	}
	a := &Access{}
	a.Zones, a.ZonesErr = c.Zones(ctx)
	if a.ZonesErr == nil && len(a.Zones) == 0 {
		a.ZonesErr = fmt.Errorf("the token cannot see any domains")
	}
	if a.ZonesErr == nil {
		acct := a.Zones[0].Account.ID
		var out []Tunnel
		_, a.TunnelsErr = c.do(ctx, http.MethodGet, "/accounts/"+acct+"/cfd_tunnel?per_page=1&is_deleted=false", nil, &out)
	}
	return a, nil
}

// AccessApp is a Cloudflare Access (Zero Trust) application.
type AccessApp struct {
	ID              string `json:"id,omitempty"`
	Name            string `json:"name"`
	Domain          string `json:"domain"`
	Type            string `json:"type"`
	SessionDuration string `json:"session_duration,omitempty"`
}

// AccessInclude matches an email address or a whole email domain.
func AccessInclude(who string) map[string]any {
	if d, ok := strings.CutPrefix(who, "@"); ok {
		return map[string]any{"email_domain": map[string]any{"domain": d}}
	}
	return map[string]any{"email": map[string]any{"email": who}}
}

// CreateAccessApp creates a self-hosted Access application for a hostname
// (and optional path).
func (c *Client) CreateAccessApp(ctx context.Context, accountID string, app AccessApp) (AccessApp, error) {
	var out AccessApp
	_, err := c.do(ctx, http.MethodPost, "/accounts/"+accountID+"/access/apps", app, &out)
	return out, err
}

// DeleteAccessApp removes an Access application.
func (c *Client) DeleteAccessApp(ctx context.Context, accountID, id string) error {
	_, err := c.do(ctx, http.MethodDelete, "/accounts/"+accountID+"/access/apps/"+id, nil, nil)
	return err
}

// SetAccessPolicy replaces an application's policies with one that allows
// the given email addresses and @domains.
func (c *Client) SetAccessPolicy(ctx context.Context, accountID, appID string, allow []string) error {
	var old []struct {
		ID string `json:"id"`
	}
	base := "/accounts/" + accountID + "/access/apps/" + appID + "/policies"
	if _, err := c.do(ctx, http.MethodGet, base, nil, &old); err != nil {
		return err
	}
	for _, p := range old {
		if _, err := c.do(ctx, http.MethodDelete, base+"/"+p.ID, nil, nil); err != nil {
			return err
		}
	}
	include := make([]map[string]any, 0, len(allow))
	for _, a := range allow {
		include = append(include, AccessInclude(a))
	}
	_, err := c.do(ctx, http.MethodPost, base, map[string]any{"name": "Cloudify: allowed people", "decision": "allow", "precedence": 1, "include": include}, nil)
	return err
}
