Hakopod 0.1.0-alpha.93 lets a PostgreSQL public endpoint present a publicly trusted certificate.

- **Publicly trusted certificates for PostgreSQL public endpoints.** Plan an endpoint with `--certificate public` (API field `certificate`) and it presents a Let's Encrypt certificate for its hostname, so clients that verify with their system trust store (`sslmode=verify-full sslrootcert=system`) connect without downloading the database CA. A dedicated PgBouncer per endpoint serves the certificate; the database server and applications inside the cluster keep the private identity. The certificate comes from the installation's default ACME issuer over HTTP-01 on port 80 of the endpoint hostname and renews automatically; the endpoint stays closed until it is issued and loaded. Planning an existing endpoint again with the new choice keeps its hostname and port, and closes existing connections like any endpoint change. Capabilities and `GET /databases/{id}/trust` now report the certificate. This has not yet been run against a real cluster: try it on a non-production database first. See docs/managed-databases.md.

Install this prerelease:

```sh
curl --fail --location \
  https://github.com/hakopod/hakopod/releases/download/v0.1.0-alpha.93/installer.sh -o installer.sh &&
sudo sh installer.sh --version 0.1.0-alpha.93
```

Upgrade an alpha.91 or alpha.92 installation:

```sh
curl --fail --location \
  https://github.com/hakopod/hakopod/releases/download/v0.1.0-alpha.93/installer.sh -o installer.sh &&
sudo sh installer.sh --upgrade --version 0.1.0-alpha.93
```

Older installations need a supported intermediate release. The upgrade backs up PostgreSQL and configuration before it restarts the management API and dashboard. Keep these backups. Replacing binaries does not reverse database migrations.

The OSS release and Cloud production deployment have separate verification.
