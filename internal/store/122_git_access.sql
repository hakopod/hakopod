-- Repositories that an installation administrator allows a project to use
-- through a connection of the installation. A repository that an application is
-- connected to, or that an approved build uses, needs no row.
CREATE TABLE git_allowed_repositories (
 id text PRIMARY KEY,
 connection_id text NOT NULL REFERENCES git_connections(id) ON DELETE CASCADE,
 repository text NOT NULL CHECK (repository=lower(repository) AND length(repository) BETWEEN 3 AND 300),
 project text NOT NULL REFERENCES projects(name) ON DELETE CASCADE,
 created_by text NOT NULL REFERENCES identities(id),
 created_at timestamptz NOT NULL DEFAULT now(),
 UNIQUE (project,connection_id,repository)
);

-- Who approved that a build or a source uses its repository: the identity that
-- saved or installed it with the Git permission. Empty means nobody did, so the
-- project needs another reason to use the repository. Sources from before this
-- version keep their approval.
ALTER TABLE build_configs ADD COLUMN repository_approved_by text NOT NULL DEFAULT '';
ALTER TABLE application_sources ADD COLUMN repository_approved_by text NOT NULL DEFAULT 'unknown';
ALTER TABLE application_sources ALTER COLUMN repository_approved_by SET DEFAULT '';

-- When this migration ended an installation, and the last push that a build did
-- not process because its configuration is not installed.
ALTER TABLE build_configs ADD COLUMN approval_ended_at timestamptz;
ALTER TABLE build_configs ADD COLUMN ignored_push_at timestamptz;
ALTER TABLE build_configs ADD COLUMN ignored_push_commit text NOT NULL DEFAULT '';

-- Before this version a platform migration installed builds through a shared
-- connection of the installation for a planner who is not an administrator, or
-- for a key that does not have an administrator's rights. Those builds need a new
-- installation, unless one was made by hand afterwards. The plan's audit event
-- names the key that planned it.
-- Every other installed build keeps its approval. The audit log usually tells
-- who installed it; 'unknown' marks the rest for an administrator to review.
--
-- The audit log has no limit and no index for this, so it is read once. That
-- took 0.3 s for 2,000,000 rows. The longer timeout is for a log that is many
-- times larger on a slow disk: the server cannot start without this migration.
SET LOCAL statement_timeout='60s';
WITH events AS MATERIALIZED (
 SELECT DISTINCT ON (action,resource) action,resource,identity_id,key_id,time
 FROM audit_events WHERE action IN ('build.workflow.install','migration.plan')
 ORDER BY action,resource,time DESC,id DESC
), migrated AS MATERIALIZED (
 SELECT item->>'ref' AS build_id,
  (array_agg(m.identity_id ORDER BY m.created_at DESC))[1] AS identity_id,
  max(m.created_at) FILTER (WHERE NOT i.admin OR k.kind='machine' AND NOT ('admin'=ANY(k.permissions) AND k.project='' AND k.environment='' AND k.application='')) AS unapproved_at
 FROM platform_migrations m
 CROSS JOIN LATERAL jsonb_array_elements(m.steps) step
 CROSS JOIN LATERAL jsonb_array_elements(CASE WHEN jsonb_typeof(step->'items')='array' THEN step->'items' ELSE '[]' END) item
 LEFT JOIN events e ON e.action='migration.plan' AND e.resource=m.id
 LEFT JOIN api_keys k ON k.id=e.key_id
 LEFT JOIN identities i ON i.id=k.identity_id
 WHERE step->>'name'='builds' AND COALESCE(item->>'ref','')<>''
 GROUP BY item->>'ref'
), installed AS (
 SELECT b.id,COALESCE(e.identity_id,m.identity_id,'unknown') AS approver,
  c.project='' AND m.unapproved_at IS NOT NULL AND (e.time IS NULL OR e.time<m.unapproved_at) AS ended
 FROM build_configs b JOIN git_connections c ON c.id=b.connection_id
 LEFT JOIN events e ON e.action='build.workflow.install' AND e.resource=b.id
 LEFT JOIN migrated m ON m.build_id=b.id
 WHERE b.installed_revision>0
)
UPDATE build_configs b SET
 repository_approved_by=CASE WHEN s.ended THEN '' ELSE s.approver END,
 approval_ended_at=CASE WHEN s.ended THEN now() END,
 installed_revision=CASE WHEN s.ended THEN 0 ELSE b.installed_revision END,
 installed_commit=CASE WHEN s.ended THEN '' ELSE b.installed_commit END,
 updated_at=CASE WHEN s.ended THEN now() ELSE b.updated_at END
FROM installed s WHERE b.id=s.id;
SET LOCAL statement_timeout TO DEFAULT;
