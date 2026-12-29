package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/hakopod/hakopod/internal/cluster"
	"github.com/hakopod/hakopod/internal/store"
)

func (s *Server) registerStatusPageRoutes(public, protected *http.ServeMux) {
	protected.HandleFunc("GET /api/v1/status-pages", s.listStatusPages)
	protected.HandleFunc("POST /api/v1/status-pages", s.createStatusPage)
	protected.HandleFunc("GET /api/v1/status-pages/{id}", s.getStatusPage)
	protected.HandleFunc("PUT /api/v1/status-pages/{id}", s.updateStatusPage)
	protected.HandleFunc("DELETE /api/v1/status-pages/{id}", s.deleteStatusPage)
	public.HandleFunc("GET /api/v1/public/status-pages/{slug}", s.publicStatusPage)
}

// statusPageViews adds where the pages are and whether visitors can reach them.
func (s *Server) statusPageViews(ctx context.Context, pages ...store.StatusPage) ([]store.StatusPage, error) {
	restricted := false
	if s.Auth.DeploymentMode != cluster.DeploymentManagedCloud {
		policy, _, _, err := s.accessPolicy(ctx)
		if err != nil {
			return nil, err
		}
		restricted = policy.Enabled
	}
	for i := range pages {
		pages[i].URL = strings.TrimSuffix(s.Auth.PublicURL, "/") + "/status/" + url.PathEscape(pages[i].Slug)
		pages[i].NetworkRestricted = restricted
	}
	return pages, nil
}

func (s *Server) writeStatusPage(w http.ResponseWriter, r *http.Request, status int, page store.StatusPage, err error) {
	if err == nil {
		var views []store.StatusPage
		if views, err = s.statusPageViews(r.Context(), page); err == nil {
			write(w, status, views[0])
			return
		}
	}
	failure(w, err)
}

func (s *Server) listStatusPages(w http.ResponseWriter, r *http.Request) {
	project, environment, ok := environmentScope(w, r)
	if !ok {
		return
	}
	items, err := s.Store.StatusPages(r.Context(), who(r), project, environment)
	if err == nil {
		items, err = s.statusPageViews(r.Context(), items...)
	}
	if err != nil {
		failure(w, err)
		return
	}
	write(w, 200, map[string]any{"items": items})
}

func (s *Server) getStatusPage(w http.ResponseWriter, r *http.Request) {
	page, err := s.Store.StatusPage(r.Context(), who(r), r.PathValue("id"))
	s.writeStatusPage(w, r, 200, page, err)
}

func (s *Server) createStatusPage(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Project     string `json:"project"`
		Environment string `json:"environment"`
		store.StatusPageInput
	}
	if !decodeLimited(w, r, &in, 64<<10) {
		return
	}
	if !validScope(in.Project, in.Environment) {
		problem(w, 400, "invalid_scope", "project and environment are required")
		return
	}
	page, err := s.Store.CreateStatusPage(r.Context(), who(r), in.Project, in.Environment, in.StatusPageInput)
	s.writeStatusPage(w, r, 201, page, err)
}

func (s *Server) updateStatusPage(w http.ResponseWriter, r *http.Request) {
	var in struct {
		store.StatusPageInput
		ExpectedRevision *int64 `json:"expected_revision"`
	}
	if !decodeLimited(w, r, &in, 64<<10) {
		return
	}
	if in.ExpectedRevision == nil {
		failure(w, fmt.Errorf("%w: expected_revision is required", store.ErrInput))
		return
	}
	defer s.statusPages.clear()
	page, err := s.Store.UpdateStatusPage(r.Context(), who(r), r.PathValue("id"), in.StatusPageInput, *in.ExpectedRevision)
	s.writeStatusPage(w, r, 200, page, err)
}

func (s *Server) deleteStatusPage(w http.ResponseWriter, r *http.Request) {
	defer s.statusPages.clear()
	if err := s.Store.DeleteStatusPage(r.Context(), who(r), r.PathValue("id")); err != nil {
		failure(w, err)
		return
	}
	write(w, 200, map[string]bool{"deleted": true})
}

// publicStatusPage needs no sign-in, but the installation access policy still
// applies. Unpublished and missing pages look the same, and neither is cached.
func (s *Server) publicStatusPage(w http.ResponseWriter, r *http.Request) {
	slug := r.PathValue("slug")
	body, generation := s.statusPages.get(slug)
	if body == nil {
		if !s.statusPageVisits.allow(s.visitorKey(r)) {
			w.Header().Set("Retry-After", "5")
			problem(w, 429, "rate_limit", "too many requests; retry in a few seconds")
			return
		}
		// Visitors who arrive together share one read.
		out, err, _ := s.statusPageReads.Do(fmt.Sprintf("%d/%s", generation, slug), func() (any, error) {
			ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 5*time.Second)
			defer cancel()
			page, err := s.Store.PublicStatusPage(ctx, slug)
			if err != nil {
				return nil, err
			}
			body, err := json.Marshal(page)
			if err == nil {
				s.statusPages.put(slug, body, generation)
			}
			return body, err
		})
		if err != nil {
			failure(w, err)
			return
		}
		body = out.([]byte)
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(body)
}
