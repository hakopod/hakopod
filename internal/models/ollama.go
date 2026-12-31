package models

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/hakopod/hakopod/internal/spec"
	"k8s.io/apimachinery/pkg/api/resource"
)

// engineImageDisk in fit.go describes this image.
const ollamaImage = "ollama/ollama:0.40.26@sha256:668c3d617fb5909328accbb74eb435e2fde5573a6b8227636c6d90fa0abf52b5"

// The reconciler tells failures apart with errors.Is. Each returned error wraps
// exactly one of these and adds a short cause without credentials.
var (
	ErrDownload          = errors.New("the model could not be downloaded")
	ErrLoad              = errors.New("the model could not be loaded")
	ErrEngineUnreachable = errors.New("the model engine did not answer")
	ErrEngineMemory      = errors.New("the model does not fit in memory")
	ErrDiskFull          = errors.New("the server's disk is full")
	ErrUpstreamDigest    = errors.New("the published model changed")
)

// Limits are variables only so tests can shorten them.
var (
	engineCallTimeout = 20 * time.Second
	pullStallTimeout  = 3 * time.Minute
	// Ollama prints one line and then hashes every downloaded byte.
	pullVerifyTimeout = 30 * time.Minute
	modelLoadTimeout  = 30 * time.Minute
	upstreamTimeout   = 30 * time.Second
	ollamaRegistry    = "https://registry.ollama.ai"
)

const (
	engineBodyLimit = 4 << 20
	pullLineLimit   = 64 << 10
	pullLayerLimit  = 64
	pullLayerBytes  = int64(1) << 50
	causeLimit      = 300
)

// servedModel is the engine's own name for its one model; see Load.
const servedModel = "hakopod:latest"

// modelReference is a library model with an explicit tag, such as qwen3:0.6b.
var modelReference = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,79}:[A-Za-z0-9][A-Za-z0-9._-]{0,79}$`)

type Ollama struct{}

// Service is already in the form spec.Normalize produces, so a saved revision
// compares equal to a newly rendered one.
func (Ollama) Service(s Selection) spec.Service {
	memory := MemoryQuantity(s.MemoryMiB)
	service := spec.Service{
		Image: ollamaImage, Port: EnginePort, NodeName: s.Node, Size: "small", Replicas: 1,
		Networks:    []string{"default"},
		Healthcheck: "/api/version",
		// The first start also downloads the engine image, which is several GB.
		StartupTimeoutSeconds: 900,
		RunAsUser:             10001, RunAsGroup: 10001, FSGroup: 10001,
		ReadOnlyRootFilesystem: true,
		TemporaryMounts:        []spec.TemporaryMount{{MountPath: "/tmp", SizeMiB: 512}},
		Volume:                 &spec.Volume{MountPath: "/models", SizeGiB: s.VolumeGiB},
		Env: map[string]string{
			"HOME":                     "/models",
			"OLLAMA_MODELS":            "/models/store",
			"OLLAMA_CONTEXT_LENGTH":    strconv.FormatInt(s.Context, 10),
			"OLLAMA_NUM_PARALLEL":      strconv.FormatInt(s.Parallel(), 10),
			"OLLAMA_MAX_LOADED_MODELS": "1",
			"OLLAMA_KEEP_ALIVE":        "-1",
			"OLLAMA_LOAD_TIMEOUT":      "30m",
			"OLLAMA_NOPRUNE":           "1",
			"OLLAMA_NO_CLOUD":          "1",
			// llama.cpp, inside Ollama, copies each conversation that leaves its
			// slot into up to 8 GiB of ordinary memory. The memory limit does not
			// cover that, so a few long conversations would get the engine killed.
			"LLAMA_ARG_CACHE_RAM": "0",
		},
		Resources: &spec.Resources{
			CPURequest: canonicalQuantity(s.CPURequest), CPULimit: canonicalQuantity(s.CPULimit),
			MemoryRequest: memory, MemoryLimit: memory,
		},
	}
	if s.Accelerator == AcceleratorGPU {
		service.GPU = &spec.GPU{Count: 1}
	} else {
		// The image asks for every GPU. Where the NVIDIA runtime is the default,
		// that would put a CPU model on a GPU the plan did not reserve.
		service.Env["NVIDIA_VISIBLE_DEVICES"] = "void"
	}
	return service
}

// MemoryQuantity is how Service writes a memory request and limit.
func MemoryQuantity(mib int64) string {
	return resource.NewQuantity(mib<<20, resource.BinarySI).String()
}

// EngineImageOn reports whether a server lists the pinned engine image. names
// are the names Kubernetes reports for the images on it.
func EngineImageOn(names []string) bool {
	_, digest, _ := strings.Cut(ollamaImage, "@")
	return slices.ContainsFunc(names, func(name string) bool { return strings.HasSuffix(name, "@"+digest) })
}

func (Ollama) Served(Selection) string { return servedModel }

// threads is half of the whole cores a CPU limit allows, rounded up. A thread
// that waits for a core other work is using stalls all the others: with a limit
// of 9 on a busy 10-core machine, 9 threads were far slower than 4 or 5. Half is
// also the number of physical cores on servers with hyper-threading.
func threads(limit string) int64 {
	cpu, err := resource.ParseQuantity(limit)
	if err != nil {
		return 1
	}
	return max(1, (cpu.MilliValue()/1000+1)/2)
}

// canonicalQuantity leaves an invalid value for spec.Normalize to reject.
func canonicalQuantity(value string) string {
	q, err := resource.ParseQuantity(value)
	if err != nil {
		return value
	}
	return q.String()
}

// Pull calls progress only when the numbers change. Completed bytes never go
// down during one call; the total grows as the engine announces layers.
func (Ollama) Pull(ctx context.Context, dial Dial, s Selection, progress func(Progress)) error {
	if s.HuggingFace != nil || !modelReference.MatchString(s.Reference) {
		return failure(ErrDownload, "the catalog reference is invalid")
	}
	engine, err := newOllamaClient(dial)
	if err != nil {
		return err
	}
	defer engine.http.CloseIdleConnections()
	digest, present, err := engine.tag(ctx, s.Reference)
	if err != nil {
		return err
	}
	if present && digest == s.Digest {
		return nil
	}
	if err := engine.pull(ctx, s.Reference, progress); err != nil {
		return err
	}
	digest, present, err = engine.tag(ctx, s.Reference)
	if err != nil {
		return err
	}
	if !present {
		return failure(ErrDownload, "the engine finished the download but does not list the model")
	}
	return compareDigest(s.Digest, digest)
}

// Ollama starts one thread per server core even when the container may use
// fewer. The threads then wait for each other and generation nearly stops, so
// Load first saves a copy of the model's settings with a fitting thread count.
// The copy shares the downloaded weights.
func (Ollama) Load(ctx context.Context, dial Dial, s Selection) error {
	if !modelReference.MatchString(s.engineReference()) {
		return failure(ErrLoad, "the catalog reference is invalid")
	}
	engine, err := newOllamaClient(dial)
	if err != nil {
		return err
	}
	defer engine.http.CloseIdleConnections()
	var created struct {
		Status string `json:"status"`
	}
	settings := ollamaRequest{Model: servedModel, From: s.engineReference(), Stream: new(bool), Parameters: &ollamaParameters{NumThread: threads(s.CPULimit), NumCtx: s.Context}}
	if err := engine.load(ctx, "/api/create", settings, &created); err != nil {
		return err
	}
	if created.Status != "success" {
		return failure(ErrLoad, "the engine did not save the model's settings")
	}
	if s.Kind == "embedding" {
		var out struct {
			Embeddings [][]float64 `json:"embeddings"`
		}
		if err := engine.load(ctx, "/api/embed", ollamaRequest{Model: servedModel, KeepAlive: -1, Input: "hello"}, &out); err != nil {
			return err
		}
		if len(out.Embeddings) != 1 || len(out.Embeddings[0]) == 0 {
			return failure(ErrLoad, "the model returned no embedding")
		}
		return nil
	}
	var out struct {
		Done      bool  `json:"done"`
		EvalCount int64 `json:"eval_count"`
	}
	request := ollamaRequest{Model: servedModel, KeepAlive: -1, Stream: new(bool)}
	if err := engine.load(ctx, "/api/generate", request, &out); err != nil {
		return err
	}
	if !out.Done {
		return failure(ErrLoad, "the engine did not finish loading the model")
	}
	request.Prompt, request.Options = "hello", &ollamaOptions{NumPredict: 1}
	out.Done = false
	if err := engine.load(ctx, "/api/generate", request, &out); err != nil {
		return err
	}
	if !out.Done || out.EvalCount < 1 {
		return failure(ErrLoad, "the model loaded but generated nothing")
	}
	return nil
}

// Observe reports an engine that cannot be reached in time as Reachable=false,
// without an error. An error means it answered with something unusable, or that
// ctx was cancelled.
func (Ollama) Observe(ctx context.Context, dial Dial, s Selection) (Observation, error) {
	observed := Observation{ObservedAt: time.Now().UTC()}
	engine, err := newOllamaClient(dial)
	if err != nil {
		return observed, nil
	}
	defer engine.http.CloseIdleConnections()
	unreachable := func(err error) (Observation, error) {
		if errors.Is(err, ErrEngineUnreachable) || errors.Is(err, context.DeadlineExceeded) {
			return Observation{ObservedAt: observed.ObservedAt}, nil
		}
		return observed, err
	}
	var version struct {
		Version string `json:"version"`
	}
	if err := engine.get(ctx, "/api/version", &version); err != nil {
		return unreachable(err)
	}
	observed.Reachable = true
	if observed.Digest, observed.Present, err = engine.tag(ctx, s.engineReference()); err != nil {
		return unreachable(err)
	}
	if observed.Present && s.HuggingFace != nil {
		// The engine reports the digest of its own description of the model. The
		// name it was found under holds the digest of the files.
		observed.Digest = s.Digest
	}
	running, err := engine.models(ctx, "/api/ps")
	if err != nil {
		return unreachable(err)
	}
	for _, m := range running {
		if strings.EqualFold(m.Name, servedModel) {
			observed.Loaded, observed.SizeBytes, observed.VRAMBytes = true, m.Size, m.SizeVRAM
		}
	}
	return observed, nil
}

// CheckUpstream reads the public registry's manifest digest for a selection.
// It returns ErrUpstreamDigest, with the new digest, when the tag has moved.
func (o Ollama) CheckUpstream(ctx context.Context, s Selection) (digest string, err error) {
	digest, _, err = o.Upstream(ctx, s)
	if err != nil {
		return "", err
	}
	return digest, compareDigest(s.Digest, digest)
}

// Upstream reads what the public registry serves under a selection's reference
// now: the manifest digest and the size of the whole download.
func (Ollama) Upstream(ctx context.Context, s Selection) (digest string, downloadBytes int64, err error) {
	if s.HuggingFace != nil || !modelReference.MatchString(s.Reference) {
		return "", 0, failure(ErrDownload, "the catalog reference is invalid")
	}
	name, tag, _ := strings.Cut(s.Reference, ":")
	call, cancel := context.WithTimeout(ctx, upstreamTimeout)
	defer cancel()
	request, err := http.NewRequestWithContext(call, http.MethodGet, ollamaRegistry+"/v2/library/"+name+"/manifests/"+tag, nil)
	if err != nil {
		return "", 0, failure(ErrDownload, "the registry address is invalid")
	}
	request.Header.Set("Accept", "application/vnd.docker.distribution.manifest.v2+json")
	request.Header.Set("User-Agent", "hakopod")
	client := &http.Client{CheckRedirect: noRedirect, Transport: &http.Transport{
		DialContext: (&net.Dialer{Timeout: 10 * time.Second}).DialContext, TLSHandshakeTimeout: 10 * time.Second, ForceAttemptHTTP2: true,
	}}
	defer client.CloseIdleConnections()
	status, body, err := readResponse(client, request)
	if ctx.Err() != nil {
		return "", 0, ctx.Err()
	}
	if err != nil {
		return "", 0, failure(ErrDownload, "the Ollama registry did not answer: "+err.Error())
	}
	if status == http.StatusNotFound {
		return "", 0, failure(ErrDownload, "the Ollama registry no longer has "+s.Reference)
	}
	if status != http.StatusOK {
		return "", 0, failure(ErrDownload, "the Ollama registry answered with HTTP "+strconv.Itoa(status))
	}
	// A proxy's login page must not look like a new version of the model.
	type blob struct {
		Size int64 `json:"size"`
	}
	var manifest struct {
		SchemaVersion int    `json:"schemaVersion"`
		Config        blob   `json:"config"`
		Layers        []blob `json:"layers"`
	}
	if json.Unmarshal(body, &manifest) != nil || manifest.SchemaVersion != 2 || len(manifest.Layers) == 0 || len(manifest.Layers) > pullLayerLimit {
		return "", 0, failure(ErrDownload, "the Ollama registry did not return a model manifest")
	}
	for _, b := range append(manifest.Layers, manifest.Config) {
		if b.Size < 0 || b.Size > maxCatalogBytes {
			return "", 0, failure(ErrDownload, "the Ollama registry returned an invalid layer size")
		}
		downloadBytes += b.Size
	}
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:]), downloadBytes, nil
}

// UpstreamChange is an ErrUpstreamDigest that names the digest it found.
type UpstreamChange struct {
	Found string
	cause error
}

func (e *UpstreamChange) Error() string { return e.cause.Error() }
func (e *UpstreamChange) Unwrap() error { return e.cause }

func compareDigest(approved, found string) error {
	if approved == found {
		return nil
	}
	return &UpstreamChange{found, failure(ErrUpstreamDigest, "approved digest "+approved+", found "+found)}
}

type ollamaRequest struct {
	Model     string         `json:"model"`
	Prompt    string         `json:"prompt,omitempty"`
	Input     string         `json:"input,omitempty"`
	KeepAlive int            `json:"keep_alive,omitempty"`
	Stream    *bool          `json:"stream,omitempty"`
	Options   *ollamaOptions `json:"options,omitempty"`

	From       string            `json:"from,omitempty"`
	Parameters *ollamaParameters `json:"parameters,omitempty"`
}

type ollamaParameters struct {
	NumThread int64 `json:"num_thread"`
	NumCtx    int64 `json:"num_ctx,omitempty"`
}

type ollamaOptions struct {
	NumPredict int `json:"num_predict"`
}

type ollamaModel struct {
	Name     string `json:"name"`
	Digest   string `json:"digest"`
	Size     int64  `json:"size"`
	SizeVRAM int64  `json:"size_vram"`
}

type ollamaClient struct{ http *http.Client }

func newOllamaClient(dial Dial) (ollamaClient, error) {
	if dial == nil {
		return ollamaClient{}, failure(ErrEngineUnreachable, "no connection to its pod is available")
	}
	return ollamaClient{&http.Client{CheckRedirect: noRedirect, Transport: &http.Transport{
		Proxy:              nil,
		DialContext:        func(ctx context.Context, _, _ string) (net.Conn, error) { return dial(ctx) },
		DisableCompression: true, MaxConnsPerHost: 2, IdleConnTimeout: 30 * time.Second,
	}}}, nil
}

func noRedirect(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

func (c ollamaClient) request(ctx context.Context, method, path string, body any) (*http.Request, error) {
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		reader = bytes.NewReader(data)
	}
	// The host is only a label: every connection goes through Dial.
	request, err := http.NewRequestWithContext(ctx, method, "http://localhost:"+strconv.Itoa(EnginePort)+path, reader)
	if err == nil && body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	return request, err
}

// readResponse returns a whole response of bounded size.
func readResponse(client *http.Client, request *http.Request) (int, []byte, error) {
	response, err := client.Do(request)
	if err != nil {
		return 0, nil, withoutURL(err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, engineBodyLimit+1))
	if err != nil {
		return 0, nil, err
	}
	if len(body) > engineBodyLimit {
		return 0, nil, errors.New("the response is too large")
	}
	return response.StatusCode, body, nil
}

func (c ollamaClient) get(ctx context.Context, path string, out any) error {
	call, cancel := context.WithTimeout(ctx, engineCallTimeout)
	defer cancel()
	request, err := c.request(call, http.MethodGet, path, nil)
	if err != nil {
		return failure(ErrEngineUnreachable, "the request is invalid")
	}
	status, body, err := readResponse(c.http, request)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		return failure(ErrEngineUnreachable, err.Error())
	}
	if status != http.StatusOK {
		return failure(ErrEngineUnreachable, path+" answered with HTTP "+strconv.Itoa(status))
	}
	if json.Unmarshal(body, out) != nil {
		return fmt.Errorf("the model engine returned an invalid response to %s", path)
	}
	return nil
}

func (c ollamaClient) models(ctx context.Context, path string) ([]ollamaModel, error) {
	var out struct {
		Models []ollamaModel `json:"models"`
	}
	err := c.get(ctx, path, &out)
	return out.Models, err
}

// tag reports a model Ollama lists. It lists a model only once every layer is
// downloaded and verified.
func (c ollamaClient) tag(ctx context.Context, reference string) (digest string, present bool, err error) {
	list, err := c.models(ctx, "/api/tags")
	if err != nil {
		return "", false, err
	}
	for _, m := range list {
		if strings.EqualFold(m.Name, reference) {
			return strings.TrimPrefix(m.Digest, "sha256:"), true, nil
		}
	}
	return "", false, nil
}

func (c ollamaClient) load(ctx context.Context, path string, body any, out any) error {
	call, cancel := context.WithTimeout(ctx, modelLoadTimeout)
	defer cancel()
	request, err := c.request(call, http.MethodPost, path, body)
	if err != nil {
		return failure(ErrLoad, "the request is invalid")
	}
	status, data, err := readResponse(c.http, request)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if call.Err() != nil {
		return failure(ErrLoad, "it did not answer within "+modelLoadTimeout.String())
	}
	if err != nil {
		return failure(ErrEngineUnreachable, err.Error())
	}
	if status != http.StatusOK {
		return engineFailure(ErrLoad, status, data)
	}
	if json.Unmarshal(data, out) != nil {
		return failure(ErrLoad, "the engine returned an invalid response")
	}
	return nil
}

func (c ollamaClient) pull(ctx context.Context, reference string, progress func(Progress)) error {
	call, cancel := context.WithCancel(ctx)
	defer cancel()
	stall := pullStallTimeout
	// Cancelling the request makes the engine stop; it keeps partial files.
	watchdog := time.AfterFunc(stall, cancel)
	defer watchdog.Stop()
	interrupted := func(sentinel error, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if call.Err() != nil {
			return failure(ErrDownload, "no progress for "+stall.String())
		}
		return failure(sentinel, err.Error())
	}
	request, err := c.request(call, http.MethodPost, "/api/pull", ollamaRequest{Model: reference})
	if err != nil {
		return failure(ErrDownload, "the request is invalid")
	}
	response, err := c.http.Do(request)
	if err != nil {
		return interrupted(ErrEngineUnreachable, withoutURL(err))
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		data, _ := io.ReadAll(io.LimitReader(response.Body, pullLineLimit))
		return engineFailure(ErrDownload, response.StatusCode, data)
	}
	layers := map[string]Progress{}
	var last Progress
	report := func(p Progress) {
		if p != last && progress != nil {
			progress(p)
		}
		last = p
	}
	status := ""
	lines := bufio.NewScanner(response.Body)
	lines.Buffer(make([]byte, 0, 4096), pullLineLimit)
	for lines.Scan() {
		if len(bytes.TrimSpace(lines.Bytes())) == 0 {
			continue
		}
		var line struct {
			Status    string `json:"status"`
			Error     string `json:"error"`
			Digest    string `json:"digest"`
			Total     int64  `json:"total"`
			Completed int64  `json:"completed"`
		}
		if json.Unmarshal(lines.Bytes(), &line) != nil {
			return failure(ErrDownload, "the engine sent an invalid progress line")
		}
		if line.Error != "" {
			return classify(ErrDownload, line.Error)
		}
		if line.Status == "success" {
			// The engine never reports small layers as complete.
			report(Progress{CompletedBytes: last.TotalBytes, TotalBytes: last.TotalBytes})
			return nil
		}
		moved := line.Status != status
		status = line.Status
		if line.Digest != "" {
			if line.Total < 0 || line.Total > pullLayerBytes {
				return failure(ErrDownload, "the engine sent an invalid layer size")
			}
			old, known := layers[line.Digest]
			layer := Progress{TotalBytes: max(old.TotalBytes, line.Total)}
			layer.CompletedBytes = min(max(old.CompletedBytes, line.Completed), layer.TotalBytes)
			layers[line.Digest] = layer
			if len(layers) > pullLayerLimit {
				return failure(ErrDownload, "the model has too many layers")
			}
			moved = moved || !known || layer.CompletedBytes > old.CompletedBytes
			var sum Progress
			for _, l := range layers {
				sum.CompletedBytes += l.CompletedBytes
				sum.TotalBytes += l.TotalBytes
			}
			report(sum)
		}
		if moved {
			limit := pullStallTimeout
			if strings.HasPrefix(status, "verifying") || strings.HasPrefix(status, "writing") {
				limit = pullVerifyTimeout
			}
			// A stopped watchdog has already cancelled the request.
			if watchdog.Stop() {
				stall = limit
				watchdog.Reset(limit)
			}
		}
	}
	err = lines.Err()
	if err == nil {
		err = errors.New("the engine ended the download early")
	}
	return interrupted(ErrDownload, err)
}

func engineFailure(fallback error, status int, body []byte) error {
	var out struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(body, &out) != nil || out.Error == "" {
		return failure(fallback, "the engine answered with HTTP "+strconv.Itoa(status))
	}
	return classify(fallback, out.Error)
}

var (
	diskFullText = regexp.MustCompile(`(?i)no space left on device|disk quota exceeded|not enough (disk )?space`)
	// The kernel kills Ollama's runner, not Ollama, when the container's limit is
	// reached, so that arrives as "signal: killed".
	memoryText = regexp.MustCompile(`(?i)out of memory|more system memory|(insufficient|not enough) (system )?memory|cannot allocate memory|(unable|failed) to allocate|signal: killed`)
)

func classify(fallback error, text string) error {
	switch {
	case diskFullText.MatchString(text):
		return failure(ErrDiskFull, text)
	case memoryText.MatchString(text):
		return failure(ErrEngineMemory, text)
	}
	return failure(fallback, text)
}

var (
	// Registry errors can contain signed storage URLs.
	urlQueryText = regexp.MustCompile(`(https?://[^\s"'?]*)\?[^\s"']*`)
	urlUserText  = regexp.MustCompile(`(https?://)[^\s"'/@]+@`)
	bearerText   = regexp.MustCompile(`(?i)(bearer|basic)\s+[^\s"',]+|sk-hakopod-[A-Za-z0-9_-]+`)
)

// failure adds a bounded cause without credentials. The original error is not
// wrapped, so its text cannot reach a log another way.
func failure(sentinel error, cause string) error {
	cause = urlQueryText.ReplaceAllString(cause, "$1")
	cause = urlUserText.ReplaceAllString(cause, "$1")
	cause = bearerText.ReplaceAllString(cause, "[removed]")
	cause = strings.Join(strings.FieldsFunc(cause, func(r rune) bool { return unicode.IsSpace(r) || !unicode.IsPrint(r) }), " ")
	if runes := []rune(cause); len(runes) > causeLimit {
		cause = string(runes[:causeLimit]) + "..."
	}
	return fmt.Errorf("%w: %s", sentinel, cause)
}

// withoutURL drops the placeholder address net/http puts before a cause.
func withoutURL(err error) error {
	var u *url.Error
	if errors.As(err, &u) {
		return u.Err
	}
	return err
}
