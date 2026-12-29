package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/hakopod/hakopod/internal/access"
	"github.com/hakopod/hakopod/internal/store"
)

func (h *authHarness) raw(method, path, token string, want int) string {
	h.t.Helper()
	req, err := http.NewRequest(method, h.server.URL+"/api/v1"+path, nil)
	if err != nil {
		h.t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	res, err := h.server.Client().Do(req)
	if err != nil {
		h.t.Fatal(err)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if res.StatusCode != want {
		h.t.Fatalf("%s %s: %d %s", method, path, res.StatusCode, body)
	}
	return string(body)
}

func (h *authHarness) scopedKey(p store.Principal, project, environment string, permissions ...string) string {
	h.t.Helper()
	_, key, err := h.db.CreateKey(context.Background(), p, store.KeyInput{Name: "scoped", Project: project, Environment: environment, Permissions: permissions, ExpiresAt: time.Now().Add(time.Hour)})
	if err != nil {
		h.t.Fatal(err)
	}
	return key
}

func siteCheckHarness(t *testing.T) (*authHarness, store.Principal, string) {
	h := newAuthHarness(t, nil)
	raw, err := h.db.Bootstrap(context.Background(), "site-checks")
	if err != nil {
		t.Fatal(err)
	}
	p, err := h.db.Authenticate(context.Background(), raw)
	if err != nil {
		t.Fatal(err)
	}
	for _, sql := range []string{"INSERT INTO projects(name) VALUES('other')", "INSERT INTO environments(project,name) VALUES('other','development')"} {
		if _, err = h.db.Pool.Exec(context.Background(), sql); err != nil {
			t.Fatal(err)
		}
	}
	return h, p, raw
}

func object(v any, path ...string) any {
	for _, key := range path {
		v = v.(map[string]any)[key]
	}
	return v
}

func show(t *testing.T, name, body string) {
	var out bytes.Buffer
	if json.Indent(&out, []byte(body), "", " ") == nil {
		t.Logf("%s:\n%s", name, out.String())
	}
}

func TestSiteCheckHTTPScopesSecretsAndCheckIns(t *testing.T) {
	h, p, admin := siteCheckHarness(t)
	writer := h.scopedKey(p, "demo", "development", "deployments:read", "deployments:write")
	reader := h.scopedKey(p, "demo", "development", "deployments:read")
	foreign := h.scopedKey(p, "other", "development", "deployments:read", "deployments:write")
	const scope = "?project=demo&environment=development"

	site := map[string]any{"project": "demo", "environment": "development", "kind": "http", "name": "shop", "url": "https://shop.example.com/health?key=hidden"}
	h.call("POST", "/site-checks", reader, site, 403)
	h.call("POST", "/site-checks", foreign, site, 403)
	h.call("POST", "/site-checks", "", site, 401)
	created := h.call("POST", "/site-checks", writer, site, 201)
	id := object(created, "check", "id").(string)
	if created["check_in_url"] != "" || object(created, "check", "status") != "pending" || object(created, "check", "can_manage") != true || object(created, "check", "uptime_30d") != nil {
		t.Fatalf("created %v", created)
	}
	h.call("POST", "/site-checks", writer, site, 409)
	for field, value := range map[string]any{"url": "http://169.254.169.254/", "kind": "ping", "name": "", "period_seconds": 600, "interval_seconds": 1, "surprise": true} {
		bad := map[string]any{"project": "demo", "environment": "development", "kind": "http", "name": "bad", "url": "https://shop.example.com"}
		bad[field] = value
		h.call("POST", "/site-checks", writer, bad, 400)
	}
	h.call("POST", "/site-checks", admin, map[string]any{"project": "demo", "environment": "missing", "kind": "job", "name": "x"}, 404)

	job := h.call("POST", "/site-checks", writer, map[string]any{"project": "demo", "environment": "development", "kind": "job", "name": "backup"}, 201)
	show(t, "create job", string(store.JSON(job)))
	jobID, address := object(job, "check", "id").(string), job["check_in_url"].(string)
	callPath := strings.TrimPrefix(address, "http://localhost:4173/api/v1")
	token := strings.TrimPrefix(callPath, "/webhooks/check-ins/")
	if token == callPath || len(token) != 64 {
		t.Fatalf("check-in address %q", address)
	}
	h.raw("POST", callPath, "", 204)
	h.raw("GET", callPath, "", 401)
	missing := h.raw("POST", "/webhooks/check-ins/"+strings.Repeat("0", 64), "", 404)
	if missing != h.raw("POST", "/webhooks/check-ins/x/fail", "", 404) {
		t.Fatal("unknown addresses answer differently")
	}
	h.raw("POST", callPath+"/fail", "", 204)
	detail := h.raw("GET", "/site-checks/"+jobID, reader, 200)
	show(t, "get detail", detail)
	if !strings.Contains(detail, `"status":"down"`) || !strings.Contains(detail, "The job reported a failure.") || !strings.Contains(detail, `"can_manage":false`) {
		t.Fatal(detail)
	}
	alarms := h.raw("GET", "/alarms?status=active&project=demo&environment=development", reader, 200)
	if !strings.Contains(alarms, `"summary":"backup is down: The job reported a failure."`) || !strings.Contains(alarms, `"resource_type":"check"`) {
		t.Fatal(alarms)
	}
	if hidden := h.raw("GET", "/alarms", foreign, 200); strings.Contains(hidden, "backup") {
		t.Fatal(hidden)
	}

	// Another project cannot tell a foreign check from a missing one.
	for _, target := range []string{id, "missing"} {
		update := map[string]any{"name": "shop", "enabled": true, "expected_revision": 1}
		h.call("GET", "/site-checks/"+target, foreign, nil, 404)
		h.call("PUT", "/site-checks/"+target, foreign, update, 404)
		h.call("DELETE", "/site-checks/"+target, foreign, nil, 404)
		h.call("POST", "/site-checks/"+target+"/check-in-url", foreign, nil, 404)
	}
	h.call("GET", "/site-checks"+scope, foreign, nil, 403)
	h.call("GET", "/site-checks?project=demo", admin, nil, 400)
	h.call("DELETE", "/site-checks/"+id, reader, nil, 403)
	h.call("POST", "/site-checks/"+jobID+"/check-in-url", reader, nil, 403)
	h.call("POST", "/site-checks/"+id+"/check-in-url", writer, nil, 400)

	h.call("PUT", "/site-checks/"+id, writer, map[string]any{"name": "shop", "expected_revision": 1}, 400)
	h.call("PUT", "/site-checks/"+id, writer, map[string]any{"name": "shop", "enabled": true, "url": "http://10.0.0.1/", "expected_revision": 1}, 400)
	updated := h.call("PUT", "/site-checks/"+id, writer, map[string]any{"name": "shop front", "enabled": true, "expected_revision": 1}, 200)
	if updated["url"] != site["url"] || updated["revision"] != float64(2) {
		t.Fatalf("updated %v", updated)
	}
	h.call("PUT", "/site-checks/"+id, writer, map[string]any{"name": "shop", "enabled": true, "expected_revision": 1}, 409)

	rotated := h.call("POST", "/site-checks/"+jobID+"/check-in-url", writer, nil, 200)
	if rotated["check_in_url"] == address {
		t.Fatal("the address did not change")
	}
	h.raw("POST", callPath, "", 404)
	next := strings.TrimPrefix(rotated["check_in_url"].(string), "http://localhost:4173/api/v1/webhooks/check-ins/")
	list := h.raw("GET", "/site-checks"+scope, reader, 200)
	if !strings.Contains(list, `"limit":50`) || !strings.Contains(list, `"can_manage":false`) {
		t.Fatal(list)
	}
	audit := h.raw("GET", "/audit", admin, 200)
	if !strings.Contains(audit, "site_check.create") {
		t.Fatal("no audit events")
	}
	for name, body := range map[string]string{"list": list, "detail": h.raw("GET", "/site-checks/"+jobID, writer, 200), "audit": audit, "alarms": alarms} {
		if strings.Contains(body, token) || strings.Contains(body, next) || strings.Contains(body, "check-ins/") || name != "list" && strings.Contains(body, "key=hidden") {
			t.Fatalf("the %s response leaks an address", name)
		}
	}

	test := map[string]any{"project": "demo", "environment": "development", "url": "http://127.0.0.1/"}
	h.call("POST", "/site-checks/test", reader, test, 403)
	h.call("POST", "/site-checks/test", writer, test, 400)
	h.call("DELETE", "/site-checks/"+jobID, writer, nil, 200)
	h.call("GET", "/site-checks/"+jobID, writer, nil, 404)
}

func TestStatusPageHTTPPublishesOnlyLabelsAndStates(t *testing.T) {
	h, p, admin := siteCheckHarness(t)
	ctx := context.Background()
	writer := h.scopedKey(p, "demo", "development", "deployments:read", "deployments:write")
	foreign := h.scopedKey(p, "other", "development", "deployments:read", "deployments:write")
	check := func(token, project, name, address string) string {
		return object(h.call("POST", "/site-checks", token, map[string]any{"project": project, "environment": "development", "kind": "http", "name": name, "url": address, "failures_to_alarm": 1}, 201), "check", "id").(string)
	}
	shop, api, theirs := check(writer, "demo", "internal shop name", "https://origin.example.com/health?key=hidden"), check(writer, "demo", "api", "https://api.example.com"), check(foreign, "other", "x", "https://x.example.com")
	page := func(slug string, checks ...string) map[string]any {
		items := []map[string]any{}
		for i, id := range checks {
			items = append(items, map[string]any{"check_id": id, "label": []string{"Shop", "API", "Third"}[i]})
		}
		return map[string]any{"project": "demo", "environment": "development", "slug": slug, "title": "Acme status", "message": "All times in UTC.", "published": false, "checks": items}
	}
	for _, bad := range []map[string]any{page("Acme", shop), page("a", shop), page("-acme", shop), page("acme", shop, shop), page("acme", shop, theirs), page("acme", "missing"), page("login", shop)} {
		h.call("POST", "/status-pages", writer, bad, 400)
	}
	h.call("POST", "/status-pages", foreign, page("acme", shop), 403)
	created := h.call("POST", "/status-pages", writer, page("acme", shop, api), 201)
	id := created["id"].(string)
	if created["url"] != "http://localhost:4173/status/acme" || created["network_restricted"] != false || len(created["checks"].([]any)) != 2 {
		t.Fatalf("created %v", created)
	}
	conflict := h.call("POST", "/status-pages", writer, page("acme", shop), 409)
	if !strings.Contains(object(conflict, "error", "message").(string), "already uses this address") {
		t.Fatal(conflict)
	}
	h.call("GET", "/status-pages/"+id, foreign, nil, 404)
	h.call("DELETE", "/status-pages/"+id, foreign, nil, 404)
	h.raw("GET", "/public/status-pages/acme", "", 404)

	for range 2 { // The second look, a minute later, adds the time between them.
		claims, err := h.db.ClaimSiteChecks(ctx, 16)
		if err != nil {
			t.Fatal(err)
		}
		for _, claim := range claims {
			look := store.SiteCheckLook{OK: true, StatusCode: 200, LatencyMS: 20}
			if claim.ID == shop {
				look = store.SiteCheckLook{Error: "The connection was refused."}
			}
			if err = h.db.FinishSiteCheckLook(ctx, claim, look, false); err != nil {
				t.Fatal(err)
			}
		}
		if _, err = h.db.Pool.Exec(ctx, "UPDATE site_checks SET next_check_at=now(),watched_from=watched_from-interval '1 minute',last_checked_at=last_checked_at-interval '1 minute'"); err != nil {
			t.Fatal(err)
		}
	}
	show(t, "site detail", h.raw("GET", "/site-checks/"+api, writer, 200))
	publish := page("acme", shop, api)
	delete(publish, "project")
	delete(publish, "environment")
	publish["published"], publish["expected_revision"] = true, 1
	h.call("PUT", "/status-pages/"+id, writer, publish, 200)
	h.call("PUT", "/status-pages/"+id, writer, publish, 409)
	public := h.raw("GET", "/public/status-pages/acme", "", 200)
	show(t, "public page", public)
	for _, secret := range []string{"example.com", "hidden", "internal shop name", "refused", shop, api, id, "demo", "error", "url"} {
		if strings.Contains(public, secret) {
			t.Fatalf("the public page contains %q", secret)
		}
	}
	var view struct {
		Status string
		Checks []struct {
			Label, Kind, Status string
			Uptime              *float64 `json:"uptime_90d"`
			Days                []struct{ Uptime float64 }
			Outages             []map[string]any
		}
	}
	if err := json.Unmarshal([]byte(public), &view); err != nil {
		t.Fatal(err)
	}
	if view.Status != "down" || view.Checks[0].Label != "Shop" || view.Checks[0].Kind != "http" || view.Checks[0].Status != "down" || *view.Checks[0].Uptime != 0 || len(view.Checks[0].Days) != 1 || len(view.Checks[0].Outages) != 1 || len(view.Checks[0].Outages[0]) != 2 || view.Checks[1].Status != "up" || !strings.HasSuffix(view.Checks[0].Outages[0]["started_at"].(string), "Z") || *view.Checks[1].Uptime != 100 || len(view.Checks[1].Outages) != 0 {
		t.Fatalf("%+v", view)
	}
	// Without a recent look nobody knows, and the page says so.
	if _, err := h.db.Pool.Exec(ctx, "UPDATE site_checks SET watched_from=now()-interval '1 day',last_checked_at=now()-interval '1 day'"); err != nil {
		t.Fatal(err)
	}
	// The page is served from memory for a few seconds, and a change drops it.
	if h.raw("GET", "/public/status-pages/acme", "", 200) != public {
		t.Fatal("the page was not cached")
	}
	publish["title"], publish["slug"], publish["expected_revision"] = "Acme renamed", "acme-live", 2
	h.call("PUT", "/status-pages/"+id, writer, publish, 200)
	h.raw("GET", "/public/status-pages/acme", "", 404)
	if renamed := h.raw("GET", "/public/status-pages/acme-live", "", 200); !strings.Contains(renamed, "Acme renamed") {
		t.Fatal(renamed)
	}
	publish["slug"], publish["expected_revision"] = "acme", 3
	h.call("PUT", "/status-pages/"+id, writer, publish, 200)
	if stale := h.raw("GET", "/public/status-pages/acme", "", 200); strings.Contains(stale, `"up"`) || strings.Contains(stale, `"down"`) {
		t.Fatal(stale)
	}
	h.call("DELETE", "/site-checks/"+shop, writer, nil, 200)
	if left := h.call("GET", "/status-pages/"+id, writer, nil, 200)["checks"].([]any); len(left) != 1 {
		t.Fatal(left)
	}
	publish["published"], publish["expected_revision"], publish["checks"] = false, 4, []any{}
	h.call("PUT", "/status-pages/"+id, writer, publish, 200)
	h.raw("GET", "/public/status-pages/acme", "", 404)
	publish["published"], publish["expected_revision"] = true, 5
	h.call("PUT", "/status-pages/"+id, writer, publish, 200)
	h.raw("GET", "/public/status-pages/acme", "", 200)
	h.call("DELETE", "/status-pages/"+id, writer, nil, 200)
	h.raw("GET", "/public/status-pages/acme", "", 404)
	if items := h.call("GET", "/status-pages?project=demo&environment=development", admin, nil, 200)["items"].([]any); len(items) != 0 {
		t.Fatal(items)
	}
}

// Strangers must not be able to use up what sign-in, the API and jobs need.
func TestPublicVisitorsNeverLockOutOthers(t *testing.T) {
	h := newAuthHarness(t, nil)
	owner := h.owner()
	const office = "203.0.113.20"
	page := map[string]any{"project": "demo", "environment": "development", "slug": "acme", "title": "Acme", "message": "", "published": true, "checks": []any{}}
	if code, body := h.accessCall("POST", "/api/v1/status-pages", owner, office, page); code != 201 {
		t.Fatal(code, body)
	}
	code, job := h.accessCall("POST", "/api/v1/site-checks", owner, office, map[string]any{"project": "demo", "environment": "development", "kind": "job", "name": "backup"})
	if code != 201 {
		t.Fatal(code, job)
	}
	address := strings.TrimPrefix(job["check_in_url"].(string), "http://localhost:4173")
	unknown := "/api/v1/webhooks/check-ins/" + strings.Repeat("0", 64)
	for i := range 2000 {
		visitor := fmt.Sprintf("198.18.%d.%d", i/250, i%250+1)
		for _, c := range []struct {
			method, path string
			want         int
		}{{"GET", "/api/v1/public/status-pages/acme", 200}, {"GET", "/api/v1/public/status-pages/missing", 404}, {"POST", unknown, 404}} {
			if code, body := h.accessCall(c.method, c.path, "", visitor, nil); code != c.want {
				t.Fatalf("visitor %d, %s: %d %v", i, c.path, code, body)
			}
		}
	}
	if code, body := h.accessCall("GET", "/api/v1/auth/status", "", "198.51.100.1", nil); code != 200 {
		t.Fatal("sign-in is locked out", code, body)
	}
	if code, body := h.accessCall("GET", "/api/v1/status-pages?project=demo&environment=development", owner, "198.51.100.2", nil); code != 200 {
		t.Fatal("the API is locked out", code, body)
	}
	// One noisy caller is stopped, but a job behind the same proxy still gets in.
	const proxy = "198.51.100.3"
	refused := map[string]bool{}
	for range 100 {
		for name, path := range map[string]string{"page": "/api/v1/public/status-pages/missing", "check-in": unknown} {
			method := map[string]string{"page": "GET", "check-in": "POST"}[name]
			code, _ := h.accessCall(method, path, "", proxy, nil)
			refused[name] = refused[name] || code == 429
		}
	}
	if !refused["page"] || !refused["check-in"] {
		t.Fatal("one caller has no limit", refused)
	}
	if code, body := h.accessCall("POST", address, "", proxy, nil); code != 204 {
		t.Fatal("a job behind the same proxy is locked out", code, body)
	}
	if code, _ := h.accessCall("GET", "/api/v1/public/status-pages/acme", "", proxy, nil); code != 200 {
		t.Fatal("a cached page needs no limit", code)
	}
	limited := false
	for range 100 {
		code, _ := h.accessCall("POST", address, "", proxy, nil)
		limited = limited || code == 429
	}
	if !limited {
		t.Fatal("one check has no limit")
	}
}

func TestPublicLimitsFollowTheVisitorBehindATrustedProxy(t *testing.T) {
	h := newAuthHarness(t, nil)
	owner := h.owner()
	grantPrivateAccess(t, h)
	const proxy, stranger = "203.0.113.20", "198.51.100.9"
	policy := map[string]any{"enabled": false, "client_ip_source": "trusted_proxy", "trusted_proxy_cidrs": []string{proxy + "/32"}, "client_ip_header": "X-Forwarded-For", "allow_cidrs": []string{}}
	if code, body := h.accessCall("PUT", "/api/v1/installation/access", owner, "198.51.100.1", map[string]any{"expected_revision": 0, "policy": policy}); code != 200 {
		t.Fatal(code, body)
	}
	for _, c := range []struct{ method, path string }{{"GET", "/api/v1/public/status-pages/missing"}, {"POST", "/api/v1/webhooks/check-ins/" + strings.Repeat("0", 64)}} {
		call := func(peer, forwarded string) int {
			req, _ := http.NewRequest(c.method, h.server.URL+c.path, nil)
			req.Header.Set(access.PeerIPHeader, peer)
			req.Header.Set(access.PeerHeaderPrefix+"X-Forwarded-For", forwarded)
			res, err := h.server.Client().Do(req)
			if err != nil {
				t.Fatal(err)
			}
			res.Body.Close()
			return res.StatusCode
		}
		limited := func(peer string, visitor func(int) string) bool {
			for i := range 100 {
				if call(peer, visitor(i)) == 429 {
					return true
				}
			}
			return false
		}
		if !limited(proxy, func(int) string { return "192.0.2.1" }) {
			t.Errorf("%s: one visitor has no limit", c.path)
		}
		if code := call(proxy, "192.0.2.2"); code != 404 {
			t.Errorf("%s: another visitor behind the proxy got %d", c.path, code)
		}
		if !limited(stranger, func(i int) string { return fmt.Sprintf("192.0.2.%d", i+1) }) {
			t.Errorf("%s: a header from an untrusted peer was believed", c.path)
		}
		// One home or server usually owns a whole /64.
		if !limited(proxy, func(i int) string { return fmt.Sprintf("2001:db8:1:1::%x", i+1) }) {
			t.Errorf("%s: a /64 has no shared limit", c.path)
		}
		if code := call(proxy, "2001:db8:1:2::1"); code != 404 {
			t.Errorf("%s: another /64 got %d", c.path, code)
		}
	}
}

// Made-up check-in addresses must not reach the table that real ones need.
func TestUnknownCheckInsStayAwayFromTheChecks(t *testing.T) {
	h, _, admin := siteCheckHarness(t)
	h.call("POST", "/site-checks", admin, map[string]any{"project": "demo", "environment": "development", "kind": "job", "name": "backup"}, 201)
	h.raw("POST", "/webhooks/check-ins/"+strings.Repeat("0", 64), "", 404)
	tx, err := h.db.Pool.Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if _, err = tx.Exec(context.Background(), "LOCK TABLE site_checks IN ACCESS EXCLUSIVE MODE"); err != nil {
		t.Fatal(err)
	}
	h.raw("POST", "/webhooks/check-ins/"+strings.Repeat("a", 64), "", 404)
}

func TestInstallationAccessAdmitsCheckInsButNotStatusPages(t *testing.T) {
	h := newAuthHarness(t, nil)
	owner := h.owner()
	grantPrivateAccess(t, h)
	const office, away = "203.0.113.20", "198.51.100.9"
	code, job := h.accessCall("POST", "/api/v1/site-checks", owner, office, map[string]any{"project": "demo", "environment": "development", "kind": "job", "name": "backup"})
	if code != 201 {
		t.Fatal(code, job)
	}
	path := strings.TrimPrefix(job["check_in_url"].(string), "http://localhost:4173")
	page := map[string]any{"project": "demo", "environment": "development", "slug": "acme", "title": "Acme", "message": "", "published": true, "checks": []any{}}
	if code, body := h.accessCall("POST", "/api/v1/status-pages", owner, office, page); code != 201 {
		t.Fatal(code, body)
	}
	if code, body := h.accessCall("GET", "/api/v1/public/status-pages/acme", "", away, nil); code != 200 || body["status"] != "unknown" {
		t.Fatal(code, body)
	}
	policy := map[string]any{"enabled": true, "client_ip_source": "connection", "trusted_proxy_cidrs": []string{}, "client_ip_header": "", "allow_cidrs": []string{"203.0.113.0/24"}}
	if code, body := h.accessCall("PUT", "/api/v1/installation/access", owner, office, map[string]any{"expected_revision": 0, "policy": policy}); code != 200 {
		t.Fatal(code, body)
	}
	for _, c := range []struct {
		method, path, peer string
		want               int
	}{
		{"POST", path, away, 204}, {"POST", path + "/fail", away, 204}, {"GET", path, away, 403}, {"POST", path + "/fail/more", away, 403},
		{"GET", "/api/v1/public/status-pages/acme", away, 403}, {"GET", "/api/v1/public/status-pages/acme", office, 200},
	} {
		if code, body := h.accessCall(c.method, c.path, "", c.peer, nil); code != c.want {
			t.Errorf("%s %s from %s: %d %v", c.method, c.path, c.peer, code, body)
		}
	}
	if _, body := h.accessCall("GET", "/api/v1/status-pages?project=demo&environment=development", owner, office, nil); body["items"].([]any)[0].(map[string]any)["network_restricted"] != true {
		t.Fatal(body)
	}
}
