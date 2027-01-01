package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/hakopod/hakopod/internal/backup"
	"github.com/hakopod/hakopod/internal/database"
	"github.com/hakopod/hakopod/internal/license"
	"github.com/hakopod/hakopod/internal/managedplatform"
	"github.com/hakopod/hakopod/internal/spec"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed *.sql
var migrations embed.FS

var ErrConflict = errors.New("revision or idempotency conflict")
var ErrUnauthorized = errors.New("credential is invalid, expired, revoked, or disabled")
var ErrForbidden = errors.New("credential does not allow this operation in the requested scope")

// DeploymentAdmission runs inside revision acceptance, before resource locks.
// Embeddings may lock their authorization rows in the supplied transaction.
type DeploymentAdmission func(context.Context, pgx.Tx, Principal, string, string, string) error

type Store struct {
	VitessBackupApprovals []backup.VitessBackupApproval
	StorageBudgetTx       func(context.Context, pgx.Tx, string, string) (int64, error)
	// Trusted Cloud embedding policy. A managed installation without it fails closed.
	ActionsAccess                   func(context.Context, string, string) error
	AuthorizeRetainedCleanup        func(context.Context, Principal, string, string) error
	DeviceScopes                    func(context.Context, Principal) ([]DeviceScope, error)
	StorageBudget                   func(context.Context, string, string) (int64, error)
	AuthorizeBackup                 func(context.Context, string, string, string) error
	AdmitDeployment                 DeploymentAdmission
	RequireDatabaseAdmission        bool
	AdmitDatabase                   DeploymentAdmission
	RequireManagedPlatformAdmission bool
	AdmitManagedPlatform            DeploymentAdmission
	ComputeBudget                   func(context.Context, pgx.Tx, string, string) (int64, error)
	DatabaseCapacityBudget          func(context.Context, pgx.Tx, string, string) (database.Capacity, error)
	ManagedPlatformCapacityBudget   func(context.Context, pgx.Tx, string, string) (managedplatform.CapacityPolicy, error)
	ManagedCapacityPool             func(context.Context, pgx.Tx, string, string) (string, error)
	ValidateManagedPlatformCapacity func(context.Context, string, string, managedplatform.CapacityPolicy) error
	ExternalFactorPolicy            func(context.Context, pgx.Tx, string) (bool, error)

	// ApplicationLimit is a trusted embedding policy, checked under the environment lock.
	ApplicationLimit func(context.Context, string, string) (int, error)
	Pool             *pgxpool.Pool
	ShowcaseEnabled  bool
	ManagedCloud     bool
	checkInKey       checkInKey
	ProtectedDomains []string
	// Read-only runtime checks run for every acceptance path, including source
	// sync and rollback. Reconciliation repeats checks before changing workloads.
	ValidateDeployment func(context.Context, Application, spec.Application) error
	// ModelKeySecret seals gateway keys; set once at startup.
	ModelKeySecret []byte
	// Trusted embedding/test configuration; never supplied by a request.
	LicenseVerifier *license.Verifier
}

func Open(ctx context.Context, url string) (*Store, error) {
	c, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, err
	}
	c.MaxConns = 10
	c.MinConns = 0
	c.MaxConnIdleTime = 2 * time.Minute
	c.MaxConnLifetime = 30 * time.Minute
	c.ConnConfig.RuntimeParams["statement_timeout"] = "15000"
	p, err := pgxpool.NewWithConfig(ctx, c)
	if err != nil {
		return nil, err
	}
	if err = p.Ping(ctx); err != nil {
		p.Close()
		return nil, err
	}
	return &Store{Pool: p, LicenseVerifier: license.ReleaseVerifier()}, nil
}
func (s *Store) Close() { s.Pool.Close() }
func (s *Store) Migrate(ctx context.Context) error {
	entries, err := migrations.ReadDir(".")
	if err != nil {
		return err
	}
	if err = validateMigrationVersions(entries); err != nil {
		return err
	}
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, "SELECT pg_advisory_xact_lock(793044211)"); err != nil {
		return err
	}
	var exists bool
	err = tx.QueryRow(ctx, "SELECT to_regclass('public.schema_migrations') IS NOT NULL").Scan(&exists)
	if err != nil {
		return err
	}
	if !exists {
		if _, err = tx.Exec(ctx, "CREATE TABLE schema_migrations(version integer PRIMARY KEY, applied_at timestamptz NOT NULL DEFAULT now())"); err != nil {
			return err
		}
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".sql") {
			continue
		}
		version, err := strconv.Atoi(strings.SplitN(entry.Name(), "_", 2)[0])
		if err != nil {
			return fmt.Errorf("invalid migration filename %s", entry.Name())
		}
		var applied bool
		if err = tx.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=$1)", version).Scan(&applied); err != nil {
			return err
		}
		if applied {
			continue
		}
		body, err := migrations.ReadFile(entry.Name())
		if err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, string(body)); err != nil {
			return fmt.Errorf("migration %d: %w", version, err)
		}
		if _, err = tx.Exec(ctx, "INSERT INTO schema_migrations(version) VALUES($1) ON CONFLICT DO NOTHING", version); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}
func NewID() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}
func JSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

type Principal struct {
	CanManageDatabaseBackups bool             `json:"can_manage_backups"`
	MFAVerified              bool             `json:"mfa_verified"`
	MFARequired              bool             `json:"mfa_required"`
	RuntimeScoped            bool             `json:"-"`
	CanManageGitConnections  bool             `json:"can_manage_git"`
	CanManageApplications    bool             `json:"can_manage_applications"`
	ID                       string           `json:"id"`
	Name                     string           `json:"name"`
	Admin                    bool             `json:"admin"`
	Owner                    bool             `json:"owner"`
	Email                    string           `json:"email,omitempty"`
	CredentialType           string           `json:"credential_type"`
	ProjectRoles             []ProjectRole    `json:"project_roles,omitempty"`
	AvatarStyle              string           `json:"avatar_style,omitempty"`
	AvatarSeed               string           `json:"avatar_seed,omitempty"`
	AvatarURL                string           `json:"avatar_url,omitempty"`
	ProfileRevision          int64            `json:"profile_revision"`
	HostPermissions          []HostPermission `json:"host_permissions"`
	KeyID                    string           `json:"-"`
	Project                  string           `json:"project"`
	Environment              string           `json:"environment"`
	Application              string           `json:"application,omitempty"`
	Permissions              []string         `json:"permissions"`
	IdentityProject          string           `json:"-"`
	IdentityEnvironment      string           `json:"-"`
	IdentityPermissions      []string         `json:"-"`
}

func contains(xs []string, s string) bool {
	for _, x := range xs {
		if x == s {
			return true
		}
	}
	return false
}
func (p Principal) Allows(permission, project, environment, application string) bool {
	if p.MFARequired {
		return false
	}
	if p.Project != "" && p.Project != project {
		return false
	}
	if p.Environment != "" && p.Environment != environment {
		return false
	}
	if p.Application != "" && p.Application != application {
		return false
	}
	if p.IdentityProject != "" && p.IdentityProject != project {
		return false
	}
	if p.IdentityEnvironment != "" && p.IdentityEnvironment != environment {
		return false
	}
	keyOK := contains(p.Permissions, permission) || contains(p.Permissions, "admin")
	identityOK := p.Admin || contains(p.IdentityPermissions, permission)
	if p.Email != "" && !p.Admin {
		identityOK = false
		for _, role := range p.ProjectRoles {
			management := p.CredentialType == "machine" && role.Role == "admin" && contains([]string{"networks:write", "git:manage", "applications:manage"}, permission)
			if role.Project == project && (contains(role.permissions(), permission) || management) {
				identityOK = true
				break
			}
		}
	}
	return keyOK && identityOK
}
func (p Principal) IsAdmin() bool {
	return !p.MFARequired && p.Admin && contains(p.Permissions, "admin") && p.Project == "" && p.Environment == "" && p.Application == "" && p.IdentityProject == "" && p.IdentityEnvironment == ""
}

// Installation agents require the administrator's authority and an explicit grant.
// Project credentials and pending MFA sessions cannot use this permission.
func (p Principal) CanUseInstallationAgentAdministration() bool {
	return p.IsAdmin() && contains(p.Permissions, "agent:admin") && (p.CredentialType == "machine" || p.CredentialType == "cli")
}

type Key struct {
	ID           string     `json:"id"`
	IdentityID   string     `json:"identity_id"`
	Name         string     `json:"name"`
	Prefix       string     `json:"prefix"`
	Project      string     `json:"project"`
	Environment  string     `json:"environment"`
	Application  string     `json:"application,omitempty"`
	Permissions  []string   `json:"permissions"`
	ExpiresAt    *time.Time `json:"expires_at"`
	NeverExpires bool       `json:"never_expires"`
	RevokedAt    *time.Time `json:"revoked_at"`
	LastUsedAt   *time.Time `json:"last_used_at"`
	CreatedAt    time.Time  `json:"created_at"`
}
type KeyInput struct {
	Name        string    `json:"name"`
	Project     string    `json:"project"`
	Environment string    `json:"environment"`
	Application string    `json:"application"`
	Permissions []string  `json:"permissions"`
	ExpiresAt   time.Time `json:"expires_at"`
	// NeverExpires is for long-lived integrations such as CI. Only a
	// self-hosted administrator in a browser session may set it.
	NeverExpires bool `json:"never_expires,omitempty"`
}
type BoundKeyInput struct {
	Name         string     `json:"name"`
	Project      string     `json:"project"`
	Environment  string     `json:"environment"`
	Application  string     `json:"application"`
	Permissions  []string   `json:"permissions"`
	ExpiresAt    *time.Time `json:"expires_at"`
	NeverExpires bool       `json:"never_expires"`
}

// administers reports whether a key covers the installation, administers a
// project or changes its Git connections. Such a key outlives a password reset
// of whoever issued it.
func (in KeyInput) administers() bool {
	return in.Project == "" || contains(in.Permissions, "admin") || contains(in.Permissions, "git:manage")
}

func validKeyInput(in KeyInput, allowNeverExpires bool) error {
	if in.NeverExpires {
		if !allowNeverExpires {
			return errors.New("never_expires needs a self-hosted administrator in a browser session")
		}
		if !in.ExpiresAt.IsZero() {
			return errors.New("expires_at must be omitted when never_expires is true")
		}
	} else if in.ExpiresAt.Before(time.Now().Add(time.Minute)) || in.ExpiresAt.After(time.Now().Add(90*24*time.Hour)) {
		return errors.New("expires_at must be between one minute and 90 days from now")
	}
	return validKeyFields(in.Name, in.Project, in.Environment, in.Application, in.Permissions)
}

func validBoundKeyInput(in BoundKeyInput, allowNeverExpires bool) error {
	if in.NeverExpires {
		if !allowNeverExpires {
			return errors.New("never_expires is only available to the trusted Cloud automation issuer")
		}
		if in.ExpiresAt != nil {
			return errors.New("expires_at must be omitted when never_expires is true")
		}
	} else if in.ExpiresAt == nil || in.ExpiresAt.Before(time.Now().Add(time.Minute)) || in.ExpiresAt.After(time.Now().Add(90*24*time.Hour)) {
		return errors.New("expires_at must be between one minute and 90 days from now")
	}
	return validKeyFields(in.Name, in.Project, in.Environment, in.Application, in.Permissions)
}

func validKeyFields(name, project, environment, application string, permissions []string) error {
	if len(name) < 1 || len(name) > 100 {
		return errors.New("name must contain 1–100 characters")
	}
	if len(permissions) == 0 {
		return errors.New("at least one permission is required")
	}
	for _, v := range permissions {
		if !contains([]string{"admin", "deployments:read", "deployments:write", "logs:read", "jobs:invoke", "jobs:read", "jobs:cancel", "jobs:logs", "sessions:create", "sessions:read", "sessions:call", "sessions:delete", "networks:write", "git:manage", "applications:manage", "slack:relay", "pods:exec", "kubernetes:patch", "hostnames:manage", "databases:query", "databases:write-query", "agent:admin", "agent:credentials", "nodes:terminal"}, v) {
			return fmt.Errorf("unsupported permission %q", v)
		}
	}
	if contains(permissions, "nodes:terminal") && (project != "" || environment != "" || application != "") {
		return errors.New("nodes:terminal requires installation scope")
	}
	if contains(permissions, "agent:admin") && (!contains(permissions, "admin") || project != "" || environment != "" || application != "") {
		return errors.New("agent:admin requires admin and an installation scope without project, environment or application restrictions")
	}
	hostOnly := len(permissions) == 1 && contains(permissions, "nodes:terminal")
	if !contains(permissions, "admin") && !hostOnly && (project == "" || environment == "") {
		return errors.New("machine keys require explicit project and environment")
	}
	if (contains(permissions, "pods:exec") || contains(permissions, "databases:query") || contains(permissions, "databases:write-query")) && (project == "" || environment == "") {
		return errors.New("command and query keys require an explicit project and environment")
	}
	if (contains(permissions, "databases:query") || contains(permissions, "databases:write-query")) && application != "" {
		return errors.New("database query keys cannot have an application restriction")
	}
	if contains(permissions, "databases:write-query") && !contains(permissions, "databases:query") {
		return errors.New("databases:write-query requires databases:query")
	}
	if (contains(permissions, "networks:write") || contains(permissions, "git:manage") || contains(permissions, "applications:manage") || contains(permissions, "slack:relay")) && (project == "" || environment == "" || application != "") {
		return errors.New("scoped management keys require a project and environment without an application restriction")
	}
	return nil
}
func makeKey() (id, raw string, digest []byte) {
	id = NewID()
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	raw = "hp_" + id + "_" + hex.EncodeToString(b)
	sum := sha256.Sum256([]byte(raw))
	return id, raw, sum[:]
}
func (s *Store) Bootstrap(ctx context.Context, name string) (string, error) {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, "SELECT pg_advisory_xact_lock(793044212)"); err != nil {
		return "", err
	}
	var n int
	if err = tx.QueryRow(ctx, "SELECT count(*) FROM identities").Scan(&n); err != nil {
		return "", err
	}
	if n != 0 {
		return "", errors.New("administrator already exists; bootstrap is disabled")
	}
	ident := NewID()
	id, raw, digest := makeKey()
	if _, err = tx.Exec(ctx, "INSERT INTO identities(id,name,admin) VALUES($1,$2,true)", ident, name); err != nil {
		return "", err
	}
	if _, err = tx.Exec(ctx, "INSERT INTO api_keys(id,identity_id,name,digest,prefix,permissions,expires_at) VALUES($1,$2,'bootstrap',$3,$4,ARRAY['admin'],now()+interval '7 days')", id, ident, digest, "hp_"+id[:8]); err != nil {
		return "", err
	}
	if _, err = tx.Exec(ctx, "INSERT INTO projects(name) VALUES('demo'); INSERT INTO environments(project,name) VALUES('demo','development')"); err != nil {
		return "", err
	}
	if err = tx.Commit(ctx); err != nil {
		return "", err
	}
	return raw, nil
}

// rowQuerier is the pool or a transaction. A caller that holds a transaction
// passes it, because waiting for a second connection can block forever when
// every connection is held that way.
type rowQuerier interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
	QueryRow(context.Context, string, ...any) pgx.Row
}

func (s *Store) principal(ctx context.Context, q rowQuerier, keyID string) (Principal, []byte, error) {
	var p Principal
	var digest []byte
	err := q.QueryRow(ctx, `SELECT i.id,i.name,i.admin,k.id,k.project,k.environment,k.application,k.permissions,i.project,i.environment,i.permissions,k.digest,COALESCE(i.email,''),i.owner,k.kind,i.avatar_style,i.avatar_seed,i.profile_revision,(k.mfa_verified AND (i.totp_secret IS NOT NULL OR EXISTS(SELECT 1 FROM passkeys WHERE identity_id=i.id))) FROM api_keys k JOIN identities i ON i.id=k.identity_id WHERE k.id=$1 AND k.revoked_at IS NULL AND (k.expires_at>now() OR (k.never_expires AND k.kind='machine' AND (k.admin_never_expires OR EXISTS(SELECT 1 FROM automation_key_scopes s WHERE s.key_id=k.id)))) AND NOT i.disabled`, keyID).Scan(&p.ID, &p.Name, &p.Admin, &p.KeyID, &p.Project, &p.Environment, &p.Application, &p.Permissions, &p.IdentityProject, &p.IdentityEnvironment, &p.IdentityPermissions, &digest, &p.Email, &p.Owner, &p.CredentialType, &p.AvatarStyle, &p.AvatarSeed, &p.ProfileRevision, &p.MFAVerified)
	if errors.Is(err, pgx.ErrNoRows) {
		return p, nil, ErrUnauthorized
	}
	if err == nil && p.Email != "" {
		p.ProjectRoles, err = s.projectRoles(ctx, q, p.ID)
	}
	if err == nil && p.IsHuman() {
		p.AvatarURL = AvatarURL(p.AvatarStyle, p.AvatarSeed, p.ID)
	}
	if err == nil && p.Email != "" && (p.CredentialType == "browser" || p.CredentialType == "cli" || p.CredentialType == "machine") {
		p.HostPermissions, err = hostPermissions(ctx, q, p.ID)
	}
	if err == nil && p.IsHuman() {
		var required bool
		required, err = mfaRequired(ctx, q)
		p.MFARequired = required && !p.MFAVerified
	}
	return p, digest, err
}
func (s *Store) Authenticate(ctx context.Context, raw string) (Principal, error) {
	parts := strings.Split(raw, "_")
	if len(parts) != 3 || (parts[0] != "hp" && parts[0] != "hs") || len(parts[1]) != 32 || len(parts[2]) != 64 {
		return Principal{}, ErrUnauthorized
	}
	p, digest, err := s.principal(ctx, s.Pool, parts[1])
	if err != nil {
		return p, err
	}
	if (parts[0] == "hp") != (p.CredentialType == "machine") {
		return Principal{}, ErrUnauthorized
	}
	if p.CredentialType == "integration" {
		return Principal{}, ErrUnauthorized
	}
	sum := sha256.Sum256([]byte(raw))
	if subtle.ConstantTimeCompare(sum[:], digest) != 1 {
		return Principal{}, ErrUnauthorized
	}
	_, err = s.Pool.Exec(ctx, "UPDATE api_keys SET last_used_at=now() WHERE id=$1 AND (last_used_at IS NULL OR last_used_at<now()-interval '1 minute')", p.KeyID)
	return p, err
}
func (s *Store) Reauthorize(ctx context.Context, keyID, project, environment, app string) error {
	p, _, err := s.principal(ctx, s.Pool, keyID)
	if err != nil {
		return err
	}
	if !p.Allows("deployments:write", project, environment, app) {
		return ErrForbidden
	}
	return nil
}
func (s *Store) KeyPrincipal(ctx context.Context, keyID string) (Principal, error) {
	p, _, err := s.principal(ctx, s.Pool, keyID)
	return p, err
}
func (s *Store) CreateKey(ctx context.Context, p Principal, in KeyInput) (Key, string, error) {
	if !p.IsAdmin() {
		return Key{}, "", ErrForbidden
	}
	if err := validKeyInput(in, s.allowNeverExpiringKey(p)); err != nil {
		return Key{}, "", err
	}
	if in.Project != "" {
		var exists bool
		if err := s.Pool.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM environments WHERE project=$1 AND name=$2)", in.Project, in.Environment).Scan(&exists); err != nil {
			return Key{}, "", err
		}
		if !exists {
			return Key{}, "", errors.New("project/environment does not exist")
		}
	}
	id, raw, digest := makeKey()
	var expires *time.Time
	if !in.NeverExpires {
		at := in.ExpiresAt.UTC()
		expires = &at
	}
	k := Key{ID: id, IdentityID: p.ID, Name: in.Name, Prefix: "hp_" + id[:8], Project: in.Project, Environment: in.Environment, Application: in.Application, Permissions: in.Permissions, ExpiresAt: expires, NeverExpires: in.NeverExpires, CreatedAt: time.Now().UTC()}
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return k, "", err
	}
	defer tx.Rollback(ctx)
	if in.administers() {
		if err = s.RequireProvenSession(ctx, tx, p); err != nil {
			return Key{}, "", err
		}
	}
	_, err = tx.Exec(ctx, "INSERT INTO api_keys(id,identity_id,name,digest,prefix,project,environment,application,permissions,expires_at,never_expires,admin_never_expires) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$11)", id, p.ID, in.Name, digest, k.Prefix, in.Project, in.Environment, in.Application, in.Permissions, expires, in.NeverExpires)
	if err != nil {
		return k, "", err
	}
	_, err = tx.Exec(ctx, "INSERT INTO audit_events(identity_id,key_id,action,resource,metadata) VALUES($1,$2,'key.create',$3,$4)", p.ID, p.KeyID, id, JSON(map[string]any{"never_expires": in.NeverExpires}))
	if err != nil {
		return k, "", err
	}
	err = tx.Commit(ctx)
	return k, raw, err
}
func (s *Store) Keys(ctx context.Context) ([]Key, error) {
	rows, err := s.Pool.Query(ctx, "SELECT id,identity_id,name,prefix,project,environment,application,permissions,expires_at,never_expires,revoked_at,last_used_at,created_at FROM api_keys WHERE kind='machine' ORDER BY created_at DESC LIMIT 100")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Key{}
	for rows.Next() {
		var k Key
		if err = rows.Scan(&k.ID, &k.IdentityID, &k.Name, &k.Prefix, &k.Project, &k.Environment, &k.Application, &k.Permissions, &k.ExpiresAt, &k.NeverExpires, &k.RevokedAt, &k.LastUsedAt, &k.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, k)
	}
	return out, rows.Err()
}

type Application struct {
	DisplayName         string              `json:"display_name"`
	ServiceDisplayNames map[string]string   `json:"service_display_names"`
	MetadataRevision    int64               `json:"metadata_revision"`
	ID                  string              `json:"id"`
	Name                string              `json:"name"`
	Project             string              `json:"project"`
	Environment         string              `json:"environment"`
	Revision            int64               `json:"revision"`
	Status              string              `json:"status"`
	Spec                spec.Application    `json:"spec"`
	Observed            json.RawMessage     `json:"observed"`
	CreatedAt           time.Time           `json:"created_at"`
	UpdatedAt           time.Time           `json:"updated_at"`
	Deployments         []DeploymentSummary `json:"deployments,omitempty"`
}

// DeploymentSummary keeps immutable configuration bodies off history lists.
// Full specifications remain available on the explicit deployment detail API.
type DeploymentSummary struct {
	ID              string          `json:"id"`
	ApplicationID   string          `json:"application_id"`
	IdentityID      string          `json:"identity_id"`
	Revision        int64           `json:"revision"`
	Status          string          `json:"status"`
	Result          json.RawMessage `json:"result"`
	Error           string          `json:"error"`
	CancelRequested bool            `json:"cancel_requested"`
	CreatedAt       time.Time       `json:"created_at"`
	StartedAt       *time.Time      `json:"started_at"`
	FinishedAt      *time.Time      `json:"finished_at"`
}
type Deployment struct {
	VolumeCleanup    *VolumeCleanup         `json:"volume_cleanup,omitempty"`
	Provenance       map[string]SourceBuild `json:"provenance,omitempty"`
	RecoveryState    string                 `json:"recovery_state,omitempty"`
	RecoveryRevision int64                  `json:"recovery_revision,omitempty"`
	RecoverySpec     *spec.Application      `json:"recovery_spec,omitempty"`
	RecoveryError    string                 `json:"recovery_error,omitempty"`
	ID               string                 `json:"id"`
	ApplicationID    string                 `json:"application_id"`
	IdentityID       string                 `json:"identity_id"`
	KeyID            string                 `json:"-"`
	Revision         int64                  `json:"revision"`
	Status           string                 `json:"status"`
	Spec             spec.Application       `json:"spec"`
	ResolvedSpec     *spec.Application      `json:"resolved_spec"`
	Result           json.RawMessage        `json:"result"`
	Error            string                 `json:"error"`
	CancelRequested  bool                   `json:"cancel_requested"`
	CreatedAt        time.Time              `json:"created_at"`
	StartedAt        *time.Time             `json:"started_at"`
	FinishedAt       *time.Time             `json:"finished_at"`
	Events           []Event                `json:"events"`
	ResumeGeneration int                    `json:"resume_generation"`
	ResumeServices   []string               `json:"resume_services"`
	ResumeIdentityID string                 `json:"-"`
	ResumeKeyID      string                 `json:"-"`
}
type Event struct {
	ID      int64     `json:"id"`
	Time    time.Time `json:"time"`
	Type    string    `json:"type"`
	Message string    `json:"message"`
	Service string    `json:"service"`
}

const appCols = "id,name,project,environment,revision,status,spec,observed,created_at,updated_at,display_name,service_display_names,metadata_revision"
const depCols = "recovery_state,recovery_revision,recovery_spec,recovery_error,id,application_id,identity_id,key_id,revision,status,spec,resolved_spec,result,error,cancel_requested,created_at,started_at,finished_at,provenance,resume_generation,resume_services,resume_identity_id,resume_key_id"

type scanner interface{ Scan(...any) error }

func scanApp(r scanner) (Application, error) {
	var a Application
	err := r.Scan(&a.ID, &a.Name, &a.Project, &a.Environment, &a.Revision, &a.Status, &a.Spec, &a.Observed, &a.CreatedAt, &a.UpdatedAt, &a.DisplayName, &a.ServiceDisplayNames, &a.MetadataRevision)
	return a, err
}
func scanDep(r scanner) (Deployment, error) {
	var d Deployment
	err := r.Scan(&d.RecoveryState, &d.RecoveryRevision, &d.RecoverySpec, &d.RecoveryError, &d.ID, &d.ApplicationID, &d.IdentityID, &d.KeyID, &d.Revision, &d.Status, &d.Spec, &d.ResolvedSpec, &d.Result, &d.Error, &d.CancelRequested, &d.CreatedAt, &d.StartedAt, &d.FinishedAt, &d.Provenance, &d.ResumeGeneration, &d.ResumeServices, &d.ResumeIdentityID, &d.ResumeKeyID)
	d.Events = []Event{}
	return d, err
}
func (s *Store) Application(ctx context.Context, id string) (Application, error) {
	return scanApp(s.Pool.QueryRow(ctx, "SELECT "+appCols+" FROM applications WHERE id=$1", id))
}
func (s *Store) FindApplication(ctx context.Context, project, env, name string) (Application, error) {
	return scanApp(s.Pool.QueryRow(ctx, "SELECT "+appCols+" FROM applications WHERE project=$1 AND environment=$2 AND name=$3", project, env, name))
}

// ApplicationPage bounds both row count and configuration bytes retained for a
// response. The one-row lookahead determines whether a continuation is needed;
// keyset pagination does not grow slower or allocate larger offsets over time.
func (s *Store) ApplicationPage(ctx context.Context, project, env, cursor string) ([]Application, string, error) {
	const maxItems = 25
	const byteBudget = 512 << 10
	rows, err := s.Pool.Query(ctx, "SELECT "+appCols+" FROM applications WHERE project=$1 AND environment=$2 AND id>$3 ORDER BY id LIMIT 26", project, env, cursor)
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()
	items := make([]Application, 0, maxItems)
	var used int64
	for rows.Next() {
		app, err := scanApp(rows)
		if err != nil {
			return nil, "", err
		}
		// Measure the actual Go JSON representation: PostgreSQL jsonb text can
		// be much smaller when the HTTP encoder escapes HTML characters.
		size := int64(len(JSON(app.Spec)) + len(JSON(app.Observed)))
		if len(items) == maxItems || (len(items) > 0 && used+size > byteBudget) {
			return items, items[len(items)-1].ID, nil
		}
		items = append(items, app)
		used += size
	}
	if err := rows.Err(); err != nil {
		return nil, "", err
	}
	return items, "", nil
}
func (s *Store) Deployment(ctx context.Context, id string) (Deployment, error) {
	return scanDep(s.Pool.QueryRow(ctx, "SELECT "+depCols+" FROM deployments WHERE id=$1", id))
}
func (s *Store) History(ctx context.Context, app string) ([]DeploymentSummary, error) {
	rows, err := s.Pool.Query(ctx, "SELECT id,application_id,identity_id,revision,status,result,error,cancel_requested,created_at,started_at,finished_at FROM deployments WHERE application_id=$1 ORDER BY revision DESC LIMIT 30", app)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []DeploymentSummary{}
	for rows.Next() {
		var d DeploymentSummary
		if err := rows.Scan(&d.ID, &d.ApplicationID, &d.IdentityID, &d.Revision, &d.Status, &d.Result, &d.Error, &d.CancelRequested, &d.CreatedAt, &d.StartedAt, &d.FinishedAt); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}
func (s *Store) Events(ctx context.Context, id string) ([]Event, error) {
	rows, err := s.Pool.Query(ctx, "SELECT id,time,type,message,service FROM (SELECT id,time,type,message,service FROM deployment_events WHERE deployment_id=$1 ORDER BY id DESC LIMIT 200) e ORDER BY id", id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Event{}
	for rows.Next() {
		var e Event
		if err = rows.Scan(&e.ID, &e.Time, &e.Type, &e.Message, &e.Service); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}
func (s *Store) Event(ctx context.Context, id, typ, message, service string) error {
	if len(message) > 2048 {
		message = message[:2048]
	}
	_, err := s.Pool.Exec(ctx, "INSERT INTO deployment_events(deployment_id,type,message,service) VALUES($1,$2,$3,$4)", id, typ, message, service)
	return err
}

// allowNeverExpiringKey keeps keys without an expiry to self-hosted
// administrators acting in a browser, never an automation credential.
func (s *Store) allowNeverExpiringKey(p Principal) bool {
	return !s.ManagedCloud && p.IsAdmin() && p.IsHuman() && p.CredentialType == "browser"
}
