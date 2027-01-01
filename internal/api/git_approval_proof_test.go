package api_test

import (
	"context"
	"testing"
	"time"

	"github.com/hakopod/hakopod/internal/spec"
	"github.com/hakopod/hakopod/internal/store"
)

const gitOwnerPassword = "correct horse battery staple"

// Everybody who deploys in a project can read a repository that an
// administrator connected there, also after that password was reset.
func TestPasswordAloneOpensNoRepositoryToAProject(t *testing.T) {
	h := newAuthHarness(t, nil)
	ctx := context.Background()
	owner := h.owner()
	developerToken, _ := h.member(owner, "developer@example.test")
	passkey, _ := h.addPasskey(owner, gitOwnerPassword)
	stolen := h.login("owner@example.test", gitOwnerPassword)
	person, err := h.db.Authenticate(ctx, stolen)
	if err != nil {
		t.Fatal(err)
	}
	application := func(name string) spec.Application {
		app, err := spec.Normalize(spec.Application{Name: name, Services: map[string]spec.Service{"web": {Image: "python:3.13-alpine"}}})
		if err != nil {
			t.Fatal(err)
		}
		return app
	}
	d, err := h.db.Accept(ctx, person, "demo", "development", application("shop"), 0, "git-proof-operation-1")
	if err != nil {
		t.Fatal(err)
	}
	revision := 0
	source := func(token, repository string) string {
		code := h.answerCode("PUT", "/applications/"+d.ApplicationID+"/source", token, map[string]any{"repository": repository, "branch": "main", "path": "hakopod.toml", "auto_deploy": false, "expected_source_revision": revision})
		if code == "200" {
			revision++
		}
		return code
	}
	build := func(name, repository string) map[string]any {
		return map[string]any{"project": "demo", "environment": "development", "name": name, "service": "web", "repository": repository, "branch": "main", "architecture": "amd64"}
	}
	importSource := func(p store.Principal, name, repository string) error {
		_, err := h.db.AcceptSourceImport(ctx, p, "demo", "development", application(name), store.InitialSource{Provider: "github", ConnectionID: "github-default", Repository: repository, Branch: "main", Path: "hakopod.toml", CommitSHA: "0123456789012345678901234567890123456789"}, "git-proof-import-"+name)
		return err
	}
	opened := func(repository string) bool {
		t.Helper()
		developer, err := h.db.Authenticate(ctx, developerToken)
		if err != nil {
			t.Fatal(err)
		}
		access, err := h.db.GitAccess(ctx, h.db.Pool, &developer, store.GitUse{Provider: "github", ConnectionID: "github-default", Repository: repository, Project: "demo", Environment: "development"})
		if err != nil {
			t.Fatal(err)
		}
		return access.Read || access.Connect
	}
	refused := func(what, code string) {
		t.Helper()
		if code != unproven {
			t.Errorf("%s with the password alone: %s", what, code)
		}
	}

	// A repository that the project may use already needs no proof.
	if _, err = h.db.Pool.Exec(ctx, "INSERT INTO git_allowed_repositories(id,connection_id,repository,project,created_by) VALUES('allowed','github-default','acme/open','demo',$1)", person.ID); err != nil {
		t.Fatal(err)
	}
	if code := source(stolen, "Acme/Open"); code != "200" {
		t.Errorf("an allowed repository as source: %s", code)
	}
	code, text := h.status("POST", "/builds", stolen, build("open", "acme/open"))
	if code != 201 {
		t.Fatalf("an allowed repository as build: %d %s", code, text)
	}
	var buildID string
	if err = h.db.Pool.QueryRow(ctx, "SELECT id FROM build_configs WHERE name='open'").Scan(&buildID); err != nil {
		t.Fatal(err)
	}
	changed := build("open", "acme/private")
	changed["expected_config_revision"] = 1

	refused("a source", source(stolen, "acme/private"))
	refused("a build", h.answerCode("POST", "/builds", stolen, build("bait", "acme/private")))
	refused("a changed build", h.answerCode("PUT", "/builds/"+buildID, stolen, changed))
	if err = importSource(person, "bait", "acme/private"); err != store.ErrFactorUnproven {
		t.Errorf("an import with the password alone: %v", err)
	}
	// An installation approves the repository of a build whose approval ended.
	if _, err = h.db.Pool.Exec(ctx, "DELETE FROM git_allowed_repositories"); err != nil {
		t.Fatal(err)
	}
	if _, err = h.db.Pool.Exec(ctx, "UPDATE build_configs SET repository_approved_by=''"); err != nil {
		t.Fatal(err)
	}
	if _, err = h.db.Pool.Exec(ctx, "UPDATE application_sources SET repository_approved_by=''"); err != nil {
		t.Fatal(err)
	}
	install := map[string]any{"expected_config_revision": 1}
	refused("an installation", h.answerCode("POST", "/builds/"+buildID+"/install", stolen, install))
	if opened("acme/private") || opened("acme/open") {
		t.Error("the password alone opened a repository to the project")
	}

	h.verifyPasskey(stolen, passkey, person.ID, 200)
	if code := h.answerCode("POST", "/builds/"+buildID+"/install", stolen, install); code == unproven {
		t.Error("a verified session was asked for the factor at an installation")
	}
	if code := source(stolen, "acme/private"); code != "200" || !opened("acme/private") {
		t.Errorf("a source of a verified session: %s", code)
	}
	if code := h.answerCode("PUT", "/builds/"+buildID, stolen, changed); code != "200" {
		t.Errorf("a changed build of a verified session: %s", code)
	}
	if code := h.answerCode("POST", "/builds", stolen, build("more", "acme/more")); code != "201" || !opened("acme/more") {
		t.Errorf("a build of a verified session: %s", code)
	}
	if person, err = h.db.Authenticate(ctx, stolen); err != nil {
		t.Fatal(err)
	}
	if err = importSource(person, "imported", "acme/imported"); err != nil || !opened("acme/imported") {
		t.Errorf("an import of a verified session: %v", err)
	}
}

// A CLI session for one project and a project key change Git connections too.
func TestPasswordAloneChangesNoGitConnectionFromAProject(t *testing.T) {
	h := newAuthHarness(t, nil)
	owner := h.owner()
	h.grantAccess(owner, "teams", "multi_team", "project_rbac", "invitations")
	managerToken, manager := h.member(owner, "manager@example.test")
	h.call("PUT", "/projects/demo/members", owner, map[string]any{"identity_id": manager, "role": "admin"}, 200)
	connection := func(name string) map[string]any {
		return map[string]any{"name": name, "provider": "github", "auth_kind": "token", "token": "fixture-token"}
	}
	cli := func(session string) string {
		device := h.call("POST", "/auth/device/start", "", map[string]any{"project": "demo", "environment": "development", "permissions": []string{"deployments:read", "deployments:write", "agent:credentials"}}, 200)
		h.call("POST", "/auth/device/approve", session, map[string]any{"user_code": device["user_code"], "approve": true}, 200)
		return h.call("POST", "/auth/device/token", "", map[string]any{"device_code": device["device_code"]}, 200)["token"].(string)
	}
	key := func(neverExpires bool) map[string]any {
		body := map[string]any{"name": "git", "project": "demo", "environment": "development", "permissions": []string{"deployments:read", "git:manage", "agent:credentials"}}
		if neverExpires {
			body["never_expires"] = true
		} else {
			body["expires_at"] = time.Now().Add(time.Hour)
		}
		return body
	}
	// Nothing to prove without a factor.
	h.call("POST", "/git/connections", cli(managerToken), connection("plain"), 201)
	plain := h.call("POST", "/keys", owner, key(false), 201)
	h.call("POST", "/git/connections", plain["key"].(string), connection("key"), 201)

	for who, v := range map[string]struct{ token, email, password string }{
		"administrator":   {owner, "owner@example.test", gitOwnerPassword},
		"project manager": {managerToken, "manager@example.test", memberPassword},
	} {
		passkey, _ := h.addPasskey(v.token, v.password)
		stolen := h.login(v.email, v.password)
		if code := h.answerCode("POST", "/git/connections", cli(stolen), connection(who)); code != unproven {
			t.Errorf("%s with the password alone made a Git connection from a CLI: %s", who, code)
		}
		if who == "administrator" {
			for _, never := range []bool{false, true} {
				if code := h.answerCode("POST", "/keys", stolen, key(never)); code != unproven {
					t.Errorf("the password alone made a Git key: %s", code)
				}
			}
			if code := h.answerCode("POST", "/keys/"+plain["metadata"].(map[string]any)["id"].(string)+"/rotate", stolen, map[string]any{"expires_at": time.Now().Add(time.Hour)}); code != unproven {
				t.Errorf("the password alone rotated a Git key: %s", code)
			}
		}
		h.verifyPasskey(stolen, passkey, h.call("GET", "/me", stolen, nil, 200)["id"].(string), 200)
		h.call("POST", "/git/connections", cli(stolen), connection(who), 201)
	}
}

// An account that was disabled may still administer a project or a team.
func TestPasswordAloneEnablesNoAccount(t *testing.T) {
	h := newAuthHarness(t, nil)
	owner := h.owner()
	_, former := h.member(owner, "former@example.test")
	state := func(disabled bool) map[string]any { return map[string]any{"admin": false, "disabled": disabled} }
	passkey, _ := h.addPasskey(owner, gitOwnerPassword)
	stolen := h.login("owner@example.test", gitOwnerPassword)
	h.call("PATCH", "/users/"+former, stolen, state(false), 200)
	h.call("PATCH", "/users/"+former, stolen, state(true), 200)
	if code := h.answerCode("PATCH", "/users/"+former, stolen, state(false)); code != unproven {
		t.Errorf("the password alone enabled a disabled account: %s", code)
	}
	h.verifyPasskey(stolen, passkey, h.call("GET", "/me", stolen, nil, 200)["id"].(string), 200)
	h.call("PATCH", "/users/"+former, stolen, state(false), 200)
}
