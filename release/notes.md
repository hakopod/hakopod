Hakopod 0.1.0-alpha.98 stops models from running out of memory after a few long conversations, and lets a model answer several requests at once.

- **Models stay inside their memory limit.** Since alpha.96, a model could be killed after a few long, different conversations. The engine kept copies of old conversations in memory that Hakopod had not reserved. It no longer does. **Deploy each existing model once more after you upgrade**, because a running model keeps its old settings until then. Going back to an older conversation can take longer now, because the model reads it again.
- **Several requests at once.** A chat model can answer 1, 2 or 4 requests at the same time. Each one reserves memory for its own context. For a new model, Hakopod chooses the largest number that fits comfortably, and the plan shows it. An existing model keeps answering one at a time until you change it. This has not been tested on a GPU. See docs/models.md.
- **Managed Redis survives a slow server.** The health check gave Redis one second to answer, so a short stall of the whole server could restart a healthy Redis. It now gets five seconds, and restarts only after about a minute of failures. An existing Redis gets this the next time you change its settings, which restarts it once.

Install this prerelease:

```sh
curl --fail --location \
  https://github.com/hakopod/hakopod/releases/download/v0.1.0-alpha.98/installer.sh -o installer.sh &&
sudo sh installer.sh --version 0.1.0-alpha.98
```

Upgrade an alpha.96 or alpha.97 installation:

```sh
curl --fail --location \
  https://github.com/hakopod/hakopod/releases/download/v0.1.0-alpha.98/installer.sh -o installer.sh &&
sudo sh installer.sh --upgrade --version 0.1.0-alpha.98
```

Older installations need a supported intermediate release. The upgrade backs up PostgreSQL and configuration before it restarts the management API and dashboard. Keep these backups. Replacing binaries does not reverse database migrations.

The OSS release and Cloud production deployment have separate verification.
