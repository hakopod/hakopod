package api

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hakopod/hakopod/internal/cluster"
	"github.com/hakopod/hakopod/internal/models"
	"github.com/hakopod/hakopod/internal/store"
)

func TestModelReconcileHappyPath(t *testing.T) {
	f := newModelsFixture(t)
	m := f.deploy("small")
	// Before the deployment ends, the pod says what it waits for.
	f.fake.set(func() {
		f.fake.pods[m.ApplicationID+"/engine"] = cluster.ModelPod{Exists: true, Waiting: "ImagePullBackOff", Message: "registry timeout"}
	})
	m = f.step(m.ID)
	f.expect(m, models.StatusDeploying, "")
	if !strings.Contains(m.Message, "cannot download the engine image") || !strings.Contains(m.Message, "registry timeout") {
		t.Fatalf("message = %q", m.Message)
	}
	f.fake.set(func() { f.fake.pods = map[string]cluster.ModelPod{} })
	f.finishDeployments("succeeded", "")
	f.expect(f.step(m.ID), models.StatusDownloading, "")
	m = f.step(m.ID)
	f.expect(m, models.StatusLoading, "")
	if !m.WeightsCached || m.Progress.CompletedBytes != 100 {
		t.Fatalf("downloaded model = %+v", m)
	}
	m = f.step(m.ID)
	f.expect(m, models.StatusPublishing, "")
	if !m.Published {
		t.Fatal("a model that answers is not published")
	}
	f.expect(f.step(m.ID), models.StatusPublishing, "") // the gateway does not have the route yet

	g, err := f.db.ModelGateway(f.ctx)
	f.must(err)
	if f.revisions(g.ApplicationID) != 1 {
		t.Fatal("the gateway changed before a model was published")
	}
	for range 3 { // a pending revision is not submitted again
		f.gateway()
	}
	if got := f.revisions(g.ApplicationID); got != 2 {
		t.Fatalf("the gateway has %d revisions", got)
	}
	f.expect(f.step(m.ID), models.StatusPublishing, "")
	f.finishDeployments("succeeded", "")
	g = f.gateway()
	if g.Status != "ready" || g.ConfigDigest == "" || f.revisions(g.ApplicationID) != 2 {
		t.Fatalf("gateway = %+v", g)
	}
	m = f.step(m.ID)
	f.expect(m, models.StatusReady, "")
	if wait := time.Until(*m.NextAttemptAt); wait < 20*time.Second {
		t.Fatalf("a ready model is probed again in %s", wait)
	}
}

func TestModelDeployFailure(t *testing.T) {
	f := newModelsFixture(t)
	m := f.deploy("small")
	f.finishDeployments("failed", "The image could not be pulled.")
	m = f.step(m.ID)
	f.expect(m, models.StatusError, models.ErrDeployFailed)
	if !strings.Contains(m.Message, "could not be pulled") || m.NextStep == "" {
		t.Fatalf("message = %q", m.Message)
	}
	f.call("POST", "/models/"+m.ID+"/retry", "", map[string]any{}, 202)
	f.finishDeployments("succeeded", "")
	f.expect(f.step(m.ID), models.StatusDownloading, "")
}

func (f *modelsFixture) downloading(name string) models.Model {
	f.Helper()
	m := f.deploy(name)
	f.finishDeployments("succeeded", "")
	m = f.step(m.ID)
	f.expect(m, models.StatusDownloading, "")
	return m
}

func TestModelDownloadResumesUnderANewLease(t *testing.T) {
	f := newModelsFixture(t)
	m := f.downloading("small")
	first := make(chan struct{})
	f.fake.set(func() {
		f.fake.pull = func(ctx context.Context, progress func(models.Progress)) error {
			progress(models.Progress{CompletedBytes: 40, TotalBytes: 100})
			close(first)
			<-ctx.Done() // the first process never finishes
			return ctx.Err()
		}
	})
	claim, err := f.db.ClaimModel(f.ctx)
	f.must(err)
	stale := make(chan struct{})
	go func(r *modelReconciler) { defer close(stale); r.step(f.ctx, claim, func() {}) }(f.r)
	<-first
	for f.model(m.ID).Progress.CompletedBytes != 40 {
		time.Sleep(time.Millisecond)
	}
	noModelDue(t, f.db) // its lease is live

	// The process is gone: its lease lapses and another one takes over.
	_, err = f.db.Pool.Exec(f.ctx, "UPDATE models SET lease_until=now()-interval '1 second' WHERE id=$1", m.ID)
	f.must(err)
	f.r = f.s.newModelReconciler()
	f.fake.set(func() { f.fake.pull = nil })
	resumed := f.step(m.ID)
	f.expect(resumed, models.StatusLoading, "")
	<-stale // the old holder notices and stops without saving anything
	if got := f.model(m.ID); got.Status != models.StatusLoading || got.Attempts != 0 {
		t.Fatalf("the old holder overwrote the model: %+v", got)
	}
}

func TestModelShutdownGivesTheDownloadBack(t *testing.T) {
	f := newModelsFixture(t)
	m := f.downloading("small")
	ctx, stop := context.WithCancel(f.ctx)
	f.fake.set(func() {
		f.fake.pull = func(ctx context.Context, progress func(models.Progress)) error {
			progress(models.Progress{CompletedBytes: 70, TotalBytes: 100})
			stop()
			<-ctx.Done()
			return ctx.Err()
		}
	})
	claim, err := f.db.ClaimModel(f.ctx)
	f.must(err)
	f.r.step(ctx, claim, func() {})
	m = f.model(m.ID)
	f.expect(m, models.StatusDownloading, "")
	if m.Progress.CompletedBytes != 70 || m.Attempts != 0 {
		t.Fatalf("model after shutdown = %+v", m)
	}
	if _, err = f.db.ClaimModel(f.ctx); err != nil {
		t.Fatalf("the next process has to wait: %v", err)
	}
}

func TestModelDownloadRetriesThenStops(t *testing.T) {
	f := newModelsFixture(t)
	m := f.downloading("small")
	f.fake.set(func() {
		f.fake.pull = func(context.Context, func(models.Progress)) error { return models.ErrDownload }
	})
	for attempt := 1; attempt < 5; attempt++ {
		m = f.step(m.ID)
		f.expect(m, models.StatusDownloading, models.ErrDownloadFailed)
		if want := modelBackoff(attempt); m.Attempts != attempt || time.Until(*m.NextAttemptAt) < want-5*time.Second {
			t.Fatalf("attempt %d waits %s, want %s", m.Attempts, time.Until(*m.NextAttemptAt), want)
		}
		noModelDue(t, f.db)
	}
	m = f.step(m.ID)
	f.expect(m, models.StatusError, models.ErrDownloadFailed)
	pulls := f.fake.pulls
	f.expect(f.step(m.ID), models.StatusError, models.ErrDownloadFailed)
	if f.fake.pulls != pulls {
		t.Fatal("a stopped download started again by itself")
	}
	f.fake.set(func() { f.fake.pull = nil })
	f.call("POST", "/models/"+m.ID+"/retry", "", map[string]any{}, 202)
	f.expect(f.step(m.ID), models.StatusDownloading, "")
	f.expect(f.step(m.ID), models.StatusLoading, "")
	if modelBackoff(1) != 30*time.Second || modelBackoff(40) != 10*time.Minute {
		t.Fatalf("backoff = %s, %s", modelBackoff(1), modelBackoff(40))
	}
}

func TestModelUpstreamChanged(t *testing.T) {
	f := newModelsFixture(t)
	m := f.downloading("small")
	found := strings.Repeat("b", 64)
	f.fake.set(func() { f.fake.upstream, f.fake.upstreamFound = models.ErrUpstreamDigest, found })
	m = f.step(m.ID)
	f.expect(m, models.StatusError, models.ErrUpstreamChanged)
	if f.fake.pulls != 0 || !strings.Contains(m.Message, found) || !strings.Contains(m.Message, m.Selection.Digest) {
		t.Fatalf("message = %q after %d downloads", m.Message, f.fake.pulls)
	}
	path := "/models/" + m.ID + "/retry"
	f.refused(f.key, "POST", path, "", map[string]any{"accept_digest": "latest"}, 400, "invalid_digest")
	f.call("POST", path, "", map[string]any{"accept_digest": found}, 202)
	f.fake.set(func() { f.fake.upstream = nil })
	f.expect(f.step(m.ID), models.StatusDownloading, "")
	m = f.step(m.ID)
	f.expect(m, models.StatusLoading, "")
	if m.Selection.Digest != found {
		t.Fatalf("digest = %s", m.Selection.Digest)
	}
}

func TestModelRegistryOutageOnlyMattersWithoutWeights(t *testing.T) {
	f := newModelsFixture(t)
	m := f.downloading("small")
	f.fake.set(func() { f.fake.upstream = errors.New("the Ollama registry did not answer") })
	f.expect(f.step(m.ID), models.StatusDownloading, models.ErrDownloadFailed)
	f.fake.set(func() { f.fake.seen.Present, f.fake.seen.Digest = true, m.Selection.Digest })
	f.expect(f.step(m.ID), models.StatusLoading, "")
}

func TestModelDiskLow(t *testing.T) {
	f := newModelsFixture(t)
	m := f.downloading("small")
	f.fake.set(func() { f.fake.disk = 4 << 30 })
	m = f.step(m.ID)
	f.expect(m, models.StatusError, models.ErrDiskLow)
	if f.fake.pulls != 0 || !strings.Contains(m.Message, "4.0 GiB") {
		t.Fatalf("message = %q", m.Message)
	}
	// Space can also run out while the download runs.
	f.fake.set(func() {
		f.fake.disk = 6 << 30
		f.fake.pull = func(ctx context.Context, _ func(models.Progress)) error {
			f.fake.set(func() { f.fake.disk = 3 << 30 })
			<-ctx.Done()
			return ctx.Err()
		}
	})
	f.call("POST", "/models/"+m.ID+"/retry", "", map[string]any{}, 202)
	f.expect(f.step(m.ID), models.StatusDownloading, "")
	m = f.step(m.ID)
	f.expect(m, models.StatusError, models.ErrDiskLow)
	if f.fake.pulls != 1 || !strings.Contains(m.Message, "3.0 GiB") {
		t.Fatalf("message = %q", m.Message)
	}
}

func TestModelOneDownloadAtATime(t *testing.T) {
	f := newModelsFixture(t)
	first, second := f.downloading("small"), f.downloading("second")
	f.r.downloads <- struct{}{} // another download runs
	m := f.step(second.ID)
	f.expect(m, models.StatusDownloading, "")
	if f.fake.pulls != 0 || !strings.Contains(m.Message, "Waiting for another") {
		t.Fatalf("message = %q", m.Message)
	}
	<-f.r.downloads
	f.expect(f.step(first.ID), models.StatusLoading, "")
}

func TestModelLoadFailures(t *testing.T) {
	f := newModelsFixture(t)
	m := f.downloading("small")
	f.expect(f.step(m.ID), models.StatusLoading, "")
	f.fake.set(func() { f.fake.load = func(context.Context) error { return models.ErrLoad } })
	for range 2 {
		f.expect(f.step(m.ID), models.StatusLoading, models.ErrLoadFailed)
	}
	f.expect(f.step(m.ID), models.StatusError, models.ErrLoadFailed)

	retry := func() {
		t.Helper()
		f.call("POST", "/models/"+m.ID+"/retry", "", map[string]any{}, 202)
		f.expect(f.step(m.ID), models.StatusDownloading, "")
		f.expect(f.step(m.ID), models.StatusLoading, "")
	}
	f.fake.set(func() { f.fake.load = func(context.Context) error { return models.ErrEngineMemory } })
	retry()
	f.expect(f.step(m.ID), models.StatusError, models.ErrOutOfMemory)

	defer func(bound time.Duration) { modelLoadBound = bound }(modelLoadBound)
	modelLoadBound = 10 * time.Millisecond
	f.fake.set(func() { f.fake.load = func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() } })
	retry()
	f.expect(f.step(m.ID), models.StatusError, models.ErrLoadFailed)
}

func TestModelGPUNotUsed(t *testing.T) {
	f := newModelsFixture(t)
	f.fake.set(func() {
		f.fake.nodes[0].GPUs, f.fake.nodes[0].GPUMemoryBytes, f.fake.nodes[0].GPUProduct = 1, 24<<30, "Test GPU"
	})
	request := modelRequest("small")
	request["accelerator"] = "gpu"
	plan := f.call("POST", "/models/plan", "", request, 200)
	id := f.call("POST", "/models", "deploy-gpu", map[string]any{"request": request, "plan_digest": plan["plan_digest"]}, 202)["id"].(string)
	f.finishDeployments("succeeded", "")
	f.step(id)
	f.expect(f.step(id), models.StatusLoading, "")
	f.fake.set(func() { f.fake.seen.SizeBytes, f.fake.seen.VRAMBytes = 100<<30, 94<<30 })
	m := f.step(id)
	f.expect(m, models.StatusError, models.ErrGPUNotUsed)
	if m.Published {
		t.Fatal("a model outside its GPU was published")
	}
	f.fake.set(func() { f.fake.seen.VRAMBytes = 95 << 30 })
	f.call("POST", "/models/"+id+"/retry", "", map[string]any{}, 202)
	f.step(id)
	f.step(id)
	f.expect(f.step(id), models.StatusPublishing, "")
}

func TestModelEngineCrashLoop(t *testing.T) {
	f := newModelsFixture(t)
	m := f.ready("small")
	pod := cluster.ModelPod{Exists: true, Ready: true, UID: m.ApplicationID, Node: "worker-1"}
	crash := func(reason string, code int32) {
		f.fake.set(func() {
			pod.Restarts++
			pod.LastReason, pod.LastExit = reason, code
			f.fake.pods[m.ApplicationID+"/engine"] = pod
			f.fake.seen.Loaded = false
		})
	}
	// One short restart keeps the route while the model loads again.
	crash("Error", 2)
	m = f.step(m.ID)
	f.expect(m, models.StatusLoading, "")
	if !m.Published || m.Attempts != 1 {
		t.Fatalf("model after one restart = %+v", m)
	}
	f.expect(f.step(m.ID), models.StatusPublishing, "")
	f.expect(f.step(m.ID), models.StatusReady, "")

	// Another process counts on from what was saved.
	f.r = f.s.newModelReconciler()
	f.expect(f.step(m.ID), models.StatusReady, "")
	crash("Error", 2)
	f.expect(f.step(m.ID), models.StatusLoading, "")
	crash("Error", 2)
	m = f.step(m.ID)
	f.expect(m, models.StatusError, models.ErrEngineCrashed)
	if m.Published || !strings.Contains(m.Message, "Error (code 2)") {
		t.Fatalf("message = %q", m.Message)
	}
	noModelDue(t, f.db)
	before := f.revisions(f.gateway().ApplicationID)
	f.finishDeployments("succeeded", "")
	if f.gateway(); before != 3 {
		t.Fatalf("the route was not removed: %d gateway revisions", before)
	}

	f.call("POST", "/models/"+m.ID+"/retry", "", map[string]any{}, 202)
	f.step(m.ID)
	f.step(m.ID)
	f.expect(f.step(m.ID), models.StatusPublishing, "")
	crash("OOMKilled", 137)
	f.expect(f.step(m.ID), models.StatusLoading, "")
	crash("OOMKilled", 137)
	m = f.step(m.ID)
	f.expect(m, models.StatusError, models.ErrOutOfMemory)
	if !strings.Contains(m.Message, "OOMKilled (code 137)") {
		t.Fatalf("message = %q", m.Message)
	}
}

func TestModelSteadyRunForgetsCrashes(t *testing.T) {
	f := newModelsFixture(t)
	m := f.ready("small")
	f.fake.set(func() { f.fake.seen.Loaded = false }) // its process stopped inside the pod
	m = f.step(m.ID)
	f.expect(m, models.StatusLoading, "")
	f.step(m.ID)
	if m = f.step(m.ID); m.Status != models.StatusReady || m.Attempts != 1 {
		t.Fatalf("model = %+v", m)
	}
	f.r.stable[m.ID] = time.Now().Add(-modelStable)
	if m = f.step(m.ID); m.Attempts != 0 {
		t.Fatal("an old crash still counts")
	}
}

func TestModelEngineLostDuringLoadCountsOnce(t *testing.T) {
	f := newModelsFixture(t)
	m := f.downloading("small")
	f.expect(f.step(m.ID), models.StatusLoading, "")
	f.fake.set(func() { f.fake.load = func(context.Context) error { return models.ErrEngineUnreachable } })
	m = f.step(m.ID)
	f.expect(m, models.StatusLoading, "")
	if m.Attempts != 0 {
		t.Fatal("the attempt was counted before the pod was checked")
	}
	f.fake.set(func() {
		f.fake.pods[m.ApplicationID+"/engine"] = cluster.ModelPod{Exists: true, Ready: true, UID: m.ApplicationID, Restarts: 1, LastReason: "Error", LastExit: 1}
	})
	if m = f.step(m.ID); m.Attempts != 1 {
		t.Fatalf("one crash counted %d times", m.Attempts)
	}
}

func TestModelGatewayFailureBacksOff(t *testing.T) {
	f := newModelsFixture(t)
	m := f.ready("small")
	f.callAs(f.credentialKey(), "POST", "/models/"+m.ID+"/keys", "", map[string]any{"name": "laptop"}, 201)
	g := f.gateway()
	revisions := f.revisions(g.ApplicationID)
	f.finishDeployments("failed", "The gateway did not become ready.")
	for range 3 {
		g = f.gateway()
	}
	if g.Status != "error" || !strings.Contains(g.Message, "did not become ready") || f.revisions(g.ApplicationID) != revisions {
		t.Fatalf("gateway = %+v with %d revisions, want %d", g, f.revisions(g.ApplicationID), revisions)
	}
	f.expect(f.step(m.ID), models.StatusReady, "") // the previous configuration still serves it

	// Without a running gateway the endpoint is unavailable, and says so.
	f.fake.set(func() { f.fake.pods[g.ApplicationID+"/gateway"] = cluster.ModelPod{Exists: true, UID: "gateway"} })
	m = f.step(m.ID)
	f.expect(m, models.StatusPublishing, models.ErrGatewayUnhealthy)
	if !m.Published {
		t.Fatal("a gateway problem removed the route")
	}

	_, err := f.db.Pool.Exec(f.ctx, "UPDATE deployments SET finished_at=now()-interval '1 minute' WHERE application_id=$1", g.ApplicationID)
	f.must(err)
	f.gateway()
	if got := f.revisions(g.ApplicationID); got != revisions+1 {
		t.Fatalf("the gateway has %d revisions after the delay, want %d", got, revisions+1)
	}
	f.fake.set(func() { delete(f.fake.pods, g.ApplicationID+"/gateway") })
	f.finishDeployments("succeeded", "")
	if g = f.gateway(); g.Status != "ready" {
		t.Fatalf("gateway = %+v", g)
	}
	f.expect(f.step(m.ID), models.StatusReady, "")
}

func TestModelGatewayStopsAfterRepeatedFailures(t *testing.T) {
	f := newModelsFixture(t)
	m := f.ready("small")
	key := f.credentialKey()
	f.callAs(key, "POST", "/models/"+m.ID+"/keys", "", map[string]any{"name": "laptop"}, 201)
	g := f.gateway()
	first := f.revisions(g.ApplicationID)
	fail := func() models.Gateway {
		t.Helper()
		f.finishDeployments("failed", "The gateway did not become ready.")
		f.gateway()
		_, err := f.db.Pool.Exec(f.ctx, "UPDATE deployments SET finished_at=now()-interval '1 day' WHERE application_id=$1", g.ApplicationID)
		f.must(err)
		return f.gateway()
	}
	for range 7 {
		g = fail()
	}
	if got := f.revisions(g.ApplicationID); got != first+4 {
		t.Fatalf("%d revisions of one configuration, want 5", got-first+1)
	}
	for _, want := range []string{"5 attempts", "stopped trying", "deleted keys still do", "did not become ready", "save the gateway settings again"} {
		if g.Status != "error" || !strings.Contains(g.Message, want) {
			t.Fatalf("gateway = %+v, want %q", g, want)
		}
	}

	// Another configuration is a new start.
	f.callAs(key, "POST", "/models/"+m.ID+"/keys", "", map[string]any{"name": "phone"}, 201)
	f.gateway()
	if got := f.revisions(g.ApplicationID); got != first+5 {
		t.Fatalf("a changed configuration was not submitted: %d", got-first)
	}
	for range 7 {
		g = fail()
	}
	stopped := f.revisions(g.ApplicationID)
	if stopped != first+9 || !strings.Contains(g.Message, "stopped trying") {
		t.Fatalf("%d revisions, %+v", stopped-first, g)
	}

	// So is an administrator who saves the same settings.
	plan := f.call("POST", "/model-gateway/plan", "", map[string]any{"public": false}, 200)
	f.call("POST", "/model-gateway/deploy", "gateway-again", map[string]any{"public": false, "plan_digest": plan["plan_digest"]}, 202)
	g = fail()
	if got := f.revisions(g.ApplicationID); got != stopped+2 || strings.Contains(g.Message, "stopped trying") {
		t.Fatalf("%d revisions after the save, %+v", got-stopped, g)
	}
	f.finishDeployments("succeeded", "")
	if g = f.gateway(); g.Status != "ready" || g.Message != "" {
		t.Fatalf("gateway = %+v", g)
	}
}

// Full access keys refuse new ones, and never hold up a deleted one.
func TestModelKeyLimitNeverBlocksRevocation(t *testing.T) {
	f := newModelsFixture(t)
	m := f.ready("small")
	key := f.credentialKey()
	created := f.callAs(key, "POST", "/models/"+m.ID+"/keys", "", map[string]any{"name": "leaked"}, 201)
	id := created["key"].(map[string]any)["id"].(string)
	f.gateway()
	f.finishDeployments("succeeded", "")
	application := f.gateway().ApplicationID
	config := func() string {
		t.Helper()
		app, err := f.db.Application(f.ctx, application)
		f.must(err)
		out, _ := models.GatewayConfigOf(app.Spec)
		return string(out)
	}
	fill := func(from, to int) {
		t.Helper()
		_, err := f.db.Pool.Exec(f.ctx, "INSERT INTO model_keys(id,kind,name,model_id,key_hash) SELECT md5(n::text),'access','fill',$1,md5(n::text)||md5(n::text) FROM generate_series($2::int,$3::int) n", m.ID, from, to)
		f.must(err)
	}
	if !strings.Contains(config(), id) {
		t.Fatal("the key was never applied")
	}
	fill(1, 200) // more than this version accepts
	if message := f.refused(key, "POST", "/models/"+m.ID+"/keys", "", map[string]any{"name": "more"}, 409, "conflict"); !strings.Contains(message, "at most 20") {
		t.Fatal(message)
	}
	f.callAs(key, "DELETE", "/models/"+m.ID+"/keys/"+id, "", nil, 200)
	f.gateway()
	if strings.Contains(config(), id) {
		t.Fatal("the deleted key is still accepted")
	}
	f.finishDeployments("succeeded", "")

	// A configuration that cannot be written at all is a visible error.
	fill(201, 600)
	g := f.gateway()
	if g.Status != "error" || !strings.Contains(g.Message, "delete unused access keys") {
		t.Fatalf("gateway = %+v", g)
	}
	_, err := f.db.Pool.Exec(f.ctx, "DELETE FROM model_keys WHERE name='fill'")
	f.must(err)
	f.r.gatewayWait = time.Time{}
	f.gateway()
	f.finishDeployments("succeeded", "")
	if g = f.gateway(); g.Status != "ready" {
		t.Fatalf("gateway = %+v", g)
	}
}

func TestModelGatewayCoalescesChangesAndKeepsItsVersion(t *testing.T) {
	f := newModelsFixture(t)
	m := f.ready("small")
	g := f.gateway()
	const older = "cr.agentgateway.dev/agentgateway:v1.8.0@sha256:"
	_, err := f.db.Pool.Exec(f.ctx, "UPDATE applications SET spec=jsonb_set(spec,'{services,gateway,image}',to_jsonb($2::text)) WHERE id=$1", g.ApplicationID, older+strings.Repeat("c", 64))
	f.must(err)
	before := f.revisions(g.ApplicationID)
	for _, name := range []string{"one", "two", "three"} {
		f.callAs(f.credentialKey(), "POST", "/models/"+m.ID+"/keys", "", map[string]any{"name": name}, 201)
		f.gateway()
	}
	if got := f.revisions(g.ApplicationID); got != before+1 {
		t.Fatalf("a burst made %d revisions while one was pending", got-before)
	}
	f.finishDeployments("succeeded", "")
	f.gateway()
	if got := f.revisions(g.ApplicationID); got != before+2 {
		t.Fatalf("the rest of the burst made %d revisions", got-before)
	}
	app, err := f.db.Application(f.ctx, g.ApplicationID)
	f.must(err)
	if !strings.HasPrefix(app.Spec.Services["gateway"].Image, older) {
		t.Fatalf("an unreviewed change replaced the gateway image with %s", app.Spec.Services["gateway"].Image)
	}
	if view := f.call("GET", "/model-gateway", "", nil, 200); view["version"] != "v1.8.0" {
		t.Fatalf("version = %v", view["version"])
	}
}

func TestRunModelsKeepsOtherModelsMoving(t *testing.T) {
	f := newModelsFixture(t)
	defer func(tick, gateway time.Duration) { modelTick, modelGatewayTick = tick, gateway }(modelTick, modelGatewayTick)
	modelTick, modelGatewayTick = 5*time.Millisecond, 5*time.Millisecond
	slow := f.downloading("slow")
	started := make(chan struct{})
	var once sync.Once // the other model can start its download too
	f.fake.set(func() {
		f.fake.pull = func(ctx context.Context, _ func(models.Progress)) error {
			once.Do(func() { close(started) })
			<-ctx.Done()
			return ctx.Err()
		}
	})
	ctx, stop := context.WithCancel(f.ctx)
	finished := make(chan struct{})
	go func() { defer close(finished); f.s.RunModels(ctx) }()
	<-started
	other := f.deploy("other")
	f.finishDeployments("succeeded", "")
	deadline := time.Now().Add(20 * time.Second)
	for f.model(other.ID).Status == models.StatusDeploying {
		if time.Now().After(deadline) {
			t.Fatal("a download holds up another model")
		}
		time.Sleep(5 * time.Millisecond)
	}
	stop()
	select {
	case <-finished:
	case <-time.After(20 * time.Second):
		t.Fatal("the loop did not stop")
	}
	if m := f.model(slow.ID); m.Status != models.StatusDownloading || m.ErrorCode != "" {
		t.Fatalf("model after shutdown = %+v", m)
	}
}

func TestModelFailureCauseIsNotRepeated(t *testing.T) {
	m := downloadFailed(models.Model{Attempts: modelDownloadAttempts}, fmt.Errorf("%w: no progress for 3m0s", models.ErrDownload))
	if strings.Count(strings.ToLower(m.Message), "could not be downloaded") != 1 || !strings.HasSuffix(m.Message, "No progress for 3m0s.") {
		t.Fatal(m.Message)
	}
}

func TestModelLostLeaseSavesNothing(t *testing.T) {
	f := newModelsFixture(t)
	m := f.downloading("small")
	claim, err := f.db.ClaimModel(f.ctx)
	f.must(err)
	f.call("DELETE", "/models/"+m.ID, "stop-during-step", map[string]any{"confirm_name": "small", "weights": "keep"}, 202)
	f.r.step(f.ctx, claim, func() {})
	f.expect(f.model(m.ID), models.StatusStopping, "")
	if err = f.db.RecordModelProgress(f.ctx, claim, models.Progress{}); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("the old claim is still valid: %v", err)
	}
}

func TestModelDigestMismatch(t *testing.T) {
	f := newModelsFixture(t)
	m := f.downloading("small")
	// The tag can move between the check and the end of the download.
	f.fake.set(func() {
		f.fake.pull = func(context.Context, func(models.Progress)) error {
			return fmt.Errorf("%w: approved digest a, found b", models.ErrUpstreamDigest)
		}
	})
	m = f.step(m.ID)
	f.expect(m, models.StatusError, models.ErrUpstreamChanged)
	if m.Published || m.WeightsCached {
		t.Fatalf("unreviewed weights were kept: %+v", m)
	}
	// Other weights on the volume are never loaded or served.
	f.fake.set(func() { f.fake.pull = nil })
	f.call("POST", "/models/"+m.ID+"/retry", "", map[string]any{}, 202)
	f.expect(f.step(m.ID), models.StatusDownloading, "")
	f.expect(f.step(m.ID), models.StatusLoading, "")
	f.fake.set(func() { f.fake.seen.Digest = strings.Repeat("d", 64) })
	m = f.step(m.ID)
	f.expect(m, models.StatusDownloading, "")
	if m.Published {
		t.Fatal("a model with other weights was published")
	}
}

func TestModelKeysStayOutOfLogsAndEvents(t *testing.T) {
	f := newModelsFixture(t)
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
	defer slog.SetDefault(previous)
	m := f.ready("small")
	app := f.consumer("shop", "")
	in := map[string]any{"application_id": app.ID, "service": "web"}
	plan := f.call("POST", "/models/"+m.ID+"/connection-plan", "", in, 200)
	f.call("POST", "/models/"+m.ID+"/connect", "connect-shop", map[string]any{"connection": in, "plan_digest": plan["plan_digest"], "confirm_application": "shop"}, 202)
	f.finishDeployments("succeeded", "")
	value := f.callAs(f.credentialKey(), "POST", "/models/"+m.ID+"/keys", "", map[string]any{"name": "laptop"}, 201)["value"].(string)
	f.gateway()
	var stored string
	f.must(f.db.Pool.QueryRow(f.ctx, `SELECT concat((SELECT string_agg(e::text,' ') FROM deployment_events e),(SELECT string_agg(a::text,' ') FROM audit_events a),(SELECT string_agg(spec::text,' ') FROM applications))`).Scan(&stored))
	bound, err := f.db.Application(f.ctx, app.ID)
	f.must(err)
	runtime, err := f.s.resolveModelRuntime(f.ctx, app.ID, bound.Spec)
	f.must(err)
	if logs.Len() == 0 || stored == "" || runtime.Key == "" {
		t.Fatal("there is nothing to check")
	}
	seen := logs.String() + stored + string(store.JSON(f.call("GET", "/models/"+m.ID+"/keys", "", nil, 200))) + string(store.JSON(f.call("GET", "/models/"+m.ID+"/connections", "", nil, 200)))
	for _, secret := range []string{value, runtime.Key} {
		if strings.Contains(seen, secret) {
			t.Fatal("a key value was logged, stored in an event or listed")
		}
	}
}
