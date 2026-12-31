package cluster

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hakopod/hakopod/internal/spec"
	appsv1 "k8s.io/api/apps/v1"
	autoscalingv2 "k8s.io/api/autoscaling/v2"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/util/retry"
)

func ptr[T any](v T) *T { return &v }

// ServiceRolloutTimeout exposes the installation readiness allowance to the
// durable worker's complete deployment budget; it does not change readiness.
func (c *Client) ServiceRolloutTimeout() time.Duration {
	if c == nil {
		return 0
	}
	return c.options.RolloutTimeout
}

// Deploy is idempotent and serialized by the durable worker. It never performs
// automatic rollback: a failed group can be partial and is returned for the
// worker to record and recover as a separate auditable action.
func (c *Client) Deploy(ctx context.Context, target Target, emit func(Event)) (Observation, error) {
	if emit == nil {
		emit = func(Event) {}
	}
	normalized, err := spec.Normalize(target.Spec)
	if err != nil {
		return Observation{}, NotApplied(err)
	}
	target.Spec = spec.RuntimeEnvironment(normalized)
	for name, svc := range target.Spec.Services {
		if !strings.Contains(svc.Image, "@sha256:") {
			return Observation{}, NotApplied(fmt.Errorf("%s: deployment requires a resolved immutable image digest", name))
		}
		if (svc.Public || certificateOnlyIngress(svc)) && c.options.AppDomain == "" {
			return Observation{}, NotApplied(fmt.Errorf("%s: configure HAKOPOD_APP_DOMAIN before exposing a public service", name))
		}
	}
	if target.ApplicationID == "" {
		return Observation{}, NotApplied(fmt.Errorf("application ID is required"))
	}
	if err := beforeStep(ctx, target); err != nil {
		return Observation{}, NotApplied(err)
	}
	if err := c.resolveVirtualNetworks(ctx, &target); err != nil {
		return Observation{}, NotApplied(err)
	}
	// Delivery preflight reads the certificate this ingress carries, so the
	// certificate-only ingress has to exist before validation runs. Applying it
	// here is safe: it owns no workload and the apply is idempotent, so the
	// reconcile below leaves it untouched. Only the apply moves early; deleting
	// an ingress still waits until preflight has accepted the release.
	if err := c.reconcileCertificateIngresses(ctx, target); err != nil {
		return Observation{}, NotApplied(err)
	}
	preflight, err := c.ValidateDeliveryWithReport(ctx, target)
	if err != nil {
		return Observation{}, NotApplied(err)
	}
	target.sharedVolumeNodes = preflight.sharedVolumeNodes
	if err := c.validateWorkloadKinds(ctx, target); err != nil {
		return Observation{}, NotApplied(err)
	}
	target.policy, err = c.workloadPolicy(ctx, target)
	if err != nil {
		return Observation{}, NotApplied(err)
	}
	if err := c.snapshotWorkloadSecrets(ctx, &target); err != nil {
		return Observation{}, NotApplied(err)
	}
	if err := c.snapshotDatabaseBindings(ctx, &target); err != nil {
		return Observation{}, NotApplied(err)
	}
	if err := c.snapshotModelRuntime(ctx, &target); err != nil {
		return Observation{}, NotApplied(err)
	}
	if err := c.resolveGPURuntimeClass(ctx, &target); err != nil {
		return Observation{}, NotApplied(err)
	}
	target.privateEgress, err = c.resolvePrivateEgress(ctx, target, false)
	if err != nil {
		return Observation{}, NotApplied(err)
	}
	target.containerDaemon, err = c.resolveContainerDaemons(target)
	if err != nil {
		return Observation{}, NotApplied(err)
	}
	target.serverlessGatewayIPs, err = c.serverlessGatewaySources(ctx, target)
	if err != nil {
		return Observation{}, NotApplied(err)
	}
	if err := c.resolveNodeNetwork(ctx, &target); err != nil {
		return Observation{}, NotApplied(err)
	}
	// From here on the cluster may have changed, so failures report an
	// observation and are not marked NotApplied.
	if err := c.bootstrap(ctx, target); err != nil {
		return c.observationAfterFailure(target), err
	}
	if err := c.cleanupFiles(ctx, target); err != nil {
		return c.observationAfterFailure(target), err
	}
	if err := c.PreparePublicTCP(ctx, target); err != nil {
		return c.observationAfterFailure(target), err
	}
	emit(Event{Type: "policy", Message: "Namespace, resource budgets and network isolation policies applied before workload changes"})
	if err := sleepContext(ctx, c.options.PolicySettleTime); err != nil {
		return c.observationAfterFailure(target), err
	}
	// Establish stable DNS before starting containers. No service selects pods
	// outside this application; no private port is published as a NodePort.
	for _, name := range spec.Names(target.Spec) {
		svc := target.Spec.Services[name]
		if err := c.applyService(ctx, target, name, svc); err != nil {
			return c.observationAfterFailure(target), err
		}
		if err := c.reconcilePrivateIngress(ctx, target, name, svc); err != nil {
			return c.observationAfterFailure(target), err
		}
	}
	order, _ := spec.Order(target.Spec)
	if c.actionsReconcile != nil {
		if err := c.waitActions(ctx, target); err != nil {
			return c.observationAfterFailure(target), err
		}
	}
	if err := c.deployServices(ctx, target, order, emit); err != nil {
		observed := c.observationAfterFailure(target)
		var progress *DeploymentProgressError
		if errors.As(err, &progress) {
			observed.Attempt = &progress.Observation
		}
		return observed, err
	}

	if err := c.ReconcilePublicTCP(ctx, target); err != nil {
		return c.observationAfterFailure(target), err
	}
	if err := c.cleanupScheduledJobs(ctx, target); err != nil {
		return c.observationAfterFailure(target), err
	}
	if err := c.cleanupSessionTemplates(ctx, target); err != nil {
		return c.observationAfterFailure(target), err
	}
	if err := c.cleanupInvocationTemplates(ctx, target); err != nil {
		return c.observationAfterFailure(target), err
	}
	if err := c.cleanupJobs(ctx, target); err != nil {
		return c.observationAfterFailure(target), err
	}
	if err := c.cleanup(ctx, target); err != nil {
		return c.observationAfterFailure(target), err
	}
	if err := c.waitRetiredPods(ctx, target); err != nil {
		return c.observationAfterFailure(target), err
	}
	if err := c.cleanupRetiredSecrets(ctx, target); err != nil {
		return c.observationAfterFailure(target), err
	}
	if err := c.cleanupFiles(ctx, target); err != nil {
		return c.observationAfterFailure(target), err
	}
	if err := c.cleanupAWSIdentities(ctx, target); err != nil {
		return c.observationAfterFailure(target), err
	}
	if err := c.cleanupContainerDaemons(ctx, target); err != nil {
		return c.observationAfterFailure(target), err
	}
	if err := c.activateScheduledJobs(ctx, target); err != nil {
		return c.observationAfterFailure(target), err
	}
	observed, err := c.Observe(ctx, target)
	if err == nil && observed.Status != "healthy" && !(len(target.Spec.Services) == 0 && observed.Status == "empty") {
		err = fmt.Errorf("release did not remain healthy at final observation")
	}
	return observed, err
}

func (c *Client) deployServices(ctx context.Context, target Target, order []string, emit func(Event)) error {
	selected := target.ResumeServices
	if len(selected) == 0 {
		selected = append([]string(nil), order...)
	}
	for _, name := range selected {
		if _, ok := target.Spec.Services[name]; !ok {
			return fmt.Errorf("resume service %s is not in the accepted revision", name)
		}
	}
	return scheduleServices(ctx, target.Spec, selected, func(name string) error { return c.deployService(ctx, target, name, emit) }, emit)
}

func scheduleServices(ctx context.Context, app spec.Application, selectedNames []string, run func(string) error, emit func(Event)) error {
	order, _ := spec.Order(app)
	selected := map[string]bool{}
	for _, name := range selectedNames {
		selected[name] = true
	}
	pending := map[string]bool{}
	succeeded := map[string]bool{}
	failed := map[string]error{}
	attempted := []string{}
	for name := range selected {
		pending[name] = true
	}
	for len(pending) > 0 {
		ready := []string{}
		for _, name := range order {
			if !pending[name] {
				continue
			}
			blocked, wait := false, false
			for _, dep := range app.Services[name].DependsOn {
				if !selected[dep] {
					continue
				}
				if failed[dep] != nil {
					blocked = true
					break
				}
				if !succeeded[dep] {
					wait = true
				}
			}
			if blocked {
				err := fmt.Errorf("%s: dependency failed", name)
				failed[name] = err
				delete(pending, name)
				emit(Event{Type: "blocked", Service: name, Message: "A dependency failed; this service was not changed"})
			} else if !wait {
				ready = append(ready, name)
			}
		}
		if len(ready) == 0 {
			if len(pending) > 0 {
				return fmt.Errorf("deployment dependency scheduler made no progress")
			}
			break
		}
		if len(ready) > 4 {
			ready = ready[:4]
		}
		type result struct {
			name string
			err  error
		}
		results := make(chan result, len(ready))
		var wg sync.WaitGroup
		for _, name := range ready {
			delete(pending, name)
			attempted = append(attempted, name)
			wg.Add(1)
			go func(name string) {
				defer wg.Done()
				if err := ctx.Err(); err != nil {
					results <- result{name, err}
					return
				}
				results <- result{name, run(name)}
			}(name)
		}
		wg.Wait()
		close(results)
		for item := range results {
			if item.err != nil {
				failed[item.name] = item.err
			} else {
				succeeded[item.name] = true
			}
		}
	}
	if len(failed) > 0 {
		names := make([]string, 0, len(failed))
		succeededNames := make([]string, 0, len(succeeded))
		blockedNames := []string{}
		for name := range failed {
			names = append(names, name)
			if !slices.Contains(attempted, name) {
				blockedNames = append(blockedNames, name)
			}
		}
		for name := range succeeded {
			succeededNames = append(succeededNames, name)
		}
		sort.Strings(names)
		sort.Strings(attempted)
		sort.Strings(succeededNames)
		sort.Strings(blockedNames)
		return &DeploymentProgressError{Cause: failed[names[0]], Observation: DeploymentAttemptObservation{Attempted: attempted, Succeeded: succeededNames, Failed: names, Blocked: blockedNames}}
	}
	return nil
}

type DeploymentProgressError struct {
	Cause       error
	Observation DeploymentAttemptObservation
}

func (e *DeploymentProgressError) Error() string { return e.Cause.Error() }
func (e *DeploymentProgressError) Unwrap() error { return e.Cause }

func (c *Client) deployService(ctx context.Context, target Target, name string, emit func(Event)) error {
	svc := target.Spec.Services[name]
	if svc.Actions != nil {
		if c.actionsReconcile == nil {
			return fmt.Errorf("Managed Actions controller is unavailable")
		}
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if svc.Session != nil {
		if err := c.applySessionTemplate(ctx, target, name, svc); err != nil {
			return err
		}
		emit(Event{Type: "configured", Service: name, Message: "Session template configured. An authorized API request must start each worker."})
		return nil
	}
	if svc.Job != nil && svc.Job.Invocation != nil {
		if err := c.applyInvocationTemplate(ctx, target, name, svc); err != nil {
			return err
		}
		emit(Event{Type: "configured", Service: name, Message: "Invocation template configured; execution requires a scoped API request"})
		return nil
	}
	if svc.Job != nil && svc.Job.Schedule != nil {
		if err := c.applyScheduledJob(ctx, target, name, svc); err != nil {
			return err
		}
		emit(Event{Type: "scheduled", Service: name, Message: "Scheduled job configured with overlap prevention and bounded history"})
		return nil
	}
	if svc.Job != nil {
		emit(Event{Type: "applying", Service: name, Message: "Running deployment job; dependent services wait for successful completion"})
		if err := c.runJob(ctx, target, name, svc); err != nil {
			emit(Event{Type: "failed", Service: name, Message: err.Error()})
			return err
		}
		emit(Event{Type: "completed", Service: name, Message: "Deployment job completed successfully"})
		return nil
	}
	message := "Applying digest-pinned Deployment with readiness-gated rolling update"
	if target.policy != nil && target.policy.Recreate {
		message = "Replacing Deployment within its reserved capacity; traffic may briefly pause"
	}
	emit(Event{Type: "applying", Service: name, Message: message})
	if svc.Autoscaling == nil || svc.Suspended {
		if err := c.applyHPA(ctx, target, name, svc); err != nil {
			return fmt.Errorf("%s autoscaling: %w", name, err)
		}
	}
	generation, err := c.applyDeployment(ctx, target, name, svc)
	if err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	if svc.Autoscaling != nil && !svc.Suspended {
		if err := c.applyHPA(ctx, target, name, svc); err != nil {
			return fmt.Errorf("%s autoscaling: %w", name, err)
		}
	}
	if err := c.waitReady(ctx, target, name, generation); err != nil {
		emit(Event{Type: "failed", Service: name, Message: err.Error()})
		return err
	}
	if svc.Public {
		if err := c.applyIngress(ctx, target, name, svc); err != nil {
			return err
		}
		if err := c.reconcileServiceCustomHostnames(ctx, target, name, svc); err != nil {
			return fmt.Errorf("%s custom hostnames: %w", name, err)
		}
		automatic := false
		for _, mount := range svc.CertificateMounts {
			automatic = automatic || mount.Source == "ingress"
		}
		if automatic {
			if err := c.RenewBackendCertificates(ctx, target, emit, name); err != nil {
				return err
			}
			current, err := c.kube.AppsV1().Deployments(Namespace(target.ApplicationID)).Get(ctx, name, metav1.GetOptions{})
			if err != nil {
				return err
			}
			if err = c.waitReady(ctx, target, name, current.Generation); err != nil {
				return err
			}
		}
	}
	emit(Event{Type: "ready", Service: name, Message: "All desired replicas are ready on the new revision"})
	return nil
}

// ErrNotApplied marks a deploy that stopped before it changed anything in the
// cluster, such as a failed preflight or database health gate. There is
// nothing to recover and the running release is untouched.
var ErrNotApplied = errors.New("no workload was changed")

type notAppliedError struct{ err error }

func (e notAppliedError) Error() string   { return e.err.Error() }
func (e notAppliedError) Unwrap() []error { return []error{e.err, ErrNotApplied} }

// NotApplied wraps err so callers can tell, with errors.Is(err, ErrNotApplied),
// that the deploy changed nothing. The message is unchanged.
func NotApplied(err error) error {
	if err == nil {
		return nil
	}
	return notAppliedError{err}
}

func (c *Client) observationAfterFailure(target Target) Observation {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	observed, err := c.Observe(ctx, target)
	if err != nil {
		slog.Warn("observe after failed rollout", "application", target.ApplicationID, "error", err)
		return Observation{Status: "unknown", Services: []ServiceStatus{}, ObservedAt: time.Now().UTC()}
	}
	return observed
}

func sleepContext(ctx context.Context, duration time.Duration) error {
	timer := time.NewTimer(duration)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func (c *Client) bootstrap(ctx context.Context, t Target) error {
	if err := beforeStep(ctx, t); err != nil {
		return err
	}
	ns := Namespace(t.ApplicationID)
	api := c.kube.CoreV1().Namespaces()
	current, err := api.Get(ctx, ns, metav1.GetOptions{})
	labels := labelsFor(t, "")
	for _, svc := range t.Spec.Services {
		for _, b := range svc.Bindings {
			if b.ManagedDatabase != "" {
				labels["hakopod.io/database-access-"+b.ManagedDatabase] = "true"
			}
		}
	}
	maps.Copy(labels, modelNamespaceLabels(t))
	labels[scopeKey] = scopeLabel(t.Project, t.Environment)
	labels["pod-security.kubernetes.io/enforce"] = "restricted"
	labels["pod-security.kubernetes.io/enforce-version"] = "v1.35"
	labels["pod-security.kubernetes.io/warn"] = "restricted"
	for _, svc := range t.Spec.Services {
		if svc.Actions != nil {
			labels["pod-security.kubernetes.io/enforce"] = "privileged"
			labels["hakopod.io/workload-kind"] = "actions"
			break
		}
		// An approved node profile may run a privileged container; keep it in an
		// application of its own, because the namespace relaxes for every service.
		if svc.NodeProfile != "" {
			labels["pod-security.kubernetes.io/enforce"] = "privileged"
		}
	}
	if apierrors.IsNotFound(err) {
		_, err = api.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns, Labels: labels}}, metav1.CreateOptions{})
	} else if err == nil {
		if err := owned(current, t); err != nil {
			return err
		}
		for key := range current.Labels {
			if strings.HasPrefix(key, "hakopod.io/database-access-") || slices.Contains(modelLabels, key) {
				delete(current.Labels, key)
			}
		}
		for key, value := range labels {
			current.Labels[key] = value
		}
		_, err = api.Update(ctx, current, metav1.UpdateOptions{})
	}
	if err != nil {
		return fmt.Errorf("prepare application namespace: %w", err)
	}
	if err := c.applyPolicies(ctx, t); err != nil {
		return err
	}
	quota := &corev1.ResourceQuota{ObjectMeta: metav1.ObjectMeta{Name: "hakopod-budget", Namespace: ns, Labels: labelsFor(t, "")}, Spec: corev1.ResourceQuotaSpec{Hard: corev1.ResourceList{
		corev1.ResourceRequestsCPU: resource.MustParse("8"), corev1.ResourceLimitsCPU: resource.MustParse("16"),
		corev1.ResourceRequestsMemory: resource.MustParse("8Gi"), corev1.ResourceLimitsMemory: resource.MustParse("16Gi"),
		corev1.ResourceRequestsEphemeralStorage: resource.MustParse("4Gi"), corev1.ResourceLimitsEphemeralStorage: resource.MustParse("8Gi"),
		corev1.ResourcePods: resource.MustParse("64"), corev1.ResourceServices: resource.MustParse("25"), corev1.ResourcePersistentVolumeClaims: resource.MustParse("0"),
	}}}
	jobBudget := 20
	for _, svc := range t.Spec.Services {
		if svc.Job != nil && svc.Job.Schedule != nil {
			jobBudget += int(2*svc.Job.Schedule.HistoryLimit + 1)
		}
	}
	quota.Spec.Hard["count/jobs.batch"] = resource.MustParse(strconv.Itoa(jobBudget))
	quota.Spec.Hard["count/cronjobs.batch"] = resource.MustParse("20")
	quota.Spec.Hard["count/configmaps"] = resource.MustParse("256")
	quota.Spec.Hard["count/secrets"] = resource.MustParse("256")
	workloadQuota(quota, t.Spec)
	serviceResourceQuota(quota, t)
	if t.policy != nil {
		for name, value := range t.policy.Quota {
			quota.Spec.Hard[corev1.ResourceName(name)] = resource.MustParse(value)
		}
	}
	quotaAPI := c.kube.CoreV1().ResourceQuotas(ns)
	if err := beforeStep(ctx, t); err != nil {
		return err
	}
	old, err := quotaAPI.Get(ctx, quota.Name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		_, err = quotaAPI.Create(ctx, quota, metav1.CreateOptions{})
	} else if err == nil {
		if err := owned(old, t); err != nil {
			return err
		}
		old.Spec = quota.Spec
		_, err = quotaAPI.Update(ctx, old, metav1.UpdateOptions{})
	}
	if err != nil {
		return fmt.Errorf("apply resource budget: %w", err)
	}
	return nil
}

func deployment(t Target, name string, svc spec.Service, deadline time.Duration, readinessImages ...string) *appsv1.Deployment {
	svc = spec.EffectiveService(t.Spec, svc)
	labels := labelsFor(t, name)
	podLabels := labelsFor(t, name)
	podLabels[applicationNameKey] = t.Spec.Name
	for _, network := range svc.Networks {
		podLabels[networkKey(network)] = "true"
		if identity := t.SharedNetworks[network]; identity != "" {
			podLabels[sharedNetworkKey(t, identity)] = "true"
		}
	}
	profile := spec.EffectiveResources(svc)
	container := corev1.Container{Name: "app", Image: svc.Image, ImagePullPolicy: corev1.PullAlways,
		Command: svc.Command, Args: svc.Args, WorkingDir: svc.WorkingDir,
		Resources:       corev1.ResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse(profile.CPURequest), corev1.ResourceMemory: resource.MustParse(profile.MemoryRequest), corev1.ResourceEphemeralStorage: resource.MustParse("16Mi")}, Limits: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse(profile.CPULimit), corev1.ResourceMemory: resource.MustParse(profile.MemoryLimit), corev1.ResourceEphemeralStorage: resource.MustParse("128Mi")}},
		SecurityContext: &corev1.SecurityContext{AllowPrivilegeEscalation: ptr(false), Capabilities: &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}}},
	}
	// The kubelet evicts a pod whose emptyDirs and writable layers outgrow the
	// containers' ephemeral-storage limits, so large scratch space is added to
	// the app container and reserved for scheduling. Up to the former 128 MiB
	// ceiling the resources stay as they were, so existing pods do not roll.
	if scratch := spec.TemporaryDiskMiB(svc); scratch > 128 {
		container.Resources.Requests[corev1.ResourceEphemeralStorage] = resource.MustParse(strconv.FormatInt(16+scratch, 10) + "Mi")
		container.Resources.Limits[corev1.ResourceEphemeralStorage] = resource.MustParse(strconv.FormatInt(128+scratch, 10) + "Mi")
	}
	keys := make([]string, 0, len(svc.Env))
	for key := range svc.Env {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		container.Env = append(container.Env, corev1.EnvVar{Name: key, Value: svc.Env[key]})
	}
	startupTimeout := serviceStartupTimeout(svc, deadline)
	if svc.Port != 0 {
		handler := corev1.ProbeHandler{TCPSocket: &corev1.TCPSocketAction{Port: intstr.FromInt32(svc.Port)}}
		if svc.Healthcheck != "" {
			handler = corev1.ProbeHandler{HTTPGet: &corev1.HTTPGetAction{Path: svc.Healthcheck, Port: intstr.FromInt32(svc.Port), Scheme: corev1.URISchemeHTTP}}
		}
		container.ReadinessProbe = &corev1.Probe{ProbeHandler: handler, PeriodSeconds: 3, TimeoutSeconds: 2, FailureThreshold: 3, SuccessThreshold: 1}
		// A startup probe is deliberately TCP: a failing readiness endpoint must
		// not be silently reused as a liveness restart policy.
		container.StartupProbe = &corev1.Probe{ProbeHandler: corev1.ProbeHandler{TCPSocket: &corev1.TCPSocketAction{Port: intstr.FromInt32(svc.Port)}}, PeriodSeconds: 2, TimeoutSeconds: 2, FailureThreshold: int32((startupTimeout + 2*time.Second - 1) / (2 * time.Second))}
	}
	for _, p := range spec.ServicePorts(svc) {
		container.Ports = append(container.Ports, corev1.ContainerPort{Name: p.Name, ContainerPort: p.TargetPort, Protocol: corev1.Protocol(p.Protocol)})
	}
	seconds := int32(startupTimeout.Seconds())
	if seconds < 30 {
		seconds = 30
	}
	seconds += int32(recreateGrace(t, svc).Seconds())
	result := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: Namespace(t.ApplicationID), Labels: labels, Annotations: map[string]string{"hakopod.io/revision": strconv.FormatInt(t.Revision, 10), "hakopod.io/operation": t.OperationID}},
		Spec: appsv1.DeploymentSpec{Replicas: ptr(serviceReplicas(svc)), Selector: &metav1.LabelSelector{MatchLabels: labels}, RevisionHistoryLimit: ptr(int32(2)), MinReadySeconds: 2, ProgressDeadlineSeconds: &seconds,
			Strategy: appsv1.DeploymentStrategy{Type: appsv1.RollingUpdateDeploymentStrategyType, RollingUpdate: &appsv1.RollingUpdateDeployment{MaxSurge: ptr(intstr.FromInt32(1)), MaxUnavailable: ptr(intstr.FromInt32(0))}},
			Template: corev1.PodTemplateSpec{ObjectMeta: metav1.ObjectMeta{Labels: podLabels}, Spec: corev1.PodSpec{AutomountServiceAccountToken: ptr(false), TerminationGracePeriodSeconds: ptr(int64(30)), EnableServiceLinks: ptr(false),
				SecurityContext: &corev1.PodSecurityContext{RunAsNonRoot: ptr(true), RunAsUser: ptr(int64(10001)), RunAsGroup: ptr(int64(10001)), SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault}}, Containers: []corev1.Container{container},
			}},
		},
	}
	if svc.RestartNonce != "" {
		result.Spec.Template.Annotations = map[string]string{"hakopod.io/restart-nonce": svc.RestartNonce}
	}
	if t.policy != nil && t.policy.Recreate {
		result.Spec.Strategy = appsv1.DeploymentStrategy{Type: appsv1.RecreateDeploymentStrategyType}
	}
	configureWorkload(result, svc)
	configureGPURuntime(t, svc, &result.Spec.Template.Spec)
	configureSharedReadWriteOnce(t, name, &result.Spec.Template.Spec)
	configureFiles(t, name, svc, &result.Spec.Template.Spec)
	configureSidecars(t, name, svc, &result.Spec.Template.Spec)
	applyBackendCertificateMounts(svc, &result.Spec.Template.Spec)
	applyDatabaseTrustMount(t, name, &result.Spec.Template.Spec)
	image := ""
	if len(readinessImages) > 0 {
		image = readinessImages[0]
	}
	configureReadiness(svc, &result.Spec.Template.Spec, image)
	configureBindingProbe(svc, &result.Spec.Template.Spec, image)
	configureIsolationGate(t, &result.Spec.Template.Spec)
	applyWorkloadPolicy(t.policy, &result.Spec.Template.Spec)
	return result
}

func serviceStartupTimeout(svc spec.Service, fallback time.Duration) time.Duration {
	if svc.StartupTimeoutSeconds != 0 {
		return time.Duration(svc.StartupTimeoutSeconds) * time.Second
	}
	return fallback
}

func (c *Client) applyDeployment(ctx context.Context, t Target, name string, svc spec.Service) (int64, error) {
	if err := beforeStep(ctx, t); err != nil {
		return 0, err
	}
	if err := c.prepareStorage(ctx, t, name, svc); err != nil {
		return 0, err
	}
	if err := c.prepareWorkloadSecrets(ctx, t, name, svc); err != nil {
		return 0, err
	}
	resolved, err := c.resolveBackendCertificates(ctx, t, name, svc, true)
	if err != nil {
		return 0, err
	}
	svc = resolved
	if err := c.prepareFiles(ctx, t, name, svc); err != nil {
		return 0, err
	}
	if err := c.prepareSidecarSecrets(ctx, t, name, svc); err != nil {
		return 0, err
	}
	api := c.kube.AppsV1().Deployments(Namespace(t.ApplicationID))
	wanted := deployment(t, name, svc, c.options.RolloutTimeout, c.options.ReadinessProbeImage)
	if _, err := c.pinResolvedWorkloadEnvironment(ctx, t, name, &wanted.Spec.Template); err != nil {
		return 0, err
	}
	if err := c.prepareAWSIdentity(ctx, t, name, svc, wanted); err != nil {
		return 0, err
	}
	if err := c.prepareContainerDaemon(ctx, t, name, svc, wanted); err != nil {
		return 0, err
	}
	if err := c.prepareRuntimeProfile(ctx, t, name, svc, wanted); err != nil {
		return 0, err
	}
	if err := c.prepareNodeProfile(t, name, svc, wanted); err != nil {
		return 0, err
	}
	if err := c.prepareRegistryCredential(ctx, t, name, svc, wanted); err != nil {
		return 0, err
	}
	// Patches go last so the guard compares against everything Hakopod set.
	if wanted, err = patchDeployment(name, svc, wanted); err != nil {
		return 0, err
	}
	var generation int64
	template := wanted
	err = retry.RetryOnConflict(retry.DefaultRetry, func() error {
		if err := beforeStep(ctx, t); err != nil {
			return err
		}
		wanted := template.DeepCopy()
		current, err := api.Get(ctx, name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			created, err := api.Create(ctx, wanted, metav1.CreateOptions{})
			if err != nil {
				return err
			}
			generation = created.Generation
			return nil
		}
		if err != nil {
			return err
		}
		if err := owned(current, t); err != nil {
			return err
		}
		// HPA owns /spec/replicas after creation. Secret-reload and other controller
		// annotations on both Deployment and PodTemplate retain their ownership.
		// A resumed zero-replica target must return to the saved minimum before HPA can act.
		if svc.Autoscaling != nil && !svc.Suspended && current.Spec.Replicas != nil && *current.Spec.Replicas > 0 {
			wanted.Spec.Replicas = current.Spec.Replicas
		}
		if wanted.Spec.Template.Annotations == nil {
			wanted.Spec.Template.Annotations = map[string]string{}
		}
		patched := patchedAnnotations(current.Spec.Template.Annotations)
		for key, value := range current.Spec.Template.Annotations {
			if key != "hakopod.io/restart-nonce" && key != runtimeProfileAnnotation && key != environmentSnapshotLabel && !patched[key] {
				wanted.Spec.Template.Annotations[key] = value
			}
		}
		dropPatchedAnnotations(current.Annotations)
		for key, value := range wanted.Annotations {
			if current.Annotations == nil {
				current.Annotations = make(map[string]string)
			}
			current.Annotations[key] = value
		}
		// A new desired revision, including manual stop/resume, owns runtime state.
		delete(current.Annotations, idleHTTPAnnotation)
		current.Labels = wanted.Labels
		current.Spec = wanted.Spec
		updated, err := api.Update(ctx, current, metav1.UpdateOptions{})
		if err != nil {
			return err
		}
		generation = updated.Generation
		return nil
	})
	return generation, err
}

func (c *Client) applyService(ctx context.Context, t Target, name string, svc spec.Service) error {
	if err := beforeStep(ctx, t); err != nil {
		return err
	}
	if err := c.applyActivationService(ctx, t, name, svc); err != nil {
		return err
	}
	api := c.kube.CoreV1().Services(Namespace(t.ApplicationID))
	current, err := api.Get(ctx, name, metav1.GetOptions{})
	if len(spec.ServicePorts(svc)) == 0 {
		if apierrors.IsNotFound(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if err := owned(current, t); err != nil {
			return err
		}
		return api.Delete(ctx, name, deleteOptions(current))
	}
	wanted, patchErr := patchService(name, svc, serviceObject(t, name, svc))
	if patchErr != nil {
		return patchErr
	}
	if apierrors.IsNotFound(err) {
		_, err = api.Create(ctx, wanted, metav1.CreateOptions{})
		return err
	}
	if err != nil {
		return err
	}
	if err := owned(current, t); err != nil {
		return err
	}
	current.Spec.Selector, current.Spec.Ports, current.Spec.Type = wanted.Spec.Selector, wanted.Spec.Ports, wanted.Spec.Type
	// Fields a patch may set; the API server restores defaults when one is removed.
	current.Spec.SessionAffinity, current.Spec.SessionAffinityConfig = wanted.Spec.SessionAffinity, wanted.Spec.SessionAffinityConfig
	current.Spec.PublishNotReadyAddresses, current.Spec.InternalTrafficPolicy, current.Spec.TrafficDistribution = wanted.Spec.PublishNotReadyAddresses, wanted.Spec.InternalTrafficPolicy, wanted.Spec.TrafficDistribution
	current.Labels = wanted.Labels
	if current.Annotations == nil {
		current.Annotations = map[string]string{}
	}
	dropPatchedAnnotations(current.Annotations)
	for key, value := range wanted.Annotations {
		current.Annotations[key] = value
	}
	_, err = api.Update(ctx, current, metav1.UpdateOptions{})
	return err
}

// serviceObject is the ClusterIP Service Hakopod generates for a service's
// declared ports, before any Kubernetes patch.
func serviceObject(t Target, name string, svc spec.Service) *corev1.Service {
	wanted := &corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: Namespace(t.ApplicationID), Labels: labelsFor(t, name)}, Spec: corev1.ServiceSpec{Type: corev1.ServiceTypeClusterIP, Selector: labelsFor(t, name)}}
	if svc.Serverless != nil {
		wanted.Labels[serverlessBackendLabel] = "true"
	}
	for _, p := range spec.ServicePorts(svc) {
		wanted.Spec.Ports = append(wanted.Spec.Ports, corev1.ServicePort{Name: p.Name, Port: p.Port, TargetPort: intstr.FromInt32(p.TargetPort), Protocol: corev1.Protocol(p.Protocol)})
	}
	return wanted
}

func (c *Client) hostname(t Target, service string) string {
	// One label before the operator domain works with a wildcard certificate.
	return service + "-" + ownerID(t.ApplicationID)[:12] + "." + strings.Trim(c.options.AppDomain, ".")
}

func (c *Client) serviceURL(t Target, service string) string {
	scheme := "http"
	if c.options.TLSIssuer != "" || t.Spec.Services[service].TLS != nil {
		scheme = "https"
	}
	host := c.hostname(t, service)
	port := c.options.PublicPort
	if scheme == "https" {
		port = c.options.PublicHTTPSPort
		if port == 0 && c.options.TLSIssuer != "" {
			port = c.options.PublicPort
		}
	}
	if port > 0 && !((scheme == "http" && port == 80) || (scheme == "https" && port == 443)) {
		host = net.JoinHostPort(host, strconv.Itoa(port))
	}
	return scheme + "://" + host
}

func (c *Client) applyIngress(ctx context.Context, t Target, name string, svc spec.Service) error {
	if err := beforeStep(ctx, t); err != nil {
		return err
	}
	api := c.kube.NetworkingV1().Ingresses(Namespace(t.ApplicationID))
	wanted, err := c.ingressObject(ctx, t, name, svc)
	if err != nil {
		return err
	}
	if wanted, err = patchIngress(name, svc, wanted); err != nil {
		return err
	}
	current, err := api.Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		_, err = api.Create(ctx, wanted, metav1.CreateOptions{})
		return err
	}
	if err != nil {
		return err
	}
	if err := owned(current, t); err != nil {
		return err
	}
	current.Spec, current.Labels = wanted.Spec, wanted.Labels
	current.Annotations = mergeIngressAnnotations(current.Annotations, wanted.Annotations)
	_, err = api.Update(ctx, current, metav1.UpdateOptions{})
	return err
}

// mergeIngressAnnotations replaces the annotations Hakopod generates and keeps
// those another controller added. It returns a new map.
func mergeIngressAnnotations(current, wanted map[string]string) map[string]string {
	out := map[string]string{}
	for key, value := range current {
		out[key] = value
	}
	dropPatchedAnnotations(out)
	for _, key := range []string{"haproxy.org/timeout-server", "cert-manager.io/cluster-issuer", "cert-manager.io/issuer", "haproxy.org/ssl-redirect", "haproxy.org/server-proto"} {
		delete(out, key)
	}
	for key, value := range wanted {
		out[key] = value
	}
	return out
}

// ingressObject is the ingress Hakopod generates for a service, before any
// Kubernetes patch. It reads approved domains and TLS state but writes nothing.
func (c *Client) ingressObject(ctx context.Context, t Target, name string, svc spec.Service) (*networkingv1.Ingress, error) {
	pathType := networkingv1.PathTypePrefix
	wanted := &networkingv1.Ingress{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: Namespace(t.ApplicationID), Labels: labelsFor(t, name)}, Spec: networkingv1.IngressSpec{IngressClassName: ptr(c.options.IngressClass), Rules: []networkingv1.IngressRule{{Host: c.hostname(t, name), IngressRuleValue: networkingv1.IngressRuleValue{HTTP: &networkingv1.HTTPIngressRuleValue{Paths: []networkingv1.HTTPIngressPath{{Path: "/", PathType: &pathType, Backend: networkingv1.IngressBackend{Service: &networkingv1.IngressServiceBackend{Name: name, Port: networkingv1.ServiceBackendPort{Number: svc.Port}}}}}}}}}}}
	hosts, err := c.serviceHostnames(ctx, t, name)
	if err != nil {
		return nil, err
	}
	for _, host := range hosts[1:] {
		rule := wanted.Spec.Rules[0].DeepCopy()
		rule.Host = host
		rule.HTTP.Paths[0].Backend.Service.Port.Number = c.httpHostPort(t, name, host)
		wanted.Spec.Rules = append(wanted.Spec.Rules, *rule)
	}
	if svc.Serverless != nil {
		for i := range wanted.Spec.Rules {
			wanted.Spec.Rules[i].HTTP.Paths[0].Backend.Service.Name = ActivationServiceName(name)
		}
		wanted.Annotations = map[string]string{"haproxy.org/timeout-server": strconv.Itoa(svc.Serverless.StartupTimeoutSeconds+svc.Serverless.RequestTimeoutSeconds+10) + "s"}
	}
	if len(svc.PublicPaths) > 0 {
		exact := networkingv1.PathTypeExact
		for i := range wanted.Spec.Rules {
			http := wanted.Spec.Rules[i].HTTP
			all := http.Paths[0]
			http.Paths = make([]networkingv1.HTTPIngressPath, 0, len(svc.PublicPaths))
			for _, path := range svc.PublicPaths {
				rule := *all.DeepCopy()
				rule.Path, rule.PathType = path, &exact
				http.Paths = append(http.Paths, rule)
			}
		}
	}
	if certificateOnlyIngress(svc) {
		// The API server rejects an ingress with neither rules nor a default
		// backend, and this service has no HTTP backend to route to, so carry
		// the hostname alone. cert-manager reads only the TLS block and the
		// issuer annotation; the proxy logs one benign missing-rules warning.
		wanted.Spec.Rules = []networkingv1.IngressRule{{Host: c.hostname(t, name)}}
	}
	if svc.IngressTimeoutSeconds > 0 {
		// Only the server timeout is per ingress; the client timeout does not
		// run while HAProxy waits for this backend's response.
		if wanted.Annotations == nil {
			wanted.Annotations = map[string]string{}
		}
		wanted.Annotations["haproxy.org/timeout-server"] = strconv.Itoa(int(svc.IngressTimeoutSeconds)) + "s"
	}
	if svc.BackendHTTP2 {
		// HAProxy speaks HTTP/1.1 to backends unless the ingress asks for h2, which gRPC needs.
		if wanted.Annotations == nil {
			wanted.Annotations = map[string]string{}
		}
		wanted.Annotations["haproxy.org/server-proto"] = "h2"
	}
	if err := c.configureTLSIngress(ctx, t, name, svc, wanted); err != nil {
		return nil, err
	}
	return wanted, nil
}

func deleteOptions(meta metav1.Object) metav1.DeleteOptions {
	uid, rv := meta.GetUID(), meta.GetResourceVersion()
	return metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &uid, ResourceVersion: &rv}}
}

// reconcilePrivateIngress runs before workloads for services without public
// HTTP. A service published only over raw TCP that follows its ingress
// certificate keeps a certificate-only ingress, created early so cert-manager
// can issue before the workload mounts the certificate. Deleting it on every
// release would re-request the certificate each time and hit ACME rate limits.
func (c *Client) reconcilePrivateIngress(ctx context.Context, t Target, name string, svc spec.Service) error {
	if svc.Public {
		return nil
	}
	if certificateOnlyIngress(svc) {
		return c.applyIngress(ctx, t, name, svc)
	}
	return c.deleteIngress(ctx, t, name)
}

func (c *Client) deleteIngress(ctx context.Context, t Target, name string) error {
	if err := beforeStep(ctx, t); err != nil {
		return err
	}
	api := c.kube.NetworkingV1().Ingresses(Namespace(t.ApplicationID))
	current, err := api.Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := owned(current, t); err != nil {
		return err
	}
	return api.Delete(ctx, name, deleteOptions(current))
}

// Total budget for cert-manager to issue a certificate-only ingress certificate
// on a first release. It is a hard bound: the release fails when it expires.
const certificateIssueTimeout = 90 * time.Second

// A service that mounts its own ingress certificate needs that ingress, and the
// certificate behind it, before delivery preflight inspects the mount. Applying
// the ingress early is idempotent and creates no workload.
func (c *Client) reconcileCertificateIngresses(ctx context.Context, t Target) error {
	for _, name := range spec.Names(t.Spec) {
		svc := t.Spec.Services[name]
		if !certificateOnlyIngress(svc) {
			continue
		}
		if err := c.applyIngress(ctx, t, name, svc); err != nil {
			return err
		}
		if err := c.waitIngressCertificate(ctx, t, name); err != nil {
			return err
		}
	}
	return nil
}

// cert-manager issues into the ingress TLS Secret asynchronously, so a first
// release waits a bounded time for it rather than failing until a later retry.
func (c *Client) waitIngressCertificate(ctx context.Context, t Target, service string) error {
	ingress, err := c.kube.NetworkingV1().Ingresses(Namespace(t.ApplicationID)).Get(ctx, service, metav1.GetOptions{})
	if err != nil {
		return fmt.Errorf("%s: service ingress is unavailable", service)
	}
	hostname := c.hostname(t, service)
	name := ""
	for _, entry := range ingress.Spec.TLS {
		for _, host := range entry.Hosts {
			if host == hostname && entry.SecretName != "" {
				name = entry.SecretName
			}
		}
	}
	if name == "" {
		return fmt.Errorf("%s: configure a TLS issuer before mounting this service's ingress certificate", service)
	}
	api := c.kube.CoreV1().Secrets(Namespace(t.ApplicationID))
	deadline := time.Now().Add(certificateIssueTimeout)
	for {
		_, err := api.Get(ctx, name, metav1.GetOptions{})
		if err == nil {
			return nil
		}
		if !apierrors.IsNotFound(err) {
			return fmt.Errorf("%s: ingress certificate storage is unavailable", service)
		}
		if !time.Now().Before(deadline) {
			return fmt.Errorf("%s: no certificate was issued for %s within %s; check that cert-manager is running and that %s resolves to this cluster", service, hostname, certificateIssueTimeout, hostname)
		}
		if err := sleepContext(ctx, 3*time.Second); err != nil {
			return err
		}
	}
}

func (c *Client) applyHPA(ctx context.Context, t Target, name string, svc spec.Service) error {
	if err := beforeStep(ctx, t); err != nil {
		return err
	}
	api := c.kube.AutoscalingV2().HorizontalPodAutoscalers(Namespace(t.ApplicationID))
	current, err := api.Get(ctx, name, metav1.GetOptions{})
	if svc.Autoscaling == nil || svc.Suspended {
		if apierrors.IsNotFound(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if err := owned(current, t); err != nil {
			return err
		}
		return api.Delete(ctx, name, deleteOptions(current))
	}
	a := svc.Autoscaling
	wanted := &autoscalingv2.HorizontalPodAutoscaler{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: Namespace(t.ApplicationID), Labels: labelsFor(t, name)}, Spec: autoscalingv2.HorizontalPodAutoscalerSpec{
		ScaleTargetRef: autoscalingv2.CrossVersionObjectReference{APIVersion: "apps/v1", Kind: "Deployment", Name: name}, MinReplicas: &a.MinReplicas, MaxReplicas: a.MaxReplicas,
		Metrics:  []autoscalingv2.MetricSpec{{Type: autoscalingv2.ResourceMetricSourceType, Resource: &autoscalingv2.ResourceMetricSource{Name: corev1.ResourceCPU, Target: autoscalingv2.MetricTarget{Type: autoscalingv2.UtilizationMetricType, AverageUtilization: &a.TargetCPU}}}},
		Behavior: &autoscalingv2.HorizontalPodAutoscalerBehavior{ScaleDown: &autoscalingv2.HPAScalingRules{StabilizationWindowSeconds: ptr(int32(300))}},
	}}
	if apierrors.IsNotFound(err) {
		_, err = api.Create(ctx, wanted, metav1.CreateOptions{})
		return err
	}
	if err != nil {
		return err
	}
	if err := owned(current, t); err != nil {
		return err
	}
	current.Spec = wanted.Spec
	_, err = api.Update(ctx, current, metav1.UpdateOptions{})
	return err
}

// rolloutGrace covers scheduling and the image pull. The startup probe already
// gets the whole startup timeout once the container runs, so waiting only that
// long reported failure for pods that became ready moments later.
func rolloutGrace(timeout time.Duration) time.Duration {
	return min(timeout/2, 60*time.Second)
}

// recreateGrace is how long a Recreate rollout of svc can wait for its old
// pods to stop before it starts new ones. Rolling updates do not wait.
func recreateGrace(t Target, svc spec.Service) time.Duration {
	if spec.Recreates(svc) || t.policy != nil && t.policy.Recreate {
		return spec.TerminationGrace(svc)
	}
	return 0
}

func (c *Client) waitReady(ctx context.Context, t Target, service string, generation int64) error {
	timeout := serviceStartupTimeout(t.Spec.Services[service], c.options.RolloutTimeout)
	budget := timeout + rolloutGrace(timeout) + recreateGrace(t, t.Spec.Services[service])
	waitCtx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	err := c.awaitReady(waitCtx, t, service, generation, budget)
	if err != nil && errors.Is(waitCtx.Err(), context.DeadlineExceeded) && ctx.Err() == nil {
		// One last look before declaring failure: a pod that turned ready as
		// the deadline passed is a successful rollout.
		check, done := context.WithTimeout(ctx, 5*time.Second)
		defer done()
		if ready, _ := c.rolloutReady(check, t, service, generation); ready {
			return nil
		}
	}
	return err
}

func (c *Client) rolloutReady(ctx context.Context, t Target, service string, generation int64) (bool, error) {
	current, err := c.kube.AppsV1().Deployments(Namespace(t.ApplicationID)).Get(ctx, service, metav1.GetOptions{})
	if err != nil {
		return false, err
	}
	if current.Generation < generation || !readyDeployment(current) {
		return false, nil
	}
	return c.readyPods(ctx, t, service, current)
}

func (c *Client) awaitReady(ctx context.Context, t Target, service string, generation int64, budget time.Duration) error {
	api := c.kube.AppsV1().Deployments(Namespace(t.ApplicationID))
	for {
		current, err := api.Get(ctx, service, metav1.GetOptions{})
		if err != nil {
			if ctx.Err() != nil {
				return c.readinessErrorAfter(t, service, budget, ctx.Err())
			}
			return fmt.Errorf("%s: read rollout: %w", service, err)
		}
		if current.Generation >= generation && readyDeployment(current) {
			ready, err := c.readyPods(ctx, t, service, current)
			if err != nil {
				return err
			}
			if ready {
				return nil
			}
		}
		// A previous ProgressDeadlineExceeded/ReplicaFailure condition can
		// survive briefly even after observedGeneration advances on recovery.
		// This operation's own bounded deadline, plus actual pod diagnostics,
		// determines failure; stale aggregate conditions cannot abort recovery.
		// Watch exactly one Deployment. Re-list on timeout, transient disconnect
		// or an expired resource version; no cluster-wide object cache exists.
		stream, err := api.Watch(ctx, metav1.ListOptions{FieldSelector: "metadata.name=" + service, ResourceVersion: current.ResourceVersion, TimeoutSeconds: ptr(int64(25)), AllowWatchBookmarks: true})
		if err != nil {
			if err := sleepContext(ctx, time.Second); err != nil {
				return c.readinessErrorAfter(t, service, budget, err)
			}
			continue
		}
		result := func() error {
			defer stream.Stop()
			// Pod status can settle after the last Deployment event. Recheck a
			// bounded pod page periodically as well as on Deployment changes.
			ticker := time.NewTicker(2 * time.Second)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-ticker.C:
					return nil
				case event, open := <-stream.ResultChan():
					if !open || event.Type == watch.Error {
						return nil
					}
					dep, ok := event.Object.(*appsv1.Deployment)
					if !ok {
						continue
					}
					if dep.Generation >= generation && readyDeployment(dep) {
						ready, err := c.readyPods(ctx, t, service, dep)
						if err != nil {
							return err
						}
						if ready {
							return errReady
						}
					}
				}
			}
		}()
		if result == errReady {
			return nil
		}
		if result != nil {
			if ctx.Err() != nil {
				return c.readinessErrorAfter(t, service, budget, ctx.Err())
			}
			return result
		}
		if err := sleepContext(ctx, time.Second); err != nil {
			return c.readinessErrorAfter(t, service, budget, err)
		}
	}
}

// Deployment aggregate counters may temporarily refer to the old ready
// ReplicaSet as a new generation starts. Independently require actual ready
// pods to use the current PodTemplate before reporting the release succeeded.
func (c *Client) readyPods(ctx context.Context, t Target, service string, dep *appsv1.Deployment) (bool, error) {
	pods, err := c.kube.CoreV1().Pods(Namespace(t.ApplicationID)).List(ctx, metav1.ListOptions{LabelSelector: managedBy + "=hakopod," + ownerKey + "=" + ownerID(t.ApplicationID) + "," + serviceKey + "=" + service, Limit: 64})
	if err != nil {
		return false, fmt.Errorf("%s: verify ready pod template: %w", service, err)
	}
	if pods.Continue != "" {
		return false, fmt.Errorf("%s: more than 64 pods exceed the supported verification limit", service)
	}
	desired := int32(1)
	if dep.Spec.Replicas != nil {
		desired = *dep.Spec.Replicas
	}
	active := int32(0)
	for _, pod := range pods.Items {
		if pod.DeletionTimestamp != nil || pod.Status.Phase == corev1.PodSucceeded || pod.Status.Phase == corev1.PodFailed {
			continue
		}
		active++
		if !podReady(pod) || !podUsesTemplate(&pod, &dep.Spec.Template) {
			return false, nil
		}
	}
	return active == desired, nil
}

func podUsesTemplate(pod *corev1.Pod, template *corev1.PodTemplateSpec) bool {
	if !reflect.DeepEqual(pod.Spec.Containers, template.Spec.Containers) || !reflect.DeepEqual(pod.Spec.InitContainers, template.Spec.InitContainers) || !reflect.DeepEqual(pod.Spec.Volumes, template.Spec.Volumes) || pod.Annotations[environmentSnapshotLabel] != template.Annotations[environmentSnapshotLabel] {
		return false
	}
	for key, value := range template.Labels {
		if pod.Labels[key] != value {
			return false
		}
	}
	return true
}

var errReady = fmt.Errorf("ready")

func readyDeployment(d *appsv1.Deployment) bool {
	desired := int32(1)
	if d.Spec.Replicas != nil {
		desired = *d.Spec.Replicas
	}
	return d.Status.ObservedGeneration >= d.Generation && d.Status.UpdatedReplicas == desired && d.Status.ReadyReplicas == desired && d.Status.AvailableReplicas == desired && d.Status.Replicas == desired
}

func deploymentFailure(d *appsv1.Deployment) string {
	// A newly applied recovery revision can retain the previous failed status
	// until the Deployment controller observes its generation.
	if d.Status.ObservedGeneration < d.Generation {
		return ""
	}
	for _, condition := range d.Status.Conditions {
		if condition.Type == appsv1.DeploymentProgressing && condition.Status == corev1.ConditionFalse && condition.Reason == "ProgressDeadlineExceeded" {
			return "rollout deadline exceeded; inspect readiness, image startup and available capacity"
		}
		if condition.Type == appsv1.DeploymentReplicaFailure && condition.Status == corev1.ConditionTrue {
			return condition.Reason + ": " + condition.Message
		}
	}
	return ""
}

// readinessErrorAfter names how long the rollout waited and the newest pod
// that was still not ready, so the operator knows where to look.
func (c *Client) readinessErrorAfter(t Target, service string, waited time.Duration, cause error) error {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	message := c.podMessage(ctx, t, service)
	if message == "" {
		message = "pods did not become ready; check application health and cluster capacity"
	}
	if pod := c.newestUnreadyPod(ctx, t, service); pod != "" {
		message += " (newest unready pod " + pod + ")"
	}
	return fmt.Errorf("%s: rollout stopped after %s: %s: %w", service, waited, message, cause)
}

func (c *Client) newestUnreadyPod(ctx context.Context, t Target, service string) string {
	pods, err := c.kube.CoreV1().Pods(Namespace(t.ApplicationID)).List(ctx, metav1.ListOptions{LabelSelector: managedBy + "=hakopod," + ownerKey + "=" + ownerID(t.ApplicationID) + "," + serviceKey + "=" + service, Limit: 64})
	if err != nil {
		return ""
	}
	newest := ""
	var created time.Time
	for _, pod := range pods.Items {
		ready := false
		for _, condition := range pod.Status.Conditions {
			ready = ready || condition.Type == corev1.PodReady && condition.Status == corev1.ConditionTrue
		}
		if !ready && (newest == "" || pod.CreationTimestamp.After(created)) {
			newest, created = pod.Name, pod.CreationTimestamp.Time
		}
	}
	return newest
}

// cleanup discovers bounded, owned stale resources as well as the previous
// revision. Discovery matters after cancellation of a first/partial release,
// where there may be no last healthy revision to enumerate.
func (c *Client) cleanup(ctx context.Context, t Target) error {
	ns := Namespace(t.ApplicationID)
	names := make(map[string]bool)
	if t.Previous != nil {
		for _, name := range spec.Names(*t.Previous) {
			names[name] = true
		}
	}
	options := metav1.ListOptions{LabelSelector: managedBy + "=hakopod," + ownerKey + "=" + ownerID(t.ApplicationID), Limit: 100}
	deployments, err := c.kube.AppsV1().Deployments(ns).List(ctx, options)
	if err != nil {
		return err
	}
	if deployments.Continue != "" {
		return fmt.Errorf("too many owned Deployments for bounded cleanup")
	}
	for _, item := range deployments.Items {
		if item.Labels[serviceKey] == item.Name {
			names[item.Name] = true
		}
	}
	services, err := c.kube.CoreV1().Services(ns).List(ctx, options)
	if err != nil {
		return err
	}
	if services.Continue != "" {
		return fmt.Errorf("too many owned Services for bounded cleanup")
	}
	for _, item := range services.Items {
		if item.Labels[serviceKey] == item.Name {
			names[item.Name] = true
		}
		if service := item.Labels[serviceKey]; service != "" && item.Name == ActivationServiceName(service) {
			names[service] = true
		}
	}
	// Tenant hostname shards can number in the hundreds; they have their own cleanup.
	ingressOptions := options
	ingressOptions.LabelSelector += ",!" + customHostnameLabel
	ingresses, err := c.kube.NetworkingV1().Ingresses(ns).List(ctx, ingressOptions)
	if err != nil {
		return err
	}
	if ingresses.Continue != "" {
		return fmt.Errorf("too many owned Ingresses for bounded cleanup")
	}
	for _, item := range ingresses.Items {
		if item.Labels[serviceKey] == item.Name {
			names[item.Name] = true
		}
	}
	autoscalers, err := c.kube.AutoscalingV2().HorizontalPodAutoscalers(ns).List(ctx, options)
	if err != nil {
		return err
	}
	if autoscalers.Continue != "" {
		return fmt.Errorf("too many owned HPAs for bounded cleanup")
	}
	for _, item := range autoscalers.Items {
		if item.Labels[serviceKey] == item.Name {
			names[item.Name] = true
		}
	}
	if err := c.cleanupCustomHostnames(ctx, t); err != nil {
		return err
	}
	ordered := make([]string, 0, len(names))
	for name := range names {
		ordered = append(ordered, name)
	}
	sort.Strings(ordered)
	for _, name := range ordered {
		if _, ok := t.Spec.Services[name]; ok {
			continue
		}
		if err := c.deleteIngress(ctx, t, name); err != nil {
			return err
		}
		if err := c.applyHPA(ctx, t, name, spec.Service{}); err != nil {
			return err
		}
		if err := c.applyService(ctx, t, name, spec.Service{}); err != nil {
			return err
		}
		api := c.kube.AppsV1().Deployments(ns)
		if err := beforeStep(ctx, t); err != nil {
			return err
		}
		current, err := api.Get(ctx, name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			continue
		}
		if err != nil {
			return err
		}
		if err := owned(current, t); err != nil {
			return err
		}
		if err := api.Delete(ctx, name, deleteOptions(current)); err != nil && !apierrors.IsNotFound(err) {
			return err
		}
	}
	return nil
}

// Foreground deletion is asynchronous. A removal release only succeeds once
// the old pods have actually stopped, while leaving persistent storage intact.
func (c *Client) waitRetiredPods(ctx context.Context, t Target) error {
	selector := managedBy + "=hakopod," + ownerKey + "=" + ownerID(t.ApplicationID)
	if names := spec.Names(t.Spec); len(names) > 0 {
		selector += "," + serviceKey + " notin (" + strings.Join(names, ",") + ")"
	}
	for {
		if err := beforeStep(ctx, t); err != nil {
			return err
		}
		pods, err := c.kube.CoreV1().Pods(Namespace(t.ApplicationID)).List(ctx, metav1.ListOptions{LabelSelector: selector, Limit: 401})
		if err != nil {
			return err
		}
		if pods.Continue != "" || len(pods.Items) > 400 {
			return fmt.Errorf("too many owned pods for bounded removal checks")
		}
		remaining := false
		deployments, err := c.kube.AppsV1().Deployments(Namespace(t.ApplicationID)).List(ctx, metav1.ListOptions{LabelSelector: selector, Limit: 101})
		if err != nil {
			return err
		}
		if deployments.Continue != "" || len(deployments.Items) > 100 {
			return fmt.Errorf("too many owned deployments for bounded removal checks")
		}
		for _, deployment := range deployments.Items {
			if _, exists := t.Spec.Services[deployment.Name]; !exists {
				remaining = true
			}
		}
		for _, pod := range pods.Items {
			if _, exists := t.Spec.Services[pod.Labels[serviceKey]]; !exists {
				remaining = true
			}
		}
		if !remaining {
			return nil
		}
		if err := sleepContext(ctx, 500*time.Millisecond); err != nil {
			return fmt.Errorf("waiting for removed service pods to stop: %w", err)
		}
	}
}

func serviceReplicas(svc spec.Service) int32 {
	if svc.Suspended {
		return 0
	}
	return svc.Replicas
}
