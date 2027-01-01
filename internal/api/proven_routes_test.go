package api_test

import (
	"bytes"
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hakopod/hakopod/internal/api"
	"github.com/hakopod/hakopod/internal/store"
)

// Every route that changes something, and what an installation administrator
// with an unproven second factor may do with it. A new route fails this test
// until somebody decides. Ask one question: would it leave a way in after the
// owner resets the password, or give away the server? Then it belongs in
// provenRoutes, or its handler asks for the proof and it belongs to "checked".
var routeClasses = []struct{ class, why, routes string }{
	{"checked", "its own handler or store function asks for the proof, always or for the part that needs it", `
PUT /installation/login-providers/{provider}
PUT /installation/smtp
PUT /host-access/{user}
POST /nodes/{node}/terminal
POST /users/{id}/mfa/reset
PATCH /users/{id}
PUT /organization/security
POST /auth/device/approve
POST /keys
POST /keys/{id}/rotate
PUT /projects/{project}/members
PUT /teams/{id}/members/{user}
POST /projects/{project}/invites
POST /teams/{id}/invites
POST /backups
POST /backup-schedules
PUT /backup-schedules/{id}
PUT /backup-destinations/{id}
POST /backup-artifacts/{id}/restore-plan
POST /backup-artifacts/{id}/restore
POST /builds
POST /builds/{id}/install
POST /sources/deploy
PUT /applications/{id}/source
PUT /builds/{id}`},
	{"administrator", "takes access or a resource away", `
DELETE /admin/private-egress-bindings/{name}
DELETE /agent-policies/{id}
DELETE /dns-providers/{name}
DELETE /host-access/{user}/{node}
DELETE /installation/access/vpn-peers/{id}
DELETE /integrations/slack
DELETE /keys/{id}
DELETE /license
DELETE /nodes/enrollments/{id}
DELETE /nodes/{node}/terminal/{session}
DELETE /projects/{id}
DELETE /roles/{role}
DELETE /secret-providers/{name}
DELETE /settings/git-access/repositories/{id}
DELETE /teams/{id}
POST /showcase/remove`},
	{"administrator", "finishes something that was started with the proof; refusing it could lock the owner out", `
POST /installation/access/confirm
POST /nodes/{node}/terminal/{session}/input`},
	{"administrator", "maintenance, limits, appearance and tests; returns no secret and grants nothing", `
POST /admin/private-egress-bindings/discover
POST /installation/cleanup/execute
POST /installation/cleanup/review
POST /installation/logs/query
POST /installation/smtp/test
POST /model-gateway/deploy
POST /model-gateway/plan
POST /nodes/{name}/cordon
POST /nodes/{name}/drain
POST /settings/actions-capacity/{name}/build-image
POST /settings/actions-capacity/{name}/test
POST /tls/issuers
PUT /alarm-settings
PUT /license
PUT /security/settings
PUT /settings/app-logs
PUT /settings/custom-hostnames
PATCH /settings/appearance`},
	{"administrator", "a patch may set only fields on a reviewed list, none of which reaches the host", `
PUT /settings/kubernetes-patches`},
	{"administrator", "sends notifications and receives no command that changes anything", `
POST /integrations/slack/cloud-events/ack
POST /integrations/slack/cloud-events/claim
POST /integrations/slack/connect
POST /integrations/slack/test
PUT /integrations/slack/channel
PUT /integrations/slack/cloud-events/source
PUT /integrations/slack/events`},
	{"administrator", "the DNS secret is never returned, and ownership of a domain is checked in public DNS", `
PUT /dns-providers/{name}`},
	{"administrator", "limits a machine key that exists already; issuing an installation-wide key asks for the proof", `
POST /agent-approvals/{id}/approve
POST /agent-approvals/{id}/deny
POST /agent-policies
POST /agent-policies/preview
POST /agent-policies/simulate
POST /agent-policies/{id}/publish
PUT /agent-policies/{id}/draft`},
	{"administrator", "a role holds project permissions without administration, and a team or project starts without members", `
POST /projects
POST /roles
POST /teams
PUT /roles/{role}
PUT /teams/{id}/members/{user}/username`},
	{"own account", "sign-in and the caller's own factors, sessions and profile, with their own rules", `
PATCH /auth/profile
DELETE /auth/passkeys/{id}
DELETE /auth/sessions/{id}
POST /auth/device/start
POST /auth/device/token
POST /auth/invites/accept
POST /auth/invites/inspect
POST /auth/login
POST /auth/logout
POST /auth/mfa/complete
POST /auth/mfa/recovery-codes
POST /auth/mfa/totp/confirm
POST /auth/mfa/totp/disable
POST /auth/mfa/totp/start
POST /auth/mfa/verify
POST /auth/oauth/{provider}/connect
POST /auth/onboarding
POST /auth/passkeys/login/finish
POST /auth/passkeys/login/start
POST /auth/passkeys/register/finish
POST /auth/passkeys/register/start
POST /auth/passkeys/verify/finish
POST /auth/passkeys/verify/start
POST /auth/password/forgot
POST /auth/password/reset
POST /auth/register
POST /auth/register/verify
POST /auth/setup
POST /oauth/authorize
POST /oauth/register
POST /oauth/token`},
	{"machine", "called by another system with its own secret", `
POST /build-registry/authorize
POST /webhooks/check-ins/{token}
POST /webhooks/check-ins/{token}/fail
POST /webhooks/git/{connection}
POST /webhooks/github
POST /webhooks/github-app/{app}
POST /webhooks/gitlab
PUT /internal/neon/storage-controller/{platform}/{revision}/{notification}`},
	{"project work", "ordinary work inside one project or environment", `
DELETE /applications/{id}
DELETE /applications/{id}/domains/{hostname}
DELETE /applications/{id}/draft
DELETE /applications/{id}/notifications/{target}
DELETE /applications/{id}/services/{service}/custom-hostnames/{hostname}
DELETE /applications/{id}/services/{service}/sessions/{session}
DELETE /applications/{id}/services/{service}/terminal/{session}
DELETE /backup-artifacts/{id}
DELETE /backup-destinations/{id}
DELETE /backup-schedules/{id}
DELETE /databases/{id}
DELETE /databases/{id}/public-endpoints/{endpoint}
DELETE /external-databases/{id}
DELETE /git/connections/{id}
DELETE /models/hugging-face/token
DELETE /models/{id}
DELETE /models/{id}/keys/{key_id}
DELETE /previews/{preview}
DELETE /projects/{project}/environments/{environment}
DELETE /registries/{name}
DELETE /secrets/{name}
DELETE /site-checks/{id}
DELETE /status-pages/{id}
DELETE /storage/retained/{id}
DELETE /virtual-networks/{name}
POST /alarms/{id}/acknowledge
POST /alarms/{id}/read
POST /applications/{id}/actions/{service}/hold/release
POST /applications/{id}/actions/{service}/jobs/{slot}/cancel
POST /applications/{id}/domains
POST /applications/{id}/domains/dns-records
POST /applications/{id}/domains/{hostname}/verify
POST /applications/{id}/draft/deploy
POST /applications/{id}/draft/plan
POST /applications/{id}/logs/query
POST /applications/{id}/notifications
POST /applications/{id}/notifications/{target}/test
POST /applications/{id}/previews
POST /applications/{id}/rollback
POST /applications/{id}/security/apply
POST /applications/{id}/security/check
POST /applications/{id}/service-moves/{move}/finish
POST /applications/{id}/services/{service}/bindings/{variable}/test
POST /applications/{id}/services/{service}/certificates
POST /applications/{id}/services/{service}/custom-hostnames
POST /applications/{id}/services/{service}/exec
POST /applications/{id}/services/{service}/invocations
POST /applications/{id}/services/{service}/invocations/{invocation}/cancel
POST /applications/{id}/services/{service}/move
POST /applications/{id}/services/{service}/move-plan
POST /applications/{id}/services/{service}/restart
POST /applications/{id}/services/{service}/resume
POST /applications/{id}/services/{service}/scale
POST /applications/{id}/services/{service}/sessions
POST /applications/{id}/services/{service}/sessions/{session}/call
POST /applications/{id}/services/{service}/sessions/{session}/heartbeat
POST /applications/{id}/services/{service}/stop
POST /applications/{id}/services/{service}/terminal
POST /applications/{id}/services/{service}/terminal/{session}/input
POST /applications/{id}/services/{service}/tls
POST /applications/{id}/source/deploy
POST /applications/{id}/source/plan
POST /applications/{id}/tls/issuers
POST /applications/{id}/volume-resizes
POST /applications/{id}/volume-resizes/plan
POST /applications/{id}/volume-resizes/{resize}/{action}
POST /backup-destinations
POST /backup-destinations/{id}/test
POST /backup-imports
POST /backups/{id}/cancel
POST /builds/detect
POST /builds/{id}/preview
POST /builds/{id}/run
POST /builds/{id}/runs/{run}/cancel
POST /builds/{id}/runs/{run}/deploy
POST /builds/{id}/runs/{run}/plan
POST /compose/convert
POST /database-capacity-plan
POST /database-explorer/http
POST /databases
POST /databases/{id}/application-provision
POST /databases/{id}/application-provisioning-plan
POST /databases/{id}/connect
POST /databases/{id}/connection-plan
POST /databases/{id}/credentials
POST /databases/{id}/inspect
POST /databases/{id}/migration-lock-recover
POST /databases/{id}/migration-lock-recovery-plan
POST /databases/{id}/private-access
POST /databases/{id}/public-endpoint-plan
POST /databases/{id}/public-endpoints
POST /databases/{id}/query
POST /databases/{id}/resize
POST /databases/{id}/resize-plan
POST /databases/{id}/resize-retry
POST /databases/{id}/resize-retry-plan
POST /databases/{id}/restore-plan
POST /databases/{id}/switchover
POST /databases/{id}/switchover-plan
POST /databases/{id}/switchover-retry
POST /deployment-secret-requirements
POST /deployments
POST /deployments/{id}/cancel
POST /deployments/{id}/resume
POST /deployments/{id}/volume-cleanup
POST /external-databases
POST /external-databases/{id}/connect
POST /external-databases/{id}/connection-plan
POST /managed-platform-recovery-operations/{id}/cancel
POST /managed-platform-recovery/operations
POST /managed-platform-recovery/reviews
POST /managed-platforms/operations
POST /managed-platforms/reviews
POST /managed-platforms/{id}/native-migrate
POST /managed-platforms/{id}/native-probe
POST /migrations
POST /migrations/projects
POST /migrations/{id}/cancel
POST /migrations/{id}/start
POST /models
POST /models/plan
POST /models/{id}/connect
POST /models/{id}/connection-plan
POST /models/{id}/deploy
POST /models/{id}/keys
POST /models/{id}/plan
POST /models/{id}/retry
POST /plan
POST /projects/{project}/environments
POST /registries
POST /registries/{name}/sync
POST /secrets/{name}
POST /site-checks
POST /site-checks/test
POST /site-checks/{id}/check-in-url
POST /sources/plan
POST /status-pages
POST /templates/{id}/deploy
POST /templates/{id}/plan
POST /virtual-networks
POST /virtual-networks/plan
PUT /applications/{id}/draft
PUT /applications/{id}/name
PUT /applications/{id}/notifications/{target}
PUT /applications/{id}/security/policy
PUT /applications/{id}/services/{service}/name
PUT /backup-imports/{id}/archive
PUT /external-databases/{id}
PUT /migrations/{id}/variables
PUT /models/hugging-face/token
PUT /projects/{id}/name
PUT /registries/{name}
PUT /secrets/{name}
PUT /site-checks/{id}
PUT /status-pages/{id}
PUT /templates/{id}/secrets/{name}
PUT /virtual-networks/{name}`},
}

// changingRoutes reads the patterns from the source, so a route behind a build
// tag or a configuration switch counts too. It refuses a pattern it cannot read.
func changingRoutes(t *testing.T) map[string]bool {
	t.Helper()
	pattern := regexp.MustCompile(`^(POST|PUT|PATCH|DELETE) /api/v1(/\S*)$`)
	files := token.NewFileSet()
	packages, err := parser.ParseDir(files, ".", func(f fs.FileInfo) bool { return !strings.HasSuffix(f.Name(), "_test.go") }, 0)
	if err != nil {
		t.Fatal(err)
	}
	routes := map[string]bool{}
	for _, pkg := range packages {
		for name, file := range pkg.Files {
			ast.Inspect(file, func(n ast.Node) bool {
				if call, ok := n.(*ast.CallExpr); ok {
					target, ok := call.Fun.(*ast.SelectorExpr)
					if !ok || len(call.Args) != 2 || (target.Sel.Name != "HandleFunc" && target.Sel.Name != "Handle") {
						return true
					}
					literal, ok := call.Args[0].(*ast.BasicLit)
					if !ok {
						// The backup routes come from a map whose keys are read below.
						if name != "backups.go" {
							t.Errorf("%s registers a route whose pattern is not a plain string; classify it by hand", files.Position(call.Pos()))
						}
						return true
					}
					value, _ := strconv.Unquote(literal.Value)
					if method, _, found := strings.Cut(value, " "); !found || method == strings.ToLower(method) {
						// Both dispatch to routes that are listed themselves.
						if value != "/api/v1/" && value != "/api/v1/mcp" {
							t.Errorf("%s registers %q for every method; name the method", files.Position(call.Pos()), value)
						}
					}
					return true
				}
				if literal, ok := n.(*ast.BasicLit); ok && literal.Kind == token.STRING {
					value, _ := strconv.Unquote(literal.Value)
					if match := pattern.FindStringSubmatch(value); match != nil {
						routes[match[1]+" "+match[2]] = true
					}
				}
				return true
			})
		}
	}
	return routes
}

func TestEveryChangingRouteIsClassified(t *testing.T) {
	classified := map[string]string{}
	add := func(route, class string) {
		if earlier, twice := classified[route]; twice {
			t.Errorf("%s is classified as %q and as %q", route, earlier, class)
		}
		classified[route] = class
	}
	for pattern, why := range api.ProvenRoutes {
		if why == "" {
			t.Errorf("%s asks for the proof without saying why", pattern)
		}
		add(strings.Replace(pattern, "/api/v1", "", 1), "asks for the proof")
	}
	for _, group := range routeClasses {
		for route := range strings.Lines(strings.TrimSpace(group.routes)) {
			add(strings.TrimSpace(route), group.class)
		}
	}
	routes := changingRoutes(t)
	if len(routes) < 250 {
		t.Fatalf("read only %d routes from the source", len(routes))
	}
	for _, route := range slices.Sorted(maps.Keys(routes)) {
		if classified[route] == "" {
			t.Errorf("%s is not classified. Decide whether an administrator's password alone may use it; see routeClasses", route)
		}
	}
	for route := range classified {
		if !routes[route] {
			t.Errorf("%s is classified but does not exist", route)
		}
	}
}

// The password of an administrator with a passkey must not open anything on the
// list, for a browser or a CLI. Everybody else passes the check as before.
func TestPasswordAloneLeavesNoLastingControl(t *testing.T) {
	h := newAuthHarness(t, nil)
	owner := h.owner()
	_, admin := h.member(owner, "admin@example.test")
	h.call("PATCH", "/users/"+admin, owner, map[string]any{"admin": true, "disabled": false}, 200)
	developer, _ := h.member(owner, "developer@example.test")
	plain := h.login("admin@example.test", memberPassword)
	session := func(verified bool) string {
		cli, err := h.db.NewVerifiedSession(context.Background(), admin, "cli", "", "", []string{"admin", "agent:admin", "agent:credentials"}, verified)
		if err != nil {
			t.Fatal(err)
		}
		return cli.Token
	}
	machine := h.call("POST", "/keys", owner, map[string]any{"name": "agent", "permissions": []string{"admin", "agent:admin", "agent:credentials"}, "expires_at": time.Now().Add(time.Hour)}, 201)["key"].(string)
	passes := func(who, token, method, path string) {
		t.Helper()
		// The body is refused later on, so that nothing changes here.
		if code := h.answerCode(method, path, token, "not an object"); code == unproven {
			t.Errorf("%s was asked for a factor at %s %s", who, method, path)
		}
	}
	placeholder := regexp.MustCompile(`\{\w+\}`)
	each := func(run func(method, path string)) {
		for pattern := range api.ProvenRoutes {
			// A new server starts with an unused request rate.
			h.serve(&api.Server{Store: h.db, Auth: h.config})
			method, path, _ := strings.Cut(pattern, " /api/v1")
			run(method, placeholder.ReplaceAllString(path, "fixture"))
		}
	}
	each(func(method, path string) { passes("an account without a factor", plain, method, path) })
	passkey, _ := h.addPasskey(plain, memberPassword)
	stolen := h.login("admin@example.test", memberPassword)
	unprovenCLI, provenCLI := session(false), session(true)
	each(func(method, path string) {
		for who, token := range map[string]string{"a browser": stolen, "a CLI": unprovenCLI} {
			if code := h.answerCode(method, path, token, map[string]any{}); code != unproven {
				t.Errorf("%s with the password alone reached %s %s: %s", who, method, path, code)
			}
		}
		passes("a verified CLI", provenCLI, method, path)
		passes("a machine key", machine, method, path)
		passes("a developer", developer, method, path)
	})
	// MCP dispatches past the sign-in layer and meets the same check.
	for token, refused := range map[string]bool{unprovenCLI: true, provenCLI: false} {
		if text := h.installationTool(token, "createNodeEnrollment", map[string]any{"ttl_minutes": 30}); strings.Contains(text, "has not proven") != refused {
			t.Errorf("MCP answered a node enrollment with %s", text)
		}
	}
	h.verifyPasskey(stolen, passkey, admin, 200)
	each(func(method, path string) { passes("a verified browser", stolen, method, path) })
	// Ordinary work does not need the proof.
	again := h.login("admin@example.test", memberPassword)
	h.call("GET", "/projects", again, nil, 200)
	h.call("POST", "/projects", again, map[string]any{"name": "ordinary", "environment": "test"}, 201)
}

// installationTool calls one API operation through the installation's MCP tools.
func (h *authHarness) installationTool(token, operation string, body any) string {
	h.t.Helper()
	session, version := "", ""
	send := func(payload map[string]any) string {
		h.t.Helper()
		payload["jsonrpc"], payload["id"] = "2.0", 1
		req, err := http.NewRequest("POST", h.server.URL+"/api/v1/mcp?installation=true&allow_admin=true&allow_credentials=true&allow_write=true", bytes.NewReader(store.JSON(payload)))
		if err != nil {
			h.t.Fatal(err)
		}
		for name, value := range map[string]string{"Authorization": "Bearer " + token, "Content-Type": "application/json", "Accept": "application/json, text/event-stream", "Mcp-Session-Id": session, "MCP-Protocol-Version": version} {
			if value != "" {
				req.Header.Set(name, value)
			}
		}
		res, err := h.server.Client().Do(req)
		if err != nil {
			h.t.Fatal(err)
		}
		defer res.Body.Close()
		text, _ := io.ReadAll(res.Body)
		if res.StatusCode != 200 {
			h.t.Fatalf("MCP: %d %s", res.StatusCode, text)
		}
		if session == "" {
			session, version = res.Header.Get("Mcp-Session-Id"), "2025-06-18"
		}
		return string(text)
	}
	send(map[string]any{"method": "initialize", "params": map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "test", "version": "1"}}})
	return send(map[string]any{"method": "tools/call", "params": map[string]any{"name": "api_call", "arguments": map[string]any{"operation": operation, "body": body, "idempotency_key": store.NewID()}}})
}
