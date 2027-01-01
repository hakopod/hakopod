package api

import "net/http"

// provenRoutes lists what an installation administrator, or for Git connections
// whoever manages Git in a project, may do only from a session that has proven their second factor, when the account has one. Each
// would leave a way in after the password is reset, or give away the server.
// The value says how. Some actions are like that only for certain input, such as
// an administrator role or a copy of the management database; their handlers or
// store functions ask for the proof themselves.
//
// TestEveryChangingRouteIsClassified holds the decision for every other route.
var provenRoutes = map[string]string{
	"POST /api/v1/nodes/enrollments":                   "a join token makes another machine part of the cluster",
	"PUT /api/v1/installation/access":                  "opens the dashboard, the API or SSH to other networks",
	"POST /api/v1/installation/access/vpn-peers":       "returns a VPN configuration that keeps working",
	"PATCH /api/v1/settings/haproxy":                   "decides which proxies and client addresses the server believes",
	"POST /api/v1/installation/upgrade":                "changes the software that runs the server",
	"PUT /api/v1/settings/actions-capacity":            "decides in which cloud account CI jobs run, with their secrets",
	"PUT /api/v1/secret-providers/{name}":              "decides where applications get their secrets",
	"PUT /api/v1/admin/private-egress-bindings/{name}": "opens private networks to applications",
	"PUT /api/v1/integrations/github":                  "holds a token for source code and returns a webhook secret",
	"PUT /api/v1/integrations/gitlab":                  "holds a token for source code and returns a webhook secret",
	"PUT /api/v1/settings/git-access":                  "decides which projects may use the Git connections",
	"POST /api/v1/settings/git-access/repositories":    "opens a repository of a Git connection to a project",
	"POST /api/v1/git/connections":                     "a Git connection decides which code is built and deployed",
	"PUT /api/v1/git/connections/{id}":                 "a Git connection decides which code is built and deployed",
	"POST /api/v1/git/connections/{id}/authorize":      "a Git connection decides which code is built and deployed",
	"POST /api/v1/git/connections/{id}/github/setup":   "a Git connection decides which code is built and deployed",
	"POST /api/v1/git/connections/{id}/oauth/complete": "a Git connection decides which code is built and deployed",
	"POST /api/v1/git/github/start":                    "a Git connection decides which code is built and deployed",
	"POST /api/v1/git/github/complete":                 "a Git connection decides which code is built and deployed",
	"POST /api/v1/git/github/install/complete":         "a Git connection decides which code is built and deployed",
	"POST /api/v1/git/oauth/complete":                  "a Git connection decides which code is built and deployed",
}

// proven guards the listed routes. It sits directly around them, because MCP
// dispatches there without passing the sign-in layer again.
func (s *Server) proven(routes *http.ServeMux) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && who(r).CanManageGit() {
			if _, pattern := routes.Handler(r); provenRoutes[pattern] != "" {
				if err := s.Store.RequireProvenSession(r.Context(), s.Store.Pool, who(r)); err != nil {
					failure(w, err)
					return
				}
			}
		}
		routes.ServeHTTP(w, r)
	})
}
