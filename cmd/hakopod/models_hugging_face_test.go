package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	hubTestCommit = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	hubTestToken  = "hf_fakeTokenForTestsOnly1234"
	hubTestSHA    = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

const hubPlan = `{"request":{"project":"demo","environment":"production","name":"tiny-chat","catalog_id":"hf.co/maker/Tiny.Chat-GGUF","quant":"Q4_K_M","revision":"main","commit":"` + hubTestCommit + `","context":8192,"accelerator":"auto","parallel_requests":2},
"selection":{"catalog_id":"hf.co/maker/Tiny.Chat-GGUF","quant":"Q4_K_M","digest":"` + hubTestSHA + `","context":8192,"parallel_requests":2,"accelerator":"cpu","node":"worker-1","hugging_face":{"repository":"maker/Tiny.Chat-GGUF","revision":"main","commit":"` + hubTestCommit + `","files":[{"path":"tiny-Q4_K_M.gguf","bytes":2147483648,"sha256":"` + hubTestSHA + `"}],"license":"apache-2.0","gated":"auto"}},
"fit":{"verdict":"fits","accelerator":"cpu","node":"worker-1","reasons":[],"warnings":[]},"changes":[],"warnings":["maker publishes these files on Hugging Face."],"effects":[],"plan_digest":"hub-digest"}`

func TestHuggingFacePlanAndDeploy(t *testing.T) {
	routes := map[string]string{"POST /models/plan": hubPlan, "POST /models": `{"id":"` + modelTestID + `","name":"tiny-chat","status":"deploying"}`}
	out, _, calls, err := runModel(t, routes, "plan", "hf.co/maker/Tiny.Chat-GGUF")
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("plan:\n%s", out)
	if len(calls) != 1 || calls[0].body["name"] != "tiny-chat" || calls[0].body["quant"] != "" {
		t.Fatal(calls)
	}
	for _, want := range []string{"Publisher  maker", hubTestCommit + " (main)", "License    apache-2.0", "gated, after accepting", "tiny-Q4_K_M.gguf, 2.0 GiB", "sha256 " + hubTestSHA,
		"hakopod model deploy hf.co/maker/Tiny.Chat-GGUF --name tiny-chat --quant Q4_K_M --accelerator auto --model-revision main --model-commit " + hubTestCommit + " --context 8192 --parallel-requests 2 --project demo --environment production --plan-digest hub-digest --wait"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q", want)
		}
	}

	// What was reviewed is deployed, not what the branch holds by then.
	answerModelPrompt(t, "y\n")
	if _, _, calls, err = runModel(t, routes, "deploy", "maker/Tiny.Chat-GGUF"); err != nil {
		t.Fatal(err)
	}
	request := calls[1].body["request"].(map[string]any)
	if request["commit"] != hubTestCommit || request["quant"] != "Q4_K_M" || calls[1].body["plan_digest"] != "hub-digest" {
		t.Fatal(calls[1].body)
	}
	_, _, calls, err = runModel(t, routes, "deploy", "hf.co/maker/Tiny.Chat-GGUF", "--quant", "Q4_K_M", "--model-commit", hubTestCommit, "--model-revision", "v2", "--plan-digest", "hub-digest")
	if err != nil || len(calls) != 1 || calls[0].body["request"].(map[string]any)["commit"] != hubTestCommit || calls[0].body["request"].(map[string]any)["revision"] != "v2" {
		t.Fatal(calls, err)
	}
	_, _, _, err = runModel(t, nil, "plan", "qwen3-8b", "--model-revision", "main")
	wantExit(t, err, 2, "only for a model from Hugging Face")
	_, _, _, err = runModel(t, nil, "plan", "maker/7-GGUF")
	wantExit(t, err, 2, "--name")

	routes["POST /models/plan"] = `409 {"error":{"code":"hugging_face_token_required","message":"maker/tiny is gated."}}`
	_, _, _, err = runModel(t, routes, "plan", "maker/tiny")
	wantExit(t, err, 4, "hakopod model token set")
}

func TestHuggingFaceInspect(t *testing.T) {
	routes := map[string]string{"GET /models/hugging-face": `{"repository":"maker/tiny-GGUF","publisher":"maker","revision":"main","commit":"` + hubTestCommit + `","license":"","gated":"no","unlisted_files":1,"inventory_available":true,"suggested_quant":"Q4_K_M","entry":{"id":"hf.co/maker/tiny-GGUF","kind":"chat","parameters":"8B","context_length":40960,"quants":[{"name":"Q4_K_M","download_bytes":5368709120,"minimum_ram_bytes":6442450944,"fit":{"verdict":"fits","accelerator":"cpu"}},{"name":"Q8_0","download_bytes":9663676416,"minimum_ram_bytes":10737418240,"fit":{"verdict":"does_not_fit"}}]},"conversions":[]}`}
	out, notes, calls, err := runModel(t, routes, "inspect", "https://huggingface.co/maker/tiny-GGUF", "--model-revision", "v2")
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("inspect:\n%s%s", out, notes)
	if q := calls[0].query; q.Get("model") != "https://huggingface.co/maker/tiny-GGUF" || q.Get("revision") != "v2" || q.Get("project") != "demo" {
		t.Fatal(q)
	}
	for _, want := range []string{"License    not stated", "Access     public", "Q4_K_M *", "5.0 GiB", "yes, CPU", "8B parameters"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q", want)
		}
	}
	if !strings.Contains(notes, "1 more GGUF files") {
		t.Error(notes)
	}
	// Nothing fits, so nothing is suggested.
	routes["GET /models/hugging-face"] = strings.Replace(routes["GET /models/hugging-face"], `"suggested_quant":"Q4_K_M",`, "", 1)
	out, notes, _, err = runModel(t, routes, "inspect", "maker/tiny-GGUF")
	if err != nil || strings.Contains(out, "*") || strings.Contains(notes, "*") || !strings.Contains(notes, "No version of this model is known to fit") {
		t.Error(out, notes, err)
	}

	routes["GET /models/hugging-face"] = `{"repository":"maker/tiny","publisher":"maker","commit":"` + hubTestCommit + `","revision":"main","license":"mit","gated":"manual","problem":{"code":"hugging_face_no_gguf","message":"maker/tiny has no GGUF file."},"conversions":[{"repository":"other/tiny-GGUF","publisher":"other","downloads":1200}]}`
	out, _, _, err = runModel(t, routes, "inspect", "maker/tiny")
	t.Logf("no GGUF:\n%s", out)
	if err != nil || !strings.Contains(out, "maker/tiny has no GGUF file.") || !strings.Contains(out, "hf.co/other/tiny-GGUF  other") {
		t.Fatal(out, err)
	}
	_, _, calls, err = runModel(t, nil, "inspect", "https://example.com/maker/tiny")
	wantExit(t, err, 2, "Only huggingface.co")
	if len(calls) != 0 {
		t.Fatal(calls)
	}
}

func TestHuggingFaceTokenNeverComesFromAnArgument(t *testing.T) {
	path := "/models/hugging-face/token"
	routes := map[string]string{
		"PUT " + path:    `{"saved":true,"updated_at":"2027-01-01T08:00:00Z"}`,
		"GET " + path:    `{"saved":true,"updated_at":"2027-01-01T08:00:00Z"}`,
		"DELETE " + path: `{"deleted":true}`,
	}
	check := func(out, notes string, calls []modelCall, err error) {
		t.Helper()
		if err != nil || len(calls) != 1 || calls[0].body["token"] != hubTestToken || strings.Contains(out+notes, hubTestToken) || strings.Contains(calls[0].query.Encode(), "hf_") {
			t.Fatal(out, notes, calls, err)
		}
	}
	answerModelPrompt(t, hubTestToken+"\n")
	check(runModel(t, routes, "token", "set", "--stdin"))
	file := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(file, []byte(hubTestToken+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	check(runModel(t, routes, "token", "set", "--from-file", file))
	hidden := readHidden
	t.Cleanup(func() { readHidden = hidden })
	readHidden = func() ([]byte, error) { return []byte(hubTestToken), nil }
	check(runModel(t, routes, "token", "set"))
	readHidden = func() ([]byte, error) { return nil, errors.New("interrupted") }
	if _, _, calls, err := runModel(t, routes, "token", "set"); err == nil || len(calls) != 0 {
		t.Fatal(calls, err)
	}

	// What Hugging Face confirmed and what it could not are told apart.
	for answer, want := range map[string]string{`{"saved":true,"confirmed":true}`: "Hugging Face accepted the token", `{"saved":true,"confirmed":false}`: "could not confirm that it is valid"} {
		routes["PUT "+path] = answer
		out, _, _, err := runModel(t, routes, "token", "set", "--from-file", file)
		if err != nil || !strings.Contains(out, want) || !strings.Contains(out, "saved for") {
			t.Error(answer, out, err)
		}
	}

	approvalInteractive = func() bool { return false }
	_, _, _, err := runModel(t, nil, "token", "set")
	wantExit(t, err, 2, "never accepted as an argument")
	_, _, _, err = runModel(t, nil, "token", "set", hubTestToken)
	wantExit(t, err, 2, "usage")
	if strings.Contains(err.Error(), hubTestToken) {
		t.Fatal(err)
	}
	if out, _, _, err := runModel(t, routes, "token", "show"); err != nil || !strings.Contains(out, "cannot be shown") {
		t.Fatal(out, err)
	}
	if out, _, _, err := runModel(t, routes, "token", "delete"); err != nil || !strings.Contains(out, "Token deleted") {
		t.Fatal(out, err)
	}
}

func TestHubModelName(t *testing.T) {
	for ref, want := range map[string]string{
		"hf.co/maker/Qwen3-8B-GGUF:Q4_K_M":        "qwen3-8b",
		"maker/Llama_3.2--1B":                     "",
		"maker/Llama_3.2-1B-Instruct.GGUF":        "llama-3-2-1b-instruct",
		"maker/" + strings.Repeat("a", 39) + "-b": strings.Repeat("a", 39),
		"maker/7": "",
	} {
		if got := hubModelName(ref); got != want {
			t.Errorf("%s: %q, want %q", ref, got, want)
		}
	}
}
