package models

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// These tests run the pinned images. They need Docker and, for Ollama, an engine
// with qwen3:0.6b on 127.0.0.1:18434. CI skips them.
func requireModelsDocker(t *testing.T) {
	t.Helper()
	if os.Getenv("HAKOPOD_MODELS_DOCKER_TEST") != "1" {
		t.Skip("set HAKOPOD_MODELS_DOCKER_TEST=1 to use real containers")
	}
}

func TestLiveOllama(t *testing.T) {
	requireModelsDocker(t)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	dial, s := engineDial("127.0.0.1:18434"), engineSelection()
	digest, err := (Ollama{}).CheckUpstream(ctx, s)
	t.Logf("registry digest %s, %v", digest, err)
	if err != nil {
		t.Fatal(err)
	}
	if err := (Ollama{}).Pull(ctx, dial, s, func(p Progress) { t.Errorf("downloaded a present model: %+v", p) }); err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	if err := (Ollama{}).Load(ctx, dial, s); err != nil {
		t.Fatal(err)
	}
	t.Logf("loaded and generated one token in %s", time.Since(started).Round(time.Millisecond))
	observed, err := (Ollama{}).Observe(ctx, dial, s)
	if err != nil || !observed.Reachable || !observed.Present || !observed.Loaded || observed.Digest != s.Digest || observed.SizeBytes == 0 {
		t.Fatalf("%+v, %v", observed, err)
	}
	t.Logf("observed %+v", observed)

	missing := s
	missing.Reference = "qwen3:hakopod-does-not-exist"
	err = (Ollama{}).Pull(ctx, dial, missing, nil)
	t.Logf("missing tag, pull: %v", err)
	if !errors.Is(err, ErrDownload) {
		t.Fatal("expected ErrDownload")
	}
	_, err = (Ollama{}).CheckUpstream(ctx, missing)
	t.Logf("missing tag, registry: %v", err)
	if !errors.Is(err, ErrDownload) {
		t.Fatal("expected ErrDownload")
	}
	err = (Ollama{}).Load(ctx, dial, missing)
	t.Logf("missing tag, load: %v", err)
	if !errors.Is(err, ErrLoad) {
		t.Fatal("expected ErrLoad")
	}
}

type liveGateway struct {
	t         *testing.T
	base      string
	readiness string
}

// startLiveGateway runs the gateway exactly as its application spec does, with
// the engine's cluster name pointing at this process.
func startLiveGateway(t *testing.T, name string, config []byte) liveGateway {
	t.Helper()
	app, err := GatewayApplicationSpec(config, false, "")
	if err != nil {
		t.Fatal(err)
	}
	svc := app.Services[GatewayService]
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "gateway.json")
	if err := os.WriteFile(file, config, 0o444); err != nil {
		t.Fatal(err)
	}
	container := "hakopod-models-w2-" + name
	args := append([]string{"run", "--rm", "-d", "--name", container, "--user", "10001:10001", "--read-only", "--cap-drop", "ALL",
		"--security-opt", "no-new-privileges", "--memory", "256m", "--add-host", "engine.hp-live.svc.cluster.local:0.250.250.254",
		"-p", "127.0.0.1::4000", "-p", "127.0.0.1::15021", "-v", file + ":" + gatewayConfigPath + ":ro", svc.Image}, svc.Args...)
	if out, err := exec.Command("docker", args...).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	t.Cleanup(func() {
		out, _ := exec.Command("docker", "logs", container).CombinedOutput()
		if strings.Contains(string(out), "sk-hakopod-") {
			t.Error("the gateway logged a key")
		}
		if t.Failed() {
			t.Logf("%s", out)
		}
		_ = exec.Command("docker", "rm", "-f", container).Run()
	})
	address := func(port string) string {
		out, err := exec.Command("docker", "port", container, port).Output()
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(out))
	}
	g := liveGateway{t, "http://" + address("4000"), "http://" + address("15021") + "/healthz/ready"}
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(200 * time.Millisecond) {
		response, err := http.Get(g.readiness)
		if err == nil {
			response.Body.Close()
			if response.StatusCode == 200 {
				return g
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("the gateway did not become ready: %v", err)
		}
	}
}

func (g liveGateway) call(key, path, body string) (int, string) {
	g.t.Helper()
	method := http.MethodPost
	if body == "" {
		method = http.MethodGet
	}
	request, err := http.NewRequest(method, g.base+path, strings.NewReader(body))
	if err != nil {
		g.t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	if key != "" {
		request.Header.Set("Authorization", "Bearer "+key)
	}
	response, err := (&http.Client{Timeout: 10 * time.Second}).Do(request)
	if err != nil {
		g.t.Fatal(err)
	}
	defer response.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	return response.StatusCode, strings.TrimSpace(string(data))
}

func (g liveGateway) expect(what string, want int, key, path, body string) string {
	g.t.Helper()
	status, reply := g.call(key, path, body)
	g.t.Logf("%-34s %d %.110s", what, status, reply)
	if status != want {
		g.t.Errorf("%s: got %d, want %d", what, status, want)
	}
	return reply
}

func TestLiveGatewayEmpty(t *testing.T) {
	requireModelsDocker(t)
	config, err := GatewayConfig(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	g := startLiveGateway(t, "empty", config)
	g.expect("no key, chat", 401, "", "/v1/chat/completions", `{"model":"a","messages":[]}`)
	g.expect("no key, models", 401, "", "/v1/models", "")
	g.expect("wrong key, models", 401, "sk-hakopod-wrong", "/v1/models", "")
}

func TestLiveGateway(t *testing.T) {
	requireModelsDocker(t)
	// Containers reach this process on the host, so listen beyond loopback.
	listener, err := net.Listen("tcp", "0.0.0.0:0")
	if err != nil {
		t.Fatal(err)
	}
	upstream := &http.Server{ReadHeaderTimeout: 5 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Model  string `json:"model"`
			Stream bool   `json:"stream"`
		}
		_ = json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&body)
		if strings.Contains(r.Header.Get("Authorization"), "sk-hakopod-") {
			t.Error("the gateway sent the caller's key to the engine")
		}
		if body.Stream {
			w.Header().Set("Content-Type", "text/event-stream")
			for i := range 3 {
				fmt.Fprintf(w, "data: {\"id\":\"1\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":%q,\"choices\":[{\"index\":0,\"delta\":{\"content\":\"%d\"}}]}\n\n", body.Model, i)
				w.(http.Flusher).Flush()
				time.Sleep(300 * time.Millisecond)
			}
			fmt.Fprint(w, "data: [DONE]\n\n")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v1/embeddings" {
			fmt.Fprintf(w, `{"object":"list","model":%q,"data":[{"object":"embedding","index":0,"embedding":[0.1]}],"usage":{"prompt_tokens":1,"total_tokens":1}}`, body.Model)
			return
		}
		fmt.Fprintf(w, `{"id":"1","object":"chat.completion","created":1,"model":%q,"choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`, body.Model)
	})}
	go func() { _ = upstream.Serve(listener) }()
	defer upstream.Close()

	route := func(name, model string) Route {
		return Route{Name: name, Host: "engine.hp-live.svc.cluster.local", Port: listener.Addr().(*net.TCPAddr).Port, Model: model}
	}
	var values []string
	var keys []GatewayKey
	for i, k := range []GatewayKey{{Models: []string{"chat", "embed"}}, {Models: []string{"chat"}, RequestsPerMinute: 3}, {Models: []string{"embed"}, RequestsPerMinute: 5}} {
		value, hash, err := NewKey()
		if err != nil {
			t.Fatal(err)
		}
		k.ID, k.Hash = fmt.Sprintf("%032x", i+1), hash
		values, keys = append(values, value), append(keys, k)
	}
	config, err := GatewayConfig([]Route{route("chat", "qwen3:0.6b"), route("embed", "bge-m3:567m")}, keys)
	if err != nil {
		t.Fatal(err)
	}
	g := startLiveGateway(t, "full", config)
	chat, embed := `{"model":"chat","messages":[{"role":"user","content":"x"}]}`, `{"model":"embed","input":"x"}`
	g.expect("no key", 401, "", "/v1/chat/completions", chat)
	g.expect("no key, models", 401, "", "/v1/models", "")
	g.expect("wrong key", 401, "sk-hakopod-wrong", "/v1/chat/completions", chat)
	if reply := g.expect("unlimited key, chat", 200, values[0], "/v1/chat/completions", chat); !strings.Contains(reply, "ok") {
		t.Errorf("unexpected reply %s", reply)
	}
	g.expect("unlimited key, embeddings", 200, values[0], "/v1/embeddings", embed)
	g.expect("unlimited key, unknown model", 403, values[0], "/v1/chat/completions", strings.Replace(chat, `"chat"`, `"nope"`, 1))

	request, err := http.NewRequest(http.MethodPost, g.base+"/v1/chat/completions", strings.NewReader(`{"model":"chat","stream":true,"messages":[{"role":"user","content":"x"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+values[0])
	request.Header.Set("Content-Type", "application/json")
	response, err := (&http.Client{Timeout: 10 * time.Second}).Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	var arrived []time.Time
	for lines := bufio.NewScanner(response.Body); lines.Scan(); {
		if strings.HasPrefix(lines.Text(), "data: ") {
			arrived = append(arrived, time.Now())
		}
	}
	if len(arrived) < 4 || arrived[2].Sub(arrived[0]) < 400*time.Millisecond {
		t.Errorf("the reply was not streamed: %d chunks", len(arrived))
	} else {
		t.Logf("streamed %d chunks over %s", len(arrived), arrived[len(arrived)-1].Sub(arrived[0]).Round(time.Millisecond))
	}

	allowed := func(key, path, body string) (count int) {
		for range 8 {
			if status, reply := g.call(key, path, body); status == 200 {
				count++
			} else if status != 429 {
				t.Errorf("unexpected %d %s", status, reply)
			}
		}
		return count
	}
	// Each key has its own count.
	for i, test := range []struct {
		path, body string
		want       int
	}{{"/v1/chat/completions", chat, 8}, {"/v1/chat/completions", chat, 3}, {"/v1/embeddings", embed, 5}} {
		got := allowed(values[i], test.path, test.body)
		t.Logf("key with limit %d: %d of 8 requests allowed", keys[i].RequestsPerMinute, got)
		if got != test.want {
			t.Errorf("key %d: allowed %d, want %d", i, got, test.want)
		}
	}
	g.expect("limited key, still limited", 429, values[1], "/v1/chat/completions", chat)
}

func TestLiveGatewayDeniesModels(t *testing.T) {
	requireModelsDocker(t)
	var keys []GatewayKey
	var values []string
	for i, models := range [][]string{{"embed"}, nil} {
		value, hash, err := NewKey()
		if err != nil {
			t.Fatal(err)
		}
		values, keys = append(values, value), append(keys, GatewayKey{ID: fmt.Sprintf("%032x", i+1), Hash: hash, Models: models})
	}
	route := Route{Name: "chat", Host: "engine.hp-live.svc.cluster.local", Port: 9, Model: "qwen3:0.6b"}
	embed := route
	embed.Name = "embed"
	config, err := GatewayConfig([]Route{route, embed}, keys)
	if err != nil {
		t.Fatal(err)
	}
	g := startLiveGateway(t, "deny", config)
	g.expect("key for another model", 403, values[0], "/v1/chat/completions", `{"model":"chat","messages":[{"role":"user","content":"x"}]}`)
	g.expect("key without models", 403, values[1], "/v1/chat/completions", `{"model":"chat","messages":[{"role":"user","content":"x"}]}`)
}
