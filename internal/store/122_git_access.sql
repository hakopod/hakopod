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

-- Who approved that a build uses its repository: the identity that saved or
-- installed it with the Git permission. Empty means nobody did.
ALTER TABLE build_configs ADD COLUMN repository_approved_by text NOT NULL DEFAULT '';

-- Before this version a platform migration installed builds through a shared
-- connection of the installation for a planner who is not an administrator, or
-- for a key that does not have an administrator's rights.
-- Those builds need a new installation. The plan's audit event names the key
-- that planned it. A build that was installed by hand afterwards keeps running.
WITH planned AS (
 SELECT item->>'ref' AS build_id,m.created_at
 FROM platform_migrations m
 CROSS JOIN LATERAL jsonb_array_elements(m.steps) step
 CROSS JOIN LATERAL jsonb_array_elements(CASE WHEN jsonb_typeof(step->'items')='array' THEN step->'items' ELSE '[]' END) item
 JOIN audit_events e ON e.action='migration.plan' AND e.resource=m.id
 JOIN api_keys k ON k.id=e.key_id
 JOIN identities i ON i.id=k.identity_id
 WHERE step->>'name'='builds' AND COALESCE(item->>'ref','')<>''
 AND (NOT i.admin OR k.kind='machine' AND NOT ('admin'=ANY(k.permissions) AND k.project='' AND k.environment='' AND k.application=''))
)
UPDATE build_configs b SET installed_revision=0,installed_commit='',updated_at=now()
FROM planned p, git_connections c
WHERE b.id=p.build_id AND c.id=b.connection_id AND c.project='' AND b.installed_revision>0
AND NOT EXISTS (SELECT 1 FROM audit_events e WHERE e.action='build.workflow.install' AND e.resource=b.id AND e.time>=p.created_at);

-- Every other installed build keeps its approval. The audit log usually tells
-- who installed it; 'unknown' marks the rest for an administrator to review.
UPDATE build_configs b SET repository_approved_by=COALESCE(
 (SELECT e.identity_id FROM audit_events e WHERE e.action='build.workflow.install' AND e.resource=b.id ORDER BY e.time DESC,e.id DESC LIMIT 1),
 (SELECT m.identity_id FROM platform_migrations m WHERE m.steps::text LIKE '%'||b.id||'%' ORDER BY m.created_at DESC LIMIT 1),
 'unknown')
WHERE b.installed_revision>0;
