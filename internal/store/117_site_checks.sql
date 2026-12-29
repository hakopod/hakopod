-- Site checks look at an address from the control plane, or wait for a job to
-- call in. One row holds the current state; history is bounded per day and per outage.
CREATE TABLE site_checks (
 id text PRIMARY KEY, project text NOT NULL, environment text NOT NULL, name text NOT NULL,
 kind text NOT NULL CHECK(kind IN ('http','job')),
 enabled boolean NOT NULL DEFAULT true,
 -- http: the address and the answer that counts as working. 0 means any 200-399.
 url text NOT NULL DEFAULT '', expected_status integer NOT NULL DEFAULT 0 CHECK(expected_status=0 OR expected_status BETWEEN 100 AND 599),
 interval_seconds integer NOT NULL DEFAULT 60 CHECK(interval_seconds BETWEEN 60 AND 3600),
 failures_to_alarm integer NOT NULL DEFAULT 3 CHECK(failures_to_alarm BETWEEN 1 AND 10),
 -- job: how often it calls and how late it may be. Only a hash of its secret address is kept.
 period_seconds integer NOT NULL DEFAULT 86400 CHECK(period_seconds BETWEEN 300 AND 2678400),
 grace_seconds integer NOT NULL DEFAULT 3600 CHECK(grace_seconds BETWEEN 60 AND 86400),
 token_hash text UNIQUE,
 revision bigint NOT NULL DEFAULT 1 CHECK(revision>0),
 status text NOT NULL DEFAULT 'pending' CHECK(status IN ('pending','up','down')),
 consecutive_failures integer NOT NULL DEFAULT 0, first_failure_at timestamptz,
 -- http: where the time not yet counted as up or down starts. The last look, or a later edit of the interval.
 watched_from timestamptz,
 last_checked_at timestamptz, last_ok_at timestamptz, last_status_code integer NOT NULL DEFAULT 0,
 last_latency_ms integer NOT NULL DEFAULT 0, last_error text NOT NULL DEFAULT '', certificate_expires_at timestamptz,
 -- http: the next look. job: the moment a missing call counts as a failure; NULL before the first call.
 next_check_at timestamptz, lease text NOT NULL DEFAULT '', lease_until timestamptz,
 created_by text NOT NULL REFERENCES identities(id),
 created_at timestamptz NOT NULL DEFAULT now(), updated_at timestamptz NOT NULL DEFAULT now(),
 UNIQUE(project,environment,name),
 FOREIGN KEY(project,environment) REFERENCES environments(project,name) ON DELETE CASCADE,
 CHECK((kind='http')=(url<>'')), CHECK((kind='job')=(token_hash IS NOT NULL))
);
CREATE INDEX site_checks_due ON site_checks(next_check_at) WHERE enabled;
CREATE TABLE site_check_days (
 check_id text NOT NULL REFERENCES site_checks(id) ON DELETE CASCADE, day date NOT NULL,
 successes integer NOT NULL DEFAULT 0, failures integer NOT NULL DEFAULT 0, latency_total_ms bigint NOT NULL DEFAULT 0,
 -- http: watched time by the state it was in. A failing site is looked at more often, so counts alone would mislead.
 up_seconds bigint NOT NULL DEFAULT 0, down_seconds bigint NOT NULL DEFAULT 0,
 PRIMARY KEY(check_id,day)
);
CREATE TABLE site_check_outages (
 id bigserial PRIMARY KEY, check_id text NOT NULL REFERENCES site_checks(id) ON DELETE CASCADE,
 started_at timestamptz NOT NULL, ended_at timestamptz, reason text NOT NULL
);
CREATE INDEX site_check_outages_check ON site_check_outages(check_id,started_at DESC);
CREATE UNIQUE INDEX site_check_outages_open ON site_check_outages(check_id) WHERE ended_at IS NULL;
-- When the monitor itself was off, jobs get that time back before they count as late.
CREATE TABLE site_check_monitor (id boolean PRIMARY KEY DEFAULT true CHECK(id), last_run_at timestamptz NOT NULL DEFAULT now(),
 -- Signs check-in addresses, so made-up ones are refused without a look at site_checks.
 check_in_key bytea NOT NULL DEFAULT decode(replace(gen_random_uuid()::text||gen_random_uuid()::text,'-',''),'hex'));
INSERT INTO site_check_monitor(id) VALUES(true);

CREATE TABLE status_pages (
 id text PRIMARY KEY, project text NOT NULL, environment text NOT NULL,
 slug text NOT NULL UNIQUE, title text NOT NULL, message text NOT NULL DEFAULT '',
 published boolean NOT NULL DEFAULT false, revision bigint NOT NULL DEFAULT 1 CHECK(revision>0),
 created_by text NOT NULL REFERENCES identities(id),
 created_at timestamptz NOT NULL DEFAULT now(), updated_at timestamptz NOT NULL DEFAULT now(),
 FOREIGN KEY(project,environment) REFERENCES environments(project,name) ON DELETE CASCADE
);
CREATE INDEX status_pages_scope ON status_pages(project,environment);
CREATE TABLE status_page_checks (
 page_id text NOT NULL REFERENCES status_pages(id) ON DELETE CASCADE,
 check_id text NOT NULL REFERENCES site_checks(id) ON DELETE CASCADE,
 label text NOT NULL, position integer NOT NULL, PRIMARY KEY(page_id,check_id)
);
CREATE INDEX status_page_checks_check ON status_page_checks(check_id);

ALTER TABLE alarm_incidents DROP CONSTRAINT alarm_incidents_resource_type_check;
ALTER TABLE alarm_incidents ADD CONSTRAINT alarm_incidents_resource_type_check CHECK(resource_type IN ('application','service','node','check'));
INSERT INTO schema_migrations(version) VALUES(117);
