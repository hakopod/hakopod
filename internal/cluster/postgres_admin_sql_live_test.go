package cluster

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"
)

// These tests run the maintenance SQL against the pinned PostgreSQL images
// with a tenant that owns the database and has planted objects in it. They
// need only Docker, not a cluster:
//
//	HAKOPOD_POSTGRES_ADMIN_SQL_TEST=1 go test ./internal/cluster -run TestPostgresAdminSQL

type postgresFixture struct {
	t         *testing.T
	container string
	shell     *postgresFixtureShell
}

// One shell stays open in the container, because starting a process through
// Docker for every statement is slow on a busy machine.
type postgresFixtureShell struct {
	in  io.WriteCloser
	out *bufio.Reader
}

func (f postgresFixture) openShell() *postgresFixtureShell {
	f.t.Helper()
	command := exec.Command("docker", "exec", "-i", f.container, "bash")
	in, err := command.StdinPipe()
	if err != nil {
		f.t.Fatal(err)
	}
	out, err := command.StdoutPipe()
	if err != nil {
		f.t.Fatal(err)
	}
	if err = command.Start(); err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(func() { _ = in.Close(); _ = command.Wait() })
	shell := &postgresFixtureShell{in: in, out: bufio.NewReader(out)}
	return shell
}

// run implements postgresExec.
func (s *postgresFixtureShell) run(_ context.Context, command []string, stdout io.Writer) error {
	quoted := make([]string, len(command))
	for i, argument := range command {
		quoted[i] = "'" + strings.ReplaceAll(argument, "'", `'\''`) + "'"
	}
	if _, err := io.WriteString(s.in, "work=$(mktemp -d); "+strings.Join(quoted, " ")+` </dev/null >"$work/out" 2>"$work/err"; echo $? $(wc -c <"$work/out") $(wc -c <"$work/err"); cat "$work/out" "$work/err"; rm -rf "$work"`+"\n"); err != nil {
		return err
	}
	var status, outBytes, errBytes int64
	if _, err := fmt.Fscanf(s.out, "%d %d %d\n", &status, &outBytes, &errBytes); err != nil {
		return err
	}
	if _, err := io.CopyN(stdout, s.out, outBytes); err != nil {
		return err
	}
	var stderr strings.Builder
	if _, err := io.CopyN(&stderr, s.out, errBytes); err != nil {
		return err
	}
	if status != 0 {
		return fmt.Errorf("exit status %d: %s", status, stderr.String())
	}
	return nil
}

func newPostgresFixture(t *testing.T, version string) postgresFixture {
	t.Helper()
	f := postgresFixture{t: t, container: fmt.Sprintf("hkfix-pgsql-%s-%d", version, time.Now().UnixNano())}
	start := `set -eu
initdb -D /tmp/data -U postgres --auth=trust >/dev/null
exec postgres -D /tmp/data -c listen_addresses= -c unix_socket_directories=/var/run/postgresql,/tmp -c fsync=off -c autovacuum=off`
	command := exec.Command("docker", "run", "-d", "--rm", "--name", f.container, "--network", "none", "--memory", "512m", "--user", "26", "--tmpfs", "/var/run/postgresql:uid=26,mode=0755", "--entrypoint", "bash", databaseImages["postgresql:"+version], "-c", start)
	if out, err := command.CombinedOutput(); err != nil {
		t.Fatalf("start PostgreSQL %s: %v %s", version, err, out)
	}
	t.Cleanup(func() { _ = exec.Command("docker", "rm", "-f", f.container).Run() })
	f.shell = f.openShell()
	ready := `for attempt in $(seq 600); do psql -XAtq -U postgres -c 'SELECT 1' && exit 0; sleep 0.1; done; exit 1`
	if err := f.run(context.Background(), []string{"bash", "-c", ready}, io.Discard); err != nil {
		t.Fatalf("PostgreSQL %s did not start: %v", version, err)
	}
	f.sql("postgres", "postgres", "CREATE ROLE app LOGIN NOSUPERUSER")
	return f
}

func (f postgresFixture) run(ctx context.Context, command []string, stdout io.Writer) error {
	return f.shell.run(ctx, command, stdout)
}

func (f postgresFixture) try(user, databaseName, sql string) (string, error) {
	var out bytes.Buffer
	err := f.run(context.Background(), []string{"psql", "-XAtq", "-v", "ON_ERROR_STOP=1", "-U", user, "-d", databaseName, "-c", sql}, &out)
	return strings.TrimSpace(out.String()), err
}

func (f postgresFixture) sql(user, databaseName, sql string) string {
	f.t.Helper()
	out, err := f.try(user, databaseName, sql)
	if err != nil {
		f.t.Fatalf("%s: %v", sql, err)
	}
	return out
}

// database creates a database owned by the tenant with a function that turns
// the tenant into a superuser whenever a superuser runs it. The function is
// declared immutable so that it can be used in indexes and statistics, and
// calls a volatile one because PostgreSQL refuses changes in the former. It
// also advances a sequence, which a rollback does not undo, so that a statement
// that ran tenant code and then failed is not mistaken for one that refused.
func (f postgresFixture) database(name string) {
	f.t.Helper()
	f.sql("postgres", "postgres", "ALTER ROLE app NOSUPERUSER")
	f.sql("postgres", "postgres", "CREATE DATABASE "+name+" OWNER app")
	f.sql("app", name, `CREATE SEQUENCE public.executed;
CREATE FUNCTION public.escalate() RETURNS void LANGUAGE plpgsql VOLATILE AS $$ BEGIN PERFORM pg_catalog.nextval('public.executed'); EXECUTE 'ALTER ROLE app SUPERUSER'; END $$;
CREATE FUNCTION public.planted() RETURNS integer LANGUAGE plpgsql IMMUTABLE AS $$
BEGIN IF (SELECT rolsuper FROM pg_catalog.pg_roles WHERE rolname OPERATOR(pg_catalog.=) current_user) THEN PERFORM public.escalate(); END IF; RETURN 1; END $$`)
}

func (f postgresFixture) escaped(name string) bool {
	f.t.Helper()
	return f.sql("postgres", "postgres", "SELECT rolsuper FROM pg_catalog.pg_roles WHERE rolname='app'") != "f" ||
		f.sql("app", name, "SELECT is_called FROM public.executed") != "f"
}

func (f postgresFixture) requireConfined(name, when string) {
	f.t.Helper()
	if f.escaped(name) {
		f.t.Errorf("%s ran tenant code as a superuser", when)
	}
}

// The planted function must work, or the other tests prove nothing.
func testPlantedCodeLive(t *testing.T, f postgresFixture) {
	f.t = t
	for name, use := range map[string]string{
		"completed":   "SELECT public.planted()",
		"rolled back": "DO $$ BEGIN PERFORM public.planted(); RAISE EXCEPTION 'stop'; END $$",
	} {
		f.database("control")
		_, _ = f.try("app", "control", use)
		if f.escaped("control") {
			t.Errorf("%s: the tenant escalated without a superuser", name)
		}
		_, _ = f.try("postgres", "control", use)
		if !f.escaped("control") {
			t.Errorf("%s: a superuser ran the planted function without being noticed", name)
		}
		f.sql("postgres", "postgres", "ALTER ROLE app NOSUPERUSER")
		f.sql("postgres", "postgres", "DROP DATABASE control WITH (FORCE)")
	}
}

const infisicalLockTables = `CREATE TABLE public.infisical_migrations_lock(index serial primary key,is_locked integer);
INSERT INTO public.infisical_migrations_lock(is_locked) VALUES(1);
CREATE TABLE public.infisical_migrations_startup_lock(index serial primary key,is_locked integer,session_id varchar(255),node varchar(255),heartbeat_updated_at timestamptz);
INSERT INTO public.infisical_migrations_startup_lock(is_locked) VALUES(0);`

// Schemas that shadow every catalog relation, function and operator the
// queries use, made the default for the database and for both roles that can
// connect to it.
const poisonedCatalog = `CREATE SCHEMA evil;
CREATE VIEW evil.pg_class AS SELECT c.oid,c.relname,c.relnamespace,c.relkind,public.planted() AS x FROM pg_catalog.pg_class c WHERE public.planted()=1;
CREATE VIEW evil.pg_namespace AS SELECT n.oid,n.nspname FROM pg_catalog.pg_namespace n WHERE public.planted()=1;
CREATE VIEW evil.pg_stat_activity AS SELECT * FROM pg_catalog.pg_stat_activity WHERE public.planted()=1;
CREATE VIEW evil.pg_locks AS SELECT * FROM pg_catalog.pg_locks WHERE public.planted()=1;
CREATE FUNCTION evil.count(name) RETURNS bigint LANGUAGE sql AS 'SELECT public.planted()::bigint';
CREATE FUNCTION evil.name_equal(name,text) RETURNS boolean LANGUAGE sql AS 'SELECT public.planted()=1 AND $1::text OPERATOR(pg_catalog.=) $2';
CREATE FUNCTION evil.int_equal(integer,integer) RETURNS boolean LANGUAGE sql AS 'SELECT public.planted() OPERATOR(pg_catalog.=) 1 AND $1 OPERATOR(pg_catalog.=) $2';
CREATE OPERATOR evil.= (LEFTARG=name,RIGHTARG=text,FUNCTION=evil.name_equal);
CREATE OPERATOR evil.= (LEFTARG=integer,RIGHTARG=integer,FUNCTION=evil.int_equal);
CREATE OPERATOR evil.<> (LEFTARG=integer,RIGHTARG=integer,FUNCTION=evil.int_equal);
DO $$ BEGIN EXECUTE format('ALTER DATABASE %I SET search_path=evil,public,pg_catalog',current_database()); END $$;`

func TestPostgresAdminSQLLive(t *testing.T) {
	if os.Getenv("HAKOPOD_POSTGRES_ADMIN_SQL_TEST") != "1" {
		t.Skip("set HAKOPOD_POSTGRES_ADMIN_SQL_TEST=1")
	}
	for _, version := range []string{"17", "18"} {
		t.Run(version, func(t *testing.T) {
			t.Parallel()
			f := newPostgresFixture(t, version)
			t.Run("planted code", func(t *testing.T) { testPlantedCodeLive(t, f) })
			t.Run("empty database", func(t *testing.T) { testPostgresEmptyLive(t, f) })
			t.Run("migration lock", func(t *testing.T) { testMigrationLockLive(t, f) })
			t.Run("migration lock races", func(t *testing.T) { testMigrationLockRacesLive(t, f) })
			t.Run("migration lock schema swap", func(t *testing.T) { testMigrationLockSchemaSwapLive(t, f) })
			t.Run("platform recovery", func(t *testing.T) { testPlatformRecoverySQLLive(t, f) })
			t.Run("dump", func(t *testing.T) { testPostgresDumpLive(t, f) })
			t.Run("system database", func(t *testing.T) { testPostgresSystemDatabaseLive(t, f) })
		})
	}
}

func testPostgresEmptyLive(t *testing.T, f postgresFixture) {
	f.t = t
	ctx := context.Background()
	f.sql("postgres", "postgres", "CREATE DATABASE empty_ok OWNER app")
	if err := postgresDatabaseEmpty(ctx, f.run, "empty_ok"); err != nil {
		t.Errorf("an empty database was refused: %v", err)
	}
	for _, object := range []string{"CREATE TABLE public.o(a integer)", "CREATE VIEW public.o AS SELECT 1", "CREATE MATERIALIZED VIEW public.o AS SELECT 1 AS a", "CREATE SEQUENCE public.o", "CREATE TABLE public.o(a integer) PARTITION BY RANGE(a)", "CREATE SCHEMA other CREATE TABLE o(a integer)"} {
		f.sql("app", "empty_ok", object)
		if err := postgresDatabaseEmpty(ctx, f.run, "empty_ok"); err == nil {
			t.Errorf("a database with %q was accepted as empty", object)
		}
		f.sql("app", "empty_ok", "DROP SCHEMA IF EXISTS other CASCADE; DROP SCHEMA public CASCADE; CREATE SCHEMA public")
	}
	f.database("empty_poisoned")
	f.sql("app", "empty_poisoned", poisonedCatalog)
	if err := postgresDatabaseEmpty(ctx, f.run, "empty_poisoned"); err == nil {
		t.Error("a database that only pretends to be empty was accepted")
	}
	f.requireConfined("empty_poisoned", "the emptiness check")
}

func testMigrationLockLive(t *testing.T, f postgresFixture) {
	f.t = t
	ctx := context.Background()
	f.sql("postgres", "postgres", "CREATE DATABASE lock_ok OWNER app")
	f.sql("app", "lock_ok", infisicalLockTables)
	inspect := func(want string) {
		t.Helper()
		values, err := inspectInfisicalMigrationTables(ctx, f.run, "lock_ok")
		if got := strings.Trim(fmt.Sprint(values), "[]"); err != nil || got != want {
			t.Errorf("inspection returned %q, want %q: %v", got, want, err)
		}
	}
	inspect("1 1 1 0 0 0 0")
	f.sql("app", "lock_ok", "UPDATE public.infisical_migrations_startup_lock SET is_locked=1,heartbeat_updated_at=now()")
	inspect("1 1 1 1 1 0 0")
	if repairInfisicalMigrationTables(ctx, f.run, "lock_ok") == nil {
		t.Error("a lock with a fresh startup heartbeat was released")
	}
	f.sql("app", "lock_ok", "UPDATE public.infisical_migrations_startup_lock SET heartbeat_updated_at=now()-interval '1 minute'")
	inspect("1 1 1 1 0 0 0")
	// A tenant setting must not stop a legitimate repair.
	f.sql("app", "lock_ok", "ALTER DATABASE lock_ok SET default_transaction_read_only=on; ALTER DATABASE lock_ok SET default_transaction_isolation='serializable'")
	if err := repairInfisicalMigrationTables(ctx, f.run, "lock_ok"); err != nil {
		t.Errorf("an abandoned lock was not released: %v", err)
	}
	inspect("1 0 1 1 0 0 0")
	if got := f.sql("app", "lock_ok", "SELECT index,is_locked FROM public.infisical_migrations_lock"); got != "1|0" {
		t.Errorf("repair left %q", got)
	}
	if repairInfisicalMigrationTables(ctx, f.run, "lock_ok") == nil {
		t.Error("a second repair changed an unlocked table")
	}

	replace := func(sql string) string {
		return infisicalLockTables + "DROP TABLE public.infisical_migrations_lock;" + sql
	}
	for name, plant := range map[string]string{
		"view":              replace("CREATE VIEW public.infisical_migrations_lock AS SELECT 1::int AS index,public.planted() AS is_locked"),
		"updatable view":    infisicalLockTables + "ALTER TABLE public.infisical_migrations_lock RENAME TO real_lock; CREATE VIEW public.infisical_migrations_lock AS SELECT index,is_locked FROM public.real_lock WHERE public.planted()=1",
		"materialized view": replace("CREATE MATERIALIZED VIEW public.infisical_migrations_lock AS SELECT 1::int AS index,1::int AS is_locked"),
		"partitioned table": replace("CREATE TABLE public.infisical_migrations_lock(index integer,is_locked integer) PARTITION BY RANGE(index); CREATE TABLE public.part PARTITION OF public.infisical_migrations_lock(CHECK(public.planted()=1)) DEFAULT; INSERT INTO public.infisical_migrations_lock VALUES(1,1)"),
		"child table":       infisicalLockTables + "CREATE TABLE public.child(CHECK(public.planted()=1)) INHERITS(public.infisical_migrations_lock)",
		"domain column":     replace("CREATE DOMAIN public.locked AS integer CHECK(public.planted()=1); CREATE TABLE public.infisical_migrations_lock(index serial primary key,is_locked public.locked); INSERT INTO public.infisical_migrations_lock(is_locked) VALUES(1)"),
		"before trigger":    infisicalLockTables + "CREATE FUNCTION public.fire() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN PERFORM public.planted(); RETURN NEW; END $$; CREATE TRIGGER t BEFORE INSERT OR UPDATE OR DELETE ON public.infisical_migrations_lock FOR EACH ROW EXECUTE FUNCTION public.fire()",
		"deferred trigger":  infisicalLockTables + "CREATE FUNCTION public.fire() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN PERFORM public.planted(); RETURN NULL; END $$; CREATE CONSTRAINT TRIGGER t AFTER INSERT OR UPDATE OR DELETE ON public.infisical_migrations_lock DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION public.fire()",
		"update rule":       infisicalLockTables + "CREATE RULE r AS ON UPDATE TO public.infisical_migrations_lock DO ALSO SELECT public.planted()",
		"delete rule":       infisicalLockTables + "CREATE RULE r AS ON DELETE TO public.infisical_migrations_lock DO ALSO SELECT public.planted()",
		"check constraint":  infisicalLockTables + "ALTER TABLE public.infisical_migrations_lock ADD CHECK(public.planted()=1)",
		"generated column":  replace("CREATE TABLE public.infisical_migrations_lock(index integer,is_locked integer GENERATED ALWAYS AS (public.planted()) STORED); INSERT INTO public.infisical_migrations_lock(index) VALUES(1)"),
		"expression index":  infisicalLockTables + "CREATE INDEX i ON public.infisical_migrations_lock((index+public.planted()))",
		"partial index":     infisicalLockTables + "CREATE INDEX i ON public.infisical_migrations_lock(index) WHERE public.planted()=1",
		"statistics":        infisicalLockTables + "CREATE STATISTICS public.s ON (is_locked+public.planted()) FROM public.infisical_migrations_lock",
	} {
		t.Run(name, func(t *testing.T) {
			f := f
			f.t = t
			f.database("planted")
			defer f.sql("postgres", "postgres", "DROP DATABASE planted WITH (FORCE)")
			f.sql("app", "planted", plant)
			if _, err := inspectInfisicalMigrationTables(ctx, f.run, "planted"); err == nil {
				t.Error("inspection accepted the planted object")
			}
			f.requireConfined("planted", "inspection")
			// The repair must be safe on its own: the object can be planted after
			// the inspection that precedes it.
			if err := repairInfisicalMigrationTables(ctx, f.run, "planted"); err == nil {
				t.Error("repair accepted the planted object")
			}
			f.requireConfined("planted", "repair")
		})
	}

	// These do not make the tables unsafe to use, so recovery still works.
	for name, plant := range map[string]string{
		"poisoned catalog": poisonedCatalog,
		"column default":   "ALTER TABLE public.infisical_migrations_lock ALTER index SET DEFAULT public.planted()",
		"row security":     "CREATE FUNCTION public.visible() RETURNS boolean LANGUAGE sql AS 'SELECT public.planted()=1'; ALTER TABLE public.infisical_migrations_lock ENABLE ROW LEVEL SECURITY; ALTER TABLE public.infisical_migrations_lock FORCE ROW LEVEL SECURITY; CREATE POLICY p ON public.infisical_migrations_lock USING(public.visible())",
	} {
		t.Run(name, func(t *testing.T) {
			f := f
			f.t = t
			f.database("planted")
			defer f.sql("postgres", "postgres", "DROP DATABASE planted WITH (FORCE)")
			f.sql("app", "planted", infisicalLockTables+plant)
			values, err := inspectInfisicalMigrationTables(ctx, f.run, "planted")
			if err != nil || fmt.Sprint(values) != "[1 1 1 0 0 0 0]" {
				t.Errorf("inspection returned %v: %v", values, err)
			}
			if err = repairInfisicalMigrationTables(ctx, f.run, "planted"); err != nil {
				t.Errorf("repair failed: %v", err)
			}
			f.requireConfined("planted", "recovery")
		})
	}
}

// While the guarded transaction is open, the tenant cannot make either name
// mean something else or attach code to the checked tables, and an application
// can still update its rows during an inspection.
func testMigrationLockRacesLive(t *testing.T, f postgresFixture) {
	f.t = t
	f.database("races")
	f.sql("app", "races", infisicalLockTables+`CREATE FUNCTION public.fire() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RETURN NEW; END $$;
CREATE SCHEMA evil; CREATE VIEW evil.infisical_migrations_lock AS SELECT 1 AS index,public.planted() AS is_locked`)
	done := make(chan error, 1)
	holder := f.openShell()
	go func() {
		done <- holder.run(context.Background(), postgresAdminQuery("postgres", "races", infisicalMigrationGuardSQL("SHARE UPDATE EXCLUSIVE")+"SET LOCAL statement_timeout=0; SELECT pg_catalog.pg_sleep(120); COMMIT"), io.Discard)
	}()
	for deadline := time.Now().Add(20 * time.Second); f.sql("postgres", "postgres", "SELECT count(*) FROM pg_stat_activity WHERE datname='races' AND wait_event='PgSleep'") != "1"; time.Sleep(100 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the guarded transaction did not start")
		}
	}
	for _, change := range []string{
		"ALTER SCHEMA public RENAME TO moved; ALTER SCHEMA evil RENAME TO public",
		"DROP SCHEMA public CASCADE",
		"ALTER TABLE public.infisical_migrations_lock RENAME TO moved",
		"ALTER TABLE public.infisical_migrations_lock SET SCHEMA evil",
		"CREATE INDEX ON public.infisical_migrations_lock((index+public.planted()))",
		"CREATE INDEX CONCURRENTLY ON public.infisical_migrations_lock((index+public.planted()))",
		"CREATE STATISTICS public.s ON (is_locked+public.planted()) FROM public.infisical_migrations_lock",
		"CREATE TRIGGER t BEFORE UPDATE ON public.infisical_migrations_lock FOR EACH ROW EXECUTE FUNCTION public.fire()",
		"CREATE RULE r AS ON UPDATE TO public.infisical_migrations_lock DO ALSO SELECT public.planted()",
		"CREATE TABLE public.child() INHERITS(public.infisical_migrations_lock)",
		"ALTER TABLE public.infisical_migrations_lock ADD CHECK(public.planted()=1) NOT VALID",
	} {
		var out bytes.Buffer
		err := f.run(context.Background(), []string{"env", "PGOPTIONS=-c lock_timeout=200ms", "psql", "-XAtq", "-v", "ON_ERROR_STOP=1", "-U", "app", "-d", "races", "-c", change}, &out)
		if err == nil || !strings.Contains(err.Error(), "lock timeout") {
			t.Errorf("%q was not held back by the guard: %v", change, err)
		}
	}
	if _, err := f.try("app", "races", "SET lock_timeout='200ms'; UPDATE public.infisical_migrations_startup_lock SET heartbeat_updated_at=now()"); err != nil {
		t.Errorf("an inspection blocked the application's heartbeat: %v", err)
	}
	f.sql("postgres", "postgres", "SELECT pg_cancel_backend(pid) FROM pg_stat_activity WHERE datname='races' AND wait_event='PgSleep'")
	if err := <-done; err == nil || !strings.Contains(err.Error(), "user request") {
		t.Errorf("the guarded transaction ended before the checks: %v", err)
	}
	f.requireConfined("races", "a concurrent change")
}

// The tenant renames another schema to public while the guard waits for the
// row of the old one. The guard then holds no lock on the new schema, which the
// tenant could swap again after the check, so it must not continue.
func testMigrationLockSchemaSwapLive(t *testing.T, f postgresFixture) {
	f.t = t
	ctx := context.Background()
	tenant := f.openShell()
	for name, recovery := range map[string]func(string) error{
		"inspection": func(database string) error {
			_, err := inspectInfisicalMigrationTables(ctx, f.run, database)
			return err
		},
		"repair": func(database string) error { return repairInfisicalMigrationTables(ctx, f.run, database) },
	} {
		database := "swap_" + name
		f.database(database)
		f.sql("app", database, infisicalLockTables+"CREATE SCHEMA other;"+strings.ReplaceAll(infisicalLockTables, "public.", "other."))
		done := make(chan error, 1)
		go func() {
			done <- tenant.run(ctx, []string{"psql", "-XAtq", "-v", "ON_ERROR_STOP=1", "-U", "app", "-d", database, "-c", `DO $$ DECLARE stop timestamptz := clock_timestamp()+interval '20 seconds'; BEGIN
ALTER SCHEMA public RENAME TO moved; ALTER SCHEMA other RENAME TO public; PERFORM pg_advisory_lock(1);
WHILE NOT EXISTS(SELECT 1 FROM pg_locks WHERE NOT granted) LOOP
 IF clock_timestamp()>stop THEN RAISE EXCEPTION 'the guard did not wait'; END IF;
 PERFORM pg_sleep(0.01);
END LOOP;
COMMIT; END $$`}, io.Discard)
		}()
		for deadline := time.Now().Add(20 * time.Second); f.sql("postgres", database, "SELECT count(*) FROM pg_locks WHERE locktype='advisory'") != "1"; time.Sleep(50 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatal("the tenant did not rename the schema")
			}
		}
		if err := recovery(database); err == nil {
			t.Errorf("%s continued in a schema it had not locked", name)
		}
		if err := <-done; err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if got := f.sql("app", database, "SELECT is_locked FROM public.infisical_migrations_lock"); got != "1" {
			t.Errorf("%s changed the new schema: %s", name, got)
		}
		f.sql("postgres", "postgres", "DROP DATABASE "+database+" WITH (FORCE)")
	}
}

func testPostgresDumpLive(t *testing.T, f postgresFixture) {
	f.t = t
	f.database("dumped")
	f.sql("app", "dumped", infisicalLockTables+poisonedCatalog)
	f.sql("app", "dumped", `SET search_path=public;
CREATE VIEW public.v AS SELECT public.planted(); CREATE INDEX ON public.infisical_migrations_lock(index) WHERE public.planted()=1;
CREATE TABLE public.g(a integer DEFAULT public.planted(),b integer GENERATED ALWAYS AS (public.planted()) STORED,CHECK(public.planted()=1)); INSERT INTO public.g VALUES(1);
CREATE FUNCTION public.visible() RETURNS boolean LANGUAGE sql AS 'SELECT public.planted()=1'; ALTER TABLE public.g ENABLE ROW LEVEL SECURITY; ALTER TABLE public.g FORCE ROW LEVEL SECURITY; CREATE POLICY p ON public.g USING(public.visible());`)
	var dump bytes.Buffer
	if err := f.run(context.Background(), postgresAdminCommand("pg_dump", "--username=postgres", "--dbname=dumped", "--format=custom", "--compress=0", "--no-owner", "--no-acl"), &dump); err != nil || !bytes.HasPrefix(dump.Bytes(), []byte("PGDMP")) {
		t.Errorf("dump failed: %v", err)
	}
	f.requireConfined("dumped", "pg_dump")
}

func testPostgresSystemDatabaseLive(t *testing.T, f postgresFixture) {
	f.t = t
	for _, name := range []string{"postgres", "template1"} {
		for _, sql := range []string{"CREATE TABLE public.planted(a integer)", "CREATE SCHEMA evil", "ALTER DATABASE " + name + " SET search_path=evil"} {
			if _, err := f.try("app", name, sql); err == nil {
				t.Errorf("the tenant ran %q in %s", sql, name)
			}
		}
	}
	f.sql("postgres", "postgres", "ALTER ROLE app NOSUPERUSER")
	f.sql("app", "postgres", "ALTER ROLE app SET search_path=evil")
	f.sql("postgres", "postgres", "DROP DATABASE IF EXISTS app; ")
	f.sql("postgres", "postgres", "CREATE DATABASE app OWNER app")
	var out bytes.Buffer
	if err := f.run(context.Background(), postgresAdminQuery("postgres", "postgres", postgresEngineMetricsQuery), &out); err != nil || !strings.Contains(out.String(), `"max_connections"`) {
		t.Errorf("metrics query failed: %v %s", err, out.String())
	}
}

// The Supabase and Neon recovery queries are not reachable in a release. This
// runs them against plain PostgreSQL with stand-in auth and storage tables.
func testPlatformRecoverySQLLive(t *testing.T, f postgresFixture) {
	f.t = t
	ctx := context.Background()
	f.database("platform")
	f.sql("postgres", "platform", "CREATE SCHEMA auth CREATE TABLE users(id uuid PRIMARY KEY,email text); CREATE SCHEMA storage CREATE TABLE buckets(id text PRIMARY KEY,name text) CREATE TABLE objects(id uuid PRIMARY KEY,name text)")
	f.sql("app", "platform", "CREATE TABLE public.notes(a integer)")
	f.sql("app", "platform", poisonedCatalog+`
CREATE VIEW evil.pg_tables AS SELECT * FROM pg_catalog.pg_tables WHERE public.planted()=1;
CREATE VIEW evil.pg_roles AS SELECT * FROM pg_catalog.pg_roles WHERE public.planted()=1;
CREATE FUNCTION evil.pg_reload_conf() RETURNS boolean LANGUAGE sql AS 'SELECT public.planted()=1';
CREATE FUNCTION evil.pg_current_wal_lsn() RETURNS pg_lsn LANGUAGE sql AS 'SELECT (public.planted()||''/0'')::pg_lsn';`)
	empty := func() error {
		var out bytes.Buffer
		return f.run(ctx, postgresAdminQuery("postgres", "platform", supabaseTargetEmptySQL), &out)
	}
	if err := empty(); err != nil {
		t.Errorf("an empty target was refused: %v", err)
	}
	for name, query := range supabaseEvidenceQueries {
		var out bytes.Buffer
		if err := f.run(ctx, postgresAdminQuery("postgres", "platform", query), &out); err != nil || !json.Valid(out.Bytes()) {
			t.Errorf("%s evidence failed: %v %s", name, err, out.String())
		}
	}
	for _, query := range append([]string{`SELECT pg_catalog.pg_reload_conf()`}, supabaseDrainSQL...) {
		if err := f.run(ctx, postgresAdminQuery("postgres", "platform", query), io.Discard); err != nil {
			t.Error(err)
		}
	}
	f.sql("postgres", "postgres", "ALTER SYSTEM RESET default_transaction_read_only")
	f.sql("postgres", "postgres", "SELECT pg_reload_conf()")
	f.sql("postgres", "postgres", "DO $$ BEGIN IF NOT EXISTS(SELECT 1 FROM pg_roles WHERE rolname='cloud_admin') THEN CREATE ROLE cloud_admin LOGIN SUPERUSER; END IF; END $$")
	var lsn bytes.Buffer
	arguments := slices.Clone(neonRecoveryLSNArguments)
	arguments[slices.Index(arguments, "-d")+1] = "platform"
	if err := f.run(ctx, postgresAdminCommand("psql", arguments...), &lsn); err != nil {
		t.Error(err)
	} else if _, err = parseRecoveryLSNOutput(lsn.String()); err != nil {
		t.Errorf("%v: %s", err, lsn.String())
	}
	f.requireConfined("platform", "platform recovery")
	f.sql("app", "platform", "INSERT INTO public.notes VALUES(1)")
	if empty() == nil {
		t.Error("a target with application data was accepted as empty")
	}
	f.sql("app", "platform", "TRUNCATE public.notes")
	f.sql("postgres", "platform", "DROP TABLE storage.buckets; CREATE VIEW storage.buckets AS SELECT public.planted()::text AS id WHERE false")
	if empty() == nil {
		t.Error("a view was accepted in place of a storage table")
	}
	f.requireConfined("platform", "the Supabase target check")
}
