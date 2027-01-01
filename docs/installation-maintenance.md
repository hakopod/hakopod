# Self-hosted installation maintenance

Infrastructure includes API logs, Setup and Updates for the installation owner.
These routes also enforce owner access in the API. Cloud users do not receive
these controls. Ordinary administrators, scoped keys and CLI credentials cannot
use the host-maintenance API.

This work adds the upgrade protocol after alpha.4. Alpha.4 itself only supports
resuming the same installation. Do not use `--resume` to upgrade or edit its
saved configuration to force a different release.

## Upgrades

Once a release with upgrade support is published, download its bootstrap and
review the upgrade before running it:

```sh
curl --fail --location --proto '=https' --tlsv1.2 \
  https://hakopod.com/scripts/installer.sh -o installer.sh &&
sudo sh installer.sh --upgrade --version RELEASE_VERSION
```

Use an actual published version without `v`. Keep `&&` between the download and
execution so a failed download cannot run an older local copy. If the website is
unavailable, download `installer.sh` from the same tagged release's official
GitHub assets instead.

Without `--version`, the bootstrap discovers the newest complete stable GitHub
release (or a prerelease when no stable release is available). It does not choose
an intermediate upgrade automatically. `--upgrade` cannot be combined with
`--resume` or `--config`.
It asks for `upgrade RELEASE_VERSION`; `--yes` accepts that plan unattended.
`--dry-run` verifies the installer kit and checksummed compatibility manifest
against the installed version without stopping services. Older kits without a
read-only compatibility check cannot report a successful dry run. Server and
dashboard artifacts, installed runtime and backups are checked by the actual
upgrade, without first downloading a duplicate copy in the bootstrap.

Releases support only explicitly tested source versions. An unsupported upgrade
lists the accepted sources. New helpers also use the bounded release check to
suggest a verified next step when one is found; a suggestion never bypasses the
normal confirmation or compatibility checks. For example, alpha.34 can reach
alpha.38 through alpha.36, as declared in those published manifests:

```sh
sudo sh installer.sh --upgrade --version 0.1.0-alpha.36 &&
sudo sh installer.sh --upgrade --version 0.1.0-alpha.38
```

The guidance and dry-run improvements apply to newly packaged bootstraps and
helpers; previously published release assets remain unchanged.

New installs include `hakopod-maintenance`, a root-owned service accessible only
through a local Unix socket. The API service can request fixed log/status/upgrade
operations; it cannot choose a shell command, unit, repository or download URL.
On alpha.4, a supported bootstrap upgrade installs this service before starting
the new dashboard. The upgrade itself never replaces a running maintenance helper,
Node or Helm. A command-line upgrade does that in a separate step right after it; see
[update the runtime](#update-the-runtime).

Updates checks the official GitHub release API and caches results for 15 minutes.
Stable installs stay on stable releases; alpha installs include prereleases.
Checks inspect at most 30 release records and eight candidate manifests, newest
first, within the current major/minor series. A release must provide an
`upgrade.json` compatibility manifest and checksummed binary/dashboard assets.
The manifest must explicitly name the installed source version and the installed
runtime pins (Node, Helm, K3s and helper). The updater also checks installed K3s
and the retained Helm/Node download checksums. A release can name several runtimes,
so an installation with an older runtime can still upgrade. If a release does not
name the installed one, the check says so and nothing is stopped. A network failure
is shown as unavailable.

The upgrade:

1. Takes the installer lock, verifies ownership and compatibility, and downloads
   release files from the fixed Hakopod repository over HTTPS with size/time bounds.
2. Checks SHA256SUMS, archive paths, version and dashboard runtime. It requires
   3 GiB free for backup/staging and 2 GiB on the release filesystem.
3. Stops only the API and dashboard, then writes a PostgreSQL custom-format dump
   and an archive of `/etc/hakopod`. Backups remain root-only under
   `/var/lib/hakopod/maintenance/backup-*`. The dump is bounded by available disk
   space, with an 8 GiB ceiling; larger installations need a manual upgrade.
4. Atomically switches the release symlink and starts the new API and dashboard.
   It checks database readiness and the actual local dashboard listener, including
   certificate verification for HTTPS installs.
5. Records progress outside the API process so the dashboard can reconnect after
   restart. The header shows a link when an eligible update is available.

Application containers, K3s, PostgreSQL's server version, accounts and secrets are
preserved. Checksums over HTTPS establish consistency with the repository release;
they are not independent release signatures. Releases must be published by the
trusted Hakopod maintainers.

After a kill, a power cut or a crash during `installer.sh --upgrade`, the API and dashboard
can stay stopped. Run the same command again. If it says that the release is installed
already, the switch has happened: run `sudo sh installer.sh --update runtime`, which also
starts the API and dashboard. Do the same after a crash during an upgrade from the
dashboard. To return to the old release before the switch instead, run
`sudo systemctl restart hakopod-api hakopod-dashboard hakopod-maintenance`.

If failure happens before the switch, the updater attempts to restart the old
management services. After the switch, new migrations may already have committed:
it reports that administrator recovery is needed and does not automatically run
older binaries or restore a database. Inspect:

```sh
sudo systemctl status hakopod-maintenance hakopod-api hakopod-dashboard
sudo journalctl -u hakopod-maintenance -u hakopod-api -u hakopod-dashboard --since -15min
```

Retain backups and verify a restore on a separate machine. Do not rerun setup or
remove application volumes to recover a management-service failure.

A readiness failure can occur after the new release has already started. The
failure details report API and dashboard readiness separately; an active systemd
service alone does not establish HTTP or PostgreSQL readiness. Check the current
release with `readlink /opt/hakopod/current` before attempting another upgrade.

Older helpers, including alpha.10, checked HTTPS against
`/etc/hakopod/dashboard.crt` even when Let's Encrypt certificates were served from
`/etc/hakopod/dashboard-tls/current/dashboard.crt`. That can report an upgrade
failure while the dashboard and API remain operational. The updated check uses
the same configured certificate generation as the dashboard, retaining hostname
and certificate verification. Do not disable TLS verification or rerun setup to
work around this error. [Update the runtime](#update-the-runtime) to replace the
installed helper.

Release builders list candidate source versions in `release/upgrade-paths.json`.
Tagged releases refuse to build without an explicit policy entry, preventing an
accidentally omitted upgrade list from silently shipping again.
Packaging puts that list into `upgrade.json`; publication then requires a native
host report for every source and database mode, including amd64 and arm64 managed
database installations. Each case installs the published source, upgrades using
the candidate bootstrap helper, and verifies the retained account/session,
registry metadata, secret values, backups and a running workload. Only candidate
release-download URLs are replaced with local, checksummed artifacts because the
target is not public yet. Systemd, Kubernetes, PostgreSQL and binary switching are
real. Fresh-install evidence alone cannot authorize an advertised upgrade.

Alpha.9 shipped an empty compatibility list. Attempting an upgrade to it stops
before management services or application data change. Use a newer release whose
manifest names your installed version, rather than bypassing the check. The
installed version is the target of `readlink /opt/hakopod/current`.

### Update the runtime

Hakopod runs on Node, Helm, K3s, HAProxy, cert-manager, PostgreSQL and a privileged
maintenance helper. Each release pins the versions it was built with. An upgrade
replaces only the API and dashboard, so newer versions of the rest need these steps.

`installer.sh --upgrade` updates Node, Helm and the helper itself, after the upgrade
has finished. If that step fails, the upgraded Hakopod keeps running with the old
runtime and the command to retry is printed.

An upgrade from the dashboard does not. Updates then shows a note until you run this
on the server, with `installer.sh` downloaded [as above](#upgrades):

```sh
sudo sh installer.sh --update runtime
```

The other parts are separate because each interrupts something. The upgrade and the
runtime update list the ones that have a newer version or an unfinished update:

| Command | What it interrupts |
| --- | --- |
| `sudo sh installer.sh --update runtime` | The dashboard restarts. The API, K3s and applications keep running. |
| `sudo sh installer.sh --update k3s` | Kubernetes stops answering for about a minute. Running applications keep serving, but nothing new starts. On a slow or busy server public traffic can stop until K3s is back, and Kubernetes can restart applications that do not answer it in time. Choose a quiet moment; an overloaded server is refused. The cluster's DNS pod is replaced too. |
| `sudo sh installer.sh --update ingress` | Public HTTP, HTTPS and TCP traffic stops while HAProxy is replaced, and open connections close. This took 25 seconds in a normal test and 107 seconds on an overloaded server. |
| `sudo sh installer.sh --update cert-manager` | New certificates wait. Certificates in use stay valid. |
| `sudo sh installer.sh --update database` | The API and dashboard stop for up to a minute. Only for the PostgreSQL pod that Hakopod manages; application databases are not touched. |

These are the times when all goes well. If the new version does not start, the command
waits before it returns to the old one: in tests public traffic then stopped for about four
minutes with HAProxy, and the API for about three with PostgreSQL.

Run `runtime` first; the others need its helper. Each command:

- uses the installer kit of the installed release, checked against `SHA256SUMS`, and
  the versions pinned in it. It never changes the Hakopod version.
- says what it interrupts and asks you to type `update` and the name. `--yes` accepts
  that; `--dry-run` changes nothing and lists the parts with a newer version.
- downloads and checks first, then makes the change and checks the result. If a check
  fails, it puts the previous version back and says so.
- does not restart applications itself.

**Ctrl-C and a closed terminal** do not leave the server half changed. The command says
that it stops, puts the previous version back and then ends, which can take a few
minutes. Pressing Ctrl-C again does not shorten that. Two exceptions finish the change
instead: HAProxy and cert-manager once Helm has started, because Helm refuses every later
change when it is cut off, and `--upgrade` once the new release starts.

**After a kill, a power cut or a crash** during an update, run the same command again. It looks at what
really runs, not only at the files: it starts K3s, the API, the dashboard or the helper
if they are stopped or still run the old version, returns an unfinished Helm change to
its last working version, and then completes the update. If the new version does not
start, it returns to the previous one. "Another Hakopod installer, module or upgrade is
running" means that a command of the killed update is still finishing; retry after a few
minutes. A kill can leave folders named `hakopod-*` in `/tmp`, which you can delete when
no Hakopod command runs.

After a runtime update the previous Node, Helm and helper stay next to the new ones
in `/opt/hakopod`, with names ending in `.previous`. After a K3s update so does the
old binary, and `/var/lib/hakopod/maintenance/backup-k3s-*` holds a copy of the K3s
datastore from before it. A database update keeps a backup in
`/var/lib/hakopod/maintenance/backup-*`. Remove these when you no longer need them.
Files edited by hand in `/opt/hakopod/maintenance` or `hakopod-maintenance.service`
are replaced; use systemd drop-ins for your own settings.

HAProxy settings saved in the dashboard before the update are kept. Do not save any while
HAProxy is being updated: they can be lost, and the command then says so. Save them again. A
default that you removed can also come back. After a kill, the next run puts back the
settings from before the update, unless somebody changed them since. The new controller reads some
application annotations more strictly; see [HAProxy](haproxy.md#stricter-annotations).
K3s updates cover this server only. Update workers that you joined yourself with the
same K3s version afterwards.

Alpha.105 and older cannot update their runtime. Upgrade first, from the dashboard or
with `installer.sh --upgrade`. Their helper keeps working with newer releases as long
as its own Node, Helm and K3s are unchanged, so do not replace files in
`/opt/hakopod/tools` or `/var/lib/hakopod/downloads` by hand.

### Git and registry credential storage

Older installers could remove `app.kubernetes.io/managed-by=hakopod` from
`hakopod-system` when applying the dashboard ACME namespace. The API then refused
both Git credential reads and registry credential writes. Credentials were still
present; the namespace ownership guard rejected access.

New installers preserve both ownership labels. The updated bootstrap upgrade
repairs the missing label after backing up configuration and the database, using
the installation ID in `/etc/hakopod/installation.json`. It refuses another
installation or manager and uses resource-version checks to avoid racing an
ownership change. It never replaces secrets or encryption keys.

For an existing installation, the verified new installer kit also provides:

```sh
sudo python3 /path/to/verified-installer/installer/credentials.py
```

This repair needs no service restart and changes only the missing namespace label.
Run it from the verified kit: a dashboard upgrade preserves the existing
privileged maintenance helper. Dashboard upgrades through an older helper do not
run this new repair, so use the new bootstrap or the explicit repair command for
an affected host. If the label is already correct, inspect Kubernetes connectivity
and API service permissions; this repair does not bypass access controls.

## Move the management database to the managed pod

An installation created with `database_mode: external` (for example RDS) can
move its management database into the installer-owned PostgreSQL 17 pod. Use
this before stopping or deleting the external server: while it is unreachable
the API answers 503, although applications keep serving.

Run it as root from the installer kit on the server, during a maintenance
window. The API and dashboard are unavailable while the database is copied.

```sh
sudo python3 installer/relocate_database.py --to managed --plan /root/hakopod-relocate-plan.json
less /root/hakopod-relocate-plan.json
sudo python3 installer/relocate_database.py --to managed --apply-reviewed-plan /root/hakopod-relocate-plan.json
```

The plan reads the installation files, the cluster and the external database
through the host `psql` that external mode already requires. It records the
source server version, size and table count, the managed pod's image and
memory cap, any managed objects left by an earlier attempt, the disk needed
(three times the database size plus 1 GiB under `/var/lib/hakopod`) and whether
`installer --resume` stays valid. Apply accepts the plan for 30 minutes and only
while the installation files and the source are unchanged. A plan file is never
overwritten.

Apply then:

1. creates the managed pod, its secret and its static volume at
   `/var/lib/hakopod/postgres`, exactly as a fresh managed install renders them;
2. stops `hakopod-maintenance`, `hakopod-dashboard` and `hakopod-api`;
3. dumps the external database with `pg_dump -Fc` from a short-lived pod that
   uses the pinned PostgreSQL 17 image, so the client is never older than a
   14 to 17 server; credentials reach that pod on standard input only. It
   restores the schema, then the data and indexes, with `--no-owner
   --no-privileges` in single transactions. The `pg_attver` column option that
   newer PostgreSQL 16 minor releases store is rejected by PostgreSQL 17, so
   only those statements are left out, and their count is printed;
4. compares the exact row count of every table on both sides;
5. saves the current `config.json`, installation marker, `api.env`, database
   URL files and CA under `/var/lib/hakopod/backups/relocation-TIMESTAMP/` with
   the dump and `ROLLBACK.txt`, then switches them to the managed database and
   removes the unused external CA;
6. starts the services and waits for API readiness.

Any failure before step 5 starts the services again on the external database
with the original files; the next attempt resets the partial managed copy. A
failure while switching restores the saved files. PostgreSQL 18 servers are
refused because the managed pod runs PostgreSQL 17.

The external database is only read, never changed or deleted. To roll back,
follow `ROLLBACK.txt`; writes made on the managed database after the switch are
not copied back. Delete the external server only after the API has run on the
managed pod and an upgrade backup has completed.

After the move, upgrades back up the managed pod with its own `pg_dump`.
`installer --resume --config /etc/hakopod/config.json` stays valid when the
plan says so; otherwise use maintenance upgrades as usual.

## Optional modules

On releases containing the maintenance helpers, enable node-local volumes with:

```sh
sudo python3 /opt/hakopod/maintenance/modules.py storage
```

This installs the pinned provisioner and default `hakopod-local-path` storage
class. It refuses foreign resources or another default class. Pending claims
without an explicit storage class can then bind. Local volumes stay on their
node; they are not replicated storage or backups. PostgreSQL's installer-owned
static volume is separate and unchanged.

For automatic certificate management:

```sh
sudo python3 /opt/hakopod/maintenance/modules.py cert-manager
```

The module installs the pinned cert-manager chart and refuses foreign ownership.
Create an issuer under Infrastructure > Certificates. Start with Let's Encrypt
staging before production. HTTP-01 requires public DNS pointing at the host and
inbound port 80. Local `.test` or `.localhost` names cannot receive public ACME
certificates. Installing the controller does not itself configure a public issuer.

For alpha.4 without these helpers, use the optional modules from a verified
installer kit with an explicit kubeconfig/context, or have the operator add a
storage provisioner. Do not modify the saved resume fingerprint. Optional module
state is recorded separately in `/etc/hakopod/modules.json`.

## SMTP listener readiness

Infrastructure > Setup shows the configured helper and its installation steps.
SMTP and combined HTTP/listener checks require the digest-pinned probe helper.
New releases publish a prebuilt amd64/arm64 image from `Dockerfile.probe`; copy
its complete reference from the release's `probe-image.txt`. Older releases
without that asset require a local build. See the verification and systemd steps
in [listener readiness](readiness.md#helper-installation).
The image remains an operator setting, not an application-controlled executable.
Review the deployment again after restarting the API with the configured image.

## API logs

The log view reads only `hakopod-api.service`, at most 200 recent entries and
512 KiB per request, with a five-second journal deadline. It refreshes every
five seconds while visible and unpaused. Credential-related entries are omitted;
this is defense in depth, not a promise to recognize arbitrary secret text.
Do not log credentials in application code. Setup tokens, environment files,
arbitrary journals and host paths are not exposed by this endpoint.

## Verification

The implementation has unit/integration coverage for owner and Cloud boundaries,
log response limits, storage preflight, version/channel selection, manifest and
runtime checks, failure before and after the release switch, and concurrent
upgrade rejection. Live upgrade acceptance on an installed source/target release
is still required before populating a release's compatibility manifest.

### Direct-process log fallback

If the maintenance socket cannot be reached, self-hosted APIs return the last
200 captured structured log entries from the current process instead. This also
works for a local macOS development server without systemd. The dashboard labels
the source and buffer start time; restarting the API clears this history. The
buffer retains at most 2 KiB per entry, omits input records larger than 8 KiB,
and applies credential filtering before retention. It captures API/worker logs
sent through the standard Go logger, not arbitrary subprocess stderr or earlier
processes. Credential filtering is defense in depth, not a guarantee against
all possible secret text. Host logs remain the recovery path for startup failures.

The same self-hosted installation-owner authorization applies to both sources.
Cloud does not expose this view or allocate the buffer. Journal history resumes
when the maintenance service becomes reachable. Updates and other privileged
maintenance actions still require that service; the fallback cannot perform them.

### Querying API logs

Infrastructure > API logs uses the same explorer as service logs: time-window
and SQL-like filters, a histogram of sampled matches, entry inspection, wrapping,
copy and JSONL download. Queries are evaluated by the existing bounded Go
`logquery` parser, never a database or shell. For example:

```sql
severity >= ERROR AND message ILIKE '%timeout%'
```

The owner-only `POST /api/v1/installation/logs/query` accepts `query` (up to 4096
characters), `since_seconds` (1–86400) and `limit` (1–200). Filters run over at
most the latest 200 available journal or process-buffer records. Increasing the
time window does not retrieve older journal pages. The histogram counts all
matching sampled entries before the result limit; selecting a bucket narrows the
loaded results. Invalid timestamps are excluded with a visible warning.

New process records use structured JSON, exposing levels and fields such as
`json.status` when emitted. Earlier slog text records expose their explicit
`level` field; arbitrary prose is not assigned a guessed severity. API logs do
not show pod/container controls. The source column identifies `journal` or
`process`; the latter resets with the API. Live refresh polls every five seconds
while the page is visible, and Query mode pauses automatic refresh. This is not
an unbounded stream or a retained logging service.
