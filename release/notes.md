Hakopod 0.1.0-alpha.95 lets any password role sign in through a PostgreSQL public endpoint with a publicly trusted certificate.

- **Read-only and other roles on public certificate endpoints.** The endpoint's PgBouncer admitted only the database's own user, so a read-only role created for reporting could not sign in, although the direct route accepts any role with a password. It now admits every role with a password, for the database's logical database only. The `postgres` superuser, `streaming_replica` and CloudNativePG's own roles are always refused. An existing public certificate endpoint picks up the new rule the next time it is published. See docs/managed-databases.md.

Install this prerelease:

```sh
curl --fail --location \
  https://github.com/hakopod/hakopod/releases/download/v0.1.0-alpha.95/installer.sh -o installer.sh &&
sudo sh installer.sh --version 0.1.0-alpha.95
```

Upgrade an alpha.93 or alpha.94 installation:

```sh
curl --fail --location \
  https://github.com/hakopod/hakopod/releases/download/v0.1.0-alpha.95/installer.sh -o installer.sh &&
sudo sh installer.sh --upgrade --version 0.1.0-alpha.95
```

Older installations need a supported intermediate release. The upgrade backs up PostgreSQL and configuration before it restarts the management API and dashboard. Keep these backups. Replacing binaries does not reverse database migrations.

The OSS release and Cloud production deployment have separate verification.
