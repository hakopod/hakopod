package api

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/hakopod/hakopod/internal/store"
)

// member returns a browser session with a role in the demo project.
func (f *migrationFixture) member(name, role string) (string, string) {
	f.t.Helper()
	ctx := context.Background()
	id := store.NewID()
	if _, err := f.db.Pool.Exec(ctx, "INSERT INTO identities(id,name,email,permissions,email_verified) VALUES($1,$2,$2||'@example.test',ARRAY[]::text[],true)", id, name); err != nil {
		f.t.Fatal(err)
	}
	if _, err := f.db.Pool.Exec(ctx, "INSERT INTO project_members(project,identity_id,role) VALUES('demo',$1,$2)", id, role); err != nil {
		f.t.Fatal(err)
	}
	session, err := f.db.NewSession(ctx, id, "browser", "", "", nil)
	if err != nil {
		f.t.Fatal(err)
	}
	return id, session.Token
}

func TestPlatformMigrationNeedsAGitPermissionForItsRepositories(t *testing.T) {
	f := newMigrationFixture(t)
	admin := f.key
	for _, role := range []string{"developer", "admin"} {
		_, f.key = f.member("planner-"+role, role)
		f.call("POST", "/migrations", "", map[string]string{"provider": "vercel", "token": migrationToken, "source_project_id": "prj_1", "source_team_id": "team_1",
			"project": "demo", "environment": "development", "application_name": "shop-" + role}, 403)
	}
	f.key = admin
	if n := f.count("SELECT count(*) FROM platform_migrations"); n != 0 {
		t.Fatal("a refused migration was saved", n)
	}
}

// The permission can go between the plan and the pull request.
func TestPlatformMigrationChecksTheGitPermissionWhenItWrites(t *testing.T) {
	f := newMigrationFixture(t)
	ctx := context.Background()
	id := f.plan("shop")
	planner, _ := f.member("planner", "developer")
	if _, err := f.db.Pool.Exec(ctx, "UPDATE platform_migrations SET identity_id=$2 WHERE id=$1", id, planner); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Pool.Exec(ctx, "UPDATE api_keys SET identity_id=$2 WHERE id=$1", id, planner); err != nil {
		t.Fatal(err)
	}
	f.call("POST", "/migrations/"+id+"/start", "start-key-0001", nil, 200)
	if !f.s.runNextPlatformMigration(ctx) {
		t.Fatal("nothing claimed")
	}
	m := f.call("GET", "/migrations/"+id, "", nil, 200)
	if m["status"] != "succeeded" {
		t.Fatal("the rest of the migration must finish", m)
	}
	if f.pulls != 0 || f.notes != 0 || f.count("SELECT count(*) FROM build_configs WHERE installed_revision>0") != 0 {
		t.Fatal("a planner without the Git permission wrote to the repository", f.pulls, f.notes)
	}
}

// A build that someone else already saved for the same service is not the
// migration's to install.
func TestPlatformMigrationLeavesAForeignBuildAlone(t *testing.T) {
	f := newMigrationFixture(t)
	ctx := context.Background()
	id := f.plan("shop")
	owner := ""
	if err := f.db.Pool.QueryRow(ctx, "SELECT identity_id FROM platform_migrations WHERE id=$1", id).Scan(&owner); err != nil {
		t.Fatal(err)
	}
	planned, _ := f.member("neighbour", "developer")
	c, err := normalizeBuild(buildInput{Project: "demo", Environment: "development", Name: "shop", Service: "shop", Repository: "victim/private", Architecture: "amd64", BuildArgs: map[string]string{"X": "chosen by someone else"}})
	if err != nil {
		t.Fatal(err)
	}
	if err = f.s.insertBuild(ctx, store.Principal{ID: planned, CredentialType: "machine", Admin: true, Permissions: []string{"admin"}}, &c); err != nil {
		t.Fatal(err)
	}
	f.call("POST", "/migrations/"+id+"/start", "start-key-0001", nil, 200)
	if !f.s.runNextPlatformMigration(ctx) {
		t.Fatal("nothing claimed")
	}
	if n := f.count("SELECT count(*) FROM build_configs WHERE id=$1 AND installed_revision>0", c.ID); n != 0 || f.pulls != 0 {
		t.Fatal("the migration installed a build that it did not create", n, f.pulls)
	}
}

// With the installation setting on, a project administrator's migration writes,
// until the setting goes off again.
func TestPlatformMigrationFollowsTheInstallationSetting(t *testing.T) {
	f := newMigrationFixture(t)
	ctx := context.Background()
	admin := store.Principal{ID: "owner", Admin: true, Permissions: []string{"admin"}}
	if err := f.db.Pool.QueryRow(ctx, "SELECT id FROM identities WHERE admin LIMIT 1").Scan(&admin.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.PutGitAccessSettings(ctx, admin, store.GitAccessSettings{ProjectsMayConnect: true}, 0); err != nil {
		t.Fatal(err)
	}
	_, f.key = f.member("lead", "admin")
	run := func(name string) {
		t.Helper()
		id := f.plan(name)
		if name == "late" {
			if _, err := f.db.PutGitAccessSettings(ctx, admin, store.GitAccessSettings{}, 1); err != nil {
				t.Fatal(err)
			}
		}
		f.call("POST", "/migrations/"+id+"/start", "start-key-"+name, nil, 200)
		if !f.s.runNextPlatformMigration(ctx) {
			t.Fatal("nothing claimed")
		}
		if m := f.call("GET", "/migrations/"+id, "", nil, 200); m["status"] != "succeeded" {
			t.Fatal(m)
		}
	}
	run("early")
	if f.pulls != 1 {
		t.Fatal("the allowed migration opened no pull request", f.pulls)
	}
	run("late")
	if f.pulls != 1 {
		t.Fatal("the migration wrote after the permission was gone", f.pulls)
	}
}

// Opening a pull request takes several requests. Each one reads the rights of the
// planner again.
func TestPlatformMigrationStopsWritingWhenThePermissionEnds(t *testing.T) {
	for name, end := range map[string]string{
		"no longer an administrator": "UPDATE identities SET admin=false,permissions=ARRAY['deployments:write'] WHERE id=(SELECT identity_id FROM api_keys WHERE id=$1)",
		"grant revoked":              "UPDATE api_keys SET revoked_at=now() WHERE id=$1",
		"account disabled":           "UPDATE identities SET disabled=true WHERE id=(SELECT identity_id FROM api_keys WHERE id=$1)",
	} {
		t.Run(name, func(t *testing.T) {
			f := newMigrationFixture(t)
			id := f.plan("shop")
			branches := 0
			f.onBranch = func() {
				branches++
				if _, err := f.db.Pool.Exec(context.Background(), end, id); err != nil {
					t.Error(err)
				}
			}
			f.call("POST", "/migrations/"+id+"/start", "start-key-0001", nil, 200)
			if !f.s.runNextPlatformMigration(context.Background()) {
				t.Fatal("nothing claimed")
			}
			if branches != 1 || f.notes != 0 || f.pulls != 0 || f.count("SELECT count(*) FROM build_configs WHERE installed_revision>0") != 0 {
				t.Fatal("the worker kept writing", branches, f.notes, f.pulls)
			}
		})
	}
}

// A migration connects its repositories to the project for good.
func TestPlatformMigrationNeedsTheSecondFactorForNewRepositories(t *testing.T) {
	f := newMigrationFixture(t)
	ctx := context.Background()
	id, session := f.member("administrator", "developer")
	if _, err := f.db.Pool.Exec(ctx, "UPDATE identities SET admin=true,totp_secret='\\x00' WHERE id=$1", id); err != nil {
		t.Fatal(err)
	}
	f.key = session
	plan := func(name string, want int) {
		t.Helper()
		f.call("POST", "/migrations", "", map[string]string{"provider": "vercel", "token": migrationToken, "source_project_id": "prj_1", "source_team_id": "team_1",
			"project": "demo", "environment": "development", "application_name": name}, want)
	}
	plan("shop", 403)
	// The approval of a migration stays, unlike an allowed repository.
	if _, err := f.db.Pool.Exec(ctx, "INSERT INTO git_allowed_repositories(id,connection_id,repository,project,created_by) VALUES('allowed','github-default','acme/shop','demo',$1)", id); err != nil {
		t.Fatal(err)
	}
	plan("shop", 403)
	if _, err := f.db.Pool.Exec(ctx, "UPDATE api_keys SET mfa_verified=true WHERE identity_id=$1 AND kind='browser'", id); err != nil {
		t.Fatal(err)
	}
	plan("shop", 201)
}

// Somebody can save other build settings while the pull request is created.
func TestPlatformMigrationDoesNotRecordAReplacedBuild(t *testing.T) {
	f := newMigrationFixture(t)
	ctx := context.Background()
	id := f.plan("shop")
	f.onBranch = func() {
		if _, err := f.db.Pool.Exec(ctx, "UPDATE build_configs SET revision=revision+1"); err != nil {
			t.Error(err)
		}
	}
	f.call("POST", "/migrations/"+id+"/start", "start-key-0001", nil, 200)
	if !f.s.runNextPlatformMigration(ctx) {
		t.Fatal("nothing claimed")
	}
	m := f.call("GET", "/migrations/"+id, "", nil, 200)
	if !strings.Contains(fmt.Sprint(m["steps"]), "the build settings changed while the pull request was created") || f.count("SELECT count(*) FROM build_configs WHERE installed_revision>0") != 0 {
		t.Fatal("the migration reported an installation that was replaced", m)
	}
}
