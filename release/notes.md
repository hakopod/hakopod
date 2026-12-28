Hakopod 0.1.0-alpha.100 corrects the advice for Personal Agents and adds license files that were missing from the downloads. Hakopod itself works as in alpha.99.

- **Protect the backups of Personal Agents.** The guide said that a database backup cannot be read without the encryption key. That is only partly true: Rakazo does not encrypt names, routine prompts, ticket comments and agent skills. Protect the backups, and keep a copy of `encryption-key` outside the server and apart from them. The catalog told you to keep the two together.
- **A clearer Personal Agents guide.** It now covers the certificate, the length of the owner password and the one-hour limit after you verify a domain. It counts the clean answers of each model we tried, and it says what we did not test: a real domain, chatting in the browser, routines, connected apps, API keys and restoring a backup. See docs/personal-agents.md.
- **Missing license files.** The downloads now include all license files of the template catalog. The ones for Rakazo and Outpost were missing.

There are no database migrations. If you upgrade from alpha.97 or older, deploy each existing model once more, so it gets the memory fix from alpha.98.

Install this prerelease:

```sh
curl --fail --location \
  https://github.com/hakopod/hakopod/releases/download/v0.1.0-alpha.100/installer.sh -o installer.sh &&
sudo sh installer.sh --version 0.1.0-alpha.100
```

Upgrade an alpha.98 or alpha.99 installation:

```sh
curl --fail --location \
  https://github.com/hakopod/hakopod/releases/download/v0.1.0-alpha.100/installer.sh -o installer.sh &&
sudo sh installer.sh --upgrade --version 0.1.0-alpha.100
```

Older installations need a supported intermediate release. The upgrade backs up PostgreSQL and configuration before it restarts the management API and dashboard. Keep these backups. Replacing binaries does not reverse database migrations.

The OSS release and Cloud production deployment have separate verification.
