package api

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/hakopod/hakopod/internal/cluster"
	"github.com/hakopod/hakopod/internal/store"
)

func TestSiteCheckAddressRules(t *testing.T) {
	private, err := ParseCheckPrivateCIDRs(" 10.20.0.0/16, fd12::/16 ")
	if err != nil {
		t.Fatal(err)
	}
	home, cloud := &Server{CheckPrivateCIDRs: private}, &Server{CheckPrivateCIDRs: private, Auth: AuthConfig{DeploymentMode: cluster.DeploymentManagedCloud}}
	for _, c := range []struct {
		url         string
		home, cloud bool
	}{
		{"https://shop.example.com/health?full=1", true, true}, {"http://shop.example.com:80", true, true},
		{"https://shop.example.com:8443", true, false}, {"http://1.1.1.1/", true, true}, {"http://[2606:4700::1111]/", true, true},
		{"http://10.20.3.4/", true, false}, {"http://[fd12::9]/", true, false}, {"http://10.21.0.1/", false, false}, {"http://192.168.1.1/", false, false},
		{"http://127.0.0.1/", false, false}, {"http://[::1]/", false, false}, {"http://0.0.0.0/", false, false}, {"http://169.254.169.254/latest/meta-data", false, false},
		{"http://[fe80::1]/", false, false}, {"http://224.0.0.1/", false, false}, {"http://[::ffff:127.0.0.1]/", false, false}, {"http://100.100.100.200/", false, false},
		{"http://168.63.129.16/", false, false}, {"http://[::ffff:168.63.129.16]/", false, false}, {"http://[fec0::1]/", false, false}, {"http://[feff::1]/", false, false},
		{"http://localhost/", false, false}, {"http://LOCALHOST./", false, false}, {"http://api.localhost/", false, false}, {"http://nas.local/", false, false},
		{"ftp://shop.example.com/", false, false}, {"https://", false, false}, {"shop.example.com", false, false}, {"https://user:pw@shop.example.com/", false, false},
		{"https://shop.example.com/#top", false, false}, {"https://shop.example.com:0/", false, false}, {"https://shop.example.com:70000/", false, false},
		{"https://shop.example.com/" + strings.Repeat("a", 2048), false, false},
	} {
		if err := home.validSiteURL(c.url); (err == nil) != c.home {
			t.Errorf("self-hosted %.60s: %v", c.url, err)
		} else if err != nil && (!errors.Is(err, store.ErrInput) || strings.Contains(err.Error(), "pw")) {
			t.Errorf("error for %.60s: %v", c.url, err)
		}
		if err := cloud.validSiteURL(c.url); (err == nil) != c.cloud {
			t.Errorf("cloud %.60s: %v", c.url, err)
		}
	}
	for _, raw := range []string{"10.0.0.0/7", "8.8.8.0/24", "127.0.0.0/8", "169.254.0.0/16", "10.0.0.1/8", "fe80::/10", "0.0.0.0/0", "10.0.0.0", "10.0.0.0/8,,", "::ffff:10.0.0.0/104"} {
		if _, err := ParseCheckPrivateCIDRs(raw); err == nil {
			t.Errorf("%q was accepted", raw)
		}
	}
	if none, err := ParseCheckPrivateCIDRs(""); err != nil || none != nil {
		t.Error(none, err)
	}
}

func TestSiteCheckDialsOnlyValidatedAddresses(t *testing.T) {
	answers := []netip.Addr{netip.MustParseAddr("1.1.1.1"), netip.MustParseAddr("10.0.0.5")}
	lookups := 0
	s := &Server{siteCheckTest: siteCheckOverrides{lookup: func(context.Context, string, string) ([]netip.Addr, error) { lookups++; return answers, nil }}}
	if look := s.lookAtSite(context.Background(), "http://mixed.example.com/", 0); look.OK || look.Error != string(siteErrorPrivate) || lookups != 1 {
		t.Fatalf("%+v after %d lookups", look, lookups)
	}
	answers = nil
	if look := s.lookAtSite(context.Background(), "http://empty.example.com/", 0); look.Error != "The DNS name was not found." {
		t.Fatalf("%+v", look)
	}
	// The name resolves once and the second address answers when the first does not.
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer site.Close()
	_, port, _ := net.SplitHostPort(site.Listener.Addr().String())
	answers, lookups = []netip.Addr{netip.MustParseAddr("::1"), netip.MustParseAddr("127.0.0.1")}, 0
	s.siteCheckTest.loopback = true
	if look := s.lookAtSite(context.Background(), "http://both.example.com:"+port, 0); !look.OK || lookups != 1 {
		t.Fatalf("%+v after %d lookups", look, lookups)
	}
}

func TestSiteCheckLookAnswers(t *testing.T) {
	var requests atomic.Int32
	var agent, host atomic.Value
	site := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		agent.Store(r.UserAgent())
		host.Store(r.Method + " " + r.Host)
		switch r.URL.Path {
		case "/moved":
			http.Redirect(w, r, "/broken", 301)
		case "/broken":
			w.WriteHeader(503)
			fmt.Fprint(w, "secret page content")
		case "/endless":
			w.WriteHeader(200)
			for r.Context().Err() == nil {
				if _, err := io.WriteString(w, strings.Repeat("x", 4096)); err != nil {
					return
				}
			}
		case "/slow":
			<-r.Context().Done()
		case "/drop":
			conn, _, _ := w.(http.Hijacker).Hijack()
			conn.Close()
		}
	}))
	opened := atomic.Int32{}
	site.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			opened.Add(1)
		}
	}
	site.Start()
	defer site.Close()
	s := &Server{siteCheckTest: siteCheckOverrides{loopback: true, timeout: 2 * time.Second}}
	for _, c := range []struct {
		path     string
		expected int
		ok       bool
		code     int
		text     string
	}{
		{"/", 0, true, 200, ""}, {"/", 204, false, 200, "The site answered with status 200 instead of 204."},
		{"/moved", 0, true, 301, ""}, {"/moved", 200, false, 301, "The site answered with status 301 instead of 200."},
		{"/broken", 0, false, 503, "The site answered with status 503."}, {"/broken", 503, true, 503, ""},
		{"/endless", 0, true, 200, ""}, {"/drop", 0, false, 0, "The server closed the connection without an answer."},
		{"/slow", 0, false, 0, "No answer within 10 seconds."},
	} {
		before := requests.Load()
		look := s.lookAtSite(context.Background(), site.URL+c.path, c.expected)
		if look.OK != c.ok || look.StatusCode != c.code || look.Error != c.text || (look.LatencyMS > 0) != (c.code != 0) || look.CertificateExpiresAt != nil {
			t.Errorf("%s expecting %d: %+v", c.path, c.expected, look)
		}
		if requests.Load() != before+1 {
			t.Errorf("%s made %d requests", c.path, requests.Load()-before)
		}
	}
	if agent.Load() != "Hakopod-Site-Check/1" || host.Load() != "GET "+strings.TrimPrefix(site.URL, "http://") || opened.Load() != requests.Load() {
		t.Errorf("agent %v, request %v, %d connections for %d looks", agent.Load(), host.Load(), opened.Load(), requests.Load())
	}
	address := site.URL
	site.Close()
	if look := s.lookAtSite(context.Background(), address, 0); look.Error != "The connection was refused." {
		t.Errorf("closed port: %+v", look)
	}
	s.siteCheckTest.loopback = false
	if look := s.lookAtSite(context.Background(), address, 0); look.Error != string(siteErrorPrivate) {
		t.Errorf("loopback: %+v", look)
	}
}

func TestSiteCheckCertificates(t *testing.T) {
	site := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	site.Config.ErrorLog = nil
	site.StartTLS()
	defer site.Close()
	s := &Server{siteCheckTest: siteCheckOverrides{loopback: true, lookup: func(context.Context, string, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
	}}}
	_, port, _ := net.SplitHostPort(site.Listener.Addr().String())
	// A test certificate from httptest is valid for example.com.
	if look := s.lookAtSite(context.Background(), "https://example.com:"+port, 0); look.OK || look.Error != "The certificate is not trusted." || look.CertificateExpiresAt != nil || look.CertificateLifetime != 0 {
		t.Errorf("untrusted: %+v", look)
	}
	s.siteCheckTest.roots = x509.NewCertPool()
	s.siteCheckTest.roots.AddCert(site.Certificate())
	if look := s.lookAtSite(context.Background(), "https://example.com:"+port, 0); !look.OK || !look.CertificateExpiresAt.Equal(site.Certificate().NotAfter) || look.CertificateLifetime <= 0 {
		t.Errorf("trusted: %+v", look)
	}
	if look := s.lookAtSite(context.Background(), "https://other.test:"+port, 0); look.Error != "The certificate is not valid for this name." {
		t.Errorf("wrong name: %+v", look)
	}
	plain := httptest.NewServer(http.NotFoundHandler())
	defer plain.Close()
	if look := s.lookAtSite(context.Background(), "https"+strings.TrimPrefix(plain.URL, "http"), 0); look.Error != "The server did not accept a secure connection." {
		t.Errorf("no TLS: %+v", look)
	}
}

func TestSiteCheckErrorText(t *testing.T) {
	now := time.Now()
	wrap := func(err error) error { return fmt.Errorf("Get \"https://shop.example.com/?key=hidden\": %w", err) }
	invalid := func(before, after time.Time) error {
		return &tls.CertificateVerificationError{Err: x509.CertificateInvalidError{Cert: &x509.Certificate{NotBefore: before, NotAfter: after}, Reason: x509.Expired}}
	}
	for want, err := range map[string]error{
		"The DNS name was not found.":                       &net.DNSError{Err: "no such host", Name: "shop.example.com", IsNotFound: true},
		"The DNS name could not be looked up.":              &net.DNSError{Err: "server misbehaving", Name: "shop.example.com", IsTemporary: true},
		"The connection was refused.":                       &net.OpError{Op: "dial", Err: syscall.ECONNREFUSED},
		"The server could not be reached over the network.": &net.OpError{Op: "dial", Err: syscall.ENETUNREACH},
		"No answer within 10 seconds.":                      context.DeadlineExceeded,
		"The certificate has expired.":                      invalid(now.Add(-2*time.Hour), now.Add(-time.Hour)),
		"The certificate is not valid yet.":                 invalid(now.Add(time.Hour), now.Add(2*time.Hour)),
		"The certificate is not trusted.":                   &tls.CertificateVerificationError{Err: x509.UnknownAuthorityError{}},
		"The site gave no usable answer.":                   errors.New("malformed HTTP response \"hidden\""),
	} {
		if got := siteErrorText(wrap(err), now); got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}

func TestSiteCheckTestAnswersOnceAndIsBounded(t *testing.T) {
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(404) }))
	defer site.Close()
	s := &Server{siteCheckTest: siteCheckOverrides{loopback: true}, siteCheckTests: make(chan struct{}, 4), siteCheckTesting: map[string]bool{}}
	p := store.Principal{ID: "one", Permissions: []string{"deployments:write"}, IdentityPermissions: []string{"deployments:write"}, Project: "demo"}
	call := func(project string) (int, string) {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("POST", "/api/v1/site-checks/test", strings.NewReader(`{"project":"`+project+`","environment":"development","url":"`+site.URL+`"}`))
		s.testSiteCheck(w, r.WithContext(context.WithValue(r.Context(), principalKey{}, p)))
		return w.Code, w.Body.String()
	}
	if code, body := call("demo"); code != 200 || !strings.Contains(body, `"error":"The site answered with status 404."`) || !strings.Contains(body, `"ok":false`) || !strings.Contains(body, `"certificate_expires_at":null`) {
		t.Fatal(code, body)
	}
	if code, _ := call("other"); code != 403 {
		t.Fatal(code)
	}
	// One person's slow test keeps only that person waiting.
	started, release := make(chan struct{}), make(chan struct{})
	slow := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { started <- struct{}{}; <-release }))
	defer slow.Close()
	fast := site.URL
	site.URL = slow.URL
	first := make(chan int)
	go func() { code, _ := call("demo"); first <- code }()
	<-started
	site.URL = fast
	if code, body := call("demo"); code != 429 || !strings.Contains(body, "your previous test") {
		t.Fatal(code, body)
	}
	p.ID = "two"
	if code, body := call("demo"); code != 200 {
		t.Fatal(code, body)
	}
	close(release)
	if code := <-first; code != 200 {
		t.Fatal(code)
	}
	p.ID = "one"
	if code, body := call("demo"); code != 200 {
		t.Fatal(code, body)
	}
	for range cap(s.siteCheckTests) {
		s.siteCheckTests <- struct{}{}
	}
	if code, body := call("demo"); code != 429 || !strings.Contains(body, "other addresses") {
		t.Fatal(code, body)
	}
	if len(s.siteCheckTesting) != 0 {
		t.Fatal("a refused test stays marked as running")
	}
}

func TestSiteCheckRunnerLooksAlarmsAndStops(t *testing.T) {
	db := sourceDatabase(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	raw, err := db.Bootstrap(ctx, "site-check-runner")
	if err != nil {
		t.Fatal(err)
	}
	p, err := db.Authenticate(ctx, raw)
	if err != nil {
		t.Fatal(err)
	}
	var now, peak atomic.Int32
	hang := make(chan struct{})
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/hang" {
			<-r.Context().Done()
			return
		}
		if n := now.Add(1); n > peak.Load() {
			peak.Store(n)
		}
		<-hang
		now.Add(-1)
		w.WriteHeader(500)
	}))
	defer site.Close()
	one := 1
	add := func(name, project, path string) string {
		address := site.URL + path
		c, _, err := db.CreateSiteCheck(ctx, p, project, "development", "http", store.SiteCheckInput{Name: name, URL: &address, FailuresToAlarm: &one})
		if err != nil {
			t.Fatal(err)
		}
		return c.ID
	}
	const sites = 24
	for i := range sites {
		project := fmt.Sprintf("project-%d", i/4) // Each may have four looks at once.
		if _, err = db.Pool.Exec(ctx, "INSERT INTO projects(name) VALUES($1) ON CONFLICT DO NOTHING", project); err == nil {
			_, err = db.Pool.Exec(ctx, "INSERT INTO environments(project,name) VALUES($1,'development') ON CONFLICT DO NOTHING", project)
		}
		if err != nil {
			t.Fatal(err)
		}
		add(fmt.Sprintf("site %d", i), project, "/")
	}
	s := &Server{Store: db, siteCheckTest: siteCheckOverrides{loopback: true}}
	done := make(chan struct{})
	for range 2 { // Two API replicas share the work.
		go func() { s.RunSiteChecks(ctx); done <- struct{}{} }()
	}
	wait := func(what, sql string, want int) {
		t.Helper()
		for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(50 * time.Millisecond) {
			var got int
			if err := db.Pool.QueryRow(ctx, sql).Scan(&got); err != nil {
				t.Fatal(err)
			}
			if got == want {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s: %d, want %d", what, got, want)
			}
		}
	}
	for deadline := time.Now().Add(10 * time.Second); now.Load() < sites && time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
	}
	close(hang)
	wait("sites down", "SELECT count(*) FROM site_checks WHERE status='down'", sites)
	wait("results", "SELECT sum(failures)::integer FROM site_check_days", sites)
	wait("alarms", "SELECT count(*) FROM alarm_incidents WHERE status='active' AND summary LIKE '% is down: The site answered with status 500.'", sites)
	if peak.Load() > 2*siteCheckConcurrent || peak.Load() < siteCheckConcurrent {
		t.Fatalf("%d looks at once", peak.Load())
	}
	// One project's many sites take turns without waiting for the next tick.
	const crowd = 24
	for i := range crowd {
		add(fmt.Sprintf("crowd %d", i), "demo", "/")
	}
	wait("one project's sites", "SELECT count(*) FROM site_checks WHERE status='down' AND project='demo'", crowd)
	id := add("hanging", "demo", "/hang")
	wait("claimed", "SELECT count(*) FROM site_checks WHERE name='hanging' AND lease<>''", 1)
	cancel()
	for range 2 {
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Fatal("the runner did not stop")
		}
	}
	if d, err := db.SiteCheckDetail(context.Background(), p, id); err != nil || d.Check.Status != "pending" || len(d.Days) != 0 {
		t.Fatalf("an interrupted look was stored: %+v %v", d, err)
	}
}
