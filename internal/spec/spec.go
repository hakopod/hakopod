// Package spec defines the one versioned application format used by every client.
package spec

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"reflect"
	"regexp"
	"sort"
	"strings"

	"github.com/pelletier/go-toml/v2"
)

const MaxBytes = 256 << 10

type Application struct {
	InjectEnv     bool                   `json:"inject_env,omitempty" toml:"inject_env,omitempty"`
	Secrets       map[string]SecretRef   `json:"secrets,omitempty" toml:"secrets,omitempty"`
	Env           map[string]string      `json:"env,omitempty" toml:"env,omitempty"`
	Recovery      *RecoveryPolicy        `json:"recovery,omitempty" toml:"recovery"`
	SchemaVersion int                    `json:"schema_version" toml:"schema_version"`
	Name          string                 `json:"name" toml:"name"`
	Services      map[string]Service     `json:"services" toml:"services"`
	Networks      map[string]Network     `json:"networks,omitempty" toml:"networks"`
	Volumes       map[string]NamedVolume `json:"volumes,omitempty" toml:"volumes"`
	Domains       map[string]string      `json:"domains,omitempty" toml:"domains"`
}

type Service struct {
	Session                 *SandboxSession         `json:"session,omitempty" toml:"session"`
	Actions                 *Actions                `json:"actions,omitempty" toml:"actions"`
	Serverless              *Serverless             `json:"serverless,omitempty" toml:"serverless,omitempty"`
	NodeName                string                  `json:"node_name,omitempty" toml:"node_name,omitempty"`
	Resources               *Resources              `json:"resources,omitempty" toml:"resources,omitempty"`
	Suspended               bool                    `json:"suspended,omitempty" toml:"suspended,omitempty"`
	Job                     *Job                    `json:"job,omitempty" toml:"job"`
	Files                   map[string]File         `json:"files,omitempty" toml:"files"`
	Bindings                map[string]Binding      `json:"bindings,omitempty" toml:"bindings"`
	DatabaseClientProfiles  map[string]string       `json:"database_client_profiles,omitempty" toml:"database_client_profiles"`
	HTTP                    map[string]HTTPEndpoint `json:"http,omitempty" toml:"http"`
	Architecture            string                  `json:"architecture,omitempty" toml:"architecture"`
	Volume                  *Volume                 `json:"volume,omitempty" toml:"volume"`
	GPU                     *GPU                    `json:"gpu,omitempty" toml:"gpu"`
	RunAsUser               int64                   `json:"run_as_user,omitempty" toml:"run_as_user"`
	RunAsGroup              int64                   `json:"run_as_group,omitempty" toml:"run_as_group"`
	FSGroup                 int64                   `json:"fs_group,omitempty" toml:"fs_group"`
	ReadOnlyRootFilesystem  bool                    `json:"read_only_root_filesystem,omitempty" toml:"read_only_root_filesystem"`
	WorkingDir              string                  `json:"working_dir,omitempty" toml:"working_dir"`
	TerminationGraceSeconds int64                   `json:"termination_grace_seconds,omitempty" toml:"termination_grace_seconds"`
	CertificateMounts       []CertificateMount      `json:"certificate_mounts,omitempty" toml:"certificate_mounts"`
	Mounts                  []Mount                 `json:"mounts,omitempty" toml:"mounts"`
	TemporaryMounts         []TemporaryMount        `json:"temporary_mounts,omitempty" toml:"temporary_mounts"`
	Image                   string                  `json:"image" toml:"image"`
	Port                    int32                   `json:"port,omitempty" toml:"port"`
	PublicTCP               []PublicTCPListener     `json:"public_tcp,omitempty" toml:"public_tcp"`
	Ports                   []Port                  `json:"ports,omitempty" toml:"ports"`
	NetworkAccess           *NetworkAccess          `json:"network_access,omitempty" toml:"network_access"`
	Public                  bool                    `json:"public" toml:"public"`
	PublicPaths             []string                `json:"public_paths,omitempty" toml:"public_paths"`
	Size                    string                  `json:"size" toml:"size"`
	Replicas                int32                   `json:"replicas" toml:"replicas"`
	UpdateStrategy          string                  `json:"update_strategy,omitempty" toml:"update_strategy"`
	Readiness               *Readiness              `json:"readiness,omitempty" toml:"readiness"`
	Healthcheck             string                  `json:"healthcheck,omitempty" toml:"healthcheck"`
	StartupTimeoutSeconds   int32                   `json:"startup_timeout_seconds,omitempty" toml:"startup_timeout_seconds,omitempty"`
	Env                     map[string]string       `json:"env,omitempty" toml:"env"`
	Command                 []string                `json:"command,omitempty" toml:"command"`
	Args                    []string                `json:"args,omitempty" toml:"args"`
	DependsOn               []string                `json:"depends_on,omitempty" toml:"depends_on"`
	Networks                []string                `json:"networks" toml:"networks"`
	PrivateEgress           []string                `json:"private_egress,omitempty" toml:"private_egress,omitempty"`
	Secrets                 map[string]SecretRef    `json:"secrets,omitempty" toml:"secrets"`
	Autoscaling             *Autoscaling            `json:"autoscaling,omitempty" toml:"autoscaling"`
	RestartNonce            string                  `json:"restart_nonce,omitempty" toml:"restart_nonce"`
	RegistryCredential      string                  `json:"registry_credential,omitempty" toml:"registry_credential"`
	AWSIdentity             string                  `json:"aws_identity,omitempty" toml:"aws_identity"`
	ContainerDaemon         string                  `json:"container_daemon,omitempty" toml:"container_daemon"`
	RuntimeProfile          string                  `json:"runtime_profile,omitempty" toml:"runtime_profile,omitempty"`
	NodeProfile             string                  `json:"node_profile,omitempty" toml:"node_profile,omitempty"`
	Sidecars                []Sidecar               `json:"sidecars,omitempty" toml:"sidecars"`
	TLS                     *TLSConfig              `json:"tls,omitempty" toml:"tls"`
	// BackendHTTP2 makes the ingress speak HTTP/2 to this service, which gRPC needs.
	BackendHTTP2 bool `json:"backend_http2,omitempty" toml:"backend_http2,omitempty"`
	// IngressTimeoutSeconds lets one response take longer than the installation's
	// ingress server timeout (30 seconds by default), for streaming and slow APIs.
	IngressTimeoutSeconds int32 `json:"ingress_timeout_seconds,omitempty" toml:"ingress_timeout_seconds,omitempty"`
	// CustomHostnames lets a multi-tenant app attach its customers' domains at
	// runtime through the API. See docs/custom-hostnames.md.
	CustomHostnames *CustomHostnames `json:"custom_hostnames,omitempty" toml:"custom_hostnames,omitempty"`
	// Kubernetes holds strategic-merge patches applied to the objects Hakopod
	// generates for this service. See docs/kubernetes-patches.md.
	Kubernetes *KubernetesPatches `json:"kubernetes,omitempty" toml:"kubernetes,omitempty"`
}

type Network struct {
	Internal       bool   `json:"internal" toml:"internal"`
	VirtualNetwork string `json:"virtual_network,omitempty" toml:"virtual_network"`
	Segment        string `json:"segment,omitempty" toml:"segment"`
}

type Autoscaling struct {
	MinReplicas int32 `json:"min_replicas" toml:"min_replicas"`
	MaxReplicas int32 `json:"max_replicas" toml:"max_replicas"`
	TargetCPU   int32 `json:"target_cpu" toml:"target_cpu"`
}

type Change struct {
	Service   string `json:"service"`
	Field     string `json:"field"`
	Before    any    `json:"before"`
	After     any    `json:"after"`
	Sensitive bool   `json:"sensitive"`
}

// Profile supplies centrally defined defaults for a service resource budget.
type Profile struct {
	CPURequest, CPULimit, MemoryRequest, MemoryLimit string
}

var Profiles = map[string]Profile{
	"small":   {"120m", "600m", "154Mi", "308Mi"},
	"medium":  {"300m", "1200m", "308Mi", "615Mi"},
	"large":   {"600m", "2400m", "615Mi", "1229Mi"},
	"compute": {"1200m", "4800m", "2458Mi", "4916Mi"},
	"gpu":     {"2", "8", "8Gi", "16Gi"},
}

var namePattern = regexp.MustCompile(`^[a-z][a-z0-9-]{0,38}[a-z0-9]$|^[a-z]$`)
var envPattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
var digestPattern = regexp.MustCompile(`^sha256:[a-f0-9]{64}$`)

func Parse(data []byte) (Application, error) {
	if len(data) > MaxBytes {
		return Application{}, fmt.Errorf("application TOML exceeds %d bytes", MaxBytes)
	}
	var app Application
	decoder := toml.NewDecoder(bytes.NewReader(data)).DisallowUnknownFields()
	if err := decoder.Decode(&app); err != nil {
		// Decoder diagnostics may contain source values. Return field locations,
		// never its contextual String or an unfiltered parser message.
		var strict *toml.StrictMissingError
		if errors.As(err, &strict) {
			fields := make([]string, 0, len(strict.Errors))
			for i, item := range strict.Errors {
				if i >= 16 {
					break
				}
				line, column := item.Position()
				fields = append(fields, fmt.Sprintf("%s (line %d, column %d)", strings.Join(item.Key(), "."), line, column))
			}
			return Application{}, fmt.Errorf("unknown TOML fields: %s", strings.Join(fields, ", "))
		}
		var decode *toml.DecodeError
		if errors.As(err, &decode) {
			line, column := decode.Position()
			return Application{}, fmt.Errorf("invalid TOML syntax or field type at line %d, column %d (%s)", line, column, strings.Join(decode.Key(), "."))
		}
		return Application{}, errors.New("invalid TOML syntax or field type")
	}
	// The typed TOML decoder leaves an explicit empty table as a nil map.
	// Preserve its presence so omission cannot accidentally mean "remove all".
	if app.Services == nil {
		var document map[string]any
		if err := toml.Unmarshal(data, &document); err != nil {
			return Application{}, errors.New("invalid TOML service table")
		}
		if services, ok := document["services"].(map[string]any); ok && len(services) == 0 {
			app.Services = map[string]Service{}
		}
	}
	return Normalize(app)
}

// Normalize clones its input so planning or digest resolution cannot mutate an
// immutable stored revision through a shared map or slice.
func Normalize(input Application) (Application, error) {
	data, err := json.Marshal(input)
	if err != nil {
		return Application{}, fmt.Errorf("encode application: %w", err)
	}
	if len(data) > MaxBytes {
		return Application{}, fmt.Errorf("application specification exceeds %d bytes", MaxBytes)
	}
	var app Application
	if err := json.Unmarshal(data, &app); err != nil {
		return Application{}, err
	}
	if app.Recovery != nil && app.Recovery.OnFailure != "safe" && app.Recovery.OnFailure != "disabled" {
		return Application{}, fmt.Errorf("recovery.on_failure: choose safe or disabled")
	}
	if app.SchemaVersion == 0 {
		app.SchemaVersion = 1
	}
	if app.SchemaVersion != 1 {
		return Application{}, fmt.Errorf("schema_version: unsupported version %d (supported: 1)", app.SchemaVersion)
	}
	if !namePattern.MatchString(app.Name) {
		return Application{}, errors.New("name: use 1–40 lowercase letters, digits or hyphens, beginning with a letter and ending with a letter or digit")
	}
	if app.Services == nil || len(app.Services) > 20 {
		return Application{}, errors.New("services: provide an explicit services table with at most 20 services")
	}
	for _, s := range app.Services {
		if s.Actions != nil {
			for _, other := range app.Services {
				if other.Actions == nil {
					return Application{}, fmt.Errorf("Managed Actions pools need a dedicated application; keep ordinary services in another application")
				}
			}
			break
		}
	}
	if err := ValidateDomains(app); err != nil {
		return Application{}, err
	}
	if len(app.Networks) > 16 {
		return Application{}, errors.New("networks: at most 16 networks are supported")
	}
	if app.Networks == nil {
		app.Networks = make(map[string]Network)
	}
	// The implicit default exists even when advanced networks are declared.
	if _, ok := app.Networks["default"]; !ok {
		app.Networks["default"] = Network{}
	}
	if len(app.Networks) > 16 {
		return Application{}, errors.New("networks: at most 16 networks including default are supported")
	}
	for name, network := range app.Networks {
		if !namePattern.MatchString(name) {
			return Application{}, fmt.Errorf("networks.%s: invalid network name", name)
		}
		if (network.VirtualNetwork == "") != (network.Segment == "") || network.VirtualNetwork != "" && (!namePattern.MatchString(network.VirtualNetwork) || !namePattern.MatchString(network.Segment)) {
			return Application{}, fmt.Errorf("networks.%s: virtual_network and segment must both name a configured shared network", name)
		}
	}
	if len(app.Secrets) > 32 {
		return Application{}, fmt.Errorf("secrets: at most 32 application secret references")
	}
	for key, ref := range app.Secrets {
		if !envPattern.MatchString(key) || len(key) > 128 || !ref.Valid() {
			return Application{}, fmt.Errorf("secrets: invalid environment name or reference")
		}
		if _, exists := app.Env[key]; exists {
			return Application{}, fmt.Errorf("env.%s: cannot also be an application secret reference", key)
		}
	}
	if err := validateEnvironment("env", app.Env); err != nil {
		return Application{}, err
	}
	for _, name := range Names(app) {
		svc := app.Services[name]
		field := "services." + name
		if err := normalizeSandboxSession(app, &svc); err != nil {
			return Application{}, fmt.Errorf("%s: %w", field, err)
		}
		if err := normalizeActions(&svc); err != nil {
			return Application{}, fmt.Errorf("%s: %w", field, err)
		}
		if err := validateCertificateMounts(svc); err != nil {
			return Application{}, fmt.Errorf("%s: %w", field, err)
		}
		runtimeService := EffectiveService(app, svc)
		if err := validateAWSIdentity(runtimeService); err != nil {
			return Application{}, fmt.Errorf("%s: %w", field, err)
		}
		if err := validateContainerDaemon(runtimeService); err != nil {
			return Application{}, fmt.Errorf("%s: %w", field, err)
		}
		if err := validateRuntimeProfile(runtimeService); err != nil {
			return Application{}, fmt.Errorf("%s: %w", field, err)
		}
		if err := validateNodeProfile(runtimeService); err != nil {
			return Application{}, fmt.Errorf("%s: %w", field, err)
		}
		if err := validateRuntimeService(svc); err != nil {
			return Application{}, fmt.Errorf("%s: %w", field, err)
		}
		if !namePattern.MatchString(name) {
			return Application{}, fmt.Errorf("%s: invalid service name", field)
		}
		if err := validateImage(svc.Image); err != nil {
			return Application{}, fmt.Errorf("%s.image: %w", field, err)
		}
		if svc.Port < 0 || svc.Port > 65535 {
			return Application{}, fmt.Errorf("%s.port: must be 1–65535, or omitted for a worker", field)
		}
		if svc.Public && svc.Port == 0 {
			return Application{}, fmt.Errorf("%s.public: a public HTTP service requires port", field)
		}
		if err := normalizePublicPaths(&svc); err != nil {
			return Application{}, fmt.Errorf("%s.%w", field, err)
		}
		if svc.Size == "" {
			svc.Size = "small"
		}
		if _, ok := Profiles[svc.Size]; !ok {
			return Application{}, fmt.Errorf("%s.size: choose small, medium, large, compute or gpu", field)
		}
		if err := normalizeResources(&svc); err != nil {
			return Application{}, fmt.Errorf("%s.%w", field, err)
		}
		if svc.Suspended && svc.Job != nil && svc.Job.Schedule == nil && svc.Job.Invocation == nil {
			return Application{}, fmt.Errorf("%s: deployment jobs cannot be stopped or resumed", field)
		}
		if svc.Replicas == 0 {
			svc.Replicas = 1
		}
		if svc.Replicas < 1 || svc.Replicas > 20 {
			return Application{}, fmt.Errorf("%s.replicas: must be between 1 and 20", field)
		}
		if svc.Healthcheck != "" {
			path, err := url.ParseRequestURI(svc.Healthcheck)
			if svc.Port == 0 || len(svc.Healthcheck) > 2048 || !strings.HasPrefix(svc.Healthcheck, "/") || strings.HasPrefix(svc.Healthcheck, "//") || err != nil || path.Host != "" || path.Fragment != "" {
				return Application{}, fmt.Errorf("%s.healthcheck: use an HTTP path on a service with a port, such as /readyz", field)
			}
		}
		if svc.StartupTimeoutSeconds != 0 && (svc.StartupTimeoutSeconds < 10 || svc.StartupTimeoutSeconds > 900) {
			return Application{}, fmt.Errorf("%s.startup_timeout_seconds: must be between 10 and 900", field)
		}
		if svc.StartupTimeoutSeconds != 0 && (svc.Job != nil || svc.Session != nil || svc.Actions != nil || svc.Serverless != nil) {
			return Application{}, fmt.Errorf("%s.startup_timeout_seconds: use only for a regular service", field)
		}
		if svc.UpdateStrategy != "" && svc.UpdateStrategy != "rolling" && svc.UpdateStrategy != "recreate" {
			return Application{}, fmt.Errorf("%s.update_strategy: choose rolling or recreate", field)
		}
		if err := validateEnvironment(field+".env", runtimeService.Env); err != nil {
			return Application{}, err
		}
		if len(runtimeService.Secrets) > 32 {
			return Application{}, fmt.Errorf("%s.secrets: at most 32 references", field)
		}
		for key, reference := range svc.Secrets {
			if !envPattern.MatchString(key) || len(key) > 128 || !reference.Valid() {
				return Application{}, fmt.Errorf("%s.secrets: invalid environment name or secret reference", field)
			}
			if _, exists := svc.Env[key]; exists {
				return Application{}, fmt.Errorf("%s: an environment variable cannot also be a secret reference", field)
			}
		}
		if err := ValidateCommand(svc.Command, svc.Args); err != nil {
			return Application{}, fmt.Errorf("%s: %s", field, err)
		}
		if svc.Session != nil {
			svc.Networks = nil
		} else if svc.Networks == nil {
			svc.Networks = []string{"default"}
		} else if len(svc.Networks) == 0 {
			return Application{}, fmt.Errorf("%s.networks: an explicit empty list is unsupported; omit networks for default membership", field)
		}
		if err := validateMembers(svc.Networks, field+".networks", func(n string) bool { _, ok := app.Networks[n]; return ok }); err != nil {
			return Application{}, err
		}
		if err := validateMembers(svc.DependsOn, field+".depends_on", func(n string) bool {
			dependency, ok := app.Services[n]
			return ok && n != name && dependency.Session == nil && (dependency.Job == nil || dependency.Job.Schedule == nil && dependency.Job.Invocation == nil)
		}); err != nil {
			return Application{}, err
		}
		sort.Strings(svc.Networks)
		if len(svc.PrivateEgress) > 16 {
			return Application{}, fmt.Errorf("%s.private_egress: at most 16 approved destinations", field)
		}
		if err := validateMembers(svc.PrivateEgress, field+".private_egress", func(n string) bool { return namePattern.MatchString(n) }); err != nil {
			return Application{}, err
		}
		sort.Strings(svc.PrivateEgress)
		sort.Strings(svc.DependsOn)
		if a := svc.Autoscaling; a != nil {
			if a.MinReplicas == 0 {
				a.MinReplicas = 1
			}
			if a.TargetCPU == 0 {
				a.TargetCPU = 70
			}
			if a.MinReplicas < 1 || a.MaxReplicas < a.MinReplicas || a.MaxReplicas > 20 || a.TargetCPU < 10 || a.TargetCPU > 95 {
				return Application{}, fmt.Errorf("%s.autoscaling: require 1 <= min_replicas <= max_replicas <= 20 and target_cpu between 10 and 95", field)
			}
			svc.Replicas = a.MinReplicas
		}
		if err := normalizeServerless(&svc); err != nil {
			return Application{}, fmt.Errorf("%s: %w", field, err)
		}
		if err := validateWorkload(svc); err != nil {
			return Application{}, fmt.Errorf("%s: %w", field, err)
		}
		if err := normalizeSidecars(name, &svc); err != nil {
			return Application{}, fmt.Errorf("%s: %w", field, err)
		}
		if err := normalizeJobAndFiles(&svc); err != nil {
			return Application{}, fmt.Errorf("%s: %w", field, err)
		}
		if err := normalizeKubernetes(&svc); err != nil {
			return Application{}, fmt.Errorf("%s.%w", field, err)
		}
		app.Services[name] = svc
	}
	if err := validateNamedStorage(app); err != nil {
		return Application{}, err
	}
	if err := validateBindings(app); err != nil {
		return Application{}, err
	}
	if err := validateNetworkAccess(app); err != nil {
		return Application{}, err
	}
	if err := validateHTTPEndpoints(app); err != nil {
		return Application{}, err
	}
	for _, name := range Names(app) {
		svc := app.Services[name]
		if err := normalizeReadiness(&svc); err != nil {
			return Application{}, fmt.Errorf("services.%s: %w", name, err)
		}
		app.Services[name] = svc
	}
	if err := validatePublicTCP(app); err != nil {
		return Application{}, err
	}
	if _, err := Order(app); err != nil {
		return Application{}, err
	}
	return app, nil
}

// Keep import detection aligned with the dashboard's sensitiveEnvironment.
var sensitiveEnvName = regexp.MustCompile(`(?i)(^|_)(SECRET_KEY|PRIVATE_KEY|API_KEY|CLIENT_SECRET)(_|$)`)
var sensitiveEnvValue = regexp.MustCompile(`-----BEGIN (?:[A-Z0-9]+ )*PRIVATE KEY-----|^(?:gh[pousr]_|github_pat_|glpat-|sk-proj-)[A-Za-z0-9_-]{12,}|^eyJ[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+$`)

// SensitiveEnv reports whether a variable must be an application secret
// rather than plain env; Normalize rejects such values in env tables.
func SensitiveEnv(key, value string) bool { return sensitiveEnv(key, value) }

func sensitiveEnv(key, value string) bool {
	upper := strings.ToUpper(key)
	for _, suffix := range []string{"PASSWORD", "PASSWD", "PWD", "TOKEN", "SECRET", "API_KEY", "PRIVATE_KEY", "ACCESS_KEY", "ACCESS_KEY_ID", "SECRET_KEY", "CLIENT_SECRET", "SIGNING_KEY", "ENCRYPTION_KEY"} {
		if upper == suffix || strings.HasSuffix(upper, "_"+suffix) {
			return true
		}
	}
	if sensitiveEnvName.MatchString(key) || sensitiveEnvValue.MatchString(value) {
		return true
	}
	if parsed, err := url.Parse(value); err == nil && parsed.User != nil {
		return true
	}
	return false
}

func validateMembers(values []string, field string, exists func(string) bool) error {
	seen := make(map[string]bool, len(values))
	for _, value := range values {
		if !exists(value) {
			return fmt.Errorf("%s: invalid or undeclared reference %q", field, value)
		}
		if seen[value] {
			return fmt.Errorf("%s: duplicate reference %q", field, value)
		}
		seen[value] = true
	}
	return nil
}

func validateImage(value string) error {
	if value == "" || len(value) > 512 || strings.ContainsAny(value, " \t\n\r\\?#") || strings.Contains(value, "://") || strings.HasPrefix(value, "/") || strings.Contains(value, "..") || strings.Count(value, "@") > 1 {
		return errors.New("use an OCI repository with a tag or sha256 digest, without a URL scheme or credentials")
	}
	if parts := strings.SplitN(value, "@", 2); len(parts) == 2 && (parts[0] == "" || !digestPattern.MatchString(parts[1])) {
		return errors.New("image digest must be sha256 followed by 64 lowercase hexadecimal characters")
	}
	return nil
}

func Names(app Application) []string {
	names := make([]string, 0, len(app.Services))
	for name := range app.Services {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// Order gives a stable dependency-first order and rejects readiness cycles.
func Order(app Application) ([]string, error) {
	state := make(map[string]uint8, len(app.Services))
	order := make([]string, 0, len(app.Services))
	var visit func(string) error
	visit = func(name string) error {
		if state[name] == 1 {
			return fmt.Errorf("services.%s.depends_on: readiness dependency cycle detected", name)
		}
		if state[name] == 2 {
			return nil
		}
		state[name] = 1
		for _, dependency := range app.Services[name].DependsOn {
			if err := visit(dependency); err != nil {
				return err
			}
		}
		state[name] = 2
		order = append(order, name)
		return nil
	}
	for _, name := range Names(app) {
		if err := visit(name); err != nil {
			return nil, err
		}
	}
	return order, nil
}

// Diff never returns environment values. Configuration history is not a safe
// place for secrets, but redacting all env values also protects mistaken input.
func Diff(before *Application, after Application) []Change {
	changes := make([]Change, 0)
	var old Application
	if before != nil {
		old = *before
	}
	add := func(service, field string, a, b any, sensitive bool) {
		if reflect.DeepEqual(a, b) {
			return
		}
		if sensitive {
			if before, ok := a.(map[string]string); ok {
				if after, ok := b.(map[string]string); ok {
					a, b = changedKeys(before, after)
				}
			}
			a, b = redact(a), redact(b)
		}
		changes = append(changes, Change{service, field, a, b, sensitive})
	}
	add("", "inject_env", old.InjectEnv, after.InjectEnv, false)
	add("", "env", old.Env, after.Env, true)
	add("", "secrets", old.Secrets, after.Secrets, true)
	add("", "recovery", old.Recovery, after.Recovery, false)
	add("", "name", old.Name, after.Name, false)
	add("", "networks", old.Networks, after.Networks, false)
	add("", "volumes", old.Volumes, after.Volumes, false)
	add("", "domains", old.Domains, after.Domains, false)
	names := make(map[string]bool)
	for name := range old.Services {
		names[name] = true
	}
	for name := range after.Services {
		names[name] = true
	}
	ordered := make([]string, 0, len(names))
	for name := range names {
		ordered = append(ordered, name)
	}
	sort.Strings(ordered)
	for _, name := range ordered {
		a, aok := old.Services[name]
		b, bok := after.Services[name]
		if !aok {
			add(name, "service", nil, "added", false)
		}
		if !bok {
			add(name, "service", "present", nil, false)
			continue
		}
		add(name, "image", a.Image, b.Image, false)
		add(name, "job", a.Job, b.Job, false)
		add(name, "bindings", a.Bindings, b.Bindings, false)
		add(name, "database_client_profiles", a.DatabaseClientProfiles, b.DatabaseClientProfiles, false)
		add(name, "http", a.HTTP, b.HTTP, false)
		// File bodies belong in the reviewed source, never in event/diff summaries.
		if !reflect.DeepEqual(a.Files, b.Files) {
			changes = append(changes, Change{Service: name, Field: "files", Before: "[redacted]", After: "[redacted]", Sensitive: true})
		}
		add(name, "port", a.Port, b.Port, false)
		add(name, "ports", a.Ports, b.Ports, false)
		add(name, "public_tcp", a.PublicTCP, b.PublicTCP, false)
		add(name, "network_access", a.NetworkAccess, b.NetworkAccess, false)
		add(name, "public", a.Public, b.Public, false)
		add(name, "public_paths", a.PublicPaths, b.PublicPaths, false)
		add(name, "size", a.Size, b.Size, false)
		add(name, "resources", a.Resources, b.Resources, false)
		add(name, "replicas", a.Replicas, b.Replicas, false)
		add(name, "suspended", a.Suspended, b.Suspended, false)
		add(name, "healthcheck", a.Healthcheck, b.Healthcheck, false)
		add(name, "startup_timeout_seconds", a.StartupTimeoutSeconds, b.StartupTimeoutSeconds, false)
		add(name, "readiness", a.Readiness, b.Readiness, false)
		add(name, "backend_http2", a.BackendHTTP2, b.BackendHTTP2, false)
		add(name, "ingress_timeout_seconds", a.IngressTimeoutSeconds, b.IngressTimeoutSeconds, false)
		add(name, "custom_hostnames", a.CustomHostnames, b.CustomHostnames, false)
		add(name, "kubernetes", a.Kubernetes, b.Kubernetes, false)
		add(name, "update_strategy", a.UpdateStrategy, b.UpdateStrategy, false)
		add(name, "env", a.Env, b.Env, true)
		add(name, "command", a.Command, b.Command, false)
		add(name, "args", a.Args, b.Args, false)
		add(name, "depends_on", a.DependsOn, b.DependsOn, false)
		add(name, "networks", a.Networks, b.Networks, false)
		add(name, "private_egress", a.PrivateEgress, b.PrivateEgress, false)
		add(name, "secrets", a.Secrets, b.Secrets, true)
		add(name, "autoscaling", a.Autoscaling, b.Autoscaling, false)
		add(name, "restart_nonce", a.RestartNonce, b.RestartNonce, false)
		add(name, "registry_credential", a.RegistryCredential, b.RegistryCredential, false)
		add(name, "tls", a.TLS, b.TLS, false)
		add(name, "aws_identity", a.AWSIdentity, b.AWSIdentity, false)
		add(name, "container_daemon", a.ContainerDaemon, b.ContainerDaemon, false)
		add(name, "runtime_profile", a.RuntimeProfile, b.RuntimeProfile, false)
		add(name, "node_profile", a.NodeProfile, b.NodeProfile, false)
		add(name, "certificate_mounts", a.CertificateMounts, b.CertificateMounts, false)
		add(name, "volume", a.Volume, b.Volume, false)
		add(name, "mounts", a.Mounts, b.Mounts, false)
		add(name, "temporary_mounts", a.TemporaryMounts, b.TemporaryMounts, false)
		add(name, "gpu", a.GPU, b.GPU, false)
		add(name, "run_as_user", a.RunAsUser, b.RunAsUser, false)
		add(name, "run_as_group", a.RunAsGroup, b.RunAsGroup, false)
		add(name, "fs_group", a.FSGroup, b.FSGroup, false)
		add(name, "read_only_root_filesystem", a.ReadOnlyRootFilesystem, b.ReadOnlyRootFilesystem, false)
		add(name, "working_dir", a.WorkingDir, b.WorkingDir, false)
		add(name, "termination_grace_seconds", a.TerminationGraceSeconds, b.TerminationGraceSeconds, false)
		add(name, "architecture", a.Architecture, b.Architecture, false)
		add(name, "node_name", a.NodeName, b.NodeName, false)
		add(name, "serverless", a.Serverless, b.Serverless, false)
		if !reflect.DeepEqual(a.Sidecars, b.Sidecars) {
			changes = append(changes, Change{Service: name, Field: "sidecars", Before: redactSidecars(a.Sidecars), After: redactSidecars(b.Sidecars), Sensitive: true})
		}
	}
	return changes
}

// changedKeys keeps only the variables that were removed, added or changed,
// so a redacted review still names exactly which keys a change touches.
func changedKeys(before, after map[string]string) (map[string]string, map[string]string) {
	removed, added := map[string]string{}, map[string]string{}
	for key, value := range before {
		if next, ok := after[key]; !ok || next != value {
			removed[key] = value
		}
	}
	for key, value := range after {
		if previous, ok := before[key]; !ok || previous != value {
			added[key] = value
		}
	}
	return removed, added
}

func redact(value any) any {
	switch x := value.(type) {
	case map[string]string:
		result := make(map[string]string, len(x))
		for key := range x {
			result[key] = "[redacted]"
		}
		return result
	default:
		// Permission-sensitive exposure and network choices remain reviewable;
		// the flag does not mean these values are secret.
		return value
	}
}

func Warnings(app Application) []string {
	warnings := make([]string, 0)
	if len(app.Domains) > 0 {
		warnings = append(warnings, "Custom domains are saved with this application. New domains remain inactive until you verify DNS ownership and activate them from Networking > Domains.")
	}
	for _, name := range Names(app) {
		svc := app.Services[name]
		if svc.Job != nil && svc.Job.Schedule != nil {
			warnings = append(warnings, name+": scheduled job uses "+svc.Job.Schedule.Timezone+" and skips overlapping runs. Pause stops future scheduling; an active run finishes independently.")
		} else if svc.Job != nil {
			warnings = append(warnings, name+": deployment job must finish before dependent services start. Retries and new revisions can repeat side effects; make migrations idempotent. Rollback does not undo database changes.")
		}
		if len(svc.Files) > 0 {
			warnings = append(warnings, name+": file content is stored in configuration history; use secret references for sensitive files. File updates take effect through a deployment.")
		}
		if svc.Volume != nil || len(svc.Mounts) > 0 {
			warnings = append(warnings, name+": persistent service uses one replica and Recreate updates, with brief downtime; rollback restores configuration, not database contents. Back up data separately.")
		}
		if svc.GPU != nil {
			warnings = append(warnings, name+": requires an installed NVIDIA device plugin and matching GPU capacity; model downloads and inference have their own memory and storage costs.")
		}
		internal, external := false, false
		for _, network := range svc.Networks {
			if app.Networks[network].Internal {
				internal = true
			} else {
				external = true
			}
		}
		if internal && external {
			warnings = append(warnings, name+": membership in an egress-enabled network permits external egress even with an internal network")
		}
		if svc.BackendHTTP2 && svc.Healthcheck != "" {
			warnings = append(warnings, name+": HTTP/2 backend keeps an HTTP/1.1 healthcheck probe; a server that only speaks HTTP/2 rejects the probe, the pod never becomes ready and the deployment fails before routing changes. Remove the healthcheck path or serve it over HTTP/1.1.")
		}
		if svc.Public {
			warnings = append(warnings, name+": public HTTP exposure; TLS requires an operator-configured certificate issuer")
		}
	}
	return warnings
}

// ValidateCommand bounds exec-form process overrides. No implicit shell runs.
func ValidateCommand(command, args []string) error {
	if len(command) > 64 || len(args) > 128 {
		return fmt.Errorf("command/args exceed the supported element count")
	}
	for _, words := range [][]string{command, args} {
		for _, word := range words {
			if strings.IndexByte(word, 0) >= 0 || len(word) > 4096 {
				return fmt.Errorf("command/args must contain no NUL and at most 4096 bytes per element")
			}
		}
	}
	if len(command) > 0 && strings.TrimSpace(command[0]) == "" {
		return fmt.Errorf("command executable cannot be empty")
	}
	return nil
}

// EffectiveEnvironment preserves inheritance in stored specs. Service variables,
// secret references and generated bindings override application defaults.
func EffectiveEnvironment(defaults map[string]string, service Service) map[string]string {
	env := make(map[string]string, len(defaults)+len(service.Env))
	for k, v := range defaults {
		env[k] = v
	}
	for k, v := range service.Env {
		env[k] = v
	}
	for k := range service.Secrets {
		delete(env, k)
	}
	for k := range service.Bindings {
		delete(env, k)
	}
	return env
}

// Environment bounds per service. Kubernetes stores the environment in every
// Deployment and ReplicaSet revision and etcd refuses objects over about
// 1.5 MiB, so the total size, not the count, is the real limit.
const (
	MaxEnvironmentVariables = 256
	MaxEnvironmentBytes     = 512 << 10
)

func validateEnvironment(field string, env map[string]string) error {
	if len(env) > MaxEnvironmentVariables {
		return fmt.Errorf("%s: at most %d effective variables are supported", field, MaxEnvironmentVariables)
	}
	total := 0
	for key, value := range env {
		total += len(key) + len(value)
	}
	if total > MaxEnvironmentBytes {
		return fmt.Errorf("%s: effective variable names and values must total at most 512 KiB", field)
	}
	for key, value := range env {
		if sensitiveEnv(key, value) {
			return fmt.Errorf("%s.%s: secret values cannot be stored in TOML or deployment history; use an application-scoped secret reference", field, key)
		}
		if !envPattern.MatchString(key) || len(key) > 128 || strings.IndexByte(value, 0) >= 0 || len(value) > 4096 {
			return fmt.Errorf("%s.%s: invalid name or value (maximum 4096 bytes, no NUL)", field, key)
		}
	}
	return nil
}

func EffectiveService(app Application, service Service) Service {
	// Runner jobs must never inherit application credentials or environment.
	if service.Actions != nil {
		return service
	}
	refs := make(map[string]SecretRef, len(app.Secrets)+len(service.Secrets))
	for k, v := range app.Secrets {
		refs[k] = v
	}
	for k := range service.Env {
		delete(refs, k)
	}
	for k, v := range service.Secrets {
		refs[k] = v
	}
	for k := range service.Bindings {
		delete(refs, k)
	}
	service.Secrets = refs
	defaults := app.Env
	if !app.InjectEnv {
		defaults = nil
	}
	service.Env = EffectiveEnvironment(defaults, service)
	return service
}

// RuntimeEnvironment expands defaults only for execution, never stored revisions.
func RuntimeEnvironment(app Application) Application {
	services := make(map[string]Service, len(app.Services))
	for name, service := range app.Services {
		services[name] = EffectiveService(app, service)
	}
	app.Services = services
	app.Env = nil
	app.Secrets = nil
	app.InjectEnv = false
	return app
}
