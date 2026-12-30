package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"sort"
	"time"

	"github.com/hakopod/hakopod/internal/actions"
	"github.com/hakopod/hakopod/internal/cluster"
	"github.com/hakopod/hakopod/internal/spec"
	"github.com/hakopod/hakopod/internal/store"
)

type actionsRuntime interface {
	ActionsScopeAvailable(context.Context, cluster.Target) error
	ActionsPoolAvailable(context.Context, cluster.Target, spec.Service) error
	ActionsCredential(context.Context, cluster.Target, string) (string, error)
	ActionsPodPhase(context.Context, cluster.Target, string) (string, error)
	DeleteActionsPod(context.Context, cluster.Target, string) (bool, error)
	DeleteActionsConfig(context.Context, cluster.Target, string) error
	SaveActionsConfig(context.Context, cluster.Target, string, string, string) error
	StartActionsPod(context.Context, cluster.Target, string, string, spec.Service) error
	HasActionsConfig(context.Context, cluster.Target, string) (bool, error)
}

func (s *Server) actionRuntime() actionsRuntime {
	if s.actionsTestRuntime != nil {
		return s.actionsTestRuntime
	}
	return s.Cluster
}

func (s *Server) ConfigureActions() {
	// Both server embeddings use this startup path. Installation bindings are
	// immutable after startup; native admission requires exact execution proof.
	s.actionsNativeConfigured = s.Cluster != nil
	s.Cluster.ConfigureActions(func(ctx context.Context, t cluster.Target) error {
		app := store.Application{ID: t.ApplicationID, Project: t.Project, Environment: t.Environment, Name: t.Spec.Name}
		if err := s.Store.SyncActions(ctx, app, t.Spec, t.Revision); err != nil {
			return err
		}
		pools, err := s.Store.ActionsPools(ctx, t.ApplicationID)
		if err != nil {
			return err
		}
		for _, p := range pools {
			if err = s.reconcileActionsPool(ctx, t, p); err != nil {
				_ = s.Store.ActionsMessage(ctx, p, safeActionsError(err))
				return fmt.Errorf("%s", safeActionsError(err))
			}
		}
		return nil
	}, s.observeActions)
}

func actionsTarget(p store.ActionsPool) cluster.Target {
	return cluster.Target{ApplicationID: p.ApplicationID, Project: p.Project, Environment: p.Environment, Revision: p.Revision, Spec: spec.Application{SchemaVersion: 1, Name: p.ApplicationName, Services: map[string]spec.Service{p.Service: p.Config}, Networks: map[string]spec.Network{"default": {}}}}
}

type runnerProvider interface {
	Register(context.Context, actions.Target, string, []string) (actions.Registration, error)
	Get(context.Context, actions.Target, int64) (actions.Runner, error)
	Find(context.Context, actions.Target, string) (*actions.Runner, error)
	Delete(context.Context, actions.Target, int64) error
}

// Preserve provider-specific diagnostics while replacing only the scheduler's
// retry metadata with this reconciliation pass's observed request progress.
type actionsReconcileRetry struct {
	err   error
	retry *actions.RetryError
}

func (e *actionsReconcileRetry) Error() string   { return e.err.Error() }
func (e *actionsReconcileRetry) Unwrap() []error { return []error{e.retry, e.err} }

func actionsFence(ctx context.Context, t cluster.Target) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if t.BeforeStep != nil {
		return t.BeforeStep(ctx)
	}
	return nil
}

func (s *Server) RunActions(ctx context.Context) {
	go s.runActionsVMReaper(ctx)
	go s.runActionsVMPrices(ctx)
	runActionsWorkers(ctx, s.Store, s.reconcileScheduledActions)
}

// Provider and Kubernetes errors may contain a request body. Persist only
// bounded public diagnostics, never the single-job config or provider token.
func safeActionsError(err error) string {
	var reuse *actions.RunnerReuseError
	if errors.As(err, &reuse) {
		return reuse.Error()
	}
	var capacity *actionsCapacityError
	if errors.As(err, &capacity) {
		return capacity.Error()
	}
	var unsupported *actions.UnsupportedProviderError
	if errors.As(err, &unsupported) {
		return "The selected managed runner provider is not qualified or configured. Existing runners are preserved for cleanup."
	}
	var gitlab *actions.GitLabError
	if errors.As(err, &gitlab) {
		return gitlab.Error() + ". Runner reconciliation will retry automatically."
	}
	var status *actions.StatusError
	if errors.As(err, &status) && (status.Status == 401 || status.Status == 403) {
		return status.Error() + "; verify the selected scope, runner group and runner-management permission. Requests retry after the provider cooldown."
	}
	var retry *actions.RetryError
	if errors.As(err, &retry) {
		return retry.Error() + ". Runner cleanup and registration resume automatically."
	}
	if errors.As(err, &status) {
		return status.Error() + "; verify the selected scope and runner group, and organization Self-hosted runners or repository Administration read/write permission"
	}
	return "Runner reconciliation is waiting for its provider, scoped credential, or sandbox. Cleanup will retry automatically."
}
func actionsNotFound(err error) bool {
	if errors.Is(err, actions.ErrRunnerAbsent) {
		return true
	}
	var status *actions.StatusError
	return errors.As(err, &status) && status.Status == 404 && !status.Scope
}

func (s *Server) runnerClient(ctx context.Context, t cluster.Target, config spec.Service) (runnerProvider, error) {
	if config.Actions == nil {
		return nil, fmt.Errorf("runner configuration is missing")
	}
	if actionsConfigProvider(config) != actions.ProviderGitHub {
		return nil, unsupportedActionsProvider(actionsConfigProvider(config))
	}
	token, err := s.actionRuntime().ActionsCredential(ctx, t, config.Actions.Credential)
	if err != nil {
		return nil, err
	}
	if s.actionsClient != nil {
		return s.actionsClient(token)
	}
	return actions.NewWithBudget(token, &s.actionsBudget)
}
func sameActionsConfig(a, b spec.Service) bool {
	// Saved and resolved references can retain a prior approved image.
	// Image upgrades are handled separately by the idle-runner drain check.
	if spec.IsActionsRunnerImage(a.Image) && spec.IsActionsRunnerImage(b.Image) {
		a.Image = b.Image
	}
	a.Replicas = 1
	b.Replicas = 1
	a.Suspended = false
	b.Suspended = false
	// Scaling bounds change how many runners exist, not how each one is built.
	if a.Actions != nil && b.Actions != nil {
		x, y := *a.Actions, *b.Actions
		x.IdleSeconds, x.MinReplicas, y.IdleSeconds, y.MinReplicas = 0, 0, 0, 0
		a.Actions, b.Actions = &x, &y
	}
	return reflect.DeepEqual(a, b)
}

func (s *Server) cleanupActionsSlot(ctx context.Context, t cluster.Target, p store.ActionsPool, v store.ActionsSlot, c runnerProvider, force bool) (bool, error) {
	if err := actionsFence(ctx, t); err != nil {
		return false, err
	}
	if err := s.Store.UpdateActionsSlot(ctx, v.ID, v.RunnerID, "cleanup"); err != nil {
		return false, err
	}
	runtime := s.slotRuntime(v.Config)
	if force {
		if _, err := runtime.DeleteActionsPod(ctx, t, v.ID); err != nil {
			return false, err
		}
	}
	id := v.RunnerID
	if id == 0 {
		found, err := c.Find(ctx, v.Config.Actions.Target(), "hakopod-"+v.ID)
		if err != nil {
			return false, err
		}
		if found != nil {
			id = found.ID
			if err = s.Store.UpdateActionsSlot(ctx, v.ID, id, "cleanup"); err != nil {
				return false, err
			}
		}
	}
	if id > 0 {
		release := func() {}
		providerGone := false
		if !force {
			if reserved, ok := c.(interface {
				PrepareCleanup(context.Context, actions.Target, int64) (func(), error)
			}); ok {
				var err error
				release, err = reserved.PrepareCleanup(ctx, v.Config.Actions.Target(), id)
				if err != nil {
					return false, err
				}
				defer release()
			}
			var current actions.Runner
			var err error
			if fresh, ok := c.(interface {
				GetKnownFresh(context.Context, actions.Target, int64, string) (actions.Runner, error)
			}); ok {
				current, err = fresh.GetKnownFresh(ctx, v.Config.Actions.Target(), id, "hakopod-"+v.ID)
			} else {
				current, err = c.Get(ctx, v.Config.Actions.Target(), id)
			}
			if err != nil && !actionsNotFound(err) {
				return false, err
			}
			if actionsNotFound(err) {
				if !errors.Is(err, actions.ErrRunnerAbsent) {
					found, e := c.Find(ctx, v.Config.Actions.Target(), "hakopod-"+v.ID)
					if e != nil {
						return false, e
					}
					if found != nil {
						return false, nil
					}
				}
				providerGone = true
			}
			// A failed deletion leaves the runner able to accept another job.
			// Revalidate on every cleanup retry, including persisted cleanup intent.
			if err == nil && current.Busy {
				return false, s.Store.ActionsJobSeen(ctx, v.ID)
			}
		}
		if err := actionsFence(ctx, t); err != nil {
			return false, err
		}
		if !providerGone {
			if err := c.Delete(ctx, v.Config.Actions.Target(), id); err != nil {
				return false, err
			}
		}
		release()
	}
	gone, err := runtime.DeleteActionsPod(ctx, t, v.ID)
	if err != nil || !gone {
		// The provider registration is gone and only pod termination remains.
		// Check again soon so the replacement slot is not held for a full pass.
		if err == nil {
			requestActionsWarmup(ctx)
		}
		return false, err
	}
	if err = runtime.DeleteActionsConfig(ctx, t, v.ID); err != nil {
		return false, err
	}
	return true, s.Store.DeleteActionsSlot(ctx, v.ID)
}

func (s *Server) reconcileActionsPool(ctx context.Context, t cluster.Target, p store.ActionsPool) (resultErr error) {
	ctx, progress := actions.TrackRequests(ctx)
	defer func() {
		var retry *actions.RetryError
		if errors.As(resultErr, &retry) {
			copy := *retry
			copy.Progress = progress()
			resultErr = &actionsReconcileRetry{err: resultErr, retry: &copy}
		}
	}()
	switch actionsConfigProvider(p.Config) {
	case actions.ProviderGitLab:
		return s.reconcileGitLabActionsPool(ctx, t, p)
	case actions.ProviderGitHub:
	default:
		return unsupportedActionsProvider(actionsConfigProvider(p.Config))
	}
	if err := actionsFence(ctx, t); err != nil {
		return err
	}
	slots, err := s.Store.ActionsSlots(ctx, p.ApplicationID, p.Service)
	if err != nil {
		return err
	}
	for _, slot := range slots {
		if actionsConfigProvider(slot.Config) != actions.ProviderGitHub {
			return unsupportedActionsProvider(actionsConfigProvider(slot.Config))
		}
	}
	// A shared credential may run out of request budget partway through a pool.
	// Poll its oldest observation first so later slots cannot starve on retries.
	sort.SliceStable(slots, func(i, j int) bool {
		a, b := slots[i], slots[j]
		cleanupA := a.Phase == "intent" || a.Phase == "cleanup"
		cleanupB := b.Phase == "intent" || b.Phase == "cleanup"
		if cleanupA != cleanupB {
			return cleanupA
		}
		return a.UpdatedAt.Before(b.UpdatedAt)
	})
	accessErr := s.Store.RequireActions(ctx, p.Project, p.Environment)
	if accessErr != nil && !errors.Is(accessErr, store.ErrLicenseRequired) {
		return accessErr
	}
	allowed := accessErr == nil
	desired := int(p.Config.Replicas)
	start := desired
	if a := p.Config.Actions; a != nil && a.IdleSeconds > 0 {
		queued, warm, err := s.Store.ActionsDemand(ctx, p.ApplicationID, p.Service, a.IdleSeconds)
		if err != nil {
			return err
		}
		busy := 0
		for _, v := range slots {
			if v.Phase == "busy" {
				busy++
			}
		}
		// The idle window keeps existing runners; only demand starts new ones.
		start = scaledActionsReplicas(a, desired, busy, queued, len(slots), false)
		desired = scaledActionsReplicas(a, desired, busy, queued, len(slots), warm)
	}
	if p.Removed || p.Config.Suspended || !allowed {
		desired, start = 0, 0
	}
	remaining := len(slots)
	retained := 0
	// Fill genuinely empty capacity before spending its entire shared request
	// budget polling online runners. Ambiguous registrations must recover first.
	cleanupPending := len(slots) > 0 && (slots[0].Phase == "intent" || slots[0].Phase == "cleanup")
	if remaining < start && !cleanupPending {
		// A full VM capacity must not stop the pass: its busy slots still need
		// observing and cleanup, which is what frees the capacity.
		var wait *actionsCapacityError
		if err = s.startActionsSlot(ctx, t, p); !errors.As(err, &wait) || !wait.full {
			if err != nil {
				return err
			}
			requestActionsWarmup(ctx)
			return s.Store.ActionsMessage(ctx, p, "")
		}
	}
	for _, v := range slots {
		if err := actionsFence(ctx, t); err != nil {
			return err
		}
		s.observeActionsJob(ctx, t, v)
		runtime := s.slotRuntime(v.Config)
		if p.Removed {
			if _, err := runtime.DeleteActionsPod(ctx, t, v.ID); err != nil {
				return err
			}
		}
		client, err := s.runnerClient(ctx, t, v.Config)
		if err != nil {
			return err
		}
		phase, err := runtime.ActionsPodPhase(ctx, t, v.ID)
		if err != nil {
			return err
		}
		retire := p.Removed || p.Config.Suspended || !allowed || !spec.IsCurrentActionsRunnerImage(v.Config.Image) || !sameActionsConfig(v.Config, p.Config) || retained >= desired
		// An intent survives a lost registration response. Recover and remove it
		// by its persisted unique name before creating another registration.
		if retire || v.Phase == "intent" || v.Phase == "cleanup" || phase == "Succeeded" || phase == "Failed" || phase == "deleting" || (phase == "missing" && v.Phase != "starting") {
			gone, err := s.cleanupActionsSlot(ctx, t, p, v, client, p.Removed)
			if err != nil {
				return err
			}
			if gone {
				remaining--
			}
			continue
		}
		var runner actions.Runner
		if observer, ok := client.(interface {
			ObserveRunner(context.Context, actions.Target, int64, string, bool) (actions.Runner, error)
		}); ok {
			runner, err = observer.ObserveRunner(ctx, v.Config.Actions.Target(), v.RunnerID, "hakopod-"+v.ID, v.Phase == "starting")
		} else {
			runner, err = client.Get(ctx, v.Config.Actions.Target(), v.RunnerID)
		}
		if actionsNotFound(err) {
			if !errors.Is(err, actions.ErrRunnerAbsent) {
				found, e := client.Find(ctx, v.Config.Actions.Target(), "hakopod-"+v.ID)
				if e != nil {
					return e
				}
				if found != nil {
					return errors.New("GitHub runner presence is waiting for a consistent status")
				}
			}
			gone, e := s.cleanupActionsSlot(ctx, t, p, v, client, true)
			if e != nil {
				return e
			}
			if gone {
				remaining--
			}
			continue
		}
		if err != nil {
			return err
		}
		if phase == "missing" {
			exists, e := runtime.HasActionsConfig(ctx, t, v.ID)
			if e != nil {
				return e
			}
			if !exists {
				_, e = s.cleanupActionsSlot(ctx, t, p, v, client, true)
				return e
			}
			if retire {
				continue
			}
			if err = runtime.StartActionsPod(ctx, t, p.Service, v.ID, v.Config); err != nil {
				return err
			}
		}
		state := "starting"
		if runner.Status == "online" {
			state = "online"
		}
		if runner.Busy {
			state = "busy"
		}
		if state == "starting" {
			requestActionsWarmup(ctx)
		}
		if err = s.Store.ObserveActionsSlot(ctx, v.ID, v.RunnerID, state, runner.ObservedAt); err != nil {
			return err
		}
		if !retire {
			retained++
		}
	}
	if p.Removed {
		if remaining == 0 {
			return s.Store.DeleteRetiredActionsPool(ctx, p)
		}
		return s.Store.ActionsMessage(ctx, p, "Removing runners and GitHub registrations")
	}
	if !allowed {
		return s.Store.ActionsMessage(ctx, p, "Pro access is required. Busy jobs finish; no new runners are started.")
	}
	if p.Config.Suspended {
		return s.Store.ActionsMessage(ctx, p, "Paused. Busy jobs finish before their runners are removed.")
	}
	if err = s.slotRuntime(p.Config).ActionsPoolAvailable(ctx, t, p.Config); err != nil {
		return err
	}
	// At most one provider registration per pool per pass. Draining and
	// cleanup-pending slots continue to count against the replica budget.
	if remaining < start {
		if err = s.startActionsSlot(ctx, t, p); err != nil {
			return err
		}
		requestActionsWarmup(ctx)
	}
	return s.Store.ActionsMessage(ctx, p, "")
}

func (s *Server) startActionsSlot(ctx context.Context, t cluster.Target, p store.ActionsPool) error {
	if err := s.Store.RequireActions(ctx, p.Project, p.Environment); err != nil {
		return err
	}
	runtime := s.slotRuntime(p.Config)
	if err := runtime.ActionsPoolAvailable(ctx, t, p.Config); err != nil {
		return err
	}
	// Runtimes with a launch ceiling refuse before a runner is registered.
	if room, ok := runtime.(interface {
		ActionsRoom(context.Context, cluster.Target, spec.Service) error
	}); ok {
		if err := room.ActionsRoom(ctx, t, p.Config); err != nil {
			return err
		}
	}
	client, err := s.runnerClient(ctx, t, p.Config)
	if err != nil {
		return err
	}
	release := func() {}
	if reserving, ok := client.(interface {
		PrepareRegistration(context.Context, actions.Target) (func(), error)
	}); ok {
		release, err = reserving.PrepareRegistration(ctx, p.Config.Actions.Target())
		if err != nil {
			return err
		}
		defer release()
	}
	if err = actionsFence(ctx, t); err != nil {
		return err
	}
	v, err := s.Store.NewActionsSlot(ctx, p)
	if err != nil {
		return err
	}
	if err = actionsFence(ctx, t); err != nil {
		return err
	}
	registered, err := client.Register(ctx, p.Config.Actions.Target(), "hakopod-"+v.ID, p.Config.Actions.Labels)
	if err != nil {
		return err
	}
	release()
	if err = actionsFence(ctx, t); err != nil {
		return err
	}
	if err = s.Store.UpdateActionsSlot(ctx, v.ID, registered.Runner.ID, "starting"); err != nil {
		return err
	}
	if err = runtime.SaveActionsConfig(ctx, t, p.Service, v.ID, registered.EncodedConfig); err != nil {
		return err
	}
	return runtime.StartActionsPod(ctx, t, p.Service, v.ID, p.Config)
}

func (s *Server) observeActions(ctx context.Context, t cluster.Target, name string, config spec.Service) (cluster.ServiceStatus, error) {
	result := cluster.ServiceStatus{Name: name, Status: "deploying", Desired: config.Replicas}
	scaled := config.Actions != nil && config.Actions.IdleSeconds > 0
	if scaled {
		result.Desired = int32(config.Actions.MinReplicas)
	}
	if config.Suspended {
		result.Desired = 0
	}
	p, err := s.Store.ActionsPool(ctx, t.ApplicationID, name)
	if err != nil {
		return result, err
	}
	if p == nil {
		result.Status = "missing"
		return result, nil
	}
	result.Message = p.Message
	slots, err := s.Store.ActionsSlots(ctx, t.ApplicationID, name)
	if err != nil {
		return result, err
	}
	observer, ok := s.actionRuntime().(actionsImageRuntime)
	if !ok {
		return result, fmt.Errorf("runner image observation is unavailable")
	}
	result.Images, err = observer.ActionsPodImages(ctx, t, name)
	if err != nil {
		return result, err
	}
	if len(result.Images) == 1 {
		result.Image = result.Images[0]
	}
	for _, v := range slots {
		if sameActionsConfig(v.Config, config) && (v.Phase == "online" || v.Phase == "busy") && time.Since(v.UpdatedAt) < 2*time.Minute {
			result.Ready++
		}
	}
	if config.Suspended && len(slots) == 0 {
		result.Status = "stopped"
	}
	if !config.Suspended && result.Ready >= result.Desired && p.Message == "" {
		result.Status = "ready"
		if scaled && len(slots) == 0 {
			result.Status = "sleeping"
		}
	}
	return result, nil
}

type actionsImageRuntime interface {
	ActionsPodImages(context.Context, cluster.Target, string) ([]string, error)
}

func (s *Server) actionsStatus(w http.ResponseWriter, r *http.Request) {
	a, ok := s.authorizedApp(w, r, r.PathValue("id"), "deployments:read")
	if !ok {
		return
	}
	pools, err := s.Store.ActionsPools(r.Context(), a.ID)
	if err != nil {
		authFailure(w, err)
		return
	}
	type item struct {
		Pool      store.ActionsPool       `json:"pool"`
		Slots     []store.ActionsSlot     `json:"slots"`
		Evictions []store.ActionsEviction `json:"evictions"`
	}
	out := []item{}
	for _, p := range pools {
		slots, e := s.Store.ActionsSlots(r.Context(), a.ID, p.Service)
		if e != nil {
			authFailure(w, e)
			return
		}
		evictions, e := s.Store.ActionsEvictions(r.Context(), a.ID, p.Service)
		if e != nil {
			authFailure(w, e)
			return
		}
		out = append(out, item{p, slots, evictions})
	}
	used, err := s.Store.ActionsVMsUsed(r.Context(), a.ID)
	if err != nil {
		authFailure(w, err)
		return
	}
	write(w, 200, map[string]any{"items": out, "vm_usage": used})
}
func (s *Server) actionsCapabilities(w http.ResponseWriter, r *http.Request) {
	project, env := r.URL.Query().Get("project"), r.URL.Query().Get("environment")
	if !validScope(project, env) || !who(r).Allows("deployments:read", project, env, "") {
		authFailure(w, store.ErrForbidden)
		return
	}
	err := s.Store.RequireActions(r.Context(), project, env)
	if err != nil && !errors.Is(err, store.ErrLicenseRequired) {
		authFailure(w, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	runtime := s.actionRuntime().ActionsScopeAvailable(ctx, cluster.Target{Project: project, Environment: env})
	message := ""
	if runtime != nil {
		message = "The Managed Actions sandbox is not ready in this environment."
	}
	write(w, 200, map[string]any{"licensed": err == nil, "runtime_ready": runtime == nil, "message": message, "runner_image": spec.ActionsRunnerImage, "resource_profiles": spec.Profiles, "providers": s.managedActionsProviderCapabilities(project, env)})
}

// Provider qualification and environment readiness are separate. A configured
// native trust binding does not establish that its runtime has passed real jobs.
func managedActionsProviderCapabilities() []actions.ProviderCapabilities {
	return []actions.ProviderCapabilities{
		{
			Provider: actions.ProviderGitHub, Lifecycle: "ephemeral", Available: true, Image: spec.ActionsRunnerImage,
			MinimumResources:  actions.ProviderMinimumResources{CPURequest: "200m", CPULimit: "1", MemoryRequest: "768Mi", MemoryLimit: "4Gi", WorkspaceGiB: 2},
			Cache:             actions.ProviderCacheCapabilities{Persistent: true, Backend: "github", Reason: "Configure actions/cache or a tool's cache integration in your workflow."},
			Build:             actions.ProviderBuildCapabilities{NativeArchitectures: []string{"amd64", "arm64"}, CrossArchitecture: true, Reason: "Cross-architecture Docker builds use BuildKit userspace emulation. Kernel QEMU registration is unavailable in the sandbox."},
			Isolation:         actions.ProviderIsolationCapabilities{SingleJob: true, ManagerCredentials: true},
			CancellationScope: actions.CancellationNone,
		},
		(&actions.GitLabClient{}).Capabilities(),
		(&actions.BitbucketClient{}).Capabilities(),
	}
}

func (s *Server) managedActionsProviderCapabilities(project, environment string) []actions.ProviderCapabilities {
	capabilities := managedActionsProviderCapabilities()
	if s.Cluster != nil {
		capabilities[1] = s.Cluster.ManagedGitLabCapabilities(project, environment)
	}
	return capabilities
}
