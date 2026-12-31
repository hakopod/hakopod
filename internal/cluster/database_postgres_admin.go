package cluster

import (
	"context"
	"io"

	"github.com/hakopod/hakopod/internal/database"
)

// Hakopod's maintenance SQL often runs as a PostgreSQL superuser inside a
// database that a tenant owns. The tenant can set search_path with ALTER
// DATABASE and create objects with the same names as the system catalogs, so
// an unqualified name could resolve to tenant code that then runs as the
// superuser. Startup options take precedence over database and role settings
// and apply before the first statement. pg_temp is named last because
// PostgreSQL otherwise searches it first.
//
// This protects name lookup only. A statement that reads or writes a tenant's
// relation must also establish, under a lock, that the relation is a plain
// table without tenant code. See infisicalMigrationGuardSQL.
const postgresAdminOptions = "PGOPTIONS=-c search_path=pg_catalog,pg_temp"

// postgresAdminCommand runs a PostgreSQL client program with the fixed
// search_path. Every privileged psql, pg_dump and pg_restore call uses it.
func postgresAdminCommand(program string, arguments ...string) []string {
	return append([]string{"env", postgresAdminOptions, program}, arguments...)
}

// postgresAdminQuery runs SQL non-interactively and prints bare result rows.
func postgresAdminQuery(user, databaseName, sql string) []string {
	return postgresAdminCommand("psql", "-XAtqw", "-v", "ON_ERROR_STOP=1", "-U", user, "-d", databaseName, "-c", sql)
}

// postgresExec runs one command in the container of a verified primary.
type postgresExec func(ctx context.Context, command []string, stdout io.Writer) error

func (c *Client) postgresExec(d database.Resource, member database.Member) postgresExec {
	return func(ctx context.Context, command []string, stdout io.Writer) error {
		return c.DatabaseExec(ctx, d, member, command, nil, stdout)
	}
}
