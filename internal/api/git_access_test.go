package api

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hakopod/hakopod/internal/spec"
	"github.com/hakopod/hakopod/internal/store"
)

const (
	gitHead   = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	gitOlder  = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	gitForked = "cccccccccccccccccccccccccccccccccccccccc"
)

// gitAccessFixture has an installation with one shared GitHub token, an
// installation administrator, a project administrator and a developer. GitHub is
// a fake that knows every repository and records what it was asked to do.
type gitAccessFixture struct {
	*testing.T
	s         *Server
	h         http.Handler
	admin     string // browser session of the installation administrator
	project   string // browser session of the project administrator
	cli       string // CLI session of the same person for demo/development
	developer string // browser session of a developer of the project
	app       string
	mu        sync.Mutex
	requests  []string
	files     map[string]string // repository path to content
	runs      map[string]string // GitHub run ID to its display title
}

func newGitAccessFixture(t *testing.T) *gitAccessFixture {
	t.Helper()
	db := sourceDatabase(t)
	ctx := context.Background()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	f := &gitAccessFixture{T: t, files: map[string]string{}, runs: map[string]string{}}
	owner, err := db.SetupOwner(ctx, "Owner", "owner@example.test", "owner password long enough", "")
	must(err)
	session := func(id, kind, project, environment string, permissions []string) store.Session {
		t.Helper()
		v, err := db.NewSession(ctx, id, kind, project, environment, permissions)
		must(err)
		return v
	}
	admin := session(owner.ID, "browser", "", "", nil)
	f.admin = admin.Token
	member := func(name, role string) string {
		t.Helper()
		_, invite, err := db.CreateInvite(ctx, admin.User, name+"@example.test", "", "demo", role)
		must(err)
		id, err := db.AcceptInvite(ctx, invite, name, name+" password long enough", nil)
		must(err)
		return id
	}
	lead := member("lead", "admin")
	f.project = session(lead, "browser", "", "", nil).Token
	f.cli = session(lead, "cli", "demo", "development", []string{"deployments:read", "deployments:write"}).Token
	f.developer = session(member("developer", "developer"), "browser", "", "", nil).Token
	remote := httptest.NewServer(http.HandlerFunc(f.github))
	t.Cleanup(remote.Close)
	f.s = &Server{Store: db, Auth: AuthConfig{EncryptionKey: strings.Repeat("17", 32)}, githubAPIURL: remote.URL, githubHTTP: remote.Client(), githubTestCredentials: func(context.Context) (map[string][]byte, error) {
		return map[string][]byte{"token": []byte("shared-token"), "webhook-secret": bytes.Repeat([]byte{9}, 32)}, nil
	}}
	f.h = f.s.Handler()
	application, err := spec.Normalize(spec.Application{Name: "shop", Services: map[string]spec.Service{"web": {Image: "python:3.13-alpine", Port: 8080}}})
	must(err)
	d, err := db.Accept(ctx, admin.User, "demo", "development", application, 0, "git-access-initial")
	must(err)
	f.app = d.ApplicationID
	return f
}

func (f *gitAccessFixture) github(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = append(f.requests, r.Method+" "+r.URL.Path)
	parts := strings.SplitN(strings.TrimPrefix(r.URL.Path, "/repos/"), "/", 3)
	repository, rest := parts[0]+"/"+parts[1], ""
	if len(parts) == 3 {
		rest = parts[2]
	}
	file := func(content string) {
		write(w, 200, map[string]any{"type": "file", "encoding": "base64", "sha": "blob", "size": len(content), "content": base64.StdEncoding.EncodeToString([]byte(content))})
	}
	switch {
	case r.Method == "GET" && rest == "":
		write(w, 200, map[string]any{"id": 7, "default_branch": "main"})
	case r.Method == "GET" && strings.HasPrefix(rest, "commits/"):
		sha := strings.TrimPrefix(rest, "commits/")
		if !commitPattern.MatchString(sha) {
			sha = gitHead
		}
		write(w, 200, map[string]string{"sha": sha})
	case r.Method == "GET" && strings.HasPrefix(rest, "compare/"):
		// The branch contains its head and the older commit. A commit of a fork is
		// visible in the repository but belongs to no branch of it.
		status := map[string]string{gitHead: "identical", gitOlder: "behind"}[rest[len(rest)-40:]]
		if status == "" {
			status = "diverged"
		}
		write(w, 200, map[string]string{"status": status})
	case r.Method == "GET" && rest == "contents/hakopod.toml":
		file("schema_version=1\nname=\"imported\"\n[services.web]\nimage=\"python:3.13-alpine\"\nport=8080\n")
	case r.Method == "GET" && strings.HasPrefix(rest, "contents/"):
		if content, ok := f.files[repository+"/"+rest]; ok {
			file(content)
			return
		}
		if rest == "contents/" {
			write(w, 200, []map[string]string{{"name": "Dockerfile", "type": "file"}})
			return
		}
		w.WriteHeader(404)
	case r.Method == "PUT" && strings.HasPrefix(rest, "contents/"):
		var in struct{ Content string }
		_ = json.NewDecoder(r.Body).Decode(&in)
		content, _ := base64.StdEncoding.DecodeString(in.Content)
		f.files[repository+"/"+rest] = string(content)
		write(w, 201, map[string]any{"commit": map[string]string{"sha": gitHead}})
	case r.Method == "POST" && strings.HasSuffix(rest, "/dispatches"):
		w.WriteHeader(204)
	case r.Method == "GET" && strings.HasPrefix(rest, "actions/runs/"):
		id := path.Base(rest)
		write(w, 200, json.RawMessage(`{"id":`+id+`,"event":"workflow_dispatch","status":"in_progress","head_sha":"`+gitHead+`","head_branch":"main","display_title":"`+f.runs[id]+`"}`))
	case r.Method == "POST" && strings.HasSuffix(rest, "/cancel"):
		w.WriteHeader(202)
	default:
		w.WriteHeader(404)
	}
}

func (f *gitAccessFixture) call(token, method, path string, in any, want int) map[string]any {
	f.Helper()
	r := httptest.NewRequest(method, "http://localhost/api/v1"+path, bytes.NewReader(store.JSON(in)))
	r.Header.Set("Authorization", "Bearer "+token)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Idempotency-Key", store.NewID())
	w := httptest.NewRecorder()
	f.h.ServeHTTP(w, r)
	if w.Code != want {
		f.Errorf("%s %s got %d, want %d: %s", method, path, w.Code, want, w.Body.String())
	}
	var out map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return out
}

// sent returns the GitHub requests since the last call.
func (f *gitAccessFixture) sent() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := f.requests
	f.requests = nil
	return out
}

func (f *gitAccessFixture) build(name, repository string, more map[string]any) map[string]any {
	in := map[string]any{"project": "demo", "environment": "development", "name": name, "service": "web", "repository": repository, "architecture": "amd64"}
	for key, value := range more {
		in[key] = value
	}
	return in
}

func TestSharedGitConnectionNeedsAnApprovedRepository(t *testing.T) {
	f := newGitAccessFixture(t)
	const foreign = "victim/private"
	source := map[string]any{"repository": foreign, "branch": "main", "path": "hakopod.toml", "auto_deploy": false, "expected_source_revision": 0}
	imported := map[string]any{"project": "demo", "environment": "development", "provider": "github", "repository": foreign, "branch": "main", "path": "hakopod.toml"}
	for name, token := range map[string]string{"developer": f.developer, "project administrator": f.project, "CLI of the project administrator": f.cli} {
		t.Log(name)
		f.call(token, "PUT", "/applications/"+f.app+"/source", source, 403)
		f.call(token, "POST", "/sources/plan", imported, 403)
		f.call(token, "POST", "/builds", f.build("foreign", foreign, nil), 403)
		f.call(token, "POST", "/builds/detect", f.build("foreign", foreign, nil), 403)
	}
	// A shared named connection of the installation follows the same rule.
	named := f.call(f.admin, "POST", "/git/connections", map[string]any{"name": "shared", "provider": "github", "auth_kind": "token", "token": "shared-token"}, 201)["id"].(string)
	source["connection_id"], source["provider"], imported["connection_id"] = named, "github", named
	f.call(f.cli, "PUT", "/applications/"+f.app+"/source", source, 403)
	f.call(f.cli, "POST", "/sources/plan", imported, 403)
	f.call(f.cli, "POST", "/builds", f.build("foreign", foreign, map[string]any{"connection_id": named, "provider": "github"}), 403)
	f.call(f.cli, "GET", "/git/connections/"+named, nil, 403)
	f.call(f.cli, "PUT", "/git/connections/"+named, map[string]any{"name": "taken", "provider": "github", "auth_kind": "token", "expected_revision": 1}, 403)
	f.call(f.cli, "DELETE", "/git/connections/"+named+"?expected_revision=1", nil, 403)
	if sent := f.sent(); len(sent) != 0 {
		t.Fatal("an unapproved repository was contacted", sent)
	}
}

func TestApprovedRepositoryStaysUsableForTheProject(t *testing.T) {
	f := newGitAccessFixture(t)
	source := map[string]any{"repository": "acme/shop", "branch": "main", "path": "hakopod.toml", "auto_deploy": false, "expected_source_revision": 0}
	f.call(f.admin, "PUT", "/applications/"+f.app+"/source", source, 200)
	// A developer may prepare a build of the connected repository, but nobody
	// below the installation writes to it with the shared token.
	created := f.call(f.developer, "POST", "/builds", f.build("shop", "acme/shop", map[string]any{"application_id": f.app}), 201)
	id := created["id"].(string)
	f.sent()
	for _, token := range []string{f.developer, f.project, f.cli} {
		f.call(token, "POST", "/builds/"+id+"/install", map[string]any{"expected_config_revision": 1}, 403)
	}
	if sent := f.sent(); len(sent) != 0 {
		t.Fatal("a refused installation contacted GitHub", sent)
	}
	f.call(f.admin, "POST", "/builds/"+id+"/install", map[string]any{"expected_config_revision": 1}, 200)

	// Exactly the installed revision may run, at a commit of its own branch.
	f.sent()
	run := f.call(f.developer, "POST", "/builds/"+id+"/run", map[string]any{"expected_config_revision": 1}, 202)
	f.call(f.developer, "POST", "/builds/"+id+"/run", map[string]any{"expected_config_revision": 1, "commit": gitOlder}, 202)
	if sent := strings.Join(f.sent(), "\n"); strings.Count(sent, "/dispatches") != 2 {
		t.Fatal("the approved build did not start twice", sent)
	}
	f.call(f.developer, "POST", "/builds/"+id+"/run", map[string]any{"expected_config_revision": 1, "commit": gitForked}, 403)
	if sent := strings.Join(f.sent(), "\n"); strings.Contains(sent, "/dispatches") {
		t.Fatal("a commit outside the approved branch started a build", sent)
	}
	f.call(f.admin, "POST", "/builds/"+id+"/run", map[string]any{"expected_config_revision": 1, "commit": gitForked}, 202)

	// Cancelling reaches only the run of this build.
	observe := func(title string) {
		t.Helper()
		f.runs["501"] = title
		if _, err := f.s.Store.Pool.Exec(context.Background(), "UPDATE build_runs SET github_run_id=501 WHERE id=$1", run["id"]); err != nil {
			t.Fatal(err)
		}
	}
	observe("Deploy to production")
	f.call(f.developer, "POST", "/builds/"+id+"/runs/"+run["id"].(string)+"/cancel", nil, 409)
	if sent := strings.Join(f.sent(), "\n"); strings.Contains(sent, "/cancel") {
		t.Fatal("another run of the repository was cancelled", sent)
	}
	observe("Hakopod " + run["id"].(string))
	f.call(f.developer, "POST", "/builds/"+id+"/runs/"+run["id"].(string)+"/cancel", nil, 202)

	// Every change of the settings ends the approval, and a new repository needs
	// one before the settings can name it.
	update := f.build("shop", "acme/shop", map[string]any{"application_id": f.app, "expected_config_revision": 1, "build_args": map[string]string{"A": "b"}})
	f.call(f.developer, "PUT", "/builds/"+id, update, 200)
	f.call(f.developer, "POST", "/builds/"+id+"/run", map[string]any{"expected_config_revision": 2}, 409)
	update["repository"], update["expected_config_revision"] = "victim/private", 2
	f.call(f.developer, "PUT", "/builds/"+id, update, 403)
	f.call(f.cli, "PUT", "/builds/"+id, update, 403)
}

func TestBuildBranchIsAnExactName(t *testing.T) {
	for branch, want := range map[string]bool{
		"main": true, "release/1.2": true, "feature_x-1": true, "dépôt": true,
		"*": false, "**": false, "hako*": false, "h?kopod": false, "[h]akopod/x": false, "!main": false, "v1+": false,
		"hakopod/build-1": false, "Hakopod/x": false, "hakopod/**": false, "-x": false, "a..b": false, "/main": false, "main/": false, "a//b": false, "x.lock": false, "@": false, "a@{b": false, `a\b`: false, "a~1": false, "a^": false, "a:b": false, "": true,
	} {
		_, err := normalizeBuild(buildInput{Project: "demo", Environment: "development", Name: "shop", Repository: "acme/shop", Branch: branch, AutoBuild: true})
		if (err == nil) != want {
			t.Errorf("branch %q: %v", branch, err)
		}
	}
}

func TestGitAccessSettingAndAllowedRepositories(t *testing.T) {
	f := newGitAccessFixture(t)
	const settings, repositories = "/settings/git-access", "/settings/git-access/repositories"
	allow := map[string]any{"connection_id": "github-default", "repository": "Acme/Tools", "project": "demo"}
	for _, token := range []string{f.developer, f.project, f.cli} {
		f.call(token, "GET", settings, nil, 403)
		f.call(token, "PUT", settings, map[string]any{"projects_may_connect": true, "expected_revision": 0}, 403)
		f.call(token, "POST", repositories, allow, 403)
		f.call(token, "DELETE", repositories+"/any", nil, 403)
	}
	initial := f.call(f.admin, "GET", settings, nil, 200)
	if initial["projects_may_connect"] != false || initial["revision"] != float64(0) {
		t.Fatal("project use must be off at first", initial)
	}

	// An allowed repository can be used, but not written to.
	f.call(f.admin, "POST", repositories, map[string]any{"connection_id": "github-default", "repository": "acme/tools", "project": "missing"}, 400)
	f.call(f.admin, "POST", repositories, map[string]any{"connection_id": "github-default", "repository": "not a repository", "project": "demo"}, 400)
	allowed := f.call(f.admin, "POST", repositories, allow, 201)
	if allowed["repository"] != "acme/tools" {
		t.Fatal("repository was not normalized", allowed)
	}
	f.call(f.developer, "POST", "/builds/detect", f.build("tools", "acme/tools", nil), 200)
	id := f.call(f.developer, "POST", "/builds", f.build("tools", "acme/tools", nil), 201)["id"].(string)
	install := map[string]any{"expected_config_revision": 1}
	for _, token := range []string{f.developer, f.project, f.cli} {
		f.call(token, "POST", "/builds/"+id+"/install", install, 403)
	}
	imported := map[string]any{"project": "demo", "environment": "development", "provider": "github", "repository": "acme/tools", "branch": "main", "path": "hakopod.toml"}
	plan := f.call(f.developer, "POST", "/sources/plan", imported, 200)

	// Taking it back also stops a review that is not deployed yet.
	f.call(f.admin, "DELETE", repositories+"/"+allowed["id"].(string), nil, 200)
	f.call(f.admin, "DELETE", repositories+"/"+allowed["id"].(string), nil, 404)
	f.call(f.developer, "POST", "/sources/deploy", map[string]any{"review_token": plan["review_token"]}, 403)
	f.call(f.developer, "POST", "/builds/detect", f.build("tools", "acme/tools", nil), 403)

	// The setting gives a project administrator the same rights in the browser
	// and in the CLI, and a developer none.
	f.call(f.admin, "PUT", settings, map[string]any{"projects_may_connect": true, "expected_revision": 3}, 409)
	f.call(f.admin, "PUT", settings, map[string]any{"projects_may_connect": true, "expected_revision": 0}, 200)
	f.call(f.developer, "POST", "/builds", f.build("mine", "acme/other", nil), 403)
	for name, token := range map[string]string{"one": f.project, "two": f.cli} {
		id = f.call(token, "POST", "/builds", f.build(name, "acme/"+name, nil), 201)["id"].(string)
		f.call(f.developer, "POST", "/builds/"+id+"/install", install, 403)
		f.call(token, "POST", "/builds/"+id+"/install", install, 200)
		f.call(f.developer, "POST", "/builds/"+id+"/run", install, 202)
	}
	f.call(f.project, "GET", "/git/connections/github-default", nil, 403)
	// Installed builds keep running when the setting goes off, and the page lists
	// the ones that no administrator approved.
	f.call(f.admin, "PUT", settings, map[string]any{"projects_may_connect": false, "expected_revision": 1}, 200)
	f.call(f.developer, "POST", "/builds/"+id+"/run", install, 202)
	f.call(f.project, "POST", "/builds/"+id+"/install", install, 403)
	review := f.call(f.admin, "GET", settings, nil, 200)["builds_to_review"].([]any)
	if len(review) != 2 || review[0].(map[string]any)["approved_by"] != "lead" {
		t.Fatal("builds to review", review)
	}
	f.call(f.admin, "POST", "/builds/"+id+"/install", install, 200)
	if review = f.call(f.admin, "GET", settings, nil, 200)["builds_to_review"].([]any); len(review) != 1 {
		t.Fatal("a reviewed build stayed in the list", review)
	}
}

// A key without the Git permission can start what is installed, never install.
func TestDeployKeyCannotInstallABuild(t *testing.T) {
	f := newGitAccessFixture(t)
	ctx := context.Background()
	owner, err := f.s.Store.Authenticate(ctx, f.admin)
	if err != nil {
		t.Fatal(err)
	}
	keys := map[string]string{}
	for name, permissions := range map[string][]string{"deploy": {"deployments:read", "deployments:write"}, "git": {"deployments:read", "deployments:write", "git:manage"}} {
		_, raw, err := f.s.Store.CreateKey(ctx, owner, store.KeyInput{Name: name, Project: "demo", Environment: "development", Permissions: permissions, ExpiresAt: time.Now().Add(time.Hour)})
		if err != nil {
			t.Fatal(err)
		}
		keys[name] = raw
	}
	id := f.call(f.admin, "POST", "/builds", f.build("shop", "acme/shop", nil), 201)["id"].(string)
	revision := map[string]any{"expected_config_revision": 1}
	for _, raw := range keys {
		f.call(raw, "POST", "/builds/"+id+"/install", revision, 403)
		f.call(raw, "POST", "/builds", f.build("foreign", "victim/private", nil), 403)
	}
	f.call(f.admin, "POST", "/builds/"+id+"/install", revision, 200)
	f.call(keys["deploy"], "POST", "/builds/"+id+"/run", revision, 202)
	f.call(keys["deploy"], "POST", "/builds/"+id+"/run", map[string]any{"expected_config_revision": 1, "commit": gitForked}, 403)
	f.call(keys["git"], "POST", "/builds/"+id+"/run", revision, 403)
}

// Every provider request passes the rule with its own repository.
func TestProviderRequestsStayInTheirRepository(t *testing.T) {
	f := newGitAccessFixture(t)
	ctx := context.Background()
	f.call(f.admin, "POST", "/settings/git-access/repositories", map[string]any{"connection_id": "github-default", "repository": "acme/shop", "project": "demo"}, 201)
	use := testGitUse("github", "", "acme/shop")
	var out any
	if err := f.s.githubGET(ctx, "/repos/acme/shop", &out, use); err != nil {
		t.Fatal("background work could not read an approved repository", err)
	}
	f.sent()
	if err := f.s.githubGET(ctx, "/repos/victim/private", &out, use); err == nil {
		t.Error("a request left its repository")
	}
	if err := f.s.githubGET(ctx, "/repos/victim/private", &out, testGitUse("github", "", "victim/private")); err == nil {
		t.Error("background work read an unapproved repository")
	}
	if err := f.s.githubGET(ctx, "/repos/acme/shop", &out, store.GitUse{Provider: "github", Repository: "acme/shop", Project: "other"}); err == nil {
		t.Error("an approval reached another project")
	}
	for method, endpoint := range map[string]string{"PUT": "/repos/acme/shop/contents/x", "POST": "/repos/acme/shop/git/refs", "PATCH": "/repos/acme/shop/git/refs/heads/main", "DELETE": "/repos/acme/shop/actions/runs/1"} {
		if _, err := f.s.githubBuildRequest(ctx, method, endpoint, nil, use); err == nil {
			t.Error("background work wrote to a repository:", method, endpoint)
		}
	}
	if sent := f.sent(); len(sent) != 0 {
		t.Fatal("refused requests were sent", sent)
	}
}

func TestGitLabCommitMustBeOnTheBuildBranch(t *testing.T) {
	db := sourceDatabase(t)
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		refs := r.URL.Query()["refs[]"]
		if !strings.HasSuffix(r.URL.Path, "/repository/merge_base") || len(refs) != 2 || refs[0] != "release/1" {
			t.Error("unexpected request", r.URL)
		}
		write(w, 200, map[string]string{"id": gitOlder})
	}))
	defer remote.Close()
	s := &Server{Store: db, gitlabAPIURL: remote.URL, gitlabHTTP: remote.Client(), gitlabTestCredentials: func(context.Context) (map[string][]byte, error) {
		return map[string][]byte{"token": []byte("shared-token")}, nil
	}}
	c := buildConfig{Provider: "gitlab", Project: "demo", Environment: "development", Repository: "group/nested/app", Branch: "release/1"}
	for commit, want := range map[string]bool{gitOlder: true, gitForked: false} {
		if got, err := s.commitOnBranch(asAdmin(context.Background()), c, commit); err != nil || got != want {
			t.Error(commit, got, err)
		}
	}
}

// Someone who deploys can find the connection of an allowed repository without
// seeing anything else about it.
func TestProjectConnectionsListOnlyWhatTheProjectMayUse(t *testing.T) {
	f := newGitAccessFixture(t)
	const list = "/git/project-connections?project=demo&environment=development"
	named := f.call(f.admin, "POST", "/git/connections", map[string]any{"name": "shared", "provider": "github", "auth_kind": "token", "token": "shared-token"}, 201)["id"].(string)
	if items := f.call(f.developer, "GET", list, nil, 200)["items"].([]any); len(items) != 0 {
		t.Fatal("nothing is approved yet", items)
	}
	f.call(f.admin, "POST", "/settings/git-access/repositories", map[string]any{"connection_id": named, "repository": "acme/shop", "project": "demo"}, 201)
	items := f.call(f.developer, "GET", list, nil, 200)["items"].([]any)
	if len(items) != 1 || string(store.JSON(items[0])) != `{"any_repository":false,"id":"`+named+`","name":"shared","provider":"github","repositories":["acme/shop"]}` {
		t.Fatal(items)
	}
	f.call(f.developer, "GET", "/git/project-connections?project=other&environment=development", nil, 403)
	f.call(f.developer, "POST", "/builds", f.build("shop", "acme/shop", map[string]any{"connection_id": named, "provider": "github"}), 201)
}

// Using an allowed repository does not approve it. Once an administrator takes it
// back, only what is connected already goes on.
func TestRemovedRepositoryEndsNewUses(t *testing.T) {
	f := newGitAccessFixture(t)
	ctx := context.Background()
	allowed := f.call(f.admin, "POST", "/settings/git-access/repositories", map[string]any{"connection_id": "github-default", "repository": "acme/tools", "project": "demo"}, 201)["id"].(string)
	source := map[string]any{"repository": "acme/tools", "branch": "main", "path": "hakopod.toml", "auto_deploy": false, "expected_source_revision": 0}
	f.call(f.developer, "PUT", "/applications/"+f.app+"/source", source, 200)
	imported := map[string]any{"project": "demo", "environment": "development", "provider": "github", "repository": "acme/tools", "branch": "main", "path": "hakopod.toml"}
	plan := f.call(f.developer, "POST", "/sources/plan", imported, 200)
	f.call(f.developer, "POST", "/sources/deploy", map[string]any{"review_token": plan["review_token"]}, 202)
	var importedApp string
	if err := f.s.Store.Pool.QueryRow(ctx, "SELECT id FROM applications WHERE name='imported'").Scan(&importedApp); err != nil {
		t.Fatal(err)
	}
	f.call(f.developer, "POST", "/builds", f.build("saved", "acme/tools", nil), 201)
	installed := f.call(f.developer, "POST", "/builds", f.build("running", "acme/tools", nil), 201)["id"].(string)

	f.call(f.admin, "DELETE", "/settings/git-access/repositories/"+allowed, nil, 200)
	for name, token := range map[string]string{"developer": f.developer, "project administrator": f.project, "CLI": f.cli} {
		t.Log(name)
		f.call(token, "POST", "/builds", f.build("another", "acme/tools", nil), 403)
		f.call(token, "POST", "/builds/detect", f.build("another", "acme/tools", nil), 403)
		f.call(token, "POST", "/sources/plan", imported, 403)
		if items := f.call(token, "GET", "/git/project-connections?project=demo&environment=development", nil, 200)["items"].([]any); len(items) != 0 {
			t.Error("the repository is still offered", items)
		}
	}
	// The application that is connected keeps its source, also in the background,
	// and its branch can change. No other application gains anything by that.
	f.call(f.developer, "POST", "/applications/"+importedApp+"/source/plan", map[string]any{}, 200)
	source["branch"], source["expected_source_revision"] = "next", 1
	f.call(f.developer, "PUT", "/applications/"+f.app+"/source", source, 200)
	for application, want := range map[string]bool{"shop": true, "imported": true, "saved": false, "": false} {
		use := store.GitUse{Provider: "github", Repository: "acme/tools", Project: "demo", Environment: "development", Application: application}
		if access, err := f.s.Store.GitAccess(ctx, f.s.Store.Pool, nil, use); err != nil || access.Read != want {
			t.Errorf("application %q reads the repository: %v %v", application, access, err)
		}
	}

	// An administrator who installs a build or saves a source approves it.
	f.call(f.admin, "POST", "/builds/"+installed+"/install", map[string]any{"expected_config_revision": 1}, 200)
	f.call(f.developer, "POST", "/builds", f.build("another", "acme/tools", nil), 201)
	source["expected_source_revision"] = 2
	f.call(f.admin, "PUT", "/applications/"+f.app+"/source", source, 200)
	// A later change of someone else keeps that approval.
	source["expected_source_revision"], source["branch"] = 3, "main"
	f.call(f.developer, "PUT", "/applications/"+f.app+"/source", source, 200)
	var approver string
	if err := f.s.Store.Pool.QueryRow(ctx, "SELECT i.name FROM application_sources s JOIN identities i ON i.id=s.repository_approved_by WHERE s.application_id=$1", f.app).Scan(&approver); err != nil || approver != "Owner" {
		t.Error("approver of the source", approver, err)
	}
}

// A push that does not build leaves a trace that the project can see.
func TestIgnoredPushIsVisible(t *testing.T) {
	f := newGitAccessFixture(t)
	ctx := context.Background()
	f.call(f.admin, "POST", "/settings/git-access/repositories", map[string]any{"connection_id": "github-default", "repository": "acme/shop", "project": "demo"}, 201)
	id := f.call(f.admin, "POST", "/builds", f.build("shop", "acme/shop", map[string]any{"auto_build": true, "auto_deploy": true}), 201)["id"].(string)
	revision := map[string]any{"expected_config_revision": 1}
	f.call(f.admin, "POST", "/builds/"+id+"/install", revision, 200)
	run := int64(700)
	push := func(commit, repository string) {
		t.Helper()
		run++
		body := store.JSON(map[string]any{"action": "completed", "repository": map[string]any{"full_name": repository}, "workflow_run": map[string]any{"id": run, "name": "Hakopod build " + id, "event": "push", "head_sha": commit, "head_branch": "main", "conclusion": "success"}})
		if err := f.s.enqueueBuildWebhook(ctx, "workflow_run", body, store.NewID()); err != nil {
			t.Fatal(err)
		}
	}
	count := func(query string) (n int) {
		t.Helper()
		if err := f.s.Store.Pool.QueryRow(ctx, query).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	push(gitHead, "acme/shop")
	if build := f.call(f.developer, "GET", "/builds/"+id, nil, 200); build["ignored_push_at"] != nil || count("SELECT count(*) FROM build_runs") != 1 {
		t.Fatal("an installed build ignored a push", build)
	}

	// What the upgrade does to a build that nobody with the permission installed.
	if _, err := f.s.Store.Pool.Exec(ctx, "UPDATE build_configs SET installed_revision=0,installed_commit='',repository_approved_by='',approval_ended_at=now() WHERE id=$1", id); err != nil {
		t.Fatal(err)
	}
	push(gitHead, "acme/shop")
	push(gitForked, "someone/else")
	push(gitOlder, "acme/shop")
	list := f.call(f.developer, "GET", "/builds?project=demo&environment=development", nil, 200)["items"].([]any)
	for _, build := range []map[string]any{f.call(f.developer, "GET", "/builds/"+id, nil, 200), list[0].(map[string]any)} {
		if build["approval_ended_at"] == nil || build["ignored_push_at"] == nil || build["ignored_push_commit"] != gitOlder {
			t.Error("the project cannot see why its push did not build", build)
		}
	}
	if count("SELECT count(*) FROM build_runs") != 1 || count("SELECT count(*) FROM audit_events WHERE action='build.push.ignored'") != 1 {
		t.Error("an ignored push must be recorded, once in the audit log")
	}
	review := f.call(f.admin, "GET", "/settings/git-access", nil, 200)["builds_to_review"].([]any)
	if len(review) != 1 || review[0].(map[string]any)["id"] != id || review[0].(map[string]any)["stopped"] != true {
		t.Error("the stopped build is not listed for review", review)
	}
	// A changed configuration is still stopped. Nobody can set these fields.
	changed := f.call(f.developer, "PUT", "/builds/"+id, f.build("shop", "acme/shop", map[string]any{"auto_build": true, "auto_deploy": true, "expected_config_revision": 1}), 200)
	if changed["approval_ended_at"] == nil || changed["ignored_push_commit"] != gitOlder {
		t.Error("an edit hid that the build is stopped", changed)
	}
	f.call(f.developer, "PUT", "/builds/"+id, f.build("shop", "acme/shop", map[string]any{"approval_ended_at": nil, "expected_config_revision": 2}), 400)
	revision["expected_config_revision"] = 2
	installed := f.call(f.admin, "POST", "/builds/"+id+"/install", revision, 200)["config"].(map[string]any)
	if stored := f.call(f.developer, "GET", "/builds/"+id, nil, 200); installed["approval_ended_at"] != nil || stored["approval_ended_at"] != nil || stored["ignored_push_at"] != nil {
		t.Error("the installation did not clear the notice", installed, stored)
	}
	if review = f.call(f.admin, "GET", "/settings/git-access", nil, 200)["builds_to_review"].([]any); len(review) != 0 {
		t.Error("an installed build stayed in the list", review)
	}
	push(gitHead, "acme/shop")
	if count("SELECT count(*) FROM build_runs") != 2 {
		t.Error("the build did not start again")
	}

	// Without a proven second factor an administrator can install a build whose
	// repository the project may use, but approves nothing and ends no approval.
	approved := "SELECT count(*) FROM build_configs WHERE repository_approved_by<>''"
	if _, err := f.s.Store.Pool.Exec(ctx, "UPDATE identities SET totp_secret='\\x00' WHERE admin"); err != nil {
		t.Fatal(err)
	}
	f.call(f.admin, "POST", "/builds/"+id+"/install", revision, 200)
	if count(approved) != 1 {
		t.Error("an unproven installation ended the approval of the repository")
	}
	if _, err := f.s.Store.Pool.Exec(ctx, "UPDATE build_configs SET repository_approved_by=''"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.Store.Pool.Exec(ctx, "DELETE FROM git_allowed_repositories"); err != nil {
		t.Fatal(err)
	}
	f.call(f.admin, "POST", "/builds/"+id+"/install", revision, 403)
	if _, err := f.s.Store.Pool.Exec(ctx, "INSERT INTO git_allowed_repositories(id,connection_id,repository,project,created_by) SELECT 'allowed',connection_id,'acme/shop',project,created_by FROM build_configs WHERE id=$1", id); err != nil {
		t.Fatal(err)
	}
	f.call(f.admin, "POST", "/builds/"+id+"/install", revision, 200)
	if count(approved) != 0 {
		t.Error("an unproven installation approved the repository")
	}
}

func TestGitLabIgnoredPushIsVisible(t *testing.T) {
	f := newGitAccessFixture(t)
	ctx := context.Background()
	f.s.gitlabTestCredentials = f.s.githubTestCredentials
	id := f.call(f.admin, "POST", "/builds", f.build("shop", "acme/shop", map[string]any{"provider": "gitlab", "auto_build": true}), 201)["id"].(string)
	body := store.JSON(map[string]any{"object_kind": "pipeline", "project": map[string]any{"path_with_namespace": "Acme/Shop"}, "object_attributes": map[string]any{"id": 9, "sha": gitHead, "ref": "main", "source": "push", "status": "success"}})
	for range 2 {
		if err := f.s.enqueueGitLabBuildWebhook(ctx, body, store.NewID()); err != nil {
			t.Fatal(err)
		}
	}
	if build := f.call(f.developer, "GET", "/builds/"+id, nil, 200); build["ignored_push_commit"] != gitHead {
		t.Error("the ignored pipeline is not shown", build)
	}
	if _, err := f.s.Store.Pool.Exec(ctx, "UPDATE build_configs SET installed_revision=revision WHERE id=$1", id); err != nil {
		t.Fatal(err)
	}
	if err := f.s.enqueueGitLabBuildWebhook(ctx, body, store.NewID()); err != nil {
		t.Fatal(err)
	}
	var runs, audited int
	if err := f.s.Store.Pool.QueryRow(ctx, "SELECT (SELECT count(*) FROM build_runs),(SELECT count(*) FROM audit_events WHERE action='build.push.ignored')").Scan(&runs, &audited); err != nil || runs != 1 || audited != 1 {
		t.Error("runs, audit entries:", runs, audited, err)
	}
}
