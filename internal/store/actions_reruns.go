package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/hakopod/hakopod/internal/actions"
	"github.com/hakopod/hakopod/internal/spec"
	"github.com/jackc/pgx/v5"
)

// ActionsEviction is one spot interruption and what became of its job. State
// searching looks for the job, waiting waits for its run to end so GitHub
// accepts the rerun; every other state is an outcome.
type ActionsEviction struct {
	SlotID        string     `json:"slot_id"`
	ApplicationID string     `json:"-"`
	Service       string     `json:"-"`
	Capacity      string     `json:"capacity"`
	InstanceID    string     `json:"instance_id"`
	InstanceType  string     `json:"instance_type"`
	EvictedAt     time.Time  `json:"evicted_at"`
	Repository    string     `json:"repository,omitempty"`
	RunID         int64      `json:"run_id,omitempty"`
	RunAttempt    int64      `json:"run_attempt,omitempty"`
	State         string     `json:"rerun_state"`
	RerunAt       *time.Time `json:"rerun_at,omitempty"`
	RerunError    string     `json:"rerun_error,omitempty"`
	RunnerID      int64      `json:"-"`
	SlotCreatedAt time.Time  `json:"-"`
	JobSeen       bool       `json:"-"`
	JobID         int64      `json:"-"`
	RequestedAt   *time.Time `json:"-"`
	Refusals      int        `json:"-"`
	Failures      int        `json:"-"`
}

const actionsEvictionColumns = `slot_id,application_id,service,capacity,instance_id,instance_type,evicted_at,repository,run_id,run_attempt,state,rerun_at,rerun_error,runner_id,slot_created_at,job_seen,job_id,requested_at,refusals,failures`

func (s *Store) actionsEvictions(ctx context.Context, where string, args ...any) ([]ActionsEviction, error) {
	rows, err := s.Pool.Query(ctx, `SELECT `+actionsEvictionColumns+` FROM actions_evictions WHERE `+where, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[ActionsEviction])
}

// RecordActionsEviction notes a spot interruption once per slot. Rows are kept
// for 30 days: long enough for the rerun and the instance type cool-down. An
// idle runner may still get a job until its VM is gone, so it is looked up later.
func (s *Store) RecordActionsEviction(ctx context.Context, slot ActionsSlot, capacity, instanceID, instanceType string) error {
	_, err := s.Pool.Exec(ctx, `WITH expired AS (DELETE FROM actions_evictions WHERE evicted_at<now()-interval '30 days'),
 seen AS (SELECT COALESCE((SELECT job_seen FROM actions_slots WHERE id=$1),false) AS job)
 INSERT INTO actions_evictions(slot_id,application_id,service,capacity,instance_id,instance_type,runner_id,slot_created_at,job_seen,next_check_at)
 SELECT $1,$2,$3,$4,$5,$6,$7,$8,job,now()+CASE WHEN job THEN interval '1 minute' ELSE interval '3 minutes' END FROM seen ON CONFLICT(slot_id) DO NOTHING`,
		slot.ID, slot.ApplicationID, slot.Service, capacity, instanceID, instanceType, slot.RunnerID, slot.CreatedAt)
	return err
}

// EvictedActionsInstanceTypes lists types of a capacity to skip: an instance
// type evicted three times within 30 minutes rests for an hour after the third.
func (s *Store) EvictedActionsInstanceTypes(ctx context.Context, capacity string) ([]string, error) {
	rows, err := s.Pool.Query(ctx, `SELECT DISTINCT a.instance_type FROM actions_evictions a WHERE a.capacity=$1 AND a.evicted_at>now()-interval '1 hour'
 AND (SELECT count(*) FROM actions_evictions b WHERE b.capacity=a.capacity AND b.instance_type=a.instance_type AND b.evicted_at BETWEEN a.evicted_at-interval '30 minutes' AND a.evicted_at)>=3`, capacity)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// ActionsEvictions lists a pool's recent interruptions for its status.
func (s *Store) ActionsEvictions(ctx context.Context, application, service string) ([]ActionsEviction, error) {
	return s.actionsEvictions(ctx, `application_id=$1 AND service=$2 ORDER BY evicted_at DESC,slot_id LIMIT 20`, application, service)
}

// SearchingActionsEvictions lists a pool's interruptions whose job is unknown.
func (s *Store) SearchingActionsEvictions(ctx context.Context, application, service string) ([]ActionsEviction, error) {
	return s.actionsEvictions(ctx, `application_id=$1 AND service=$2 AND state='searching' ORDER BY evicted_at,slot_id LIMIT 200`, application, service)
}

// DueActionsReruns lists interruptions with something left to check.
func (s *Store) DueActionsReruns(ctx context.Context) ([]ActionsEviction, error) {
	return s.actionsEvictions(ctx, `next_check_at<=now() ORDER BY next_check_at,slot_id LIMIT 100`)
}

// RecordActionsEvictedJob attaches the job that ran on an evicted runner. The
// delivering connection's scope bounds which pools it can reach, and the
// repository must belong to the pool's own GitHub target.
func (s *Store) RecordActionsEvictedJob(ctx context.Context, slot, repository string, runID, attempt, jobID int64, project, environment string) error {
	var config spec.Service
	err := s.Pool.QueryRow(ctx, `SELECT p.config FROM actions_evictions e JOIN actions_pools p USING(application_id,service)
 WHERE e.slot_id=$1 AND e.state='searching' AND ($2='' OR (p.project=$2 AND p.environment=$3))`, slot, project, environment).Scan(&config)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	o := actions.Observation{Repository: repository, RunID: runID, Attempt: attempt}
	if config.Actions == nil || !o.Valid(config.Actions.Target()) {
		return nil
	}
	_, err = s.Pool.Exec(ctx, `UPDATE actions_evictions SET repository=$2,run_id=$3,run_attempt=$4,job_id=$5,state='waiting',refusals=0,failures=0,next_check_at=now() WHERE slot_id=$1 AND state='searching'`, slot, repository, runID, attempt, jobID)
	return err
}

// ActionsRerunSearch is a pool's walk through GitHub's workflow runs. It
// covers interruptions recorded before Started.
type ActionsRerunSearch struct {
	Started      time.Time `json:"started"`
	Since        time.Time `json:"since"`
	Repositories []string  `json:"repositories"` // the first is being read
	Page         int       `json:"page"`         // its next page of runs; 0 after the last
	Runs         []int64   `json:"runs"`         // its runs whose jobs are still to be read
	Truncated    bool      `json:"truncated"`
	Refused      int       `json:"refused"` // HTTP status of a repository GitHub would not show
}

func (s *Store) ActionsRerunSearch(ctx context.Context, application, service string) (*ActionsRerunSearch, error) {
	var data []byte
	if err := s.Pool.QueryRow(ctx, `SELECT rerun_search FROM actions_pools WHERE application_id=$1 AND service=$2`, application, service).Scan(&data); err != nil || data == nil {
		return nil, err
	}
	v := &ActionsRerunSearch{}
	return v, json.Unmarshal(data, v)
}

// SaveActionsRerunSearch keeps the walk for the next pass; nil ends it.
func (s *Store) SaveActionsRerunSearch(ctx context.Context, application, service string, v *ActionsRerunSearch) error {
	var data any
	if v != nil {
		data = JSON(v)
	}
	_, err := s.Pool.Exec(ctx, `UPDATE actions_pools SET rerun_search=$3 WHERE application_id=$1 AND service=$2`, application, service, data)
	return err
}

// ActionsRerunStep is the result of one check. A zero Next ends the checks.
type ActionsRerunStep struct {
	State string
	Next  time.Duration
	Error string
	Alarm bool
}

// An interruption shares its checks with the pool's others in the same state
// and run attempt; those still searching have no run yet.
const actionsRerunGroup = ` WHERE application_id=$1 AND service=$2 AND repository=$3 AND run_id=$4 AND run_attempt=$5 AND state=$6`

func (e ActionsEviction) group(args ...any) []any {
	return append([]any{e.ApplicationID, e.Service, e.Repository, e.RunID, e.RunAttempt, e.State}, args...)
}

// StepActionsRerun moves an interruption's group, or only the named slots of
// it, to a state. It does nothing once the group has moved on.
func (s *Store) StepActionsRerun(ctx context.Context, e ActionsEviction, step ActionsRerunStep, slots ...string) error {
	if len(step.Error) > 512 {
		step.Error = step.Error[:512]
	}
	_, err := s.Pool.Exec(ctx, `UPDATE actions_evictions SET state=$7,rerun_error=$8,refusals=0,failures=0,
 next_check_at=CASE WHEN $9::bigint>0 THEN now()+make_interval(secs=>$9::bigint) END,
 alarm_until=CASE WHEN $10 THEN COALESCE(alarm_until,now()+interval '7 days') END,
 rerun_at=CASE WHEN $7 IN ('rerun','failed') THEN COALESCE(rerun_at,now()) ELSE rerun_at END`+actionsRerunGroup+` AND ($11::text[] IS NULL OR slot_id=ANY($11))`,
		e.group(step.State, step.Error, int64(step.Next.Seconds()), step.Alarm, slots)...)
	return err
}

// RetryActionsRerun keeps the state and checks again later, after an answer
// that was a refusal or a failure to answer.
func (s *Store) RetryActionsRerun(ctx context.Context, e ActionsEviction, next time.Time, refused, failed bool) error {
	_, err := s.Pool.Exec(ctx, `UPDATE actions_evictions SET next_check_at=$7,refusals=refusals+$8::boolean::int,failures=failures+$9::boolean::int`+actionsRerunGroup, e.group(next, refused, failed)...)
	return err
}

// OpenActionsEvictions returns the slots among ids whose lost job still needs
// a rerun, and how many others belong to a runner that is not cleaned up yet,
// so Hakopod does not know whether its VM was reclaimed too.
func (s *Store) OpenActionsEvictions(ctx context.Context, ids []string) (open []string, unsettled int, err error) {
	err = s.Pool.QueryRow(ctx, `SELECT COALESCE((SELECT array_agg(slot_id) FROM actions_evictions WHERE slot_id=ANY($1) AND state IN ('searching','waiting')),'{}'),
 (SELECT count(*) FROM actions_slots v WHERE id=ANY($1) AND NOT EXISTS(SELECT 1 FROM actions_evictions e WHERE e.slot_id=v.id))`, ids).Scan(&open, &unsettled)
	return open, unsettled, err
}

// ClaimActionsRerun marks a run attempt's lost jobs before GitHub is asked to
// rerun them. A reason says why they must not be; without one, false means a
// request is already on its way.
func (s *Store) ClaimActionsRerun(ctx context.Context, e ActionsEviction, slots []string, retries int64) (claimed bool, reason string, err error) {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return false, "", err
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('actions-rerun:'||$1||'/'||$2::bigint,0))`, e.Repository, e.RunID); err != nil {
		return false, "", err
	}
	var used int64
	if err = tx.QueryRow(ctx, `SELECT count(DISTINCT run_attempt) FROM actions_evictions WHERE application_id=$1 AND service=$2 AND repository=$3 AND run_id=$4 AND state='rerun'`,
		e.ApplicationID, e.Service, e.Repository, e.RunID).Scan(&used); err != nil {
		return false, "", err
	}
	if retries == 0 {
		return false, "automatic reruns are off for this pool", nil
	}
	if used >= retries {
		return false, fmt.Sprintf("this run already used its %d automatic reruns", retries), nil
	}
	result, err := tx.Exec(ctx, `UPDATE actions_evictions SET requested_at=now() WHERE slot_id=ANY($1) AND repository=$2 AND run_id=$3 AND run_attempt=$4 AND state='waiting'
 AND (requested_at IS NULL OR requested_at<now()-interval '2 minutes')`, slots, e.Repository, e.RunID, e.RunAttempt)
	if err != nil {
		return false, "", err
	}
	return result.RowsAffected() > 0, "", tx.Commit(ctx)
}

// FinishActionsRerun records the answer to a claimed rerun. A rerun grants
// each pool one on-demand launch per job it lost. A scale-to-zero pool is checked
// once more, to start the runners its rerun needs.
func (s *Store) FinishActionsRerun(ctx context.Context, e ActionsEviction, accepted bool) error {
	const claimed = ` WHERE repository=$1 AND run_id=$2 AND run_attempt=$3 AND state='waiting' AND requested_at IS NOT NULL`
	if !accepted {
		_, err := s.Pool.Exec(ctx, `UPDATE actions_evictions SET requested_at=NULL`+claimed, e.Repository, e.RunID, e.RunAttempt)
		return err
	}
	_, err := s.Pool.Exec(ctx, `WITH done AS (UPDATE actions_evictions SET state='rerun',rerun_at=now(),rerun_error='',refusals=0,failures=0,
 next_check_at=(SELECT now() FROM actions_pools p WHERE p.application_id=actions_evictions.application_id AND p.service=actions_evictions.service AND COALESCE((p.config->'actions'->>'idle_seconds')::bigint,0)>0)`+claimed+` RETURNING application_id,service),
 lost AS (SELECT application_id,service,count(*) AS jobs FROM done GROUP BY 1,2)
 UPDATE actions_pools p SET on_demand_launches=LEAST(100,p.on_demand_launches+lost.jobs) FROM lost WHERE p.application_id=lost.application_id AND p.service=lost.service`,
		e.Repository, e.RunID, e.RunAttempt)
	return err
}

// actionsRerunRule fires for a job lost to a spot interruption that Hakopod
// could not rerun: one incident per pool and run attempt.
const actionsRerunRule = "actions-job-not-rerun"
const actionsRerunResource = `e.application_id||'/'||e.service||'/'||CASE WHEN e.run_id>0 THEN e.repository||'/'||e.run_id||'/'||e.run_attempt ELSE e.slot_id END`

// RefreshActionsRerunAlarms opens an alarm for every job that was not rerun,
// repeats it so the inbox does not call it unknown, and resolves it once the
// run was rerun, the pool is gone or a week has passed.
func (s *Store) RefreshActionsRerunAlarms(ctx context.Context, emailAvailable bool) error {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var now time.Time
	if err = tx.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&now); err != nil {
		return err
	}
	rows, err := tx.Query(ctx, `SELECT DISTINCT ON (1) `+actionsRerunResource+`,p.project,p.environment,p.application_id,p.service,e.repository,e.run_id,e.rerun_error
 FROM actions_evictions e JOIN actions_pools p USING(application_id,service) WHERE e.alarm_until>$1
 AND NOT EXISTS(SELECT 1 FROM alarm_states st WHERE st.fingerprint=$2||':'||`+actionsRerunResource+` AND st.last_checked_at>$1::timestamptz-interval '1 minute') ORDER BY 1,e.evicted_at LIMIT 100`, now, actionsRerunRule)
	if err != nil {
		return err
	}
	lost, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (AlarmObservation, error) {
		o := AlarmObservation{Rule: actionsRerunRule, ResourceType: "application", Health: "unhealthy", At: now}
		var repository, reason string
		var run int64
		err := r.Scan(&o.ResourceID, &o.Project, &o.Environment, &o.ApplicationID, &o.Service, &repository, &run, &reason)
		// Slack shows only the resource name.
		o.ResourceName, o.Summary = "Lost job on runner pool "+o.Service, "A spot interruption stopped a GitHub Actions job of runner pool "+o.Service+". "+reason
		if run > 0 {
			o.ResourceName = fmt.Sprintf("Lost job in %s run %d", repository, run)
			o.Summary = fmt.Sprintf("A spot interruption stopped a job of %s run %d. %s", repository, run, reason)
		}
		return o, err
	})
	if err != nil {
		return err
	}
	for _, o := range lost {
		if err = applyActionsRerunAlarm(ctx, tx, o, emailAvailable); err != nil {
			return err
		}
	}
	over, err := removedAlarms(ctx, tx, ` AND a.rule=$2 AND NOT EXISTS(SELECT 1 FROM actions_evictions e WHERE e.application_id=a.application_id AND e.service=a.service AND e.alarm_until>$1 AND `+actionsRerunResource+`=a.resource_id)`, []any{now, actionsRerunRule}, " SKIP LOCKED")
	if err != nil {
		return err
	}
	for _, item := range over {
		resource := strings.TrimPrefix(item.fingerprint, actionsRerunRule+":")
		var rerun bool
		if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM actions_evictions e WHERE e.application_id=$1 AND e.state='already_rerun' AND `+actionsRerunResource+`=$2)`, item.ApplicationID, resource).Scan(&rerun); err != nil {
			return err
		}
		if rerun {
			err = applyActionsRerunAlarm(ctx, tx, AlarmObservation{AlarmScope: item.AlarmScope, Rule: actionsRerunRule, ResourceType: "application", ResourceID: resource, Health: "healthy", Summary: "The run was rerun.", At: now}, emailAvailable)
		} else {
			err = resolveRemovedAlarm(ctx, tx, item, "Hakopod no longer watches this run. It did not see a rerun.", now, emailAvailable)
		}
		if err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// The job is already lost, so the alarm does not wait for the scope's hold.
func applyActionsRerunAlarm(ctx context.Context, tx pgx.Tx, o AlarmObservation, emailAvailable bool) error {
	settings, err := effectiveAlarmSettings(ctx, tx, o.AlarmScope)
	if err != nil {
		return err
	}
	settings.HoldSeconds = 0
	if !settings.Enabled && o.Health == "unhealthy" {
		o.Health = "unknown"
	}
	return applyAlarmObservation(ctx, tx, o, settings, emailAvailable)
}
