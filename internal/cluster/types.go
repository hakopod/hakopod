// Package cluster translates validated application revisions into owned
// Kubernetes resources. It deliberately uses bounded direct API calls instead
// of a cluster-wide informer cache in the combined management process.
package cluster

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"strconv"
	"time"

	"github.com/hakopod/hakopod/internal/database"
	"github.com/hakopod/hakopod/internal/spec"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
)

const (
	managedBy  = "app.kubernetes.io/managed-by"
	ownerKey   = "hakopod.io/application-id"
	serviceKey = "hakopod.io/service"
)

type Options struct {
	// ClickHouseSandbox selects the verified gVisor compatibility profile on
	// self-hosted installations. Hosted database allocations always require it.
	ClickHouseSandbox       bool
	DatabasePolicy          DatabasePolicyResolver
	DatabasePlacementPolicy func(context.Context, string, string) (DatabasePolicy, error)
	// ManagedClusterNodes is trusted enrollment, separate from the default limit.
	ManagedClusterNodes []ManagedClusterNode
	VitessBackup        VitessBackupResolver
	DatabaseBindings    DatabaseBindingResolver
	ModelRuntime        ModelRuntimeResolver
	ServerlessAddress   string

	WorkloadPolicy WorkloadPolicyResolver
	// PlacementPolicy resolves discovery only; workload admission always uses WorkloadPolicy.
	PlacementPolicy PlacementPolicyResolver
	// CloudResourceCeiling is trusted embedding configuration; workload policy still enforces each tenant budget.
	CloudResourceCeiling *spec.Profile
	// OperatorNodeLimit is set only by the trusted embedded operator runtime.
	// Zero preserves the single-node customer policy; supported values are 1 through 3.
	OperatorNodeLimit     int
	ApprovedDomains       func(context.Context, string) (map[string]bool, error)
	ReadinessProbeImage   string
	DeploymentMode        string
	PublicTCPPorts        []int32
	DatabasePublicAddress string
	DatabasePublicDomain  string
	DatabasePublicPorts   []int32
	// ManagedDatabasePublicEndpoints is set only by the trusted Cloud embedding.
	// It does not enable application public TCP.
	ManagedDatabasePublicEndpoints bool
	// ManagedDatabasePublicEndpointsQualified is a source-controlled release
	// gate. Operator configuration cannot enable an unqualified candidate.
	ManagedDatabasePublicEndpointsQualified bool
	// DedicatedPublicTCPNode is operator-only: an isolated BYO cluster with exactly this node.
	DedicatedPublicTCPNode string
	AWSIdentityBindings    []AWSIdentityBinding
	PrivateEgressBindings  []PrivateEgressBinding
	// PrivateEgressSource returns administrator-managed database bindings (JSON).
	PrivateEgressSource func(context.Context) ([]json.RawMessage, error)
	// ContainerDaemonBindings are installation-owned grants to a container
	// daemon reached over the network with mutual TLS.
	ContainerDaemonBindings []ContainerDaemonBinding
	// NodeProfileBindings grant exact services a relaxed pod security profile on one pinned node.
	NodeProfileBindings []NodeProfileBinding
	// RuntimeProfileBindings grant exact services access to installed runtimes.
	RuntimeProfileBindings []RuntimeProfileBinding
	// SessionGuardImage is an operator-owned digest image containing /hakopod-session-guard.
	SessionGuardImage       string
	ManagedActions          *ManagedActionsInstallation
	SupervisorURL           string
	ProxyNamespace          string
	ProxyConfigMap          string
	ProxyRelease            string
	RegistrySecretName      func(context.Context, string, string, string) (string, error)
	RegistryCredentialNames func(context.Context, string, string, string) ([]string, error)
	ExternalSecrets         func(context.Context, string, string, spec.Application) (map[string]map[string][]byte, error)
	VirtualNetworks         func(context.Context, string, string, spec.Application) (map[string]string, error)
	AppDomain               string
	IngressClass            string
	RolloutTimeout          time.Duration
	// TLSIssuer must identify an operator-provisioned cert-manager ClusterIssuer.
	// Empty leaves HTTP explicit; the local development cluster uses this mode.
	TLSIssuer string
	// TLSRedirectDisabled is trusted operator configuration for a private ingress
	// behind a front proxy that enforces HTTPS. Tenant runtimes leave it false.
	TLSRedirectDisabled bool
	PublicPort          int
	PublicHTTPSPort     int
	// PolicySettleTime accounts for asynchronous CNI policy propagation before
	// starting pods. It is a best-effort delay, not a hostile-tenant guarantee.
	PolicySettleTime time.Duration
	// CustomHostnames returns one service's routed tenant hostnames, oldest first.
	CustomHostnames func(context.Context, string, string) ([]string, error)
}

type Client struct {
	managedActionsNetworks managedActionsNetworkCache
	actionsReconcile       func(context.Context, Target) error
	actionsObserve         func(context.Context, Target, string, spec.Service) (ServiceStatus, error)
	// publicTCPAck is injected by unit tests; real clients always inspect HAProxy.
	publicTCPAck func(context.Context, Target, []any, map[string]string) error
	// databasePublicTCPAck is injected by focused endpoint tests. Production
	// always inspects each owned HAProxy worker.
	databasePublicTCPAck func(context.Context, database.Resource, database.PublicEndpoint, []any, map[string]string) error
	// edgeAck is injected by unit tests; real clients inspect every owned worker.
	edgeAck    func(context.Context, EdgePolicy) error
	execConfig *rest.Config
	clusterCA  []byte
	kube       kubernetes.Interface
	dynamic    dynamic.Interface
	options    Options
	http       *http.Client
	// backgroundKube and backgroundDynamic share the cluster connection
	// settings but have their own client-side rate limiter. Background marks
	// the view returned by Background.
	backgroundKube    kubernetes.Interface
	backgroundDynamic dynamic.Interface
	background        bool
}

type Target struct {
	// sessionProxyIP is the ClusterIP of a sandbox session's egress_proxy Service.
	sessionProxyIP      string
	sessionProxyUID     string
	databaseConnections map[string]map[string]DatabaseConnection
	// modelRuntime holds a gateway key. It reaches workloads only through Secrets.
	modelRuntime ModelRuntime
	// gpuRuntimeClass is "nvidia" for a model engine when that RuntimeClass is installed.
	gpuRuntimeClass      string
	serverlessGatewayIPs []string
	// nodeAddresses, clusterDNS and clusterAPI come from resolveNodeNetwork.
	nodeAddresses     []string
	clusterDNS        string
	clusterAPI        string
	sharedVolumeNodes map[string][]string

	privateEgress                                    map[string][]PrivateEgressBinding
	containerDaemon                                  map[string]ContainerDaemonBinding
	policy                                           *WorkloadPolicy
	Project, Environment, ApplicationID, OperationID string
	Revision                                         int64
	Spec                                             spec.Application
	Previous                                         *spec.Application
	SharedNetworks                                   map[string]string
	ResumeServices                                   []string
	secretValues                                     map[string]map[string][]byte
	// BeforeStep revalidates operation authority immediately before each
	// privileged reconciliation stage. A cancelled hook prevents new effects.
	BeforeStep func(context.Context) error
}

func beforeStep(ctx context.Context, t Target) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if t.BeforeStep != nil {
		return t.BeforeStep(ctx)
	}
	return nil
}

type Event struct {
	Type    string `json:"type"`
	Message string `json:"message"`
	Service string `json:"service,omitempty"`
}

type Observation struct {
	Revision   int64                         `json:"revision,omitempty"`
	Status     string                        `json:"status"`
	Services   []ServiceStatus               `json:"services"`
	Attempt    *DeploymentAttemptObservation `json:"attempt,omitempty"`
	ObservedAt time.Time                     `json:"observed_at"`
}

type DeploymentAttemptObservation struct {
	Attempted []string `json:"attempted"`
	Succeeded []string `json:"succeeded"`
	Failed    []string `json:"failed"`
	Blocked   []string `json:"blocked"`
}

type JobRun struct {
	Name       string     `json:"name"`
	Status     string     `json:"status"`
	Revision   int64      `json:"revision"`
	CreatedAt  time.Time  `json:"created_at"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
}

type ServiceStatus struct {
	JobRuns         []JobRun          `json:"job_runs,omitempty"`
	Endpoints       map[string]string `json:"endpoints,omitempty"`
	Name            string            `json:"name"`
	Status          string            `json:"status"`
	Ready           int32             `json:"ready"`
	Desired         int32             `json:"desired"`
	Image           string            `json:"image"`
	Images          []string          `json:"images,omitempty"`
	URL             string            `json:"url,omitempty"`
	InternalAddress string            `json:"internal_address,omitempty"`
	Message         string            `json:"message,omitempty"`
}

type Node struct {
	AllocatableGPU    int64       `json:"allocatable_gpu"`
	ResourceVersion   string      `json:"resource_version"`
	ControlPlane      bool        `json:"control_plane"`
	Metrics           NodeMetrics `json:"metrics"`
	Name              string      `json:"name"`
	Ready             bool        `json:"ready"`
	Unschedulable     bool        `json:"unschedulable"`
	Architecture      string      `json:"architecture"`
	KubeletVersion    string      `json:"kubelet_version"`
	AllocatableCPU    string      `json:"allocatable_cpu"`
	AllocatableMemory string      `json:"allocatable_memory"`
	Pods              int32       `json:"pods"`
}

func (c *Client) restClient() rest.Interface {
	client := c.kube.CoreV1().RESTClient()
	if concrete, ok := client.(*rest.RESTClient); ok && concrete == nil {
		return nil
	}
	return client
}

func New(kubeconfig string, options Options) (*Client, error) {
	return newClient(kubeconfig, nil, options)
}

// NewWithConfig uses a configuration already verified by the trusted host.
func NewWithConfig(config *rest.Config, options Options) (*Client, error) {
	if config == nil {
		return nil, fmt.Errorf("verified Kubernetes configuration is unavailable")
	}
	verified := rest.CopyConfig(config)
	verified.CAData = append([]byte(nil), config.CAData...)
	verified.CertData = append([]byte(nil), config.CertData...)
	verified.KeyData = append([]byte(nil), config.KeyData...)
	return newClient("", verified, options)
}

func newClient(kubeconfig string, verified *rest.Config, options Options) (*Client, error) {
	if err := ValidateServerlessAddress(options.ServerlessAddress); err != nil {
		return nil, err
	}
	if options.ServerlessAddress != "" {
		_, port, _ := net.SplitHostPort(options.ServerlessAddress)
		for _, p := range options.PublicTCPPorts {
			if strconv.Itoa(int(p)) == port {
				return nil, fmt.Errorf("serverless activation gateway port conflicts with a public TCP listener")
			}
		}
	}
	if err := ValidateReadinessProbeImage(options.ReadinessProbeImage); err != nil {
		return nil, err
	}
	mode, err := ParseDeploymentMode(options.DeploymentMode)
	if err != nil {
		return nil, err
	}
	options.DeploymentMode = mode
	if len(options.ManagedClusterNodes) > 0 {
		if mode != DeploymentManagedCloud || options.DedicatedPublicTCPNode != "" {
			return nil, fmt.Errorf("managed cluster enrollment requires managed-cloud mode without dedicated TCP")
		}
		if err := ValidateManagedClusterNodes(options.ManagedClusterNodes); err != nil {
			return nil, err
		}
	}
	if err := ValidateDedicatedPublicTCPNode(mode, options.DedicatedPublicTCPNode); err != nil {
		return nil, err
	}
	if mode == DeploymentManagedCloud && options.DedicatedPublicTCPNode == "" && len(options.PublicTCPPorts) > 0 {
		return nil, fmt.Errorf("managed-cloud installations cannot configure public TCP ports")
	}
	if err := ValidateDatabasePublicEndpointOptions(options); err != nil {
		return nil, err
	}
	if err := ValidateAWSIdentityBindings(options.AWSIdentityBindings); err != nil {
		return nil, err
	}
	options.AWSIdentityBindings = append([]AWSIdentityBinding(nil), options.AWSIdentityBindings...)
	if err := ValidatePrivateEgressBindings(options.PrivateEgressBindings); err != nil {
		return nil, err
	}
	if len(options.PrivateEgressBindings) > 0 && (mode == DeploymentManagedCloud || options.WorkloadPolicy != nil) {
		return nil, fmt.Errorf("private egress bindings require a self-hosted installation")
	}
	options.PrivateEgressBindings = append([]PrivateEgressBinding(nil), options.PrivateEgressBindings...)
	if err := ValidateContainerDaemonBindings(options.ContainerDaemonBindings); err != nil {
		return nil, err
	}
	if err := validateContainerDaemonInstallation(mode, options.DedicatedPublicTCPNode, options.WorkloadPolicy != nil, options.ContainerDaemonBindings); err != nil {
		return nil, err
	}
	options.ContainerDaemonBindings = append([]ContainerDaemonBinding(nil), options.ContainerDaemonBindings...)
	if err := validateSessionGuardImage(options.SessionGuardImage); err != nil {
		return nil, err
	}
	if err := validateRuntimeProfileInstallation(options); err != nil {
		return nil, err
	}
	options.RuntimeProfileBindings = append([]RuntimeProfileBinding(nil), options.RuntimeProfileBindings...)
	if err := validateNodeProfileInstallation(options); err != nil {
		return nil, err
	}
	options.NodeProfileBindings = append([]NodeProfileBinding(nil), options.NodeProfileBindings...)
	if err := ValidateManagedActionsInstallation(options.ManagedActions); err != nil {
		return nil, err
	}
	if options.ManagedActions != nil && (mode == DeploymentManagedCloud || options.WorkloadPolicy != nil) {
		for _, binding := range options.ManagedActions.GitLab {
			if len(binding.Runtime.PrivateDestinations) > 0 {
				return nil, fmt.Errorf("managed actions private destinations require a self-hosted installation")
			}
		}
	}
	options.ManagedActions = cloneManagedActionsInstallation(options.ManagedActions)
	for i := range options.PrivateEgressBindings {
		b := &options.PrivateEgressBindings[i]
		b.Services = append([]string(nil), b.Services...)
		b.CIDRs = append([]string(nil), b.CIDRs...)
		b.Ports = append([]int32(nil), b.Ports...)
	}
	var config *rest.Config
	if verified != nil {
		config = rest.CopyConfig(verified)
	} else if kubeconfig != "" {
		config, err = clientcmd.BuildConfigFromFlags("", kubeconfig)
	} else {
		config, err = rest.InClusterConfig()
	}
	if err != nil {
		return nil, fmt.Errorf("Kubernetes configuration unavailable: %w", err)
	}
	config.QPS, config.Burst = 50, 100
	// Ordinary requests have a transport deadline. Logs and interactive exec
	// use a separate configuration and their own bounded session contexts.
	config.Timeout = 30 * time.Second
	config.UserAgent = "hakopod/0.1"
	kube, err := kubernetes.NewForConfig(config)
	if err != nil {
		return nil, fmt.Errorf("create Kubernetes client: %w", err)
	}
	dynamicClient, err := dynamic.NewForConfig(config)
	if err != nil {
		return nil, fmt.Errorf("create Kubernetes resource client: %w", err)
	}
	// Periodic observation and maintenance get their own limiter, so a busy
	// resync or database health loop cannot queue deploy requests behind it.
	backgroundConfig := rest.CopyConfig(config)
	backgroundConfig.QPS, backgroundConfig.Burst = 30, 60
	backgroundKube, err := kubernetes.NewForConfig(backgroundConfig)
	if err != nil {
		return nil, fmt.Errorf("create Kubernetes background client: %w", err)
	}
	backgroundDynamic, err := dynamic.NewForConfig(backgroundConfig)
	if err != nil {
		return nil, fmt.Errorf("create Kubernetes background resource client: %w", err)
	}
	if options.RolloutTimeout <= 0 {
		options.RolloutTimeout = 180 * time.Second
	}
	if options.RolloutTimeout > 15*time.Minute {
		options.RolloutTimeout = 15 * time.Minute
	}
	if options.IngressClass == "" {
		options.IngressClass = "haproxy"
	}
	if options.PolicySettleTime <= 0 {
		options.PolicySettleTime = 2 * time.Second
	}
	if options.PolicySettleTime > 10*time.Second {
		options.PolicySettleTime = 10 * time.Second
	}
	client := &http.Client{Transport: registryTransport(), Timeout: 30 * time.Second, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) >= 5 || req.URL.Scheme != "https" || req.URL.User != nil {
			return fmt.Errorf("unsupported registry redirect")
		}
		if len(via) > 0 && req.URL.Host != via[0].URL.Host {
			req.Header.Del("Authorization")
		}
		return nil
	}}
	ca := config.CAData
	if len(ca) == 0 && config.CAFile != "" {
		ca, err = os.ReadFile(config.CAFile)
		if err != nil {
			return nil, fmt.Errorf("read Kubernetes CA certificate: %w", err)
		}
	}
	execConfig := rest.CopyConfig(config)
	execConfig.Timeout = 0 // Interactive exec is bounded by its session context.
	return &Client{kube: kube, dynamic: dynamicClient, options: options, http: client, clusterCA: ca, execConfig: execConfig, backgroundKube: backgroundKube, backgroundDynamic: backgroundDynamic}, nil
}

// Background returns a view of c for periodic observation and maintenance.
// It has the same configuration but sends Kubernetes requests through a
// separate client-side rate limiter, so background load cannot starve deploys.
// Settings are copied when it is called; take a new view rather than keeping
// one across reconfiguration. Without a background client it returns c.
func (c *Client) Background() *Client {
	if c == nil || c.background || c.backgroundKube == nil {
		return c
	}
	return &Client{
		actionsReconcile:     c.actionsReconcile,
		actionsObserve:       c.actionsObserve,
		publicTCPAck:         c.publicTCPAck,
		databasePublicTCPAck: c.databasePublicTCPAck,
		edgeAck:              c.edgeAck,
		execConfig:           c.execConfig,
		clusterCA:            c.clusterCA,
		kube:                 c.backgroundKube,
		dynamic:              c.backgroundDynamic,
		options:              c.options,
		http:                 c.http,
		background:           true,
	}
}

type backgroundContext struct{}

// ForContext returns the background view when ctx comes from background work.
// Resolvers called back from cluster code use it to stay on the same limiter.
func (c *Client) ForContext(ctx context.Context) *Client {
	if ctx.Value(backgroundContext{}) != nil {
		return c.Background()
	}
	return c
}

// Namespace is independent of display names, so application renames cannot
// move workloads or collide with a different project's application.
func Namespace(applicationID string) string {
	return "hp-" + ownerID(applicationID)
}

func ownerID(applicationID string) string {
	hash := sha256.Sum256([]byte(applicationID))
	return fmt.Sprintf("%x", hash[:16])
}
