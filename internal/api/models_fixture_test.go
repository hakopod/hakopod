package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	contract "github.com/hakopod/hakopod/api"
	"github.com/hakopod/hakopod/internal/cluster"
	"github.com/hakopod/hakopod/internal/models"
	"github.com/hakopod/hakopod/internal/spec"
	"github.com/hakopod/hakopod/internal/store"
	"github.com/jackc/pgx/v5"
)

// modelFake is the cluster and the engine of every model at once.
type modelFake struct {
	models.Ollama // renders the real workload

	mu            sync.Mutex
	nodes         []models.Node
	nodesErr      error
	report        cluster.PreflightReport
	deliveryErr   error
	pods          map[string]cluster.ModelPod // by application ID and service
	disk          int64
	upstream      error
	upstreamFound string
	upstreamSize  int64
	upstreamErr   error  // the registry cannot be read
	onNodes       func() // runs once, after the promises were read
	pull          func(context.Context, func(models.Progress)) error
	load          func(context.Context) error
	seen          models.Observation
	pulls         int
	excluded      []string
}

// ModelNodes counts every other model's promise in full, as if no engine uses
// any of its memory yet.
func (f *modelFake) ModelNodes(_ context.Context, exclude string, reserved []models.Reservation) ([]models.Node, error) {
	f.mu.Lock()
	once := f.onNodes
	f.onNodes = nil
	f.mu.Unlock()
	if once != nil {
		once()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.excluded = append(f.excluded, exclude)
	nodes := slices.Clone(f.nodes)
	for _, r := range reserved {
		for i := range nodes {
			if r.ApplicationID != exclude && r.Node == nodes[i].Name {
				nodes[i].MemoryRequested += r.MemoryBytes
				nodes[i].MemoryPromised += r.MemoryBytes
				nodes[i].CPURequested += r.CPUMillis
				nodes[i].GPUsRequested += r.GPUs
			}
		}
	}
	return nodes, f.nodesErr
}
func (f *modelFake) ModelDial(string, string, int) models.Dial {
	return func(context.Context) (net.Conn, error) { return nil, errors.New("not dialled in tests") }
}
func (f *modelFake) ModelExec(string, string) models.Exec {
	return func(context.Context, []string, io.Reader, io.Writer) error { return errors.New("not run in tests") }
}
func (f *modelFake) ModelPod(_ context.Context, app, service string) (cluster.ModelPod, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if pod, ok := f.pods[app+"/"+service]; ok {
		return pod, nil
	}
	return cluster.ModelPod{Exists: true, Ready: true, UID: app, Node: "worker-1"}, nil
}
func (f *modelFake) ModelNodeDiskFree(context.Context, string) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.disk, nil
}
func (f *modelFake) ValidateDeliveryWithReport(context.Context, cluster.Target) (cluster.PreflightReport, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.report.Validate(); err != nil {
		return f.report, err
	}
	return f.report, f.deliveryErr
}
func (f *modelFake) CheckUpstream(_ context.Context, s models.Selection) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.upstreamFound, f.upstream
}
func (f *modelFake) Upstream(context.Context, models.Selection) (string, int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.upstreamFound, f.upstreamSize, f.upstreamErr
}
func (f *modelFake) Pull(ctx context.Context, _ models.Dial, s models.Selection, progress func(models.Progress)) error {
	f.mu.Lock()
	f.pulls++
	pull := f.pull
	f.mu.Unlock()
	if pull != nil {
		if err := pull(ctx, progress); err != nil {
			return err
		}
	}
	progress(models.Progress{CompletedBytes: 100, TotalBytes: 100})
	f.mu.Lock()
	f.seen.Present, f.seen.Digest = true, s.Digest
	f.mu.Unlock()
	return nil
}
func (f *modelFake) Load(ctx context.Context, _ models.Dial, _ models.Selection) error {
	f.mu.Lock()
	load := f.load
	f.mu.Unlock()
	if load != nil {
		if err := load(ctx); err != nil {
			return err
		}
	}
	f.mu.Lock()
	f.seen.Loaded = true
	f.mu.Unlock()
	return nil
}
func (f *modelFake) Observe(context.Context, models.Dial, models.Selection) (models.Observation, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.seen, nil
}

func (f *modelFake) set(change func()) { f.mu.Lock(); defer f.mu.Unlock(); change() }

type modelsFixture struct {
	*testing.T
	db    *store.Store
	s     *Server
	h     http.Handler
	key   string
	admin store.Principal
	fake  *modelFake
	r     *modelReconciler
	ctx   context.Context
}

func workerNode() models.Node {
	return models.Node{Name: "worker-1", Ready: true, MemoryBytes: 32 << 30, MemoryRequested: 2 << 30, MemoryUsed: 4 << 30, CPUMillis: 8000, CPURequested: 500, DiskFreeBytes: 200 << 30, EngineImagePresent: true}
}

func newModelsFixture(t *testing.T) *modelsFixture {
	t.Helper()
	db := sourceDatabase(t)
	ctx := context.Background()
	raw, err := db.Bootstrap(ctx, "models-operator")
	if err != nil {
		t.Fatal(err)
	}
	p, err := db.Authenticate(ctx, raw)
	if err != nil {
		t.Fatal(err)
	}
	db.ValidateDeployment = func(context.Context, store.Application, spec.Application) error { return nil }
	db.ProtectedDomains = []string{"apps.example.test"}
	fake := &modelFake{nodes: []models.Node{workerNode()}, pods: map[string]cluster.ModelPod{}, disk: 200 << 30, seen: models.Observation{Reachable: true, SizeBytes: 100}}
	s := &Server{Store: db, Auth: AuthConfig{EncryptionKey: strings.Repeat("ab", 32)}, modelTestRuntime: fake, modelTestEngine: fake}
	s.ConfigureModels("apps.example.test")
	f := &modelsFixture{T: t, db: db, s: s, h: s.Handler(), key: raw, admin: p, fake: fake, ctx: ctx}
	f.r = s.newModelReconciler()
	modelProgress, modelDiskInterval, modelHeartbeat = 5*time.Millisecond, 5*time.Millisecond, 20*time.Millisecond
	return f
}

func (f *modelsFixture) must(err error) {
	f.Helper()
	if err != nil {
		f.Fatal(err)
	}
}

func (f *modelsFixture) scopedKey(project, environment string, permissions ...string) string {
	f.Helper()
	_, raw, err := f.db.CreateKey(f.ctx, f.admin, store.KeyInput{Name: "scoped", Project: project, Environment: environment, Permissions: permissions, ExpiresAt: time.Now().Add(time.Hour)})
	f.must(err)
	return raw
}

func (f *modelsFixture) credentialKey() string {
	f.Helper()
	return f.scopedKey("demo", "development", "deployments:read", "deployments:write", "agent:credentials")
}

// call checks the request and the successful response against the public contract.
func (f *modelsFixture) call(method, path, idem string, body any, want int) map[string]any {
	f.Helper()
	return f.callAs(f.key, method, path, idem, body, want)
}

func (f *modelsFixture) callAs(key, method, path, idem string, body any, want int) map[string]any {
	f.Helper()
	var data []byte
	if body != nil {
		data = store.JSON(body)
	}
	r := httptest.NewRequest(method, "/api/v1"+path, bytes.NewReader(data))
	r.Header.Set("Authorization", "Bearer "+key)
	if idem != "" {
		r.Header.Set("Idempotency-Key", idem)
	}
	w := httptest.NewRecorder()
	f.s.apiCalls = newVisitorLimit(4096, 60, 3) // these tests are not about the rate limit
	f.h.ServeHTTP(w, r)
	if w.Code != want {
		f.Fatalf("%s %s = %d %s, want %d", method, path, w.Code, w.Body.String(), want)
	}
	if w.Header().Get("Cache-Control") != "no-store" {
		f.Fatalf("%s %s may be cached", method, path)
	}
	var out map[string]any
	f.must(json.Unmarshal(w.Body.Bytes(), &out))
	if want < 300 {
		if err := checkModelContract(method, path, want, data, w.Body.Bytes()); err != nil {
			f.Fatalf("%s %s does not follow the contract: %v\n%s", method, path, err, w.Body.String())
		}
	}
	return out
}

func problemOf(out map[string]any) (code, message string) {
	e, _ := out["error"].(map[string]any)
	code, _ = e["code"].(string)
	message, _ = e["message"].(string)
	return code, message
}

func (f *modelsFixture) refused(key, method, path, idem string, body any, status int, code string) string {
	f.Helper()
	got, message := problemOf(f.callAs(key, method, path, idem, body, status))
	if got != code || message == "" {
		f.Fatalf("%s %s refused with %q %q, want %q", method, path, got, message, code)
	}
	return message
}

func modelRequest(name string) map[string]any {
	return map[string]any{"project": "demo", "environment": "development", "name": name, "catalog_id": "qwen3-0.6b", "quant": "Q4_K_M"}
}

func (f *modelsFixture) deploy(name string) models.Model {
	f.Helper()
	plan := f.call("POST", "/models/plan", "", modelRequest(name), 200)
	out := f.call("POST", "/models", "deploy-"+name, map[string]any{"request": modelRequest(name), "plan_digest": plan["plan_digest"]}, 202)
	return f.model(out["id"].(string))
}

func (f *modelsFixture) model(id string) models.Model {
	f.Helper()
	m, err := f.db.Model(f.ctx, f.admin, id)
	f.must(err)
	return m
}

// finishDeployments plays the deployment worker for everything queued.
func (f *modelsFixture) finishDeployments(status, message string) (count int) {
	f.Helper()
	for {
		claim, err := f.db.Claim(f.ctx)
		f.must(err)
		if claim == nil {
			return count
		}
		f.must(claim.Finish(f.ctx, status, message, map[string]any{"status": "healthy", "services": []any{}}))
		claim.Release()
		count++
	}
}

// step makes only this model due, runs one step and returns the saved result.
func (f *modelsFixture) step(id string) models.Model {
	f.Helper()
	_, err := f.db.Pool.Exec(f.ctx, "UPDATE models SET next_attempt_at=CASE WHEN id=$1 THEN now()-interval '1 second' ELSE next_attempt_at+interval '1 hour' END", id)
	f.must(err)
	claim, err := f.db.ClaimModel(f.ctx)
	f.must(err)
	if claim.Model.ID != id {
		f.Fatalf("claimed %s instead of %s", claim.Model.Name, id)
	}
	f.r.step(f.ctx, claim, func() {})
	return f.model(id)
}

func (f *modelsFixture) expect(m models.Model, status models.Status, code models.ErrorCode) {
	f.Helper()
	if m.Status != status || m.ErrorCode != code {
		f.Fatalf("model is %s %q (%s), want %s %q", m.Status, m.ErrorCode, m.Message, status, code)
	}
}

func (f *modelsFixture) gateway() models.Gateway {
	f.Helper()
	f.must(f.r.gateway(f.ctx))
	g, err := f.db.ModelGateway(f.ctx)
	f.must(err)
	return g
}

// ready takes a new model through every step.
func (f *modelsFixture) ready(name string) models.Model {
	f.Helper()
	f.fake.set(func() { f.fake.seen.Present, f.fake.seen.Loaded = false, false })
	m := f.deploy(name)
	f.finishDeployments("succeeded", "")
	f.expect(f.step(m.ID), models.StatusDownloading, "")
	f.expect(f.step(m.ID), models.StatusLoading, "")
	f.expect(f.step(m.ID), models.StatusPublishing, "")
	f.gateway()
	f.finishDeployments("succeeded", "")
	f.gateway()
	m = f.step(m.ID)
	f.expect(m, models.StatusReady, "")
	return m
}

func (f *modelsFixture) revisions(applicationID string) (count int) {
	f.Helper()
	f.must(f.db.Pool.QueryRow(f.ctx, "SELECT count(*) FROM deployments WHERE application_id=$1", applicationID).Scan(&count))
	return count
}

func (f *modelsFixture) consumer(name string, service string) store.Application {
	f.Helper()
	app, err := spec.Parse([]byte("name='" + name + "'\n[services.web]\nimage='nginx@sha256:" + strings.Repeat("a", 64) + "'\n" + service))
	f.must(err)
	d, err := f.db.Accept(f.ctx, f.admin, "demo", "development", app, 0, "consumer-"+name)
	f.must(err)
	f.finishDeployments("succeeded", "")
	a, err := f.db.Application(f.ctx, d.ApplicationID)
	f.must(err)
	return a
}

// checkModelContract validates a request and a response against openapi.json.
func checkModelContract(method, path string, status int, request, response []byte) error {
	var doc map[string]any
	if err := json.Unmarshal(contract.OpenAPI, &doc); err != nil {
		return err
	}
	path, _, _ = strings.Cut(path, "?")
	parts := strings.Split(path, "/")
	var operation map[string]any
	literal := -1
	for template, methods := range doc["paths"].(map[string]any) {
		pattern := strings.Split(template, "/")
		if len(pattern) != len(parts) {
			continue
		}
		matched, exact := true, 0
		for i := range parts {
			if pattern[i] == parts[i] {
				exact++
			} else if !strings.HasPrefix(pattern[i], "{") {
				matched = false
			}
		}
		if op, ok := methods.(map[string]any)[strings.ToLower(method)].(map[string]any); matched && ok && exact > literal {
			operation, literal = op, exact
		}
	}
	if operation == nil {
		return errors.New("the route is not documented")
	}
	content := func(v any) (map[string]any, bool) {
		body, _ := v.(map[string]any)
		types, _ := body["content"].(map[string]any)
		media, _ := types["application/json"].(map[string]any)
		schema, ok := media["schema"].(map[string]any)
		return schema, ok
	}
	if schema, ok := content(operation["requestBody"]); ok && len(request) > 0 {
		var value any
		if err := json.Unmarshal(request, &value); err != nil {
			return err
		}
		if err := checkSchema(doc, schema, value, "request"); err != nil {
			return err
		}
	}
	documented, ok := operation["responses"].(map[string]any)[fmt.Sprint(status)]
	if !ok {
		return fmt.Errorf("status %d is not documented", status)
	}
	schema, ok := content(documented)
	if !ok {
		return fmt.Errorf("status %d has no schema", status)
	}
	var value any
	if err := json.Unmarshal(response, &value); err != nil {
		return err
	}
	return checkSchema(doc, schema, value, "response")
}

func checkSchema(doc, schema map[string]any, value any, at string) error {
	if reference, ok := schema["$ref"].(string); ok {
		return checkSchema(doc, doc["components"].(map[string]any)["schemas"].(map[string]any)[strings.TrimPrefix(reference, "#/components/schemas/")].(map[string]any), value, at)
	}
	if allowed, ok := schema["enum"].([]any); ok && !slices.Contains(allowed, value) {
		return fmt.Errorf("%s: %v is not one of %v", at, value, allowed)
	}
	switch schema["type"] {
	case "object":
		object, ok := value.(map[string]any)
		if !ok {
			return fmt.Errorf("%s: %v is not an object", at, value)
		}
		properties, _ := schema["properties"].(map[string]any)
		required, _ := schema["required"].([]any)
		for _, name := range required {
			if _, ok := object[name.(string)]; !ok {
				return fmt.Errorf("%s: %s is missing", at, name)
			}
		}
		for name, item := range object {
			property, ok := properties[name].(map[string]any)
			if !ok {
				if schema["additionalProperties"] == false {
					return fmt.Errorf("%s: %s is not documented", at, name)
				}
				if property, ok = schema["additionalProperties"].(map[string]any); !ok {
					continue
				}
			}
			if err := checkSchema(doc, property, item, at+"."+name); err != nil {
				return err
			}
		}
	case "array":
		items, ok := value.([]any)
		if !ok {
			return fmt.Errorf("%s: %v is not a list", at, value)
		}
		for i, item := range items {
			if err := checkSchema(doc, schema["items"].(map[string]any), item, fmt.Sprintf("%s[%d]", at, i)); err != nil {
				return err
			}
		}
	case "string":
		if _, ok := value.(string); !ok {
			return fmt.Errorf("%s: %v is not a string", at, value)
		}
	case "integer":
		if n, ok := value.(float64); !ok || n != float64(int64(n)) {
			return fmt.Errorf("%s: %v is not an integer", at, value)
		}
	case "boolean":
		if _, ok := value.(bool); !ok {
			return fmt.Errorf("%s: %v is not a boolean", at, value)
		}
	}
	return nil
}

func noModelDue(t *testing.T, db *store.Store) {
	t.Helper()
	if claim, err := db.ClaimModel(context.Background()); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("model %s is due already: %v", claim.Model.Name, err)
	}
}
