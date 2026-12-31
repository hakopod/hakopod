package api

import (
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/hakopod/hakopod/internal/cluster"
	"github.com/hakopod/hakopod/internal/models"
	"github.com/hakopod/hakopod/internal/spec"
	"github.com/hakopod/hakopod/internal/store"
)

func effectOf(plan map[string]any, kind string) map[string]any {
	for _, item := range plan["effects"].([]any) {
		if effect := item.(map[string]any); effect["kind"] == kind {
			return effect
		}
	}
	return nil
}

func listed(plan map[string]any, field string) string {
	var out []string
	for _, item := range plan[field].([]any) {
		out = append(out, item.(string))
	}
	return strings.Join(out, "\n")
}

func TestModelCatalogFitAndRedaction(t *testing.T) {
	f := newModelsFixture(t)
	catalog := f.call("GET", "/models/catalog", "", nil, 200)
	if catalog["inventory_available"] != true || catalog["gateway_status"] != "absent" {
		t.Fatalf("catalog header = %v %v", catalog["inventory_available"], catalog["gateway_status"])
	}
	if len(f.fake.excluded) != 1 {
		t.Fatalf("the catalog read the inventory %d times", len(f.fake.excluded))
	}
	fit := func(catalog map[string]any) map[string]any {
		quant := catalog["items"].([]any)[0].(map[string]any)["quants"].([]any)[0].(map[string]any)
		fit, _ := quant["fit"].(map[string]any)
		return fit
	}
	if got := fit(catalog); got["verdict"] != "fits" || got["node"] != "worker-1" {
		t.Fatalf("administrator's fit = %v", got)
	}
	reader := f.scopedKey("demo", "development", "deployments:read")
	limited := f.callAs(reader, "GET", "/models/catalog", "", nil, 200)
	if got := fit(limited); got["verdict"] != "fits" || got["node"] != "" || got["available_memory_bytes"] != float64(-1) {
		t.Fatalf("reader's fit = %v", got)
	}
	if body := string(store.JSON(limited)); strings.Contains(body, "worker-1") {
		t.Fatal("the catalog names a server to someone who cannot read nodes")
	}
	f.fake.set(func() { f.fake.nodesErr = errors.New("unreachable") })
	catalog = f.call("GET", "/models/catalog", "", nil, 200)
	if catalog["inventory_available"] != false || fit(catalog) != nil {
		t.Fatal("an unreadable cluster still produced a fit")
	}
}

func TestModelPlanAndDeploy(t *testing.T) {
	f := newModelsFixture(t)
	plan := f.call("POST", "/models/plan", "", modelRequest("small"), 200)
	name := plan["spec"].(map[string]any)["name"].(string)
	if !strings.HasPrefix(name, "model-small-") || len(name) != len("model-small-")+4 {
		t.Fatalf("application name = %q", name)
	}
	for kind, action := range map[string]string{"workload": "create", "volume": "create", "gateway": "create", "route": "create"} {
		if effect := effectOf(plan, kind); effect == nil || effect["action"] != action {
			t.Fatalf("%s effect = %v, want %s", kind, effect, action)
		}
	}
	if !strings.Contains(listed(plan, "warnings"), "runs on the CPU") {
		t.Fatalf("warnings = %s", listed(plan, "warnings"))
	}
	// Naming a default is the same request, and other workloads' memory use does
	// not change what was reviewed.
	explicit := modelRequest("small")
	explicit["context"], explicit["accelerator"] = 4096, "auto"
	f.fake.set(func() { f.fake.nodes[0].MemoryUsed += 1 << 30 })
	if again := f.call("POST", "/models/plan", "", explicit, 200); again["plan_digest"] != plan["plan_digest"] {
		t.Fatal("an equal plan has another digest")
	}

	body := map[string]any{"request": modelRequest("small"), "plan_digest": strings.Repeat("0", 64)}
	f.refused(f.key, "POST", "/models", "deploy-small", body, 409, "plan_changed")
	body["plan_digest"] = plan["plan_digest"]
	f.refused(f.key, "POST", "/models", "", body, 400, "invalid_request")
	created := f.call("POST", "/models", "deploy-small", body, 202)
	if created["status"] != "deploying" || !strings.HasSuffix(created["internal_url"].(string), ".svc.cluster.local:4000/v1") || created["public_url"] != nil {
		t.Fatalf("created model = %v", created)
	}
	for _, idem := range []string{"deploy-small", "deploy-small-again"} {
		if again := f.call("POST", "/models", idem, body, 202); again["id"] != created["id"] {
			t.Fatal("deploying the same model again created another one")
		}
	}
	if items := f.call("GET", "/models?project=demo&environment=development", "", nil, 200)["items"].([]any); len(items) != 1 {
		t.Fatalf("listed %d models", len(items))
	}
	f.call("GET", "/models/"+created["id"].(string), "", nil, 200)

	other := modelRequest("small")
	other["context"] = 8192
	f.refused(f.key, "POST", "/models/plan", "", other, 409, "model_exists")
	invalid := modelRequest("second")
	invalid["context"] = 5
	f.refused(f.key, "POST", "/models/plan", "", invalid, 400, "invalid_model")
	second := f.call("POST", "/models/plan", "", modelRequest("second"), 200)
	if effectOf(second, "gateway")["action"] != "keep" {
		t.Fatal("the second model would create another gateway")
	}
	licensed := modelRequest("llama")
	licensed["catalog_id"] = "llama3.2-3b"
	if warnings := listed(f.call("POST", "/models/plan", "", licensed, 200), "warnings"); !strings.Contains(warnings, "Llama 3.2 Community") {
		t.Fatalf("no license warning in %s", warnings)
	}
}

func TestModelApplicationNameSkipsRetiredNames(t *testing.T) {
	f := newModelsFixture(t)
	in := models.Request{Project: "demo", Environment: "development", Name: strings.Repeat("a", 28) + "-" + strings.Repeat("b", 11)}
	first, err := f.s.modelApplicationName(f.ctx, in)
	f.must(err)
	if !slug.MatchString(first) || len(first) > 40 {
		t.Fatalf("name = %q", first)
	}
	_, err = f.db.Pool.Exec(f.ctx, "INSERT INTO retired_resource_names(kind,project,environment,name,resource_id) VALUES('application','demo','development',$1,'gone')", first)
	f.must(err)
	second, err := f.s.modelApplicationName(f.ctx, in)
	f.must(err)
	again, err := f.s.modelApplicationName(f.ctx, in)
	f.must(err)
	if second == first || second != again {
		t.Fatalf("names = %q, %q, %q", first, second, again)
	}
}

func TestModelFitGates(t *testing.T) {
	f := newModelsFixture(t)
	deploy := func(body map[string]any) map[string]any {
		body["request"] = modelRequest("small")
		return body
	}
	f.fake.set(func() { f.fake.nodes[0].MemoryBytes = 2 << 30 })
	plan := f.call("POST", "/models/plan", "", modelRequest("small"), 200)
	fit := plan["fit"].(map[string]any)
	if fit["verdict"] != "does_not_fit" || len(fit["reasons"].([]any)) == 0 {
		t.Fatalf("fit = %v", fit)
	}
	message := f.refused(f.key, "POST", "/models", "too-small-1", deploy(map[string]any{"plan_digest": plan["plan_digest"], "acknowledge_unknown_fit": true}), 409, "model_does_not_fit")
	if !strings.Contains(message, "Memory") {
		t.Fatalf("refusal = %q", message)
	}

	// Free disk space that cannot be read makes the fit unknown.
	f.fake.set(func() { f.fake.nodes[0] = workerNode(); f.fake.nodes[0].DiskFreeBytes = -1 })
	f.refused(f.key, "POST", "/models", "too-small-2", deploy(map[string]any{"plan_digest": plan["plan_digest"]}), 409, "plan_changed")
	plan = f.call("POST", "/models/plan", "", modelRequest("small"), 200)
	if plan["fit"].(map[string]any)["verdict"] != "unknown" || !strings.Contains(listed(plan, "warnings"), "cannot confirm") {
		t.Fatalf("fit = %v", plan["fit"])
	}
	f.refused(f.key, "POST", "/models", "unknown-fit", deploy(map[string]any{"plan_digest": plan["plan_digest"]}), 409, "fit_unknown")

	// The ordinary preflight can find a shortage that the fit check did not.
	f.fake.set(func() {
		f.fake.report.Checks = []cluster.PreflightCheck{{Code: "node_capacity", Status: "blocked", Message: "worker-1: CPU short by 1 cores"}}
	})
	blocked := f.call("POST", "/models/plan", "", modelRequest("small"), 200)
	if fit := blocked["fit"].(map[string]any); fit["verdict"] != "does_not_fit" || !strings.Contains(listed(fit, "reasons"), "CPU short by 1 cores") {
		t.Fatalf("fit = %v", fit)
	}
	f.fake.set(func() {
		f.fake.report.Checks = nil
		f.fake.deliveryErr = errors.New("this node is reserved")
	})
	f.refused(f.key, "POST", "/models/plan", "", modelRequest("small"), 409, "delivery_unavailable")
	f.fake.set(func() { f.fake.deliveryErr = nil })
	f.call("POST", "/models", "unknown-fit", deploy(map[string]any{"plan_digest": plan["plan_digest"], "acknowledge_unknown_fit": true}), 202)
}

// Another model is accepted between this one's fit check and its acceptance.
func TestModelsDeployedTogetherShareTheServer(t *testing.T) {
	f := newModelsFixture(t)
	f.deploy("first") // creates the gateway
	race := func(name, other string, want int) map[string]any {
		t.Helper()
		body := map[string]any{"request": modelRequest(name), "plan_digest": f.call("POST", "/models/plan", "", modelRequest(name), 200)["plan_digest"]}
		f.fake.set(func() { f.fake.onNodes = func() { f.deploy(other) } })
		return f.call("POST", "/models", "deploy-"+name, body, want)
	}
	// Both fit, so the second check passes with the other model counted.
	race("roomy", "roomier", 202)

	// Room for exactly one more: the server promised three models 3084 MiB each,
	// for four requests at once, and none of them uses any of it yet.
	f.fake.set(func() {
		f.fake.nodes[0].MemoryBytes, f.fake.nodes[0].MemoryUsed, f.fake.nodes[0].MemoryRequested = 25<<29, 1<<30, 1<<30
		f.fake.nodes[0].CPUMillis = 32000
	})
	code, message := problemOf(race("one", "two", 409))
	if code != "model_does_not_fit" || !strings.Contains(message, "still promised") {
		t.Fatalf("%s: %s", code, message)
	}
	var names []string
	for _, item := range f.call("GET", "/models?project=demo&environment=development", "", nil, 200)["items"].([]any) {
		names = append(names, item.(map[string]any)["name"].(string))
	}
	if !slices.Equal(names, []string{"first", "roomier", "roomy", "two"}) {
		t.Fatal(names)
	}
	// The catalog and a new plan count the same promises.
	if fit := f.call("POST", "/models/plan", "", modelRequest("three"), 200)["fit"].(map[string]any); fit["verdict"] != "does_not_fit" {
		t.Fatal(fit)
	}
	for _, item := range f.call("GET", "/models/catalog", "", nil, 200)["items"].([]any) {
		entry := item.(map[string]any)
		if fit := entry["quants"].([]any)[0].(map[string]any)["fit"].(map[string]any); entry["id"] == "qwen3-0.6b" && fit["verdict"] != "does_not_fit" {
			t.Fatal(fit)
		}
	}
}

func TestModelRetryChecksTheFitAgain(t *testing.T) {
	f := newModelsFixture(t)
	m := f.deploy("small")
	f.finishDeployments("failed", "The server ran out of memory.")
	f.expect(f.step(m.ID), models.StatusError, models.ErrDeployFailed)
	path := "/models/" + m.ID + "/retry"
	f.fake.set(func() { f.fake.nodes[0].MemoryUsed = 30 << 30 })
	if message := f.refused(f.key, "POST", path, "", map[string]any{}, 409, "model_does_not_fit"); !strings.Contains(message, "Memory: ") {
		t.Fatal(message)
	}
	f.expect(f.model(m.ID), models.StatusError, models.ErrDeployFailed)
	f.fake.set(func() { f.fake.nodesErr = errors.New("unreachable") })
	f.refused(f.key, "POST", path, "", map[string]any{}, 503, "cluster_unavailable")
	// Unknown use was acknowledged at deployment and does not stop a retry.
	f.fake.set(func() { f.fake.nodesErr, f.fake.nodes[0].MemoryUsed, f.fake.excluded = nil, -1, nil })
	f.call("POST", path, "", map[string]any{}, 202)
	f.expect(f.model(m.ID), models.StatusDeploying, "")
	if !slices.Equal(f.fake.excluded, []string{m.ApplicationID}) {
		t.Fatal("the model's own use was counted against it", f.fake.excluded)
	}
}

func TestModelDigestApprovalChecksTheNewSize(t *testing.T) {
	f := newModelsFixture(t)
	m := f.downloading("small")
	found := strings.Repeat("b", 64)
	f.fake.set(func() { f.fake.upstream, f.fake.upstreamFound = models.ErrUpstreamDigest, found })
	m = f.step(m.ID)
	f.expect(m, models.StatusError, models.ErrUpstreamChanged)
	if view := f.call("GET", "/models/"+m.ID, "", nil, 200); view["upstream_digest"] != found {
		t.Fatalf("upstream_digest = %v", view["upstream_digest"])
	}
	path, approve := "/models/"+m.ID+"/retry", map[string]any{"accept_digest": found}
	f.fake.set(func() { f.fake.upstreamErr = errors.New("the Ollama registry did not answer") })
	f.refused(f.key, "POST", path, "", approve, 503, "registry_unavailable")
	f.fake.set(func() { f.fake.upstreamErr, f.fake.upstreamFound = nil, strings.Repeat("c", 64) })
	if message := f.refused(f.key, "POST", path, "", approve, 409, "digest_changed"); !strings.Contains(message, strings.Repeat("c", 64)) {
		t.Fatal(message)
	}
	f.fake.set(func() { f.fake.upstreamFound, f.fake.upstreamSize = found, 5<<30 })
	if message := f.refused(f.key, "POST", path, "", approve, 409, "model_does_not_fit"); !strings.Contains(message, "Volume: the download is 5.0 GiB, and this model's volume holds 2 GiB") {
		t.Fatal(message)
	}
	f.fake.set(func() { f.fake.upstreamSize, f.fake.nodes[0].DiskFreeBytes = 1<<30, 5<<30 })
	if message := f.refused(f.key, "POST", path, "", approve, 409, "model_does_not_fit"); !strings.Contains(message, "Disk: ") {
		t.Fatal(message)
	}
	if saved := f.model(m.ID); saved.Selection != m.Selection || saved.UpstreamDigest != found {
		t.Fatalf("a refused approval changed the model: %+v", saved)
	}
	f.fake.set(func() { f.fake.nodes[0].DiskFreeBytes = 200 << 30 })
	view := f.call("POST", path, "", approve, 202)
	selection := view["selection"].(map[string]any)
	if view["upstream_digest"] != nil || selection["digest"] != found || selection["download_bytes"] != float64(1<<30) || selection["memory_mib"].(float64) <= float64(m.Selection.MemoryMiB) {
		t.Fatalf("%v", view)
	}
	app, err := f.db.Application(f.ctx, m.ApplicationID)
	f.must(err)
	if got := app.Spec.Services[models.EngineService].Resources.MemoryLimit; got != models.MemoryQuantity(int64(selection["memory_mib"].(float64))) {
		t.Fatalf("the engine still has %s of memory", got)
	}
	// Later plans keep the approved size.
	f.finishDeployments("succeeded", "")
	plan := f.call("POST", "/models/"+m.ID+"/plan", "", map[string]any{}, 200)
	if plan["selection"].(map[string]any)["download_bytes"] != float64(1<<30) {
		t.Fatal(plan["selection"])
	}
}

// Only administrators can read the installation's servers, so nobody else may
// learn their free capacity or their names from a plan or a refusal.
func TestModelPlanHidesServerCapacity(t *testing.T) {
	f := newModelsFixture(t)
	writer := f.scopedKey("demo", "development", "deployments:read", "deployments:write")
	f.deploy("first") // the first model needs an administrator
	f.fake.set(func() {
		hidden := workerNode()
		hidden.Name, hidden.Ready = "secret-server", false
		f.fake.nodes = append(f.fake.nodes, hidden)
	})
	free := []string{"available_memory_bytes", "available_vram_bytes", "available_disk_bytes"}
	check := func(verdict string) map[string]any {
		t.Helper()
		plan := f.callAs(writer, "POST", "/models/plan", "", modelRequest("small"), 200)
		fit := plan["fit"].(map[string]any)
		text, _ := json.Marshal(fit)
		if fit["verdict"] != verdict || fit["capacity_hidden"] != true || strings.Contains(string(text), "secret-server") || strings.Contains(string(text), "is available on") {
			t.Fatalf("fit = %s", text)
		}
		for _, field := range free {
			if fit[field] != float64(-1) {
				t.Fatalf("%s = %v", field, fit[field])
			}
		}
		if fit["required_memory_bytes"].(float64) <= 0 {
			t.Fatal("the plan no longer says what the model needs")
		}
		return plan
	}
	check("fits")
	owner := f.call("POST", "/models/plan", "", modelRequest("small"), 200)["fit"].(map[string]any)
	if owner["capacity_hidden"] != nil || owner["available_memory_bytes"].(float64) <= 0 || !strings.Contains(listed(owner, "warnings"), "secret-server") {
		t.Fatalf("an administrator no longer sees the servers: %v", owner)
	}
	f.fake.set(func() { f.fake.nodes[0].MemoryBytes = 2 << 30 })
	plan := check("does_not_fit")
	message := f.refused(writer, "POST", "/models", "hidden-1", map[string]any{"request": modelRequest("small"), "plan_digest": plan["plan_digest"]}, 409, "model_does_not_fit")
	if strings.Contains(message, "secret-server") || strings.Contains(message, "available on") {
		t.Fatalf("the refusal shows the capacity: %s", message)
	}
}

func TestModelPermissions(t *testing.T) {
	f := newModelsFixture(t)
	writer := f.scopedKey("demo", "development", "deployments:read", "deployments:write")
	reader := f.scopedKey("demo", "development", "deployments:read")
	_, err := f.db.Pool.Exec(f.ctx, "INSERT INTO environments(project,name) VALUES('demo','production')")
	f.must(err)
	elsewhere := f.scopedKey("demo", "production", "deployments:read", "deployments:write")

	plan := f.callAs(writer, "POST", "/models/plan", "", modelRequest("small"), 200)
	if !strings.Contains(listed(plan, "warnings"), "administrator must deploy the first model") {
		t.Fatalf("warnings = %s", listed(plan, "warnings"))
	}
	body := map[string]any{"request": modelRequest("small"), "plan_digest": plan["plan_digest"]}
	f.refused(writer, "POST", "/models", "first-model", body, 403, "administrator_required")
	f.refused(reader, "POST", "/models/plan", "", modelRequest("small"), 403, "forbidden")
	f.refused(reader, "POST", "/models", "first-model", body, 403, "forbidden")
	f.refused(elsewhere, "POST", "/models/plan", "", modelRequest("small"), 403, "forbidden")

	m := f.deploy("small")
	path := "/models/" + m.ID
	f.callAs(reader, "GET", path, "", nil, 200)
	for _, key := range []string{elsewhere} {
		f.refused(key, "GET", path, "", nil, 404, "not_found")
		f.refused(key, "GET", path+"/connections", "", nil, 404, "not_found")
		f.refused(key, "GET", path+"/keys", "", nil, 404, "not_found")
	}
	f.refused(elsewhere, "GET", "/models?project=demo&environment=development", "", nil, 403, "forbidden")
	for _, call := range []struct {
		method, path string
		body         any
	}{
		{"POST", path + "/plan", map[string]any{}},
		{"POST", path + "/deploy", map[string]any{"plan_digest": "x"}},
		{"POST", path + "/retry", map[string]any{}},
		{"DELETE", path, map[string]any{"confirm_name": "small", "weights": "keep"}},
		{"POST", path + "/connection-plan", map[string]any{"application_id": "x", "service": "web"}},
		{"POST", path + "/keys", map[string]any{"name": "laptop"}},
		{"DELETE", path + "/keys/none", nil},
	} {
		f.refused(reader, call.method, call.path, "reader-request", call.body, 403, "forbidden")
	}
	// Deleting weights and creating credentials need more than deployment access.
	f.refused(writer, "DELETE", path, "writer-delete", map[string]any{"confirm_name": "small", "weights": "delete"}, 403, "forbidden")
	f.refused(writer, "POST", path+"/keys", "", map[string]any{"name": "laptop"}, 403, "forbidden")
	for _, path := range []string{"/model-gateway/plan", "/model-gateway/deploy"} {
		f.refused(writer, "POST", path, "gateway-request", map[string]any{"public": true}, 403, "forbidden")
	}
	f.callAs(writer, "GET", "/model-gateway", "", nil, 200)
	second := f.callAs(writer, "POST", "/models/plan", "", modelRequest("second"), 200)
	f.callAs(writer, "POST", "/models", "second-model", map[string]any{"request": modelRequest("second"), "plan_digest": second["plan_digest"]}, 202)
}

func TestModelNamesAreSharedWithoutLeakingScope(t *testing.T) {
	f := newModelsFixture(t)
	f.deploy("small")
	_, err := f.db.Pool.Exec(f.ctx, "INSERT INTO projects(name) VALUES('other'); INSERT INTO environments(project,name) VALUES('other','development')")
	f.must(err)
	request := modelRequest("small")
	request["project"] = "other"
	key := f.scopedKey("other", "development", "deployments:write")
	if message := f.refused(key, "POST", "/models/plan", "", request, 409, "model_name_taken"); strings.Contains(message, "demo") {
		t.Fatalf("the refusal names another project: %s", message)
	}
}

func TestModelChangeStopAndStart(t *testing.T) {
	f := newModelsFixture(t)
	m := f.ready("small")
	path := "/models/" + m.ID
	plan := f.call("POST", path+"/plan", "", map[string]any{"context": 8192}, 200)
	if f.fake.excluded[len(f.fake.excluded)-1] != m.ApplicationID {
		t.Fatal("the plan counted the model's own memory")
	}
	if plan["fit"].(map[string]any)["weights_cached"] != true || plan["expected_revision"] != float64(1) || len(plan["changes"].([]any)) == 0 {
		t.Fatalf("change plan = %v", plan)
	}
	body := map[string]any{"context": 8192, "plan_digest": plan["plan_digest"]}
	changed := f.call("POST", path+"/deploy", "change-context", body, 202)
	if changed["status"] != "deploying" || changed["selection"].(map[string]any)["context"] != float64(8192) {
		t.Fatalf("changed model = %v", changed)
	}
	if again := f.call("POST", path+"/deploy", "change-context", body, 202); again["revision"] != changed["revision"] {
		t.Fatal("a repeated request changed the model again")
	}
	body["context"] = 2048
	f.refused(f.key, "POST", path+"/deploy", "change-context", body, 409, "conflict")
	f.refused(f.key, "POST", path+"/deploy", "change-again", body, 409, "plan_changed")
	f.finishDeployments("succeeded", "")
	pulls := f.fake.pulls
	f.expect(f.step(m.ID), models.StatusDownloading, "")
	f.expect(f.step(m.ID), models.StatusLoading, "")
	if f.fake.pulls != pulls {
		t.Fatal("weights on disk were downloaded again")
	}

	f.refused(f.key, "DELETE", path, "stop-model", map[string]any{"confirm_name": "small"}, 400, "invalid_request")
	f.refused(f.key, "DELETE", path, "stop-model", map[string]any{"confirm_name": "wrong", "weights": "keep"}, 400, "invalid_request")
	f.call("DELETE", path, "stop-model", map[string]any{"confirm_name": "small", "weights": "keep"}, 202)
	f.expect(f.step(m.ID), models.StatusStopping, "")
	f.finishDeployments("succeeded", "")
	stopped := f.step(m.ID)
	f.expect(stopped, models.StatusStopped, "")
	if !stopped.WeightsCached || stopped.Published {
		t.Fatalf("stopped model = %+v", stopped)
	}
	f.refused(f.key, "POST", "/models", "deploy-stopped", map[string]any{"request": modelRequest("small"), "plan_digest": "x"}, 409, "model_exists")
	start := f.call("POST", path+"/plan", "", map[string]any{}, 200)
	f.call("POST", path+"/deploy", "start-model", map[string]any{"plan_digest": start["plan_digest"]}, 202)
}

func TestModelParallelRequests(t *testing.T) {
	f := newModelsFixture(t)
	parallel := func(body map[string]any) any { return body["selection"].(map[string]any)["parallel_requests"] }
	plan := f.call("POST", "/models/plan", "", modelRequest("many"), 200)
	if parallel(plan) != float64(4) || plan["request"].(map[string]any)["parallel_requests"] != float64(4) {
		t.Fatalf("automatic plan = %v", plan["request"])
	}
	// The reviewed number stays valid when the free memory changes the automatic one.
	f.fake.set(func() { f.fake.nodes[0].MemoryUsed = f.fake.nodes[0].MemoryBytes - 5<<30 })
	if again := f.call("POST", "/models/plan", "", modelRequest("many"), 200); parallel(again) == float64(4) {
		t.Fatal("the automatic number did not follow the free memory")
	}
	out := f.call("POST", "/models", "deploy-many", map[string]any{"request": plan["request"], "plan_digest": plan["plan_digest"]}, 202)
	path := "/models/" + out["id"].(string)

	if keep := f.call("POST", path+"/plan", "", map[string]any{"context": 2048}, 200); parallel(keep) != float64(4) {
		t.Fatalf("a change of context chose %v requests", parallel(keep))
	}
	change := map[string]any{"parallel_requests": 1}
	change["plan_digest"] = f.call("POST", path+"/plan", "", change, 200)["plan_digest"]
	if changed := f.call("POST", path+"/deploy", "one-at-a-time", change, 202); parallel(changed) != float64(1) {
		t.Fatalf("changed model = %v", changed)
	}
	change["parallel_requests"] = 2
	f.refused(f.key, "POST", path+"/deploy", "one-at-a-time", change, 409, "conflict")
	f.refused(f.key, "POST", path+"/plan", "", map[string]any{"parallel_requests": 3}, 400, "invalid_model")
}

func TestModelDeleteWeightsTwice(t *testing.T) {
	f := newModelsFixture(t)
	m := f.ready("small")
	path, body := "/models/"+m.ID, map[string]any{"confirm_name": "small", "weights": "delete"}
	f.call("DELETE", path, "delete-model-1", body, 202)
	f.call("DELETE", path, "delete-model-2", body, 202)
	f.finishDeployments("succeeded", "")
	if deleted := f.step(m.ID); deleted.Status != models.StatusDeleted {
		t.Fatalf("model is %s: %s", deleted.Status, deleted.Message)
	}
	if again := f.call("DELETE", path, "delete-model-3", body, 202); again["status"] != "deleted" {
		t.Fatalf("second deletion = %v", again)
	}
	plan := f.call("POST", "/models/plan", "", modelRequest("small"), 200)
	if plan["spec"].(map[string]any)["name"] == m.Application {
		t.Fatal("a deleted application name was planned again")
	}
}

func TestModelKeysAreShownOnce(t *testing.T) {
	f := newModelsFixture(t)
	m := f.deploy("small")
	path := "/models/" + m.ID + "/keys"
	// A delegated credential needs an explicit grant to create credentials.
	f.refused(f.key, "POST", path, "", map[string]any{"name": "laptop", "requests_per_minute": 60}, 403, "forbidden")
	manager := f.credentialKey()
	created := f.callAs(manager, "POST", path, "", map[string]any{"name": "laptop", "requests_per_minute": 60}, 201)
	value, key := created["value"].(string), created["key"].(map[string]any)
	if !strings.HasPrefix(value, "sk-hakopod-") {
		t.Fatal("no key value was returned")
	}
	if list := string(store.JSON(f.call("GET", path, "", nil, 200))); strings.Contains(list, value) || strings.Contains(list, "hash") || !strings.Contains(list, "laptop") {
		t.Fatalf("listed keys = %s", list)
	}
	f.refused(manager, "POST", path, "", map[string]any{"name": "", "requests_per_minute": 60}, 400, "invalid_request")
	f.refused(manager, "POST", path, "", map[string]any{"name": "x", "requests_per_minute": -1}, 400, "invalid_request")
	for range 2 {
		f.call("DELETE", path+"/"+key["id"].(string), "", nil, 200)
	}
}

func TestModelGatewayPublicRoute(t *testing.T) {
	f := newModelsFixture(t)
	if g := f.call("GET", "/model-gateway", "", nil, 200); g["status"] != "absent" || g["version"] == "" || g["hostname"] != "models.apps.example.test" {
		t.Fatalf("absent gateway = %v", g)
	}
	f.refused(f.key, "POST", "/model-gateway/plan", "", map[string]any{"public": true}, 409, "gateway_absent")
	m := f.ready("small")
	f.s.ConfigureModels("")
	f.refused(f.key, "POST", "/model-gateway/plan", "", map[string]any{"public": true}, 409, "app_domain_missing")
	f.s.ConfigureModels("apps.example.test")
	plan := f.call("POST", "/model-gateway/plan", "", map[string]any{"public": true}, 200)
	if effect := effectOf(plan, "domain"); effect["action"] != "create" || !strings.Contains(effect["detail"].(string), "/v1/chat/completions") {
		t.Fatalf("domain effect = %v", effect)
	}
	f.refused(f.key, "POST", "/model-gateway/deploy", "gateway-public", map[string]any{"public": false, "plan_digest": plan["plan_digest"]}, 409, "plan_changed")
	body := map[string]any{"public": true, "plan_digest": plan["plan_digest"]}
	for range 2 {
		if g := f.call("POST", "/model-gateway/deploy", "gateway-public", body, 202); g["public"] != true || g["public_url"] != "https://models.apps.example.test/v1" {
			t.Fatalf("public gateway = %v", g)
		}
	}
	if g := f.gateway(); g.Status != "deploying" {
		t.Fatalf("gateway is %s while its new revision is queued", g.Status)
	}
	f.finishDeployments("succeeded", "")
	if g := f.gateway(); g.Status != "ready" || !g.Public {
		t.Fatalf("gateway = %+v", g)
	}
	if got := f.call("GET", "/models/"+m.ID, "", nil, 200); got["public_url"] != "https://models.apps.example.test/v1" {
		t.Fatalf("model = %v", got)
	}
}

func TestModelConnectAndDisconnect(t *testing.T) {
	f := newModelsFixture(t)
	first := f.ready("small")
	second := f.deploy("second")
	f.finishDeployments("succeeded", "")
	app := f.consumer("shop", "[services.web.env]\nOPENAI_BASE_URL='https://api.example.com/v1'\nOPENAI_MODEL='gpt'\n[services.web.secrets.OPENAI_API_KEY]\nref='openai'\n")
	connection := func(change map[string]any) map[string]any {
		out := map[string]any{"application_id": app.ID, "service": "web"}
		maps.Copy(out, change)
		return out
	}
	connect := func(m models.Model, idem string, in map[string]any) map[string]any {
		t.Helper()
		plan := f.call("POST", "/models/"+m.ID+"/connection-plan", "", in, 200)
		body := map[string]any{"connection": in, "plan_digest": plan["plan_digest"], "confirm_application": "shop"}
		d := f.call("POST", "/models/"+m.ID+"/connect", idem, body, 202)
		if again := f.call("POST", "/models/"+m.ID+"/connect", idem, body, 202); again["id"] != d["id"] {
			t.Fatal("a repeated request deployed again")
		}
		f.finishDeployments("succeeded", "")
		return plan
	}
	saved := func() spec.Service {
		t.Helper()
		a, err := f.db.Application(f.ctx, app.ID)
		f.must(err)
		return a.Spec.Services["web"]
	}

	in := connection(map[string]any{"model_variable": "OPENAI_MODEL"})
	path := "/models/" + first.ID
	plan := f.call("POST", path+"/connection-plan", "", in, 200)
	for _, want := range []string{"OPENAI_BASE_URL is already set", "OPENAI_API_KEY already reads a secret", "OPENAI_MODEL is already set"} {
		if !strings.Contains(listed(plan, "warnings"), want) {
			t.Fatalf("no %q in %s", want, listed(plan, "warnings"))
		}
	}
	if effectOf(plan, "key")["action"] != "create" {
		t.Fatalf("key effect = %v", effectOf(plan, "key"))
	}
	body := map[string]any{"connection": in, "plan_digest": plan["plan_digest"], "confirm_application": "other"}
	f.refused(f.key, "POST", path+"/connect", "connect-wrong", body, 400, "invalid_request")
	body["confirm_application"], body["plan_digest"] = "shop", "stale"
	f.refused(f.key, "POST", path+"/connect", "connect-stale", body, 409, "plan_changed")

	connect(first, "connect-first", in)
	svc := saved()
	if svc.Bindings["OPENAI_BASE_URL"].ModelGateway != "url" || svc.Bindings["OPENAI_API_KEY"].Models[0] != "small" || svc.Env["OPENAI_MODEL"] != "small" || len(svc.Secrets) != 0 {
		t.Fatalf("connected service = %+v", svc)
	}
	runtime, err := f.s.resolveModelRuntime(f.ctx, app.ID, spec.Application{Services: map[string]spec.Service{"web": svc}})
	if err != nil || !strings.HasPrefix(runtime.Key, "sk-hakopod-") || !strings.HasSuffix(runtime.URL, ":4000/v1") {
		t.Fatalf("resolved role %q and URL %q: %v", runtime.Role, runtime.URL, err)
	}
	if message := f.refused(f.key, "DELETE", path, "delete-connected", map[string]any{"confirm_name": "small", "weights": "keep"}, 409, "conflict"); !strings.Contains(message, "shop") {
		t.Fatalf("refusal = %s", message)
	}

	plan = connect(second, "connect-second", connection(nil))
	if !strings.Contains(listed(plan, "warnings"), "not ready yet") {
		t.Fatalf("warnings = %s", listed(plan, "warnings"))
	}
	if got := saved().Bindings["OPENAI_API_KEY"].Models; strings.Join(got, ",") != "second,small" {
		t.Fatalf("allowed models = %v", got)
	}
	if items := f.call("GET", path+"/connections", "", nil, 200)["items"].([]any); len(items) != 1 {
		t.Fatalf("connections = %v", items)
	}

	plan = connect(first, "disconnect-first", connection(map[string]any{"disconnect": true}))
	if !strings.Contains(listed(plan, "warnings"), "OPENAI_MODEL still names small") || effectOf(plan, "key")["action"] != "update" {
		t.Fatalf("disconnect plan = %v", plan)
	}
	f.refused(f.key, "POST", path+"/connection-plan", "", connection(map[string]any{"disconnect": true}), 400, "not_connected")
	connect(second, "disconnect-second", connection(map[string]any{"disconnect": true}))
	if svc = saved(); len(svc.Bindings) != 0 || svc.Env["OPENAI_MODEL"] != "small" {
		t.Fatalf("disconnected service = %+v", svc)
	}
	connect(first, "connect-again", in)
	connect(first, "disconnect-again", connection(map[string]any{"disconnect": true}))
	if svc = saved(); len(svc.Bindings) != 0 || len(svc.Env) != 0 {
		t.Fatalf("disconnecting the last model left %+v", svc)
	}
}

func TestModelConnectionValidation(t *testing.T) {
	f := newModelsFixture(t)
	m := f.deploy("small")
	f.finishDeployments("succeeded", "")
	app := f.consumer("shop", "")
	path := "/models/" + m.ID + "/connection-plan"
	for _, test := range []struct {
		change map[string]any
		code   string
	}{
		{map[string]any{"service": "missing"}, "invalid_service"},
		{map[string]any{"url_variable": "1BAD"}, "invalid_variable"},
		{map[string]any{"key_variable": "A-B"}, "invalid_variable"},
		{map[string]any{"url_variable": "SAME", "key_variable": "SAME"}, "invalid_variable"},
		{map[string]any{"model_variable": "OPENAI_API_KEY"}, "invalid_variable"},
		{map[string]any{"application_id": m.ApplicationID, "service": "engine"}, "invalid_connection"},
	} {
		in := map[string]any{"application_id": app.ID, "service": "web"}
		maps.Copy(in, test.change)
		f.refused(f.key, "POST", path, "", in, 400, test.code)
	}
	_, err := f.db.Pool.Exec(f.ctx, "INSERT INTO projects(name) VALUES('other'); INSERT INTO environments(project,name) VALUES('other','development')")
	f.must(err)
	d, err := f.db.Accept(f.ctx, f.admin, "other", "development", app.Spec, 0, "other-project-app")
	f.must(err)
	f.refused(f.key, "POST", path, "", map[string]any{"application_id": d.ApplicationID, "service": "web"}, 400, "invalid_connection")
}

func TestModelsAreRefusedInManagedCloud(t *testing.T) {
	f := newModelsFixture(t)
	f.s.Auth.DeploymentMode = cluster.DeploymentManagedCloud
	f.refused(f.key, "POST", "/models/plan", "", modelRequest("small"), 409, "models_unavailable")
}
