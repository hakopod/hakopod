-- A job lost to a spot interruption is found through the GitHub API when no
-- workflow_job delivery names it, and its rerun waits for the run to end.
-- job_seen: the slot's runner was seen running a job.
ALTER TABLE actions_slots ADD COLUMN job_seen boolean NOT NULL DEFAULT false;
UPDATE actions_slots SET job_seen=true WHERE phase='busy';
-- A queued job that Hakopod learned from its own rerun, not from a delivery.
ALTER TABLE actions_demand ADD COLUMN rerun boolean NOT NULL DEFAULT false;
-- One search per pool looks for all its lost jobs; it continues where the
-- last pass stopped.
ALTER TABLE actions_pools ADD COLUMN rerun_search jsonb;
-- The repository or organization where GitHub last accepted a runner of the
-- pool. A pool's settings alone do not prove that it may serve them.
ALTER TABLE actions_pools ADD COLUMN accepted_target text NOT NULL DEFAULT '';
UPDATE actions_pools p SET accepted_target=COALESCE(NULLIF(r.settings->>'repository',''),r.settings->>'organization','')
 FROM (SELECT DISTINCT ON (application_id,service) * FROM (
  SELECT application_id,service,config->'actions' AS settings,created_at FROM actions_slots WHERE runner_id>0
  UNION ALL SELECT application_id,service,provider_config,created_at FROM actions_jobs WHERE runner_id>0) accepted ORDER BY application_id,service,created_at DESC) r
 WHERE p.application_id=r.application_id AND p.service=r.service;
ALTER TABLE actions_evictions
 -- searching: which job was lost? waiting: for its run to end, then the rerun.
 -- The others are outcomes; unchecked means Hakopod could not tell.
 ADD COLUMN state text NOT NULL DEFAULT 'unchecked' CHECK(state IN ('searching','waiting','rerun','already_rerun','no_job','finished','cancelled','superseded','failed','unchecked')),
 -- The slot is deleted during cleanup, so the search keeps what it needs here.
 -- target is the repository or organization its runner was registered to.
 ADD COLUMN target text NOT NULL DEFAULT '',
 ADD COLUMN runner_id bigint NOT NULL DEFAULT 0,
 ADD COLUMN slot_created_at timestamptz NOT NULL DEFAULT now(),
 ADD COLUMN job_seen boolean NOT NULL DEFAULT false,
 ADD COLUMN job_id bigint NOT NULL DEFAULT 0,
 -- Set before GitHub is asked, so a restart checks the run before asking again.
 ADD COLUMN requested_at timestamptz,
 -- What that request repeats. all: every failed job of the run. job: the lost
 -- job alone. part: the same, while GitHub had cancelled others.
 ADD COLUMN rerun_scope text NOT NULL DEFAULT '' CHECK(rerun_scope IN ('','all','job','part')),
 ADD COLUMN refusals integer NOT NULL DEFAULT 0,
 ADD COLUMN failures integer NOT NULL DEFAULT 0,
 -- NULL: nothing left to check.
 ADD COLUMN next_check_at timestamptz,
 ADD COLUMN alarm_until timestamptz;
-- Interruptions from before this version keep their outcome and are never
-- looked at again: no late reruns and no alarms for old runs.
UPDATE actions_evictions SET state=CASE
 WHEN rerun_at IS NULL THEN 'unchecked'
 WHEN rerun_error='' OR rerun_error LIKE 'Covered by the rerun%' THEN 'rerun'
 ELSE 'failed' END,
 rerun_scope=CASE WHEN rerun_at IS NOT NULL THEN 'all' ELSE '' END;
ALTER TABLE actions_evictions ALTER COLUMN state SET DEFAULT 'searching', ALTER COLUMN next_check_at SET DEFAULT now()+interval '1 minute';
DROP INDEX actions_evictions_pending;
CREATE INDEX actions_evictions_due ON actions_evictions(next_check_at) WHERE next_check_at IS NOT NULL;
CREATE INDEX actions_evictions_alarm ON actions_evictions(alarm_until) WHERE alarm_until IS NOT NULL;
INSERT INTO schema_migrations(version) VALUES(118);
