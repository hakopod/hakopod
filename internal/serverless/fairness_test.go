package serverless

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hakopod/hakopod/internal/idlehttp"
	"github.com/hakopod/hakopod/internal/spec"
)

type shared struct {
	*Gateway
	t       *testing.T
	pending sync.WaitGroup
	release chan struct{}
	entered atomic.Int32
	stop    context.CancelFunc
	ctx     context.Context
}

// sharedGateway routes <service>.<project>.test. A service named "broken" never
// becomes ready and one named "busy" answers only when the test releases it.
func sharedGateway(t *testing.T, concurrency int, names ...string) *shared {
	t.Helper()
	s := &shared{t: t, release: make(chan struct{})}
	s.ctx, s.stop = context.WithCancel(context.Background())
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.Host, "busy") {
			s.entered.Add(1)
			<-s.release
		}
		w.WriteHeader(204)
	}))
	f := &fakeRuntime{await: func(ctx context.Context, target idlehttp.IdleHTTPService) error {
		if strings.HasPrefix(target.Service, "broken") {
			<-ctx.Done()
			return ctx.Err()
		}
		return nil
	}}
	for _, name := range names {
		service, project, _ := strings.Cut(name, ".")
		f.routes = append(f.routes, Route{Target: idlehttp.IdleHTTPService{ApplicationID: project, Project: project, Service: service, Revision: 1, Hosts: []string{name + ".test"}}, Backend: backend.URL, Settings: spec.Serverless{IdleSeconds: 30, StartupTimeoutSeconds: 5, RequestTimeoutSeconds: 30, MaxConcurrency: concurrency}})
	}
	s.Gateway = New(f)
	if err := s.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.stop(); close(s.release); s.pending.Wait(); backend.Close() })
	return s
}

func (s *shared) get(ctx context.Context, name string) int {
	w := httptest.NewRecorder()
	s.ServeHTTP(w, httptest.NewRequest("GET", "http://"+name+".test/", nil).WithContext(ctx))
	return w.Code
}

// flood sends n requests at once and waits until none of them is on its way in:
// each has been answered or is held by the gateway. It returns how many are held.
func (s *shared) flood(n int, name string) int {
	s.t.Helper()
	var started, answered atomic.Int32
	for range n {
		s.pending.Add(1)
		go func() {
			defer s.pending.Done()
			started.Add(1)
			s.get(s.ctx, name)
			answered.Add(1)
		}()
	}
	for previous, same := int32(-1), 0; same < 5; time.Sleep(20 * time.Millisecond) {
		if now := answered.Load(); started.Load() == int32(n) && now == previous {
			same++
		} else {
			previous, same = now, 0
		}
	}
	return n - int(answered.Load())
}

func (s *shared) serves(name string) {
	s.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if code := s.get(ctx, name); code != 204 {
		s.t.Errorf("%s answered %d while another service was busy", name, code)
	}
}

func TestNeverReadyServiceLeavesOtherProjectsAlone(t *testing.T) {
	g := sharedGateway(t, 64, "broken.a", "broken2.a", "broken3.a", "awake.b", "asleep.b")
	g.serves("awake.b")
	for _, name := range []string{"broken.a", "broken2.a", "broken3.a"} {
		g.flood(100, name)
	}
	g.serves("awake.b")
	g.serves("asleep.b")
}

// Anyone can send requests to a public service, so its own limit also covers
// the requests that only wait for it to start.
func TestWaitingRequestsCountTowardsTheServiceLimit(t *testing.T) {
	g := sharedGateway(t, 1, "broken.a", "awake.a", "asleep.a")
	g.serves("awake.a")
	if held := g.flood(200, "broken.a"); held != 1 {
		t.Errorf("a service with max_concurrency = 1 holds %d requests", held)
	}
	g.serves("awake.a")
	g.serves("asleep.a")
}

func TestBusyProjectLeavesRoomForOthers(t *testing.T) {
	g := sharedGateway(t, 64, "busy.a", "busy2.a", "awake.b", "asleep.b")
	g.serves("awake.b")
	held := g.flood(100, "busy.a") + g.flood(100, "busy2.a")
	if held != 64 {
		t.Errorf("one project holds %d requests, want 64", held)
	}
	g.serves("awake.b")
	g.serves("asleep.b")
}

func TestInstallationLimitHolds(t *testing.T) {
	g := sharedGateway(t, 64, "busy.a", "busy.b", "busy.c", "awake.d")
	held := g.flood(100, "busy.a") + g.flood(100, "busy.b") + g.flood(100, "busy.c")
	if held != 128 || g.entered.Load() != 128 {
		t.Errorf("the gateway holds %d requests and forwarded %d, want 128", held, g.entered.Load())
	}
	if code := g.get(context.Background(), "awake.d"); code != 503 {
		t.Error("a full gateway answered", code)
	}
}

// Broken services of many projects can fill the room for waiting requests, but
// never the room of services that are awake.
func TestWaitingRequestsLeaveRoomForAwakeServices(t *testing.T) {
	g := sharedGateway(t, 64, "broken.a", "broken.b", "broken.c", "broken.d", "awake.e")
	g.serves("awake.e")
	held := 0
	for _, name := range []string{"broken.a", "broken.b", "broken.c", "broken.d"} {
		held += g.flood(100, name)
	}
	if held != 64 {
		t.Errorf("%d requests wait for a start, want 64", held)
	}
	g.serves("awake.e")
}

func TestCountsReturnToZero(t *testing.T) {
	g := sharedGateway(t, 4, "broken.a", "awake.a", "awake.b")
	g.flood(20, "broken.a")
	g.serves("awake.a")
	g.serves("awake.b")
	g.stop()
	g.pending.Wait()
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.requests != 0 || g.waiting != 0 || len(g.projects) != 0 || len(g.scaling) != 0 {
		t.Errorf("finished requests still count: %d requests, %d waiting, %d projects, %d scaling", g.requests, g.waiting, len(g.projects), len(g.scaling))
	}
}
