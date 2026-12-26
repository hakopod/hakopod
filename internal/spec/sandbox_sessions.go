package spec

import (
	"fmt"
	"regexp"
	"strings"
)

const MaxSandboxSessions = 8

// SandboxSession configures a fixed worker and helper for isolated stateful execution.
type SandboxSession struct {
	AllowedIdentities []string `json:"allowed_identities" toml:"allowed_identities"`
	HelperCommand     []string `json:"helper_command" toml:"helper_command"`
	ReadyCommand      []string `json:"ready_command" toml:"ready_command"`
	IdleSeconds       int64    `json:"idle_seconds,omitempty" toml:"idle_seconds"`
	LifetimeSeconds   int64    `json:"lifetime_seconds,omitempty" toml:"lifetime_seconds"`
	// CallTimeoutSeconds bounds one helper call. A call cannot outlive the idle deadline it is checked against.
	CallTimeoutSeconds int64 `json:"call_timeout_seconds,omitempty" toml:"call_timeout_seconds"`
	// EgressProxy names a private non-session service of the same application.
	// The worker (not the helper or readiness probe) may then open TCP to it.
	EgressProxy string `json:"egress_proxy,omitempty" toml:"egress_proxy,omitempty"`
}

func normalizeSandboxSession(app Application, svc *Service) error {
	if svc.Session == nil {
		return nil
	}
	cfg := svc.Session
	if len(cfg.AllowedIdentities) < 1 || len(cfg.AllowedIdentities) > 32 {
		return fmt.Errorf("session.allowed_identities requires 1-32 exact identity IDs")
	}
	seen := map[string]bool{}
	for _, id := range cfg.AllowedIdentities {
		if !regexp.MustCompile(`^[a-f0-9]{32}$`).MatchString(id) || seen[id] {
			return fmt.Errorf("session.allowed_identities must contain unique identity IDs")
		}
		seen[id] = true
	}
	if len(cfg.HelperCommand) == 0 || len(cfg.ReadyCommand) == 0 || len(svc.Command) == 0 {
		return fmt.Errorf("session requires a fixed worker command, helper_command and ready_command")
	}
	if err := ValidateCommand(cfg.HelperCommand, nil); err != nil {
		return fmt.Errorf("session.helper_command: %w", err)
	}
	if err := ValidateCommand(cfg.ReadyCommand, nil); err != nil {
		return fmt.Errorf("session.ready_command: %w", err)
	}
	if cfg.IdleSeconds == 0 {
		cfg.IdleSeconds = 900
	}
	if cfg.LifetimeSeconds == 0 {
		cfg.LifetimeSeconds = 3600
	}
	if cfg.IdleSeconds < 60 || cfg.IdleSeconds > 900 || cfg.LifetimeSeconds < cfg.IdleSeconds || cfg.LifetimeSeconds > 3600 {
		return fmt.Errorf("session idle_seconds must be 60-900 and lifetime_seconds must be at least idle_seconds and at most 3600")
	}
	if cfg.CallTimeoutSeconds == 0 {
		cfg.CallTimeoutSeconds = 150
	}
	if cfg.CallTimeoutSeconds < 10 || cfg.CallTimeoutSeconds > cfg.IdleSeconds {
		return fmt.Errorf("session call_timeout_seconds must be at least 10 and at most idle_seconds")
	}
	if svc.Job != nil || svc.Actions != nil || svc.Serverless != nil || svc.Autoscaling != nil || svc.GPU != nil || svc.Volume != nil || svc.ContainerDaemon != "" || svc.AWSIdentity != "" || svc.Kubernetes != nil {
		return fmt.Errorf("session cannot use another workload mode, autoscaling, GPU, persistent volume, container daemon, AWS identity or Kubernetes patches")
	}
	if svc.Port != 0 || len(svc.Ports) != 0 || svc.Public || len(svc.PublicTCP) != 0 || len(svc.HTTP) != 0 || svc.TLS != nil || svc.BackendHTTP2 || svc.IngressTimeoutSeconds != 0 || svc.NetworkAccess != nil || len(svc.Networks) != 0 || len(svc.PrivateEgress) != 0 {
		return fmt.Errorf("session cannot expose ports or join application networks")
	}
	if len(svc.Secrets) != 0 || len(app.Secrets) != 0 || len(svc.Bindings) != 0 || len(svc.Files) != 0 || len(svc.Mounts) != 0 || len(svc.CertificateMounts) != 0 || len(svc.DependsOn) != 0 || app.InjectEnv {
		return fmt.Errorf("session cannot receive secrets, bindings, files, persistent mounts, certificates, dependencies or injected environment")
	}
	if len(app.Env) != 0 {
		return fmt.Errorf("session applications cannot define shared environment variables")
	}
	for _, key := range []string{"HAKOPOD_POD_UID", "HAKOPOD_SESSION_GENERATION"} {
		if _, supplied := svc.Env[key]; supplied {
			return fmt.Errorf("session environment must not override %s", key)
		}
	}
	if cfg.EgressProxy != "" {
		proxy, ok := app.Services[cfg.EgressProxy]
		if !ok || proxy.Session != nil || proxy.Port == 0 || proxy.Public {
			return fmt.Errorf("session egress_proxy must name a private non-session service with a port in the same application")
		}
		if err := plainEgressProxy(app, proxy); err != nil {
			return err
		}
	}
	var memoryMiB, diskMiB int64
	for _, mount := range svc.TemporaryMounts {
		if mount.SizeMiB < 1 {
			return fmt.Errorf("session temporary mounts require size_mib of at least 1")
		}
		if mount.Memory {
			memoryMiB += mount.SizeMiB
		} else {
			diskMiB += mount.SizeMiB
		}
		const guardPath = "/run/hakopod-session"
		if mount.MountPath == guardPath || strings.HasPrefix(mount.MountPath, guardPath+"/") || strings.HasPrefix(guardPath, mount.MountPath+"/") {
			return fmt.Errorf("session temporary mounts must not overlap /run/hakopod-session")
		}
	}
	if memoryMiB > 128 || diskMiB > 16384 {
		return fmt.Errorf("session temporary mounts allow at most 128 MiB combined memory and 16384 MiB combined disk")
	}
	if svc.Replicas > 1 || svc.Healthcheck != "" || svc.Readiness != nil || svc.UpdateStrategy != "" {
		return fmt.Errorf("session cannot configure replicas, readiness, healthcheck or update strategy")
	}
	if svc.RuntimeProfile == "" {
		return fmt.Errorf("session requires an administrator-approved sandbox runtime_profile")
	}
	if svc.RunAsUser < 1 || svc.RunAsGroup < 1 || svc.FSGroup < 1 || !svc.ReadOnlyRootFilesystem {
		return fmt.Errorf("session requires explicit nonroot user/group/fs_group and a read-only root filesystem")
	}
	if !strings.Contains(svc.Image, "@sha256:") {
		return fmt.Errorf("session requires a digest-pinned worker image")
	}
	return nil
}

// plainEgressProxy refuses proxies with private reach a session must not
// inherit through forwarding: daemons, private egress, database or model bindings,
// internal or virtual networks, extra listeners, routes or patches.
func plainEgressProxy(app Application, proxy Service) error {
	private := proxy.ContainerDaemon != "" || len(proxy.PrivateEgress) != 0 || proxy.Actions != nil || proxy.Serverless != nil || len(proxy.PublicTCP) != 0 || len(proxy.HTTP) != 0 || proxy.TLS != nil || proxy.CustomHostnames != nil || proxy.Kubernetes != nil
	for _, b := range proxy.Bindings {
		private = private || b.ManagedDatabase != "" || b.ExternalDatabase != "" || b.ModelGateway != ""
	}
	for _, name := range proxy.Networks {
		network := app.Networks[name]
		private = private || network.Internal || network.VirtualNetwork != ""
	}
	if private {
		return fmt.Errorf("session egress_proxy service must be a plain private service: no container_daemon, private_egress, database or model gateway bindings, actions, serverless, public_tcp, http routes, tls, custom_hostnames, kubernetes patches, internal or virtual networks")
	}
	return nil
}
