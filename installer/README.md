# Linux installer

Managed-database backups use the exact owned PostgreSQL container and its pinned
client tools. Existing local or external databases use host PostgreSQL clients;
`pg_dump` must be at least the server major version before enabling backups. The installer creates a private restore staging directory at
`/var/lib/hakopod/backups` and allows only the API service to write there.
Configure an S3-compatible destination in the dashboard after setup. Preserve
`/etc/hakopod`, cluster state and application volumes separately.

This installer installs a dedicated, single-server Hakopod on **Ubuntu 24.04/26.04 or Debian 12/13, amd64 or arm64**, with systemd, cgroup v2 and swap disabled. Missing Python 3.10+ and other distro prerequisites are installed automatically. It is implementation scope, not a claim that every host/architecture combination has passed a full installation. Read the verification record below. At least 4 GiB RAM and 30 GiB free disk are required; allow additional capacity for application pods, rollouts, and optional modules. Runtime caps are conservative, configurable bounds, not measured idle usage or a guarantee that every workload fits.

Use a **fresh dedicated server**. Existing K3s, kubelet, RKE2, Kubernetes state, conflicting ports, service accounts or installer paths are refused. An existing installation can be resumed only with its original configuration, ownership marker and artifact bytes. The installer does not adopt another cluster or Helm installation. Existing PostgreSQL is an explicit option: provide a dedicated empty database owned by its connection role; unrelated databases and services remain untouched. It does not change DNS, your firewall, swap configuration, SSH access, or OS package repositories. No uninstaller or automatic data deletion is provided.

## Prebuilt releases

The source `installer.sh` discovers releases through the GitHub Releases API when
neither `--version` nor a configuration version is supplied. It chooses the newest
complete stable version among the latest 100 published releases, or the newest
complete prerelease when no stable release is listed. Drafts and releases missing
the bootstrap, checksum inventory, installer kit, dashboard, or either Linux
architecture archive are skipped. Discovery failure stops installation; it never
silently falls back to an old hardcoded version. Explicit version/configuration
pins bypass discovery and keep repeatable installs and resumes pinned.

Previously published bootstraps, including alpha.4, still default to their stamped
release. They are immutable; this behavior reaches the website after a new
bootstrap is published and the verified website copy is updated. Until then,
select a published release explicitly with `--version`. GitHub's `/releases/latest`
alone is insufficient because it excludes the project's alpha prereleases.

On a fresh dedicated Linux server:

```sh
curl -fsSL https://hakopod.com/scripts/installer.sh | sudo sh
```

This opens the [setup page](#setup-page) in your browser. Add `-s -- --terminal`
after `sudo sh` to answer the questions in the terminal instead.

Use `| sh` when already running as root. The website serves the same bootstrap
bytes as the release. See the [verification record](../docs/prebuilt-installation-verification.md)
for the source revision, checksum and native host evidence. To inspect the
bootstrap before running it:

```sh
curl --proto '=https' --proto-redir '=https' --tlsv1.2 -fsSL \
  https://github.com/hakopod/hakopod/releases/download/v0.1.0-alpha.4/installer.sh \
  -o installer.sh
sh installer.sh --help
sh installer.sh --version 0.1.0-alpha.4 --config /path/to/install.json --dry-run
sudo sh installer.sh --version 0.1.0-alpha.4 --config /path/to/install.json
```

The bootstrap supports Linux amd64 and arm64. If Python, Bash, curl or system CA
certificates are missing, it first installs their missing packages from the
configured distro repositories. This small prerequisite phase precedes the
Python configuration review; `--dry-run` prints it without installing anything.
If even curl is absent, download the script from another machine and run it
with the existing POSIX shell. It downloads only the selected architecture, the dashboard and
the small installer kit. Downloads are sequential with size/time bounds; the
SHA256 manifest is verified before extracting or executing the kit. All
redirects stay on HTTPS. The extractor rejects traversal, links, special files
and oversized kits. Temporary downloads are removed when the installer exits.
No compiler or language package manager is used on the target to build Hakopod.

With `--terminal`, input comes from `/dev/tty`, so the script pipe is never consumed
as answers. For an unattended installation, pass an explicit `--config` and
`--dry-run` or `--yes`. The config version must match `--version`; when omitted, the bootstrap
uses the version in the config. `--resume --config /etc/hakopod/config.json`
downloads that same version and delegates to the existing ownership checks.
Resume does not upgrade or replace installation inputs. The separate `--upgrade` path and owner-only dashboard controls are described in [installation maintenance](../docs/installation-maintenance.md). Alpha.4 does not yet contain that protocol. `--update` replaces Node, Helm and the maintenance helper, K3s, HAProxy, cert-manager or PostgreSQL with the versions of the installed release; see [update the runtime](../docs/installation-maintenance.md#update-the-runtime).

Checksums downloaded with the archive establish consistency, not publisher
identity. Releases also publish GitHub provenance attestations. For an
independent provenance check, download an asset and run
`gh attestation verify FILE --repo hakopod/hakopod` on an operator machine.
The small bootstrap does not install GitHub CLI. See
[release preparation](../release/README.md) for the workflow and remaining host
acceptance requirements.

## Setup page

Without options, or with only `--version`, the bootstrap verifies the release and
then starts a setup page on port 3000 of the server. It needs no terminal.
`--web-port PORT` chooses another port. The page asks for the same answers as the
terminal, shows the plan, the results of the host checks, the DNS records and the
firewall ports, and then runs `scripts/install.sh` from the verified kit.

**Port 3000 must be reachable only during setup.** Allow it from your own address in
the firewall or security group, and close it afterwards. To avoid opening it, use the
printed `ssh -L` command. If neither is possible, use `--terminal`.

| Command | Result |
| --- | --- |
| no options, `--version`, `--web`, `--web-port` | Setup page |
| `--terminal` | Questions in the terminal |
| `--config`, `--yes`, `--resume`, `--upgrade`, `--update`, `--dry-run` | As before; never the setup page |

`--web` and `--web-port` cannot be combined with the options in the other two rows.
A busy port stops the installer; it never picks another port by itself. A release
that is older than the setup page asks its questions in the terminal.

* The page uses HTTPS with a certificate made for this run, so the browser warns.
  Compare the certificate's SHA-256 fingerprint with the one in the terminal.
* The terminal prints a setup code that works once. A new one is printed after each
  use, for example to continue in another browser; that signs out the first one. Five
  wrong codes block an address for five minutes.
* The page answers only on IP addresses, `localhost` and the server's own host name.
* Database URLs and OAuth secrets go to private temporary files, and are removed from
  the log. Certificate and CA files are given as paths on the server, as in the terminal.
* An installation continues when the browser or the SSH session closes, and even when
  the page itself stops. Ctrl+C stops the page only before the installation starts. If
  you lose both the browser session and the terminal, wait until it has finished. Then
  read the setup token with `sudo cat /etc/hakopod/secrets/setup-token` and enter it in the
  dashboard.
* After a failure the page can retry. After a restart, run the same command: it finds
  the unfinished installation, uses the same release and offers to continue it.
* The page closes after 30 minutes without use, and 15 minutes after success. To stop
  a page that is still open, run `sudo pkill -f 'installer/web[.]py'`; it never stops an
  installation that is running.
* SSH-tunnel dashboards get port 3001 there, because the setup page itself uses 3000.

## Build and review local artifacts

Build the Go release first, then the dashboard/installer kit from stable source:

```sh
pnpm --dir web install --frozen-lockfile
python3 release/build.py --version 0.1.0-dev
python3 release/build-installer.py --version 0.1.0-dev
```

The second builder writes `.local/installer-artifacts/0.1.0-dev/`: both Linux Go archives, one dashboard archive with the actual pure-JavaScript SSR runtime dependency closure, the installer kit, provenance, and `SHA256SUMS`. It preserves installed package license files and emits `runtime-inventory.json` in the dashboard. The dashboard archive contains no package-manager installation step, build toolchain or native addons. Server-rendered imports determine its dependency roots; required runtime dependencies and peers are included with their pnpm peer contexts. Native runtime additions fail packaging and require a future platform-specific bundle. Build in a stable working tree; concurrent source changes cause an explicit failure.

The kit also carries the original Go/dependency-lock SBOMs and collected notice archive with their original scope. The dashboard preserves those collected frontend notices, local component notices and the font's OFL text. `react-remove-scroll-bar` omits a license file from its npm distribution; the builder includes its upstream MIT text and provenance describing the available repository commit, without claiming an exact source-commit match for that npm version. Missing text for any new runtime dependency fails packaging.

`--use-existing-dist` exists only for development packaging/smoke tests. Its provenance explicitly says source freshness is unknown. Build normally again from final source before distributing anything. Installer output is separate from `release/build.py` output, so adding the kit does not alter the original Go verification/SBOM scope. The runtime inventory is an actual package list, not a vulnerability audit or a full OS/image SBOM.

Transfer the artifact directory and verify `SHA256SUMS` through a trusted channel. A checksum delivered with an archive establishes consistency, **not publisher identity**. Upstream K3s, Helm and Node binary URLs and SHA256 values are checked in at `installer/pins.json`; their source URLs and verification date are retained. Downloads are sequential, bounded in time, and verified before execution. The K3s distribution manages its bundled system images; independently installed PostgreSQL, ingress, storage and certificate images use repository digest pins. Internet access to the pinned release hosts and image registries is required; this is not an air-gapped installer.

Extract the installer kit locally and run the included entrypoint. `scripts/install.sh` always works in the terminal; with no `--config` it asks for the inputs below. For a repeatable installation, copy `installer/example.json`, replace the documentation-only domains/address and save it as your own JSON file. JSON is parsed strictly; it is never sourced by Bash. Unknown and duplicate keys fail.

```sh
bash scripts/install.sh --artifact-dir /path/to/artifacts --config /path/to/install.json --dry-run --arch arm64
sudo bash scripts/install.sh --artifact-dir /path/to/artifacts --config /path/to/install.json
```

`--dry-run` is safe on macOS and on disposable Linux containers; it validates input and both local archive checksums and prints the intended paths, routing, modules and memory limits. It does not create installation state, credentials or services. Interactive review may use a temporary input file that is removed at exit. A real install rejects unsupported distributions, insufficient resources and ordinary non-systemd containers before installing the remaining OS packages. The full preflight then checks ports, cluster ownership and routes before creating Hakopod state. Missing Bash, Python 3, curl, CA certificates, OpenSSL, iproute2, util-linux, acl, passwd, kmod and coreutils are installed from existing distro repositories. No global package upgrade or repository change occurs. K3s supplies containerd. `install_docker=true` optionally installs Docker Engine when no existing daemon or client installation would be replaced; the default is false.

The final prompt requires typing `install`. `--yes` accepts that printed plan for an unattended run with explicit config. It never supplies a user identity, owner email, password or OAuth account. Root must trust and review the installer code it executes. Root-controlled local files are outside the hostile-tenant boundary.

## Operator inputs and network access

`app_domain` is your wildcard application domain, for example `apps.your-company.example`. `node_ip` is an IPv4 address assigned to this server and reachable by workers. `supervisor_host` is the stable DNS name or IPv4 address workers use on TCP 6443. `node_name` defaults to `hakopod-server`. Pod/service CIDRs are 10.42.0.0/16 and 10.43.0.0/16; conflicting host routes are refused. IPv6-only host installation and CIDR migration are outside this installer.

The ingress profile has one controller, pinned to the initial node, with host ports 80/443. Traefik and K3s ServiceLB are disabled. The Service remains ClusterIP; administrative/metrics ports are not published on the host. Ingress changes use a Recreate strategy because one node cannot bind the same host ports during a surge; expect a short routing interruption during a controller replacement. This is a single public endpoint, not HA.

Point `*.app_domain` and requested custom domains at your server/public NAT. Allow inbound TCP 80/443 to this node, and forward those same ports through NAT. Restrict TCP 6443 to administrators and enrolled workers, TCP 10250 to cluster nodes, and UDP 8472 to nodes only (Flannel VXLAN must not be exposed publicly). Keep SSH under your normal controls. The installer enables the K3s network-policy controller and does not claim encrypted pod traffic or hostile-tenant isolation. The dedicated same-node database is not an internet-published service. Local host traffic has the CNI limitations described in the networking documentation.

Dashboard access is explicit:

* `dashboard_mode=ssh` (default): binds 127.0.0.1:3000, origin `http://localhost:3000` (port 3001 from the setup page). Open the printed SSH tunnel and then that exact localhost origin. API binds 127.0.0.1:8080. Use a corresponding SSH tunnel for remote CLI access.
* `dashboard_mode=https`: supply `dashboard_origin=https://console.your-company.example:8443` and `dashboard_port=8443`. The dashboard binds `node_ip` directly with TLS on that separate port. Allow it only to intended operators. The hostname must be outside the application domain. Interactive HTTPS setup now defaults to `dashboard_certificate=letsencrypt`: enter an ACME contact email, point the dashboard hostname at public ingress, and allow inbound TCP 80 for issuance and renewal. No certificate files are needed. The existing HAProxy ingress serves cert-manager HTTP-01 challenges; it does not surrender application ports 80/443 to a second web server.
* `dashboard_certificate=provided` retains the existing certificate option. Supply absolute regular PEM certificate/key files; the private key must have mode 0600/0400 and match a certificate valid for the hostname. HTTPS readiness uses system trust. This mode does not obtain or renew certificates. Renew the copied `/etc/hakopod/dashboard.crt` and `.key`, retain dashboard-user ownership/mode 0400, then restart `hakopod-dashboard`. Existing configurations without the new field retain this behavior and their resume fingerprints.

Automatic dashboard certificates use a separate production Let's Encrypt issuer,
`hakopod-dashboard-acme`, even if application ACME is staging or off. This installs
the pinned cert-manager module when needed. The Certificate and TLS Secret live
in `hakopod-system` as `hakopod-dashboard` and `hakopod-dashboard-tls`. Initial
installation waits up to five minutes for issuance and checks the public trust
chain, hostname, expiry and matching key before starting the dashboard. If DNS
or HTTP-01 fails, fix it and resume with the saved configuration; no successful
HTTPS installation is reported without a certificate.

cert-manager renews the certificate. The installer-owned
`hakopod-dashboard-certificate.timer` checks its Secret every six hours, and on
boot, validates renewed material, atomically switches the certificate/key pair,
and briefly restarts only the dashboard when it changes. It retains the previous
pair on validation or restart failure, keeps at most two generations, and uses
the installation lock to avoid colliding with maintenance. Keep TCP 80 and the
dashboard's DNS pointing at this installation for future renewals. Inspect:

```sh
sudo systemctl status hakopod-dashboard-certificate.timer
sudo journalctl -u hakopod-dashboard-certificate.service --no-pager -n 30
sudo /opt/hakopod/tools/kubectl --kubeconfig=/etc/hakopod/admin-kubeconfig -n hakopod-system describe certificate hakopod-dashboard
```

The feature is implemented in source, not retrofitted into previously published
installer kits. Local tests cover rendering, configuration compatibility,
certificate validation and rotation/rollback; public Let's Encrypt issuance and
renewal still require a dedicated host acceptance run before release.

There is no public API listener or implicitly trusted reverse proxy. Untrusted application origins receive no dashboard credentials. SMTP is disabled unless separately configured. The installer offers optional Google, GitHub and GitLab OAuth inputs before starting services; without credentials those providers stay disabled.

The interactive installer defaults to `acme=production` for Let's Encrypt application HTTPS and asks for a contact `acme_email`; it requires public DNS and reachable port 80. The included example deliberately sets `off` for a safe review/test configuration: that choice keeps cert-manager off unless automatic dashboard certificates are enabled, and public applications initially use HTTP until TLS is configured. `staging` installs pinned cert-manager plus a staging ClusterIssuer; its test certificates are **not browser-trusted**. The email is an ACME contact, not a Hakopod owner identity. HTTP-01 handles individual names; no wildcard DNS-01 automation is installed. Inspect actual issuer/certificate Ready conditions in Hakopod. cert-manager renews application certificates it manages. Local automated tests explicitly disable issuance.

`storage=false` is the default. When enabled, the separately pinned local-path module supplies node-local application volumes under `/var/lib/hakopod/application-volumes`; these use Delete reclaim and are not replicated backups. In managed database mode, platform PostgreSQL uses its own static 20 GiB PV with Retain regardless of this option. The static PV's declared size is scheduling metadata, not a filesystem quota. Database data stays under `/var/lib/hakopod/postgres` on the initial node.

## PostgreSQL selection

`database_mode` defaults to `managed`: install one dedicated PostgreSQL 17 pod
inside the new K3s cluster. Its data, namespace, password and storage remain
installer-owned. No PostgreSQL server package is installed on the host.

Choose `local` for an existing server reachable by loopback TCP, or `external`
for a remote PostgreSQL service such as RDS. These modes install only missing
PostgreSQL client tools and create no PostgreSQL pod, namespace, PV or host
server. The operator supplies an existing dedicated database and a password
for its owner role. Supported server majors are 14 through 18. First-install
checks require a writable primary, CONNECT and public-schema USAGE/CREATE,
the public default schema, and an empty public schema. System databases and
unrelated application schemas are refused. No database, role or existing
application data is deleted or overwritten.

Store the connection URI in a root-owned mode 0600 or 0400 file, then set:

```json
{
  "database_mode": "external",
  "database_url_file": "/root/hakopod-database-url",
  "database_ca_file": "/root/rds-ca-bundle.pem",
  "install_docker": false
}
```

These are additions to the normal installer JSON, not a complete configuration.
The interactive flow also accepts hidden URI input and immediately writes it
to a private temporary file. Percent-encode reserved characters in the username
and password. Never put a connection URI or password in a shell command or
JSON field; the installer accepts only the protected file path.

External connections require `sslmode=verify-full`; the hostname must match
the server certificate. Supply `database_ca_file` for a private/RDS CA, or use
system trust roots. The installer copies a supplied CA into its own state and
rewrites the protected runtime URI. Local mode requires an explicit password
and a loopback TCP endpoint such as `127.0.0.1`; Unix-socket and OS peer-auth
connections are not supported by the isolated API service. Remote IAM token
rotation, automatic RDS creation and replica management are outside this
installer; moving an external database to the managed pod is described below.

Database probes are read-only, time-bounded and redact server diagnostics.
Connection success does not prove that a host `pg_dump` is new enough for
backups: install a compatible client from a trusted distro repository and run
a restore drill before enabling management backups against an external server.

### Move an external database to the managed pod

`installer/relocate_database.py` moves a completed `external` installation to
`managed` without reinstalling. Run it from the installer kit on the server:

```sh
sudo python3 installer/relocate_database.py --to managed --plan /root/hakopod-relocate-plan.json
sudo python3 installer/relocate_database.py --to managed --apply-reviewed-plan /root/hakopod-relocate-plan.json
```

The plan only reads; apply accepts it for 30 minutes. Apply creates the managed
pod as a fresh managed install would, stops the API, dashboard and maintenance
services, copies the database with the pinned PostgreSQL 17 `pg_dump` and
`pg_restore`, compares every table's row count, then switches `database-url`,
`api.env`, `config.json` and the installation marker. The external database is
only read and remains the rollback. See
[Move the management database to the managed pod](../docs/installation-maintenance.md#move-the-management-database-to-the-managed-pod).

## Runtime limits and credentials

| Component | Default hard limit | Runtime settings |
| --- | ---: | --- |
| K3s service | 2048 MiB | Go soft target 1536 MiB, 2 processors, max 50 pods, pod logs rotate at 20 MiB x 3 files |
| API + reconciler | 256 MiB | Go soft target 192 MiB, 2 processors, one process |
| Dashboard | 320 MiB | One Node process, 192 MiB JS heap, request/header timeouts |
| PostgreSQL | 256 MiB | shared_buffers 32 MiB, 30 connections, work_mem 2 MiB |
| HAProxy | 256 MiB | 2 threads, max 1024 connections, Go soft target 160 MiB |
| Optional cert-manager | 384 MiB total controllers | 2 concurrent challenges; solver 64 MiB each |

systemd limits are hard limits on each service cgroup; pod limits apply separately. Go/Node soft targets are not RSS promises. OOM events cause restarts and require reducing load or increasing the reviewed caps. The installer does not run builders, Prometheus, Grafana, Redis or a queue service. Docker Engine is installed only when explicitly requested. Optional application images have their own explicit resource requirements.

The API can read Kubernetes pod logs: a read-only ACL (read and traverse only, with a default ACL so new pods inherit it) on `/var/log/pods` and traverse permission on `/var/log` are applied after K3s is ready, which needs the `acl` package. Masked historic logs live in `/var/lib/hakopod/app-logs` (owner `hakopod-api`, mode 0700), the only writable path the API unit has besides backups. `--upgrade` applies the same ACL, directory and unit change; a K3s restart (for example a reboot) is what activates the new 20 MiB log size, and the upgrade does not force one.

API and dashboard run under separate non-login users. Only the API receives the protected Kubernetes admin kubeconfig; the management process is privileged within its dedicated cluster. Applications receive no cluster credentials. Database credentials and setup/auth keys use the server's protected-file inputs. A root-only canonical database URL supports resume; the API receives a separate mode 0400 copy. Root-owned EnvironmentFiles supply cookie-encryption secrets. Files are never written into the dashboard client bundle or printed by the installer. Logs do not include generated secret bodies; the dashboard launcher does not log request URLs that might contain OAuth codes.

After health checks pass, the installer prints the dashboard address and a command to privately read `/etc/hakopod/secrets/setup-token`. Enter this proof in setup and choose your own name, email and password. The installer never runs legacy machine-owner bootstrap, selects an owner email or invents a password. After the first owner exists, the API enforces completed setup. Keep the token private even then.

## Resume, backups and recovery

```sh
sudo bash scripts/install.sh --artifact-dir /path/to/original-artifacts \
  --config /etc/hakopod/config.json --resume
```

A lock prevents concurrent installation. The marker records a random installation ID and a fingerprint of configuration, pins and verified artifact bytes. Moving identical artifacts does not change their identity. Changed config, versions or artifacts are refused; **resume is not an upgrade or configuration-management command**. Each external step checks its own result and owned resources. Incomplete Kubernetes/Helm creation is retried; Helm refuses foreign resource ownership. An established secret set is never regenerated during resume. Restore missing secrets from backup. The installed dashboard certificate/key are preserved on resume, including operator renewals; original temporary input files are no longer required once those copies exist. Database URL and CA copies are bound to the marker by SHA256; their saved copies are used on resume and their original input paths may be gone. Editing saved database credentials or trust roots requires a separate reviewed rotation procedure, not `--resume`. A failure retains diagnostics/state and says what to inspect; it does not roll back by deleting data.

Use `systemctl status hakopod-k3s hakopod-api hakopod-dashboard` and `journalctl -u <service>` locally. A management outage does not put existing application traffic through the API/database. API writes and new reconciliation stop if PostgreSQL fails; existing K3s workloads continue subject to node/network health. K3s/node loss on this single server affects both apps and management. The database is single-node and does not become highly available merely by adding workers.

Back up PostgreSQL consistently (`pg_dump` or a tested physical backup), `/etc/hakopod` including all secrets and the marker, and K3s data/encryption material in `/var/lib/hakopod/k3s`, using the upstream K3s backup procedure appropriate to its SQLite datastore. Keep the original artifacts and checksums. A raw live filesystem copy is not a tested PostgreSQL backup. Auth-encryption key loss prevents recovery of encrypted authentication state; rotating it by replacing the file is unsupported. Restore drills on a disposable supported Linux host are required before relying on backups. The installer never deletes retained DB storage or attempts an automatic uninstall.

## Verification record

Automated checks live in `installer/test_installer.py`. The separate `release/smoke-installer.py` runs the actual packaged dashboard/Go CLI on a disposable memory-limited Linux container, on both architectures when emulation is available. It never mounts the host Docker socket or runs installation on macOS. Test reports distinguish archive/config/runtime verification from full host installation. **A full systemd/K3s host install, reboot/recovery drill and public ACME issuance must be verified on disposable supported Linux hosts before claiming production support.** Cross-compilation and a container smoke are not evidence of those behaviors.

The JSON setting `deployment_mode` accepts `self-hosted` (the default) or
`managed-cloud`. The interactive installer asks for this first. The chosen mode
is written to the server's `HAKOPOD_DEPLOYMENT_MODE` environment variable; its
operator TOML equivalent is `[server] deployment_mode`. Applications, dashboard
roles and licenses cannot change or override this server setting. Self-hosted
installations may run on cloud VMs whose administrator controls ingress ports.

In self-hosted mode, an administrator can provision any available non-platform
TCP ports from 1 through 65535. Set `public_tcp_ports` to an explicit JSON array
such as `[587, 12345]`, or use the interactive prompt, with at most 256 ports.
Empty is the default. The plan lists the chosen ports, and preflight refuses
conflicts before installation. The installer provisions matching HAProxy ports
and the API allowlist; firewall rules remain operator-owned. Applications still
need reviewed `public_tcp` listeners and never provision additional ports
automatically.

Managed-cloud mode rejects nonempty `public_tcp_ports` and skips the public TCP
prompt. It does not expose public TCP; private service-to-service TCP remains
available. For a later mode change, remove public TCP listeners while still
self-hosted and wait for their removal to succeed, then clear the allowlist and
change the server mode. Startup refuses leftover managed listeners or
unacknowledged removals. Changing an environment variable does not itself close
host ports or cloud firewalls. The installer's `--resume` continues to require
the original configuration; it is not a way to change deployment mode.

Public SMTP servers, SFTP and custom public protocols belong on self-hosted
installations, including customer-owned BYOC. A shared SMTP gateway is outside
Hakopod Cloud's scope. See [product modes](../docs/product-modes.md),
[public TCP](../docs/public-tcp.md) and [SMTP migration](../docs/smtp-migration.md).

## Optional OAuth login before startup

Interactive installation asks whether to configure Google, GitHub and GitLab
login. For each selected provider, enter its client ID and either a protected
client-secret file or hidden client-secret input. The prompt displays the exact
callback URL to register with the provider. These clients serve existing users
and invited users; configuring them does not open public self-hosted signup.

For unattended installation, add provider entries to the installer JSON:

```json
{
  "oauth": {
    "google": {"client_id": "your-client-id", "client_secret_file": "/root/google-oauth-secret"},
    "github": {"client_id": "your-client-id", "client_secret_file": "/root/github-oauth-secret"},
    "gitlab": {"client_id": "your-client-id", "client_secret_file": "/root/gitlab-oauth-secret"}
  }
}
```

Each input secret file must be an absolute regular file with mode 0400 or 0600.
Existing `HAKOPOD_GOOGLE_CLIENT_ID`, `HAKOPOD_GOOGLE_CLIENT_SECRET_FILE` (or
`HAKOPOD_GOOGLE_CLIENT_SECRET`) environment values are also supported; substitute
`GITHUB` or `GITLAB` for the other providers. Do not specify both a secret and its
file. Preconfigured providers are not prompted again. Secrets never appear in
process arguments, the printed plan or installer JSON. Provider secrets are
copied into `/etc/hakopod/secrets/oauth-<provider>-secret`, readable only by the
API service account, and referenced by root-private `/etc/hakopod/oauth.env`.
The dashboard service receives no OAuth client secrets. Resume preserves this
installed OAuth environment and secret files, including operator rotations.
Use `/etc/hakopod/config.json` to resume after temporary prompt files are removed.

### Serverless HTTP activation

New installations bind the API process's separate activation listener to
`node_ip:8082`. Keep TCP 8082 reachable only from your cluster nodes/pods; public
requests continue through HAProxy on 80/443. It is not a second management API.
Existing upgrades retain their environment and need explicit activation before
serverless plans are available. See [serverless setup](../docs/serverless.md).

### Managed Actions runner sandbox

Managed Actions is an optional Pro module. See [the setup and lifecycle guide](../docs/managed-actions.md). Run `sudo python3 ./installer/modules.py managed-actions` from the verified installer kit for your installed release during a maintenance window; it restarts K3s and does not change the default workload runtime. Additional K3s agents can run runner pools after the server adopts them; see [Additional runner nodes](../docs/managed-actions.md#additional-runner-nodes).

## Managed database controllers

The installer kit carries a `deploy/database-controllers` bundle. Release
packaging renders PostgreSQL, Redis, MySQL, MongoDB and ClickHouse controller
sources with pinned checksums and image digests. Qualified releases also render
Vitess and Oracle Free only when retained native evidence, exact source
compatibility records, compiled gates and image identities all agree. MyDuck
has no separate controller payload, but packaging applies the same retained
runtime-evidence gate. Use the bundle from the same release as the installed
server. Building that bundle requires
PyYAML on a Linux build host and `HAKOPOD_REDIS_CONTROLLER_IMAGE` naming the
separately qualified credential/TLS-safe Redis image. The builder downloads and
checks the pinned Helm binary itself. Controller installation uses only Python,
kubectl and the packaged JSON; it does not download charts or install Python
packages on the target host.

The release inventory requires the static `mysql.json` payload and rejects
missing or unexpected controller files. That payload installs the pinned MySQL
controller with debug logging set to `0`, automatic password storage disabled
and no extra helper containers. Use the existing reviewed module workflow for
production installation. Installing the controller satisfies one MySQL
admission prerequisite; creation also requires the current pin, a healthy
rollout, required permissions and valid placement and capacity. It does not by
itself qualify MySQL or enable Cloud admission.

The ClickHouse payload is `clickhouse.json`. It installs the pinned Altinity
operator and its CRDs; database creation supplies the data and Keeper members.
Admission verifies controller ownership, image, readiness and permissions.
Sandboxed workers also need the [dedicated runtime](#optional-clickhouse-sandbox)
before creation. Installing the controller does not configure that runtime or
reserve database capacity.

Vitess remains behind a compiled release gate. Enabling that gate requires
native qualification records matching the current source and exact runtime
images; packaging stops when those records are missing or stale. An enabled
Vitess payload contains eight CRDs. Hakopod creates a separate,
namespace-scoped operator for each Vitess database; this module does not install
a shared Vitess controller. A kit that omits Vitess cannot enable it. The
alpha.55 runtime passed its five native cases and the official HTTP workflow;
ARM64 remains unqualified.

For PostgreSQL, Redis, MySQL, MongoDB and ClickHouse,
`scripts/install-database-controllers.sh` (served at
`https://hakopod.com/scripts/install-database-controllers.sh`) downloads and
verifies the matching kit, checks capacity, and runs the plan and apply steps
below in one command; see
[Install the database controllers](../docs/managed-databases.md#install-the-database-controllers).

From the matching extracted installer kit on a completed installer-owned host:

```sh
sudo python3 installer/modules.py managed-databases \
  --engines postgresql redis mysql mongodb clickhouse vitess \
  --plan /root/hakopod-database-controllers-plan.json
```

Review the file's cluster identity, existing resource identities, controller
images, replicas, node selectors and each container's requests and limits.
MongoDB requires a ready schedulable AMD64 node. Controller resources
are additional to the database/application reservations. Check taints and total
capacity before accepting the plan; a ready node alone is not a reservation.
Then apply that exact plan within 30 minutes:

```sh
sudo python3 installer/modules.py managed-databases \
  --engines postgresql redis mysql mongodb clickhouse vitess \
  --apply-reviewed-plan /root/hakopod-database-controllers-plan.json
```

A different bundle, cluster or existing object invalidates the review. Existing
resources must carry this installation's ownership label. A controller installed
outside this module is not adopted automatically, including a controller from a
development installer. Such installations need an explicit ownership/migration
review. Failures stop
without deleting already installed objects; prepare a fresh plan to resume.

Use the new release kit for a controller upgrade and review its changes. Normal
API/dashboard maintenance does not upgrade controllers. Keep the prior kit and plan. Controller changes
may affect active databases; take required database backups and use an operator
maintenance window. A rollback of an API binary is not a controller rollback.

These commands install controller infrastructure only. They do not create or
resize databases, delete volumes, change node runtimes, enable Cloud admission,
or establish native acceptance. `scripts/install-development-*` remain confined
to the named development cluster and are not the shipped installation path.
Vitess requires evidence from the retained qualified release, a complete passing HTTP
recovery report, an exact compatibility review for the installed release,
completed package checks and the compiled release gate. Oracle Free uses an
engine-owned workload plus its scoped operator payload; its retained native
evidence, source compatibility record, images and compiled gate must agree.
Oracle Enterprise and Data Guard have a source implementation, but deployment
remains disabled pending licensed native acceptance of the hardened controller
and customer image. Public database endpoints are not included in this installer.

## Optional ClickHouse sandbox

Self-hosted installations may use the ordinary native runtime. To prepare the
dedicated ClickHouse gVisor profile on the installer's single local K3s node,
review a separate runtime plan:

```sh
sudo python3 installer/clickhouse_runtime.py \
  --plan /root/hakopod-clickhouse-runtime-plan.json
sudo python3 installer/clickhouse_runtime.py \
  --apply-reviewed-plan /root/hakopod-clickhouse-runtime-plan.json
```

The apply step restarts K3s and can interrupt workloads. It checks the pinned
runtime archive, preserves the existing default and Actions configuration,
waits for a fresh kubelet heartbeat, verifies the generated handler and only
then attests the node. Existing runtime bytes are not overwritten. Multi-node
or externally managed clusters require their own reviewed node rollout.

After native acceptance, enable `clickhouse_sandbox = true` in the operator's
versioned `[server]` TOML configuration and restart only the API as appropriate.
The helper deliberately does not edit operator settings or enable admission.
This profile disables Systrap syscall patching so ClickHouse can keep its own
executable integrity checks enabled; it does not permit tenant-selected runtime
flags. Other database controllers remain on their configured runtime.
