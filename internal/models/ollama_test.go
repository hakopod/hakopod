package models

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hakopod/hakopod/internal/spec"
)

const engineDigest = "7df6b6e09427a769808717c0a93cadc4ae99ed4eb8bf5ca557c90846becea435"

func engineSelection() Selection {
	return Selection{
		CatalogID: "qwen3-0.6b", Quant: "q4", Reference: "qwen3:0.6b", Digest: engineDigest, Kind: "chat", Context: 8192,
		Accelerator: AcceleratorCPU, Node: "worker-1", VolumeGiB: 7, MemoryMiB: 7320, CPURequest: "2", CPULimit: "7",
	}
}

func engineDial(address string) Dial {
	return func(ctx context.Context) (net.Conn, error) {
		return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, "tcp", address)
	}
}

func engineServer(t *testing.T, handlers map[string]http.HandlerFunc) Dial {
	t.Helper()
	mux := http.NewServeMux()
	for path, handler := range handlers {
		mux.HandleFunc(path, handler)
	}
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return engineDial(server.Listener.Addr().String())
}

func engineReply(status int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}
}

func engineTags(digest string) string {
	return `{"models":[{"name":"other:1b","digest":"aa"},{"name":"qwen3:0.6b","digest":"` + digest + `","size":10}]}`
}

func engineShorten(t *testing.T, value *time.Duration, to time.Duration) {
	t.Helper()
	old := *value
	*value = to
	t.Cleanup(func() { *value = old })
}

func TestOllamaServiceIsNormalized(t *testing.T) {
	for _, accelerator := range []string{AcceleratorCPU, AcceleratorGPU} {
		// 7168 MiB and 1500m are written differently once normalized.
		for _, change := range []func(*Selection){func(*Selection) {}, func(s *Selection) { s.MemoryMiB, s.CPURequest, s.CPULimit = 7168, "1500m", "2000m" }} {
			s := engineSelection()
			s.Accelerator = accelerator
			change(&s)
			app := spec.Application{SchemaVersion: 1, Name: "model-qwen3", Services: map[string]spec.Service{EngineService: Ollama{}.Service(s)}, Networks: map[string]spec.Network{"default": {}}}
			normalized, err := spec.Normalize(app)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(app, normalized) {
				t.Fatalf("%s changed when normalized:\n%+v\n%+v", accelerator, app, normalized)
			}
			svc := normalized.Services[EngineService]
			if (svc.GPU != nil) != (accelerator == AcceleratorGPU) || svc.GPU != nil && svc.GPU.Count != 1 {
				t.Fatalf("%s: gpu %+v", accelerator, svc.GPU)
			}
			if _, hidden := svc.Env["NVIDIA_VISIBLE_DEVICES"]; hidden == (accelerator == AcceleratorGPU) {
				t.Fatalf("%s: GPU visibility %v", accelerator, svc.Env)
			}
			if svc.Resources.MemoryRequest != svc.Resources.MemoryLimit || svc.Env["OLLAMA_CONTEXT_LENGTH"] != "8192" || svc.Env["LLAMA_ARG_CACHE_RAM"] != "0" || svc.NodeName != "worker-1" || svc.Volume.SizeGiB != 7 || svc.Public {
				t.Fatalf("unexpected service %+v", svc)
			}
		}
	}
}

func TestOllamaPullAlreadyPresent(t *testing.T) {
	dial := engineServer(t, map[string]http.HandlerFunc{
		"/api/tags": engineReply(200, engineTags(engineDigest)),
		"/api/pull": func(http.ResponseWriter, *http.Request) { t.Error("downloaded a model that is present") },
	})
	if err := (Ollama{}).Pull(context.Background(), dial, engineSelection(), nil); err != nil {
		t.Fatal(err)
	}
}

func TestOllamaPullProgress(t *testing.T) {
	var pulled atomic.Bool
	dial := engineServer(t, map[string]http.HandlerFunc{
		"/api/tags": func(w http.ResponseWriter, _ *http.Request) {
			if pulled.Load() {
				_, _ = w.Write([]byte(engineTags(engineDigest)))
			} else {
				_, _ = w.Write([]byte(`{"models":[]}`))
			}
		},
		"POST /api/pull": func(w http.ResponseWriter, r *http.Request) {
			var body map[string]any
			if json.NewDecoder(r.Body).Decode(&body) != nil || !reflect.DeepEqual(body, map[string]any{"model": "qwen3:0.6b"}) {
				t.Errorf("request body %v", body)
			}
			for _, line := range []string{
				`{"status":"pulling manifest"}`,
				`{"status":"pulling a","digest":"sha256:a","total":100}`,
				`{"status":"pulling a","digest":"sha256:a","total":100,"completed":60}`,
				`{"status":"pulling b","digest":"sha256:b","total":10,"completed":4}`,
				`{"status":"pulling a","digest":"sha256:a","total":100,"completed":40}`, // a retried part
				`{"status":"pulling a","digest":"sha256:a","total":100,"completed":130}`,
				`{"status":"verifying sha256 digest"}`, `{"status":"writing manifest"}`, `{"status":"success"}`,
			} {
				fmt.Fprintln(w, line)
			}
			pulled.Store(true)
		},
	})
	var seen []Progress
	if err := (Ollama{}).Pull(context.Background(), dial, engineSelection(), func(p Progress) { seen = append(seen, p) }); err != nil {
		t.Fatal(err)
	}
	want := []Progress{{0, 100}, {60, 100}, {64, 110}, {104, 110}, {110, 110}}
	if !reflect.DeepEqual(seen, want) {
		t.Fatalf("progress %v, want %v", seen, want)
	}
}

func TestOllamaPullFailures(t *testing.T) {
	long := strings.Repeat("x", 5000)
	for name, test := range map[string]struct {
		status int
		body   string
		tags   string
		want   error
		text   string
	}{
		"error line":       {200, `{"status":"pulling manifest"}` + "\n" + `{"error":"pull model manifest: file does not exist"}`, "", ErrDownload, "file does not exist"},
		"http error":       {500, `{"error":"registry unavailable"}`, "", ErrDownload, "registry unavailable"},
		"http no body":     {502, `oops`, "", ErrDownload, "HTTP 502"},
		"redirect":         {302, ``, "", ErrDownload, "HTTP 302"},
		"no success":       {200, `{"status":"pulling manifest"}`, "", ErrDownload, "ended the download early"},
		"not json":         {200, `<html>`, "", ErrDownload, "invalid progress"},
		"oversized line":   {200, strings.Repeat("y", pullLineLimit+1), "", ErrDownload, "too long"},
		"bad size":         {200, `{"status":"p","digest":"a","total":-1}`, "", ErrDownload, "layer size"},
		"disk":             {200, `{"error":"write /models/store/blobs/x: no space left on device"}`, "", ErrDiskFull, "no space left"},
		"wrong digest":     {200, `{"status":"success"}`, engineTags(strings.Repeat("0", 64)), ErrUpstreamDigest, engineDigest},
		"missing after":    {200, `{"status":"success"}`, `{"models":[]}`, ErrDownload, "does not list"},
		"signed url":       {200, `{"error":"Get \"https://user:pw@blobs.example.com/a?X-Amz-Signature=topsecret\": EOF"}`, "", ErrDownload, "https://blobs.example.com/a"},
		"unbounded reason": {200, `{"error":"` + long + `"}`, "", ErrDownload, "xxx..."},
	} {
		t.Run(name, func(t *testing.T) {
			tags := test.tags
			if tags == "" {
				tags = `{"models":[]}`
			}
			dial := engineServer(t, map[string]http.HandlerFunc{"/api/tags": engineReply(200, tags), "/api/pull": engineReply(test.status, test.body)})
			err := (Ollama{}).Pull(context.Background(), dial, engineSelection(), nil)
			if !errors.Is(err, test.want) || !strings.Contains(err.Error(), test.text) {
				t.Fatalf("got %v", err)
			}
			if len(err.Error()) > 400 || strings.Contains(err.Error(), "topsecret") || strings.Contains(err.Error(), "pw@") {
				t.Fatalf("unsafe message %q", err)
			}
		})
	}
	s := engineSelection()
	s.Reference = "../evil"
	if err := (Ollama{}).Pull(context.Background(), nil, s, nil); !errors.Is(err, ErrDownload) {
		t.Fatal(err)
	}
}

func TestOllamaPullStallAndCancel(t *testing.T) {
	engineShorten(t, &pullStallTimeout, 150*time.Millisecond)
	stopped := make(chan struct{}, 2)
	dial := engineServer(t, map[string]http.HandlerFunc{
		"/api/tags": engineReply(200, `{"models":[]}`),
		// Ollama repeats the same numbers while a download makes no progress.
		"/api/pull": func(w http.ResponseWriter, r *http.Request) {
			defer func() { stopped <- struct{}{} }()
			for r.Context().Err() == nil {
				fmt.Fprintln(w, `{"status":"pulling a","digest":"a","total":10,"completed":5}`)
				w.(http.Flusher).Flush()
				time.Sleep(10 * time.Millisecond)
			}
		},
	})
	err := (Ollama{}).Pull(context.Background(), dial, engineSelection(), nil)
	if !errors.Is(err, ErrDownload) || !strings.Contains(err.Error(), "no progress for 150ms") {
		t.Fatalf("got %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	err = (Ollama{}).Pull(ctx, dial, engineSelection(), func(Progress) { cancel() })
	if !errors.Is(err, context.Canceled) || errors.Is(err, ErrDownload) {
		t.Fatalf("got %v", err)
	}
	for range 2 {
		select {
		case <-stopped:
		case <-time.After(5 * time.Second):
			t.Fatal("the engine kept downloading after the caller stopped")
		}
	}
}

func TestOllamaPullWaitsForVerification(t *testing.T) {
	engineShorten(t, &pullStallTimeout, 50*time.Millisecond)
	var pulled atomic.Bool
	dial := engineServer(t, map[string]http.HandlerFunc{
		"/api/tags": func(w http.ResponseWriter, r *http.Request) {
			if pulled.Load() {
				engineReply(200, engineTags(engineDigest))(w, r)
			} else {
				engineReply(200, `{"models":[]}`)(w, r)
			}
		},
		"/api/pull": func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprintln(w, `{"status":"verifying sha256 digest"}`)
			w.(http.Flusher).Flush()
			time.Sleep(200 * time.Millisecond)
			pulled.Store(true)
			fmt.Fprintln(w, `{"status":"success"}`)
		},
	})
	if err := (Ollama{}).Pull(context.Background(), dial, engineSelection(), nil); err != nil {
		t.Fatal(err)
	}
}

// engineDisk is what survives when the fake engine process is replaced.
type engineDisk struct {
	mu        sync.Mutex
	completed int
	offsets   []int // where each download started
}

func (d *engineDisk) serve(t *testing.T, dieAt int) (Dial, func()) {
	mux := http.NewServeMux()
	var server *httptest.Server
	mux.HandleFunc("/api/tags", func(w http.ResponseWriter, _ *http.Request) {
		d.mu.Lock()
		defer d.mu.Unlock()
		if d.completed == 100 {
			_, _ = w.Write([]byte(engineTags(engineDigest)))
		} else {
			_, _ = w.Write([]byte(`{"models":[]}`))
		}
	})
	mux.HandleFunc("/api/pull", func(w http.ResponseWriter, _ *http.Request) {
		d.mu.Lock()
		defer d.mu.Unlock()
		d.offsets = append(d.offsets, d.completed)
		for ; d.completed < 100; d.completed += 10 {
			if d.completed == dieAt {
				conn, _, err := w.(http.Hijacker).Hijack()
				if err != nil {
					t.Error(err)
					return
				}
				_ = conn.Close()
				return
			}
			fmt.Fprintf(w, `{"status":"pulling a","digest":"sha256:a","total":100,"completed":%d}`+"\n", d.completed)
			w.(http.Flusher).Flush()
		}
		fmt.Fprintln(w, `{"status":"success"}`)
	})
	server = httptest.NewServer(mux)
	return engineDial(server.Listener.Addr().String()), server.Close
}

func TestOllamaPullResumesAfterInterruption(t *testing.T) {
	disk := &engineDisk{}
	dial, stop := disk.serve(t, 60)
	var first []Progress
	err := (Ollama{}).Pull(context.Background(), dial, engineSelection(), func(p Progress) { first = append(first, p) })
	stop()
	if !errors.Is(err, ErrDownload) || len(first) == 0 || first[len(first)-1].CompletedBytes != 50 {
		t.Fatalf("interrupted pull: %v, %v", err, first)
	}
	// While the engine restarts, nothing listens.
	if err := (Ollama{}).Pull(context.Background(), dial, engineSelection(), nil); !errors.Is(err, ErrEngineUnreachable) {
		t.Fatalf("stopped engine: %v", err)
	}
	dial, stop = disk.serve(t, -1)
	defer stop()
	var second []Progress
	if err := (Ollama{}).Pull(context.Background(), dial, engineSelection(), func(p Progress) { second = append(second, p) }); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(disk.offsets, []int{0, 60}) || second[0].CompletedBytes != 60 || second[len(second)-1] != (Progress{100, 100}) {
		t.Fatalf("did not resume: offsets %v, progress %v", disk.offsets, second)
	}
	t.Logf("interrupted: %v; first run %v; second run %v; engine offsets %v", err, first, second, disk.offsets)
}

func TestOllamaLoad(t *testing.T) {
	var bodies []string
	record := func(reply string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			var body json.RawMessage
			_ = json.NewDecoder(r.Body).Decode(&body)
			bodies = append(bodies, string(body))
			_, _ = w.Write([]byte(reply))
		}
	}
	dial := engineServer(t, map[string]http.HandlerFunc{
		"POST /api/generate": record(`{"done":true,"eval_count":1}`),
		"POST /api/embed":    record(`{"embeddings":[[0.1,0.2]]}`),
		"POST /api/create":   record(`{"status":"success"}`),
	})
	s := engineSelection()
	s.CPULimit, s.Context = "3500m", 8192
	if err := (Ollama{}).Load(context.Background(), dial, s); err != nil {
		t.Fatal(err)
	}
	s.Kind, s.CPULimit = "embedding", "500m"
	if err := (Ollama{}).Load(context.Background(), dial, s); err != nil {
		t.Fatal(err)
	}
	want := []string{
		`{"model":"hakopod:latest","stream":false,"from":"qwen3:0.6b","parameters":{"num_thread":2,"num_ctx":8192}}`,
		`{"model":"hakopod:latest","keep_alive":-1,"stream":false}`,
		`{"model":"hakopod:latest","prompt":"hello","keep_alive":-1,"stream":false,"options":{"num_predict":1}}`,
		`{"model":"hakopod:latest","stream":false,"from":"qwen3:0.6b","parameters":{"num_thread":1,"num_ctx":8192}}`,
		`{"model":"hakopod:latest","input":"hello","keep_alive":-1}`,
	}
	if !reflect.DeepEqual(bodies, want) {
		t.Fatalf("requests %q", bodies)
	}
}

func TestOllamaLoadFailures(t *testing.T) {
	for name, test := range map[string]struct {
		kind   string
		status int
		body   string
		want   error
	}{
		"system memory":  {"chat", 500, `{"error":"model requires more system memory (5.5 GiB) than is available (3.3 GiB)"}`, ErrEngineMemory},
		"killed":         {"chat", 500, `{"error":"llama runner process has terminated: signal: killed"}`, ErrEngineMemory},
		"vram":           {"chat", 500, `{"error":"CUDA error: out of memory"}`, ErrEngineMemory},
		"failed to load": {"chat", 500, `{"error":"model failed to load, this may be due to resource limitations or an internal error"}`, ErrLoad},
		"missing":        {"chat", 404, `{"error":"model 'qwen3:0.6b' not found"}`, ErrLoad},
		"no generation":  {"chat", 200, `{"done":true,"eval_count":0}`, ErrLoad},
		"not done":       {"chat", 200, `{}`, ErrLoad},
		"not json":       {"chat", 200, `<html>`, ErrLoad},
		"too large":      {"chat", 200, strings.Repeat(" ", engineBodyLimit+1), ErrEngineUnreachable},
		"no embedding":   {"embedding", 200, `{"embeddings":[]}`, ErrLoad},
	} {
		t.Run(name, func(t *testing.T) {
			reply := engineReply(test.status, test.body)
			dial := engineServer(t, map[string]http.HandlerFunc{"/api/create": engineReply(200, `{"status":"success"}`), "/api/generate": reply, "/api/embed": reply})
			s := engineSelection()
			s.Kind = test.kind
			err := (Ollama{}).Load(context.Background(), dial, s)
			for _, sentinel := range []error{ErrDownload, ErrLoad, ErrEngineUnreachable, ErrEngineMemory, ErrDiskFull} {
				if errors.Is(err, sentinel) != (sentinel == test.want) {
					t.Fatalf("got %v, want only %v", err, test.want)
				}
			}
		})
	}
	engineShorten(t, &modelLoadTimeout, 50*time.Millisecond)
	dial := engineServer(t, map[string]http.HandlerFunc{"/api/create": engineReply(200, `{"status":"success"}`), "/api/generate": func(_ http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&struct{}{})
		<-r.Context().Done()
	}})
	if err := (Ollama{}).Load(context.Background(), dial, engineSelection()); !errors.Is(err, ErrLoad) || !strings.Contains(err.Error(), "50ms") {
		t.Fatalf("got %v", err)
	}
}

func TestOllamaObserve(t *testing.T) {
	ctx := context.Background()
	ps := `{"models":[{"name":"hakopod:latest","size":1020,"size_vram":500}]}`
	dial := engineServer(t, map[string]http.HandlerFunc{
		"/api/version": engineReply(200, `{"version":"0.40.26"}`), "/api/tags": engineReply(200, engineTags(engineDigest)), "/api/ps": engineReply(200, ps),
	})
	got, err := (Ollama{}).Observe(ctx, dial, engineSelection())
	if err != nil || got.ObservedAt.IsZero() {
		t.Fatal(got, err)
	}
	got.ObservedAt = time.Time{}
	if want := (Observation{Reachable: true, Present: true, Digest: engineDigest, Loaded: true, SizeBytes: 1020, VRAMBytes: 500}); got != want {
		t.Fatalf("got %+v", got)
	}

	refused := func(context.Context) (net.Conn, error) { return nil, errors.New("connection refused") }
	engineShorten(t, &engineCallTimeout, 100*time.Millisecond)
	hanging := engineServer(t, map[string]http.HandlerFunc{"/api/version": func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }})
	starting := engineServer(t, map[string]http.HandlerFunc{"/api/version": engineReply(503, "")})
	for name, dial := range map[string]Dial{"nil": nil, "refused": refused, "hanging": hanging, "starting": starting} {
		if got, err := (Ollama{}).Observe(ctx, dial, engineSelection()); err != nil || got.Reachable || got.ObservedAt.IsZero() {
			t.Errorf("%s: %+v, %v", name, got, err)
		}
	}
	broken := engineServer(t, map[string]http.HandlerFunc{"/api/version": engineReply(200, `{}`), "/api/tags": engineReply(200, `<html>`)})
	if got, err := (Ollama{}).Observe(ctx, broken, engineSelection()); err == nil || !got.Reachable || got.Present {
		t.Errorf("unusable answer: %+v, %v", got, err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := (Ollama{}).Observe(cancelled, dial, engineSelection()); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled: %v", err)
	}
}

func TestOllamaIgnoresProxyEnvironment(t *testing.T) {
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:1")
	client, err := newOllamaClient(func(context.Context) (net.Conn, error) { return nil, errors.New("unused") })
	if err != nil {
		t.Fatal(err)
	}
	if client.http.Transport.(*http.Transport).Proxy != nil {
		t.Fatal("the engine client must not use a proxy")
	}
}

func TestOllamaThreads(t *testing.T) {
	for limit, want := range map[string]int64{"9": 5, "7": 4, "4": 2, "3500m": 2, "3": 2, "2": 1, "1": 1, "750m": 1, "500m": 1, "": 1, "many": 1} {
		if got := threads(limit); got != want {
			t.Errorf("limit %q: %d threads, want %d", limit, got, want)
		}
	}
}

func TestOllamaCheckUpstream(t *testing.T) {
	manifest := `{"schemaVersion":2,"config":{"size":20},"layers":[{"size":1},{"size":300}]}`
	sum := sha256.Sum256([]byte(manifest))
	digest := hex.EncodeToString(sum[:])
	status, body := 200, manifest
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v2/library/qwen3/manifests/0.6b" || r.UserAgent() != "hakopod" {
			t.Errorf("request %s from %s", r.URL, r.UserAgent())
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	defer server.Close()
	old := ollamaRegistry
	ollamaRegistry = server.URL
	defer func() { ollamaRegistry = old }()

	s := engineSelection()
	s.Digest = digest
	if got, err := (Ollama{}).CheckUpstream(context.Background(), s); err != nil || got != digest {
		t.Fatal(got, err)
	}
	s.Digest = engineDigest
	if got, size, err := (Ollama{}).Upstream(context.Background(), s); err != nil || got != digest || size != 321 {
		t.Fatal(got, size, err)
	}
	var change *UpstreamChange
	if _, err := (Ollama{}).CheckUpstream(context.Background(), s); !errors.As(err, &change) || change.Found != digest {
		t.Fatalf("the found digest is lost: %v", err)
	}
	if got, err := (Ollama{}).CheckUpstream(context.Background(), s); !errors.Is(err, ErrUpstreamDigest) || got != digest || !strings.Contains(err.Error(), digest) || !strings.Contains(err.Error(), engineDigest) {
		t.Fatal(got, err)
	}
	for name, reply := range map[string]struct {
		status int
		body   string
	}{"missing": {404, ""}, "failing": {500, ""}, "redirect": {302, ""}, "login page": {200, "<html>sign in</html>"}, "other json": {200, "{}"}, "negative size": {200, `{"schemaVersion":2,"layers":[{"size":-1}]}`}, "absurd size": {200, `{"schemaVersion":2,"layers":[{"size":9000000000000000000}]}`}, "too large": {200, manifest + strings.Repeat(" ", engineBodyLimit)}} {
		status, body = reply.status, reply.body
		if got, err := (Ollama{}).CheckUpstream(context.Background(), s); !errors.Is(err, ErrDownload) || got != "" {
			t.Errorf("%s: %q, %v", name, got, err)
		}
	}
	for _, reference := range []string{"", "qwen3", "../qwen3:0.6b", "a/b:c", "qwen3:0.6b?x=1", "qwen3:0.6b/../../x", "QWEN:1", "qwen3:0.6b\n"} {
		s.Reference = reference
		if _, err := (Ollama{}).CheckUpstream(context.Background(), s); !errors.Is(err, ErrDownload) || !strings.Contains(err.Error(), "reference") {
			t.Errorf("accepted %q: %v", reference, err)
		}
	}
}
