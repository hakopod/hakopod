package api

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/hakopod/hakopod/internal/store"
)

func gitManager(w http.ResponseWriter, r *http.Request) bool {
	if !who(r).CanManageGit() {
		authFailure(w, store.ErrForbidden)
		return false
	}
	return true
}

// authorizeGitConnection decides who may see and change a connection. Everyone
// else only uses it, through authorizeGit, for an approved repository.
func authorizeGitConnection(ctx context.Context, c gitConnection) error {
	p := principalOf(ctx)
	if p == nil || !p.IsAdmin() && (c.Project == "" || p.Project != c.Project || p.Environment != c.Environment || !p.CanManageGit()) {
		return store.ErrForbidden
	}
	return nil
}

// principalOf returns who a request or a background run works for, or nil for
// work that nobody started, such as an automatic deployment.
func principalOf(ctx context.Context) *store.Principal {
	if p, ok := ctx.Value(principalKey{}).(store.Principal); ok {
		return &p
	}
	return nil
}

type gitLevel int

const (
	gitRead gitLevel = iota
	// gitConnect names the repository in a source, build or import.
	gitConnect
	// gitWrite changes the repository.
	gitWrite
)

var gitRunRequest = regexp.MustCompile(`/actions/workflows/[^/]+/dispatches$|/actions/runs/[0-9]+/cancel$|^/projects/[^/]+/pipeline$|^/projects/[^/]+/pipelines/[0-9]+/cancel$`)

// gitRequestAccess is the access that a provider request needs. Starting and
// cancelling a run needs no more than reading: runBuild and cancelBuildRun only
// send it for a build that someone with the Git permission installed.
func gitRequestAccess(method, endpoint string) gitLevel {
	if method == http.MethodGet || method == http.MethodPost && gitRunRequest.MatchString(endpoint) {
		return gitRead
	}
	return gitWrite
}

// authorizeGit applies the shared rule to the principal in ctx. Background work
// runs for a long time, so the rights of its grant are read again each time.
func (s *Server) authorizeGit(ctx context.Context, use store.GitUse, level gitLevel) error {
	if s.Store == nil {
		return store.ErrForbidden
	}
	p := principalOf(ctx)
	if p != nil && p.CredentialType == "integration" {
		current, err := s.Store.KeyPrincipal(ctx, p.KeyID)
		if errors.Is(err, store.ErrUnauthorized) {
			return fmt.Errorf("%w: the person this runs for no longer has access", store.ErrForbidden)
		}
		if err != nil {
			return err
		}
		p = &current
	}
	access, err := s.Store.GitAccess(ctx, s.Store.Pool, p, use)
	if err != nil {
		return err
	}
	if level == gitWrite && !access.Write {
		return fmt.Errorf("%w: changing this repository needs the Git permission for its connection", store.ErrForbidden)
	}
	if level == gitConnect && !access.Connect || level == gitRead && !access.Read {
		return store.ErrRepositoryApproval
	}
	return nil
}

func (c buildConfig) gitUse() store.GitUse {
	return store.GitUse{Provider: c.Provider, ConnectionID: c.ConnectionID, Repository: c.Repository, Project: c.Project, Environment: c.Environment, Application: c.Name}
}

func (b sourceBinding) gitUse(scope environmentImportScope) store.GitUse {
	return store.GitUse{Provider: b.Provider, ConnectionID: b.ConnectionID, Repository: b.Repository, Project: scope.Project, Environment: scope.Environment, Application: scope.Application}
}

func gitlabEndpointRepository(endpoint string) string {
	project, _, _ := strings.Cut(strings.TrimPrefix(endpoint, "/projects/"), "/")
	project, _, _ = strings.Cut(project, "?")
	repository, _ := url.PathUnescape(project)
	return repository
}

func gitInteractive(r *http.Request) bool {
	if !who(r).CanManageGit() {
		return false
	}
	if who(r).CredentialType == "browser" {
		return true
	}
	// A deliberately delegated management key may relay a Cloud browser session.
	// The gateway supplies its digest, so OAuth state cannot cross user sessions.
	actor, err := hex.DecodeString(r.Header.Get("X-Hakopod-Git-Session"))
	return who(r).CredentialType == "machine" && err == nil && len(actor) == 32
}
func gitSession(r *http.Request) string {
	if who(r).CredentialType == "machine" {
		return who(r).KeyID + ":" + r.Header.Get("X-Hakopod-Git-Session")
	}
	return who(r).KeyID
}

func (s *Server) gitWebhookURL(origin, id string) string {
	if s.Auth.GitWebhookPrefix != "" {
		return s.Auth.GitWebhookPrefix + "/git/" + id
	}
	return origin + "/api/v1/webhooks/git/" + id
}
