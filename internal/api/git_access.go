package api

import (
	"net/http"

	"github.com/hakopod/hakopod/internal/store"
)

type gitAccessView struct {
	store.GitAccessSettings
	Revision       int64                     `json:"revision"`
	Repositories   []store.AllowedRepository `json:"repositories"`
	BuildsToReview []store.BuildToReview     `json:"builds_to_review"`
}

func (s *Server) registerGitAccessRoutes(routes *http.ServeMux) {
	routes.HandleFunc("GET /api/v1/git/project-connections", s.projectGitConnections)
	routes.HandleFunc("GET /api/v1/settings/git-access", s.getGitAccess)
	routes.HandleFunc("PUT /api/v1/settings/git-access", s.putGitAccess)
	routes.HandleFunc("POST /api/v1/settings/git-access/repositories", s.allowGitRepository)
	routes.HandleFunc("DELETE /api/v1/settings/git-access/repositories/{id}", s.disallowGitRepository)
}

// projectGitConnections tells someone who deploys in a project which connections
// and repositories they can choose. It returns no other connection details.
func (s *Server) projectGitConnections(w http.ResponseWriter, r *http.Request) {
	project, environment := scope(r)
	if !validScope(project, environment) {
		problem(w, 400, "missing_context", "Choose a project and environment")
		return
	}
	items, err := s.Store.ProjectConnections(r.Context(), who(r), project, environment)
	if err != nil {
		failure(w, err)
		return
	}
	write(w, 200, map[string]any{"items": items})
}

func (s *Server) getGitAccess(w http.ResponseWriter, r *http.Request) {
	if !admin(w, r) {
		return
	}
	var out gitAccessView
	var err error
	if out.GitAccessSettings, out.Revision, err = s.Store.GitAccessSettings(r.Context()); err == nil {
		out.Repositories, err = s.Store.AllowedRepositories(r.Context())
	}
	if err == nil {
		out.BuildsToReview, err = s.Store.BuildsToReview(r.Context())
	}
	if err != nil {
		failure(w, err)
		return
	}
	write(w, 200, out)
}

func (s *Server) putGitAccess(w http.ResponseWriter, r *http.Request) {
	if !admin(w, r) {
		return
	}
	var in struct {
		store.GitAccessSettings
		ExpectedRevision int64 `json:"expected_revision"`
	}
	if !decode(w, r, &in) {
		return
	}
	if in.ExpectedRevision < 0 {
		problem(w, 400, "invalid_request", "expected_revision must be zero for first-time settings or the revision you loaded")
		return
	}
	revision, err := s.Store.PutGitAccessSettings(r.Context(), who(r), in.GitAccessSettings, in.ExpectedRevision)
	if err != nil {
		failure(w, err)
		return
	}
	write(w, 200, struct {
		store.GitAccessSettings
		Revision int64 `json:"revision"`
	}{in.GitAccessSettings, revision})
}

func (s *Server) allowGitRepository(w http.ResponseWriter, r *http.Request) {
	if !admin(w, r) {
		return
	}
	var in struct {
		ConnectionID string `json:"connection_id"`
		Repository   string `json:"repository"`
		Project      string `json:"project"`
	}
	if !decode(w, r, &in) {
		return
	}
	c, err := s.loadGitConnection(r.Context(), in.ConnectionID)
	if err != nil {
		failure(w, err)
		return
	}
	in.Repository = normalizeSourceRepository(in.Repository)
	if !validSourceRepository(c.Provider, in.Repository) {
		problem(w, 400, "invalid_request", "repository: Enter a valid owner/repository (GitLab also accepts nested groups)")
		return
	}
	v, err := s.Store.AllowRepository(r.Context(), who(r), c.ID, in.Repository, in.Project)
	if err != nil {
		failure(w, err)
		return
	}
	write(w, 201, v)
}

func (s *Server) disallowGitRepository(w http.ResponseWriter, r *http.Request) {
	if !admin(w, r) {
		return
	}
	if err := s.Store.DisallowRepository(r.Context(), who(r), r.PathValue("id")); err != nil {
		failure(w, err)
		return
	}
	write(w, 200, map[string]bool{"ok": true})
}
