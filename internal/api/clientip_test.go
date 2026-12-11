package api

import (
	"net/http/httptest"
	"testing"
)

func TestClientIP(t *testing.T) {
	for _, c := range []struct {
		remote, cf, xff string
		trusted         bool
		want            string
	}{
		{"203.0.113.9:5000", "", "", false, "203.0.113.9"},
		// Anyone on the network can send these headers.
		{"203.0.113.9:5000", "1.2.3.4", "5.6.7.8", false, "203.0.113.9"},
		{"[2001:db8::1]:443", "1.2.3.4", "", false, "2001:db8::1"},
		// cloudflared on this server.
		{"127.0.0.1:40000", "198.51.100.7", "9.9.9.9", false, "198.51.100.7"},
		{"[::1]:40000", "2001:db8::7", "", false, "2001:db8::7"},
		// A local proxy: the entry it added, not what the client sent.
		{"127.0.0.1:40000", "", "6.6.6.6, 198.51.100.8", false, "198.51.100.8"},
		{"127.0.0.1:40000", "not-an-ip", "", false, "127.0.0.1"},
		// Another cluster server forwarding the request.
		{"10.0.0.2:7000", "198.51.100.9", "", true, "198.51.100.9"},
	} {
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = c.remote
		if c.cf != "" {
			r.Header.Set("CF-Connecting-IP", c.cf)
		}
		if c.xff != "" {
			r.Header.Set("X-Forwarded-For", c.xff)
		}
		if c.trusted {
			r = r.WithContext(WithTrustedProxy(r.Context()))
		}
		if got := ClientIP(r); got != c.want {
			t.Errorf("%+v: got %s", c, got)
		}
	}
}
