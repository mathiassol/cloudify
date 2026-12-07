package edge

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/mathiassol/cloudify/internal/pods"
)

// Load balancing for pods with copies (pods.Spec.Replicas > 1): an
// endpoint's connections go round-robin to the instances that serve
// (running, healthy, on an online server). An instance that refuses a
// connection is skipped for a while, so a dead server stops getting
// traffic within a few seconds, before the cluster notices it is gone.

var (
	rrCounter  atomic.Uint64
	badUntil   sync.Map // instance name -> time.Time
	badPenalty = 20 * time.Second
)

// serving returns the instances of a pod that should get traffic, those
// recently failing last.
func (m *Module) serving(name string) []pods.Pod {
	var good, bad []pods.Pod
	now := time.Now()
	for _, p := range m.pods.Instances(name) {
		if !m.pods.Serving(p) || p.Status.IP == "" {
			continue
		}
		if t, ok := badUntil.Load(p.Name); ok && now.Before(t.(time.Time)) {
			bad = append(bad, p)
			continue
		}
		if _, dead := deadNodes.Load(p.Node); dead {
			bad = append(bad, p)
			continue
		}
		good = append(good, p)
	}
	if len(good) > 1 {
		n := int(rrCounter.Add(1) % uint64(len(good)))
		good = append(good[n:], good[:n]...)
	}
	return append(good, bad...)
}

// dialAny connects to the first instance that answers.
func (m *Module) dialAny(ctx context.Context, name, network string, port int) (net.Conn, error) {
	insts := m.serving(name)
	if len(insts) == 0 {
		return nil, errors.New("no copy of the pod is running")
	}
	var lastErr error
	for _, p := range insts {
		dctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		c, err := m.dialPod(dctx, p, network, port)
		cancel()
		if err == nil {
			badUntil.Delete(p.Name)
			return c, nil
		}
		lastErr = err
		badUntil.Store(p.Name, time.Now().Add(badPenalty))
	}
	return nil, lastErr
}

// proxyBalanced serves an HTTP endpoint of a pod with copies.
func (m *Module) proxyBalanced(w http.ResponseWriter, r *http.Request, ep Endpoint) {
	if len(m.serving(ep.Pod)) == 0 {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Retry-After", "10")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, strings.Replace(notFoundPage, "Nothing here yet", "Starting up…", 1))
		return
	}
	key := ep.ID + "#balanced"
	v, ok := proxies.Load(key)
	if !ok {
		name, port := ep.Pod, ep.Port
		rp := &httputil.ReverseProxy{
			Rewrite: func(pr *httputil.ProxyRequest) {
				pr.Out.URL.Scheme, pr.Out.URL.Host = "http", "instances"
				pr.SetXForwarded()
				pr.Out.Host = pr.In.Host
				if ip := pr.In.Header.Get("CF-Connecting-IP"); ip != "" {
					pr.Out.Header.Set("X-Real-IP", ip)
					pr.Out.Header.Set("X-Forwarded-For", ip)
				}
				pr.Out.Header.Set("X-Forwarded-Proto", "https")
			},
			Transport:     &balancer{m: m, pod: name, port: port},
			FlushInterval: -1,
			ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
				m.log.Debug("proxy error", "host", ep.Host, "err", err)
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				w.WriteHeader(http.StatusBadGateway)
				_, _ = io.WriteString(w, strings.Replace(notFoundPage, "Nothing here yet", "The app is not responding", 1))
			},
		}
		v, _ = proxies.LoadOrStore(key, rp)
	}
	v.(*httputil.ReverseProxy).ServeHTTP(w, r)
}

// balancer sends each request to the next serving copy, keeping a pool of
// connections per copy. A copy that cannot be reached is skipped and the
// request goes to the next one (when it has no body, or one that can be
// sent again).
type balancer struct {
	m    *Module
	pod  string
	port int
}

var copyTransports sync.Map // "name@ip@node:port" -> *http.Transport

type dialError struct{ error }

func (e dialError) Unwrap() error { return e.error }

func (b *balancer) transport(p pods.Pod) *http.Transport {
	key := p.Name + "@" + p.Status.IP + "@" + p.Node + ":" + strconv.Itoa(b.port)
	if t, ok := copyTransports.Load(key); ok {
		return t.(*http.Transport)
	}
	pc, port, m := p, b.port, b.m
	t := &http.Transport{
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			dctx, cancel := context.WithTimeout(ctx, 3*time.Second)
			defer cancel()
			c, err := m.dialPod(dctx, pc, "tcp", port)
			if err != nil {
				return nil, dialError{err}
			}
			return c, nil
		},
		MaxIdleConnsPerHost: 32, IdleConnTimeout: 90 * time.Second, ResponseHeaderTimeout: 5 * time.Minute,
	}
	v, _ := copyTransports.LoadOrStore(key, t)
	return v.(*http.Transport)
}

func (b *balancer) RoundTrip(req *http.Request) (*http.Response, error) {
	insts := b.m.serving(b.pod)
	if len(insts) == 0 {
		return nil, errors.New("no copy of the pod is running")
	}
	var lastErr error
	for _, p := range insts {
		resp, err := b.transport(p).RoundTrip(req)
		if err == nil {
			badUntil.Delete(p.Name)
			return resp, nil
		}
		lastErr = err
		var de dialError
		if !errors.As(err, &de) {
			return nil, err
		}
		badUntil.Store(p.Name, time.Now().Add(badPenalty))
		if req.Body != nil && req.Body != http.NoBody {
			if req.GetBody == nil {
				return nil, err
			}
			body, gerr := req.GetBody()
			if gerr != nil {
				return nil, err
			}
			req = req.Clone(req.Context())
			req.Body = body
		}
	}
	return nil, lastErr
}

// deadNodes are servers that did not answer the last liveness check (id ->
// time). A powered-off server sends no reset, so connections to it hang;
// checking servers that run copies every two seconds takes them out of the
// rotation quickly.
var deadNodes sync.Map

func (m *Module) livenessLoop(ctx context.Context) {
	t := time.NewTicker(2 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		watch := map[string]bool{}
		for _, p := range m.pods.List() {
			if (p.Replicas > 1 || p.ReplicaOf != "") && p.Node != m.c.NodeID {
				watch[p.Node] = true
			}
		}
		var wg sync.WaitGroup
		for id := range watch {
			wg.Add(1)
			go func(id string) {
				defer wg.Done()
				if m.nodeAnswers(ctx, id) {
					deadNodes.Delete(id)
					return
				}
				if _, was := deadNodes.LoadOrStore(id, time.Now()); !was {
					m.log.Info("server not answering; its copies get no traffic", "node", id)
					copyTransports.Range(func(k, v any) bool {
						if strings.Contains(k.(string), "@"+id+":") {
							v.(*http.Transport).CloseIdleConnections()
						}
						return true
					})
				}
			}(id)
		}
		wg.Wait()
		deadNodes.Range(func(k, _ any) bool {
			if !watch[k.(string)] {
				deadNodes.Delete(k)
			}
			return true
		})
	}
}

// nodeAnswers reports whether a server answers on the peer API within a
// second and a half.
func (m *Module) nodeAnswers(ctx context.Context, id string) bool {
	if m.PeerAlive == nil {
		return true
	}
	ctx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	defer cancel()
	return m.PeerAlive(ctx, id)
}
