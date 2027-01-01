package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// ErrRepositoryApproval means that the caller may work in the project, but
// nobody with the Git permission connected this repository to it yet.
var ErrRepositoryApproval error = repositoryApprovalError{}

type repositoryApprovalError struct{}

func (repositoryApprovalError) Error() string {
	return "an installation administrator must connect or allow this repository for the project first"
}
func (repositoryApprovalError) Unwrap() error { return ErrForbidden }

// GitUse is one repository that a project uses through one Git connection.
type GitUse struct {
	Provider, ConnectionID, Repository string
	Project, Environment, Application  string
}

func (u GitUse) connection() string {
	if u.ConnectionID != "" {
		return u.ConnectionID
	}
	if u.Provider == "gitlab" {
		return "gitlab-default"
	}
	return "github-default"
}

// GitAccess is what a principal may do with a GitUse.
type GitAccess struct {
	// Approve: decide that the project uses the repository. It includes Write.
	Approve bool
	// Connect: name the repository in a source, build or import.
	Connect bool
	// Read: read the repository, and start or cancel a run of an installed build.
	Read bool
	// Write: change the repository, for example its build workflow.
	Write bool
}

// approvedRepositories are the repositories that project $1 may use in new sources
// and builds, each with the connection it was approved for. A source or build of
// someone who only used such an approval adds none, so taking back the allowed
// repository ends it.
const approvedRepositories = `(SELECT connection_id,repository FROM git_allowed_repositories WHERE project=$1
	UNION SELECT o.connection_id,lower(o.repository) FROM application_sources o JOIN applications a ON a.id=o.application_id WHERE a.project=$1 AND o.repository_approved_by<>''
	UNION SELECT connection_id,lower(config->>'repository') FROM build_configs WHERE project=$1 AND repository_approved_by<>'')`

// connectedRepository is true for the repository that application $5 is connected
// to. The application keeps reading it after the approval ends.
const connectedRepository = `EXISTS(SELECT 1 FROM application_sources o JOIN applications a ON a.id=o.application_id
	WHERE a.project=$1 AND a.environment=$4 AND a.name=$5 AND o.connection_id=c.id AND lower(o.repository)=$3)`

const gitAccessSetting = `COALESCE((SELECT value FROM installation_settings WHERE name='git_access'),'{}')`

type gitQuerier interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

// GitAccess is the one rule for Git credentials. Handlers ask it before they
// start, and every provider request asks it again with the principal it runs for.
//
// A connection of a project belongs to those who manage Git in that project. A
// connection of the installation belongs to its administrators: they can read
// and write every repository it reaches. A project may use the repositories that
// they connected to it or allowed for it. Its administrators may connect and
// write only while the installation setting lets them. An application always
// reads the repository that it is connected to.
//
// principal is nil for work that nobody started, such as an automatic
// deployment. It reads approved repositories and never writes.
func (s *Store) GitAccess(ctx context.Context, q gitQuerier, principal *Principal, use GitUse) (GitAccess, error) {
	var connectionProject, connectionEnvironment, provider string
	var approved, connected bool
	var setting json.RawMessage
	err := q.QueryRow(ctx, `SELECT c.project,c.environment,c.provider,
		EXISTS(SELECT 1 FROM `+approvedRepositories+` r WHERE r.connection_id=c.id AND r.repository=$3),`+connectedRepository+`,`+gitAccessSetting+`
		FROM git_connections c WHERE c.id=$2`, use.Project, use.connection(), strings.ToLower(use.Repository), use.Environment, use.Application).Scan(&connectionProject, &connectionEnvironment, &provider, &approved, &connected, &setting)
	if errors.Is(err, pgx.ErrNoRows) && principal != nil && !principal.IsAdmin() {
		// Do not tell which connections exist.
		return GitAccess{}, nil
	}
	if err != nil {
		return GitAccess{}, err
	}
	if provider != use.Provider && !(provider == "github" && use.Provider == "") {
		return GitAccess{}, fmt.Errorf("%w: Git connection belongs to another provider", ErrForbidden)
	}
	own := connectionProject != "" && connectionProject == use.Project && connectionEnvironment == use.Environment
	if principal == nil {
		return GitAccess{Read: approved || connected}, nil
	}
	p := *principal
	if p.IsAdmin() {
		return GitAccess{Approve: true, Connect: true, Read: true, Write: true}, nil
	}
	var v GitAccessSettings
	if err = json.Unmarshal(setting, &v); err != nil {
		return GitAccess{}, err
	}
	access := GitAccess{Approve: p.approvesGit(use, connectionProject, own, v.ProjectsMayConnect)}
	if !own && p.ownConnectionsOnly() {
		return GitAccess{}, nil
	}
	access.Write = access.Approve
	access.Read = access.Approve || (approved || connected) && (p.Allows("deployments:read", use.Project, use.Environment, use.Application) || p.Allows("deployments:write", use.Project, use.Environment, use.Application))
	// A key for one application cannot take over a repository that was connected
	// for another application of the project.
	access.Connect = access.Approve || approved && p.Allows("deployments:write", use.Project, use.Environment, "")
	return access, nil
}

// RepositoryApprover returns whom to record as the one who approved a repository for
// a project. Everybody who deploys there can read it from then on, also after the
// password of p was reset, so a session must have proven its second factor. Without
// that proof p can still use a repository that the project may use already, which
// records nobody and ends with the earlier approval. A migration grant passes,
// because planning the migration asked for the proof.
func (s *Store) RepositoryApprover(ctx context.Context, q rowQuerier, p Principal, use GitUse) (string, error) {
	if p.CredentialType == "integration" {
		return p.ID, nil
	}
	var approved bool
	err := q.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM `+approvedRepositories+` r WHERE r.connection_id=$2 AND r.repository=$3)`, use.Project, use.connection(), strings.ToLower(use.Repository)).Scan(&approved)
	if err != nil {
		return "", err
	}
	err = s.RequireProvenSession(ctx, q, p)
	if approved && (errors.Is(err, ErrFactorUnproven) || errors.Is(err, ErrUnauthorized)) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return p.ID, nil
}

func (p Principal) approvesGit(use GitUse, connectionProject string, own, projectsMayConnect bool) bool {
	// The grant of a platform migration carries the permission only when its
	// planner could approve every repository of the plan. Whether the planner
	// still can is decided here, at the time of the write.
	grant := p.CredentialType == "integration"
	if grant && !(contains(p.Permissions, "git:manage") && p.Allows("deployments:write", use.Project, use.Environment, use.Application) &&
		(p.administersProject(use.Project) || p.Allows("git:manage", use.Project, use.Environment, use.Application))) {
		return false
	}
	if own {
		return grant || p.CanManageGit() && p.Project == use.Project && p.Environment == use.Environment && p.Allows("deployments:write", use.Project, use.Environment, "")
	}
	if connectionProject != "" || p.RuntimeScoped || p.CredentialType == "machine" {
		return false
	}
	if grant {
		return p.Admin || projectsMayConnect
	}
	// The same person gets the same answer in a browser and in the CLI.
	return projectsMayConnect && p.Allows("deployments:write", use.Project, use.Environment, "") && (p.CanManageProject(use.Project) || p.canManageCLIWorkload(use.Project))
}

// ProjectConnection is a connection that a principal may use in a project.
type ProjectConnection struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Provider string `json:"provider"`
	// AnyRepository means that the principal may connect every repository that
	// the connection reaches. Repositories are the ones approved already.
	AnyRepository bool     `json:"any_repository"`
	Repositories  []string `json:"repositories"`
}

// ProjectConnections lists what GitAccess lets the principal connect.
func (s *Store) ProjectConnections(ctx context.Context, p Principal, project, environment string) ([]ProjectConnection, error) {
	out := []ProjectConnection{}
	if !p.Allows("deployments:write", project, environment, "") {
		return nil, ErrForbidden
	}
	rows, err := s.Pool.Query(ctx, `SELECT c.id,c.name,c.provider,c.project,c.environment,`+gitAccessSetting+`,
		COALESCE((SELECT array_agg(r.repository ORDER BY r.repository) FROM (SELECT repository FROM `+approvedRepositories+` a WHERE a.connection_id=c.id ORDER BY repository LIMIT 200) r),'{}')
		FROM git_connections c WHERE c.enabled AND (c.project='' OR c.project=$1) ORDER BY lower(c.name),c.id LIMIT 100`, project)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var v ProjectConnection
		var connectionProject, connectionEnvironment string
		var setting GitAccessSettings
		if err = rows.Scan(&v.ID, &v.Name, &v.Provider, &connectionProject, &connectionEnvironment, &setting, &v.Repositories); err != nil {
			return nil, err
		}
		own := connectionProject != "" && connectionEnvironment == environment
		if !own && p.ownConnectionsOnly() {
			continue
		}
		v.AnyRepository = p.IsAdmin() || p.approvesGit(GitUse{Project: project, Environment: environment}, connectionProject, own, setting.ProjectsMayConnect)
		if v.AnyRepository || len(v.Repositories) > 0 {
			out = append(out, v)
		}
	}
	return out, rows.Err()
}

// ownConnectionsOnly is true for keys that manage Git for one project and for
// Cloud workspaces. They never reach a connection outside that project, whatever
// was approved.
func (p Principal) ownConnectionsOnly() bool {
	return p.RuntimeScoped || p.CredentialType == "machine" && p.CanManageGit()
}

// GitAccessSettings is the installation setting for shared connections.
type GitAccessSettings struct {
	// ProjectsMayConnect lets project administrators connect every repository
	// that a connection of the installation reaches, and install builds in it.
	ProjectsMayConnect bool `json:"projects_may_connect"`
}

func (s *Store) GitAccessSettings(ctx context.Context) (GitAccessSettings, int64, error) {
	var v GitAccessSettings
	var raw json.RawMessage
	var revision int64
	err := s.Pool.QueryRow(ctx, "SELECT value,revision FROM installation_settings WHERE name='git_access'").Scan(&raw, &revision)
	if errors.Is(err, pgx.ErrNoRows) {
		return v, 0, nil
	}
	if err == nil {
		err = json.Unmarshal(raw, &v)
	}
	return v, revision, err
}

func (s *Store) PutGitAccessSettings(ctx context.Context, p Principal, v GitAccessSettings, expectedRevision int64) (int64, error) {
	if !p.IsAdmin() {
		return 0, ErrForbidden
	}
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	var revision int64
	if expectedRevision == 0 {
		err = tx.QueryRow(ctx, "INSERT INTO installation_settings(name,value) VALUES('git_access',$1) ON CONFLICT(name) DO NOTHING RETURNING revision", JSON(v)).Scan(&revision)
	} else {
		err = tx.QueryRow(ctx, "UPDATE installation_settings SET value=$1,revision=revision+1,updated_at=now() WHERE name='git_access' AND revision=$2 RETURNING revision", JSON(v), expectedRevision).Scan(&revision)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, fmt.Errorf("%w: the Git access setting changed; reload it and try again", ErrConflict)
	}
	if err != nil {
		return 0, err
	}
	if _, err = tx.Exec(ctx, "INSERT INTO audit_events(identity_id,key_id,action,resource,metadata) VALUES($1,$2,'settings.git_access','installation',$3)", p.ID, p.KeyID, JSON(v)); err != nil {
		return 0, err
	}
	return revision, tx.Commit(ctx)
}

// AllowedRepository lets one project use one repository through a connection of
// the installation.
type AllowedRepository struct {
	ID           string    `json:"id"`
	ConnectionID string    `json:"connection_id"`
	Provider     string    `json:"provider"`
	Repository   string    `json:"repository"`
	Project      string    `json:"project"`
	CreatedAt    time.Time `json:"created_at"`
}

const allowedRepositoryLimit = 500

func (s *Store) AllowedRepositories(ctx context.Context) ([]AllowedRepository, error) {
	rows, err := s.Pool.Query(ctx, "SELECT g.id,g.connection_id,c.provider,g.repository,g.project,g.created_at FROM git_allowed_repositories g JOIN git_connections c ON c.id=g.connection_id ORDER BY g.project,g.repository,g.id LIMIT $1", allowedRepositoryLimit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (AllowedRepository, error) {
		var v AllowedRepository
		err := row.Scan(&v.ID, &v.ConnectionID, &v.Provider, &v.Repository, &v.Project, &v.CreatedAt)
		return v, err
	})
}

func (s *Store) AllowRepository(ctx context.Context, p Principal, connectionID, repository, project string) (AllowedRepository, error) {
	if !p.IsAdmin() {
		return AllowedRepository{}, ErrForbidden
	}
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return AllowedRepository{}, err
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, "SELECT pg_advisory_xact_lock(724891024)"); err != nil {
		return AllowedRepository{}, err
	}
	v := AllowedRepository{ConnectionID: connectionID, Repository: strings.ToLower(repository), Project: project}
	var owner string
	var known bool
	var count int
	err = tx.QueryRow(ctx, "SELECT provider,project,EXISTS(SELECT 1 FROM projects WHERE name=$2),(SELECT count(*) FROM git_allowed_repositories) FROM git_connections WHERE id=$1", connectionID, project).Scan(&v.Provider, &owner, &known, &count)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && (owner != "" || !known) {
		return v, fmt.Errorf("%w: choose a project and a Git connection of the installation", ErrInput)
	}
	if err != nil {
		return v, err
	}
	if count >= allowedRepositoryLimit {
		return v, fmt.Errorf("%w: at most %d repositories can be allowed; remove one first", ErrConflict, allowedRepositoryLimit)
	}
	err = tx.QueryRow(ctx, "INSERT INTO git_allowed_repositories(id,connection_id,repository,project,created_by) VALUES($1,$2,$3,$4,$5) ON CONFLICT(project,connection_id,repository) DO UPDATE SET repository=EXCLUDED.repository RETURNING id,created_at", NewID(), connectionID, v.Repository, project, p.ID).Scan(&v.ID, &v.CreatedAt)
	if err != nil {
		return v, err
	}
	if _, err = tx.Exec(ctx, "INSERT INTO audit_events(identity_id,key_id,action,resource,metadata) VALUES($1,$2,'git.repository.allow',$3,$4)", p.ID, p.KeyID, v.ID, JSON(v)); err != nil {
		return v, err
	}
	return v, tx.Commit(ctx)
}

func (s *Store) DisallowRepository(ctx context.Context, p Principal, id string) error {
	if !p.IsAdmin() {
		return ErrForbidden
	}
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var repository, project string
	if err = tx.QueryRow(ctx, "DELETE FROM git_allowed_repositories WHERE id=$1 RETURNING repository,project", id).Scan(&repository, &project); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, "INSERT INTO audit_events(identity_id,key_id,action,resource,metadata) VALUES($1,$2,'git.repository.disallow',$3,$4)", p.ID, p.KeyID, id, JSON(map[string]string{"repository": repository, "project": project})); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// BuildToReview is a build that uses a connection of the installation and was
// installed, but not by one of its present administrators.
type BuildToReview struct {
	ID          string `json:"id"`
	Project     string `json:"project"`
	Environment string `json:"environment"`
	Name        string `json:"name"`
	Service     string `json:"service"`
	Repository  string `json:"repository"`
	// ApprovedBy is empty when Hakopod cannot tell.
	ApprovedBy string `json:"approved_by"`
	// Stopped is true when an upgrade ended the installation: pushes no longer
	// build. The other builds keep running.
	Stopped bool `json:"stopped"`
}

func (s *Store) BuildsToReview(ctx context.Context) ([]BuildToReview, error) {
	rows, err := s.Pool.Query(ctx, `SELECT b.id,b.project,b.environment,b.name,b.service,b.config->>'repository',COALESCE(i.name,''),b.approval_ended_at IS NOT NULL
		FROM build_configs b JOIN git_connections c ON c.id=b.connection_id LEFT JOIN identities i ON i.id=b.repository_approved_by
		WHERE c.project='' AND (b.approval_ended_at IS NOT NULL OR b.installed_revision>0 AND NOT COALESCE(i.admin AND NOT i.disabled,false))
		ORDER BY b.approval_ended_at IS NULL,b.project,b.environment,b.name,b.service LIMIT 200`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (BuildToReview, error) {
		var v BuildToReview
		err := row.Scan(&v.ID, &v.Project, &v.Environment, &v.Name, &v.Service, &v.Repository, &v.ApprovedBy, &v.Stopped)
		return v, err
	})
}
