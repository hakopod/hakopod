// Package worker runs a small, PostgreSQL-backed at-least-once work pool.
package worker

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/hakopod/hakopod/internal/cluster"
	"github.com/hakopod/hakopod/internal/spec"
	"github.com/hakopod/hakopod/internal/store"
)

type Runtime interface {
	ResolveScoped(context.Context, spec.Application, string, string) (spec.Application, error)
	Deploy(context.Context, cluster.Target, func(cluster.Event)) (cluster.Observation, error)
	Observe(context.Context, cluster.Target) (cluster.Observation, error)
	RenewBackendCertificates(context.Context, cluster.Target, func(cluster.Event), ...string) error
	DeletePreview(context.Context, cluster.Target) error
}

type Worker struct {
	Store            *store.Store
	Cluster          Runtime
	ManagedPlatforms ManagedPlatformRuntime
	Concurrency      int
	Timeout          time.Duration
}

var errCancelled = errors.New("cancellation requested; already applied resources remain")
var errAuthority = errors.New("deployment authority revoked or expired; new steps stopped; existing resources remain")
var errDatabase = errors.New("database connectivity lost; operation will resume")

func (w *Worker) Run(ctx context.Context) {
	n := w.Concurrency
	if n < 1 {
		n = 1
	}
	if n > 4 {
		n = 4
	}
	var wg sync.WaitGroup
	if w.ManagedPlatforms != nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			timer := time.NewTicker(3 * time.Second)
			defer timer.Stop()
			for ctx.Err() == nil {
				w.runManagedPlatform(ctx)
				select {
				case <-ctx.Done():
					return
				case <-timer.C:
				}
			}
		}()
	}
	// One migration at a time. File copying runs in a bounded owned pod; this
	// lane only advances its durable state and the explicitly reviewed cutover.
	wg.Add(1)
	go func() {
		defer wg.Done()
		timer := time.NewTicker(5 * time.Second)
		defer timer.Stop()
		for ctx.Err() == nil {
			w.resizeVolume(ctx)
			select {
			case <-ctx.Done():
				return
			case <-timer.C:
			}
		}
	}()
	// Tenant hostnames: DNS checks, routing, certificates and removal. One lane
	// keeps DNS lookups and shard writes off the deployment workers.
	wg.Add(1)
	go func() {
		defer wg.Done()
		timer := time.NewTicker(15 * time.Second)
		defer timer.Stop()
		for ctx.Err() == nil {
			w.runCustomHostnames(ctx)
			select {
			case <-ctx.Done():
				return
			case <-timer.C:
			}
		}
	}()
	// Node addresses change without a deployment. Keep workloads away from the
	// ports that control the cluster on every current one.
	wg.Add(1)
	go func() {
		defer wg.Done()
		timer := time.NewTicker(time.Minute)
		defer timer.Stop()
		for ctx.Err() == nil {
			if runtime, ok := w.background().(interface {
				RefreshNodeEgress(context.Context) error
			}); ok {
				bounded, cancel := context.WithTimeout(ctx, 50*time.Second)
				if err := runtime.RefreshNodeEgress(bounded); err != nil && ctx.Err() == nil {
					slog.Warn("could not limit workload access to node addresses", "error", err)
				}
				cancel()
			}
			select {
			case <-ctx.Done():
				return
			case <-timer.C:
			}
		}
	}()
	// Namespace deletion can wait for Kubernetes finalizers. Give expiry its own
	// single bounded lane so a stuck preview does not delay normal deployments.
	wg.Add(1)
	go func() {
		defer wg.Done()
		timer := time.NewTicker(5 * time.Second)
		defer timer.Stop()
		for {
			if ctx.Err() != nil {
				return
			}
			w.cleanupPreview(ctx)
			w.cleanupRetained(ctx)
			w.cleanupServiceVolumes(ctx)
			select {
			case <-ctx.Done():
				return
			case <-timer.C:
			}
		}
	}()
	// The extra lane takes only the model gateway's short deployments. A model
	// engine can hold every other lane for many minutes while its image downloads.
	for i := 0; i <= n; i++ {
		next := w.Store.Claim
		if i == n {
			next = w.Store.ClaimModelGateway
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			timer := time.NewTicker(2 * time.Second)
			defer timer.Stop()
			for {
				if ctx.Err() != nil {
					return
				}
				claim, err := next(ctx)
				if err != nil && ctx.Err() == nil {
					slog.Warn("durable work temporarily unavailable")
				}
				if claim != nil {
					w.run(ctx, claim)
					continue
				}
				select {
				case <-ctx.Done():
					return
				case <-timer.C:
				}
			}
		}()
	}
	wg.Wait()
}
func (w *Worker) run(parent context.Context, c *store.Claim) {
	defer c.Release()
	started := time.Now()
	d := c.Deployment
	a := c.App
	baseTimeout := w.Timeout
	if baseTimeout == 0 {
		baseTimeout = 10 * time.Minute
	}
	deployTimeout := deploymentRuntimeTimeout(w.Cluster, d.Spec, baseTimeout*2/3)
	var drainAllowance time.Duration
	if actionsDrainCandidate(d) {
		// Preparation only reads immutable releases and bounded slot metadata.
		// Keep this short before starting the guard, inside the original deadline.
		prepareCtx, stopPrepare := context.WithDeadline(parent, started.Add(min(baseTimeout, actionsDrainPreparationTimeout)))
		if err := w.Store.Reauthorize(prepareCtx, d.KeyID, a.Project, a.Environment, a.Name); err != nil {
			stopPrepare()
			if errors.Is(err, store.ErrUnauthorized) || errors.Is(err, store.ErrForbidden) {
				w.finish(parent, c, "cancelled", errAuthority.Error(), map[string]any{"status": "cancelled"})
			}
			return
		}
		var err error
		drainAllowance, err = actionsDrainAllowance(prepareCtx, w.Store, d)
		prepareErr := prepareCtx.Err()
		stopPrepare()
		if err != nil || prepareErr != nil {
			return // A metadata read failure remains resumable with the claim.
		}
	}
	lookupCtx, stopLookup := context.WithTimeout(parent, min(baseTimeout, 5*time.Second))
	previousRelease, err := w.Store.LastHealthyRelease(lookupCtx, a.ID, d.Revision)
	lookupErr := lookupCtx.Err()
	stopLookup()
	if err != nil || lookupErr != nil {
		return // A bounded durable read failure remains resumable with the claim.
	}
	budgetSpec := deploymentRecoveryBudgetSpec(d, previousRelease)
	recoveryTimeout := deploymentRuntimeTimeout(w.Cluster, budgetSpec, baseTimeout/2)
	operationTimeout := deploymentOperationTimeout(baseTimeout, deployTimeout, recoveryTimeout)
	ctx, cancelTimeout := context.WithDeadline(parent, started.Add(operationTimeout+drainAllowance))
	defer cancelTimeout()
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	emit := func(e cluster.Event) {
		eventCtx, done := context.WithTimeout(ctx, 3*time.Second)
		defer done()
		if err := w.Store.Event(eventCtx, d.ID, e.Type, e.Message, e.Service); err != nil {
			cancel(errDatabase)
		}
	}
	if err := w.Store.Reauthorize(ctx, d.KeyID, a.Project, a.Environment, a.Name); err != nil {
		if errors.Is(err, store.ErrUnauthorized) || errors.Is(err, store.ErrForbidden) {
			w.finish(parent, c, "cancelled", errAuthority.Error(), map[string]any{"status": "cancelled"})
		}
		return
	}
	if d.CancelRequested {
		w.finish(parent, c, "cancelled", errCancelled.Error(), map[string]any{"status": "cancelled"})
		return
	}
	// Guard uses the lock-holding connection, so losing the advisory lock cancels
	// in-flight Kubernetes requests before this worker makes another step.
	guardDone := make(chan struct{})
	go func() {
		defer close(guardDone)
		timer := time.NewTicker(time.Second)
		defer timer.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-timer.C:
				checkCtx, done := context.WithTimeout(ctx, 3*time.Second)
				err := c.Check(checkCtx)
				if err == nil {
					err = w.Store.Reauthorize(checkCtx, d.KeyID, a.Project, a.Environment, a.Name)
				}
				if err != nil {
					done()
					if errors.Is(err, store.ErrUnauthorized) || errors.Is(err, store.ErrForbidden) {
						cancel(errAuthority)
					} else {
						cancel(errDatabase)
					}
					return
				}
				current, err := w.Store.Deployment(checkCtx, d.ID)
				done()
				if err != nil {
					cancel(errDatabase)
					return
				}
				if current.CancelRequested {
					cancel(errCancelled)
					return
				}
			}
		}
	}()
	defer func() { cancel(nil); <-guardDone }()
	emit(cluster.Event{Type: "running", Message: "Reconciling immutable application release"})
	var previous *spec.Application
	if previousRelease != nil {
		previous = previousRelease.ResolvedSpec
	}
	resolved := d.ResolvedSpec
	if resolved == nil {
		app, err := w.Cluster.ResolveScoped(ctx, d.Spec, a.Project, a.Environment)
		if err != nil {
			w.handleFailure(parent, ctx, c, err, nil)
			return
		}
		if app, err = c.SetResolved(ctx, app); err != nil {
			cancel(errDatabase)
			return
		}
		resolved = &app
		emit(cluster.Event{Type: "resolved", Message: "All container images resolved to immutable digests"})
	}
	target := cluster.Target{Project: a.Project, Environment: a.Environment, ApplicationID: a.ID, OperationID: d.ID, Revision: d.Revision, Spec: *resolved, Previous: previous, ResumeServices: d.ResumeServices}
	target.BeforeStep = func(stepCtx context.Context) error {
		if err := stepCtx.Err(); err != nil {
			return err
		}
		if err := w.Store.Reauthorize(stepCtx, d.KeyID, a.Project, a.Environment, a.Name); err != nil {
			if stepCtx.Err() != nil {
				return stepCtx.Err()
			}
			if errors.Is(err, store.ErrUnauthorized) || errors.Is(err, store.ErrForbidden) {
				cancel(errAuthority)
			} else {
				cancel(errDatabase)
			}
			return context.Cause(ctx)
		}
		current, err := w.Store.Deployment(stepCtx, d.ID)
		if err != nil {
			if stepCtx.Err() != nil {
				return stepCtx.Err()
			}
			cancel(errDatabase)
			return errDatabase
		}
		if current.CancelRequested {
			cancel(errCancelled)
			return errCancelled
		}
		lockCtx, done := context.WithTimeout(stepCtx, 3*time.Second)
		err = c.Check(lockCtx)
		done()
		if err != nil {
			cancel(errDatabase)
			return errDatabase
		}
		return nil
	}
	if d.RecoveryState != "" {
		w.recoverRelease(parent, ctx, c, target, emit)
		return
	}
	// Add the complete lifetime to both budgets. Taking two thirds of the
	// expanded outer budget would still interrupt an eligible busy runner.
	deployCtx, endDeploy := context.WithTimeout(ctx, deployTimeout+drainAllowance)
	observation, err := w.Cluster.Deploy(deployCtx, target, emit)
	endDeploy()
	if err == nil {
		emit(cluster.Event{Type: "succeeded", Message: "Every service is ready; release completed"})
		if ctx.Err() != nil {
			w.handleFailure(parent, ctx, c, context.Cause(ctx), &observation)
			return
		}
		w.finish(parent, c, "succeeded", "", observation)
		return
	}
	if ctx.Err() != nil {
		w.handleFailure(parent, ctx, c, err, &observation)
		return
	}
	message := err.Error()
	emit(cluster.Event{Type: "failed", Message: message})
	if errors.Is(err, cluster.ErrNotApplied) {
		// Deploy stopped before it changed the cluster, so there is nothing to
		// recover. The stored observation still describes what runs.
		emit(cluster.Event{Type: "recovery_skipped", Message: "No workload was changed; the running release was left in place."})
		w.finish(parent, c, "failed", message, observation)
		return
	}
	if observation.Attempt != nil && len(observation.Attempt.Failed) > 0 {
		emit(cluster.Event{Type: "resume_available", Message: "Healthy independent services were retained. Resume retries failed and dependent services at this accepted revision."})
		w.finish(parent, c, "failed", message, observation)
		return
	}
	skip := spec.RecoveryBlocked(*resolved, previous)
	if err := c.BeginRecovery(ctx, previousRelease, message, skip); err != nil {
		cancel(errDatabase)
		return
	}
	if skip != "" {
		emit(cluster.Event{Type: "recovery_skipped", Message: skip})
		w.finish(parent, c, "failed", message+"; "+skip, observation)
		return
	}
	w.recoverRelease(parent, ctx, c, target, emit)
}

func (w *Worker) recoverRelease(parent, ctx context.Context, c *store.Claim, target cluster.Target, emit func(cluster.Event)) {
	d := c.Deployment
	if d.RecoveryState == "running" {
		if d.RecoverySpec == nil {
			return
		}
		emit(cluster.Event{Type: "recovery_started", Message: fmt.Sprintf("Restoring workload configuration from revision %d. External data and secret values are not rolled back", d.RecoveryRevision)})
		failedSpec := target.Spec
		target.Previous = &failedSpec
		target.Spec = *d.RecoverySpec
		fallback := w.Timeout / 2
		if fallback == 0 {
			fallback = 5 * time.Minute
		}
		timeout := deploymentRuntimeTimeout(w.Cluster, target.Spec, fallback)
		bounded, stop := context.WithTimeout(ctx, timeout)
		result, err := w.Cluster.Deploy(bounded, target, emit)
		stop()
		if ctx.Err() != nil {
			w.handleFailure(parent, ctx, c, context.Cause(ctx), &result)
			return
		}
		state, message := "succeeded", ""
		if err != nil {
			state = "failed"
			message = err.Error()
		}
		if e := c.FinishRecovery(ctx, state, message, result); e != nil {
			return
		}
		d = c.Deployment
		if state == "succeeded" {
			emit(cluster.Event{Type: "recovered", Message: fmt.Sprintf("Revision %d workload configuration restored; the attempted release remains failed", d.RecoveryRevision)})
		} else {
			emit(cluster.Event{Type: "recovery_failed", Message: message})
		}
	}
	message := d.Error
	if d.RecoveryState == "succeeded" {
		message += "; previous healthy workload configuration restored"
	} else {
		message += "; recovery " + d.RecoveryState + ": " + d.RecoveryError
	}
	w.finish(parent, c, "failed", message, d.Result)
}

// deploymentRuntimeTimeout reserves each service's actual bounded readiness
// allowance, including omitted startup settings, before sequential deployment.
// The cluster still enforces each individual service timeout.
func deploymentRuntimeTimeout(runtime Runtime, app spec.Application, fallback time.Duration) time.Duration {
	owner, ok := runtime.(interface{ ServiceRolloutTimeout() time.Duration })
	if !ok || owner.ServiceRolloutTimeout() <= 0 {
		return deploymentAttemptTimeout(app, fallback)
	}
	requested := 30 * time.Second
	for _, service := range app.Services {
		if service.Job != nil {
			if service.Job.Schedule == nil && service.Job.Invocation == nil {
				requested += time.Duration(service.Job.TimeoutSeconds)*time.Second + 30*time.Second
			}
			continue
		}
		if service.StartupTimeoutSeconds > 0 {
			requested += time.Duration(service.StartupTimeoutSeconds) * time.Second
		} else {
			requested += owner.ServiceRolloutTimeout()
		}
		requested += recreateGrace(service)
	}
	if len(app.Services) == 0 {
		return fallback
	}
	return max(fallback, requested)
}

// deploymentAttemptTimeout expands the existing worker deadline only for
// reviewed workload budgets. Reconciliation is sequential, so declared startup
// waits and deployment jobs are added. The application schema bounds both the
// service count and every individual timeout.
func deploymentAttemptTimeout(app spec.Application, fallback time.Duration) time.Duration {
	requested := time.Duration(0)
	explicit := false
	for _, service := range app.Services {
		if service.Job != nil {
			if service.Job.Schedule == nil && service.Job.Invocation == nil {
				if !explicit {
					requested = 30 * time.Second
					explicit = true
				}
				requested += time.Duration(service.Job.TimeoutSeconds)*time.Second + 30*time.Second
			}
			continue
		}
		grace := time.Duration(0)
		if service.TerminationGraceSeconds != 0 {
			grace = recreateGrace(service)
		}
		if service.StartupTimeoutSeconds != 0 || grace > 0 {
			if !explicit {
				requested = 30 * time.Second
				explicit = true
			}
			requested += time.Duration(service.StartupTimeoutSeconds)*time.Second + grace
		}
	}
	if !explicit {
		return fallback
	}
	return max(fallback, requested)
}

// recreateGrace is the time a Recreate rollout spends waiting for the old pods
// to stop, which comes out of the same deadline as their startup.
func recreateGrace(service spec.Service) time.Duration {
	if spec.Recreates(service) {
		return spec.TerminationGrace(service)
	}
	return 0
}

func deploymentRecoveryBudgetSpec(deployment store.Deployment, previous *store.Deployment) spec.Application {
	if deployment.RecoveryState == "running" && deployment.RecoverySpec != nil {
		return *deployment.RecoverySpec
	}
	if previous != nil && previous.ResolvedSpec != nil {
		return *previous.ResolvedSpec
	}
	return deployment.Spec
}

func deploymentOperationTimeout(base, deploy, recovery time.Duration) time.Duration {
	if deploy <= base*2/3 && recovery <= base/2 {
		return base
	}
	return max(base, deploy+recovery+30*time.Second)
}

func (w *Worker) handleFailure(parent, ctx context.Context, c *store.Claim, err error, result any) {
	cause := context.Cause(ctx)
	if parent.Err() != nil || errors.Is(cause, errDatabase) {
		return
	} // Leave running for restart/resume.
	status := "failed"
	message := err.Error()
	if errors.Is(cause, errCancelled) || errors.Is(cause, errAuthority) {
		status = "cancelled"
		message = cause.Error()
	}
	if result == nil {
		result = map[string]any{"status": status, "observed_at": time.Now().UTC()}
	}
	w.finish(parent, c, status, message, result)
}
func (w *Worker) finish(ctx context.Context, c *store.Claim, status, message string, result any) {
	d := c.Deployment
	finishCtx, done := context.WithTimeout(ctx, 5*time.Second)
	defer done()
	if d.RecoveryState == "running" && status != "succeeded" {
		// Cancellation, revoked authority or a timeout terminates recovery too.
		// Process/database interruptions never reach finish and remain resumable.
		if err := c.FinishRecovery(finishCtx, "failed", "Recovery stopped: "+message, result); err != nil {
			slog.Warn("recovery finalization deferred until database recovery", "operation", d.ID)
			return
		}
	}
	if err := c.Finish(finishCtx, status, message, result); err != nil {
		slog.Warn("operation finalization deferred until database recovery", "operation", d.ID)
		return
	}
	if status != "succeeded" {
		_ = w.Store.Event(finishCtx, d.ID, status, message, "")
	}
	slog.Info("deployment finished", "operation", d.ID, "status", status)
}

// Resync is bounded and reads only managed applications. Kubernetes is the
// source of runtime truth; PostgreSQL snapshots include their observation time.
func (w *Worker) Resync(ctx context.Context) {
	timer := time.NewTicker(15 * time.Second)
	defer timer.Stop()
	cursor := ""
	var renewalRound uint64
	refreshes := map[string]bindingRefresh{}
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			rows, err := w.Store.Pool.Query(ctx, "SELECT id FROM applications WHERE id>$1 ORDER BY id LIMIT 50", cursor)
			if err != nil {
				continue
			}
			ids := []string{}
			for rows.Next() {
				var id string
				if rows.Scan(&id) == nil {
					ids = append(ids, id)
				}
			}
			rows.Close()
			if len(ids) == 0 {
				cursor = ""
				renewalRound++
				continue
			}
			cursor = ids[len(ids)-1]
			runtime := w.background()
			for _, id := range ids {
				if ctx.Err() != nil {
					return
				}
				a, err := w.Store.Application(ctx, id)
				if err != nil {
					continue
				}
				effective, e := w.Store.ObservedSpec(ctx, a)
				if e != nil {
					continue
				}
				a.Spec = effective
				w.renewCertificates(ctx, runtime, a, renewalRound, refreshes)
				observeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
				o, err := runtime.Observe(observeCtx, cluster.Target{Project: a.Project, Environment: a.Environment, ApplicationID: a.ID, Revision: a.Revision, Spec: a.Spec})
				cancel()
				if err != nil {
					// Keep the last good observation rather than replacing it
					// with an empty one; its timestamp shows how old it is.
					slog.Warn("runtime observation failed", "application", id, "error", err)
					continue
				}
				_, err = w.Store.Pool.Exec(ctx, "UPDATE applications SET observed=$2 WHERE id=$1 AND revision=$3", id, store.JSON(o), a.Revision)
				if err != nil {
					slog.Debug(fmt.Sprintf("runtime observation for %s deferred", id))
				}
			}
		}
	}
}

// background returns the runtime for the periodic resync. A cluster client
// gives it a separate rate limiter so resync load cannot starve deployments.
func (w *Worker) background() Runtime {
	if client, ok := w.Cluster.(*cluster.Client); ok && client != nil {
		return client.Background()
	}
	return w.Cluster
}

// bindingRefreshInterval bounds how often the resync re-resolves one
// service's database bindings. Each refresh observes every bound managed
// database live (tens of Kubernetes requests and pod execs), so running it on
// every 15-second pass for every application exhausted the client's rate
// limit. Database issuers renew 30 days and leaf certificates well before
// expiry, so ten minutes keeps CA trust rotation far ahead of any expiry. A
// change to a bound database's revision or CA fingerprint refreshes on the
// next pass, and a refresh that started a rollout is checked again on the
// next pass until its pods are verified.
const bindingRefreshInterval = 10 * time.Minute

type bindingRefresh struct {
	at  time.Time
	key string
}

// bindingRefreshDue is the refresh cadence: never refreshed, the bound
// databases changed, or the interval passed.
func bindingRefreshDue(last bindingRefresh, key string, now time.Time) bool {
	return last.at.IsZero() || last.key != key || now.Sub(last.at) >= bindingRefreshInterval
}

// bindingRefreshKey identifies the stored state of the managed databases a
// service binds: identity, revision and observed CA fingerprint.
func (w *Worker) bindingRefreshKey(ctx context.Context, svc spec.Service) (string, error) {
	ids := []string{}
	for _, b := range svc.Bindings {
		if b.ManagedDatabase != "" {
			ids = append(ids, b.ManagedDatabase)
		}
	}
	if len(ids) == 0 {
		return "", nil
	}
	var key string
	err := w.Store.Pool.QueryRow(ctx, "SELECT COALESCE(string_agg(id||':'||revision||':'||COALESCE(observation->'tls'->>'ca_fingerprint',''),',' ORDER BY id),'') FROM managed_databases WHERE id=ANY($1)", ids).Scan(&key)
	return key, err
}

// Maintenance shares the deployment claim and rechecks it before each write.
func (w *Worker) renewCertificates(parent context.Context, runtime Runtime, a store.Application, round uint64, refreshes map[string]bindingRefresh) {
	names := []string{}
	for _, name := range spec.Names(a.Spec) {
		needsMaintenance := false
		for _, mount := range a.Spec.Services[name].CertificateMounts {
			if mount.Source == "ingress" {
				needsMaintenance = true
				break
			}
		}
		for _, b := range a.Spec.Services[name].Bindings {
			needsMaintenance = needsMaintenance || b.ManagedDatabase != "" || b.ExternalDatabase != "" || b.Password != nil || b.ModelGateway != ""
		}
		if len(a.Spec.Services[name].PrivateEgress) > 0 {
			needsMaintenance = true
		}
		if needsMaintenance {
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		return
	}
	selected := names[round%uint64(len(names))]
	ctx, cancel := context.WithTimeout(parent, 25*time.Second)
	defer cancel()
	claim, err := w.Store.ClaimRuntime(ctx, a.ID, a.Revision)
	if err != nil || claim == nil {
		return
	}
	defer claim.Release()
	target := cluster.Target{Project: a.Project, Environment: a.Environment, ApplicationID: a.ID, Revision: a.Revision, Spec: a.Spec, BeforeStep: claim.Check}
	emit := func(event cluster.Event) {
		_ = w.Store.Event(ctx, claim.OperationID, event.Type, event.Message, event.Service)
	}
	err = runtime.RenewBackendCertificates(ctx, target, emit, selected)
	if err == nil {
		if runtime, ok := runtime.(interface {
			RefreshExternalDatabaseEgress(context.Context, cluster.Target, func(cluster.Event), string) error
		}); ok {
			err = runtime.RefreshExternalDatabaseEgress(ctx, target, emit, selected)
		}
	}
	refreshID := a.ID + "/" + selected
	key, keyErr := w.bindingRefreshKey(ctx, a.Spec.Services[selected])
	if err == nil && keyErr == nil && bindingRefreshDue(refreshes[refreshID], key, time.Now()) {
		rolledOut := false
		refreshEmit := func(event cluster.Event) {
			rolledOut = rolledOut || event.Type == "binding_rollout"
			emit(event)
		}
		if runtime, ok := runtime.(interface {
			RefreshDatabaseBindings(context.Context, cluster.Target, func(cluster.Event), string) error
		}); ok {
			err = runtime.RefreshDatabaseBindings(ctx, target, refreshEmit, selected)
		} else if runtime, ok := runtime.(interface {
			RenewDatabaseTrust(context.Context, cluster.Target, func(cluster.Event), string) error
		}); ok {
			err = runtime.RenewDatabaseTrust(ctx, target, refreshEmit, selected)
		}
		if rolledOut {
			delete(refreshes, refreshID)
		} else {
			refreshes[refreshID] = bindingRefresh{at: time.Now(), key: key}
		}
	}
	if err != nil && ctx.Err() == nil {
		slog.Debug("automatic certificate renewal deferred", "application", a.ID)
	}
}
