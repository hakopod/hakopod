package store

import (
	"context"
	"testing"
)

// Many pools of one project that name the same repository must not keep a pool
// of another project from waking.
func TestActionsJobReachesEveryProject(t *testing.T) {
	db := isolatedDatabase(t)
	ctx := context.Background()
	const config = `{"replicas":1,"actions":{"repository":"team/repo","labels":["ci"],"idle_seconds":60}}`
	if _, err := db.Pool.Exec(ctx, `INSERT INTO actions_pools(application_id,service,project,environment,application_name,revision,config)
 SELECT 'a'||n,'ci','crowd','development','a'||n,1,$1::jsonb FROM generate_series(1,80) n`, config); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(ctx, "INSERT INTO actions_pools(application_id,service,project,environment,application_name,revision,config) VALUES('z','ci','quiet','development','z',1,$1::jsonb)", config); err != nil {
		t.Fatal(err)
	}
	if err := db.RecordActionsJobEvent(ctx, ActionsJobEvent{Action: "queued", JobID: 7, Repository: "team/repo", Labels: []string{"ci"}}); err != nil {
		t.Fatal(err)
	}
	var quiet, all int
	if err := db.Pool.QueryRow(ctx, "SELECT count(*) FILTER (WHERE application_id='z'),count(*) FROM actions_demand").Scan(&quiet, &all); err != nil {
		t.Fatal(err)
	}
	if quiet != 1 || all != 51 {
		t.Fatal("demand for the other project and in total", quiet, all)
	}
}

// A running migration waits for databases and data. It holds up only the queue
// of its own project.
func TestPlatformMigrationsQueuePerProject(t *testing.T) {
	db := isolatedDatabase(t)
	ctx := context.Background()
	if _, err := db.Pool.Exec(ctx, "INSERT INTO identities(id,name) VALUES('owner','Owner')"); err != nil {
		t.Fatal(err)
	}
	for i, id := range []string{"a1", "a2", "b1"} {
		if _, err := db.Pool.Exec(ctx, "INSERT INTO platform_migrations(id,identity_id,project,environment,application_name,provider,source_project_id,source_project_name,source_environment_id,source_team_id,proposal,expires_at,status,created_at) VALUES($1,'owner',$2,'development',$1,'vercel','p','p','','','{}',now()+interval '1 hour','queued',now()+$3*interval '1 second')", id, id[:1], i); err != nil {
			t.Fatal(err)
		}
	}
	claim := func(want string) {
		t.Helper()
		if m, err := db.ClaimPlatformMigration(ctx, NewID()); m.ID != want || (err == nil) != (want != "") {
			t.Fatalf("claimed %q, want %q: %v", m.ID, want, err)
		}
	}
	claim("a1")
	claim("b1")
	claim("")
	if _, err := db.Pool.Exec(ctx, "UPDATE platform_migrations SET lease_until=now()-interval '1 second' WHERE id='a1'"); err != nil {
		t.Fatal(err)
	}
	claim("a1") // resumed after its worker died
	if _, err := db.Pool.Exec(ctx, "UPDATE platform_migrations SET status='succeeded' WHERE id='a1'"); err != nil {
		t.Fatal(err)
	}
	claim("a2")
}
