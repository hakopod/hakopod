Hakopod 0.1.0-alpha.107 can deploy models straight from Hugging Face, in addition to the built-in catalog.

**Models from Hugging Face**

- **Look up a model** by its name or address, in the dashboard under Models > Deploy model > Deploy from Hugging Face, with `hakopod model inspect hf.co/OWNER/NAME`, or through an agent over MCP. Hakopod lists the versions with their sizes, says which ones fit your server, and suggests one.
- **You get exactly what you reviewed.** The plan names the commit and the SHA-256 of every file, and Hakopod checks the finished download against them.
- **No account is needed for public models.** For gated and private models you can save one Hugging Face access token per project environment. It is stored encrypted, nobody can read it back, and it is sent only to huggingface.co.
- **Afterwards it is a model like any other:** the same gateway, keys, connections, retry and deletion.

**What to know**

- The repository needs GGUF files. If it has none, Hakopod lists the conversions that Hugging Face knows, and you choose.
- Nobody at Hakopod has tested these models. Read the license that the plan shows, and leave some room, because the memory needs are estimates.
- A server that reaches the internet only through an HTTP proxy cannot use this.
- If you go back to an earlier release, do not retry or change such a model there. See docs/models.md.

**Fixed**

- Creating the first models of an environment at the same moment no longer blocks them.

Install this prerelease:

```sh
curl --fail --location \
  https://github.com/hakopod/hakopod/releases/download/v0.1.0-alpha.107/installer.sh -o installer.sh &&
sudo sh installer.sh --version 0.1.0-alpha.107
```

Upgrade an alpha.105 or alpha.106 installation:

```sh
curl --fail --location \
  https://github.com/hakopod/hakopod/releases/download/v0.1.0-alpha.107/installer.sh -o installer.sh &&
sudo sh installer.sh --upgrade --version 0.1.0-alpha.107
```

If you come from alpha.105, this upgrade includes the security changes of alpha.106. Read "After the upgrade" in its notes first: https://github.com/hakopod/hakopod/releases/tag/v0.1.0-alpha.106

Older installations need a supported intermediate release. The upgrade backs up PostgreSQL and configuration before it restarts the management API and dashboard, and it runs one database migration, or six from alpha.105. Keep these backups. Replacing binaries does not reverse database migrations.

The OSS release and Cloud production deployment have separate verification.
