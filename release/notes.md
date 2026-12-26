Hakopod 0.1.0-alpha.97 fixes a Redis crash loop on sandboxed servers and encrypts new backup destinations with post-quantum keys.

- **Redis under gVisor no longer runs out of ports.** Hakopod's health check used up one network port per connection on gVisor releases before 20261109.0. A Redis with TLS ran out after about 37 hours, and then restarted in a loop until its pod was replaced. The check no longer does this. If a Redis is already in that loop, delete its pod once after you upgrade. Redis outside a gVisor sandbox was not affected.
- **Post-quantum keys for new backup destinations.** A new destination encrypts its backups with a hybrid key, ML-KEM-768 with X25519, so a backup copied today stays protected if quantum computers later break X25519. Existing destinations keep their current key, and their backups stay readable. To move to the new keys, create a new destination. Decrypting these backups by hand needs age 1.3 or later, and releases before alpha.97 cannot read them. ClickHouse writes its own backups, which Hakopod still does not encrypt. See docs/backups.md.

Install this prerelease:

```sh
curl --fail --location \
  https://github.com/hakopod/hakopod/releases/download/v0.1.0-alpha.97/installer.sh -o installer.sh &&
sudo sh installer.sh --version 0.1.0-alpha.97
```

Upgrade an alpha.95 or alpha.96 installation:

```sh
curl --fail --location \
  https://github.com/hakopod/hakopod/releases/download/v0.1.0-alpha.97/installer.sh -o installer.sh &&
sudo sh installer.sh --upgrade --version 0.1.0-alpha.97
```

Older installations need a supported intermediate release. The upgrade backs up PostgreSQL and configuration before it restarts the management API and dashboard. Keep these backups. Replacing binaries does not reverse database migrations.

The OSS release and Cloud production deployment have separate verification.
