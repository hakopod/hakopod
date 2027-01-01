package store

import (
	"context"
	"errors"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

// before122 returns a database at the version-121 boundary, with people, keys and
// a way to run a statement. db.Migrate runs the embedded migration again.
func before122(t *testing.T) (*Store, func(string, ...any)) {
	t.Helper()
	db := isolatedDatabase(t)
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.Pool.Exec(context.Background(), query, args...); err != nil {
			t.Fatal(query, err)
		}
	}
	exec("DROP TABLE git_allowed_repositories")
	exec("ALTER TABLE build_configs DROP COLUMN repository_approved_by,DROP COLUMN approval_ended_at,DROP COLUMN ignored_push_at,DROP COLUMN ignored_push_commit")
	exec("ALTER TABLE application_sources DROP COLUMN repository_approved_by")
	exec("DELETE FROM schema_migrations WHERE version=122")
	exec("INSERT INTO projects(name) VALUES('demo') ON CONFLICT DO NOTHING")
	exec("INSERT INTO environments(project,name) VALUES('demo','development') ON CONFLICT DO NOTHING")
	exec("INSERT INTO identities(id,name,admin) VALUES('admin','Admin',true),('dev','Developer',false)")
	exec("INSERT INTO git_connections(id,name,provider,auth_kind,credentials,project,environment) VALUES('own','own','github','token','\\x00','demo','development')")
	for id, key := range map[string]struct{ identity, kind, permissions string }{
		"admin-browser": {"admin", "browser", "{}"}, "dev-browser": {"dev", "browser", "{}"}, "admin-machine": {"admin", "machine", "{admin}"}, "deploy-key": {"admin", "machine", "{deployments:write}"},
	} {
		exec("INSERT INTO api_keys(id,identity_id,name,digest,prefix,permissions,kind,expires_at) VALUES($1,$2,$1,$3,'p',$4::text[],$5,now()+interval '1 day')", id, key.identity, []byte(id), key.permissions, key.kind)
	}
	return db, exec
}

// The audit log is never emptied and has no index for this, and a migration that
// runs into the statement timeout keeps the server from starting. Set
// HAKOPOD_TEST_AUDIT_ROWS to measure a large installation.
func TestMigration122ReadsTheAuditLogOnce(t *testing.T) {
	db, exec := before122(t)
	ctx := context.Background()
	rows, _ := strconv.Atoi(os.Getenv("HAKOPOD_TEST_AUDIT_ROWS"))
	rows = max(rows, 20000)
	exec("ALTER TABLE audit_events DISABLE TRIGGER USER")
	for from := 0; from < rows; from += 250000 {
		exec("INSERT INTO audit_events(identity_id,key_id,action,resource,time,metadata) SELECT 'admin','admin-browser',CASE n%10 WHEN 0 THEN 'source.configure' ELSE 'deployment.create' END,md5(n::text),now()-n*interval '1 second',jsonb_build_object('revision',n,'note',md5(n::text)) FROM generate_series($1::int,$2::int) n", from+1, min(from+250000, rows))
	}
	exec("INSERT INTO build_configs(id,project,environment,name,service,config,created_by,grant_id,revision,installed_revision,installed_commit) SELECT 'b'||n,'demo','development','b'||n,'web',jsonb_build_object('provider','github','repository','acme/b'||n),'admin','admin-browser',1,1,'abc' FROM generate_series(1,1000) n")
	// A third came through a migration, half of those by a developer. Another
	// third was installed by hand, more than once.
	exec("INSERT INTO platform_migrations(id,identity_id,project,environment,application_name,provider,source_project_id,proposal,steps,expires_at,status,created_at) SELECT 'm'||n,CASE n%2 WHEN 0 THEN 'dev' ELSE 'admin' END,'demo','development','b'||n,'vercel','p','{}',jsonb_build_array(jsonb_build_object('name','secrets','message',repeat('x',20000)),jsonb_build_object('name','builds','items',jsonb_build_array(jsonb_build_object('ref','b'||n)))),now(),'succeeded',now()-interval '1 hour' FROM generate_series(1,333) n")
	exec("INSERT INTO audit_events(identity_id,key_id,action,resource,time) SELECT CASE n%2 WHEN 0 THEN 'dev' ELSE 'admin' END,CASE n%2 WHEN 0 THEN 'dev-browser' ELSE 'admin-browser' END,'migration.plan','m'||n,now()-interval '1 hour' FROM generate_series(1,333) n")
	exec("INSERT INTO audit_events(identity_id,key_id,action,resource,time) SELECT 'admin','admin-browser','build.workflow.install','b'||(334+n%333),now()-n*interval '1 minute' FROM generate_series(1,3330) n")
	exec("ALTER TABLE audit_events ENABLE TRIGGER USER")

	body, err := migrations.ReadFile("122_git_access.sql")
	if err != nil {
		t.Fatal(err)
	}
	columns, update, found := strings.Cut(string(body), "\nWITH events AS")
	update, _, _ = strings.Cut(update, "\nSET LOCAL")
	if !found {
		t.Fatal("the statement that reads the audit log is missing")
	}
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, columns); err != nil {
		t.Fatal(err)
	}
	var plan string
	if err = tx.QueryRow(ctx, "EXPLAIN (ANALYZE,FORMAT JSON) WITH events AS"+update).Scan(&plan); err != nil {
		t.Fatal(err)
	}
	scans := regexp.MustCompile(`(?s)"Relation Name": "audit_events".*?"Actual Loops": (\d+)`).FindAllStringSubmatch(plan, -1)
	if len(scans) != 1 || scans[0][1] != "1" {
		t.Errorf("the audit log is read more than once: %v", scans)
	}
	_ = tx.Rollback(ctx)

	start := time.Now()
	if err = db.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	t.Logf("migration 122 took %s for 1,000 builds and %d audit rows", time.Since(start).Round(time.Millisecond), rows)
	var ended, approved, unknown int
	if err = db.Pool.QueryRow(ctx, "SELECT count(*) FILTER (WHERE approval_ended_at IS NOT NULL AND installed_revision=0),count(*) FILTER (WHERE repository_approved_by='admin'),count(*) FILTER (WHERE repository_approved_by='unknown') FROM build_configs").Scan(&ended, &approved, &unknown); err != nil {
		t.Fatal(err)
	}
	if ended != 166 || approved != 167+333 || unknown != 334 {
		t.Fatal(ended, approved, unknown)
	}
}

func TestMigration122KeepsApprovedBuildsAndEndsUnapprovedOnes(t *testing.T) {
	db, exec := before122(t)
	ctx := context.Background()
	for id, v := range map[string]struct {
		connection, planner, installer string
		installed                      int
	}{
		"planned-admin":    {"github-default", "admin-browser", "", 1},
		"planned-machine":  {"github-default", "admin-machine", "", 1},
		"planned-dev":      {"github-default", "dev-browser", "", 1},
		"planned-key":      {"github-default", "deploy-key", "", 1},
		"planned-own":      {"own", "dev-browser", "", 1},
		"planned-reviewed": {"github-default", "dev-browser", "admin", 1},
		"by-hand":          {"github-default", "", "admin", 1},
		"no-trace":         {"github-default", "", "", 1},
		"never-installed":  {"github-default", "", "", 0},
	} {
		exec("INSERT INTO build_configs(id,project,environment,name,service,config,created_by,grant_id,revision,installed_revision,installed_commit) VALUES($1,'demo','development',$1,'web',$2,'admin','admin-browser',1,$3,'abc')", id, JSON(map[string]string{"provider": "github", "connection_id": v.connection, "repository": "Acme/" + id}), v.installed)
		if v.planner != "" {
			exec("INSERT INTO platform_migrations(id,identity_id,project,environment,application_name,provider,source_project_id,source_project_name,source_environment_id,source_team_id,proposal,steps,expires_at,status,created_at) SELECT $1,identity_id,'demo','development',$1,'vercel','p','p','','','{}',$2,now(),'succeeded',now()-interval '1 hour' FROM api_keys WHERE id=$3",
				"m-"+id, JSON([]map[string]any{{"name": "secrets"}, {"name": "builds", "items": []map[string]string{{"name": "web", "ref": id}, {"name": "other"}}}}), v.planner)
			exec("INSERT INTO audit_events(identity_id,key_id,action,resource,time) SELECT identity_id,id,'migration.plan',$2,now()-interval '1 hour' FROM api_keys WHERE id=$1", v.planner, "m-"+id)
		}
		if v.installer != "" {
			exec("INSERT INTO audit_events(identity_id,key_id,action,resource) VALUES($1,'admin-browser','build.workflow.install',$2)", v.installer, id)
		}
	}
	exec("INSERT INTO applications(id,project,environment,name,spec) VALUES('connected','demo','development','connected','{}')")
	exec("INSERT INTO application_sources(application_id,provider,repository,branch,path,grant_id) VALUES('connected','github','Acme/connected','main','hakopod.toml','dev-browser')")
	if err := db.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]struct {
		installed int
		approved  string
	}{
		"planned-admin": {1, "admin"}, "planned-machine": {1, "admin"}, "planned-dev": {0, ""}, "planned-key": {0, ""}, "planned-own": {1, "dev"},
		"planned-reviewed": {1, "admin"}, "by-hand": {1, "admin"}, "no-trace": {1, "unknown"}, "never-installed": {0, ""},
	} {
		var installed int
		var approved string
		if err := db.Pool.QueryRow(ctx, "SELECT installed_revision,repository_approved_by FROM build_configs WHERE id=$1", id).Scan(&installed, &approved); err != nil {
			t.Fatal(err)
		}
		if installed != want.installed || approved != want.approved {
			t.Errorf("%s: installed %d approved by %q, want %d %q", id, installed, approved, want.installed, want.approved)
		}
	}
	// The stopped builds come first, then the one that nobody can vouch for. An
	// existing build of the default connection stays readable for its project.
	review, err := db.BuildsToReview(ctx)
	if err != nil || len(review) != 3 || review[0].ID != "planned-dev" || !review[0].Stopped || review[1].ID != "planned-key" || !review[1].Stopped || review[2].ID != "no-trace" || review[2].Stopped || review[2].ApprovedBy != "" {
		t.Fatal(review, err)
	}
	for repository, want := range map[string]bool{"acme/by-hand": true, "ACME/no-trace": true, "acme/connected": true, "acme/planned-dev": false, "acme/never-installed": false} {
		if access, err := db.GitAccess(ctx, db.Pool, nil, GitUse{Provider: "github", Repository: repository, Project: "demo", Environment: "development"}); err != nil || access != (GitAccess{Read: want}) {
			t.Error(repository, access, err)
		}
	}
}

// Every kind of principal against every kind of connection.
func TestGitAccessRule(t *testing.T) {
	db := isolatedDatabase(t)
	ctx := context.Background()
	for _, query := range []string{
		"INSERT INTO projects(name) VALUES('demo'),('other') ON CONFLICT DO NOTHING",
		"INSERT INTO identities(id,name,admin) VALUES('admin','Admin',true)",
		"INSERT INTO git_connections(id,name,provider,auth_kind,credentials,project,environment) VALUES('own','own','github','token','\\x00','demo','development'),('foreign','foreign','github','token','\\x00','other','development'),('shared','shared','github','token','\\x00','','')",
	} {
		if _, err := db.Pool.Exec(ctx, query); err != nil {
			t.Fatal(query, err)
		}
	}
	deploy := []string{"deployments:read", "deployments:write"}
	lead := []ProjectRole{{Project: "demo", Role: "admin"}}
	admin := Principal{ID: "admin", Admin: true, CredentialType: "browser", Permissions: []string{"admin"}}
	principals := map[string]*Principal{
		"background":                      nil,
		"admin":                           &admin,
		"project admin":                   {ID: "lead", Email: "lead", CredentialType: "browser", Permissions: []string{"admin"}, ProjectRoles: lead},
		"project admin CLI":               {ID: "lead", Email: "lead", CredentialType: "cli", Project: "demo", Environment: "development", Permissions: deploy, ProjectRoles: lead},
		"developer":                       {ID: "dev", Email: "dev", CredentialType: "browser", Permissions: []string{"admin"}, ProjectRoles: []ProjectRole{{Project: "demo", Role: "developer"}}},
		"viewer":                          {ID: "view", Email: "view", CredentialType: "browser", Permissions: []string{"admin"}, ProjectRoles: []ProjectRole{{Project: "demo", Role: "viewer"}}},
		"deploy key":                      {ID: "lead", Email: "lead", CredentialType: "machine", ProjectRoles: lead, Project: "demo", Environment: "development", Permissions: deploy},
		"application key":                 {ID: "lead", Email: "lead", CredentialType: "machine", ProjectRoles: lead, Project: "demo", Environment: "development", Application: "shop", Permissions: deploy},
		"Git key":                         {ID: "lead", Email: "lead", CredentialType: "machine", ProjectRoles: lead, Project: "demo", Environment: "development", Permissions: append([]string{"git:manage"}, deploy...)},
		"migration grant":                 {ID: "lead", Email: "lead", CredentialType: "integration", Project: "demo", Environment: "development", Permissions: append([]string{"git:manage"}, deploy...), ProjectRoles: lead},
		"plain grant":                     {ID: "lead", Email: "lead", CredentialType: "integration", Project: "demo", Environment: "development", Permissions: deploy, ProjectRoles: lead},
		"grant of a former project admin": {ID: "dev", Email: "dev", CredentialType: "integration", Project: "demo", Environment: "development", Permissions: append([]string{"git:manage"}, deploy...), ProjectRoles: []ProjectRole{{Project: "demo", Role: "developer"}}},
		"other project":                   {ID: "x", Email: "x", CredentialType: "browser", Permissions: []string{"admin"}, ProjectRoles: []ProjectRole{{Project: "other", Role: "admin"}}},
	}
	read, connect, all := GitAccess{Read: true}, GitAccess{Read: true, Connect: true}, GitAccess{Approve: true, Connect: true, Read: true, Write: true}
	check := func(state, connection string, want map[string]GitAccess) {
		t.Helper()
		for name, p := range principals {
			got, err := db.GitAccess(ctx, db.Pool, p, GitUse{Provider: "github", ConnectionID: connection, Repository: "Acme/Shop", Project: "demo", Environment: "development", Application: "shop"})
			if err != nil || got != want[name] {
				t.Errorf("%s, %s, %s: got %+v, want %+v %v", state, connection, name, got, want[name], err)
			}
		}
	}
	for _, connection := range []string{"", "shared"} {
		check("not allowed", connection, map[string]GitAccess{"admin": all})
	}
	check("not allowed", "foreign", map[string]GitAccess{"admin": all})
	check("not allowed", "own", map[string]GitAccess{"admin": all, "project admin CLI": all, "Git key": all, "migration grant": all})

	allowed, err := db.AllowRepository(ctx, admin, "shared", "acme/shop", "demo")
	if err != nil {
		t.Fatal(err)
	}
	approved := map[string]GitAccess{"background": read, "admin": all, "project admin": connect, "project admin CLI": connect, "developer": connect, "viewer": read, "deploy key": connect, "application key": read, "migration grant": connect, "plain grant": connect, "grant of a former project admin": connect}
	check("allowed", "shared", approved)
	check("allowed for another connection", "", map[string]GitAccess{"admin": all})

	// The list of connections agrees with the rule.
	listed := func(name string) []ProjectConnection {
		t.Helper()
		out, err := db.ProjectConnections(ctx, *principals[name], "demo", "development")
		if err != nil {
			t.Fatal(name, err)
		}
		return out
	}
	if v := listed("developer"); len(v) != 1 || v[0].ID != "shared" || v[0].AnyRepository || len(v[0].Repositories) != 1 || v[0].Repositories[0] != "acme/shop" {
		t.Error("developer", v)
	}
	if v := listed("Git key"); len(v) != 1 || v[0].ID != "own" || !v[0].AnyRepository {
		t.Error("Git key", v)
	}
	if v := listed("admin"); len(v) != 4 {
		t.Error("admin", v)
	}
	if _, err = db.ProjectConnections(ctx, *principals["viewer"], "demo", "development"); !errors.Is(err, ErrForbidden) {
		t.Error("viewer", err)
	}

	// With the setting on, a project administrator gets the same in both clients.
	if _, err = db.PutGitAccessSettings(ctx, admin, GitAccessSettings{ProjectsMayConnect: true}, 0); err != nil {
		t.Fatal(err)
	}
	approved["project admin"], approved["project admin CLI"], approved["migration grant"] = all, all, all
	check("setting on", "shared", approved)
	check("setting on", "", map[string]GitAccess{"admin": all, "project admin": all, "project admin CLI": all, "migration grant": all})
	check("setting on", "foreign", map[string]GitAccess{"admin": all})
	if v := listed("project admin"); len(v) != 3 || !v[0].AnyRepository || !v[1].AnyRepository || !v[2].AnyRepository {
		t.Error("project admin", v)
	}
	if v := listed("developer"); len(v) != 1 {
		t.Error("developer with the setting on", v)
	}

	if err = db.DisallowRepository(ctx, admin, allowed.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = db.PutGitAccessSettings(ctx, admin, GitAccessSettings{}, 1); err != nil {
		t.Fatal(err)
	}
	check("taken back", "shared", map[string]GitAccess{"admin": all})
	if _, err = db.GitAccess(ctx, db.Pool, &admin, GitUse{Provider: "gitlab", ConnectionID: "shared", Repository: "acme/shop", Project: "demo"}); err == nil {
		t.Fatal("a connection was used for another provider")
	}
}
