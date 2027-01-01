package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hakopod/hakopod/internal/models"
	"github.com/hakopod/hakopod/internal/spec"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const modelTestDigest = "7df6b6e09427a769808717c0a93cadc4ae99ed4eb8bf5ca557c90846becea435"

type modelFixture struct {
	*testing.T
	db    *Store
	admin Principal
	ctx   context.Context
}

func newModelFixture(t *testing.T) modelFixture {
	t.Helper()
	db := isolatedDatabase(t)
	db.ModelKeySecret = []byte(strings.Repeat("k", 32))
	db.ProtectedDomains = []string{"apps.example.test", "hakopod.example.test"}
	f := modelFixture{t, db, bootstrapPrincipal(t, db), context.Background()}
	f.exec("INSERT INTO environments(project,name) VALUES('demo','production'); INSERT INTO projects(name) VALUES('other'); INSERT INTO environments(project,name) VALUES('other','development')")
	return f
}

func (f modelFixture) exec(query string, args ...any) {
	f.Helper()
	if _, err := f.db.Pool.Exec(f.ctx, query, args...); err != nil {
		f.Fatal(err)
	}
}

func (f modelFixture) must(err error) {
	f.Helper()
	if err != nil {
		f.Fatal(err)
	}
}

func (f modelFixture) fails(err, want error, text string) {
	f.Helper()
	if !errors.Is(err, want) || !strings.Contains(err.Error(), text) {
		f.Fatalf("error = %v, want %v containing %q", err, want, text)
	}
}

func (f modelFixture) count(query string, args ...any) (n int) {
	f.Helper()
	f.must(f.db.Pool.QueryRow(f.ctx, "SELECT count(*) FROM "+query, args...).Scan(&n))
	return n
}

func (f modelFixture) spec(app spec.Application) spec.Application {
	f.Helper()
	normalized, err := spec.Normalize(app)
	f.must(err)
	return normalized
}

// key is a machine credential for one environment.
func (f modelFixture) key(project, environment string, permissions ...string) Principal {
	f.Helper()
	_, raw, err := f.db.CreateKey(f.ctx, f.admin, KeyInput{Name: "scoped", Project: project, Environment: environment, Permissions: permissions, ExpiresAt: time.Now().Add(time.Hour)})
	f.must(err)
	p, err := f.db.Authenticate(f.ctx, raw)
	f.must(err)
	return p
}

func (f modelFixture) gatewaySpec(public bool, marker string) spec.Application {
	service := spec.Service{Image: "example.test/gateway@sha256:" + strings.Repeat("a", 64), Port: models.GatewayPort, Public: public, Args: []string{marker}}
	app := spec.Application{Name: models.GatewayApplication, Services: map[string]spec.Service{models.GatewayService: service}}
	if public {
		app.Domains = map[string]string{"models.apps.example.test": models.GatewayService}
	}
	return f.spec(app)
}

func (f modelFixture) request(project, environment, name string, served int64) ModelAcceptance {
	gateway := f.gatewaySpec(false, "first")
	return ModelAcceptance{
		Model:   models.Model{Project: project, Environment: environment, Name: name, Selection: models.Selection{CatalogID: "qwen3-0.6b", Quant: "q4", Reference: "qwen3:0.6b", Digest: modelTestDigest, Kind: "chat", Context: served, Accelerator: models.AcceleratorCPU}},
		Spec:    f.spec(spec.Application{Name: "model-" + name, Services: map[string]spec.Service{models.EngineService: {Image: "ollama/ollama@sha256:" + strings.Repeat("b", 64), Port: models.EnginePort, Env: map[string]string{"OLLAMA_CONTEXT_LENGTH": time.Duration(served).String()}, Volume: &spec.Volume{MountPath: "/models", SizeGiB: 2}}}}),
		Gateway: &gateway,
	}
}

func (f modelFixture) deployModel(project, environment, name string) models.Model {
	f.Helper()
	m, err := f.db.AcceptModel(f.ctx, f.admin, f.request(project, environment, name, 4096), "deploy-model-"+name)
	f.must(err)
	return m
}

// work finishes every queued deployment the way the worker does. Deployments of
// the named applications fail.
func (f modelFixture) work(failing ...string) {
	f.Helper()
	for {
		c, err := f.db.Claim(f.ctx)
		f.must(err)
		if c == nil {
			return
		}
		status := "succeeded"
		if c.Deployment.CancelRequested {
			status = "cancelled"
		} else if contains(failing, c.App.Name) {
			status = "failed"
		}
		err = c.Finish(f.ctx, status, "", map[string]any{"status": "healthy"})
		c.Release()
		f.must(err)
	}
}

func (f modelFixture) claim(id string) ModelClaim {
	f.Helper()
	f.exec("UPDATE models SET next_attempt_at=now()-interval '1 hour' WHERE id=$1", id)
	c, err := f.db.ClaimModel(f.ctx)
	f.must(err)
	if c.Model.ID != id {
		f.Fatalf("claimed %s instead of %s", c.Model.Name, id)
	}
	return c
}

func (f modelFixture) step(id string, r ModelResult) {
	f.Helper()
	f.must(f.db.RecordModel(f.ctx, f.claim(id), r))
}

func (f modelFixture) publish(id string) {
	f.Helper()
	f.step(id, ModelResult{Status: models.StatusPublishing, Published: true, WeightsCached: true})
	f.step(id, ModelResult{Status: models.StatusReady, Published: true, WeightsCached: true, Observed: true})
}

func (f modelFixture) model(id string) models.Model {
	f.Helper()
	m, err := f.db.Model(f.ctx, f.admin, id)
	f.must(err)
	return m
}

// client is an ordinary application whose web service calls the given models.
func (f modelFixture) client(name string, names ...string) spec.Application {
	web := spec.Service{Image: "python:3.13-alpine", Port: 8080}
	if len(names) > 0 {
		web.Bindings = map[string]spec.Binding{"OPENAI_BASE_URL": {ModelGateway: "url"}, "OPENAI_API_KEY": {ModelGateway: "key", Models: names}}
	}
	return f.spec(spec.Application{Name: name, Services: map[string]spec.Service{"web": web}})
}

func (f modelFixture) accept(p Principal, environment string, next spec.Application, expected int64) (Deployment, error) {
	return f.db.Accept(f.ctx, p, "demo", environment, next, expected, "client-"+NewID())
}

func (f modelFixture) applicationKey(applicationID string) *models.Key {
	f.Helper()
	_, k, err := f.db.ModelApplication(f.ctx, applicationID, f.client("any", "any"))
	f.must(err)
	return k
}

func TestAcceptModelCreatesModelAndOneGateway(t *testing.T) {
	f := newModelFixture(t)
	g, err := f.db.ModelGateway(f.ctx)
	if err != nil || g.Status != "absent" {
		t.Fatal(g, err)
	}
	in := f.request("demo", "development", "qwen", 4096)
	developer := f.key("demo", "development", "deployments:read", "deployments:write")
	_, err = f.db.AcceptModel(f.ctx, developer, in, "first-model-key")
	f.fails(err, ErrForbidden, "administrator must deploy the first model")
	missing := in
	missing.Gateway = nil
	_, err = f.db.AcceptModel(f.ctx, f.admin, missing, "first-model-key")
	f.fails(err, ErrConflict, "plan the model again")
	public := f.gatewaySpec(true, "first")
	missing.Gateway = &public
	_, err = f.db.AcceptModel(f.ctx, f.admin, missing, "first-model-key")
	f.fails(err, ErrInput, "private")
	if f.count("applications")+f.count("models")+f.count("projects WHERE name='model-gateway'") != 0 {
		t.Fatal("a refused model left records behind")
	}

	m, err := f.db.AcceptModel(f.ctx, f.admin, in, "first-model-key")
	f.must(err)
	if m.Status != models.StatusDeploying || m.Desired != "running" || m.Revision != 1 || m.Published || m.Application != "model-qwen" || m.Engine != "ollama" || !reflect.DeepEqual(m.Selection, in.Model.Selection) {
		t.Fatalf("%+v", m)
	}
	g, err = f.db.ModelGateway(f.ctx)
	if err != nil || g.Status != "deploying" || g.Public || g.ApplicationID == "" {
		t.Fatal(g, err)
	}
	a, err := f.db.FindApplication(f.ctx, models.GatewayProject, models.GatewayEnvironment, models.GatewayApplication)
	if err != nil || a.ID != g.ApplicationID || a.Revision != 1 {
		t.Fatal(a.ID, err)
	}
	for id, want := range map[string]string{m.ApplicationID: "engine", g.ApplicationID: "gateway", NewID(): ""} {
		if role, key, err := f.db.ModelApplication(f.ctx, id, a.Spec); err != nil || role != want || key != nil {
			t.Fatal(role, want, key, err)
		}
	}
	if f.count("audit_events WHERE action='model.deploy' AND resource=$1", m.ID) != 1 || f.count("audit_events WHERE action='model-gateway.create'") != 1 {
		t.Fatal("audit")
	}

	// Replays, including one planned again after the gateway exists.
	again := in
	again.Gateway = nil
	for _, idem := range []string{"first-model-key", "another-idem-key"} {
		replay, err := f.db.AcceptModel(f.ctx, f.admin, again, idem)
		if err != nil || replay.ID != m.ID || replay.Revision != 1 {
			t.Fatal(replay, err)
		}
	}
	changed := in
	changed.Model.Selection.Context = 8192
	_, err = f.db.AcceptModel(f.ctx, f.admin, changed, "first-model-key")
	f.fails(err, ErrConflict, "idempotency key reused")
	_, err = f.db.AcceptModel(f.ctx, f.admin, changed, "changed-model-key")
	f.fails(err, ErrConflict, "named qwen already exists")
	elsewhere := f.request("other", "development", "qwen", 4096)
	_, err = f.db.AcceptModel(f.ctx, f.admin, elsewhere, "elsewhere-model")
	f.fails(err, ErrConflict, "choose another name")
	if f.count("models") != 1 || f.count("applications") != 2 || f.count("deployments") != 2 {
		t.Fatal("a replay changed state")
	}

	// Once the gateway exists, project permission is enough, but only there.
	second, err := f.db.AcceptModel(f.ctx, developer, f.request("demo", "development", "second", 4096), "second-model-key")
	f.must(err)
	_, err = f.db.AcceptModel(f.ctx, developer, f.request("other", "development", "third", 4096), "third-model-key")
	f.fails(err, ErrForbidden, "")
	invalid := f.request("demo", "development", "third", 4096)
	invalid.Model.Name = "Bad_Name"
	_, err = f.db.AcceptModel(f.ctx, developer, invalid, "invalid-model-key")
	f.fails(err, ErrInput, "model name")
	if second.ID == m.ID || f.count("model_gateway") != 1 {
		t.Fatal("second model")
	}
}

func TestConcurrentFirstModelsCreateOneGateway(t *testing.T) {
	f := newModelFixture(t)
	requests := []ModelAcceptance{f.request("demo", "development", "one", 4096), f.request("other", "development", "two", 4096), f.request("demo", "production", "three", 4096), f.request("other", "development", "one", 4096)}
	errs := make([]error, len(requests))
	var group sync.WaitGroup
	for i, in := range requests {
		group.Add(1)
		go func() {
			defer group.Done()
			_, errs[i] = f.db.AcceptModel(f.ctx, f.admin, in, "concurrent-"+in.Model.Project+in.Model.Name)
		}()
	}
	group.Wait()
	f.must(errs[1])
	f.must(errs[2])
	if (errs[0] == nil) == (errs[3] == nil) {
		t.Fatal("exactly one project may take the name", errs)
	}
	for _, err := range []error{errs[0], errs[3]} {
		if err != nil {
			f.fails(err, ErrConflict, "choose another name")
		}
	}
	if f.count("model_gateway") != 1 || f.count("applications WHERE project='model-gateway'") != 1 || f.count("models") != 3 || f.count("applications") != 4 {
		t.Fatal("duplicate gateway or model")
	}
}

func TestModelLeasesProgressAndTransitions(t *testing.T) {
	f := newModelFixture(t)
	m := f.deployModel("demo", "development", "qwen")
	first, err := f.db.ClaimModel(f.ctx)
	if err != nil || first.Model.ID != m.ID || first.Lease == "" {
		t.Fatal(first, err)
	}
	if _, err = f.db.ClaimModel(f.ctx); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatal("leased twice", err)
	}
	f.exec("UPDATE models SET lease_until=clock_timestamp()+interval '5 seconds'")
	f.must(f.db.RecordModelProgress(f.ctx, first, models.Progress{CompletedBytes: 5, TotalBytes: 10}))
	if f.count("models WHERE lease_until>clock_timestamp()+interval '100 seconds' AND completed_bytes=5 AND total_bytes=10") != 1 {
		t.Fatal("progress did not extend the lease")
	}
	f.exec("UPDATE models SET lease_until=clock_timestamp()-interval '1 second'")
	second, err := f.db.ClaimModel(f.ctx)
	f.must(err)
	f.fails(f.db.RecordModelProgress(f.ctx, first, models.Progress{}), ErrConflict, "took it over")
	f.fails(f.db.RecordModel(f.ctx, first, ModelResult{Status: models.StatusLoading}), ErrConflict, "took it over")
	for _, r := range []ModelResult{{Status: models.StatusReady}, {Status: models.StatusStopped}, {Status: models.StatusDeleted}, {Status: "invented"}, {}, {Status: models.StatusError}, {Status: models.StatusLoading, ErrorCode: "invented"}, {Status: models.StatusLoading, Next: 48 * time.Hour}} {
		f.fails(f.db.RecordModel(f.ctx, second, r), ErrInput, "")
	}
	f.must(f.db.RecordModel(f.ctx, second, ModelResult{Status: models.StatusError, ErrorCode: models.ErrDownloadFailed, Message: "cause", NextStep: "step", Progress: models.Progress{CompletedBytes: 6, TotalBytes: 10}, Attempts: 2, Next: time.Minute, Observed: true}))
	m = f.model(m.ID)
	if m.Status != models.StatusError || m.ErrorCode != models.ErrDownloadFailed || m.Message != "cause" || m.NextStep != "step" || m.Progress.CompletedBytes != 6 || m.Attempts != 2 || m.ObservedAt == nil || time.Until(*m.NextAttemptAt) < 30*time.Second {
		t.Fatalf("%+v", m)
	}
	f.fails(f.db.RecordModel(f.ctx, second, ModelResult{Status: models.StatusLoading}), ErrConflict, "")
}

func TestRetryModel(t *testing.T) {
	f := newModelFixture(t)
	m := f.deployModel("demo", "development", "qwen")
	_, err := f.db.RetryModel(f.ctx, f.admin, m.ID, ModelRetry{AcceptDigest: modelTestDigest})
	f.fails(err, ErrConflict, "only after the model changed")
	_, err = f.db.RetryModel(f.ctx, f.admin, m.ID, ModelRetry{AcceptDigest: "sha256:x"})
	f.fails(err, ErrInput, "digest")
	f.work("model-qwen")
	f.step(m.ID, ModelResult{Status: models.StatusError, ErrorCode: models.ErrDeployFailed, Attempts: 5, Next: time.Hour})
	m, err = f.db.RetryModel(f.ctx, f.admin, m.ID, ModelRetry{})
	if err != nil || m.Status != models.StatusDeploying || m.Attempts != 0 || m.ErrorCode != "" || m.Revision != 1 {
		t.Fatal(m, err)
	}
	if f.count("deployments WHERE application_id=$1 AND status='queued'", m.ApplicationID) != 1 {
		t.Fatal("a failed engine deployment was not accepted again")
	}
	if _, err = f.db.RetryModel(f.ctx, f.admin, m.ID, ModelRetry{}); err != nil || f.count("deployments WHERE application_id=$1", m.ApplicationID) != 2 {
		t.Fatal("repeated retry deployed again", err)
	}
	f.work()
	f.step(m.ID, ModelResult{Status: models.StatusError, ErrorCode: models.ErrUpstreamChanged, Attempts: 1})
	digest := strings.Repeat("c", 64)
	stale := f.claim(m.ID)
	m, err = f.db.RetryModel(f.ctx, f.admin, m.ID, ModelRetry{AcceptDigest: digest})
	if err != nil || m.Selection.Digest != digest || m.Revision != 2 || f.count("deployments WHERE application_id=$1", m.ApplicationID) != 2 {
		t.Fatal(m, err)
	}
	f.fails(f.db.RecordModel(f.ctx, stale, ModelResult{Status: models.StatusLoading}), ErrConflict, "")
	reader := f.key("demo", "development", "deployments:read")
	_, err = f.db.RetryModel(f.ctx, reader, m.ID, ModelRetry{})
	f.fails(err, ErrForbidden, "")
	if f.count("audit_events WHERE action='model.retry'") != 3 {
		t.Fatal("audit")
	}
}

func TestRetryModelApprovesAnotherSize(t *testing.T) {
	f := newModelFixture(t)
	request := f.request("demo", "development", "qwen", 4096)
	request.Model.Selection.MemoryMiB, request.Model.Selection.Node = 1024, "node-a"
	engine := request.Spec.Services[models.EngineService]
	engine.Resources = &spec.Resources{MemoryRequest: "1Gi", MemoryLimit: "1Gi"}
	request.Spec.Services[models.EngineService] = engine
	request.Spec = f.spec(request.Spec)
	m, err := f.db.AcceptModel(f.ctx, f.admin, request, "deploy-qwen")
	f.must(err)
	f.work()
	found := strings.Repeat("c", 64)
	f.fails(f.db.RecordModel(f.ctx, f.claim(m.ID), ModelResult{Status: models.StatusError, ErrorCode: models.ErrUpstreamChanged, UpstreamDigest: "latest"}), ErrInput, "")
	f.exec("UPDATE models SET lease='',lease_until=NULL")
	f.step(m.ID, ModelResult{Status: models.StatusError, ErrorCode: models.ErrUpstreamChanged, UpstreamDigest: found, Progress: models.Progress{CompletedBytes: 50, TotalBytes: 100}})
	if got := f.model(m.ID); got.UpstreamDigest != found {
		t.Fatalf("%+v", got)
	}
	m, err = f.db.RetryModel(f.ctx, f.admin, m.ID, ModelRetry{AcceptDigest: found, DownloadBytes: 2 << 30, MemoryMiB: 3072})
	f.must(err)
	if m.Selection.Digest != found || m.Selection.DownloadBytes != 2<<30 || m.Selection.MemoryMiB != 3072 || m.UpstreamDigest != "" || m.Progress != (models.Progress{}) || m.Status != models.StatusDeploying {
		t.Fatalf("%+v", m)
	}
	app, err := f.db.Application(f.ctx, m.ApplicationID)
	f.must(err)
	if r := app.Spec.Services[models.EngineService].Resources; app.Revision != 2 || r.MemoryRequest != "3Gi" || r.MemoryLimit != "3Gi" {
		t.Fatalf("the engine kept its memory: revision %d %+v", app.Revision, r)
	}
	f.work()
	// A smaller download keeps the memory, so the engine is not replaced.
	f.step(m.ID, ModelResult{Status: models.StatusError, ErrorCode: models.ErrUpstreamChanged, UpstreamDigest: modelTestDigest})
	m, err = f.db.RetryModel(f.ctx, f.admin, m.ID, ModelRetry{AcceptDigest: modelTestDigest, DownloadBytes: 1 << 30, MemoryMiB: 2048})
	if err != nil || m.Selection.MemoryMiB != 3072 || f.count("deployments WHERE application_id=$1", m.ApplicationID) != 2 {
		t.Fatal(m, err)
	}
	// The digest belongs to its error and is not kept with another one.
	f.step(m.ID, ModelResult{Status: models.StatusError, ErrorCode: models.ErrLoadFailed, UpstreamDigest: found})
	if got := f.model(m.ID); got.UpstreamDigest != "" {
		t.Fatal(got.UpstreamDigest)
	}
}

// Both requests were checked before either was saved. Only one may pass.
func TestConcurrentModelsAreNotPlacedTwice(t *testing.T) {
	f := newModelFixture(t)
	f.deployModel("demo", "development", "first")
	place := func(project, name, node string, reserved []models.Reservation) error {
		request := f.request(project, "development", name, 4096)
		request.Model.Selection.MemoryMiB, request.Model.Selection.CPURequest, request.Model.Selection.Node, request.Reserved = 4096, "2", node, reserved
		_, err := f.db.AcceptModel(f.ctx, f.admin, request, "place-model-"+name)
		return err
	}
	var wait sync.WaitGroup
	errs := make([]error, 6)
	projects := []string{"demo", "other"}
	for i := range errs {
		wait.Go(func() { errs[i] = place(projects[i%2], "model-"+string(rune('a'+i)), "node-a", nil) })
	}
	wait.Wait()
	placed := 0
	for _, err := range errs {
		if err == nil {
			placed++
		} else if !errors.Is(err, ErrModelPlacement) || !errors.Is(err, ErrConflict) {
			t.Fatal(err)
		}
	}
	if placed != 1 || f.count("models") != 2 || f.count("applications WHERE name LIKE 'model-model-%'") != 1 {
		t.Fatal("placed", placed)
	}
	f.must(place("demo", "elsewhere", "node-b", nil))
	reserved, err := f.db.ModelReservations(f.ctx)
	f.must(err)
	var onA []models.Reservation
	for _, r := range reserved {
		if r.Node == "node-a" {
			onA = append(onA, r)
		}
	}
	if len(reserved) != 3 || len(onA) != 1 || onA[0].MemoryBytes != 4<<30 || onA[0].CPUMillis != 2000 || onA[0].ApplicationID == "" {
		t.Fatalf("%+v", reserved)
	}
	f.must(place("other", "second", "node-a", reserved))
	// A stopped model gives its memory back.
	f.exec("UPDATE models SET desired='stopped',status='stopped' WHERE name='second'")
	if reserved, err = f.db.ModelReservations(f.ctx); err != nil || len(reserved) != 3 {
		t.Fatal(reserved, err)
	}
}

// One project may not use up the gateway's configuration, and nothing may stop
// a removal.
func TestGatewayBudgetRefusesAdditionsOnly(t *testing.T) {
	f := newModelFixture(t)
	m := f.deployModel("demo", "development", "one")
	two := f.deployModel("demo", "development", "two")
	first, _, err := f.db.CreateModelKey(f.ctx, f.admin, m.ID, "first", 0)
	f.must(err)
	other, spare := f.deployModel("other", "development", "other-one"), f.deployModel("other", "development", "other-two")
	// fill adds a project's keys until one more would be refused.
	fill := func(kind, project string, access bool) (n int) {
		model, names := two.ID, "{one,two}"
		if project == "other" {
			model, names = other.ID, "{other-one}"
		}
		for {
			if n > 400 {
				f.Fatal("the budget never fills")
			}
			tx, err := f.db.Pool.Begin(f.ctx)
			f.must(err)
			id := kind + NewID()
			if access {
				_, err = tx.Exec(f.ctx, "INSERT INTO model_keys(id,kind,name,model_id,key_hash,requests_per_minute) VALUES(md5($2),'access','n',$1,md5($2)||md5($2),$3)", model, id, n+1000*len(project))
			} else {
				_, err = tx.Exec(f.ctx, "INSERT INTO applications(id,project,environment,name,spec) VALUES($1,$2,'development',$1,'{}')", id, project)
				f.must(err)
				_, err = tx.Exec(f.ctx, "INSERT INTO model_keys(id,kind,name,application_id,models,key_hash,sealed_key) VALUES(md5($1),'application','n',$1,$2,md5($1)||md5($1),'x')", id, names)
			}
			f.must(err)
			if checkGatewayBudget(f.ctx, tx, project, access) != nil {
				f.must(tx.Rollback(f.ctx))
				return n
			}
			f.must(tx.Commit(f.ctx))
			n++
		}
	}
	// The first project stops where the room of others begins, and the other
	// project can use that room.
	accessKeys := fill("access", "demo", true)
	_, _, err = f.db.CreateModelKey(f.ctx, f.admin, m.ID, "too many", 7)
	f.fails(err, ErrConflict, "kept for other projects")
	accessKeys += fill("access", "other", true)
	_, _, err = f.db.CreateModelKey(f.ctx, f.admin, spare.ID, "too many", 7)
	f.fails(err, ErrConflict, "delete access keys")
	if f.count("model_keys WHERE model_id=$1", m.ID) != 1 {
		t.Fatal("a refused key was saved")
	}
	// Applications still connect, up to the whole budget.
	shop, err := f.accept(f.admin, "development", f.client("shop", "one"), 0)
	f.must(err)
	applications := fill("app", "demo", false)
	_, err = f.accept(f.admin, "development", f.client("late", "one", "two"), 0)
	f.fails(err, ErrConflict, "kept for other projects")
	applications += fill("app", "other", false)
	t.Logf("%d access keys and %d applications", accessKeys, applications)
	_, err = f.accept(f.admin, "development", f.client("late", "one", "two"), 0)
	f.fails(err, ErrConflict, "model gateway")
	if f.count("applications WHERE name='late'") != 0 {
		t.Fatal("a refused application was saved")
	}
	// Even a configuration that is slightly too large only refuses additions.
	f.exec("UPDATE model_keys SET requests_per_minute=99999 WHERE id=(SELECT id FROM model_keys WHERE name='n' AND kind='application' ORDER BY id LIMIT 1)")
	f.exec("UPDATE model_keys SET requests_per_minute=99998 WHERE id=(SELECT id FROM model_keys WHERE name='n' AND kind='application' ORDER BY id DESC LIMIT 1)")
	_, err = f.accept(f.admin, "development", f.client("shop", "one", "two"), shop.Revision)
	f.fails(err, ErrConflict, "model gateway")
	_, err = f.db.AcceptModel(f.ctx, f.admin, f.request("other", "development", "three", 4096), "deploy-model-three")
	f.fails(err, ErrConflict, "model gateway")
	f.work()

	f.must(f.db.DeleteModelKey(f.ctx, f.admin, m.ID, first.ID))
	_, err = f.accept(f.admin, "development", f.client("shop"), shop.Revision)
	f.must(err)
	f.work()
	f.publish(m.ID)
	f.publish(two.ID)
	f.publish(other.ID)
	f.publish(spare.ID)
	published, keys, err := f.db.ModelGatewayInputs(f.ctx)
	f.must(err)
	var routes []models.Route
	for _, m := range published {
		routes = append(routes, models.Route{Name: m.Name, Host: "engine.hp-" + m.ApplicationID + ".svc.cluster.local", Port: models.EnginePort, Model: "hakopod:latest"})
	}
	if _, err = models.GatewayConfig(routes, keys); err != nil || len(routes) != 4 || len(keys) != accessKeys+applications {
		t.Fatal("the configuration cannot be applied", len(routes), len(keys), err)
	}
	if _, err = f.db.Pool.Exec(f.ctx, "DELETE FROM model_keys WHERE name='n' AND kind='application'"); err != nil {
		t.Fatal(err)
	}
	if _, err = f.db.DeleteModel(f.ctx, f.admin, two.ID, "two", "keep", "stop-model-two"); err != nil {
		t.Fatal(err)
	}
	if _, _, err = f.db.CreateModelKey(f.ctx, f.admin, m.ID, "again", 0); err != nil {
		t.Fatal("space was not given back", err)
	}
}

func TestChangeStopRestartAndDeleteModel(t *testing.T) {
	f := newModelFixture(t)
	m := f.deployModel("demo", "development", "qwen")
	f.work()
	f.publish(m.ID)

	change := f.request("demo", "development", "qwen", 8192)
	change.Model.ID, change.Model.Revision, change.ExpectedRevision, change.Gateway = m.ID, 2, 1, nil
	_, err := f.db.AcceptModel(f.ctx, f.admin, change, "change-model-1")
	f.fails(err, ErrConflict, "plan again")
	change.Model.Revision, change.ExpectedRevision = 1, 7
	_, err = f.db.AcceptModel(f.ctx, f.admin, change, "change-model-1")
	f.fails(err, ErrConflict, "current revision is 1")
	change.ExpectedRevision = 1
	quant := change
	quant.Model.Selection.Quant = "q8"
	_, err = f.db.AcceptModel(f.ctx, f.admin, quant, "change-model-1")
	f.fails(err, ErrInput, "quant")
	stale := f.claim(m.ID)
	m, err = f.db.AcceptModel(f.ctx, f.admin, change, "change-model-1")
	if err != nil || m.Revision != 2 || m.Published || m.Status != models.StatusDeploying || m.Selection.Context != 8192 || !m.WeightsCached {
		t.Fatal(m, err)
	}
	f.fails(f.db.RecordModel(f.ctx, stale, ModelResult{Status: models.StatusReady, Published: true}), ErrConflict, "")
	change.Model.Revision, change.ExpectedRevision = 2, 2 // the client's retry, planned again
	if replay, err := f.db.AcceptModel(f.ctx, f.admin, change, "change-model-1"); err != nil || replay.Revision != 2 {
		t.Fatal(replay, err)
	}
	f.work()
	f.publish(m.ID)
	_, _, err = f.db.CreateModelKey(f.ctx, f.admin, m.ID, "laptop", 0)
	f.must(err)

	_, err = f.db.DeleteModel(f.ctx, f.admin, m.ID, "wrong", "keep", "stop-model-1")
	f.fails(err, ErrInput, "confirm")
	_, err = f.db.DeleteModel(f.ctx, f.admin, m.ID, "qwen", "", "stop-model-1")
	f.fails(err, ErrInput, "keep")
	developer := f.key("demo", "development", "deployments:read", "deployments:write")
	_, err = f.db.DeleteModel(f.ctx, developer, m.ID, "qwen", "delete", "stop-model-1")
	f.fails(err, ErrForbidden, "project administrator")
	m, err = f.db.DeleteModel(f.ctx, developer, m.ID, "qwen", "keep", "stop-model-1")
	if err != nil || m.Status != models.StatusStopping || m.Desired != "stopped" || m.Published || f.count("model_keys") != 0 {
		t.Fatal(m, err)
	}
	for _, idem := range []string{"stop-model-1", "stop-model-2"} {
		if again, err := f.db.DeleteModel(f.ctx, f.admin, m.ID, "qwen", "keep", idem); err != nil || again.Revision != m.Revision {
			t.Fatal(again, err)
		}
	}
	a, err := f.db.Application(f.ctx, m.ApplicationID)
	if err != nil || len(a.Spec.Services) != 0 || a.Revision != 3 {
		t.Fatal(a.Revision, err)
	}
	f.work()
	f.step(m.ID, ModelResult{Status: models.StatusStopped, WeightsCached: true})
	f.exec("UPDATE models SET next_attempt_at=now()-interval '1 hour'")
	if _, err = f.db.ClaimModel(f.ctx); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatal("a stopped model is due", err)
	}
	_, _, err = f.db.CreateModelKey(f.ctx, f.admin, m.ID, "laptop", 0)
	f.fails(err, ErrConflict, "start this model")
	_, err = f.db.AcceptModel(f.ctx, f.admin, f.request("demo", "development", "qwen", 8192), "same-name-stopped")
	f.fails(err, ErrConflict, "stopped")

	change.Model.Revision, change.ExpectedRevision = 3, 3
	m, err = f.db.AcceptModel(f.ctx, f.admin, change, "start-model-1")
	if err != nil || m.Desired != "running" || m.Status != models.StatusDeploying {
		t.Fatal(m, err)
	}
	if late, err := f.db.DeleteModel(f.ctx, f.admin, m.ID, "qwen", "keep", "stop-model-1"); err != nil || late.Desired != "running" {
		t.Fatal("a late replay stopped the restarted model", late, err)
	}
	f.work()

	m, err = f.db.DeleteModel(f.ctx, f.admin, m.ID, "qwen", "keep", "stop-model-3")
	f.must(err)
	f.work()
	f.step(m.ID, ModelResult{Status: models.StatusStopped})
	m, err = f.db.DeleteModel(f.ctx, f.admin, m.ID, "qwen", "delete", "delete-model-1")
	if err != nil || m.Status != models.StatusStopping || m.Desired != "deleted" {
		t.Fatal(m, err)
	}
	_, err = f.db.DeleteModel(f.ctx, f.admin, m.ID, "qwen", "keep", "delete-model-2")
	f.fails(err, ErrConflict, "already being deleted")
	f.finishDeletion(m)
	if again, err := f.db.DeleteModel(f.ctx, f.admin, m.ID, "qwen", "delete", "delete-model-1"); err != nil || again.Status != models.StatusDeleted {
		t.Fatal(again, err)
	}
	if items, err := f.db.Models(f.ctx, f.admin, "demo", "development"); err != nil || len(items) != 0 {
		t.Fatal(items, err)
	}
	if f.count("audit_events WHERE action='model.delete'") != 3 {
		t.Fatal("audit")
	}
	// The name is free again, and the deleted model's history survives its environment.
	reuse := f.request("demo", "production", "qwen", 4096)
	_, err = f.db.AcceptModel(f.ctx, f.admin, reuse, "reuse-model-name")
	f.must(err)
	f.exec("UPDATE retained_application_data SET status='deleted'")
	f.exec("UPDATE identities SET owner=true")
	f.must(f.db.DeleteEmptyEnvironment(f.ctx, f.admin, "demo", "development", "development"))
	f.model(m.ID)
}

func (f modelFixture) finishDeletion(m models.Model) {
	f.Helper()
	claim := f.claim(m.ID)
	f.must(f.db.RecordModel(f.ctx, claim, ModelResult{Status: models.StatusDeleting}))
	f.fails(f.db.FinishModelDeletion(f.ctx, claim), ErrConflict, "")
	f.must(f.db.FinishModelDeletion(f.ctx, f.claim(m.ID)))
	if got := f.model(m.ID); got.Status != models.StatusDeleted || got.ApplicationID != "" {
		f.Fatalf("%+v", got)
	}
	if f.count("applications WHERE id=$1", m.ApplicationID) != 0 || f.count("retained_application_data WHERE application_id=$1 AND status='deleting'", m.ApplicationID) != 1 {
		f.Fatal("the application or its data was not deleted")
	}
	if _, err := f.db.ClaimModel(f.ctx); !errors.Is(err, pgx.ErrNoRows) {
		f.Fatal("a deleted model is due", err)
	}
}

func TestDeleteModelBeforeItsDeploymentSucceeds(t *testing.T) {
	for _, state := range []string{"queued", "running", "failed"} {
		t.Run(state, func(t *testing.T) {
			f := newModelFixture(t)
			m := f.deployModel("demo", "development", "qwen")
			f.exec("UPDATE deployments SET created_at=now()-interval '1 hour' WHERE application_id=$1", m.ApplicationID)
			if state == "failed" {
				f.work("model-qwen")
			}
			var running *Claim
			var err error
			if state == "running" {
				if running, err = f.db.Claim(f.ctx); err != nil || running.App.ID != m.ApplicationID {
					t.Fatal(err)
				}
			}
			m, err = f.db.DeleteModel(f.ctx, f.admin, m.ID, "qwen", "delete", "delete-early")
			f.must(err)
			claim := f.claim(m.ID)
			f.fails(f.db.FinishModelDeletion(f.ctx, claim), ErrConflict, "")
			f.must(f.db.RecordModel(f.ctx, claim, ModelResult{Status: models.StatusStopping}))
			if running != nil {
				f.must(running.Finish(f.ctx, "cancelled", "", map[string]any{}))
				running.Release()
			}
			// The first removal fails too; repeating the deletion recovers it.
			f.work("model-qwen")
			f.step(m.ID, ModelResult{Status: models.StatusError, ErrorCode: models.ErrDeployFailed})
			m, err = f.db.DeleteModel(f.ctx, f.admin, m.ID, "qwen", "delete", "delete-early")
			f.must(err)
			f.work()
			f.finishDeletion(m)
		})
	}
}

func TestModelDeletionNeedsACurrentRequester(t *testing.T) {
	f := newModelFixture(t)
	m := f.deployModel("demo", "development", "qwen")
	requester := f.key("demo", "development", "deployments:read", "deployments:write", "applications:manage")
	m, err := f.db.DeleteModel(f.ctx, requester, m.ID, "qwen", "delete", "delete-by-key")
	f.must(err)
	f.work()
	f.exec("UPDATE api_keys SET revoked_at=now() WHERE id=$1", requester.KeyID)
	claim := f.claim(m.ID)
	f.fails(f.db.FinishModelDeletion(f.ctx, claim), ErrUnauthorized, "delete the model again")
	f.must(f.db.RecordModel(f.ctx, claim, ModelResult{Status: models.StatusDeleting}))
	_, err = f.db.DeleteModel(f.ctx, f.admin, m.ID, "qwen", "delete", "delete-by-admin")
	f.must(err)
	f.finishDeletion(m)
}

// Every connection of the pool can be held by a transaction like this one, so
// none may wait for a second connection.
func TestModelDeletionNeedsOneConnection(t *testing.T) {
	f := newModelFixture(t)
	f.exec("UPDATE identities SET email='operator@example.test' WHERE id=$1", f.admin.ID)
	m := f.deployModel("demo", "development", "qwen")
	_, err := f.db.DeleteModel(f.ctx, f.admin, m.ID, "qwen", "delete", "delete-one-connection")
	f.must(err)
	f.work()
	f.must(f.db.RecordModel(f.ctx, f.claim(m.ID), ModelResult{Status: models.StatusDeleting}))
	config := f.db.Pool.Config()
	config.MaxConns = 1
	pool, err := pgxpool.NewWithConfig(f.ctx, config)
	f.must(err)
	defer pool.Close()
	claim := f.claim(m.ID)
	bounded, cancel := context.WithTimeout(f.ctx, 5*time.Second)
	defer cancel()
	f.must((&Store{Pool: pool, LicenseVerifier: f.db.LicenseVerifier}).FinishModelDeletion(bounded, claim))
	if got := f.model(m.ID); got.Status != models.StatusDeleted {
		t.Fatalf("%+v", got)
	}
}

func TestModelBindingsOwnOneKeyPerApplication(t *testing.T) {
	f := newModelFixture(t)
	_, err := f.accept(f.admin, "development", f.client("shop", "one"), 0)
	f.fails(err, ErrConflict, "no model gateway yet")
	one := f.deployModel("demo", "development", "one")
	f.deployModel("demo", "production", "two")
	f.deployModel("other", "development", "foreign")
	f.work()
	_, err = f.accept(f.admin, "development", f.client("shop", "foreign"), 0)
	f.fails(err, ErrConflict, "not running in this project")

	d, err := f.accept(f.admin, "development", f.client("shop", "one"), 0)
	f.must(err)
	shop := d.ApplicationID
	k := f.applicationKey(shop)
	if k == nil || k.Kind != "application" || !reflect.DeepEqual(k.Models, []string{"one"}) {
		t.Fatalf("%+v", k)
	}
	value, err := models.OpenKey(f.db.ModelKeySecret, k.ID, k.Sealed)
	if err != nil || !strings.HasPrefix(value, "sk-hakopod-") {
		t.Fatal("the stored key cannot be opened", err)
	}
	f.work()

	// The key keeps its value and gains the second model; it loses the first
	// only when the revision without it has succeeded.
	_, err = f.accept(f.admin, "development", f.client("shop", "one", "two"), 1)
	f.must(err)
	f.work()
	_, err = f.accept(f.admin, "development", f.client("shop", "two"), 2)
	f.must(err)
	if got := f.applicationKey(shop); got.ID != k.ID || got.Hash != k.Hash || !reflect.DeepEqual(got.Models, []string{"one", "two"}) {
		t.Fatal(got.Models)
	}
	f.work("shop")
	if got := f.applicationKey(shop); !reflect.DeepEqual(got.Models, []string{"one", "two"}) {
		t.Fatal("a failed deployment removed access", got.Models)
	}
	connections, err := f.db.ModelConnections(f.ctx, f.admin, one.ID)
	if err != nil || len(connections) != 1 || connections[0].ApplicationName != "shop" || connections[0].Service != "web" || !reflect.DeepEqual(connections[0].Variables, []string{"OPENAI_API_KEY", "OPENAI_BASE_URL"}) {
		t.Fatal(connections, err)
	}
	_, err = f.db.DeleteModel(f.ctx, f.admin, one.ID, "one", "keep", "delete-connected")
	f.fails(err, ErrConflict, "development/shop")

	// A second person may change this application without permission on "two".
	developer := f.key("demo", "development", "deployments:read", "deployments:write")
	next := f.client("shop", "two")
	web := next.Services["web"]
	web.Image = "python:3.14-alpine"
	next.Services["web"] = web
	_, err = f.accept(developer, "development", next, 3)
	f.must(err)
	_, err = f.accept(developer, "development", f.client("blog", "two"), 0)
	f.fails(err, ErrForbidden, "demo/production")
	f.work()
	if got := f.applicationKey(shop); !reflect.DeepEqual(got.Models, []string{"two"}) {
		t.Fatal(got.Models)
	}

	// Disconnecting entirely deletes the key after its deployment succeeded.
	_, err = f.accept(f.admin, "development", f.client("shop"), 4)
	f.must(err)
	if f.applicationKey(shop) == nil {
		t.Fatal("the key was deleted while the old revision still runs")
	}
	f.work()
	if f.applicationKey(shop) != nil {
		t.Fatal("the unused key remains")
	}

	// A model that is gone blocks a rollback to a revision that needs it.
	_, err = f.db.DeleteModel(f.ctx, f.admin, one.ID, "one", "delete", "delete-disconnected")
	f.must(err)
	old := f.client("shop", "one")
	web = old.Services["web"]
	web.Image = "docker.io/library/python@sha256:" + strings.Repeat("a", 64)
	old.Services["web"] = web
	_, err = f.db.AcceptRollback(f.ctx, f.admin, "demo", "development", old, 5, "rollback-gone-model", old)
	f.fails(err, ErrConflict, "names the model one, which is not running")

	// Deleting an application removes its key.
	_, err = f.accept(f.admin, "development", f.client("shop", "two"), 5)
	f.must(err)
	_, err = f.accept(f.admin, "development", f.spec(spec.Application{Name: "shop", Services: map[string]spec.Service{}}), 6)
	f.must(err)
	f.work()
	f.must(f.db.DeleteEmptyApplication(f.ctx, f.admin, shop, 7, "shop"))
	if f.count("model_keys") != 0 {
		t.Fatal("orphaned key")
	}
}

func TestDeleteModelHidesApplicationsTheUserCannotSee(t *testing.T) {
	f := newModelFixture(t)
	m := f.deployModel("demo", "development", "qwen")
	_, err := f.accept(f.admin, "production", f.client("secret-shop", "qwen"), 0)
	f.must(err)
	developer := f.key("demo", "development", "deployments:read", "deployments:write")
	_, err = f.db.DeleteModel(f.ctx, developer, m.ID, "qwen", "keep", "delete-hidden")
	f.fails(err, ErrConflict, "applications you cannot see (1)")
	if strings.Contains(err.Error(), "secret-shop") {
		t.Fatal("name disclosed")
	}
	if items, err := f.db.ModelConnections(f.ctx, developer, m.ID); err != nil || len(items) != 0 {
		t.Fatal(items, err)
	}
}

func TestModelAccessKeysAndGatewayInputs(t *testing.T) {
	f := newModelFixture(t)
	m := f.deployModel("demo", "development", "one")
	two := f.deployModel("demo", "development", "two")
	_, err := f.accept(f.admin, "development", f.client("shop", "one", "two"), 0)
	f.must(err)
	f.work()
	for _, name := range []string{"", " ", "line\nbreak", strings.Repeat("x", 65)} {
		_, _, err = f.db.CreateModelKey(f.ctx, f.admin, m.ID, name, 0)
		f.fails(err, ErrInput, "key name")
	}
	for _, rpm := range []int64{-1, 100001} {
		_, _, err = f.db.CreateModelKey(f.ctx, f.admin, m.ID, "laptop", rpm)
		f.fails(err, ErrInput, "0-100000")
	}
	k, value, err := f.db.CreateModelKey(f.ctx, f.admin, m.ID, "laptop", 60)
	if err != nil || !strings.HasPrefix(value, "sk-hakopod-") || k.Kind != "access" || k.ModelID != m.ID || k.RequestsPerMinute != 60 {
		t.Fatal(k, err)
	}
	keys, err := f.db.ModelKeys(f.ctx, f.admin, m.ID)
	if err != nil || len(keys) != 1 || keys[0].Hash != "" || keys[0].Sealed != nil {
		t.Fatal(keys, err)
	}
	var stored, hash string
	f.must(f.db.Pool.QueryRow(f.ctx, "SELECT row_to_json(k)::text,key_hash FROM model_keys k WHERE id=$1", k.ID).Scan(&stored, &hash))
	encoded, _ := json.Marshal(keys)
	if strings.Contains(stored, value) || strings.Contains(string(encoded), hash) || f.count("audit_events WHERE metadata::text LIKE '%'||$1||'%' OR metadata::text LIKE '%'||$2||'%'", value, hash) != 0 {
		t.Fatal("key value or hash disclosed")
	}

	published, inputs, err := f.db.ModelGatewayInputs(f.ctx)
	if err != nil || len(published) != 0 || len(inputs) != 2 || inputs[0].Models == nil || len(inputs[0].Models)+len(inputs[1].Models) != 0 {
		t.Fatal(published, inputs, err)
	}
	f.publish(two.ID)
	published, inputs, err = f.db.ModelGatewayInputs(f.ctx)
	f.must(err)
	if len(published) != 1 || published[0].Name != "two" {
		t.Fatal(published)
	}
	for _, in := range inputs {
		want := []string{"two"}
		if in.ID == k.ID {
			want = []string{}
			if in.RequestsPerMinute != 60 || in.Hash != hash {
				t.Fatalf("%+v", in)
			}
		}
		if !reflect.DeepEqual(in.Models, want) {
			t.Fatal(in.ID, in.Models, want)
		}
	}

	f.exec("INSERT INTO model_keys(id,kind,name,model_id,key_hash) SELECT md5(n::text),'access','n',$1,md5(n::text)||md5(n::text) FROM generate_series(1,19) n", m.ID)
	_, _, err = f.db.CreateModelKey(f.ctx, f.admin, m.ID, "one too many", 0)
	f.fails(err, ErrConflict, "at most 20")
	reader := f.key("demo", "development", "deployments:read")
	f.fails(f.db.DeleteModelKey(f.ctx, reader, m.ID, k.ID), ErrForbidden, "")
	for range 2 {
		f.must(f.db.DeleteModelKey(f.ctx, f.admin, m.ID, k.ID))
	}
	if f.count("audit_events WHERE action='model.key-create'") != 1 || f.count("audit_events WHERE action='model.key-delete'") != 1 {
		t.Fatal("audit")
	}
}

func TestModelReadsFollowApplicationPermissions(t *testing.T) {
	f := newModelFixture(t)
	m := f.deployModel("demo", "development", "one")
	f.deployModel("other", "development", "two")
	stranger := f.key("other", "development", "deployments:read", "deployments:write")
	if _, err := f.db.Model(f.ctx, stranger, m.ID); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatal(err)
	}
	if _, err := f.db.Models(f.ctx, stranger, "demo", "development"); !errors.Is(err, ErrForbidden) {
		t.Fatal(err)
	}
	if items, err := f.db.Models(f.ctx, stranger, "", ""); err != nil || len(items) != 1 || items[0].Name != "two" {
		t.Fatal(items, err)
	}
	if items, err := f.db.Models(f.ctx, f.admin, "", ""); err != nil || len(items) != 2 {
		t.Fatal(items, err)
	}
	change := f.request("demo", "development", "one", 8192)
	change.Model.ID, change.Model.Revision, change.ExpectedRevision = m.ID, 1, 1
	_, errChange := f.db.AcceptModel(f.ctx, stranger, change, "stranger-change")
	_, errRetry := f.db.RetryModel(f.ctx, stranger, m.ID, ModelRetry{})
	_, errDelete := f.db.DeleteModel(f.ctx, stranger, m.ID, "one", "keep", "stranger-delete")
	_, errKeys := f.db.ModelKeys(f.ctx, stranger, m.ID)
	_, _, errKey := f.db.CreateModelKey(f.ctx, stranger, m.ID, "key", 0)
	errDrop := f.db.DeleteModelKey(f.ctx, stranger, m.ID, NewID())
	_, errConnections := f.db.ModelConnections(f.ctx, stranger, m.ID)
	for i, err := range []error{errChange, errRetry, errDelete, errKeys, errKey, errDrop, errConnections} {
		if !errors.Is(err, pgx.ErrNoRows) {
			t.Fatal(i, err)
		}
	}
	reader := f.key("demo", "development", "deployments:read")
	_, errDelete = f.db.DeleteModel(f.ctx, reader, m.ID, "one", "keep", "reader-delete")
	_, errChange = f.db.AcceptModel(f.ctx, reader, change, "reader-change")
	_, _, errKey = f.db.CreateModelKey(f.ctx, reader, m.ID, "key", 0)
	for i, err := range []error{errDelete, errChange, errKey} {
		if !errors.Is(err, ErrForbidden) {
			t.Fatal(i, err)
		}
	}
}

func TestModelGatewayRevisionsGrantAndDomain(t *testing.T) {
	f := newModelFixture(t)
	private := f.gatewaySpec(false, "second")
	_, err := f.db.AcceptModelGatewayRevision(f.ctx, private, 1, "gateway-revision-1")
	f.fails(err, ErrConflict, "no model gateway")
	f.deployModel("demo", "development", "qwen")
	f.work()

	// The running image stays resolved, so a registry outage cannot hold up a
	// revision. Another image must be resolved again.
	f.exec(`UPDATE deployments SET resolved_spec=jsonb_set(spec,'{services,gateway,image}',to_jsonb('mirror.test/gateway@sha256:'||repeat('a',64))) WHERE application_id=(SELECT application_id FROM model_gateway)`)

	// An unused grant that expired is renewed on use, a revoked one is not.
	f.exec("UPDATE api_keys SET expires_at=now()-interval '1 day' WHERE id=(SELECT grant_id FROM model_gateway)")
	d, err := f.db.AcceptModelGatewayRevision(f.ctx, private, 1, "gateway-revision-1")
	f.must(err)
	if d.ResolvedSpec == nil || d.ResolvedSpec.Services[models.GatewayService].Image != "mirror.test/gateway@sha256:"+strings.Repeat("a", 64) || d.ResolvedSpec.Services[models.GatewayService].Args[0] != "second" || d.Spec.Services[models.GatewayService].Image != private.Services[models.GatewayService].Image {
		t.Fatalf("%+v", d.ResolvedSpec)
	}
	upgraded := f.gatewaySpec(false, "third")
	service := upgraded.Services[models.GatewayService]
	service.Image = "example.test/gateway@sha256:" + strings.Repeat("d", 64)
	upgraded.Services[models.GatewayService] = service
	tx, err := f.db.Pool.Begin(f.ctx)
	f.must(err)
	if seed, err := resolvedGateway(f.ctx, tx, d.ApplicationID, upgraded); err != nil || seed != nil {
		t.Fatal("another image was taken as resolved", seed, err)
	}
	f.must(tx.Rollback(f.ctx))
	f.must(f.db.Reauthorize(f.ctx, d.KeyID, models.GatewayProject, models.GatewayEnvironment, models.GatewayApplication))
	f.fails(f.db.Reauthorize(f.ctx, d.KeyID, "demo", "development", "shop"), ErrForbidden, "")
	if replay, err := f.db.AcceptModelGatewayRevision(f.ctx, private, 1, "gateway-revision-1"); err != nil || replay.ID != d.ID {
		t.Fatal(replay.ID, err)
	}
	_, err = f.db.AcceptModelGatewayRevision(f.ctx, f.gatewaySpec(false, "third"), 1, "gateway-revision-2")
	f.fails(err, ErrConflict, "current revision is 2")
	_, err = f.db.AcceptModelGatewayRevision(f.ctx, f.gatewaySpec(true, "third"), 2, "gateway-revision-2")
	f.fails(err, ErrConflict, "public setting changed")
	f.exec("UPDATE api_keys SET revoked_at=now() WHERE id=(SELECT grant_id FROM model_gateway)")
	_, err = f.db.AcceptModelGatewayRevision(f.ctx, f.gatewaySpec(false, "third"), 2, "gateway-revision-2")
	f.fails(err, ErrUnauthorized, "another administrator must save the gateway settings")

	public := f.gatewaySpec(true, "public")
	_, err = f.db.AcceptModelGateway(f.ctx, f.key("model-gateway", "production", "deployments:read", "deployments:write"), true, public, 2, "gateway-public-1")
	f.fails(err, ErrForbidden, "")
	_, err = f.db.AcceptModelGateway(f.ctx, f.admin, false, public, 2, "gateway-public-1")
	f.fails(err, ErrInput, "public setting")
	other := public
	other.Domains = map[string]string{"admin.apps.example.test": models.GatewayService}
	_, err = f.db.AcceptModelGateway(f.ctx, f.admin, true, other, 2, "gateway-public-1")
	f.fails(err, ErrInput, "reserved for installation routing")
	g, err := f.db.AcceptModelGateway(f.ctx, f.admin, true, public, 2, "gateway-public-1")
	if err != nil || !g.Public || g.Status != "deploying" {
		t.Fatal(g, err)
	}
	if again, err := f.db.AcceptModelGateway(f.ctx, f.admin, true, public, 3, "gateway-public-1"); err != nil || !again.Public || f.count("deployments WHERE application_id=$1", g.ApplicationID) != 3 {
		t.Fatal(again, err)
	}
	approved, err := f.db.ApprovedDomains(f.ctx, g.ApplicationID)
	if err != nil || !reflect.DeepEqual(approved, map[string]bool{"models.apps.example.test": true}) {
		t.Fatal(approved, err)
	}
	_, err = f.db.AcceptModelGatewayRevision(f.ctx, f.gatewaySpec(true, "fourth"), 3, "gateway-revision-3")
	f.must(err)

	client := f.client("shop")
	web := client.Services["web"]
	web.Public = true
	client.Services["web"] = web
	client.Domains = map[string]string{"models.apps.example.test": "web"}
	_, err = f.accept(f.admin, "development", client, 0)
	f.fails(err, ErrInput, "reserved for installation routing")
	f.db.ProtectedDomains[1] = "models.apps.example.test"
	if f.db.modelGatewayHost("models.apps.example.test") {
		t.Fatal("the gateway may take the dashboard's name")
	}

	f.must(f.db.RecordModelGateway(f.ctx, "ready", "", modelTestDigest))
	if g, err = f.db.ModelGateway(f.ctx); err != nil || g.Status != "ready" || g.ConfigDigest != modelTestDigest || g.ObservedAt == nil {
		t.Fatal(g, err)
	}
	f.fails(f.db.RecordModelGateway(f.ctx, "absent", "", ""), ErrInput, "")
	if f.count("audit_events WHERE action='model-gateway.update'") != 1 {
		t.Fatal("audit")
	}
}

func TestManagedModelApplicationsRefuseGenericChanges(t *testing.T) {
	f := newModelFixture(t)
	const refused = "This application is managed by Models. Change or delete it from Models."
	m := f.deployModel("demo", "development", "qwen")
	f.work()
	plain, err := f.accept(f.admin, "development", f.client("plain"), 0)
	f.must(err)
	f.work()
	g, err := f.db.ModelGateway(f.ctx)
	f.must(err)
	for _, id := range []string{m.ApplicationID, g.ApplicationID} {
		a, err := f.db.Application(f.ctx, id)
		f.must(err)
		_, err = f.db.Accept(f.ctx, f.admin, a.Project, a.Environment, a.Spec, a.Revision, "generic-"+id)
		f.fails(err, ErrConflict, refused)
		_, err = f.db.AcceptRollback(f.ctx, f.admin, a.Project, a.Environment, a.Spec, a.Revision, "rollback-"+id, a.Spec)
		f.fails(err, ErrConflict, refused)
		_, err = f.db.AcceptWithVolumeCleanup(f.ctx, f.admin, a.Project, a.Environment, f.spec(spec.Application{Name: a.Name, Services: map[string]spec.Service{}}), a.Revision, "cleanup-"+id, nil, []string{models.EngineService})
		f.fails(err, ErrConflict, refused)
		_, err = f.db.AcceptPreview(f.ctx, f.admin, a, f.client("preview"), InitialPreview{Name: "pr", ParentRevision: a.Revision, TTLHours: 1}, "preview-"+id)
		f.fails(err, ErrConflict, refused)
		f.fails(f.db.DeleteEmptyApplication(f.ctx, f.admin, id, a.Revision, a.Name), ErrConflict, refused)
		tx, err := f.db.Pool.Begin(f.ctx)
		f.must(err)
		_, err = f.db.NewSourceGrant(f.ctx, tx, f.admin, a.Project, a.Environment, a.Name)
		_ = tx.Rollback(f.ctx)
		f.fails(err, ErrConflict, refused)
		_, err = f.db.StartVolumeResize(f.ctx, f.admin, id, "engine-data", 9, a.Revision, "resize-"+id, nil)
		f.fails(err, ErrConflict, refused)
	}
	engine, err := f.db.Application(f.ctx, m.ApplicationID)
	f.must(err)
	target, err := f.db.Application(f.ctx, plain.ApplicationID)
	f.must(err)
	for _, transfer := range []ServiceTransfer{{SourceID: engine.ID, DestinationID: target.ID}, {SourceID: target.ID, DestinationID: engine.ID}} {
		transfer.SourceRevision, transfer.DestinationRevision, transfer.Service = 1, 1, "web"
		f.fails(f.db.CheckServiceTransfer(f.ctx, f.admin, "demo", "development", transfer), ErrConflict, refused)
	}

	f.exec("UPDATE identities SET owner=true")
	f.fails(f.db.DeleteEmptyEnvironment(f.ctx, f.admin, "demo", "development", "development"), ErrConflict, "delete the models in this scope")
	f.fails(f.db.DeleteEmptyProject(f.ctx, f.admin, "demo", "demo"), ErrConflict, "delete the models in this scope")
	f.fails(f.db.DeleteEmptyEnvironment(f.ctx, f.admin, models.GatewayProject, models.GatewayEnvironment, models.GatewayEnvironment), ErrConflict, "gateway runs in this scope")
	f.fails(f.db.DeleteEmptyProject(f.ctx, f.admin, models.GatewayProject, models.GatewayProject), ErrConflict, "gateway runs in this scope")
}

func TestConnectingAndDeletingAModelCannotBothSucceed(t *testing.T) {
	f := newModelFixture(t)
	for _, name := range []string{"a", "b", "c", "d", "e", "f"} {
		m := f.deployModel("demo", "development", name)
		f.work()
		var connected, deleted, again error
		var group sync.WaitGroup
		for _, run := range []func(){
			func() { _, connected = f.accept(f.admin, "development", f.client("app-"+name, name), 0) },
			func() { _, deleted = f.db.DeleteModel(f.ctx, f.admin, m.ID, name, "keep", "race-delete-"+name) },
			func() { _, again = f.db.DeleteModel(f.ctx, f.admin, m.ID, name, "keep", "race-delete-"+name) },
		} {
			group.Add(1)
			go func() { defer group.Done(); run() }()
		}
		group.Wait()
		if (connected == nil) == (deleted == nil) || (deleted == nil) != (again == nil) {
			t.Fatal(connected, deleted, again)
		}
		for _, err := range []error{connected, deleted, again} {
			if err != nil {
				f.fails(err, ErrConflict, "")
			}
		}
	}
}

// A project may use more than its share while there is room, but the last part
// is kept for projects below theirs. What a project already has keeps working.
func TestOneProjectLeavesGatewayRoomForOthers(t *testing.T) {
	f := newModelFixture(t)
	other := f.deployModel("other", "development", "other-one")
	created := 0
	// Seven models with 20 keys and their own limits are more than access keys
	// may use.
	var refused error
	var last models.Model
	var kept models.Key
	for i := 0; i < 7 && refused == nil; i++ {
		last = f.deployModel("demo", "development", fmt.Sprintf("demo-%d", i))
		for range maxModelAccessKeys {
			k, _, err := f.db.CreateModelKey(f.ctx, f.admin, last.ID, "key", int64(created+1))
			if err != nil {
				refused = err
				break
			}
			kept = k
			created++
		}
	}
	f.fails(refused, ErrConflict, "delete access keys")
	t.Logf("the first project created %d keys", created)
	if created < 40 {
		t.Fatalf("a single project can use only %d keys", created)
	}
	for i := range 10 {
		if _, _, err := f.db.CreateModelKey(f.ctx, f.admin, other.ID, "key", int64(5000+i)); err != nil {
			t.Fatalf("another project could not create key %d: %v", i+1, err)
		}
	}
	// The first project can still remove a key, connect an application and
	// deploy a model.
	if _, err := f.accept(f.admin, "development", f.client("shop", last.Name), 0); err != nil {
		t.Fatal(err)
	}
	f.must(f.db.DeleteModelKey(f.ctx, f.admin, last.ID, kept.ID))
}

// While nobody else has an application there is nobody to keep room for.
func TestOnlyProjectUsesTheWholeGateway(t *testing.T) {
	f := newModelFixture(t)
	keys := func(project, model string, limit int) (created int, refused error) {
		t.Helper()
		for i := 0; i < 8 && refused == nil && created < limit; i++ {
			m := f.deployModel(project, "development", fmt.Sprintf("%s-%d", model, i))
			for range maxModelAccessKeys {
				if _, _, refused = f.db.CreateModelKey(f.ctx, f.admin, m.ID, "key", int64(len(model)*1000+created+1)); refused != nil {
					break
				}
				created++
			}
		}
		return created, refused
	}
	created, refused := keys("demo", "demo", 1000)
	f.fails(refused, ErrConflict, "access keys of all projects")
	t.Logf("the only project created %d keys", created)
	if created < 90 {
		t.Fatalf("the only project can use only %d keys", created)
	}
}

// Stopping a model gives nothing away, so starting it again needs no new room.
func TestStoppedModelStartsAgainAboveTheShare(t *testing.T) {
	f := newModelFixture(t)
	first := f.deployModel("demo", "development", "demo-first")
	stop := func(m models.Model) models.Model {
		t.Helper()
		f.work()
		f.publish(m.ID)
		stopped, err := f.db.DeleteModel(f.ctx, f.admin, m.ID, m.Name, "keep", "stop-"+m.Name)
		f.must(err)
		return stopped
	}
	stopped := stop(first)
	// While the project is alone it grows past the share it has beside another one.
	grow := func(limit int) (n int) {
		for ; n < limit; n++ {
			tx, err := f.db.Pool.Begin(f.ctx)
			f.must(err)
			id := "app" + NewID()
			_, err = tx.Exec(f.ctx, "INSERT INTO applications(id,project,environment,name,spec) VALUES($1,'demo','production',$1,'{}')", id)
			f.must(err)
			_, err = tx.Exec(f.ctx, "INSERT INTO model_keys(id,kind,name,application_id,models,key_hash,sealed_key) VALUES(md5($1),'application','n',$1,'{demo-first}',md5($1)||md5($1),'x')", id)
			f.must(err)
			if err = checkGatewayBudget(f.ctx, tx, "demo", false); err != nil {
				f.fails(err, ErrConflict, "kept for other projects")
				f.must(tx.Rollback(f.ctx))
				return n
			}
			f.must(tx.Commit(f.ctx))
		}
		return n
	}
	if n := grow(300); n != 300 {
		t.Fatalf("a project on its own was refused after %d applications", n)
	}
	f.deployModel("other", "development", "other-one")
	if n := grow(1); n != 0 {
		t.Fatal("the project is not above its share")
	}
	_, err := f.db.AcceptModel(f.ctx, f.admin, f.request("demo", "development", "demo-second", 4096), "deploy-second")
	f.fails(err, ErrConflict, "kept for other projects")
	f.work()
	app, err := f.db.Application(f.ctx, stopped.ApplicationID)
	f.must(err)
	again := f.request("demo", "development", "demo-first", 4096)
	again.Model.ID, again.Model.Revision, again.ExpectedRevision = stopped.ID, stopped.Revision, app.Revision
	m, err := f.db.AcceptModel(f.ctx, f.admin, again, "start-first")
	if err != nil {
		t.Fatalf("a project above its share cannot start its own model again: %v", err)
	}
	// Stopping it does not make room for a further model either.
	stop(m)
	_, err = f.db.AcceptModel(f.ctx, f.admin, f.request("demo", "development", "demo-second", 4096), "deploy-second-again")
	f.fails(err, ErrConflict, "kept for other projects")
}
