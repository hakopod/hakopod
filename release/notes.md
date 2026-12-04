Hakopod 0.1.0-alpha.94 fixes publicly trusted certificates on PostgreSQL public endpoints.

- **Public certificate endpoints open.** On alpha.93, planning a PostgreSQL public endpoint with `--certificate public` left it closed: CloudNativePG refused the endpoint's PgBouncer because Hakopod set `client_tls_protocols`, a parameter CloudNativePG reserves. Hakopod no longer sets it, and PgBouncer's default still accepts only TLS 1.2 and 1.3. An endpoint stuck waiting on alpha.93 finishes publishing after the upgrade. This has been run against a production database: it served a Let's Encrypt certificate that `sslmode=verify-full sslrootcert=system` accepts. See docs/managed-databases.md.

Install this prerelease:

```sh
curl --fail --location \
  https://github.com/hakopod/hakopod/releases/download/v0.1.0-alpha.94/installer.sh -o installer.sh &&
sudo sh installer.sh --version 0.1.0-alpha.94
```

Upgrade an alpha.92 or alpha.93 installation:

```sh
curl --fail --location \
  https://github.com/hakopod/hakopod/releases/download/v0.1.0-alpha.94/installer.sh -o installer.sh &&
sudo sh installer.sh --upgrade --version 0.1.0-alpha.94
```

Older installations need a supported intermediate release. The upgrade backs up PostgreSQL and configuration before it restarts the management API and dashboard. Keep these backups. Replacing binaries does not reverse database migrations.

The OSS release and Cloud production deployment have separate verification.
