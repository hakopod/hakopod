Hakopod 0.1.0-alpha.96 adds Models: run open-source AI models on your own servers and connect your applications to them.

- **Deploy a model from a reviewed plan.** The catalog has 12 models, from Qwen3 0.6B to Qwen3 30B, including two for embeddings. The plan says whether a model fits the memory and disk of your server before anything is created, and refuses one that does not. Use the dashboard, `hakopod model` or the MCP server.
- **One endpoint for OpenAI clients.** Each model runs in Ollama as its own application. One small gateway checks a key on every request. The gateway has no route to the internet and does not log prompts or answers.
- **Connect an application.** A reviewed deployment gives the service the endpoint's address and its own key as environment variables. For other clients, create an access key; it is shown once.
- **Public address, off by default.** An administrator can publish the endpoint at `models.<your application domain>`. It asks for a key there too.
- **`public_paths` for a service.** A service with a public address can publish only the exact HTTP paths you list.

Know these limits before you depend on Models:

- GPU support for NVIDIA is implemented but has not been verified on real hardware. Without a GPU, larger models are slow.
- A deleted key can stay usable for up to two minutes on a connection that was already open.
- The first model on a server also downloads the Ollama image, which needs 8.2 GiB of disk.
- Models is for self-hosted installations only.

See docs/models.md.

Install this prerelease:

```sh
curl --fail --location \
  https://github.com/hakopod/hakopod/releases/download/v0.1.0-alpha.96/installer.sh -o installer.sh &&
sudo sh installer.sh --version 0.1.0-alpha.96
```

Upgrade an alpha.94 or alpha.95 installation:

```sh
curl --fail --location \
  https://github.com/hakopod/hakopod/releases/download/v0.1.0-alpha.96/installer.sh -o installer.sh &&
sudo sh installer.sh --upgrade --version 0.1.0-alpha.96
```

Older installations need a supported intermediate release. The upgrade backs up PostgreSQL and configuration before it restarts the management API and dashboard. Keep these backups. Replacing binaries does not reverse database migrations.

The OSS release and Cloud production deployment have separate verification.
