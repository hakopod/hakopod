package store

import (
	"errors"
	"testing"
	"time"
)

// waits returns when this many sessions wait for a lock.
func (f modelFixture) waits(want int) {
	f.Helper()
	for range 500 {
		if f.count("pg_stat_activity WHERE datname=current_database() AND wait_event_type='Lock'") >= want {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	f.Fatalf("fewer than %d sessions wait", want)
}

// Two projects deploy a model of the same name while the gateway is created.
// One of them must get an answer about the name, not a database error.
func TestFirstModelsDoNotWaitForEachOther(t *testing.T) {
	f := newModelFixture(t)
	first, err := f.db.Pool.Begin(f.ctx)
	f.must(err)
	defer first.Rollback(f.ctx)
	gateway := f.gatewaySpec(false, "first")
	f.must(f.db.ensureModelGateway(asModels(f.ctx), first, f.admin, &gateway, "first-gateway-key"))
	// This stops demo after it has the gateway's lock.
	hold, err := f.db.Pool.Begin(f.ctx)
	f.must(err)
	defer hold.Rollback(f.ctx)
	_, err = hold.Exec(f.ctx, "SELECT pg_advisory_xact_lock(hashtextextended($1,31))", "virtual-network:demo:development")
	f.must(err)

	answers := make(chan error, 2)
	deploy := func(project string) {
		_, err := f.db.AcceptModel(f.ctx, f.admin, f.request(project, "development", "one", 4096), "deploy-from-"+project)
		answers <- err
	}
	go deploy("demo")
	f.waits(1)
	f.must(first.Commit(f.ctx))
	time.Sleep(200 * time.Millisecond) // demo goes on to the lock that is held
	f.waits(1)
	go deploy("other")
	f.waits(2)
	f.must(hold.Rollback(f.ctx))
	deployed := 0
	for range 2 {
		if err := <-answers; err == nil {
			deployed++
		} else if !errors.Is(err, ErrConflict) {
			t.Error("a database error reached the user:", err)
		}
	}
	if deployed != 1 || f.count("models WHERE deleted_at IS NULL") != 1 {
		t.Fatalf("%d models were deployed", deployed)
	}
}
