Hakopod 0.1.0-alpha.99 adds Personal Agents, AI agents that run on your own server, and the Muse Glimmer model.

- **Personal Agents.** A new entry in the catalog installs [Rakazo](https://github.com/elie222/rakazo), open-source AI agents that you chat with in the browser, with their own database. They use a model you run with Hakopod, or an Anthropic or OpenRouter API key. With a Hakopod model, your prompts stay on your server. You need your own domain with HTTPS. Agents cannot open a browser or run programs in this version. See docs/personal-agents.md.
- **Expect slow agents without a GPU.** On servers with four CPU cores, Qwen3.5 4B needed 6 to 18 minutes to answer a short question. Smaller models were too weak for agents in our tests. API keys were not tested against the real services.
- **Muse Glimmer 1.5 30B.** Meta's model for coding and agents joins the model catalog. It downloads 17.9 GiB and needs 20.7 GiB of memory. A GPU is recommended: on 8 vCPUs, a one-line question took 46 seconds. It has not been tested on a GPU, and its answers about images have not been checked.

There are no database migrations. If you upgrade from alpha.97 or older, deploy each existing model once more, so it gets the memory fix from alpha.98.

Install this prerelease:

```sh
curl --fail --location \
  https://github.com/hakopod/hakopod/releases/download/v0.1.0-alpha.99/installer.sh -o installer.sh &&
sudo sh installer.sh --version 0.1.0-alpha.99
```

Upgrade an alpha.97 or alpha.98 installation:

```sh
curl --fail --location \
  https://github.com/hakopod/hakopod/releases/download/v0.1.0-alpha.99/installer.sh -o installer.sh &&
sudo sh installer.sh --upgrade --version 0.1.0-alpha.99
```

Older installations need a supported intermediate release. The upgrade backs up PostgreSQL and configuration before it restarts the management API and dashboard. Keep these backups. Replacing binaries does not reverse database migrations.

The OSS release and Cloud production deployment have separate verification.
