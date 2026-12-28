Hakopod 0.1.0-alpha.101 fixes the health check of managed Redis databases. If you use Redis on alpha.97 or newer, upgrade to this release.

- **A healthy Redis is no longer reported as unhealthy.** Since alpha.97, most checks of a Redis database with TLS could fail on servers that run databases in the gVisor sandbox, even though Redis worked and its applications could reach it. Hakopod then refused deployments that use the database, and also its backups and resizes. In our test with the same sandbox and Redis image, the old connection worked 14 times out of 120 and the new one 120 times out of 120.
- **The fix from alpha.97 stays.** Health checks do not use up the network ports of the Redis container.
- **A check no longer sends the Redis password unencrypted.** One check makes sure that Redis refuses connections without TLS. Its client also tried to log in with the password on that connection. For a database with a public address, that connection went to the public address. Redis refuses it, but if somebody could read the traffic between your server and that address, change the password.
- **Failed TLS checks now give the reason** in the status message of the database.

You do not need to restart Redis or deploy it again. There are no database migrations. If you upgrade from alpha.97 or older, deploy each existing model once more, so it gets the memory fix from alpha.98.

Install this prerelease:

```sh
curl --fail --location \
  https://github.com/hakopod/hakopod/releases/download/v0.1.0-alpha.101/installer.sh -o installer.sh &&
sudo sh installer.sh --version 0.1.0-alpha.101
```

Upgrade an alpha.99 or alpha.100 installation:

```sh
curl --fail --location \
  https://github.com/hakopod/hakopod/releases/download/v0.1.0-alpha.101/installer.sh -o installer.sh &&
sudo sh installer.sh --upgrade --version 0.1.0-alpha.101
```

Older installations need a supported intermediate release. The upgrade backs up PostgreSQL and configuration before it restarts the management API and dashboard. Keep these backups. Replacing binaries does not reverse database migrations.

The OSS release and Cloud production deployment have separate verification.
