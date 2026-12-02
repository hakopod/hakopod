Hakopod 0.1.0-alpha.92 installs managed database controllers in one command, moves an external management database into Hakopod, and fixes PostgreSQL public endpoints, backups and restores.

- **Install the database controllers.** `curl -fsSL https://hakopod.com/scripts/install-database-controllers.sh | sudo bash` installs the pinned CloudNativePG controller for PostgreSQL on the server of a completed self-hosted installation. Add `--engines postgresql,redis` (or mysql, mongodb, clickhouse) for more; `--check` verifies without changing anything. It uses the installer kit of the installed release, checks it against the release checksums and checks node capacity first. When a controller is missing, the dashboard now shows this command instead of `database_controller_unavailable`. See docs/managed-databases.md.
- **Move the management database off an external server.** `installer/relocate_database.py` moves an installation created with an external management database, such as RDS, into the installer-owned PostgreSQL pod. It plans first, copies the data inside the cluster with PostgreSQL 17 tools, compares every table's row count and keeps `--resume` and `--upgrade` working. The external database is only read and stays as the rollback. See docs/installation-maintenance.md.
- **PostgreSQL public endpoints work.** Planning no longer stops at "A verified database topology fingerprint is required", publication accepts CloudNativePG's own Services and HAProxy's backend name, and an endpoint can be published again after a failed attempt. Waiting operations now say why.
- **Backups and restores.** A PostgreSQL backup is only recorded when pg_dump confirms it finished and every byte arrived; before this, a dropped connection could store a truncated backup that failed later on restore. Restores get more time for large archives, `backups.timeout` sets the job limit, and a failed database command says whether it timed out, failed in the database or lost its connection.
- **Smaller fixes.** Controller CRD and rollout waits no longer end after 15 seconds on slow nodes, and a wrongly formatted `HAKOPOD_PUBLIC_TCP_PORTS` or `HAKOPOD_DATABASE_PUBLIC_PORTS` now says which entry is wrong and what format it needs.

Install this prerelease:

```sh
curl --fail --location \
  https://github.com/hakopod/hakopod/releases/download/v0.1.0-alpha.92/installer.sh -o installer.sh &&
sudo sh installer.sh --version 0.1.0-alpha.92
```

Upgrade an alpha.90 or alpha.91 installation:

```sh
curl --fail --location \
  https://github.com/hakopod/hakopod/releases/download/v0.1.0-alpha.92/installer.sh -o installer.sh &&
sudo sh installer.sh --upgrade --version 0.1.0-alpha.92
```

Older installations need a supported intermediate release. The upgrade backs up PostgreSQL and configuration before it restarts the management API and dashboard. Keep these backups. Replacing binaries does not reverse database migrations.

The OSS release and Cloud production deployment have separate verification.
