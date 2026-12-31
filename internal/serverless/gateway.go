// Package serverless activates known public HTTP services and forwards each
// request once. It has no management routes or caller-controlled upstreams.
package serverless

import (
	"context"
	"errors"
	"io"
	"log"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/hakopod/hakopod/internal/idlehttp"
	"github.com/hakopod/hakopod/internal/spec"
)

type Route struct {
	Target   idlehttp.IdleHTTPService
	Backend  string
	Settings spec.Serverless
}
type Runtime interface {
	Routes(context.Context) ([]Route, error)
	Validate(context.Context, Route) error
	// ScaleUpHTTPService requests the replica; AwaitHTTPService waits for it.
	ScaleUpHTTPService(context.Context, idlehttp.IdleHTTPService) error
	AwaitHTTPService(context.Context, idlehttp.IdleHTTPService) error
	SleepHTTPService(context.Context, idlehttp.IdleHTTPService) error
}

// Limits of one gateway. A project gets at most half of what the installation
// has, and requests that wait for a service to start get at most half of all
// requests. So neither one project nor any number of services that never become
// ready can keep requests from services that are awake. See docs/serverless.md.
const (
	maxRequests        = 128
	maxProjectRequests = maxRequests / 2
	maxWaiting         = maxRequests / 2
	maxProjectWaiting  = maxWaiting / 2
	maxProjectStarts   = 2 // Services of one project starting at the same time.
	maxScaling         = 2 // Scaling calls to Kubernetes at the same time.
)

type entry struct {
	route Route
	// gate is held while the service starts or goes to sleep, and by a request
	// until it is forwarded.
	gate chan struct{}
	// Guarded by Gateway.mu.
	requests int // Accepted requests, including those that wait at the gate.
	awake    bool
	sleeping bool
	last     time.Time
}

// project counts the accepted requests of one project. It exists only while
// there are any.
type project struct {
	requests, waiting int
	starts            chan struct{}
}
type Gateway struct {
	runtime   Runtime
	mu        sync.RWMutex
	routes    map[string]*entry
	entries   map[string]*entry
	refreshed time.Time
	refresh   chan struct{}
	requests  int
	waiting   int
	projects  map[string]*project
	scaling   chan struct{}
	transport http.RoundTripper
	dial      func(context.Context, string, string) (net.Conn, error)
}

func New(runtime Runtime, sourceIP ...net.IP) *Gateway {
	dialer := &net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}
	if len(sourceIP) > 0 && sourceIP[0] != nil {
		dialer.LocalAddr = &net.TCPAddr{IP: sourceIP[0]}
	}
	return &Gateway{dial: dialer.DialContext, runtime: runtime, routes: map[string]*entry{}, entries: map[string]*entry{}, refresh: make(chan struct{}, 1), projects: map[string]*project{}, scaling: make(chan struct{}, maxScaling), transport: &http.Transport{Proxy: nil, DialContext: dialer.DialContext, DisableKeepAlives: true, ResponseHeaderTimeout: 300 * time.Second, MaxResponseHeaderBytes: 64 << 10, ForceAttemptHTTP2: false}}
}
func key(r Route) string { return r.Target.ApplicationID + "/" + r.Target.Service }
func host(raw string) string {
	raw = strings.ToLower(raw)
	if h, _, e := net.SplitHostPort(raw); e == nil {
		raw = h
	}
	return strings.TrimSuffix(raw, ".")
}
func (g *Gateway) Refresh(ctx context.Context) error {
	select {
	case g.refresh <- struct{}{}:
		defer func() { <-g.refresh }()
	default:
		return nil
	}
	g.mu.RLock()
	recent := time.Since(g.refreshed) < time.Second
	g.mu.RUnlock()
	if recent {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	routes, err := g.runtime.Routes(ctx)
	if err != nil {
		return err
	}
	if len(routes) > 512 {
		return errors.New("serverless service limit exceeded")
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	entries := map[string]*entry{}
	hosts := map[string]*entry{}
	for _, r := range routes {
		upstream, e := url.Parse(r.Backend)
		if e != nil || upstream.Scheme != "http" || upstream.User != nil || net.ParseIP(upstream.Hostname()) == nil || len(r.Target.Hosts) > 64 || r.Settings.MaxConcurrency < 1 || r.Settings.MaxConcurrency > 64 {
			return errors.New("invalid serverless route")
		}
		v := g.entries[key(r)]
		if v == nil || v.route.Target.Revision != r.Target.Revision || v.route.Backend != r.Backend {
			v = &entry{route: r, gate: make(chan struct{}, 1), last: time.Now()}
		}
		entries[key(r)] = v
		for _, h := range r.Target.Hosts {
			h = host(h)
			if prior := hosts[h]; prior != nil && prior != v {
				return errors.New("ambiguous serverless host")
			}
			hosts[h] = v
		}
	}
	g.routes = hosts
	g.entries = entries
	g.refreshed = time.Now()
	return nil
}
func (g *Gateway) Run(ctx context.Context) {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		_ = g.Refresh(ctx)
		g.SleepIdle(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
func (g *Gateway) SleepIdle(ctx context.Context) {
	ctx, stop := context.WithTimeout(ctx, 5*time.Second)
	defer stop()
	g.mu.RLock()
	entries := make([]*entry, 0, len(g.entries))
	for _, e := range g.entries {
		entries = append(entries, e)
	}
	g.mu.RUnlock()
	for _, e := range entries {
		if ctx.Err() != nil {
			return
		}
		select {
		case e.gate <- struct{}{}:
		default:
			continue
		}
		g.mu.RLock()
		idle := !e.sleeping && e.requests == 0 && e.route.Settings.MinReplicas == 0 && time.Since(e.last) >= time.Duration(e.route.Settings.IdleSeconds)*time.Second
		g.mu.RUnlock()
		if idle {
			// A request accepted from here on waits at the gate and wakes the service.
			bounded, cancel := context.WithTimeout(ctx, 10*time.Second)
			if g.runtime.SleepHTTPService(bounded, e.route.Target) == nil {
				g.setAwake(e, false)
			}
			cancel()
		}
		<-e.gate
	}
}
func reject(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Cache-Control", "no-store")
	if status == 429 || status == 503 {
		w.Header().Set("Retry-After", "5")
	}
	http.Error(w, message, status)
}

// accept counts a request from here until done, whether it is forwarded or only
// waits, and refuses it at once when its service, project or the installation is
// at its limit.
func (g *Gateway) accept(e *entry) (status int, message string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	name := e.route.Target.Project
	p := g.projects[name]
	switch {
	case e.requests >= e.route.Settings.MaxConcurrency:
		return 429, "This service has reached its concurrent request limit."
	case p != nil && p.requests >= maxProjectRequests:
		return 429, "This project has reached its concurrent request limit for serverless services."
	case g.requests >= maxRequests:
		return 503, "HTTP capacity is busy. Try again shortly."
	}
	if p == nil {
		p = &project{starts: make(chan struct{}, maxProjectStarts)}
		g.projects[name] = p
	}
	g.requests++
	p.requests++
	e.requests++
	return 0, ""
}
func (g *Gateway) done(e *entry) {
	g.mu.Lock()
	defer g.mu.Unlock()
	name := e.route.Target.Project
	p := g.projects[name]
	g.requests--
	p.requests--
	e.requests--
	e.last = time.Now()
	if p.requests == 0 {
		delete(g.projects, name)
	}
}

// wait counts an accepted request that needs its service to start first. It
// reports false when too many already wait.
func (g *Gateway) wait(e *entry) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	p := g.projects[e.route.Target.Project]
	if g.waiting >= maxWaiting || p.waiting >= maxProjectWaiting {
		return false
	}
	g.waiting++
	p.waiting++
	return true
}
func (g *Gateway) stopWaiting(e *entry) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.waiting--
	g.projects[e.route.Target.Project].waiting--
}
func (g *Gateway) isAwake(e *entry) bool {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return e.awake
}
func (g *Gateway) setAwake(e *entry, awake bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	e.awake, e.sleeping = awake, !awake
}

var errNoStart = errors.New("no start could begin in time")

// start wakes the service of an accepted request, which holds the gate. The
// installation-wide lane is held only for the short scaling calls. Waiting for
// readiness, whose length the service decides, counts towards its project alone.
func (g *Gateway) start(ctx context.Context, e *entry) error {
	g.mu.RLock()
	starts := g.projects[e.route.Target.Project].starts
	g.mu.RUnlock()
	select {
	case starts <- struct{}{}:
		defer func() { <-starts }()
	case <-ctx.Done():
		return errNoStart
	}
	if err := g.scaleUp(ctx, e); err != nil {
		return err
	}
	if err := g.runtime.AwaitHTTPService(ctx, e.route.Target); err != nil {
		return err
	}
	if err := g.scaleUp(ctx, e); err != nil {
		return err
	}
	return g.backendReady(ctx, e.route.Backend)
}
func (g *Gateway) scaleUp(ctx context.Context, e *entry) error {
	select {
	case g.scaling <- struct{}{}:
		defer func() { <-g.scaling }()
	case <-ctx.Done():
		return errNoStart
	}
	return g.runtime.ScaleUpHTTPService(ctx, e.route.Target)
}
func (g *Gateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	g.mu.RLock()
	e := g.routes[host(r.Host)]
	fresh := time.Since(g.refreshed) < 30*time.Second
	g.mu.RUnlock()
	if e == nil || !fresh {
		if err := g.Refresh(r.Context()); err != nil {
			reject(w, 503, "HTTP routing is temporarily unavailable.")
			return
		}
		g.mu.RLock()
		e = g.routes[host(r.Host)]
		fresh = time.Since(g.refreshed) < 30*time.Second
		g.mu.RUnlock()
	}
	if !fresh {
		reject(w, 503, "HTTP routing is temporarily unavailable.")
		return
	}
	if e == nil {
		reject(w, 404, "No public HTTP service is configured for this host.")
		return
	}
	if r.ContentLength > 4<<20 {
		reject(w, 413, "Request body exceeds 4 MiB.")
		return
	}
	if status, message := g.accept(e); status != 0 {
		reject(w, status, message)
		return
	}
	defer g.done(e)
	waiting := false
	wait := func() bool {
		waiting = waiting || g.wait(e)
		return waiting
	}
	proceed := func() {
		if waiting {
			g.stopWaiting(e)
			waiting = false
		}
	}
	defer proceed()
	const tooManyWaiting = "Too many requests are waiting for services to start. Try again shortly."
	if !g.isAwake(e) && !wait() {
		reject(w, 503, tooManyWaiting)
		return
	}
	// A bounded startup wait holds the original body unread and never replays it.
	ctx, cancel := context.WithTimeout(r.Context(), time.Duration(e.route.Settings.StartupTimeoutSeconds)*time.Second)
	defer cancel()
	if err := g.runtime.Validate(ctx, e.route); err != nil {
		reject(w, 503, "Service is stopped, changing or unavailable.")
		return
	}
	select {
	case e.gate <- struct{}{}:
	case <-ctx.Done():
		reject(w, 504, "Service did not become ready in time.")
		return
	}
	if !g.isAwake(e) {
		// It may have gone to sleep after this request was accepted.
		if !wait() {
			<-e.gate
			reject(w, 503, tooManyWaiting)
			return
		}
		if err := g.start(ctx, e); err != nil {
			<-e.gate
			if errors.Is(err, errNoStart) {
				reject(w, 504, "Service did not become ready in time.")
				return
			}
			reject(w, 503, "Service could not start. Check deployment and pod logs.")
			return
		}
		g.setAwake(e, true)
	}
	// A release may have changed while this request waited for another request
	// or for cold-start readiness. Recheck before consuming its original body.
	if err := g.runtime.Validate(ctx, e.route); err != nil {
		<-e.gate
		reject(w, 503, "Service is stopped, changing or unavailable.")
		return
	}
	<-e.gate
	proceed()
	timeout := time.Duration(e.route.Settings.RequestTimeoutSeconds) * time.Second
	forwardCtx, stop := context.WithTimeout(r.Context(), timeout)
	defer stop()
	controller := http.NewResponseController(w)
	_ = controller.SetReadDeadline(time.Now().Add(timeout))
	_ = controller.SetWriteDeadline(time.Now().Add(timeout + time.Second))
	defer controller.SetReadDeadline(time.Time{})
	defer controller.SetWriteDeadline(time.Time{})
	r = r.Clone(forwardCtx)
	r.Body = http.MaxBytesReader(w, r.Body, 4<<20)
	upstream, _ := url.Parse(e.route.Backend)
	proxy := &httputil.ReverseProxy{Transport: g.transport, FlushInterval: -1, ErrorLog: log.New(io.Discard, "", 0), Rewrite: func(p *httputil.ProxyRequest) {
		p.SetURL(upstream)
		p.Out.Host = p.In.Host
		// Trust the direct ingress forwarding metadata, but never forward proxy auth.
		p.Out.Header.Del("Proxy-Authorization")
		// The advertised listener is private to the ingress/cluster. Preserve its
		// bounded, syntactically valid client chain before adding this proxy hop.
		if chain := p.In.Header.Get("X-Forwarded-For"); validForwardedFor(chain) {
			p.Out.Header.Set("X-Forwarded-For", chain)
		}
		p.SetXForwarded()
		if proto := p.In.Header.Get("X-Forwarded-Proto"); proto == "https" || proto == "http" {
			p.Out.Header.Set("X-Forwarded-Proto", proto)
		}
	}, ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
		reason := "upstream closed or unavailable"
		var networkError net.Error
		if errors.As(err, &networkError) && networkError.Timeout() {
			reason = "upstream connection timed out"
		}
		if errors.Is(err, syscall.ECONNREFUSED) {
			reason = "upstream connection refused"
		}
		slog.Debug("serverless forwarding failed", "application", e.route.Target.ApplicationID, "service", e.route.Target.Service, "reason", reason)
		var tooLarge *http.MaxBytesError
		switch {
		case errors.As(err, &tooLarge):
			reject(w, 413, "Request body exceeds 4 MiB.")
		case errors.Is(err, context.DeadlineExceeded):
			reject(w, 504, "Service request exceeded its time limit.")
		default:
			reject(w, 502, "Service could not complete the request. Check its logs.")
		}
	}}
	proxy.ServeHTTP(w, r)
}

func validForwardedFor(chain string) bool {
	if len(chain) > 512 || chain == "" {
		return false
	}
	parts := strings.Split(chain, ",")
	if len(parts) > 8 {
		return false
	}
	for _, part := range parts {
		if net.ParseIP(strings.TrimSpace(part)) == nil {
			return false
		}
	}
	return true
}

// Endpoint publication precedes kube-proxy dataplane updates. Probe TCP without
// sending an HTTP request or touching its body before forwarding the invocation.
func (g *Gateway) backendReady(ctx context.Context, backend string) error {
	upstream, err := url.Parse(backend)
	if err != nil {
		return err
	}
	for {
		conn, err := g.dial(ctx, "tcp", upstream.Host)
		if err == nil {
			conn.Close()
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}
