package worker

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/hakopod/hakopod/internal/cluster"
	"github.com/hakopod/hakopod/internal/models"
	"github.com/hakopod/hakopod/internal/spec"
	"github.com/hakopod/hakopod/internal/store"
)

// slowEngines never finishes a model engine and finishes everything else.
type slowEngines struct {
	*cluster.Client
	started, gateway chan struct{}
}

func (s *slowEngines) Deploy(ctx context.Context, target cluster.Target, _ func(cluster.Event)) (cluster.Observation, error) {
	if _, engine := target.Spec.Services[models.EngineService]; engine {
		s.started <- struct{}{}
		<-ctx.Done()
		return cluster.Observation{}, ctx.Err()
	}
	close(s.gateway)
	return cluster.Observation{Revision: target.Revision, ObservedAt: time.Now(), Status: "healthy", Services: []cluster.ServiceStatus{}}, nil
}

func (s *slowEngines) ResolveScoped(_ context.Context, app spec.Application, _, _ string) (spec.Application, error) {
	return app, nil
}

// A deleted key works until the gateway is replaced, so engines that take long
// to deploy may not hold up the gateway.
func TestModelGatewayHasItsOwnLane(t *testing.T) {
	db, p := workerDatabase(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	config, err := models.GatewayConfig(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	gateway, err := models.GatewayApplicationSpec(config, false, "")
	if err != nil {
		t.Fatal(err)
	}
	selection := models.Selection{CatalogID: "qwen3-0.6b", Quant: "Q4_K_M", Reference: "qwen3:0.6b", Digest: strings.Repeat("a", 64), Kind: "chat", Context: 4096, Accelerator: models.AcceleratorCPU, VolumeGiB: 2, MemoryMiB: 1024, CPURequest: "1", CPULimit: "1"}
	engine, err := spec.Normalize(spec.Application{Name: "model-qwen", Services: map[string]spec.Service{models.EngineService: models.Ollama{}.Service(selection)}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.AcceptModel(ctx, p, store.ModelAcceptance{Model: models.Model{Project: "demo", Environment: "development", Name: "qwen", Selection: selection}, Spec: engine, Gateway: &gateway}, "deploy-qwen"); err != nil {
		t.Fatal(err)
	}
	// The only ordinary lane finds the engine first.
	if _, err = db.Pool.Exec(ctx, "UPDATE deployments SET created_at=now()-interval '1 hour' WHERE spec->>'name'='model-qwen'"); err != nil {
		t.Fatal(err)
	}
	runtime := &slowEngines{started: make(chan struct{}, 8), gateway: make(chan struct{})}
	done := make(chan struct{})
	go func() {
		defer close(done)
		(&Worker{Store: db, Cluster: runtime, Concurrency: 1, Timeout: time.Minute}).Run(ctx)
	}()
	for name, reached := range map[string]chan struct{}{"engine": runtime.started, "gateway": runtime.gateway} {
		select {
		case <-reached:
		case <-time.After(15 * time.Second):
			t.Error("not deployed:", name)
		}
	}
	cancel()
	<-done
}

type nodeEgressRuntime struct {
	*cluster.Client
	refreshed chan struct{}
}

func (r *nodeEgressRuntime) RefreshNodeEgress(context.Context) error {
	r.refreshed <- struct{}{}
	return nil
}

func TestWorkerKeepsNodeEgressUpToDate(t *testing.T) {
	db, _ := workerDatabase(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	runtime := &nodeEgressRuntime{refreshed: make(chan struct{}, 8)}
	done := make(chan struct{})
	go func() {
		defer close(done)
		(&Worker{Store: db, Cluster: runtime, Concurrency: 1, Timeout: time.Minute}).Run(ctx)
	}()
	select {
	case <-runtime.refreshed:
	case <-ctx.Done():
		t.Error("the worker never refreshed the policies")
	}
	cancel()
	<-done
}
