Hakopod 0.1.0-alpha.102 tells you when a site or a scheduled job stops working, gives you a public status page, and imports `docker run` commands.

- **Site checks.** Hakopod looks at a public address every 1 to 60 minutes and raises an alarm when it stops working. You see uptime and outages for 90 days and when the certificate expires. Open Checks in the dashboard, or use `hakopod checks`. See docs/site-checks.md.
- **Job check-ins.** Give a backup or another scheduled job its own secret address to call when it finishes. If the call does not come in time, or the job reports a failure, you get an alarm.
- **Status pages.** Publish a page that visitors open without signing in. It shows only the title, message and names that you choose, with the state and history of each check. If only listed networks may open your installation, the page is limited to them too.
- **Import a `docker run` command.** Paste it where you paste a Compose file, then review the result and the plan before you deploy. Hakopod reads the command as text and never runs it. Common names for passwords, tokens and keys become application secrets. Options that it cannot honor are refused with a reason. See docs/compose-import.md.
- **A "More" menu.** Links that do not fit in the main navigation are now listed there.

The checks run on your Hakopod server. They cannot tell you when that server or its network is down. We tested that their alarms open and close, but not the delivery to a live email or Slack account. Hakopod Cloud does not have site checks and status pages yet.

This release has a database migration, which the upgrade runs for you. If you upgrade from alpha.97 or older, deploy each existing model once more, so it gets the memory fix from alpha.98.

Install this prerelease:

```sh
curl --fail --location \
  https://github.com/hakopod/hakopod/releases/download/v0.1.0-alpha.102/installer.sh -o installer.sh &&
sudo sh installer.sh --version 0.1.0-alpha.102
```

Upgrade an alpha.100 or alpha.101 installation:

```sh
curl --fail --location \
  https://github.com/hakopod/hakopod/releases/download/v0.1.0-alpha.102/installer.sh -o installer.sh &&
sudo sh installer.sh --upgrade --version 0.1.0-alpha.102
```

Older installations need a supported intermediate release. The upgrade backs up PostgreSQL and configuration before it restarts the management API and dashboard. Keep these backups. Replacing binaries does not reverse database migrations.

The OSS release and Cloud production deployment have separate verification.
