package cluster

import (
	"context"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/hakopod/hakopod/internal/database"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// The two lock tables belong to the tenant, and these statements run as a
// superuser. The query returns the expected fingerprint only for ordinary
// tables in the public schema with built-in column types and nothing attached
// that could run tenant code when they are read or updated: no view, rule,
// trigger, child table, check constraint, generated column, or function in an
// index or in extended statistics.
const infisicalMigrationSchemaSQL = `SELECT pg_catalog.string_agg(c.relname OPERATOR(pg_catalog.||) ':' OPERATOR(pg_catalog.||) a.attname OPERATOR(pg_catalog.||) ':' OPERATOR(pg_catalog.||) pg_catalog.format_type(a.atttypid,NULL),',' ORDER BY c.relname,a.attnum)
FROM pg_catalog.pg_class c
JOIN pg_catalog.pg_namespace n ON n.oid OPERATOR(pg_catalog.=) c.relnamespace
JOIN pg_catalog.pg_attribute a ON a.attrelid OPERATOR(pg_catalog.=) c.oid AND a.attnum OPERATOR(pg_catalog.>) 0 AND NOT a.attisdropped
WHERE n.nspname OPERATOR(pg_catalog.=) 'public' AND c.relname OPERATOR(pg_catalog.=) ANY (ARRAY['infisical_migrations_lock','infisical_migrations_startup_lock']::pg_catalog.name[])
 AND c.relkind OPERATOR(pg_catalog.=) 'r' AND NOT c.relispartition
 AND NOT EXISTS(SELECT 1 FROM pg_catalog.pg_inherits i WHERE i.inhrelid OPERATOR(pg_catalog.=) c.oid OR i.inhparent OPERATOR(pg_catalog.=) c.oid)
 AND NOT EXISTS(SELECT 1 FROM pg_catalog.pg_rewrite r WHERE r.ev_class OPERATOR(pg_catalog.=) c.oid)
 AND NOT EXISTS(SELECT 1 FROM pg_catalog.pg_trigger t WHERE t.tgrelid OPERATOR(pg_catalog.=) c.oid)
 AND NOT EXISTS(SELECT 1 FROM pg_catalog.pg_constraint k WHERE k.conrelid OPERATOR(pg_catalog.=) c.oid AND k.contype OPERATOR(pg_catalog.=) 'c')
 AND NOT EXISTS(SELECT 1 FROM pg_catalog.pg_attribute g WHERE g.attrelid OPERATOR(pg_catalog.=) c.oid AND g.attgenerated OPERATOR(pg_catalog.<>) '')
 AND NOT EXISTS(SELECT 1 FROM pg_catalog.pg_index x WHERE x.indrelid OPERATOR(pg_catalog.=) c.oid AND (x.indexprs IS NOT NULL OR x.indpred IS NOT NULL))
 AND NOT EXISTS(SELECT 1 FROM pg_catalog.pg_statistic_ext s WHERE s.stxrelid OPERATOR(pg_catalog.=) c.oid AND s.stxexprs IS NOT NULL)`
const infisicalMigrationSchemaFingerprint = "infisical_migrations_lock:index:integer,infisical_migrations_lock:is_locked:integer,infisical_migrations_startup_lock:index:integer,infisical_migrations_startup_lock:is_locked:integer,infisical_migrations_startup_lock:session_id:character varying,infisical_migrations_startup_lock:node:character varying,infisical_migrations_startup_lock:heartbeat_updated_at:timestamp with time zone"

// infisicalMigrationGuardSQL opens a transaction in which both names keep
// meaning the tables that were checked. The row lock stops the public schema
// from being renamed or replaced. A rename that commits while the guard waits
// for that lock leaves no matching row, so nothing is locked and the guard must
// stop: the new public schema could be swapped again after the check. Every change to a table's shape conflicts
// with SHARE UPDATE EXCLUSIVE, which still allows a running application to
// read and write rows. The check runs after both locks are held.
func infisicalMigrationGuardSQL(tableLock string) string {
	return `BEGIN ISOLATION LEVEL READ COMMITTED READ WRITE; SET LOCAL lock_timeout='3s'; SET LOCAL statement_timeout='10s';
DO $guard$ BEGIN
 PERFORM 1 FROM pg_catalog.pg_namespace WHERE nspname OPERATOR(pg_catalog.=) 'public' FOR UPDATE;
 IF NOT FOUND THEN RAISE EXCEPTION 'public schema changed'; END IF;
 LOCK TABLE ONLY public.infisical_migrations_lock, ONLY public.infisical_migrations_startup_lock IN ` + tableLock + ` MODE;
 IF (` + infisicalMigrationSchemaSQL + `) IS DISTINCT FROM '` + infisicalMigrationSchemaFingerprint + `' THEN RAISE EXCEPTION 'migration lock schema changed'; END IF;
END $guard$;
`
}

const infisicalMigrationInspectionSQL = `SELECT
 (SELECT pg_catalog.count(*) FROM ONLY public.infisical_migrations_lock),
 (SELECT pg_catalog.count(*) FROM ONLY public.infisical_migrations_lock WHERE is_locked OPERATOR(pg_catalog.=) 1),
 (SELECT pg_catalog.count(*) FROM ONLY public.infisical_migrations_startup_lock),
 (SELECT pg_catalog.count(*) FROM ONLY public.infisical_migrations_startup_lock WHERE is_locked OPERATOR(pg_catalog.=) 1),
 (SELECT pg_catalog.count(*) FROM ONLY public.infisical_migrations_startup_lock WHERE is_locked OPERATOR(pg_catalog.=) 1 AND heartbeat_updated_at OPERATOR(pg_catalog.>=) (pg_catalog.now() OPERATOR(pg_catalog.-) '15 seconds'::pg_catalog.interval)),
 (SELECT pg_catalog.count(*) FROM pg_catalog.pg_stat_activity WHERE pid OPERATOR(pg_catalog.<>) pg_catalog.pg_backend_pid() AND datname OPERATOR(pg_catalog.=) pg_catalog.current_database() AND state OPERATOR(pg_catalog.<>) 'idle'),
 (SELECT pg_catalog.count(*) FROM pg_catalog.pg_locks l JOIN pg_catalog.pg_class c ON c.oid OPERATOR(pg_catalog.=) l.relation WHERE l.pid OPERATOR(pg_catalog.<>) pg_catalog.pg_backend_pid() AND c.relname OPERATOR(pg_catalog.=) ANY (ARRAY['infisical_migrations_lock','infisical_migrations_startup_lock']::pg_catalog.name[]))`

// The transaction holds both tables exclusively and repeats the evidence, then
// writes the row the way Knex releases its own lock. An UPDATE keeps the
// existing row and does not evaluate the table's column defaults.
var infisicalMigrationRepairSQL = infisicalMigrationGuardSQL("ACCESS EXCLUSIVE") + `DO $repair$ DECLARE e pg_catalog.int8[]; BEGIN
 SELECT ARRAY[v.a,v.b,v.c,v.d,v.e,v.f,v.g] INTO e FROM (` + infisicalMigrationInspectionSQL + `) AS v(a,b,c,d,e,f,g);
 IF e[1] OPERATOR(pg_catalog.<>) 1 OR e[2] OPERATOR(pg_catalog.<>) 1 OR e[5] OPERATOR(pg_catalog.<>) 0 OR e[6] OPERATOR(pg_catalog.<>) 0 OR e[7] OPERATOR(pg_catalog.<>) 0 THEN RAISE EXCEPTION 'migration evidence changed'; END IF;
 UPDATE ONLY public.infisical_migrations_lock SET is_locked=0;
END $repair$;
COMMIT;`

// inspectInfisicalMigrationTables returns the seven bounded counts selected by
// infisicalMigrationInspectionSQL.
func inspectInfisicalMigrationTables(ctx context.Context, run postgresExec, logicalDatabase string) ([]int, error) {
	schema := &databaseBoundedWriter{limit: 4096}
	if err := run(ctx, postgresAdminQuery("postgres", logicalDatabase, infisicalMigrationSchemaSQL), schema); err != nil || strings.TrimSpace(schema.String()) != infisicalMigrationSchemaFingerprint {
		return nil, fmt.Errorf("Infisical migration lock schema does not match the pinned profile")
	}
	out := &databaseBoundedWriter{limit: 4096}
	if err := run(ctx, postgresAdminQuery("postgres", logicalDatabase, infisicalMigrationGuardSQL("SHARE UPDATE EXCLUSIVE")+infisicalMigrationInspectionSQL+";\nCOMMIT;"), out); err != nil {
		return nil, fmt.Errorf("Infisical migration lock tables are busy or do not match the supported profile")
	}
	parts := strings.Split(strings.TrimSpace(out.String()), "|")
	if len(parts) != 7 {
		return nil, fmt.Errorf("Infisical migration lock evidence is incomplete")
	}
	values := make([]int, 7)
	for i, v := range parts {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 || n > 10000 {
			return nil, fmt.Errorf("Infisical migration lock evidence is invalid")
		}
		values[i] = n
	}
	return values, nil
}

func repairInfisicalMigrationTables(ctx context.Context, run postgresExec, logicalDatabase string) error {
	if err := run(ctx, postgresAdminQuery("postgres", logicalDatabase, infisicalMigrationRepairSQL), io.Discard); err != nil {
		return fmt.Errorf("Knex migration lock repair did not complete")
	}
	return nil
}

func (c *Client) InspectInfisicalMigrationLock(ctx context.Context, d database.Resource, applicationID string, applicationRevision int64, service, variable, logicalDatabase, image string) (database.MigrationLockEvidence, error) {
	e := database.MigrationLockEvidence{SchemaVersion: 1, Profile: database.InfisicalKnexPostgresProfile, DatabaseID: d.ID, DatabaseRevision: d.Revision, ApplicationID: applicationID, ApplicationRevision: applicationRevision, Service: service, Variable: variable, LogicalDatabase: logicalDatabase, ApplicationImage: image, KnexLockTable: "infisical_migrations_lock", ObservedAt: time.Now().UTC()}
	if d.Spec.Engine != "postgresql" || d.Status != "ready" || applicationID == "" || applicationRevision < 1 || service == "" || variable == "" || !nativeProvisionIdentifier.MatchString(logicalDatabase) {
		return e, fmt.Errorf("Infisical migration-lock inspection requires a ready PostgreSQL database and exact application revision")
	}
	if len(d.Observation.Members) == 0 {
		return e, fmt.Errorf("PostgreSQL primary observation is unavailable")
	}
	member := d.Observation.Members[0]
	for _, m := range d.Observation.Members {
		if m.Role == "primary" {
			member = m
		}
	}
	values, err := inspectInfisicalMigrationTables(ctx, c.postgresExec(d, member), logicalDatabase)
	if err != nil {
		return e, err
	}
	e.SchemaFingerprint = "infisical-knex-postgresql-v1:lock(index:int,is_locked:int):startup(index:int,is_locked:int,session_id:text,node:text,heartbeat:timestamptz)"
	e.KnexLockRows, e.KnexLockedRows, e.StartupLockRows, e.StartupLockedRows, e.FreshStartupHeartbeats, e.ActiveMigratorSessions = values[0], values[1], values[2], values[3], values[4], values[5]
	e.ActiveMigrationLocks = values[6]
	pods, err := c.kube.CoreV1().Pods(Namespace(applicationID)).List(ctx, metav1.ListOptions{Limit: 101})
	if err != nil || pods.Continue != "" || len(pods.Items) > 100 {
		return e, fmt.Errorf("application runtime state is unavailable")
	}
	for _, pod := range pods.Items {
		if pod.DeletionTimestamp != nil || pod.Status.Phase != "Succeeded" && pod.Status.Phase != "Failed" {
			e.ActiveApplicationPods++
		}
	}
	jobs, err := c.kube.BatchV1().Jobs(Namespace(applicationID)).List(ctx, metav1.ListOptions{Limit: 101})
	if err != nil || jobs.Continue != "" || len(jobs.Items) > 100 {
		return e, fmt.Errorf("application migration job state is unavailable")
	}
	for _, job := range jobs.Items {
		if job.DeletionTimestamp != nil || job.Status.Active > 0 {
			e.ActiveMigrationJobs++
		}
	}
	return e, nil
}

func (c *Client) RepairInfisicalMigrationLock(ctx context.Context, d database.Resource, reviewed database.MigrationLockEvidence, before func() error) (database.MigrationLockEvidence, error) {
	if !reviewed.Repairable() || reviewed.DatabaseID != d.ID || reviewed.DatabaseRevision != d.Revision || time.Since(reviewed.ObservedAt) > database.ReviewLifetime {
		return database.MigrationLockEvidence{}, fmt.Errorf("reviewed migration evidence is not repairable")
	}
	if before != nil {
		if err := before(); err != nil {
			return database.MigrationLockEvidence{}, err
		}
	}
	fresh, err := c.InspectInfisicalMigrationLock(ctx, d, reviewed.ApplicationID, reviewed.ApplicationRevision, reviewed.Service, reviewed.Variable, reviewed.LogicalDatabase, reviewed.ApplicationImage)
	if err != nil {
		return fresh, err
	}
	if !fresh.SameState(reviewed) || !fresh.Repairable() {
		return fresh, fmt.Errorf("migration lock evidence changed; inspect and review again")
	}
	member := d.Observation.Members[0]
	for _, m := range d.Observation.Members {
		if m.Role == "primary" {
			member = m
		}
	}
	if before != nil {
		if err = before(); err != nil {
			return fresh, err
		}
	}
	if err = repairInfisicalMigrationTables(ctx, c.postgresExec(d, member), reviewed.LogicalDatabase); err != nil {
		return fresh, err
	}
	after, err := c.InspectInfisicalMigrationLock(ctx, d, reviewed.ApplicationID, reviewed.ApplicationRevision, reviewed.Service, reviewed.Variable, reviewed.LogicalDatabase, reviewed.ApplicationImage)
	if err != nil {
		return after, err
	}
	if after.KnexLockRows != 1 || after.KnexLockedRows != 0 {
		return after, fmt.Errorf("Knex migration lock repair could not be verified")
	}
	return after, nil
}
