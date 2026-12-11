package api

import (
	"context"
	"net"
	"net/http"
	"strings"
)

type trustedProxyKey struct{}

// WithTrustedProxy marks a request as coming from a proxy whose client
// address headers are believed: another server of the cluster that
// forwarded it (over mutual TLS).
func WithTrustedProxy(ctx context.Context) context.Context {
	return context.WithValue(ctx, trustedProxyKey{}, true)
}

// ClientIP is the address of whoever made the request. The headers that
// carry a visitor's address (CF-Connecting-IP from cloudflared, otherwise
// X-Forwarded-For) are believed only from a proxy on this machine or from
// another cluster server: anyone else could send them, e.g. to get around
// sign-in throttling or to show a false address for approval.
func ClientIP(r *http.Request) string {
	peer := remoteHost(r.RemoteAddr)
	if !trustedPeer(r, peer) {
		return peer
	}
	if ip := net.ParseIP(strings.TrimSpace(r.Header.Get("CF-Connecting-IP"))); ip != nil {
		return ip.String()
	}
	if xf := r.Header.Get("X-Forwarded-For"); xf != "" {
		// The last entry is the one our proxy added; earlier ones come
		// from the client.
		parts := strings.Split(xf, ",")
		if ip := net.ParseIP(strings.TrimSpace(parts[len(parts)-1])); ip != nil {
			return ip.String()
		}
	}
	return peer
}

func trustedPeer(r *http.Request, peer string) bool {
	if ok, _ := r.Context().Value(trustedProxyKey{}).(bool); ok {
		return true
	}
	ip := net.ParseIP(peer)
	return ip != nil && ip.IsLoopback()
}

func remoteHost(addr string) string {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		host = addr
	}
	return strings.Trim(host, "[]")
}
