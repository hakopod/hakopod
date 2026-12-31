// Package models owns the model catalog, the fit check, the inference engine
// and the gateway configuration. It performs no authorization and stores
// nothing: internal/store persists its types and internal/api reconciles them.
package models

import (
	"context"
	"net"
	"time"

	"github.com/hakopod/hakopod/internal/spec"
	"k8s.io/apimachinery/pkg/api/resource"
)

// Status is derived from probes of the running engine and gateway, except for
// the states a user requested (stopping, stopped, deleting, deleted).
type Status string

const (
	StatusDeploying   Status = "deploying"   // the engine's application deployment is in progress
	StatusDownloading Status = "downloading" // weights are being pulled; see Progress
	StatusLoading     Status = "loading"     // weights are on disk and a load request is in progress
	StatusPublishing  Status = "publishing"  // the model answers; the gateway route is being applied
	StatusReady       Status = "ready"
	StatusError       Status = "error"
	StatusStopping    Status = "stopping"
	StatusStopped     Status = "stopped" // engine removed, weights kept
	StatusDeleting    Status = "deleting"
	StatusDeleted     Status = "deleted"
)

// ErrorCode identifies a failure. Explain turns it into a cause and next step.
type ErrorCode string

const (
	ErrDeployFailed     ErrorCode = "deploy_failed"
	ErrDownloadFailed   ErrorCode = "download_failed"
	ErrUpstreamChanged  ErrorCode = "upstream_changed"
	ErrDiskLow          ErrorCode = "disk_low"
	ErrOutOfMemory      ErrorCode = "out_of_memory"
	ErrEngineCrashed    ErrorCode = "engine_crashed"
	ErrGPUNotUsed       ErrorCode = "gpu_not_used"
	ErrLoadFailed       ErrorCode = "load_failed"
	ErrGatewayUnhealthy ErrorCode = "gateway_unavailable"
	ErrAccessDenied     ErrorCode = "access_denied"
)

const (
	EngineOllama   = "ollama"
	EngineService  = "engine" // service name inside a model application
	EnginePort     = 11434
	GatewayService = "gateway" // service name inside the gateway application
	GatewayPort    = 4000
	// GatewayProject and GatewayEnvironment hold the installation's one gateway
	// application, apart from every user project.
	GatewayProject     = "model-gateway"
	GatewayEnvironment = "production"
	GatewayApplication = "model-gateway"

	AcceleratorCPU  = "cpu"
	AcceleratorGPU  = "gpu"
	AcceleratorAuto = "auto" // requests only; plans and records hold cpu or gpu
)

// Request is everything a user chooses. Every value is checked against the
// catalog or an allowlist before it reaches a workload.
type Request struct {
	Project     string `json:"project"`
	Environment string `json:"environment"`
	Name        string `json:"name"`
	CatalogID   string `json:"catalog_id"`
	Quant       string `json:"quant"`
	// Revision and Commit are only for a model from Hugging Face: the branch or
	// tag to look at, and the commit a reviewed plan showed.
	Revision    string `json:"revision,omitempty"`
	Commit      string `json:"commit,omitempty"`
	Context     int64  `json:"context,omitempty"`     // 0 selects the catalog default
	Accelerator string `json:"accelerator,omitempty"` // auto when empty
	Node        string `json:"node,omitempty"`        // chosen by the fit check when empty
	// ParallelRequests is how many requests the engine answers at once. For a new
	// model, 0 lets the fit check choose; for a deployed one it keeps the number.
	ParallelRequests int64 `json:"parallel_requests,omitempty"`
}

// Selection is a Request resolved against the catalog and the fit check.
type Selection struct {
	CatalogID string `json:"catalog_id"`
	Quant     string `json:"quant"`
	Reference string `json:"reference"` // Ollama reference from the catalog
	Digest    string `json:"digest"`    // sha256 of the approved registry manifest, hex
	// DownloadBytes belongs to Digest, which can be newer than the catalog's.
	DownloadBytes int64  `json:"download_bytes,omitempty"`
	Kind          string `json:"kind"` // chat or embedding
	Context       int64  `json:"context"`
	// ParallelRequests is 0 for a model saved before it existed; see Parallel.
	ParallelRequests int64  `json:"parallel_requests,omitempty"`
	Accelerator      string `json:"accelerator"`
	Node             string `json:"node"`
	VolumeGiB        int64  `json:"volume_gib"`
	MemoryMiB        int64  `json:"memory_mib"` // system memory request and limit
	CPURequest       string `json:"cpu_request"`
	CPULimit         string `json:"cpu_limit"`
	// HuggingFace is set for a model from Hugging Face. Digest then identifies its
	// files instead of a registry manifest.
	HuggingFace *HuggingFace `json:"hugging_face,omitempty"`
}

// Parallel is how many requests the engine answers at once.
func (s Selection) Parallel() int64 { return max(1, s.ParallelRequests) }

// Reservation is what a running model was promised on its server, whether or
// not its engine uses it yet.
type Reservation struct {
	ApplicationID string
	Node          string
	MemoryBytes   int64
	CPUMillis     int64
	GPUs          int64
}

func (s Selection) Reservation(applicationID string) Reservation {
	r := Reservation{ApplicationID: applicationID, Node: s.Node, MemoryBytes: s.MemoryMiB << 20}
	if cpu, err := resource.ParseQuantity(s.CPURequest); err == nil {
		r.CPUMillis = cpu.MilliValue()
	}
	if s.Accelerator == AcceleratorGPU {
		r.GPUs = 1
	}
	return r
}

type Progress struct {
	CompletedBytes int64 `json:"completed_bytes"`
	TotalBytes     int64 `json:"total_bytes"`
}

// Dial opens a TCP connection to the engine's port inside its pod.
type Dial func(ctx context.Context) (net.Conn, error)

// Observation is what the engine reported on one probe.
type Observation struct {
	Reachable  bool      `json:"reachable"`
	Present    bool      `json:"present"` // weights are complete on disk
	Digest     string    `json:"digest,omitempty"`
	Loaded     bool      `json:"loaded"`
	SizeBytes  int64     `json:"size_bytes,omitempty"`
	VRAMBytes  int64     `json:"vram_bytes,omitempty"`
	ObservedAt time.Time `json:"observed_at"`
}

// Engine is the only seam between Hakopod and an inference server. vLLM can be
// added by implementing it; routes, API and UI do not change.
type Engine interface {
	// Service renders the workload for one model.
	Service(Selection) spec.Service
	// Served is the model name the engine answers to once Load has run.
	Served(Selection) string
	// Pull downloads weights and reports progress. It resumes earlier partial
	// downloads and returns nil at once when the weights are already present.
	Pull(ctx context.Context, dial Dial, s Selection, progress func(Progress)) error
	// Load makes the engine answer one minimal request and keeps the model loaded.
	Load(ctx context.Context, dial Dial, s Selection) error
	Observe(ctx context.Context, dial Dial, s Selection) (Observation, error)
}

// Route is one published model behind the gateway.
type Route struct {
	Name  string // model name clients send
	Host  string // engine Service DNS name
	Port  int
	Model string // model name the engine expects
}

// GatewayKey holds only a hash; the gateway never receives a key value.
type GatewayKey struct {
	ID                string
	Hash              string   // hex SHA-256 of the full key
	Models            []string // allowed route names; empty denies every model
	RequestsPerMinute int64    // 0 means no limit
}

// Model is one saved model deployment.
type Model struct {
	ID            string    `json:"id"`
	Project       string    `json:"project"`
	Environment   string    `json:"environment"`
	Name          string    `json:"name"` // also the gateway route, unique in the installation
	ApplicationID string    `json:"application_id"`
	Application   string    `json:"application"` // name of the model application
	Engine        string    `json:"engine"`
	Selection     Selection `json:"selection"`
	Desired       string    `json:"desired"` // running, stopped or deleted
	Revision      int64     `json:"revision"`
	Status        Status    `json:"status"`
	ErrorCode     ErrorCode `json:"error_code,omitempty"`
	Message       string    `json:"message,omitempty"`   // plain cause
	NextStep      string    `json:"next_step,omitempty"` // what the user can do
	// UpstreamDigest is what the registry has now, after upstream_changed.
	UpstreamDigest string     `json:"upstream_digest,omitempty"`
	Progress       Progress   `json:"progress"`
	WeightsCached  bool       `json:"weights_cached"`
	Published      bool       `json:"published"` // the gateway should route this model
	Attempts       int        `json:"attempts"`
	NextAttemptAt  *time.Time `json:"next_attempt_at,omitempty"`
	ObservedAt     *time.Time `json:"observed_at,omitempty"`
	CreatedAt      time.Time  `json:"created_at"`
	UpdatedAt      time.Time  `json:"updated_at"`
}

// Gateway is the installation's single gateway record.
type Gateway struct {
	ApplicationID string     `json:"application_id,omitempty"`
	Public        bool       `json:"public"`
	Status        string     `json:"status"` // absent, deploying, ready or error
	Message       string     `json:"message,omitempty"`
	ConfigDigest  string     `json:"-"` // digest of the configuration serving traffic
	ObservedAt    *time.Time `json:"observed_at,omitempty"`
}

// Key is one gateway credential. An application key is stored sealed so it can
// be injected again. An access key is stored only as a hash and shown once.
type Key struct {
	ID                string    `json:"id"`
	Kind              string    `json:"kind"` // application or access
	Name              string    `json:"name"`
	ApplicationID     string    `json:"application_id,omitempty"`
	ModelID           string    `json:"model_id,omitempty"` // access keys only
	Models            []string  `json:"models"`
	RequestsPerMinute int64     `json:"requests_per_minute"`
	Hash              string    `json:"-"`
	Sealed            []byte    `json:"-"`
	CreatedAt         time.Time `json:"created_at"`
}

// Effect is one line of "what will change" beyond the application diff.
type Effect struct {
	Kind   string `json:"kind"`   // workload, volume, gateway, route, domain, key, environment
	Action string `json:"action"` // create, update, keep, delete
	Name   string `json:"name"`
	Detail string `json:"detail"`
}
