package store

import (
	"context"
	"testing"
	"time"
)

func TestMigration118LeavesOldInterruptionsAlone(t *testing.T) {
	db := isolatedDatabase(t)
	ctx := context.Background()
	pool, slot, _, _ := nativeHistoryFixture(t, db)
	// Recreate the version-117 boundary, then run the embedded migration again.
	for _, statement := range []string{
		"DROP INDEX actions_evictions_due", "DROP INDEX actions_evictions_alarm",
		"ALTER TABLE actions_evictions DROP COLUMN state,DROP COLUMN target,DROP COLUMN runner_id,DROP COLUMN slot_created_at,DROP COLUMN job_seen,DROP COLUMN job_id,DROP COLUMN requested_at,DROP COLUMN rerun_scope,DROP COLUMN refusals,DROP COLUMN failures,DROP COLUMN next_check_at,DROP COLUMN alarm_until",
		"ALTER TABLE actions_slots DROP COLUMN job_seen",
		"ALTER TABLE actions_pools DROP COLUMN rerun_search,DROP COLUMN accepted_target",
		"ALTER TABLE actions_demand DROP COLUMN rerun",
		"CREATE INDEX actions_evictions_pending ON actions_evictions(evicted_at) WHERE run_id>0 AND rerun_at IS NULL",
		"DELETE FROM schema_migrations WHERE version=118",
	} {
		if _, err := db.Pool.Exec(ctx, statement); err != nil {
			t.Fatal(statement, err)
		}
	}
	old := []struct {
		run      int64
		rerunAt  any
		reason   string
		expected string
	}{
		{0, nil, "", "unchecked"},
		{7, nil, "", "unchecked"},
		{8, time.Now(), "", "rerun"},
		{9, time.Now(), "Covered by the rerun of this attempt.", "rerun"},
		{10, time.Now(), "GitHub refused the rerun (HTTP 403).", "failed"},
	}
	want := map[string]string{}
	for _, row := range old {
		id := NewID()
		want[id] = row.expected
		if _, err := db.Pool.Exec(ctx, `INSERT INTO actions_evictions(slot_id,application_id,service,capacity,instance_id,instance_type,evicted_at,repository,run_id,run_attempt,rerun_at,rerun_error)
 VALUES($1,$2,$3,'aws','i-old','c7i.large',now()-interval '5 minutes',$4,$5,1,$6,$7)`, id, pool.ApplicationID, pool.Service, "team/repo", row.run, row.rerunAt, row.reason); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Pool.Exec(ctx, `UPDATE actions_slots SET phase='busy',runner_id=7,config=jsonb_set(config,'{actions,repository}','"team/repo"') WHERE id=$1`, slot.ID); err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	// A runner that GitHub accepted before the upgrade still proves the pool.
	var accepted string
	if err := db.Pool.QueryRow(ctx, `SELECT accepted_target FROM actions_pools WHERE service=$1`, pool.Service).Scan(&accepted); err != nil || accepted != "team/repo" {
		t.Fatal("accepted target", accepted, err)
	}
	evictions, err := db.ActionsEvictions(ctx, pool.ApplicationID, pool.Service)
	if err != nil || len(evictions) != len(old) {
		t.Fatal(evictions, err)
	}
	for _, e := range evictions {
		if e.State != want[e.SlotID] {
			t.Errorf("run %d: state %q, want %q", e.RunID, e.State, want[e.SlotID])
		}
		// A late delivery for the old job must not start a rerun either.
		if err = db.RecordActionsEvictedJob(ctx, e.SlotID, "team/repo", 11, 1, 5, 0, "", ""); err != nil {
			t.Fatal(err)
		}
	}
	if due, err := db.DueActionsReruns(ctx); err != nil || len(due) != 0 {
		t.Fatal("an old interruption is checked again", due, err)
	}
	if err = db.RefreshActionsRerunAlarms(ctx, false); err != nil {
		t.Fatal(err)
	}
	var alarms int
	if err = db.Pool.QueryRow(ctx, `SELECT count(*) FROM alarm_states WHERE fingerprint LIKE $1||':%'`, actionsRerunRule).Scan(&alarms); err != nil || alarms != 0 {
		t.Fatal("an old interruption raised an alarm", alarms, err)
	}
	// A runner that was busy during the upgrade counts as one that had a job.
	if err = db.RecordActionsEviction(ctx, slot, "aws", "i-new", "c7i.large"); err != nil {
		t.Fatal(err)
	}
	searching, err := db.SearchingActionsEvictions(ctx, pool.ApplicationID, pool.Service, slot.Config.Actions.Target().Name())
	if err != nil || len(searching) != 1 || !searching[0].JobSeen {
		t.Fatal("a new interruption is not looked up", searching, err)
	}
}
