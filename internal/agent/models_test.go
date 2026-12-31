package agent

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

type modelAPI struct {
	verdict string
	calls   []string
	bodies  map[string]map[string]any
	keys    []string
	last    string // path of the last request, with its query
}

func (a *modelAPI) request(_ context.Context, method, path string, body any, key string, out any) error {
	call := method + " " + strings.SplitN(path, "?", 2)[0]
	a.last = path
	a.calls = append(a.calls, call)
	if body != nil {
		encoded, _ := json.Marshal(body)
		var decoded map[string]any
		_ = json.Unmarshal(encoded, &decoded)
		a.bodies[call] = decoded
	}
	answers := map[string]string{
		"GET /models/catalog":             `{"version":"1","items":[{"id":"qwen3-8b"}],"gateway_status":"ready","inventory_available":true}`,
		"GET /models/hugging-face":        `{"repository":"maker/tiny-GGUF","publisher":"maker"}`,
		"GET /models":                     `{"items":[{"id":"m1","name":"qwen3-8b","project":"p","environment":"dev","status":"ready","internal_url":"http://gateway/v1"},{"id":"m2","name":"elsewhere","project":"other","environment":"dev"}]}`,
		"GET /applications/app":           `{"id":"app","name":"shop","project":"p","environment":"dev","spec":{"services":{"api":{}}}}`,
		"GET /applications/foreign":       `{"id":"foreign","name":"x","project":"other","environment":"dev","spec":{"services":{"api":{}}}}`,
		"POST /models/plan":               `{"fit":{"verdict":"` + a.verdict + `","reasons":["because"]},"request":{"catalog_id":"hf.co/maker/tiny-GGUF","quant":"Q4_K_M","commit":"reviewed"},"effects":[],"changes":[],"plan_digest":"digest"}`,
		"POST /models":                    `{"id":"m3","name":"qwen3-8b","status":"deploying"}`,
		"POST /models/m1/connection-plan": `{"application_name":"shop","changes":[],"plan_digest":"digest"}`,
		"POST /models/m1/connect":         `{"id":"d1","status":"queued"}`,
	}
	answer, ok := answers[call]
	if !ok {
		return errors.New("unexpected request " + call)
	}
	if method == "POST" && !strings.HasSuffix(path, "plan") {
		a.keys = append(a.keys, key)
	}
	return json.Unmarshal([]byte(answer), out)
}

func (a *modelAPI) server(deploy bool) *Server {
	a.bodies = map[string]map[string]any{}
	return New(a.request, Scope{"p", "dev"}, deploy, 4)
}

func callModel(s *Server, name string, args map[string]any) (map[string]any, error) {
	raw, _ := json.Marshal(args)
	result, err := s.Call(context.Background(), name, raw)
	encoded, _ := json.Marshal(result)
	var out map[string]any
	_ = json.Unmarshal(encoded, &out)
	return out, err
}

func TestModelToolsFollowTheDeployOptIn(t *testing.T) {
	readOnly := []string{"list_models", "inspect_hugging_face_model", "model_status", "plan_model", "plan_model_connection"}
	deployOnly := []string{"deploy_model", "connect_model"}
	for _, deploy := range []bool{false, true} {
		s := (&modelAPI{}).server(deploy)
		read := map[string]any{}
		for _, tool := range s.Tools() {
			entry := tool.(map[string]any)
			name := entry["name"].(string)
			read[name] = entry["annotations"].(map[string]any)["readOnlyHint"]
			if strings.Contains(name, "key") {
				t.Fatal("dedicated key tool offered", name)
			}
		}
		for _, name := range readOnly {
			if read[name] != true {
				t.Fatal(name, read[name])
			}
		}
		for _, name := range deployOnly {
			if hint, offered := read[name]; offered != deploy || offered && hint != false {
				t.Fatal(name, deploy, hint)
			}
		}
	}
	a := &modelAPI{verdict: "fits"}
	s := a.server(false)
	out, err := callModel(s, "plan_model", map[string]any{"name": "qwen3-8b", "catalog_id": "qwen3-8b", "quant": "q4"})
	if err != nil || out["deploy_enabled"] != false {
		t.Fatal(out, err)
	}
	calls := len(a.calls)
	for _, name := range deployOnly {
		if _, err := callModel(s, name, map[string]any{"plan_id": out["plan_id"]}); err == nil || !strings.Contains(err.Error(), "--allow-deploy") {
			t.Fatal(name, err)
		}
	}
	if len(a.calls) != calls {
		t.Fatal("disabled tool reached the API")
	}
}

func TestDeployModelAcceptsOnlyAReviewedFit(t *testing.T) {
	request := map[string]any{"name": "qwen3-8b", "catalog_id": "qwen3-8b", "quant": "q4", "context": 8192}
	a := &modelAPI{verdict: "fits"}
	s := a.server(true)
	out, err := callModel(s, "plan_model", request)
	if err != nil {
		t.Fatal(err)
	}
	id := out["plan_id"]
	for range 2 {
		if _, err := callModel(s, "deploy_model", map[string]any{"plan_id": id}); err != nil {
			t.Fatal(err)
		}
	}
	body := a.bodies["POST /models"]
	sent := body["request"].(map[string]any)
	if a.keys[0] != a.keys[1] || a.keys[0] == "" || body["plan_digest"] != "digest" || body["acknowledge_unknown_fit"] != nil || sent["project"] != "p" || sent["environment"] != "dev" || sent["context"] != float64(8192) {
		t.Fatal(a.keys, body)
	}
	// A plan belongs to its own deploy tool.
	for _, name := range []string{"deploy", "connect_model"} {
		if _, err := callModel(s, name, map[string]any{"plan_id": id}); err == nil || !strings.Contains(err.Error(), "plan_model") {
			t.Fatal(name, err)
		}
	}
	if _, err := callModel(s, "deploy_model", map[string]any{"plan_id": id, "name": "other"}); err == nil {
		t.Fatal("caller changed a reviewed plan")
	}
	saved := s.plans[id.(string)]
	saved.Expires = time.Now().Add(-time.Second)
	s.plans[id.(string)] = saved
	if _, err := callModel(s, "deploy_model", map[string]any{"plan_id": id}); err == nil {
		t.Fatal("expired plan accepted")
	}

	a.verdict = "does_not_fit"
	out, err = callModel(s, "plan_model", request)
	if err != nil || out["plan_id"] != nil || out["plan"].(map[string]any)["fit"] == nil {
		t.Fatal("a model that does not fit became deployable", out, err)
	}
	a.verdict = "unknown"
	out, err = callModel(s, "plan_model", request)
	if err != nil || out["acknowledgement_required"] != true {
		t.Fatal(out, err)
	}
	if _, err := callModel(s, "deploy_model", map[string]any{"plan_id": out["plan_id"]}); err == nil || !strings.Contains(err.Error(), "acknowledge_unknown_fit") {
		t.Fatal(err)
	}
	if _, err := callModel(s, "deploy_model", map[string]any{"plan_id": out["plan_id"], "acknowledge_unknown_fit": true}); err != nil || a.bodies["POST /models"]["acknowledge_unknown_fit"] != true {
		t.Fatal(err, a.bodies)
	}
	a.verdict = ""
	if _, err := callModel(s, "plan_model", request); err == nil {
		t.Fatal("a plan without a verdict became deployable")
	}
}

func TestModelToolsStayInScope(t *testing.T) {
	a := &modelAPI{}
	s := a.server(true)
	if out, err := callModel(s, "list_models", nil); err != nil || out["catalog"] == nil || out["deployed"] == nil {
		t.Fatal(out, err)
	}
	if out, err := callModel(s, "model_status", map[string]any{"id": "qwen3-8b"}); err != nil || out["id"] != "m1" {
		t.Fatal(out, err)
	}
	for _, id := range []string{"m2", "elsewhere", "../keys"} {
		if _, err := callModel(s, "model_status", map[string]any{"id": id}); err == nil {
			t.Fatal("model outside the scope disclosed", id)
		}
	}
	connect := map[string]any{"model_id": "m1", "application_id": "app", "service": "api", "key_variable": "LLM_KEY"}
	for key, value := range map[string]string{"application_id": "foreign", "service": "nope", "model_id": "m2"} {
		bad := map[string]any{"model_id": "m1", "application_id": "app", "service": "api"}
		bad[key] = value
		if _, err := callModel(s, "plan_model_connection", bad); err == nil {
			t.Fatal("connection planned outside the scope", key)
		}
	}
	out, err := callModel(s, "plan_model_connection", connect)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := callModel(s, "connect_model", map[string]any{"plan_id": out["plan_id"]}); err != nil {
		t.Fatal(err)
	}
	body := a.bodies["POST /models/m1/connect"]
	connection := body["connection"].(map[string]any)
	if body["confirm_application"] != "shop" || body["plan_digest"] != "digest" || connection["service"] != "api" || connection["key_variable"] != "LLM_KEY" || connection["url_variable"] != nil {
		t.Fatal(body)
	}
}

// Creating a key returns its value, so the generic tool treats it like other
// credential operations: write opt-in alone is not enough.
func TestModelKeyCreationNeedsTheCredentialOptIn(t *testing.T) {
	called := false
	r := func(context.Context, string, string, any, string, any) error { called = true; return nil }
	s := NewWithOptions(r, Scope{"p", "dev"}, Options{AllowWrite: true, AllowDeploy: true}, 4)
	_, err := s.Call(context.Background(), "api_call", json.RawMessage(`{"operation":"createModelKey","path":{"id":"m1"},"body":{"name":"agent"}}`))
	if err == nil || !strings.Contains(err.Error(), "credential") || called {
		t.Fatal(err, called)
	}
}

func TestHuggingFaceTools(t *testing.T) {
	a := &modelAPI{verdict: "fits"}
	s := a.server(true)
	out, err := callModel(s, "inspect_hugging_face_model", map[string]any{"model": "maker/tiny-GGUF&project=other", "revision": "v2"})
	if err != nil || out["publisher"] != "maker" || a.last != "/models/hugging-face?environment=dev&model=maker%2Ftiny-GGUF%26project%3Dother&project=p&revision=v2" {
		t.Fatal(a.last, out, err)
	}
	// The plan chooses the version and names the commit; deploy sends exactly that.
	out, err = callModel(s, "plan_model", map[string]any{"name": "tiny", "catalog_id": "hf.co/maker/tiny-GGUF"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := callModel(s, "deploy_model", map[string]any{"plan_id": out["plan_id"]}); err != nil {
		t.Fatal(err)
	}
	if sent := a.bodies["POST /models"]["request"].(map[string]any); sent["commit"] != "reviewed" || sent["quant"] != "Q4_K_M" {
		t.Fatal(sent)
	}
	if _, err := callModel(s, "plan_model", map[string]any{"name": "tiny", "catalog_id": "qwen3-8b"}); err == nil {
		t.Fatal("a catalog model was planned without a quant")
	}
}

// No tool takes a Hugging Face token, not even with every opt-in.
func TestHuggingFaceTokenStaysOutOfTools(t *testing.T) {
	called := false
	r := func(context.Context, string, string, any, string, any) error { called = true; return nil }
	s := NewWithOptions(r, Scope{"p", "dev"}, Options{AllowWrite: true, AllowDeploy: true, AllowAdmin: true, AllowCredentials: true}, 4)
	_, err := s.Call(context.Background(), "api_call", json.RawMessage(`{"operation":"saveHuggingFaceToken","query":{"project":"p","environment":"dev"},"body":{"token":"hf_fakeTokenForTestsOnly1234"}}`))
	if err == nil || strings.Contains(err.Error(), "hf_fake") || called {
		t.Fatal(err, called)
	}
	for _, name := range []string{"plan_model", "inspect_hugging_face_model"} {
		if _, err := callModel(s, name, map[string]any{"name": "tiny", "catalog_id": "hf.co/maker/tiny", "model": "maker/tiny", "token": "hf_fakeTokenForTestsOnly1234"}); err == nil || called {
			t.Fatal(name, "accepted a token")
		}
	}
}
