Hakopod 0.1.0-alpha.105 sets up a new server from a page in your browser. Existing installations work as before.

- **Setup page.** The installer now prints a link to a page on port 3000 of your server. Enter your settings there, review the plan, the DNS records and the firewall ports, and follow the installation. After a failure, the page says what to do and can retry.
- **Closing the browser is safe.** An installation continues when the browser or the SSH session closes.
- **The terminal still works.** Add `--terminal` to answer the questions there. `--config`, `--yes`, `--resume`, `--upgrade` and `--dry-run` never open the page.

**Before you install:**

- Allow TCP port 3000 from your own address in the firewall or security group, and close it after the setup. If you do not want to open it, use the `ssh -L` command that the installer prints.
- The browser warns about the certificate, because your server has just made it. Compare its fingerprint with the one in the terminal.
- The link contains a setup code that works once. Do not share it.

**Good to know:**

- If you choose an SSH tunnel for the dashboard on the setup page, the dashboard uses port 3001, because the page itself uses 3000.
- The page closes after 30 minutes without use, and 15 minutes after a successful installation.
- If port 3000 is busy, the installer stops and says so. Choose another port with `--web-port`.
- We tested complete installations through the page with a dashboard behind an SSH tunnel. A dashboard with a Let's Encrypt certificate uses the same installer, but we have not yet tested it through the page.

See "Setup page" in installer/README.md. This release has no database migrations. If you upgrade from alpha.103 or older, also read the steps in the alpha.104 release notes: applications need one more deployment for the full network isolation.

Install this prerelease:

```sh
curl --fail --location \
  https://github.com/hakopod/hakopod/releases/download/v0.1.0-alpha.105/installer.sh -o installer.sh &&
sudo sh installer.sh --version 0.1.0-alpha.105
```

Upgrade an alpha.103 or alpha.104 installation:

```sh
curl --fail --location \
  https://github.com/hakopod/hakopod/releases/download/v0.1.0-alpha.105/installer.sh -o installer.sh &&
sudo sh installer.sh --upgrade --version 0.1.0-alpha.105
```

Older installations need a supported intermediate release. The upgrade backs up PostgreSQL and configuration before it restarts the management API and dashboard. Keep these backups. Replacing binaries does not reverse database migrations.

The OSS release and Cloud production deployment have separate verification.
