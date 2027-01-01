package api

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hakopod/hakopod/internal/cluster"
	"github.com/hakopod/hakopod/internal/models"
	"github.com/hakopod/hakopod/internal/models/hubtest"
)

const apiHubToken = "hf_ApiTestTokenThatMustNotLeak"

// hubFake reads from a stand-in Hub and only plays the download.
type hubFake struct {
	*models.Hub
	f         *modelsFixture
	tokens    []string
	downloads []models.Selection
	fail      error
}

func (h *hubFake) Download(_ context.Context, _ models.Exec, _ models.Dial, s models.Selection, token string, progress func(models.Progress)) error {
	h.tokens, h.downloads = append(h.tokens, token), append(h.downloads, s)
	if h.fail != nil {
		return h.fail
	}
	progress(models.Progress{CompletedBytes: s.DownloadBytes, TotalBytes: s.DownloadBytes})
	h.f.fake.set(func() { h.f.fake.seen.Present, h.f.fake.seen.Digest = true, s.Digest })
	return nil
}

func hubModel(seed string) hubtest.Repo {
	commit := hubtest.Commit("a")
	return hubtest.Repo{Head: commit, License: "apache-2.0", Commits: map[string]map[string][]byte{commit: {
		"tiny-Q4_K_M.gguf": hubtest.Llama(seed).Bytes(), "tiny-Q8_0.gguf": hubtest.Llama(seed + "8").Bytes(),
	}}}
}

func newHubFixture(t *testing.T) (*modelsFixture, *hubtest.Server, *hubFake) {
	f := newModelsFixture(t)
	server := hubtest.New(t)
	hub := &hubFake{Hub: models.NewHubAt(server.Hub, server.Downloads), f: f}
	f.s.modelTestHub = hub
	server.Put("maker/tiny-GGUF", hubModel("tiny"))
	return f, server, hub
}

func hubRequest(name, model string) map[string]any {
	return map[string]any{"project": "demo", "environment": "development", "name": name, "catalog_id": model, "quant": ""}
}

const hubScope = "?project=demo&environment=development"

func inspectPath(model string) string {
	return "/models/hugging-face" + hubScope + "&model=" + url.QueryEscape(model)
}

// deployHub plans a model and deploys exactly what the plan answered.
func (f *modelsFixture) deployHub(name, model string) models.Model {
	f.Helper()
	plan := f.call("POST", "/models/plan", "", hubRequest(name, model), 200)
	out := f.call("POST", "/models", "deploy-"+name, map[string]any{"request": plan["request"], "plan_digest": plan["plan_digest"]}, 202)
	return f.model(out["id"].(string))
}

func TestHuggingFaceModelFromLookupToReady(t *testing.T) {
	f, server, hub := newHubFixture(t)
	view := f.call("GET", inspectPath("https://huggingface.co/maker/tiny-GGUF"), "", nil, 200)
	entry := view["entry"].(map[string]any)
	if view["publisher"] != "maker" || view["commit"] != hubtest.Commit("a") || view["gated"] != "no" || view["selected_quant"] != "Q4_K_M" || entry["default_quant"] != "Q4_K_M" || view["token_saved"] != false {
		t.Fatalf("%+v", view)
	}
	for _, quant := range entry["quants"].([]any) {
		if quant.(map[string]any)["fit"].(map[string]any)["verdict"] != "fits" {
			t.Fatalf("%+v", quant)
		}
	}

	plan := f.call("POST", "/models/plan", "", hubRequest("tiny", "hf.co/maker/tiny-GGUF"), 200)
	request, selection := plan["request"].(map[string]any), plan["selection"].(map[string]any)
	if request["quant"] != "Q4_K_M" || request["commit"] != hubtest.Commit("a") || request["revision"] != "main" {
		t.Fatalf("%+v", request)
	}
	source := selection["hugging_face"].(map[string]any)
	digest := hubtest.SHA(hubtest.Llama("tiny").Bytes())
	if selection["digest"] != digest || source["license"] != "apache-2.0" || source["files"].([]any)[0].(map[string]any)["sha256"] != digest {
		t.Fatalf("%+v", selection)
	}
	spec := plan["spec"].(map[string]any)
	if network := spec["networks"].(map[string]any)["default"].(map[string]any); network["internal"] != true {
		t.Fatalf("the engine has internet access: %+v", network)
	}
	if text := fmt.Sprint(plan["warnings"]); !strings.Contains(text, "maker publishes these files") || strings.Contains(text, "license") {
		t.Fatal(text)
	}

	m := f.deployHub("tiny", "maker/tiny-GGUF")
	if m.Selection.HuggingFace == nil || m.Selection.HuggingFace.Commit != hubtest.Commit("a") || m.Selection.CatalogID != "hf.co/maker/tiny-GGUF" {
		t.Fatalf("%+v", m.Selection)
	}
	f.finishDeployments("succeeded", "")
	f.expect(f.step(m.ID), models.StatusDownloading, "")
	f.expect(f.step(m.ID), models.StatusLoading, "")
	f.expect(f.step(m.ID), models.StatusPublishing, "")
	if len(hub.downloads) != 1 || hub.tokens[0] != "" || f.fake.pulls != 0 {
		t.Fatalf("%d downloads with %q, %d registry pulls", len(hub.downloads), hub.tokens, f.fake.pulls)
	}
	// Changing it uses what was saved, also when Hugging Face does not answer.
	server.Intercept(func(w http.ResponseWriter, _ *http.Request, _ bool) bool { w.WriteHeader(503); return true })
	changed := f.call("POST", "/models/"+m.ID+"/plan", "", map[string]any{"context": 4096}, 200)
	if s := changed["selection"].(map[string]any); s["context"] != float64(4096) || s["digest"] != digest || s["hugging_face"] == nil {
		t.Fatalf("%+v", s)
	}
}

func TestHuggingFacePlanIsPinned(t *testing.T) {
	f, server, _ := newHubFixture(t)
	plan := f.call("POST", "/models/plan", "", hubRequest("tiny", "hf.co/maker/tiny-GGUF:q8_0"), 200)
	if plan["request"].(map[string]any)["quant"] != "Q8_0" {
		t.Fatalf("%+v", plan["request"])
	}
	// The branch moves between the review and the deployment.
	repo := hubModel("tiny")
	repo.Commits[hubtest.Commit("b")] = map[string][]byte{"tiny-Q8_0.gguf": hubtest.Llama("newer").Bytes()}
	repo.Head = hubtest.Commit("b")
	server.Put("maker/tiny-GGUF", repo)
	loose := hubRequest("tiny", "hf.co/maker/tiny-GGUF:q8_0")
	f.refused(f.key, "POST", "/models", "deploy-loose", map[string]any{"request": loose, "plan_digest": plan["plan_digest"]}, 409, "plan_changed")
	out := f.call("POST", "/models", "deploy-pinned", map[string]any{"request": plan["request"], "plan_digest": plan["plan_digest"]}, 202)
	if m := f.model(out["id"].(string)); m.Selection.HuggingFace.Commit != hubtest.Commit("a") {
		t.Fatalf("%+v", m.Selection.HuggingFace)
	}
	// Repeating a request whose answer was lost returns the same model.
	again := f.call("POST", "/models", "deploy-again", map[string]any{"request": plan["request"], "plan_digest": plan["plan_digest"]}, 202)
	if again["id"] != out["id"] {
		t.Fatal("a second model was made")
	}
}

func TestHuggingFaceTokenAPI(t *testing.T) {
	var logged bytes.Buffer
	before := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logged, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(before) })

	f, server, hub := newHubFixture(t)
	gated := hubModel("gated")
	gated.Gated, gated.License = "manual", "llama3.1"
	server.Put("maker/gated", gated)
	server.Token(apiHubToken, "maker/gated")
	server.Token("hf_valid_without_access")
	path := "/models/hugging-face/token" + hubScope
	writer := f.scopedKey("demo", "development", "deployments:read", "deployments:write")
	reader := f.scopedKey("demo", "development", "deployments:read")

	if out := f.call("GET", path, "", nil, 200); out["saved"] != false {
		t.Fatalf("%+v", out)
	}
	message := f.refused(writer, "POST", "/models/plan", "", hubRequest("gated", "maker/gated"), 409, "hugging_face_token_required")
	if !strings.Contains(message, "terms") {
		t.Fatal(message)
	}
	f.refused(reader, "PUT", path, "", map[string]any{"token": apiHubToken}, 403, "forbidden")
	f.refused(reader, "GET", path, "", nil, 403, "forbidden")
	f.refused(reader, "GET", inspectPath("maker/gated"), "", nil, 403, "forbidden")
	f.refused(writer, "PUT", path, "", map[string]any{"token": "hf two words"}, 400, "invalid_token")
	f.refused(writer, "PUT", path, "", map[string]any{"token": "hf_wrong_token"}, 409, "hugging_face_token_refused")

	f.callAs(writer, "PUT", path, "", map[string]any{"token": "hf_valid_without_access"}, 200)
	f.refused(writer, "GET", inspectPath("maker/gated"), "", nil, 409, "hugging_face_terms_required")
	saved := f.callAs(writer, "PUT", path, "", map[string]any{"token": apiHubToken + "\n"}, 200)
	if saved["saved"] != true || saved["confirmed"] != true || strings.Contains(fmt.Sprint(saved), apiHubToken) {
		t.Fatalf("%+v", saved)
	}
	view := f.callAs(writer, "GET", inspectPath("maker/gated"), "", nil, 200)
	if view["gated"] != "manual" || view["token_used"] != true || view["token_saved"] != true {
		t.Fatalf("%+v", view)
	}
	plan := f.call("POST", "/models/plan", "", hubRequest("gated", "maker/gated"), 200)
	warnings := fmt.Sprint(plan["warnings"])
	for _, want := range []string{"gated", "token saved for this environment", "llama3.1"} {
		if !strings.Contains(warnings, want) {
			t.Fatalf("%q is missing from %s", want, warnings)
		}
	}
	// Saved all the same when Hugging Face cannot be asked, and said so.
	server.Intercept(func(w http.ResponseWriter, _ *http.Request, _ bool) bool { w.WriteHeader(503); return true })
	if out := f.callAs(writer, "PUT", path, "", map[string]any{"token": apiHubToken}, 200); out["saved"] != true || out["confirmed"] != false {
		t.Fatalf("%+v", out)
	}
	server.Intercept(nil)
	// Another environment has no use of it.
	other := hubRequest("gated-two", "maker/gated")
	_, err := f.db.Pool.Exec(f.ctx, "INSERT INTO projects(name) VALUES('second'); INSERT INTO environments(project,name) VALUES('second','development')")
	f.must(err)
	other["project"] = "second"
	f.refused(f.key, "POST", "/models/plan", "", other, 409, "hugging_face_token_required")

	m := f.deployHub("gated", "maker/gated")
	f.finishDeployments("succeeded", "")
	f.step(m.ID)
	f.expect(f.step(m.ID), models.StatusLoading, "")
	if !slices.Equal(hub.tokens, []string{apiHubToken}) {
		t.Fatalf("downloaded with %q", hub.tokens)
	}
	// A token sealed with another key, as after a restore, says what to do.
	_, err = f.db.Pool.Exec(f.ctx, "UPDATE model_hugging_face_tokens SET sealed=set_byte(sealed,20,get_byte(sealed,20)#1)")
	f.must(err)
	if text := f.refused(writer, "GET", inspectPath("maker/tiny"), "", nil, 409, "hugging_face_token_refused"); !strings.Contains(text, "Save it again, or remove it") {
		t.Fatal(text)
	}
	f.refused(writer, "POST", "/models/plan", "", hubRequest("unreadable", "maker/gated"), 409, "hugging_face_token_refused")
	if out := f.callAs(writer, "DELETE", path, "", nil, 200); out["deleted"] != true {
		t.Fatalf("%+v", out)
	}

	// The token is in no table in clear, no log line and no workload.
	rows, err := f.db.Pool.Query(f.ctx, "SELECT spec::text FROM deployments UNION ALL SELECT spec::text FROM applications UNION ALL SELECT selection::text||message FROM models UNION ALL SELECT metadata::text||resource FROM audit_events")
	f.must(err)
	defer rows.Close()
	for rows.Next() {
		var text string
		f.must(rows.Scan(&text))
		if strings.Contains(text, apiHubToken) {
			t.Fatal("the token was saved in clear")
		}
	}
	f.must(rows.Err())
	if strings.Contains(logged.String(), apiHubToken) {
		t.Fatal("the token was logged")
	}
}

func TestHuggingFaceRefusals(t *testing.T) {
	f, server, _ := newHubFixture(t)
	server.Put("maker/original", hubtest.Repo{Head: hubtest.Commit("a"), Commits: map[string]map[string][]byte{hubtest.Commit("a"): {"model.safetensors": []byte("x")}}})
	server.Conversion("maker/original", "someone/original-GGUF", 7, false)
	server.Put("maker/strange", hubtest.Repo{Head: hubtest.Commit("a"), Commits: map[string]map[string][]byte{hubtest.Commit("a"): {"m-Q4_0.gguf": hubtest.Llama("x").Set("general.architecture", "whisper").Bytes()}}})

	view := f.call("GET", inspectPath("maker/original"), "", nil, 200)
	reason := view["problem"].(map[string]any)
	conversion := view["conversions"].([]any)[0].(map[string]any)
	if reason["code"] != "hugging_face_no_gguf" || view["entry"] != nil || conversion["repository"] != "someone/original-GGUF" || conversion["publisher"] != "someone" {
		t.Fatalf("%+v", view)
	}
	view = f.call("GET", inspectPath("maker/strange"), "", nil, 200)
	if reason = view["problem"].(map[string]any); reason["code"] != "hugging_face_unsupported" || !strings.Contains(reason["message"].(string), "whisper") {
		t.Fatalf("%+v", view)
	}
	plan := func(model string, change map[string]any, status int, code string) {
		t.Helper()
		request := hubRequest("m", model)
		for key, value := range change {
			request[key] = value
		}
		f.refused(f.key, "POST", "/models/plan", "", request, status, code)
	}
	plan("hf.co/maker/original", nil, 409, "hugging_face_no_gguf")
	plan("hf.co/maker/strange", nil, 409, "hugging_face_unsupported")
	plan("hf.co/maker/missing", nil, 404, "hugging_face_not_found")
	plan("hf.co/maker/../../x", nil, 400, "hugging_face_invalid")
	plan("hf.co/maker/tiny-GGUF", map[string]any{"quant": "Q2_K"}, 404, "hugging_face_not_found")
	plan("hf.co/maker/tiny-GGUF", map[string]any{"revision": "../x"}, 400, "hugging_face_invalid")
	plan("hf.co/maker/tiny-GGUF", map[string]any{"commit": "main"}, 400, "hugging_face_invalid")
	plan("hf.co/maker/tiny-GGUF", map[string]any{"commit": hubtest.Commit("f")}, 404, "hugging_face_not_found")
	plan("qwen3-0.6b", map[string]any{"quant": "Q4_K_M", "commit": hubtest.Commit("a")}, 400, "invalid_model")
	server.Intercept(func(w http.ResponseWriter, _ *http.Request, _ bool) bool { w.WriteHeader(429); return true })
	plan("hf.co/maker/tiny-GGUF", nil, 503, "hugging_face_rate_limited")
}

func TestHuggingFaceSuggestsAVersionThatFits(t *testing.T) {
	f, server, _ := newHubFixture(t)
	big := hubtest.Llama("big")
	big.Tensors, big.Data = []hubtest.Tensor{{Name: "token_embd.weight", Dimensions: []uint64{256, 60000}}}, 256*60000*4
	commit := hubtest.Commit("b")
	server.Put("maker/two", hubtest.Repo{Head: commit, License: "apache-2.0", Commits: map[string]map[string][]byte{commit: {
		"two-Q4_K_M.gguf": big.Bytes(), "two-Q3_K_M.gguf": hubtest.Llama("small").Bytes()}}})
	size := func(change func(*models.Node)) {
		node := workerNode()
		node.MemoryRequested, node.MemoryUsed = 0, 0
		change(&node)
		f.fake.set(func() { f.fake.nodes = []models.Node{node} })
	}
	look := func() (view, entry map[string]any) {
		view = f.call("GET", inspectPath("maker/two"), "", nil, 200)
		return view, view["entry"].(map[string]any)
	}
	_, entry := look()
	needed := func(i int) int64 {
		return int64(entry["quants"].([]any)[i].(map[string]any)["fit"].(map[string]any)["required_memory_bytes"].(float64))
	}
	small, large := needed(0), needed(1)
	if large-small < 50<<20 {
		t.Fatal(small, large)
	}

	// Room for the small one only. 512 MiB stay free on every server.
	size(func(n *models.Node) { n.MemoryBytes = (small+large)/2 + 512<<20 })
	view, entry := look()
	if view["suggested_quant"] != "Q3_K_M" || view["selected_quant"] != "Q3_K_M" || entry["default_quant"] != "Q3_K_M" {
		t.Fatalf("%v %v %v", view["suggested_quant"], view["selected_quant"], entry["default_quant"])
	}
	plan := f.call("POST", "/models/plan", "", hubRequest("two", "maker/two"), 200)
	if got := plan["fit"].(map[string]any); plan["request"].(map[string]any)["quant"] != "Q3_K_M" || got["verdict"] != "fits" {
		t.Fatalf("%+v %+v", plan["request"], got)
	}
	if s := plan["selection"].(map[string]any); s["digest"] != hubtest.SHA(hubtest.Llama("small").Bytes()) {
		t.Fatalf("the plan has the facts of another version: %+v", s)
	}
	// Asked for the large one, the plan offers the small one.
	request := hubRequest("two", "maker/two")
	request["quant"] = "Q4_K_M"
	got := f.call("POST", "/models/plan", "", request, 200)["fit"].(map[string]any)
	if s, _ := got["suggestion"].(map[string]any); got["verdict"] != "does_not_fit" || s["quant"] != "Q3_K_M" || s["catalog_id"] != "hf.co/maker/two" {
		t.Fatalf("%+v", got)
	}
	if view = f.call("GET", inspectPath("hf.co/maker/two:Q4_K_M"), "", nil, 200); view["selected_quant"] != "Q4_K_M" || view["suggested_quant"] != "Q3_K_M" {
		t.Fatalf("%+v", view)
	}

	// Room for none.
	size(func(n *models.Node) { n.MemoryBytes = 600 << 20 })
	if view, _ = look(); view["suggested_quant"] != nil || view["selected_quant"] != nil {
		t.Fatalf("%+v", view)
	}
	got = f.call("POST", "/models/plan", "", hubRequest("two", "maker/two"), 200)["fit"].(map[string]any)
	if text := fmt.Sprint(got["suggestion"]); !strings.Contains(text, "No version of this model is known to fit") {
		t.Fatal(text)
	}
}

func TestHuggingFaceLookupsWaitForATurn(t *testing.T) {
	f, server, _ := newHubFixture(t)
	arrived, leave := make(chan struct{}, modelHubLookups*4), make(chan struct{})
	server.Intercept(func(http.ResponseWriter, *http.Request, bool) bool {
		select {
		case arrived <- struct{}{}:
		default:
		}
		<-leave
		return false
	})
	finished := make(chan error, modelHubLookups)
	for range modelHubLookups {
		go func() {
			ctx, cancel := context.WithTimeout(f.ctx, 30*time.Second)
			defer cancel()
			done, err := f.s.hubLookup(ctx)
			if err == nil {
				_, _, err = f.s.readHuggingFace(ctx, "maker/tiny-GGUF", "", "", "")
				done()
				done() // the second call must not free another turn
			}
			finished <- err
		}()
	}
	for range modelHubLookups {
		<-arrived
	}
	ctx, cancel := context.WithTimeout(f.ctx, 100*time.Millisecond)
	defer cancel()
	if _, err := f.s.hubLookup(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("one lookup too many: %v", err)
	}
	close(leave)
	for range modelHubLookups {
		f.must(<-finished)
	}
	if n := len(f.s.hub.ready().slots); n != 0 {
		t.Fatalf("%d turns were not given back", n)
	}
	f.call("GET", inspectPath("maker/tiny-GGUF"), "", nil, 200)
}

func TestHuggingFaceUpstreamChange(t *testing.T) {
	f, server, hub := newHubFixture(t)
	m := f.deployHub("tiny", "maker/tiny-GGUF")
	f.finishDeployments("succeeded", "")
	f.step(m.ID)

	// The approved commit disappears and other bytes take its name.
	newer := hubtest.Llama("newer").Set("llama.context_length", uint32(16384)).Bytes()
	server.Put("maker/tiny-GGUF", hubtest.Repo{Head: hubtest.Commit("b"), Commits: map[string]map[string][]byte{hubtest.Commit("b"): {"tiny-Q4_K_M.gguf": newer}}})
	failed := f.step(m.ID)
	f.expect(failed, models.StatusError, models.ErrUpstreamChanged)
	if failed.UpstreamDigest != hubtest.SHA(newer) || !strings.Contains(failed.Message, "Hugging Face") || strings.Contains(failed.Message, "Ollama") || len(hub.downloads) != 0 {
		t.Fatalf("%+v", failed)
	}
	f.refused(f.key, "POST", "/models/"+m.ID+"/retry", "", map[string]any{"accept_digest": strings.Repeat("1", 64)}, 409, "digest_changed")
	f.call("POST", "/models/"+m.ID+"/retry", "", map[string]any{"accept_digest": failed.UpstreamDigest}, 202)
	approved := f.model(m.ID)
	source := approved.Selection.HuggingFace
	if approved.Selection.Digest != failed.UpstreamDigest || source.Commit != hubtest.Commit("b") || source.ContextLength != 16384 || approved.Selection.DownloadBytes != int64(len(newer)) {
		t.Fatalf("%+v", approved.Selection)
	}
	f.finishDeployments("succeeded", "")
	f.step(m.ID)
	f.expect(f.step(m.ID), models.StatusLoading, "")
}

func TestHuggingFaceDownloadFailures(t *testing.T) {
	f, server, hub := newHubFixture(t)
	m := f.deployHub("tiny", "maker/tiny-GGUF")
	f.finishDeployments("succeeded", "")
	f.step(m.ID)
	// Not reachable: try again later, as for the registry.
	server.Intercept(func(w http.ResponseWriter, _ *http.Request, _ bool) bool { w.WriteHeader(503); return true })
	waiting := f.step(m.ID)
	f.expect(waiting, models.StatusDownloading, models.ErrDownloadFailed)
	if waiting.Attempts != 1 || !strings.Contains(waiting.NextStep, "huggingface.co") {
		t.Fatalf("%+v", waiting)
	}
	server.Intercept(nil)
	// The engine does not accept the complete files.
	hub.fail = fmt.Errorf("%w: unsupported", models.ErrLoad)
	f.expect(f.step(m.ID), models.StatusDownloading, models.ErrLoadFailed)
	// No access: waiting does not help, so it stops at once.
	server.Remove("maker/tiny-GGUF")
	denied := f.step(m.ID)
	f.expect(denied, models.StatusError, models.ErrAccessDenied)
	if !strings.Contains(denied.NextStep, "token") {
		t.Fatalf("%+v", denied)
	}
}

func TestHuggingFaceModelsNeedASelfHostedInstallation(t *testing.T) {
	f, _, _ := newHubFixture(t)
	f.s.Auth.DeploymentMode = cluster.DeploymentManagedCloud
	f.refused(f.key, "GET", inspectPath("maker/tiny-GGUF"), "", nil, 409, "models_unavailable")
	f.refused(f.key, "PUT", "/models/hugging-face/token"+hubScope, "", map[string]any{"token": apiHubToken}, 409, "models_unavailable")
}

var _ modelHub = (*models.Hub)(nil)
