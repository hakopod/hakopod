package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

const (
	modelTestID  = "0123456789abcdef0123456789abcdef"
	modelTestApp = "fedcba9876543210fedcba9876543210"
	modelTestKey = "sk-hakopod-fake-key-for-tests"
)

const fittingPlan = `{"request":{"project":"demo","environment":"production","name":"qwen3-8b","catalog_id":"qwen3-8b","quant":"q4","accelerator":"auto"},
"selection":{"catalog_id":"qwen3-8b","quant":"q4","context":8192,"accelerator":"cpu","node":"worker-1","memory_mib":7320},
"fit":{"verdict":"fits","accelerator":"cpu","node":"worker-1","reasons":[],"warnings":["Answers will be slow on this processor."],"required_memory_bytes":7675576320,"available_memory_bytes":12884901888,"required_vram_bytes":0,"available_vram_bytes":0,"required_disk_bytes":10597867520,"available_disk_bytes":85899345920,"weights_cached":false,"performance":{"class":"cpu","low_tokens_per_second":2,"high_tokens_per_second":9,"note":"Based on typical memory speed, not measured on this server."}},
"changes":[{"service":"engine","field":"service","before":null,"after":{"image":"ollama/ollama:0.40.26"}}],"warnings":["The first model also creates the model gateway."],
"effects":[{"kind":"workload","action":"create","name":"model-qwen3-8b-4f1c","detail":"Ollama on worker-1 with 7.1 GiB of memory"},{"kind":"volume","action":"create","name":"engine","detail":"7 GiB for the weights"},{"kind":"route","action":"create","name":"qwen3-8b","detail":"published once the model answers"}],
"plan_digest":"digest-fits"}`

const refusedPlan = `{"request":{"project":"demo","environment":"production","name":"qwen3-30b","catalog_id":"qwen3-30b","quant":"q4","accelerator":"auto"},
"selection":{"catalog_id":"qwen3-30b","quant":"q4","context":8192,"accelerator":"cpu","node":"worker-1"},
"fit":{"verdict":"does_not_fit","accelerator":"cpu","node":"worker-1","reasons":["It needs 8.6 GiB more memory than worker-1 has free."],"warnings":[],"required_memory_bytes":22119251968,"available_memory_bytes":12884901888,"required_vram_bytes":0,"available_vram_bytes":0,"required_disk_bytes":23922216960,"available_disk_bytes":85899345920,"weights_cached":false,"performance":{"class":"cpu","low_tokens_per_second":5,"high_tokens_per_second":20,"note":""},"suggestion":{"catalog_id":"qwen3-8b","quant":"q4","message":"qwen3-8b at q4 fits on worker-1."}},
"changes":[],"warnings":[],"effects":[],"plan_digest":"digest-refused"}`

type modelCall struct {
	route, key string
	query      url.Values
	body       map[string]any
}

// runModel runs one command against a fake API that answers by "METHOD path".
func runModel(t *testing.T, routes map[string]string, args ...string) (stdout, notes string, calls []modelCall, err error) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		call := modelCall{route: r.Method + " " + strings.TrimPrefix(r.URL.Path, "/api/v1"), key: r.Header.Get("Idempotency-Key"), query: r.URL.Query()}
		_ = json.NewDecoder(r.Body).Decode(&call.body)
		calls = append(calls, call)
		answer, ok := routes[call.route]
		if !ok {
			t.Errorf("unexpected request %s", call.route)
		}
		for prefix, status := range map[string]int{"403 ": 403, "409 ": 409} {
			if strings.HasPrefix(answer, prefix) {
				w.WriteHeader(status)
				answer = answer[4:]
				break
			}
		}
		_, _ = io.WriteString(w, answer)
	}))
	defer server.Close()
	fs := flag.NewFlagSet("model", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	f := addModelFlags(fs)
	fs.StringVar(&f.Name, "name", "", "")
	fs.StringVar(&f.ApplicationID, "application-id", "", "")
	fs.StringVar(&f.Service, "service", "", "")
	fs.StringVar(&f.IdempotencyKey, "idempotency-key", "", "")
	fs.BoolVar(&f.Wait, "wait", false, "")
	fs.BoolVar(&f.JSON, "json", false, "")
	fs.BoolVar(&f.FromStdin, "stdin", false, "")
	fs.StringVar(&f.FromFile, "from-file", "", "")
	if err := fs.Parse(reorder(args)); err != nil {
		t.Fatal(err)
	}
	var out, note bytes.Buffer
	c := &client{url: server.URL, key: "k", http: server.Client()}
	err = modelCommand(context.Background(), c, config{Project: "demo", Environment: "production"}, fs.Args(), *f, &out, &note)
	return out.String(), note.String(), calls, err
}

func wantExit(t *testing.T, err error, code int, text string) {
	t.Helper()
	if err == nil || exitCode(err) != code || !strings.Contains(err.Error(), text) {
		t.Fatalf("want exit %d with %q, got %v", code, text, err)
	}
}

func answerModelPrompt(t *testing.T, answer string) {
	t.Helper()
	interactive, input := approvalInteractive, modelInput
	approvalInteractive, modelInput = func() bool { return true }, strings.NewReader(answer)
	t.Cleanup(func() { approvalInteractive, modelInput = interactive, input })
}

func TestModelPlanLeadsWithTheFit(t *testing.T) {
	routes := map[string]string{
		"GET /models/catalog": `{"inventory_available":true,"items":[{"id":"qwen3-8b","default_quant":"q4","quants":[]},{"id":"qwen3-30b","default_quant":"q4","quants":[]}]}`,
		"POST /models/plan":   fittingPlan,
	}
	out, _, calls, err := runModel(t, routes, "plan", "qwen3-8b")
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("fitting plan:\n%s", out)
	fit, created, changes, warnings := strings.Index(out, "Fit: fits on worker-1 (CPU)"), strings.Index(out, "What will happen"), strings.Index(out, "Configuration changes"), strings.Index(out, "Warnings")
	if fit < 0 || created < fit || changes < created || warnings < changes {
		t.Fatal(out)
	}
	for _, want := range []string{"needs 7.1 GiB, 12.0 GiB available", "needs 9.9 GiB, 80.0 GiB available", "2 to 9 tokens per second (estimate)", "Answers will be slow", "--name qwen3-8b --quant q4 --accelerator auto --project demo --environment production --plan-digest digest-fits"} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in\n%s", want, out)
		}
	}
	if body := calls[1].body; body["name"] != "qwen3-8b" || body["quant"] != "q4" || body["project"] != "demo" {
		t.Fatal(body)
	}

	routes["POST /models/plan"] = refusedPlan
	out, _, _, err = runModel(t, routes, "plan", "qwen3-30b")
	t.Logf("refused plan:\n%shakopod: %v", out, err)
	wantExit(t, err, 4, "It needs 8.6 GiB more memory than worker-1 has free. qwen3-8b at q4 fits on worker-1.")
	if !strings.Contains(out, "Fit: does not fit on worker-1 (CPU)") || strings.Contains(out, "--plan-digest") {
		t.Fatal(out)
	}
	out, _, _, err = runModel(t, routes, "plan", "qwen3-30b", "--json")
	wantExit(t, err, 4, "model_does_not_fit")
	if !json.Valid([]byte(out)) {
		t.Fatal(out)
	}
	_, _, _, err = runModel(t, routes, "plan", "missing-model")
	wantExit(t, err, 2, "not in the model catalog")
}

func TestModelDeployNeedsAReviewedPlan(t *testing.T) {
	deployed := `{"id":"` + modelTestID + `","name":"qwen3-8b","status":"deploying"}`
	routes := map[string]string{"POST /models/plan": fittingPlan, "POST /models": deployed}
	deploy := []string{"deploy", "qwen3-8b", "--quant", "q4"}

	// Without a terminal the plan is printed and nothing is deployed.
	out, notes, calls, err := runModel(t, routes, deploy...)
	wantExit(t, err, 2, "--plan-digest digest-fits")
	if len(calls) != 1 || out != "" || !strings.Contains(notes, "Fit: fits") {
		t.Fatal(out, notes, calls)
	}
	// The digest submits exactly the reviewed plan, without planning again.
	_, _, calls, err = runModel(t, routes, append(deploy, "--plan-digest", "digest-fits", "--idempotency-key", "stable-retry-key")...)
	if err != nil || len(calls) != 1 || calls[0].route != "POST /models" || calls[0].key != "stable-retry-key" || calls[0].body["plan_digest"] != "digest-fits" || calls[0].body["request"].(map[string]any)["catalog_id"] != "qwen3-8b" {
		t.Fatal(calls, err)
	}
	if _, set := calls[0].body["acknowledge_unknown_fit"]; set {
		t.Fatal("acknowledged a fit nobody asked about")
	}
	answerModelPrompt(t, "n\n")
	_, _, calls, err = runModel(t, routes, deploy...)
	wantExit(t, err, 2, "Cancelled")
	if len(calls) != 1 {
		t.Fatal(calls)
	}
	answerModelPrompt(t, "y\n")
	if _, _, calls, err = runModel(t, routes, deploy...); err != nil || len(calls) != 2 || calls[1].body["plan_digest"] != "digest-fits" {
		t.Fatal(calls, err)
	}
	routes["POST /models/plan"] = refusedPlan
	answerModelPrompt(t, "y\n")
	_, _, calls, err = runModel(t, routes, append(deploy, "--accept-unknown-fit")...)
	wantExit(t, err, 4, "model_does_not_fit")
	if len(calls) != 1 {
		t.Fatal("deployed a model that does not fit")
	}
	routes["POST /models/plan"] = strings.Replace(fittingPlan, `"verdict":"fits"`, `"verdict":"unknown"`, 1)
	answerModelPrompt(t, "y\n")
	_, _, calls, err = runModel(t, routes, deploy...)
	wantExit(t, err, 2, "--accept-unknown-fit")
	if len(calls) != 1 {
		t.Fatal(calls)
	}
	if _, _, calls, err = runModel(t, routes, append(deploy, "--accept-unknown-fit")...); err != nil || calls[1].body["acknowledge_unknown_fit"] != true {
		t.Fatal(calls, err)
	}
	routes["POST /models"] = `409 {"error":{"code":"plan_changed","message":"The plan changed. Review it again."}}`
	_, _, _, err = runModel(t, routes, append(deploy, "--plan-digest", "old")...)
	wantExit(t, err, 4, "plan_changed")
}

func TestModelChangeKeepsTheSelection(t *testing.T) {
	routes := map[string]string{
		"POST /models/" + modelTestID + "/plan":   fittingPlan,
		"POST /models/" + modelTestID + "/deploy": `{"id":"` + modelTestID + `","name":"qwen3-8b","status":"deploying"}`,
	}
	_, _, calls, err := runModel(t, routes, "deploy", modelTestID, "--quant", "q8")
	wantExit(t, err, 2, "only --context and --parallel-requests can change")
	if len(calls) != 0 {
		t.Fatal(calls)
	}
	if _, _, calls, err = runModel(t, routes, "deploy", modelTestID, "--context", "16384", "--plan-digest", "d"); err != nil || calls[0].body["context"] != float64(16384) || calls[0].body["plan_digest"] != "d" {
		t.Fatal(calls, err)
	}
	if _, _, calls, err = runModel(t, routes, "plan", modelTestID); err != nil || len(calls[0].body) != 0 {
		t.Fatal(calls, err)
	}
}

func TestModelWaitReportsProgressAndFailure(t *testing.T) {
	poll := modelPoll
	modelPoll = time.Millisecond
	defer func() { modelPoll = poll }()
	run := func(timeout time.Duration, states ...string) (string, error) {
		requests := 0
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			state := states[min(requests, len(states)-1)]
			requests++
			if state == "503" {
				w.WriteHeader(503)
				state = `{"error":{"code":"unavailable","message":"try again"}}`
			}
			_, _ = io.WriteString(w, state)
		}))
		defer server.Close()
		var notes bytes.Buffer
		m := modelCLI{c: &client{url: server.URL, http: server.Client()}, f: modelFlags{WaitTimeout: timeout}, notes: &notes}
		start := modelView{}
		start.ID, start.Name, start.Status = modelTestID, "qwen3-8b", "deploying"
		_, err := m.wait(context.Background(), start)
		return notes.String(), err
	}
	downloading := `{"id":"` + modelTestID + `","name":"qwen3-8b","status":"downloading","progress":{"completed_bytes":2147483648,"total_bytes":4294967296}}`
	notes, err := run(time.Minute, downloading, "503", downloading, `{"id":"`+modelTestID+`","status":"ready"}`)
	if err != nil || strings.Count(notes, "downloading 2.0 GiB of 4.0 GiB (50%)") != 1 || !strings.HasSuffix(notes, "ready\n") {
		t.Fatal(notes, err)
	}
	notes, err = run(time.Minute, `{"id":"`+modelTestID+`","name":"qwen3-8b","status":"error","error_code":"disk_low","message":"The disk is nearly full.","next_step":"Free 4 GiB, then retry."}`)
	wantExit(t, err, 5, "disk_low")
	if !strings.Contains(notes, "Cause        The disk is nearly full.") || !strings.Contains(notes, "Next step    Free 4 GiB, then retry.") {
		t.Fatal(notes)
	}
	if _, err = run(20*time.Millisecond, downloading); err == nil || exitCode(err) != 1 || !strings.Contains(err.Error(), "hakopod model show "+modelTestID) {
		t.Fatal("wait is not bounded", err)
	}
	if _, err = run(time.Minute, "503"); err == nil || !strings.Contains(err.Error(), "unavailable") {
		t.Fatal("wait hid a lasting outage", err)
	}
}

func TestModelDeleteAndRetry(t *testing.T) {
	model := `{"id":"` + modelTestID + `","name":"qwen3-8b","status":"stopping"}`
	routes := map[string]string{
		"GET /models":                            `{"items":[` + model + `]}`,
		"DELETE /models/" + modelTestID:          model,
		"POST /models/" + modelTestID + "/retry": model,
	}
	for _, tc := range []struct {
		args []string
		text string
	}{
		{[]string{"delete", "qwen3-8b", "--confirm", "qwen3-8b"}, "--weights keep"},
		{[]string{"delete", "qwen3-8b", "--confirm", "qwen3-8b", "--weights", "all"}, "--weights keep"},
		{[]string{"delete", "qwen3-8b", "--weights", "keep"}, "--confirm"},
		{[]string{"delete", "qwen3-8b", "--weights", "keep", "--confirm", "other"}, "nothing was deleted"},
		{[]string{"delete", "other", "--weights", "keep", "--confirm", "other"}, "not found in demo/production"},
		{[]string{"list", "--wait"}, "--wait applies only"},
		{[]string{"unknown"}, "usage: hakopod model"},
		{nil, "usage: hakopod model"},
	} {
		_, _, calls, err := runModel(t, routes, tc.args...)
		wantExit(t, err, 2, tc.text)
		if len(calls) > 1 {
			t.Fatal("refused command changed something", tc.args, calls)
		}
	}
	_, _, calls, err := runModel(t, routes, "delete", "qwen3-8b", "--confirm", "qwen3-8b", "--weights", "delete")
	if err != nil || calls[1].body["confirm_name"] != "qwen3-8b" || calls[1].body["weights"] != "delete" || len(calls[1].key) < 8 {
		t.Fatal(calls, err)
	}
	_, _, calls, err = runModel(t, routes, "retry", "qwen3-8b", "--accept-digest", "abc")
	if err != nil || calls[1].body["accept_digest"] != "abc" {
		t.Fatal(calls, err)
	}
}

func TestModelConnectUsesTheReviewedPlan(t *testing.T) {
	path := "/models/" + modelTestID
	routes := map[string]string{
		"GET " + path:                       `{"id":"` + modelTestID + `","name":"qwen3-8b"}`,
		"POST " + path + "/connection-plan": `{"model_name":"qwen3-8b","application_name":"shop","service":"api","changes":[{"service":"api","field":"bindings.OPENAI_API_KEY","before":null,"after":{"model_gateway":"key"}}],"warnings":[],"effects":[],"plan_digest":"d1"}`,
		"POST " + path + "/connect":         `{"id":"release","revision":4,"status":"queued"}`,
	}
	base := []string{modelTestID, "--application-id", modelTestApp, "--service", "api"}
	out, _, calls, err := runModel(t, routes, append([]string{"connection-plan"}, base...)...)
	if err != nil || !strings.Contains(out, "--service api --confirm shop --plan-digest d1") {
		t.Fatal(out, err)
	}
	// The API reuses the names that a service already has, so none are sent.
	if body := calls[1].body; body["url_variable"] != nil || body["key_variable"] != nil || body["disconnect"] != nil {
		t.Fatal(body)
	}
	out, _, calls, err = runModel(t, routes, append([]string{"connection-plan"}, append(base, "--key-variable", "LLM_KEY", "--model-variable", "LLM_MODEL")...)...)
	if err != nil || !strings.Contains(out, "--key-variable LLM_KEY --model-variable LLM_MODEL --confirm shop") {
		t.Fatal(out, err)
	}
	if body := calls[1].body; body["key_variable"] != "LLM_KEY" || body["model_variable"] != "LLM_MODEL" {
		t.Fatal(body)
	}
	_, _, calls, err = runModel(t, routes, append([]string{"connect"}, append(base, "--plan-digest", "d1")...)...)
	wantExit(t, err, 2, "--confirm")
	if len(calls) != 0 {
		t.Fatal(calls)
	}
	_, _, calls, err = runModel(t, routes, append([]string{"disconnect"}, append(base, "--model-variable", "LLM_MODEL", "--plan-digest", "d1", "--confirm", "shop")...)...)
	if err != nil {
		t.Fatal(err)
	}
	connection := calls[1].body["connection"].(map[string]any)
	if calls[1].route != "POST "+path+"/connect" || calls[1].body["confirm_application"] != "shop" || connection["disconnect"] != true || connection["key_variable"] != nil || connection["model_variable"] != "LLM_MODEL" {
		t.Fatal(calls[1])
	}
}

func TestModelKeyIsPrintedOnceAndOnlyAtCreation(t *testing.T) {
	path := "/models/" + modelTestID
	key := `{"id":"k1","kind":"access","name":"laptop","models":["qwen3-8b"],"requests_per_minute":60,"created_at":"2026-12-26T00:00:00Z"}`
	routes := map[string]string{
		"GET " + path:                 `{"id":"` + modelTestID + `","name":"qwen3-8b"}`,
		"GET " + path + "/keys":       `{"items":[` + key + `]}`,
		"POST " + path + "/keys":      `{"key":` + key + `,"value":"` + modelTestKey + `"}`,
		"DELETE " + path + "/keys/k1": `{"deleted":true}`,
	}
	out, notes, calls, err := runModel(t, routes, "key", "create", modelTestID, "--name", "laptop", "--requests-per-minute", "60")
	if err != nil || out != modelTestKey+"\n" || !strings.Contains(notes, "only time the key is shown") || strings.Contains(notes, modelTestKey) {
		t.Fatal(out, notes, err)
	}
	if calls[1].body["requests_per_minute"] != float64(60) {
		t.Fatal(calls)
	}
	for _, args := range [][]string{{"key", "list", modelTestID}, {"key", "delete", modelTestID, "k1"}} {
		if out, notes, _, err = runModel(t, routes, args...); err != nil || strings.Contains(out+notes, modelTestKey) {
			t.Fatal(out, notes, err)
		}
	}
	_, _, _, err = runModel(t, routes, "key", "create", modelTestID)
	wantExit(t, err, 2, "--name")
	_, _, _, err = runModel(t, routes, "key", "delete", modelTestID)
	wantExit(t, err, 2, "key ID")
	routes["POST "+path+"/keys"] = `403 {"error":{"code":"forbidden","message":"credential does not allow this operation in the requested scope"}}`
	_, _, _, err = runModel(t, routes, "key", "create", modelTestID, "--name", "laptop")
	wantExit(t, err, 3, "--allow-credentials")
}

func TestModelReadCommands(t *testing.T) {
	model := `{"id":"` + modelTestID + `","project":"demo","environment":"production","name":"notes-embed","application":"model-notes-embed-1a2b","status":"ready","selection":{"catalog_id":"bge-m3","quant":"f16","kind":"embedding","context":8192,"accelerator":"cpu","node":"worker-1","memory_mib":2048},"internal_url":"http://gateway.example.svc.cluster.local:4000/v1"}`
	routes := map[string]string{
		"GET /models":              `{"items":[` + model + `]}`,
		"GET /model-gateway":       `{"public":true,"status":"ready","version":"1.8.1","internal_url":"http://gateway.example.svc.cluster.local:4000/v1","public_url":"https://models.example.com/v1"}`,
		"GET /models/catalog":      `{"inventory_available":true,"items":[{"id":"bge-m3","kind":"embedding","parameters":"567M","license":"MIT","default_quant":"f16","default_context":8192,"quants":[{"name":"f16","download_bytes":1159641170,"minimum_ram_bytes":2147483648,"fit":{"verdict":"unknown"}}]}]}`,
		"POST /model-gateway/plan": `{"public":true,"changes":[],"warnings":[],"effects":[{"kind":"domain","action":"create","name":"models.example.com","detail":""}],"plan_digest":"g1"}`,
	}
	out, _, _, err := runModel(t, routes, "show", "notes-embed")
	if err != nil || !strings.Contains(out, `"$OPENAI_BASE_URL/embeddings"`) || !strings.Contains(out, "public endpoint is off") || !strings.Contains(out, "worker-1 (CPU)") {
		t.Fatal(out, err)
	}
	t.Logf("show:\n%s", out)
	if out, _, _, err = runModel(t, routes, "list"); err != nil || !strings.Contains(out, "notes-embed") {
		t.Fatal(out, err)
	}
	if out, _, _, err = runModel(t, routes, "catalog"); err != nil || !strings.Contains(out, "f16 *") || !strings.Contains(out, "1.1 GiB") || !strings.Contains(out, "unknown") {
		t.Fatal(out, err)
	}
	if out, _, _, err = runModel(t, routes, "gateway", "show"); err != nil || !strings.Contains(out, "https://models.example.com/v1") {
		t.Fatal(out, err)
	}
	// Without --public the plan keeps the current setting.
	out, _, calls, err := runModel(t, routes, "gateway", "plan")
	if err != nil || calls[1].body["public"] != true || !strings.Contains(out, "gateway deploy --public on --plan-digest g1") {
		t.Fatal(out, calls, err)
	}
	_, _, _, err = runModel(t, routes, "gateway", "plan", "--public", "maybe")
	wantExit(t, err, 2, "on or off")
}

func TestModelFlagsBelongToModel(t *testing.T) {
	fs := flag.NewFlagSet("deploy", flag.ContinueOnError)
	f := addModelFlags(fs)
	if err := fs.Parse(reorder([]string{"shop", "--accept-unknown-fit"})); err != nil || fs.NArg() != 1 {
		t.Fatal(err, fs.Args())
	}
	if f.misused(fs) != "accept-unknown-fit" {
		t.Fatal("model flag ignored by another command")
	}
	var exit *exitError
	if errors.As(modelCommand(context.Background(), nil, config{}, []string{"list"}, modelFlags{}, io.Discard, io.Discard), &exit); exit == nil || exit.code != 2 {
		t.Fatal("missing project accepted")
	}
}
