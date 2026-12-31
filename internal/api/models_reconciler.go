package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/hakopod/hakopod/internal/cluster"
	"github.com/hakopod/hakopod/internal/models"
	"github.com/hakopod/hakopod/internal/spec"
	"github.com/hakopod/hakopod/internal/store"
	"github.com/jackc/pgx/v5"
)

// Tests shorten these.
var (
	modelTick         = time.Second
	modelGatewayTick  = 2 * time.Second
	modelProgress     = 2 * time.Second  // how often a download saves its progress
	modelHeartbeat    = 20 * time.Second // how often other long steps renew their lease
	modelDiskInterval = 10 * time.Second
	modelLoadBound    = 10 * time.Minute
	modelStable       = 10 * time.Minute // healthy this long clears earlier crashes
)

const (
	modelStepTimeout      = 45 * time.Second
	modelReadyProbe       = 30 * time.Second
	modelDiskReserve      = int64(5) << 30
	modelDownloadAttempts = 5
	modelLoadAttempts     = 3
	modelCrashLimit       = 3
	modelMemoryKillLimit  = 2
	modelGatewayAttempts  = 5
	modelMessageLimit     = 600
)

var (
	errModelLease = errors.New("the model lease was lost")
	errModelDisk  = errors.New("the server's free disk space is low")
)

// modelReconciler moves each saved model one step at a time from what it
// observes. PostgreSQL holds all of its progress. seen and stable only keep one
// pod restart from being counted twice; losing them delays a verdict and never
// changes a model.
type modelReconciler struct {
	s         *Server
	rt        modelRuntime
	engine    modelEngine
	downloads chan struct{}
	loads     chan struct{}

	mu          sync.Mutex
	seen        map[string]modelSeen
	stable      map[string]time.Time
	interrupted map[string]bool // the engine stopped answering during a load
	unready     int             // gateway probes in a row that found no ready pod
	gatewayWait time.Time       // no gateway submission before this, after a refusal
	gatewayErr  error           // that refusal
}

type modelSeen struct {
	uid      string
	restarts int32
}

func (s *Server) newModelReconciler() *modelReconciler {
	return &modelReconciler{s: s, rt: s.modelRuntime(), engine: s.modelEngine(), downloads: make(chan struct{}, 1), loads: make(chan struct{}, 2),
		seen: map[string]modelSeen{}, stable: map[string]time.Time{}, interrupted: map[string]bool{}}
}

// RunModels reconciles saved models and the gateway in the shared
// API/reconciler process. Short steps, loads and the single download have
// separate slots, so a long download never holds up another model.
func (s *Server) RunModels(ctx context.Context) {
	if s.Store == nil || s.modelRuntime() == nil || s.modelsAvailable() != nil {
		return
	}
	r := s.newModelReconciler()
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		ticker := time.NewTicker(modelGatewayTick)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				step, cancel := context.WithTimeout(ctx, modelStepTimeout)
				if err := r.gateway(step); err != nil && ctx.Err() == nil {
					slog.Warn("model gateway could not be reconciled", "error", err)
				}
				cancel()
			}
		}
	}()
	steps := make(chan struct{}, 4)
	ticker := time.NewTicker(modelTick)
	defer ticker.Stop()
	for ctx.Err() == nil {
		select {
		case <-ctx.Done():
		case <-ticker.C:
			for ctx.Err() == nil {
				select {
				case steps <- struct{}{}:
				case <-ctx.Done():
					continue
				}
				claim, ok := r.claim(ctx)
				if !ok {
					<-steps
					break
				}
				wg.Add(1)
				go func() {
					defer wg.Done()
					release := sync.OnceFunc(func() { <-steps })
					defer release()
					r.step(ctx, claim, release)
				}()
			}
		}
	}
	wg.Wait()
}

func (r *modelReconciler) claim(ctx context.Context) (store.ModelClaim, bool) {
	bounded, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	claim, err := r.s.Store.ClaimModel(bounded)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) && ctx.Err() == nil {
		slog.Warn("a model could not be claimed", "error", err)
	}
	return claim, err == nil
}

// step runs one claimed model. quick releases the short-step slot before a
// long operation starts.
func (r *modelReconciler) step(ctx context.Context, claim store.ModelClaim, quick func()) {
	m := claim.Model
	short, cancel := context.WithTimeout(ctx, modelStepTimeout)
	defer cancel()
	result, long := keepModel(m), (func(context.Context) (store.ModelResult, error))(nil)
	var err error
	switch {
	case m.Desired != "running":
		var finished bool
		if result, finished, err = r.stopping(short, claim); finished {
			slog.Info("model deleted", "model", m.ID, "name", m.Name, "from", m.Status, "to", models.StatusDeleted)
			return
		}
	case m.Status == models.StatusDeploying:
		result, err = r.deploying(short, m)
	case m.Status == models.StatusDownloading:
		result, long, err = r.downloading(short, claim)
	case m.Status == models.StatusLoading:
		result, long, err = r.loading(short, claim)
	case m.Status == models.StatusPublishing || m.Status == models.StatusReady:
		result, err = r.serving(short, m)
	default: // error waits for a retry
		result.Next = time.Hour
	}
	cancel()
	if err == nil && long != nil {
		slot, waiting := r.downloads, "Waiting for another model's download to finish."
		if m.Status == models.StatusLoading {
			slot, waiting = r.loads, "Waiting for other models to finish loading."
		}
		select {
		case slot <- struct{}{}:
			quick()
			result, err = long(ctx)
			<-slot
		default:
			result = keepModel(m)
			result.ErrorCode, result.Message, result.NextStep, result.Next = "", waiting, "", 5*time.Second
		}
	}
	if errors.Is(err, errModelLease) {
		return // its new holder continues, or the user changed the model
	}
	if err != nil && ctx.Err() != nil {
		// Shutting down. Give the lease back so the next process continues at once.
		if result.Status == "" {
			result = keepModel(m)
		}
		result.Next = 0
	} else if err != nil {
		slog.Warn("a model step could not be checked", "model", m.ID, "name", m.Name, "status", m.Status, "error", err)
		result = keepModel(m)
		result.Next = 15 * time.Second
	}
	r.record(ctx, claim, result)
}

func (r *modelReconciler) record(ctx context.Context, claim store.ModelClaim, result store.ModelResult) {
	m := claim.Model
	if runes := []rune(result.Message); len(runes) > modelMessageLimit {
		result.Message = string(runes[:modelMessageLimit]) + "..."
	}
	bounded, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	err := r.s.Store.RecordModel(bounded, claim, result)
	if errors.Is(err, store.ErrConflict) {
		return
	}
	if err != nil {
		slog.Warn("a model step could not be saved", "model", m.ID, "name", m.Name, "error", err)
		return
	}
	if result.Status != m.Status || result.ErrorCode != m.ErrorCode {
		slog.Info("model status changed", "model", m.ID, "name", m.Name, "from", m.Status, "to", result.Status, "code", result.ErrorCode)
	}
}

// keepModel repeats what is saved, so a step only names what it changes.
func keepModel(m models.Model) store.ModelResult {
	return store.ModelResult{Status: m.Status, ErrorCode: m.ErrorCode, Message: m.Message, NextStep: m.NextStep, UpstreamDigest: m.UpstreamDigest, Progress: m.Progress,
		WeightsCached: m.WeightsCached, Published: m.Published, Attempts: m.Attempts, Next: 5 * time.Second}
}

func moveModel(m models.Model, to models.Status) store.ModelResult {
	result := keepModel(m)
	result.Status, result.ErrorCode, result.Message, result.NextStep, result.Next = to, "", "", "", 0
	return result
}

// waitModel stays in the current state with a visible reason.
func waitModel(m models.Model, message string, next time.Duration) store.ModelResult {
	result := moveModel(m, m.Status)
	result.Message, result.Next = message, next
	return result
}

// failModel stops until the user retries.
func failModel(m models.Model, code models.ErrorCode, detail string) store.ModelResult {
	result := keepModel(m)
	message, next := models.ExplainFor(m.Selection, code)
	if detail = strings.TrimSpace(detail); detail != "" {
		message += " " + detail
	}
	result.Status, result.ErrorCode, result.Message, result.NextStep = models.StatusError, code, message, next
	result.Published, result.Next = false, time.Hour
	return result
}

func modelBackoff(attempts int) time.Duration {
	return min(30*time.Second<<min(max(attempts-1, 0), 10), 10*time.Minute)
}

// retryLater counts a failed attempt and stops after limit of them.
func retryLater(m models.Model, code models.ErrorCode, limit int, detail string) store.ModelResult {
	attempts := m.Attempts + 1
	if attempts >= limit {
		result := failModel(m, code, detail)
		result.Attempts = attempts
		return result
	}
	message, next := models.ExplainFor(m.Selection, code)
	delay := modelBackoff(attempts)
	result := keepModel(m)
	result.ErrorCode, result.NextStep, result.Attempts, result.Next = code, next, attempts, delay
	result.Message = fmt.Sprintf("%s %s Attempt %d of %d; the next one starts in %s.", message, detail, attempts, limit, delay)
	return result
}

type modelDeployment struct {
	status   string
	failure  string
	spec     spec.Application
	finished time.Time
	// automatic means that Hakopod submitted it, not a person.
	automatic bool
}

func (d modelDeployment) pending() bool { return d.status == "queued" || d.status == "running" }

// modelDeployments returns the newest deployments of an application first.
func (r *modelReconciler) modelDeployments(ctx context.Context, applicationID string, limit int) ([]modelDeployment, error) {
	rows, err := r.s.Store.Pool.Query(ctx, "SELECT d.status,d.error,d.spec,COALESCE(d.finished_at,d.created_at),k.kind='integration' FROM deployments d JOIN api_keys k ON k.id=d.key_id WHERE d.application_id=$1 ORDER BY d.revision DESC LIMIT $2", applicationID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []modelDeployment
	for rows.Next() {
		var d modelDeployment
		if err = rows.Scan(&d.status, &d.failure, &d.spec, &d.finished, &d.automatic); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// servedSpec is the specification of the last deployment that succeeded.
func (r *modelReconciler) servedSpec(ctx context.Context, applicationID string) (spec.Application, bool, error) {
	var app spec.Application
	err := r.s.Store.Pool.QueryRow(ctx, "SELECT spec FROM deployments WHERE application_id=$1 AND status='succeeded' ORDER BY revision DESC LIMIT 1", applicationID).Scan(&app)
	if errors.Is(err, pgx.ErrNoRows) {
		return app, false, nil
	}
	return app, err == nil, err
}

func deploymentReason(d modelDeployment) string {
	if d.failure != "" {
		return d.failure
	}
	return "The deployment was " + d.status + "."
}

func (r *modelReconciler) deploying(ctx context.Context, m models.Model) (store.ModelResult, error) {
	latest, err := r.modelDeployments(ctx, m.ApplicationID, 1)
	if err != nil {
		return store.ModelResult{}, err
	}
	if len(latest) == 0 {
		return failModel(m, models.ErrDeployFailed, "The application has no deployment."), nil
	}
	if d := latest[0]; !d.pending() {
		if d.status != "succeeded" {
			return failModel(m, models.ErrDeployFailed, deploymentReason(d)), nil
		}
		result := moveModel(m, models.StatusDownloading)
		result.Attempts = 0
		return result, nil
	}
	pod, err := r.rt.ModelPod(ctx, m.ApplicationID, models.EngineService)
	if err != nil {
		return store.ModelResult{}, err
	}
	return waitModel(m, podWaiting(pod), 3*time.Second), nil
}

// podWaiting explains why an engine pod has not started, or returns "".
func podWaiting(pod cluster.ModelPod) string {
	cause := ""
	switch pod.Waiting {
	case "", "ContainerCreating", "PodInitializing":
		return ""
	case "ImagePullBackOff", "ErrImagePull":
		cause = "The server cannot download the engine image."
	case "Unschedulable":
		cause = "Kubernetes cannot place the engine on its server."
	case "CrashLoopBackOff":
		cause = "The engine keeps stopping. " + lastExit(pod)
	default:
		cause = "The engine cannot start: " + pod.Waiting + "."
	}
	return strings.TrimSpace(cause + " " + pod.Message)
}

func lastExit(pod cluster.ModelPod) string {
	if pod.LastReason == "" {
		return ""
	}
	return fmt.Sprintf("Last exit: %s (code %d).", pod.LastReason, pod.LastExit)
}

func (r *modelReconciler) dial(m models.Model) models.Dial {
	return r.rt.ModelDial(m.ApplicationID, models.EngineService, models.EnginePort)
}

// restarts returns how often the pod restarted since the last look, and
// whether another pod took its place.
func (r *modelReconciler) restarts(id string, pod cluster.ModelPod) (count int, replaced bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	before, known := r.seen[id]
	r.seen[id] = modelSeen{pod.UID, pod.Restarts}
	if !known {
		return 0, false
	}
	if before.uid != pod.UID {
		return 0, true
	}
	return max(int(pod.Restarts-before.restarts), 0), false
}

// crashed decides what an engine that stopped answering means after crashes
// more stops. A published model keeps its route for a short restart only.
func (r *modelReconciler) crashed(m models.Model, pod cluster.ModelPod, crashes int) store.ModelResult {
	r.unstable(m.ID)
	attempts := m.Attempts + crashes
	detail := fmt.Sprintf("It stopped %d times since it last ran steadily. %s", attempts, lastExit(pod))
	var result store.ModelResult
	switch {
	case pod.LastReason == "OOMKilled" && attempts >= modelMemoryKillLimit:
		result = failModel(m, models.ErrOutOfMemory, detail)
	case attempts >= modelCrashLimit:
		result = failModel(m, models.ErrEngineCrashed, detail)
	default:
		result = moveModel(m, models.StatusLoading)
		result.Message, result.Next = strings.TrimSpace("The engine is restarting. "+lastExit(pod)), 5*time.Second
	}
	result.Attempts = attempts
	return result
}

func (r *modelReconciler) unstable(id string) {
	r.mu.Lock()
	delete(r.stable, id)
	r.mu.Unlock()
}

// observe reads the engine and its pod. A nil result means the engine answers
// and the step can go on.
func (r *modelReconciler) observe(ctx context.Context, m models.Model) (cluster.ModelPod, models.Observation, *store.ModelResult, error) {
	pod, err := r.rt.ModelPod(ctx, m.ApplicationID, models.EngineService)
	if err != nil {
		return pod, models.Observation{}, nil, err
	}
	// An engine that stops during a download fails that attempt instead.
	restarts, _ := r.restarts(m.ID, pod)
	if restarts > 0 && m.Status == models.StatusLoading {
		r.wasInterrupted(m.ID)
		result := r.crashed(m, pod, restarts)
		return pod, models.Observation{}, &result, nil
	}
	if !pod.Exists || !pod.Ready {
		message := podWaiting(pod)
		if message == "" {
			message = "Waiting for the engine to start."
		}
		result := waitModel(m, message, 5*time.Second)
		return pod, models.Observation{}, &result, nil
	}
	seen, err := r.engine.Observe(ctx, r.dial(m), m.Selection)
	if err != nil {
		return pod, seen, nil, err
	}
	if !seen.Reachable {
		result := waitModel(m, "Waiting for the engine to answer.", 5*time.Second)
		return pod, seen, &result, nil
	}
	if r.wasInterrupted(m.ID) {
		result := retryLater(m, models.ErrLoadFailed, modelLoadAttempts, "The engine stopped answering while it loaded the model.")
		return pod, seen, &result, nil
	}
	return pod, seen, nil, nil
}

// wasInterrupted clears the mark that a load leaves when its engine vanishes.
// Only the next look at the pod can tell a crash from a lost connection.
func (r *modelReconciler) wasInterrupted(id string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	marked := r.interrupted[id]
	delete(r.interrupted, id)
	return marked
}

type modelLong = func(context.Context) (store.ModelResult, error)

func (r *modelReconciler) downloading(ctx context.Context, claim store.ModelClaim) (store.ModelResult, modelLong, error) {
	m := claim.Model
	pod, seen, wait, err := r.observe(ctx, m)
	if err != nil {
		return store.ModelResult{}, nil, err
	}
	if wait != nil {
		return *wait, nil, nil
	}
	if seen.Present && seen.Digest == m.Selection.Digest {
		return downloaded(m), nil, nil
	}
	return store.ModelResult{}, func(ctx context.Context) (store.ModelResult, error) { return r.download(ctx, claim, pod) }, nil
}

func downloaded(m models.Model) store.ModelResult {
	result := moveModel(m, models.StatusLoading)
	result.WeightsCached, result.Attempts, result.Observed = true, 0, true
	result.Progress.CompletedBytes = result.Progress.TotalBytes
	return result
}

func (r *modelReconciler) download(ctx context.Context, claim store.ModelClaim, pod cluster.ModelPod) (store.ModelResult, error) {
	m := claim.Model
	m.WeightsCached = false
	check, cancel := context.WithTimeout(ctx, modelStepTimeout)
	pull := func(ctx context.Context, progress func(models.Progress)) error {
		return r.engine.Pull(ctx, r.dial(m), m.Selection, progress)
	}
	var found string
	var err error
	if m.Selection.HuggingFace == nil {
		found, err = r.engine.CheckUpstream(check, m.Selection)
	} else {
		pull, err = r.fromHuggingFace(check, m)
	}
	cancel()
	if errors.Is(err, models.ErrUpstreamDigest) {
		return upstreamChanged(m, found, err), nil
	}
	if errors.Is(err, models.ErrAccess) {
		return failModel(m, models.ErrAccessDenied, sentence(err)), nil
	}
	if err != nil {
		return downloadFailed(m, err), nil
	}
	node := pod.Node
	if node == "" {
		node = m.Selection.Node
	}
	var free int64
	disk := func(ctx context.Context) error {
		bounded, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		bytes, err := r.rt.ModelNodeDiskFree(bounded, node)
		if err == nil && bytes >= 0 && bytes < modelDiskReserve {
			free = bytes
			return errModelDisk
		}
		return nil // an unreadable disk is not a full one
	}
	if disk(ctx) != nil {
		return diskLow(m, node, free), nil
	}
	var mu sync.Mutex
	progress := m.Progress
	current := func() models.Progress { mu.Lock(); defer mu.Unlock(); return progress }
	err = r.hold(ctx, claim, current, disk, func(ctx context.Context) error {
		return pull(ctx, func(p models.Progress) { mu.Lock(); progress = p; mu.Unlock() })
	})
	m.Progress = current()
	switch {
	case err == nil:
		return downloaded(m), nil
	case errors.Is(err, errModelLease) || ctx.Err() != nil:
		return keepModel(m), err
	case errors.Is(err, errModelDisk):
		return diskLow(m, node, free), nil
	case errors.Is(err, models.ErrDiskFull):
		return failModel(m, models.ErrDiskLow, ""), nil
	case errors.Is(err, models.ErrUpstreamDigest):
		return upstreamChanged(m, "", err), nil
	case errors.Is(err, models.ErrAccess):
		return failModel(m, models.ErrAccessDenied, sentence(err)), nil
	case errors.Is(err, models.ErrLoad):
		// The files are complete; the engine refused to import them.
		return retryLater(m, models.ErrLoadFailed, modelLoadAttempts, sentence(err)), nil
	}
	return downloadFailed(m, err), nil
}

// fromHuggingFace checks that the approved files are still published and
// returns their download. The token is read again for each attempt, so a
// replaced one is used at once.
func (r *modelReconciler) fromHuggingFace(ctx context.Context, m models.Model) (func(context.Context, func(models.Progress)) error, error) {
	token, err := r.s.Store.HuggingFaceToken(ctx, m.Project, m.Environment)
	if err != nil {
		return nil, err
	}
	hub := r.s.modelHub()
	source, err := hub.CheckUpstream(ctx, m.Selection, token)
	if err != nil {
		return nil, err
	}
	selection := m.Selection
	selection.HuggingFace = &source // the same bytes, perhaps at a newer commit
	return func(ctx context.Context, progress func(models.Progress)) error {
		return hub.Download(ctx, r.rt.ModelExec(m.ApplicationID, models.EngineService), r.dial(m), selection, token, progress)
	}, nil
}

func downloadFailed(m models.Model, err error) store.ModelResult {
	return retryLater(m, models.ErrDownloadFailed, modelDownloadAttempts, sentence(err))
}

func upstreamChanged(m models.Model, found string, err error) store.ModelResult {
	detail := sentence(err)
	var change *models.UpstreamChange
	if found == "" && errors.As(err, &change) {
		found = change.Found
	} else if found != "" {
		detail = "Approved digest " + m.Selection.Digest + "; the registry now has " + found + "."
	}
	result := failModel(m, models.ErrUpstreamChanged, detail)
	result.UpstreamDigest = found
	return result
}

func diskLow(m models.Model, node string, free int64) store.ModelResult {
	return failModel(m, models.ErrDiskLow, fmt.Sprintf("%s has %.1f GiB free, and Hakopod always keeps 5 GiB free.", node, float64(free)/(1<<30)))
}

func sentence(err error) string {
	text := strings.TrimSpace(err.Error())
	// The error code's own message already says this much.
	for _, known := range []error{models.ErrDownload, models.ErrLoad, models.ErrAccess} {
		text = strings.TrimPrefix(text, known.Error()+": ")
	}
	if text == "" {
		return ""
	}
	return strings.ToUpper(text[:1]) + strings.TrimRight(text[1:], ".") + "."
}

// hold runs a long operation while renewing the lease, saving changed progress
// at most every modelProgress. It cancels the operation when check fails or
// when the lease is no longer held.
func (r *modelReconciler) hold(parent context.Context, claim store.ModelClaim, progress func() models.Progress, check func(context.Context) error, run func(context.Context) error) error {
	ctx, cancel := context.WithCancelCause(parent)
	defer cancel(nil)
	done := make(chan error, 1)
	go func() { done <- run(ctx) }()
	ticker := time.NewTicker(modelProgress)
	defer ticker.Stop()
	saved, renewed, checked := claim.Model.Progress, time.Now(), time.Now()
	for {
		select {
		case err := <-done:
			if cause := context.Cause(ctx); cause != nil && parent.Err() == nil {
				return cause
			}
			return err
		case <-ticker.C:
		}
		if ctx.Err() != nil {
			continue // waiting for run to notice
		}
		if check != nil && time.Since(checked) >= modelDiskInterval {
			checked = time.Now()
			if err := check(ctx); err != nil {
				cancel(err)
				continue
			}
		}
		if now := progress(); now != saved || time.Since(renewed) >= modelHeartbeat {
			bounded, stop := context.WithTimeout(ctx, 5*time.Second)
			err := r.s.Store.RecordModelProgress(bounded, claim, now)
			stop()
			switch {
			case err == nil:
				saved, renewed = now, time.Now()
			case errors.Is(err, store.ErrConflict) || time.Since(renewed) > 90*time.Second:
				cancel(errModelLease) // the two-minute lease is gone or about to go
			}
		}
	}
}

func (r *modelReconciler) loading(ctx context.Context, claim store.ModelClaim) (store.ModelResult, modelLong, error) {
	m := claim.Model
	_, seen, wait, err := r.observe(ctx, m)
	if err != nil {
		return store.ModelResult{}, nil, err
	}
	if wait != nil {
		return *wait, nil, nil
	}
	if !seen.Present || seen.Digest != m.Selection.Digest {
		return weightsMissing(m), nil, nil
	}
	return store.ModelResult{}, func(ctx context.Context) (store.ModelResult, error) { return r.load(ctx, claim) }, nil
}

// weightsMissing downloads again, for example after the volume was replaced.
func weightsMissing(m models.Model) store.ModelResult {
	result := moveModel(m, models.StatusDownloading)
	result.Progress = models.Progress{}
	result.WeightsCached, result.Published, result.Observed = false, false, true
	return result
}

func (r *modelReconciler) load(ctx context.Context, claim store.ModelClaim) (store.ModelResult, error) {
	m := claim.Model
	bounded, cancel := context.WithTimeout(ctx, modelLoadBound)
	defer cancel()
	err := r.hold(bounded, claim, func() models.Progress { return m.Progress }, nil, func(ctx context.Context) error {
		return r.engine.Load(ctx, r.dial(m), m.Selection)
	})
	if ctx.Err() != nil || errors.Is(err, errModelLease) {
		return store.ModelResult{}, err
	}
	if errors.Is(err, models.ErrEngineMemory) {
		return failModel(m, models.ErrOutOfMemory, sentence(err)), nil
	}
	if bounded.Err() != nil {
		return failModel(m, models.ErrLoadFailed, "It did not load within "+modelLoadBound.String()+"."), nil
	}
	check, stop := context.WithTimeout(ctx, modelStepTimeout)
	defer stop()
	if err != nil {
		// The engine may have been killed while it loaded.
		if pod, podErr := r.rt.ModelPod(check, m.ApplicationID, models.EngineService); podErr == nil {
			if crashes, _ := r.restarts(m.ID, pod); crashes > 0 {
				return r.crashed(m, pod, crashes), nil
			}
		}
		if errors.Is(err, models.ErrEngineUnreachable) {
			r.mu.Lock()
			r.interrupted[m.ID] = true
			r.mu.Unlock()
			return waitModel(m, "The engine stopped answering while it loaded the model.", 5*time.Second), nil
		}
		return retryLater(m, models.ErrLoadFailed, modelLoadAttempts, sentence(err)), nil
	}
	seen, err := r.engine.Observe(check, r.dial(m), m.Selection)
	if err != nil {
		return store.ModelResult{}, err
	}
	if !seen.Loaded {
		return retryLater(m, models.ErrLoadFailed, modelLoadAttempts, "The engine does not list the model as loaded."), nil
	}
	if notOnGPU(m, seen) {
		return gpuNotUsed(m, seen), nil
	}
	result := moveModel(m, models.StatusPublishing)
	result.Published, result.Observed = true, true
	return result, nil
}

func notOnGPU(m models.Model, seen models.Observation) bool {
	return m.Selection.Accelerator == models.AcceleratorGPU && (seen.SizeBytes <= 0 || float64(seen.VRAMBytes) < 0.95*float64(seen.SizeBytes))
}

func gpuNotUsed(m models.Model, seen models.Observation) store.ModelResult {
	return failModel(m, models.ErrGPUNotUsed, fmt.Sprintf("%.1f of %.1f GiB is in GPU memory.", float64(seen.VRAMBytes)/(1<<30), float64(seen.SizeBytes)/(1<<30)))
}

// serving checks a published model and its route.
func (r *modelReconciler) serving(ctx context.Context, m models.Model) (store.ModelResult, error) {
	pod, err := r.rt.ModelPod(ctx, m.ApplicationID, models.EngineService)
	if err != nil {
		return store.ModelResult{}, err
	}
	restarts, replaced := r.restarts(m.ID, pod)
	if restarts > 0 {
		return r.crashed(m, pod, restarts), nil
	}
	if !pod.Exists || !pod.Ready {
		// A pod that moved or is only now failing its check is not yet a crash.
		result := r.crashed(m, pod, 0)
		if message := podWaiting(pod); message != "" && result.Status != models.StatusError {
			result.Message = message
		}
		return result, nil
	}
	seen, err := r.engine.Observe(ctx, r.dial(m), m.Selection)
	if err != nil {
		return store.ModelResult{}, err
	}
	if !seen.Reachable {
		// Kubernetes calls the engine healthy, so this probe alone failed.
		result := keepModel(m)
		result.Next = 10 * time.Second
		return result, nil
	}
	if !seen.Present || seen.Digest != m.Selection.Digest {
		return weightsMissing(m), nil
	}
	if !seen.Loaded {
		// The model never unloads by itself, so its process stopped.
		crashes := 1
		if replaced {
			crashes = 0
		}
		return r.crashed(m, pod, crashes), nil
	}
	if notOnGPU(m, seen) {
		return gpuNotUsed(m, seen), nil
	}
	routed, gateway, err := r.routed(ctx, m)
	if err != nil {
		return store.ModelResult{}, err
	}
	if !routed && (m.Status == models.StatusPublishing || gateway.Status == "error") {
		result := waitModel(m, "", 2*time.Second)
		result.Status, result.Observed, result.Published = models.StatusPublishing, true, true
		if gateway.Status == "error" {
			message, next := models.Explain(models.ErrGatewayUnhealthy)
			result.ErrorCode, result.Message, result.NextStep = models.ErrGatewayUnhealthy, message, next
			result.Next = 10 * time.Second
		}
		return result, nil
	}
	result := moveModel(m, models.StatusReady)
	result.Next, result.Observed = modelReadyProbe, true
	if r.steady(m.ID) {
		result.Attempts = 0
	}
	return result, nil
}

// steady reports whether a model has been healthy long enough to forget its
// earlier crashes.
func (r *modelReconciler) steady(id string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	since, ok := r.stable[id]
	if !ok {
		r.stable[id] = time.Now()
		return false
	}
	return time.Since(since) >= modelStable
}

// routed reports whether the gateway serves this model now.
func (r *modelReconciler) routed(ctx context.Context, m models.Model) (bool, models.Gateway, error) {
	gateway, err := r.s.Store.ModelGateway(ctx)
	if err != nil || gateway.ApplicationID == "" {
		return false, gateway, err
	}
	served, ok, err := r.servedSpec(ctx, gateway.ApplicationID)
	if err != nil || !ok {
		return false, gateway, err
	}
	config, ok := models.GatewayConfigOf(served)
	if !ok || !configRoutes(config, modelRoute(m)) {
		return false, gateway, nil
	}
	pod, err := r.rt.ModelPod(ctx, gateway.ApplicationID, models.GatewayService)
	return err == nil && pod.Ready, gateway, err
}

// configRoutes compares the engine address too, because a new model can reuse
// the name of a deleted one.
func configRoutes(config []byte, route models.Route) bool {
	var doc struct {
		LLM struct {
			Models []struct {
				Name   string `json:"name"`
				Params struct {
					Model   string `json:"model"`
					BaseURL string `json:"baseUrl"`
				} `json:"params"`
			} `json:"models"`
		} `json:"llm"`
	}
	if json.Unmarshal(config, &doc) != nil {
		return false
	}
	for _, m := range doc.LLM.Models {
		if m.Name == route.Name && m.Params.Model == route.Model && strings.HasPrefix(m.Params.BaseURL, fmt.Sprintf("http://%s:%d/", route.Host, route.Port)) {
			return true
		}
	}
	return false
}

// stopping waits for the revision without services, then ends the model.
func (r *modelReconciler) stopping(ctx context.Context, claim store.ModelClaim) (store.ModelResult, bool, error) {
	m := claim.Model
	r.unstable(m.ID)
	latest, err := r.modelDeployments(ctx, m.ApplicationID, 1)
	if err != nil {
		return store.ModelResult{}, false, err
	}
	if len(latest) > 0 && (latest[0].status != "succeeded" || len(latest[0].spec.Services) > 0) {
		if d := latest[0]; !d.pending() {
			result := failModel(m, models.ErrDeployFailed, "The engine could not be removed. "+deploymentReason(d))
			result.NextStep, result.Next = "Delete or stop the model again.", time.Minute
			return result, false, nil
		}
		result := waitModel(m, "Waiting for the engine to stop.", 3*time.Second)
		if m.Status == models.StatusError {
			result.Status = models.StatusStopping
		}
		return result, false, nil
	}
	if m.Desired == "stopped" {
		result := moveModel(m, models.StatusStopped)
		result.Published, result.Attempts = false, 0
		return result, false, nil
	}
	err = r.s.Store.FinishModelDeletion(ctx, claim)
	if err == nil || ctx.Err() != nil {
		return store.ModelResult{}, err == nil, err
	}
	if errors.Is(err, store.ErrForbidden) || errors.Is(err, store.ErrUnauthorized) {
		result := failModel(m, models.ErrDeployFailed, "The model's data could not be deleted. "+sentence(err))
		result.NextStep = "Delete the model again."
		return result, false, nil
	}
	result := waitModel(m, "The model's data could not be deleted yet. "+sentence(err), 15*time.Second)
	result.Status = models.StatusDeleting
	return result, false, nil
}

// gateway submits the rendered configuration when it differs from the newest
// accepted one, and records what serves traffic. While a deployment is pending
// it submits nothing, so a burst of changes becomes one more revision.
func (r *modelReconciler) gateway(ctx context.Context) error {
	g, err := r.s.Store.ModelGateway(ctx)
	if err != nil || g.ApplicationID == "" {
		return err
	}
	app, err := r.s.Store.Application(ctx, g.ApplicationID)
	if err != nil {
		return err
	}
	history, err := r.modelDeployments(ctx, app.ID, 8)
	if err != nil || len(history) == 0 {
		return err
	}
	served, serving, err := r.servedSpec(ctx, app.ID)
	if err != nil {
		return err
	}
	digest := ""
	if config, ok := models.GatewayConfigOf(served); serving && ok {
		digest = models.ConfigDigest(config)
	}
	if !history[0].pending() {
		if err := r.updateGateway(ctx, g, app, history); err != nil {
			return r.recordGateway(ctx, g, "error", "The gateway configuration could not be updated. "+sentence(err), digest)
		}
	}
	pod, err := r.rt.ModelPod(ctx, app.ID, models.GatewayService)
	if err != nil {
		return err // an unreadable cluster says nothing about the gateway
	}
	status, message := g.Status, g.Message
	switch {
	case !history[0].pending() && history[0].status != "succeeded":
		status, message = "error", "The last gateway update failed; the previous configuration keeps running. "+deploymentReason(history[0])
		if !serving {
			message = "The model gateway could not be deployed. " + deploymentReason(history[0])
		}
		if gatewayFailures(history) >= modelGatewayAttempts {
			message = fmt.Sprintf("The model gateway was not updated in %d attempts, so Hakopod stopped trying. ", modelGatewayAttempts)
			if serving {
				message += "The previous configuration keeps running: new models and keys do not work yet, and deleted keys still do. "
			}
			message += "Cause: " + deploymentReason(history[0]) + " Fix the cause, then save the gateway settings again."
		}
	case serving && pod.Ready && (g.Status == "ready" || !history[0].pending()):
		status, message = "ready", ""
	case history[0].pending() || !serving:
		status, message = "deploying", podWaiting(pod)
	default:
		if r.gatewayUnready() >= 3 { // one missed probe during a rollout is normal
			status = "error"
			message, _ = models.Explain(models.ErrGatewayUnhealthy)
			message = strings.TrimSpace(message + " " + podWaiting(pod))
		}
	}
	if pod.Ready {
		r.mu.Lock()
		r.unready = 0
		r.mu.Unlock()
	}
	return r.recordGateway(ctx, g, status, message, digest)
}

func (r *modelReconciler) gatewayUnready() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.unready++
	return r.unready
}

func (r *modelReconciler) recordGateway(ctx context.Context, g models.Gateway, status, message, digest string) error {
	if g.Status == status && g.Message == message && g.ConfigDigest == digest && g.ObservedAt != nil && time.Since(*g.ObservedAt) < modelReadyProbe {
		return nil
	}
	if g.Status != status {
		slog.Info("model gateway status changed", "from", g.Status, "to", status)
	}
	return r.s.Store.RecordModelGateway(ctx, status, message, digest)
}

// updateGateway repeats a refusal until its delay is over, so the reason stays
// visible and nothing is submitted on every tick.
func (r *modelReconciler) updateGateway(ctx context.Context, g models.Gateway, app store.Application, history []modelDeployment) error {
	r.mu.Lock()
	wait, refusal := r.gatewayWait, r.gatewayErr
	r.mu.Unlock()
	if time.Now().Before(wait) {
		return refusal
	}
	err := r.submitGateway(ctx, g, app, history)
	if errors.Is(err, store.ErrConflict) {
		current, readErr := r.s.Store.Application(ctx, app.ID)
		settings, settingsErr := r.s.Store.ModelGateway(ctx)
		if err := errors.Join(readErr, settingsErr); err != nil || current.Revision != app.Revision || settings.Public != g.Public {
			return nil // another revision came first; the next tick compares again
		}
	}
	r.mu.Lock()
	r.gatewayWait, r.gatewayErr = time.Time{}, err
	if err != nil {
		r.gatewayWait = time.Now().Add(modelBackoff(1))
	}
	r.mu.Unlock()
	if err != nil {
		slog.Warn("model gateway configuration could not be submitted", "error", err)
	}
	return err
}

// gatewayFailures counts the newest revisions in a row that failed with the same
// configuration. An administrator who saves the gateway starts the count again.
func gatewayFailures(history []modelDeployment) (failures int) {
	config, _ := models.GatewayConfigOf(history[0].spec)
	for _, d := range history {
		tried, _ := models.GatewayConfigOf(d.spec)
		if d.status == "succeeded" || !bytes.Equal(tried, config) {
			break
		}
		failures++
		if !d.automatic {
			break
		}
	}
	return failures
}

func (r *modelReconciler) submitGateway(ctx context.Context, g models.Gateway, app store.Application, history []modelDeployment) error {
	config, err := r.s.modelGatewayConfig(ctx)
	if err != nil {
		return err
	}
	accepted, ok := models.GatewayConfigOf(app.Spec)
	if !ok {
		return errors.New("the saved gateway application has no configuration")
	}
	if bytes.Equal(accepted, config) {
		failures := gatewayFailures(history)
		if failures == 0 || failures >= modelGatewayAttempts || time.Since(history[0].finished) < modelBackoff(failures) {
			return nil
		}
	}
	next, err := models.GatewayApplicationSpec(config, g.Public, r.s.modelHostname())
	if err != nil {
		return err
	}
	// Only a reviewed plan changes the gateway's version.
	service := next.Services[models.GatewayService]
	service.Image = app.Spec.Services[models.GatewayService].Image
	next.Services[models.GatewayService] = service
	digest := models.ConfigDigest(config)
	if _, err = r.s.Store.AcceptModelGatewayRevision(ctx, next, app.Revision, fmt.Sprintf("model-gateway-%s-%d", digest[:32], app.Revision)); err != nil {
		return err
	}
	slog.Info("model gateway configuration submitted", "digest", digest[:12], "revision", app.Revision+1)
	return nil
}
