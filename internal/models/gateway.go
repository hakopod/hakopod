package models

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/hakopod/hakopod/internal/spec"
)

const (
	gatewayImage      = "cr.agentgateway.dev/agentgateway:v1.8.1@sha256:d6298255637ec9712b02287d7eb097dc419dd2093b0946567714b51838b9b695"
	gatewayFile       = "config"
	gatewayConfigPath = "/etc/hakopod/gateway.json"
	// gatewayConfigLimit is what spec.Normalize accepts for one inline file.
	gatewayConfigLimit = 64 << 10
	// GatewayBudget is what keys and routes may take together. New ones are
	// refused above it, so a removal always finds a configuration that renders.
	// Access keys may take at most half, so that they cannot use up the room that
	// connected applications need.
	GatewayBudget       = 60 << 10
	GatewayAccessBudget = GatewayBudget / 2
	// A project that uses more than a quarter of a budget can grow only while the
	// last quarter stays free. That quarter is for the projects that use less.
	// They share it, so it can run out when several of them grow.
	gatewayShares            = 4
	maxRequestsPerMinute     = 100000
	gatewayStrict            = "strict"
	gatewayStreamTimeoutSecs = 3600 // the most a service may ask for
	// Replacing the gateway cuts replies that take longer than this. It is also
	// how long a deleted key can keep using a connection that is already open.
	gatewayDrainSeconds = 120
)

var (
	routeName = regexp.MustCompile(`^[a-z]([a-z0-9-]{0,38}[a-z0-9])?$`)
	keyHash   = regexp.MustCompile(`^[0-9a-f]{64}$`)
	// clusterHost is a Kubernetes Service name; cluster.ModelServiceHost makes them.
	clusterHost = regexp.MustCompile(`^[a-z]([a-z0-9-]{0,61}[a-z0-9])?\.[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.svc\.cluster\.local$`)
)

// agentgateway's configuration, limited to what Hakopod sets.
type gatewayDocument struct {
	Config   gatewayListeners `json:"config"`
	LLM      gatewayLLM       `json:"llm"`
	Policies []gatewayPolicy  `json:"policies,omitempty"`
}

type gatewayListeners struct {
	AdminAddr     string `json:"adminAddr"`
	StatsAddr     string `json:"statsAddr"`
	ReadinessAddr string `json:"readinessAddr"`
	// Every key or route change replaces the gateway, so let open replies finish.
	ConnectionTerminationDeadline string `json:"connectionTerminationDeadline"`
}

type gatewayLLM struct {
	Port     int `json:"port"`
	Policies struct {
		APIKey gatewayAPIKey `json:"apiKey"`
	} `json:"policies"`
	Models []gatewayModel `json:"models"`
}

type gatewayAPIKey struct {
	Mode string            `json:"mode"`
	Keys []gatewayKeyEntry `json:"keys"`
}

type gatewayKeyEntry struct {
	KeyHash  string             `json:"keyHash"`
	Metadata gatewayKeyMetadata `json:"metadata"`
	// Leaving allowedModels out would allow every model.
	AllowedModels []string `json:"allowedModels"`
}

type gatewayKeyMetadata struct {
	ID  string `json:"id"`
	RPM int64  `json:"rpm"`
}

type gatewayModel struct {
	Name     string             `json:"name"`
	Provider string             `json:"provider"`
	Params   gatewayModelParams `json:"params"`
}

type gatewayModelParams struct {
	Model   string `json:"model"`
	BaseURL string `json:"baseUrl"`
	APIKey  string `json:"apiKey"`
}

type gatewayPolicy struct {
	Name struct {
		Name      string `json:"name"`
		Namespace string `json:"namespace"`
	} `json:"name"`
	Target struct {
		Gateway struct {
			GatewayName      string `json:"gatewayName"`
			GatewayNamespace string `json:"gatewayNamespace"`
			ListenerName     string `json:"listenerName"`
		} `json:"gateway"`
	} `json:"target"`
	Phase  string `json:"phase"`
	Policy struct {
		LocalRateLimit struct {
			Conditional []gatewayRateLimit `json:"conditional"`
		} `json:"localRateLimit"`
	} `json:"policy"`
}

type gatewayRateLimit struct {
	Condition     string `json:"condition"`
	Type          string `json:"type"`
	MaxTokens     int64  `json:"maxTokens"`
	TokensPerFill int64  `json:"tokensPerFill"`
	FillInterval  string `json:"fillInterval"`
	Key           string `json:"key"`
}

// GatewayConfig renders agentgateway's complete configuration. Output is
// deterministic for the same routes and keys in any order. A key keeps only
// the allowed models that are routed now.
func GatewayConfig(routes []Route, keys []GatewayKey) ([]byte, error) {
	config, err := gatewayJSON(routes, keys)
	if err == nil && len(config) > gatewayConfigLimit {
		return nil, fmt.Errorf("the gateway configuration for %d models and %d keys is %d bytes, and the limit is %d; delete unused access keys or models", len(routes), len(keys), len(config), gatewayConfigLimit)
	}
	return config, err
}

// longestHost makes GatewaySize independent of application IDs.
var longestHost = EngineService + "." + strings.Repeat("a", 63) + ".svc.cluster.local"

// GatewaySize is how large the configuration gets once every named model is
// routed, and how much of that belongs to access keys.
func GatewaySize(names []string, applications, access []GatewayKey) (total, accessKeys int, err error) {
	routes := make([]Route, len(names))
	for i, name := range names {
		routes[i] = Route{Name: name, Host: longestHost, Port: EnginePort, Model: servedModel}
	}
	without, err := gatewayJSON(routes, applications)
	if err != nil {
		return 0, 0, err
	}
	all, err := gatewayJSON(routes, slices.Concat(applications, access))
	return len(all), len(all) - len(without), err
}

// GatewayShareExceeded reports whether a project that adds something has to
// leave the rest of a budget to others. used is the whole size and others the
// size without the project.
func GatewayShareExceeded(used, others, budget int) bool {
	share := budget / gatewayShares
	return used-others > share && used > budget-share
}

func gatewayJSON(routes []Route, keys []GatewayKey) ([]byte, error) {
	doc := gatewayDocument{Config: gatewayListeners{
		AdminAddr: "127.0.0.1:15000", StatsAddr: "0.0.0.0:15020", ReadinessAddr: "0.0.0.0:15021",
		ConnectionTerminationDeadline: strconv.Itoa(gatewayDrainSeconds) + "s",
	}}
	doc.LLM.Port = GatewayPort
	doc.LLM.Models = make([]gatewayModel, 0, len(routes))
	doc.LLM.Policies.APIKey = gatewayAPIKey{Mode: gatewayStrict, Keys: make([]gatewayKeyEntry, 0, len(keys))}

	published := make(map[string]bool, len(routes))
	for _, r := range routes {
		if !routeName.MatchString(r.Name) {
			return nil, fmt.Errorf("model route %q: use 1-40 lowercase letters, digits or hyphens, beginning with a letter and ending with a letter or digit", r.Name)
		}
		if published[r.Name] {
			return nil, fmt.Errorf("model route %s is listed twice", r.Name)
		}
		if !clusterHost.MatchString(r.Host) || r.Port < 1 || r.Port > 65535 {
			return nil, fmt.Errorf("model route %s: the engine address must be a cluster service name and a port", r.Name)
		}
		if !modelReference.MatchString(r.Model) {
			return nil, fmt.Errorf("model route %s: the engine model reference is invalid", r.Name)
		}
		published[r.Name] = true
		doc.LLM.Models = append(doc.LLM.Models, gatewayModel{Name: r.Name, Provider: "openAI", Params: gatewayModelParams{
			Model: r.Model, BaseURL: "http://" + r.Host + ":" + strconv.Itoa(r.Port) + "/v1", APIKey: "unused",
		}})
	}
	slices.SortFunc(doc.LLM.Models, func(a, b gatewayModel) int { return strings.Compare(a.Name, b.Name) })

	ids, hashes := make(map[string]bool, len(keys)), make(map[string]bool, len(keys))
	var limits []int64
	for _, k := range keys {
		if !hexID.MatchString(k.ID) {
			return nil, errors.New("a model key has an invalid ID")
		}
		if !keyHash.MatchString(k.Hash) {
			return nil, fmt.Errorf("model key %s: the stored hash is invalid", k.ID)
		}
		if ids[k.ID] || hashes[k.Hash] {
			return nil, fmt.Errorf("model key %s is listed twice", k.ID)
		}
		if k.RequestsPerMinute < 0 || k.RequestsPerMinute > maxRequestsPerMinute {
			return nil, fmt.Errorf("model key %s: requests per minute must be 0-%d, where 0 means no limit", k.ID, maxRequestsPerMinute)
		}
		ids[k.ID], hashes[k.Hash] = true, true
		allowed := []string{}
		for _, name := range k.Models {
			if published[name] {
				allowed = append(allowed, name)
			}
		}
		slices.Sort(allowed)
		doc.LLM.Policies.APIKey.Keys = append(doc.LLM.Policies.APIKey.Keys, gatewayKeyEntry{
			KeyHash: "sha256:" + k.Hash, Metadata: gatewayKeyMetadata{ID: k.ID, RPM: k.RequestsPerMinute}, AllowedModels: slices.Compact(allowed),
		})
		if k.RequestsPerMinute > 0 {
			limits = append(limits, k.RequestsPerMinute)
		}
	}
	slices.SortFunc(doc.LLM.Policies.APIKey.Keys, func(a, b gatewayKeyEntry) int { return strings.Compare(a.Metadata.ID, b.Metadata.ID) })
	slices.Sort(limits)
	if limits = slices.Compact(limits); len(limits) > 0 {
		doc.Policies = []gatewayPolicy{gatewayRateLimits(limits)}
	}

	return json.Marshal(doc)
}

// gatewayRateLimits counts requests per key. agentgateway takes a fixed number
// per entry, so each distinct limit is its own condition. The policy belongs in
// the route phase: in the gateway phase agentgateway silently ignores it.
func gatewayRateLimits(limits []int64) gatewayPolicy {
	var p gatewayPolicy
	p.Name.Name, p.Name.Namespace = "key-rate-limits", "default"
	p.Target.Gateway.GatewayName, p.Target.Gateway.GatewayNamespace, p.Target.Gateway.ListenerName = "default", "default", "llm"
	p.Phase = "route"
	for _, rpm := range limits {
		p.Policy.LocalRateLimit.Conditional = append(p.Policy.LocalRateLimit.Conditional, gatewayRateLimit{
			Condition: "apiKey.rpm == " + strconv.FormatInt(rpm, 10), Type: "requests",
			MaxTokens: rpm, TokensPerFill: rpm, FillInterval: "60s", Key: "apiKey.id",
		})
	}
	return p
}

// GatewayApplicationSpec is the gateway's whole application. hostname is used
// only when public is true.
func GatewayApplicationSpec(config []byte, public bool, hostname string) (spec.Application, error) {
	var doc gatewayDocument
	if json.Unmarshal(config, &doc) != nil || doc.LLM.Policies.APIKey.Mode != gatewayStrict {
		return spec.Application{}, errors.New("the gateway configuration must require a key for every request")
	}
	content := string(config)
	service := spec.Service{
		Image: gatewayImage, Port: GatewayPort, Args: []string{"-f", gatewayConfigPath},
		Files: map[string]spec.File{gatewayFile: {MountPath: gatewayConfigPath, Content: &content}},
		// Port 4000 answers 401 without a key, so an HTTP check there cannot pass.
		Readiness: &spec.Readiness{Protocol: "tcp", Port: GatewayPort},
		RunAsUser: 10001, RunAsGroup: 10001, FSGroup: 10001, ReadOnlyRootFilesystem: true,
		TerminationGraceSeconds: gatewayDrainSeconds + 10,
		Networks:                []string{"default"},
		Resources:               &spec.Resources{CPURequest: "50m", CPULimit: "1", MemoryRequest: "64Mi", MemoryLimit: "256Mi"},
	}
	app := spec.Application{SchemaVersion: 1, Name: GatewayApplication, Networks: map[string]spec.Network{"default": {Internal: true}}}
	if public {
		if !spec.ValidHostname(hostname) {
			return spec.Application{}, errors.New("the public model endpoint needs a valid hostname; set the installation's application domain first")
		}
		service.Public = true
		service.PublicPaths = []string{"/v1/chat/completions", "/v1/completions", "/v1/embeddings", "/v1/models"}
		service.IngressTimeoutSeconds = gatewayStreamTimeoutSecs
		app.Domains = map[string]string{hostname: GatewayService}
	}
	app.Services = map[string]spec.Service{GatewayService: service}
	return spec.Normalize(app)
}

// GatewayConfigOf returns the configuration inside a gateway application spec.
func GatewayConfigOf(app spec.Application) ([]byte, bool) {
	file, ok := app.Services[GatewayService].Files[gatewayFile]
	if !ok || file.Content == nil || file.MountPath != gatewayConfigPath {
		return nil, false
	}
	return []byte(*file.Content), true
}

// ConfigDigest identifies a configuration.
func ConfigDigest(config []byte) string {
	sum := sha256.Sum256(config)
	return hex.EncodeToString(sum[:])
}
