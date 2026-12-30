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
	Target        string     `json:"-"` // actions.Target.Name of its runner
}

// GitHubTarget is where the lost runner was registered, even if the pool has
// moved to another repository since.
func (e ActionsEviction) GitHubTarget() actions.Target {
	if strings.Contains(e.Target, "/") {
		return actions.Target{Repository: e.Target}
	}
	return actions.Target{Organization: e.Target}
}

const actionsEvictionColumns = `slot_id,application_id,service,capacity,instance_id,instance_type,evicted_at,repository,run_id,run_attempt,state,rerun_at,rerun_error,runner_id,slot_created_at,job_seen,job_id,requested_at,refusals,failures,target`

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
	target := ""
	if slot.Config.Actions != nil {
		target = slot.Config.Actions.Target().Name()
	}
	_, err := s.Pool.Exec(ctx, `WITH expired AS (DELETE FROM actions_evictions WHERE evicted_at<now()-interval '30 days'),
 seen AS (SELECT COALESCE((SELECT job_seen FROM actions_slots WHERE id=$1),false) AS job)
 INSERT INTO actions_evictions(slot_id,application_id,service,capacity,instance_id,instance_type,runner_id,slot_created_at,target,job_seen,next_check_at)
 SELECT $1,$2,$3,$4,$5,$6,$7,$8,$9,job,now()+CASE WHEN job THEN interval '1 minute' ELSE interval '3 minutes' END FROM seen ON CONFLICT(slot_id) DO NOTHING`,
		slot.ID, slot.ApplicationID, slot.Service, capacity, instanceID, instanceType, slot.RunnerID, slot.CreatedAt, target)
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

// SearchingActionsEvictions lists a pool's interruptions whose job is unknown,
// for runners of one repository or organization.
func (s *Store) SearchingActionsEvictions(ctx context.Context, application, service, target string) ([]ActionsEviction, error) {
	return s.actionsEvictions(ctx, `application_id=$1 AND service=$2 AND target=$3 AND state='searching' ORDER BY evicted_at,slot_id LIMIT 200`, application, service, target)
}

// DueActionsReruns lists interruptions with something left to check.
func (s *Store) DueActionsReruns(ctx context.Context) ([]ActionsEviction, error) {
	return s.actionsEvictions(ctx, `next_check_at<=now() ORDER BY next_check_at,slot_id LIMIT 100`)
}

// An interruption whose job is unknown. GitHub can name it after the search has
// ended, but interruptions from before migration 118 have no target and stay
// closed.
const actionsJobUnknown = ` target<>'' AND run_id=0 AND (state='searching' OR state IN ('no_job','unchecked','failed') AND evicted_at>now()-interval '24 hours')`

// RecordActionsEvictedJob attaches the job that ran on an evicted runner. The
// delivering connection's scope bounds which pools it can reach, and the
// repository must belong to the runner's own GitHub target.
func (s *Store) RecordActionsEvictedJob(ctx context.Context, slot, repository string, runID, attempt, jobID, runnerID int64, project, environment string) error {
	var e ActionsEviction
	err := s.Pool.QueryRow(ctx, `SELECT e.target FROM actions_evictions e JOIN actions_pools p USING(application_id,service)
 WHERE e.slot_id=$1 AND`+actionsJobUnknown+` AND ($2='' OR (p.project=$2 AND p.environment=$3)) AND ($4=0 OR e.runner_id IN (0,$4))`, slot, project, environment, runnerID).Scan(&e.Target)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	o := actions.Observation{Repository: repository, RunID: runID, Attempt: attempt}
	if !o.Valid(e.GitHubTarget()) {
		return nil
	}
	_, err = s.Pool.Exec(ctx, `UPDATE actions_evictions SET repository=$2,run_id=$3,run_attempt=$4,job_id=$5,state='waiting',rerun_error='',rerun_at=NULL,alarm_until=NULL,refusals=0,failures=0,next_check_at=now() WHERE slot_id=$1 AND`+actionsJobUnknown, slot, repository, runID, attempt, jobID)
	return err
}

// ActionsRerunSearch is a pool's walk through GitHub's workflow runs. It
// covers interruptions recorded before Started.
type ActionsRerunSearch struct {
	Target       string    `json:"target"`
	Started      time.Time `json:"started"`
	Since        time.Time `json:"since"`
	Repositories []string  `json:"repositories"` // the first is being read
	Page         int       `json:"page"`         // its next page of runs; 0 after the last
	Runs         []int64   `json:"runs"`         // its runs whose jobs are still to be read
	JobPage      int       `json:"job_page"`     // pages already read of the first run's jobs
	Truncated    bool      `json:"truncated"`
	Refused      int       `json:"refused"`   // HTTP status of a repository GitHub would not show
	Forbidden    int       `json:"forbidden"` // its answers 403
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
const actionsRerunGroup = ` WHERE application_id=$1 AND service=$2 AND repository=$3 AND run_id=$4 AND run_attempt=$5 AND state=$6 AND target=$7`

func (e ActionsEviction) group(args ...any) []any {
	return append([]any{e.ApplicationID, e.Service, e.Repository, e.RunID, e.RunAttempt, e.State, e.Target}, args...)
}

// StepActionsRerun moves an interruption's group, or only the named slots of
// it, to a state. It does nothing once the group has moved on.
func (s *Store) StepActionsRerun(ctx context.Context, e ActionsEviction, step ActionsRerunStep, slots ...string) error {
	if len(step.Error) > 512 {
		step.Error = step.Error[:512]
	}
	_, err := s.Pool.Exec(ctx, `UPDATE actions_evictions SET state=$8,rerun_error=$9,refusals=0,failures=0,
 next_check_at=CASE WHEN $10::bigint>0 THEN now()+make_interval(secs=>$10::bigint) END,
 alarm_until=CASE WHEN $11 THEN COALESCE(alarm_until,now()+interval '7 days') END,
 rerun_at=CASE WHEN $8 IN ('rerun','failed') THEN COALESCE(rerun_at,now()) ELSE rerun_at END`+actionsRerunGroup+` AND ($12::text[] IS NULL OR slot_id=ANY($12))`,
		e.group(step.State, step.Error, int64(step.Next.Seconds()), step.Alarm, slots)...)
	return err
}

// RetryActionsRerun keeps the state and checks again later, after an answer
// that was a refusal or a failure to answer.
func (s *Store) RetryActionsRerun(ctx context.Context, e ActionsEviction, next time.Time, refused, failed bool) error {
	_, err := s.Pool.Exec(ctx, `UPDATE actions_evictions SET next_check_at=$8,refusals=refusals+$9::boolean::int,failures=failures+$10::boolean::int`+actionsRerunGroup, e.group(next, refused, failed)...)
	return err
}

// ActionsRunner is what Hakopod knows about the runner of one job of a run.
// Its state is that of its interruption, or empty while its slot still exists
// without one: its VM may have been reclaimed too. Attached says that the
// interruption belongs to a job of this run attempt.
type ActionsRunner struct {
	SlotID, ApplicationID, Service, State, Target string
	Attached                                      bool
}

// Lost reports a job that still needs a rerun.
func (r ActionsRunner) Lost() bool { return r.Attached && r.State == "waiting" }

// ActionsRunners finds the runners with the given slots, and those whose lost
// job is already attached to the same run attempt.
func (s *Store) ActionsRunners(ctx context.Context, e ActionsEviction, slots []string) ([]ActionsRunner, error) {
	rows, err := s.Pool.Query(ctx, `SELECT slot_id,application_id,service,state,target,repository=$2 AND run_id=$3 AND run_attempt=$4 FROM actions_evictions WHERE slot_id=ANY($1) OR (repository=$2 AND run_id=$3 AND run_attempt=$4 AND state='waiting')
 UNION ALL SELECT id,application_id,service,'','',false FROM actions_slots v WHERE id=ANY($1) AND NOT EXISTS(SELECT 1 FROM actions_evictions x WHERE x.slot_id=v.id)`, slots, e.Repository, e.RunID, e.RunAttempt)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[ActionsRunner])
}

// ActionsRerunPool is a pool that can take a run's jobs. Refusal says why
// Hakopod must not repeat its jobs, if so.
type ActionsRerunPool struct {
	ApplicationID, Service string
	Config                 spec.Service
	Refusal                string
}

// ActionsRerunPools lists every pool that serves the run's repository or lost
// one of its jobs. Runner pods have no spot_retries, so theirs are never
// repeated. A pool of another project counts once GitHub accepted a runner from
// it there: naming the repository in its settings proves nothing.
func (s *Store) ActionsRerunPools(ctx context.Context, e ActionsEviction) ([]ActionsRerunPool, error) {
	owner, _, _ := strings.Cut(e.Repository, "/")
	rows, err := s.Pool.Query(ctx, `SELECT p.application_id,p.service,p.config,
 (SELECT count(DISTINCT run_attempt) FROM actions_evictions e WHERE e.application_id=p.application_id AND e.service=p.service AND e.repository=$1 AND e.run_id=$2 AND e.state='rerun')
 FROM actions_pools p WHERE COALESCE(p.config->'actions'->>'provider','') IN ('','github')
 AND ((lower(p.config->'actions'->>'repository')=lower($1) OR lower(p.config->'actions'->>'organization')=lower($3))
 AND (p.project=(SELECT project FROM actions_pools WHERE application_id=$4 AND service=$5) OR lower(p.accepted_target) IN (lower($1),lower($3)))
 OR EXISTS(SELECT 1 FROM actions_evictions e WHERE e.application_id=p.application_id AND e.service=p.service AND e.repository=$1 AND e.run_id=$2))`, e.Repository, e.RunID, owner, e.ApplicationID, e.Service)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (ActionsRerunPool, error) {
		var p ActionsRerunPool
		var used, retries int64
		err := r.Scan(&p.ApplicationID, &p.Service, &p.Config, &used)
		if p.Config.Actions != nil {
			retries = p.Config.Actions.EffectiveSpotRetries()
		}
		switch {
		case retries == 0:
			p.Refusal = "automatic reruns are off for this pool"
		case used >= retries:
			p.Refusal = fmt.Sprintf("this run already used its %d automatic reruns", retries)
		}
		return p, err
	})
}

// ActionsOwnReruns returns the attempts of an interruption's run, from its own
// on, that Hakopod reran, and whether that repeated every failed job.
func (s *Store) ActionsOwnReruns(ctx context.Context, e ActionsEviction) (map[int64]bool, error) {
	rows, err := s.Pool.Query(ctx, `SELECT run_attempt,bool_or(rerun_scope='all') FROM actions_evictions WHERE repository=$1 AND run_id=$2 AND run_attempt>=$3 AND state='rerun' GROUP BY 1`, e.Repository, e.RunID, e.RunAttempt)
	if err != nil {
		return nil, err
	}
	own := map[int64]bool{}
	var attempt int64
	var all bool
	_, err = pgx.ForEachRow(rows, []any{&attempt, &all}, func() error { own[attempt] = all; return nil })
	return own, err
}

// ClaimActionsRerun marks lost jobs of a run attempt before GitHub is asked to
// rerun them, and what the request repeats. A run attempt has one request at a
// time, whichever pool made it: false means that its answer is still open. A
// request that did not start an attempt within two minutes never arrived. The
// caller holds the rerun worker's lock.
func (s *Store) ClaimActionsRerun(ctx context.Context, e ActionsEviction, slots []string, scope string) (bool, error) {
	result, err := s.Pool.Exec(ctx, `UPDATE actions_evictions SET requested_at=CASE WHEN slot_id=ANY($1) THEN now() END,rerun_scope=CASE WHEN slot_id=ANY($1) THEN $5 ELSE '' END
 WHERE repository=$2 AND run_id=$3 AND run_attempt=$4 AND state='waiting' AND (slot_id=ANY($1) OR requested_at IS NOT NULL)
 AND (requested_at IS NULL OR requested_at<now()-interval '2 minutes')
 AND NOT EXISTS(SELECT 1 FROM actions_evictions x WHERE x.repository=$2 AND x.run_id=$3 AND x.run_attempt=$4 AND x.state='waiting' AND x.requested_at>=now()-interval '2 minutes')`, slots, e.Repository, e.RunID, e.RunAttempt, scope)
	return result.RowsAffected() > 0, err
}

const actionsRerunPart = "The lost job was rerun, but GitHub had cancelled other jobs that Hakopod did not repeat. Rerun them in GitHub."

// FinishActionsRerun records the answer to a claimed rerun. A rerun grants
// each pool one on-demand launch per job it lost. A scale-to-zero pool is checked
// once more, to start the runners its rerun needs. If cancelled jobs were left
// out, the run stays red and an alarm says so.
func (s *Store) FinishActionsRerun(ctx context.Context, e ActionsEviction, accepted bool) error {
	const claimed = ` WHERE repository=$1 AND run_id=$2 AND run_attempt=$3 AND state='waiting' AND requested_at IS NOT NULL`
	if !accepted {
		_, err := s.Pool.Exec(ctx, `UPDATE actions_evictions SET requested_at=NULL,rerun_scope=''`+claimed, e.Repository, e.RunID, e.RunAttempt)
		return err
	}
	_, err := s.Pool.Exec(ctx, `WITH done AS (UPDATE actions_evictions SET state='rerun',rerun_at=now(),refusals=0,failures=0,
 rerun_error=CASE WHEN rerun_scope='part' THEN $4 ELSE '' END,alarm_until=CASE WHEN rerun_scope='part' THEN now()+interval '7 days' END,
 next_check_at=(SELECT now() FROM actions_pools p WHERE p.application_id=actions_evictions.application_id AND p.service=actions_evictions.service AND (rerun_scope='part' OR COALESCE((p.config->'actions'->>'idle_seconds')::bigint,0)>0))`+claimed+` RETURNING application_id,service),
 lost AS (SELECT application_id,service,count(*) AS jobs FROM done GROUP BY 1,2)
 UPDATE actions_pools p SET on_demand_launches=LEAST(100,p.on_demand_launches+lost.jobs) FROM lost WHERE p.application_id=lost.application_id AND p.service=lost.service`,
		e.Repository, e.RunID, e.RunAttempt, actionsRerunPart)
	return err
}

// actionsRerunRule fires for a job lost to a spot interruption that Hakopod
// could not rerun, or whose run needs more than that: one incident per pool and
// run attempt.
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
 AND NOT EXISTS(SELECT 1 FROM alarm_states st WHERE st.fingerprint=$2||':'||`+actionsRerunResource+` AND st.last_checked_at>$1::timestamptz-interval '1 minute') ORDER BY 1,e.state='rerun',e.evicted_at LIMIT 100`, now, actionsRerunRule)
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
		if err = tx.QueryRow(ctx, `SELECT COALESCE(bool_or(e.state IN ('rerun','already_rerun')) AND bool_and(e.alarm_until IS NULL AND e.state<>'failed' AND (e.state<>'rerun' OR e.rerun_error='')),false)
 FROM actions_evictions e WHERE e.application_id=$1 AND `+actionsRerunResource+`=$2`, item.ApplicationID, resource).Scan(&rerun); err != nil {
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
