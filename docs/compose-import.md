# Import Docker Compose or a docker run command

Choose **New application → Compose, docker run or TOML**, or open an application's
configuration and choose **Import** to add services. Under
**Compose file**, paste a Compose document or upload one YAML file. Under
**docker run command**, paste the command from a project's install page. Then
select **Generate config.toml**. Switching between the two keeps what you typed.

Review the conversion differences, edit or download the generated TOML, and
review the normal deployment plan. Conversion itself never creates a workload,
runs Docker, builds an image, or changes the existing application. Imports into
an existing application preserve its services and reject duplicate names or
conflicting network/volume definitions. Reload after a concurrent revision change.
Attached environment files can stage application-scoped secrets during
conversion; unused references remain available for cleanup in Application secrets.

For repositories that need an image built first, use **Build from Git**. It offers
framework detection, Dockerfiles and Cloud Native Buildpacks. Compose import
requires an `image` for each service and does not execute `build` instructions.

## Supported settings

- Images, string/list command and entrypoint overrides, plain environment values,
  and explicit interpolation variables. The host environment is never read.
  `$VAR`, `${VAR}`, default/required/alternate forms, and `$$` work;
  nested substitutions require expansion before import.
- Service `env_file: .env` or `env_file: [.env, production.env]`, supplied through
  the **Environment files** attachment/paste control. Later files override earlier
  ones; explicit `environment` and `x-hakopod.secrets` override file values.
  File contents are literal service variables, separate from Compose placeholder
  interpolation. Sensitive file values become scoped secret references. See
  [environment file limits and precedence](environment-and-build-reuse.md#import-environment-files).
- Per-service replicas, working directory, non-root numeric user/group, read-only
  root filesystem, and Linux amd64/arm64 placement.
- Application networks and list-form dependencies. Hakopod waits for dependency
  readiness. Network aliases, external networks and Compose host networking do
  not translate automatically.
- Individual TCP/UDP container ports. **Compose host publishing is not copied.**
  Ports default to private; explicitly enable HTTP or configure an approved TCP
  listener. A published port does not tell Hakopod whether a service speaks HTTP.
- Named persistent volumes and read-only mounts. By default a volume receives
  1 GiB of new storage; existing Docker data is not imported. Configure the size
  and storage class explicitly for production data.

Unsupported fields fail with a field-specific message. These include host bind
mounts, privileged containers, devices, Compose healthcheck commands, conditional
dependencies, profiles, resource reservations, labels, configs/secrets file
mounts, and external volumes. Expand YAML anchors/aliases before importing.
Documents are bounded to 256 KiB, 20 total services and 32 levels of nesting.

## docker run commands

The command is read as text and becomes one service through the same importer, so
the settings and limits above also apply. No shell or Docker runs. `docker run`,
`docker container run` and `podman run` work, with a leading `$` or `sudo`, quotes,
and line continuations for POSIX shells (`\`), PowerShell (`` ` ``) and cmd (`^`).

- Paste one `docker run` command of at most 32 KiB. `docker pull`,
  `docker volume create` and `docker network create` lines are ignored with a note.
  Other commands, pipes and redirects are rejected.
- `$VAR`, `${VAR}`, `$(...)` and backticks are never expanded. Write the real
  value, or use single quotes when a `$` belongs to the value.
- The service name comes from `--name`, or from the last part of the image name.
  It is also the default application name. Names are changed to fit Hakopod names
  when needed, with a note. The same applies to volume names. When you add to an
  existing application, a volume name that already exists there is shared, and a
  note names the services that use it.
- Values from `-e` and `--env-file` that look like passwords, tokens or keys, and
  URLs with credentials, are saved as scoped application secrets as soon as you
  generate the configuration. A note lists the variable names. The rule is wider
  than for Compose files, for example `DB_PASS` and `MEILI_MASTER_KEY` count too.
  The application still receives every value. `-e NAME` without a value is rejected.
- Everything after the image name is passed to the program in the container, as in
  Docker. A note points out Docker options in that place, and names arguments that
  look like passwords, because arguments are saved as plain text.
- For `--env-file`, attach a file with the same base name under **Environment
  files**. Values from `-e` override file values. Unlike Docker, quotes around a
  value in the file are removed, and an unquoted value ends at a space followed by
  `#`. Put a value that contains ` #` in quotes.
- Spaces copied from web pages work. Curly quotes and invisible control characters
  are rejected. Marks such as `` `#optional` `` are ignored.
- When several options cannot be imported, one error lists the first five. The ones
  that rule out the image, such as the Docker socket, come first.

| Options | Result |
| --- | --- |
| `--name`, `-e`, `--env-file`, `-w`, `-u`, `--entrypoint`, `--read-only`, `--platform` | Converted. The user must be a numeric non-root ID. |
| `-p`, `--expose` | The container port is converted and stays private. Host ports are not copied. |
| `-v`, `--mount type=volume` | Named volumes are converted and start empty. |
| `--memory`, `--cpus` | Converted to limits. A limit below the default reservation also lowers the reservation. |
| `--stop-timeout` | Converted to `termination_grace_seconds`. |
| `--restart no`, `--restart on-failure` | Not kept, with a note. Hakopod restarts the service whenever it stops. |
| `-d`, `-i`, `-t`, `--rm`, `--restart`, `--pull`, `--init`, `--hostname`, `--label`, `--shm-size`, `--network` with a network name, network aliases | Left out, with a note. |
| `--privileged`, `--cap-add`, `--device`, `--gpus`, `--pid`, `--ipc`, `--security-opt`, `--network host`, `--add-host`, host folders, the Docker socket | Rejected with a reason. |

Any other option is rejected by name, so nothing is dropped without telling you.

## Explicit Hakopod settings

The optional `x-hakopod` service section of a Compose file accepts `port`, `public`, `size`,
`secrets`, `healthcheck`, `public_tcp`, `readiness`, `fs_group`, and
`termination_grace_seconds`. These use the canonical configuration field names.
For example:

```yaml
name: my-app
services:
  web:
    image: nginxinc/nginx-unprivileged:alpine
    expose: [8080]
    x-hakopod:
      port: 8080
      public: true
      healthcheck: /
      size: small
  db:
    image: postgres:17
    expose: [5432]
    volumes: [database:/var/lib/postgresql/data]
    x-hakopod:
      secrets:
        POSTGRES_PASSWORD: {ref: database-password}
volumes:
  database:
    x-hakopod:
      size_gib: 10
      access_mode: ReadWriteOnce
```

Supply the referenced application secret before deployment. Passwords, tokens
and credential-bearing URLs cannot be saved as plain variables. An explicit
secret reference replaces any matching pasted environment value without retaining
that value in the generated configuration or warnings.

Review image filesystem permissions and resource sizes. Hakopod's security and
resource defaults apply; conversion does not reproduce arbitrary Docker host
permissions. Shared volumes, TCP provisioning and Cloud plan restrictions still
pass through the same deployment policy checks as handwritten TOML.

## API

`POST /api/v1/compose/convert` accepts `project`, `environment`, exactly one of
`yaml` and `docker_run`, an optional `name`, an optional string map of `variables`, and an optional map of filenames
to literal file contents in `env_files`. To add services, also supply
`application_id` and its `expected_revision`. The response contains the generated
`toml`, normalized `spec`, `warnings` and base revision. Problems in a command
return the error code `invalid_docker_run`; problems in a document return
`invalid_compose`. Use `/plan` and
`/deployments` to review and apply the draft. Conversion requires deployment
write permission in the selected application scope.
