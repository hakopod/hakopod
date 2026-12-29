package api

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/hakopod/hakopod/internal/cluster"
	"github.com/hakopod/hakopod/internal/store"
	"github.com/jackc/pgx/v5"
)

const (
	siteCheckTimeout    = 10 * time.Second
	siteCheckConcurrent = 16
	siteCheckTests      = 4
)

func (s *Server) registerSiteCheckRoutes(public, protected *http.ServeMux) {
	protected.HandleFunc("GET /api/v1/site-checks", s.listSiteChecks)
	protected.HandleFunc("POST /api/v1/site-checks", s.createSiteCheck)
	protected.HandleFunc("POST /api/v1/site-checks/test", s.testSiteCheck)
	protected.HandleFunc("GET /api/v1/site-checks/{id}", s.getSiteCheck)
	protected.HandleFunc("PUT /api/v1/site-checks/{id}", s.updateSiteCheck)
	protected.HandleFunc("DELETE /api/v1/site-checks/{id}", s.deleteSiteCheck)
	protected.HandleFunc("POST /api/v1/site-checks/{id}/check-in-url", s.rotateSiteCheckURL)
	public.HandleFunc("POST /api/v1/webhooks/check-ins/{token}", func(w http.ResponseWriter, r *http.Request) { s.checkIn(w, r, true) })
	public.HandleFunc("POST /api/v1/webhooks/check-ins/{token}/fail", func(w http.ResponseWriter, r *http.Request) { s.checkIn(w, r, false) })
}

// environmentScope reads the required scope of a list.
func environmentScope(w http.ResponseWriter, r *http.Request) (string, string, bool) {
	project, environment := scope(r)
	if !validScope(project, environment) {
		problem(w, 400, "invalid_scope", "project and environment are required")
		return "", "", false
	}
	return project, environment, true
}

func (s *Server) listSiteChecks(w http.ResponseWriter, r *http.Request) {
	project, environment, ok := environmentScope(w, r)
	if !ok {
		return
	}
	items, err := s.Store.SiteChecks(r.Context(), who(r), project, environment)
	if err != nil {
		failure(w, err)
		return
	}
	write(w, 200, map[string]any{"items": items, "can_manage": who(r).Allows("deployments:write", project, environment, ""), "limit": store.SiteChecksPerEnvironment})
}

func (s *Server) getSiteCheck(w http.ResponseWriter, r *http.Request) {
	detail, err := s.Store.SiteCheckDetail(r.Context(), who(r), r.PathValue("id"))
	if err != nil {
		failure(w, err)
		return
	}
	write(w, 200, detail)
}

type siteCheckCreated struct {
	Check      store.SiteCheck `json:"check"`
	CheckInURL string          `json:"check_in_url"`
}

func (s *Server) checkInURL(token string) string {
	if token == "" {
		return ""
	}
	return strings.TrimSuffix(s.Auth.PublicURL, "/") + "/api/v1/webhooks/check-ins/" + token
}

func (s *Server) createSiteCheck(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Project     string `json:"project"`
		Environment string `json:"environment"`
		Kind        string `json:"kind"`
		store.SiteCheckInput
	}
	if !decodeLimited(w, r, &in, 16<<10) {
		return
	}
	if !validScope(in.Project, in.Environment) {
		problem(w, 400, "invalid_scope", "project and environment are required")
		return
	}
	if !who(r).Allows("deployments:write", in.Project, in.Environment, "") {
		failure(w, store.ErrForbidden)
		return
	}
	if in.Kind == "http" && in.URL != nil {
		if err := s.validSiteURL(*in.URL); err != nil {
			failure(w, err)
			return
		}
	}
	c, token, err := s.Store.CreateSiteCheck(r.Context(), who(r), in.Project, in.Environment, in.Kind, in.SiteCheckInput)
	if err != nil {
		failure(w, err)
		return
	}
	write(w, 201, siteCheckCreated{c, s.checkInURL(token)})
}

func (s *Server) updateSiteCheck(w http.ResponseWriter, r *http.Request) {
	current, err := s.Store.SiteCheck(r.Context(), who(r), r.PathValue("id"), true)
	if err != nil {
		failure(w, err)
		return
	}
	var in struct {
		store.SiteCheckInput
		ExpectedRevision *int64 `json:"expected_revision"`
	}
	if !decodeLimited(w, r, &in, 16<<10) {
		return
	}
	if in.Enabled == nil || in.ExpectedRevision == nil {
		failure(w, fmt.Errorf("%w: name, enabled and expected_revision are required", store.ErrInput))
		return
	}
	if current.Kind == "http" && in.URL != nil && *in.URL != current.URL {
		if err := s.validSiteURL(*in.URL); err != nil {
			failure(w, err)
			return
		}
	}
	c, err := s.Store.UpdateSiteCheck(r.Context(), who(r), current.ID, in.SiteCheckInput, *in.ExpectedRevision, s.alarmEmailAvailable(r.Context()))
	if err != nil {
		failure(w, err)
		return
	}
	write(w, 200, c)
}

func (s *Server) deleteSiteCheck(w http.ResponseWriter, r *http.Request) {
	if err := s.Store.DeleteSiteCheck(r.Context(), who(r), r.PathValue("id"), s.alarmEmailAvailable(r.Context())); err != nil {
		failure(w, err)
		return
	}
	write(w, 200, map[string]bool{"deleted": true})
}

func (s *Server) rotateSiteCheckURL(w http.ResponseWriter, r *http.Request) {
	c, token, err := s.Store.RotateSiteCheckToken(r.Context(), who(r), r.PathValue("id"))
	if err != nil {
		failure(w, err)
		return
	}
	write(w, 200, siteCheckCreated{c, s.checkInURL(token)})
}

func (s *Server) testSiteCheck(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Project        string `json:"project"`
		Environment    string `json:"environment"`
		URL            string `json:"url"`
		ExpectedStatus int    `json:"expected_status"`
	}
	if !decodeLimited(w, r, &in, 16<<10) {
		return
	}
	if !validScope(in.Project, in.Environment) {
		problem(w, 400, "invalid_scope", "project and environment are required")
		return
	}
	if !who(r).Allows("deployments:write", in.Project, in.Environment, "") {
		failure(w, store.ErrForbidden)
		return
	}
	if in.ExpectedStatus != 0 && (in.ExpectedStatus < 100 || in.ExpectedStatus > 599) {
		failure(w, fmt.Errorf("%w: expected_status must be 0 or a status code from 100 to 599", store.ErrInput))
		return
	}
	if err := s.validSiteURL(in.URL); err != nil {
		failure(w, err)
		return
	}
	// Each look can hold a request slot for ten seconds, so one person gets one.
	if !s.startSiteCheckTest(who(r).ID) {
		w.Header().Set("Retry-After", "5")
		problem(w, 429, "rate_limit", "your previous test is still running; wait for its result")
		return
	}
	defer s.endSiteCheckTest(who(r).ID)
	select {
	case s.siteCheckTests <- struct{}{}:
		defer func() { <-s.siteCheckTests }()
	default:
		w.Header().Set("Retry-After", "5")
		problem(w, 429, "rate_limit", "other addresses are being tested now; retry in a few seconds")
		return
	}
	look := s.lookAtSite(r.Context(), in.URL, in.ExpectedStatus)
	write(w, 200, map[string]any{"ok": look.OK, "status_code": look.StatusCode, "latency_ms": look.LatencyMS, "error": look.Error, "certificate_expires_at": look.CertificateExpiresAt})
}

func (s *Server) startSiteCheckTest(identity string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.siteCheckTesting[identity] {
		return false
	}
	s.siteCheckTesting[identity] = true
	return true
}

func (s *Server) endSiteCheckTest(identity string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.siteCheckTesting, identity)
}

// checkIn is the address a job calls. The token is the only credential, so
// every other answer stays the same for any caller. The body is never read.
// Jobs often share one outgoing address, so a job is limited by its own check
// and only calls to made-up addresses count against the caller's network.
func (s *Server) checkIn(w http.ResponseWriter, r *http.Request, ok bool) {
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	id, err := s.Store.CheckInTokenID(ctx, r.PathValue("token"))
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		failure(w, err)
		return
	}
	if err == nil && !s.jobCalls.allow(id) || err != nil && !s.unknownCalls.allow(s.visitorKey(r)) {
		w.Header().Set("Retry-After", "5")
		problem(w, 429, "rate_limit", "too many check-ins; retry with backoff")
		return
	}
	if err != nil {
		failure(w, err)
		return
	}
	if err := s.Store.CheckIn(ctx, r.PathValue("token"), ok, s.alarmEmailAvailable(ctx)); err != nil {
		failure(w, err)
		return
	}
	w.WriteHeader(204)
}

// siteCheckOverrides is set only by in-process tests, never by an API request.
type siteCheckOverrides struct {
	loopback bool
	roots    *x509.CertPool
	lookup   func(context.Context, string, string) ([]netip.Addr, error)
	timeout  time.Duration
}

var sitePrivateRanges = []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8"), netip.MustParsePrefix("172.16.0.0/12"), netip.MustParsePrefix("192.168.0.0/16"), netip.MustParsePrefix("100.64.0.0/10"), netip.MustParsePrefix("fc00::/7")}

// Cloud platform services: Alibaba and AWS metadata, and Azure's internal
// address, which looks public.
var siteMetadataAddresses = map[netip.Addr]bool{netip.MustParseAddr("100.100.100.200"): true, netip.MustParseAddr("fd00:ec2::254"): true, netip.MustParseAddr("168.63.129.16"): true}

// Go calls these old site-local addresses global.
var siteLocalRange = netip.MustParsePrefix("fec0::/10")

// ParseCheckPrivateCIDRs reads HAKOPOD_CHECK_PRIVATE_CIDRS.
func ParseCheckPrivateCIDRs(raw string) ([]netip.Prefix, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	var out []netip.Prefix
	for _, item := range strings.Split(raw, ",") {
		prefix, err := netip.ParsePrefix(strings.TrimSpace(item))
		private := false
		for _, allowed := range sitePrivateRanges {
			private = private || err == nil && allowed.Contains(prefix.Addr()) && prefix.Bits() >= allowed.Bits()
		}
		if !private || prefix != prefix.Masked() {
			return nil, errors.New("HAKOPOD_CHECK_PRIVATE_CIDRS must list private networks such as 10.20.0.0/16,192.168.1.0/24")
		}
		out = append(out, prefix)
	}
	if len(out) > 32 {
		return nil, errors.New("HAKOPOD_CHECK_PRIVATE_CIDRS accepts at most 32 networks")
	}
	return out, nil
}

func (s *Server) siteAddressAllowed(ip netip.Addr) bool {
	ip = ip.Unmap()
	if ip.IsLoopback() {
		return s.siteCheckTest.loopback
	}
	if ip.Zone() != "" || !ip.IsGlobalUnicast() || ip.IsLinkLocalUnicast() || siteLocalRange.Contains(ip) || siteMetadataAddresses[ip] {
		return false
	}
	if notificationPublicIP(ip) {
		return true
	}
	if s.Auth.DeploymentMode == cluster.DeploymentManagedCloud {
		return false
	}
	for _, prefix := range s.CheckPrivateCIDRs {
		if prefix.Contains(ip) {
			return true
		}
	}
	return false
}

func (s *Server) validSiteURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || len(raw) > 2048 || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return fmt.Errorf("%w: use an http or https address with a host name, at most 2048 characters long", store.ErrInput)
	}
	if u.User != nil || strings.Contains(raw, "#") {
		return fmt.Errorf("%w: use an address without a user name, a password or a # part", store.ErrInput)
	}
	if port := u.Port(); port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			return fmt.Errorf("%w: use a port from 1 to 65535", store.ErrInput)
		}
		if s.Auth.DeploymentMode == cluster.DeploymentManagedCloud && n != 80 && n != 443 {
			return fmt.Errorf("%w: only ports 80 and 443 can be checked", store.ErrInput)
		}
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	ip, err := netip.ParseAddr(host)
	if host == "" || host == "localhost" || strings.HasSuffix(host, ".localhost") || strings.HasSuffix(host, ".local") || err == nil && !s.siteAddressAllowed(ip) {
		return fmt.Errorf("%w: use an address that visitors can reach, not a local or private one", store.ErrInput)
	}
	return nil
}

// siteError is text for people. It replaces the network error it came from.
type siteError string

func (e siteError) Error() string { return string(e) }

const (
	siteErrorPrivate = siteError("The name points to a private address, which checks may not reach.")
	siteErrorDNS     = siteError("The DNS name was not found.")
	siteErrorTimeout = siteError("No answer within 10 seconds.")
)

// dialSite resolves a name once and dials only the addresses it validated.
func (s *Server) dialSite(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	lookup := net.DefaultResolver.LookupNetIP
	if s.siteCheckTest.lookup != nil {
		lookup = s.siteCheckTest.lookup
	}
	ips, err := lookup(ctx, "ip", host)
	if err != nil {
		return nil, err
	}
	if len(ips) == 0 {
		return nil, siteErrorDNS
	}
	for _, ip := range ips {
		if !s.siteAddressAllowed(ip) {
			return nil, siteErrorPrivate
		}
	}
	// A server without IPv6 must still reach a site that has both, so try the
	// addresses in turn and leave time for the next one.
	var first error
	for i, ip := range ips {
		attempt, cancel := ctx, context.CancelFunc(func() {})
		if deadline, ok := ctx.Deadline(); ok {
			attempt, cancel = context.WithTimeout(ctx, time.Until(deadline)/time.Duration(len(ips)-i))
		}
		conn, err := (&net.Dialer{}).DialContext(attempt, network, net.JoinHostPort(ip.Unmap().String(), port))
		cancel()
		if err == nil {
			return conn, nil
		}
		if first == nil {
			first = err
		}
		if ctx.Err() != nil {
			break
		}
	}
	return nil, first
}

func siteErrorText(err error, now time.Time) string {
	var plain siteError
	var dns *net.DNSError
	var timeout net.Error
	var invalid x509.CertificateInvalidError
	var name x509.HostnameError
	var untrusted *tls.CertificateVerificationError
	var record tls.RecordHeaderError
	var alert tls.AlertError
	switch {
	case errors.As(err, &plain):
		return string(plain)
	case errors.As(err, &dns) && dns.IsNotFound:
		return string(siteErrorDNS)
	case errors.Is(err, context.DeadlineExceeded) || errors.As(err, &timeout) && timeout.Timeout():
		return string(siteErrorTimeout)
	case dns != nil:
		return "The DNS name could not be looked up."
	case errors.Is(err, syscall.ECONNREFUSED):
		return "The connection was refused."
	case errors.Is(err, syscall.EHOSTUNREACH) || errors.Is(err, syscall.ENETUNREACH):
		return "The server could not be reached over the network."
	case errors.As(err, &name):
		return "The certificate is not valid for this name."
	case errors.As(err, &invalid) && invalid.Reason == x509.Expired:
		if invalid.Cert != nil && now.Before(invalid.Cert.NotBefore) {
			return "The certificate is not valid yet."
		}
		return "The certificate has expired."
	case errors.As(err, &untrusted):
		return "The certificate is not trusted."
	case errors.As(err, &record) || errors.As(err, &alert) || strings.Contains(err.Error(), "HTTP response to HTTPS client"):
		return "The server did not accept a secure connection."
	case errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, syscall.ECONNRESET):
		return "The server closed the connection without an answer."
	}
	return "The site gave no usable answer."
}

// lookAtSite makes one request on a new connection. It never follows a
// redirect, uses a proxy or keeps page content.
func (s *Server) lookAtSite(parent context.Context, address string, expected int) store.SiteCheckLook {
	limit := siteCheckTimeout
	if s.siteCheckTest.timeout > 0 {
		limit = s.siteCheckTest.timeout
	}
	ctx, cancel := context.WithTimeout(parent, limit)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return store.SiteCheckLook{Error: "The address is not usable."}
	}
	request.Header.Set("User-Agent", "Hakopod-Site-Check/1")
	transport := &http.Transport{Proxy: nil, DialContext: s.dialSite, DisableKeepAlives: true, DisableCompression: true, MaxResponseHeaderBytes: 64 << 10, TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: s.siteCheckTest.roots}}
	start := time.Now()
	response, err := transport.RoundTrip(request)
	if err != nil {
		return store.SiteCheckLook{Error: siteErrorText(err, time.Now())}
	}
	look := store.SiteCheckLook{StatusCode: response.StatusCode, LatencyMS: max(1, int(time.Since(start).Milliseconds()))}
	_ = response.Body.Close()
	if response.TLS != nil && len(response.TLS.PeerCertificates) > 0 {
		certificate := response.TLS.PeerCertificates[0]
		look.CertificateExpiresAt, look.CertificateLifetime = &certificate.NotAfter, certificate.NotAfter.Sub(certificate.NotBefore)
	}
	look.OK = look.StatusCode == expected || expected == 0 && look.StatusCode >= 200 && look.StatusCode <= 399
	if !look.OK {
		look.Error = fmt.Sprintf("The site answered with status %d.", look.StatusCode)
		if expected != 0 {
			look.Error = fmt.Sprintf("The site answered with status %d instead of %d.", look.StatusCode, expected)
		}
	}
	return look
}

// RunSiteChecks looks at due sites and finds late jobs. Leases and row locks in
// the database let several API replicas share the work.
func (s *Server) RunSiteChecks(ctx context.Context) {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	// Room for every look, so a finished one never waits for this loop.
	finished := make(chan struct{}, siteCheckConcurrent)
	running := 0
	defer func() {
		for ; running > 0; running-- {
			<-finished
		}
	}()
	start := func() {
		claims, err := s.claimSiteChecks(ctx, siteCheckConcurrent-running)
		if err != nil && ctx.Err() == nil {
			slog.Warn("Site checks could not be read; retrying")
		}
		for _, claim := range claims {
			running++
			go func() {
				defer func() { finished <- struct{}{} }()
				s.runSiteCheck(ctx, claim)
			}()
		}
	}
	var pruned time.Time
	for ctx.Err() == nil {
		s.superviseSiteChecks(ctx, &pruned)
		start()
		for waiting := true; waiting; {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				waiting = false
			case <-finished:
				running--
				start() // Its project may have more due sites than it could claim before.
			}
		}
	}
}

func (s *Server) claimSiteChecks(parent context.Context, limit int) ([]store.SiteCheckClaim, error) {
	if limit < 1 {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(parent, 3*time.Second)
	defer cancel()
	return s.Store.ClaimSiteChecks(ctx, limit)
}

func (s *Server) superviseSiteChecks(parent context.Context, pruned *time.Time) {
	ctx, cancel := context.WithTimeout(parent, 10*time.Second)
	defer cancel()
	email := s.alarmEmailAvailable(ctx)
	err := s.Store.RunSiteCheckJobs(ctx, email)
	if err == nil {
		err = s.Store.RefreshSiteCheckAlarms(ctx, email)
	}
	if err == nil && time.Since(*pruned) > 10*time.Minute {
		*pruned = time.Now()
		err = s.Store.PruneSiteChecks(ctx)
	}
	if err != nil && parent.Err() == nil {
		slog.Warn("Site check upkeep failed; retrying")
	}
}

func (s *Server) runSiteCheck(parent context.Context, claim store.SiteCheckClaim) {
	look := s.lookAtSite(parent, claim.URL, claim.ExpectedStatus)
	if parent.Err() != nil {
		return // The look was cut short and says nothing about the site.
	}
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()
	if err := s.Store.FinishSiteCheckLook(ctx, claim, look, s.alarmEmailAvailable(ctx)); err != nil && !errors.Is(err, store.ErrConflict) && parent.Err() == nil {
		slog.Warn("A site check result could not be stored", "check", claim.ID)
	}
}
