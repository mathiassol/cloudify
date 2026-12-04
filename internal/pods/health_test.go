package pods

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestHealthCheckNormalize(t *testing.T) {
	h := HealthCheck{Type: "HTTP", Port: 8080}
	if err := h.Normalize(); err != nil {
		t.Fatal(err)
	}
	if h.Type != CheckHTTP || h.Path != "/" || h.Interval != 15 || h.Timeout != 5 || h.Failures != 3 || h.GraceSeconds() != 60 || !h.RestartOnFailure() {
		t.Fatalf("defaults: %+v", h)
	}
	if h.Describe() != "HTTP :8080/" {
		t.Errorf("describe %q", h.Describe())
	}
	zero := 0
	none := HealthCheck{Type: "tcp", Port: 1, Grace: &zero}
	if err := none.Normalize(); err != nil || none.GraceSeconds() != 0 {
		t.Fatalf("grace 0: %v %v", none.GraceSeconds(), err)
	}
	off := HealthCheck{Type: "off", Port: 3}
	if err := off.Normalize(); err != nil || off.Type != "" {
		t.Fatalf("off: %+v %v", off, err)
	}
	short := HealthCheck{Type: "tcp", Port: 1, Interval: 3, Timeout: 10}
	if err := short.Normalize(); err != nil || short.Timeout >= short.Interval {
		t.Fatalf("timeout not capped: %+v %v", short, err)
	}
	for _, bad := range []HealthCheck{
		{Type: "http"}, {Type: "tcp", Port: 70000}, {Type: "command"}, {Type: "grpc", Port: 1},
		{Type: "http", Port: 80, Path: "no-slash"}, {Type: "tcp", Port: 80, Interval: 1},
	} {
		if bad.Normalize() == nil {
			t.Errorf("accepted %+v", bad)
		}
	}
	// Through a pod spec: type "" turns the check off.
	s := Spec{Name: "web", Image: "nginx", HealthCheck: &HealthCheck{Type: ""}}
	if err := s.Normalize(); err != nil || s.HealthCheck != nil {
		t.Fatalf("spec off: %+v %v", s.HealthCheck, err)
	}
}

func TestRunCheckHTTPAndTCP(t *testing.T) {
	status := 200
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/healthz" {
			w.WriteHeader(404)
			return
		}
		w.WriteHeader(status)
	}))
	defer srv.Close()
	host, port, _ := net.SplitHostPort(strings.TrimPrefix(srv.URL, "http://"))
	pn, _ := strconv.Atoi(port)
	m := &Module{}
	pod := func(hc HealthCheck) *Pod {
		_ = hc.Normalize()
		return &Pod{Name: "x", HealthCheck: &hc, Status: Status{IP: host}}
	}
	ctx := context.Background()
	if err := m.runCheck(ctx, pod(HealthCheck{Type: "http", Port: pn, Path: "/healthz"})); err != nil {
		t.Fatalf("healthy http: %v", err)
	}
	status = 503
	if err := m.runCheck(ctx, pod(HealthCheck{Type: "http", Port: pn, Path: "/healthz"})); err == nil || err.Error() != "HTTP 503" {
		t.Fatalf("503: %v", err)
	}
	if err := m.runCheck(ctx, pod(HealthCheck{Type: "tcp", Port: pn})); err != nil {
		t.Fatalf("tcp: %v", err)
	}
	// A closed port.
	l, _ := net.Listen("tcp", "127.0.0.1:0")
	closed := l.Addr().(*net.TCPAddr).Port
	l.Close()
	err := m.runCheck(ctx, pod(HealthCheck{Type: "tcp", Port: closed}))
	if err == nil || !strings.Contains(err.Error(), "refused") {
		t.Fatalf("closed port: %v", err)
	}
	// A server that never answers times out.
	hang := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { time.Sleep(3 * time.Second) }))
	defer hang.Close()
	_, hp, _ := net.SplitHostPort(strings.TrimPrefix(hang.URL, "http://"))
	hpn, _ := strconv.Atoi(hp)
	p := pod(HealthCheck{Type: "http", Port: hpn, Timeout: 1, Interval: 5})
	if err := m.runCheck(ctx, p); err == nil || !strings.Contains(err.Error(), "no answer within") {
		t.Fatalf("timeout: %v", err)
	}
	if err := m.runCheck(ctx, &Pod{HealthCheck: &HealthCheck{Type: "tcp", Port: 1, Timeout: 1}}); err == nil {
		t.Fatal("no IP should fail")
	}
}
