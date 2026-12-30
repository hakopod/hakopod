# Managed Actions on cloud VMs (design)

Status: step 1 (AWS) and the AWS half of step 4 (runner images and a stopped
warm pool) are implemented, and launches, standbys and image builds have been
run against a real AWS account; see "Run jobs on AWS VMs" in
[managed-actions.md](managed-actions.md).
GCP, Azure and step 4 are design only. Where the implementation settled a
detail differently from the first draft, this document now describes what was
built.

Managed Actions runs each GitHub job in a single-use runner pod on the
installation's own nodes. That caps concurrency at whatever the cluster can
hold, and Docker jobs run inside gVisor with its known limits. This design adds
a second place to run a slot: a single-use VM in the customer's AWS, GCP or
Azure account, on spot capacity by default. Everything up to "start the runner"
stays as it is.

## What stays the same

- Demand: verified `workflow_job` deliveries wake a pool, and
  `scaledActionsReplicas` sizes it exactly as for pods (`replicas` is the
  maximum, `idle_seconds` and `min_replicas` keep their meaning).
- Registration: a slot's identity is persisted before GitHub is called, the
  control plane requests one JIT configuration per slot, and cleanup removes the
  GitHub runner by its recorded ID.
- Slot phases (`intent`, `starting`, `idle`, `busy`, `cleanup`), entitlement
  checks and drain behaviour. A VM slot is just a slot whose runtime is a VM.
- Licensing: this is part of `managed_actions` (Pro). There is no separate flag.

GitHub only in the first version. GitLab and Bitbucket keep using pods.

## Configuration

Cloud access belongs to the installation, not to an application. An
administrator defines capacity under `/api/v1/settings/actions-capacity` (CLI:
`hakopod actions capacity`; a dashboard page is still to come). The setting holds
no credential, only identifiers, so it is stored as plain JSON in the
installation settings, with an optimistic revision and an audit event on every
change:

```toml
[[capacity]]
name = "aws-spot"
cloud = "aws"
region = "eu-central-1"
role_arn = "arn:aws:iam::123456789012:role/hakopod-actions"
external_id = "generated-by-hakopod"
subnet_ids = ["subnet-0abc"]           # egress to GitHub required, nothing inbound
security_group_ids = ["sg-0abc"]
instance_types = ["c7i.xlarge", "c6i.xlarge", "m7i.xlarge"]
architecture = "amd64"
spot = true                             # false = on-demand only
disk_gib = 100
max_instances = 20                      # hard ceiling across all pools, standbys included
environments = ["shop/production"]      # project/environment pairs, or "*"
image = "runs-on-full"                  # or hakopod-minimal, ami-..., resolve:ssm:/...
warm_pool = 0                           # stopped standbys, 0-50
```

Hakopod's own AWS identity (environment keys, a web identity token or the
EC2 instance role; no shared config files) assumes
`role_arn`. The installation's external ID is generated on the first read of
the setting; a capacity may name its own instead. The API also returns the
installation ID, the value of the `hakopod-installation` tag. A capacity that a
pool or a live slot still names cannot be removed.

GCP takes a project, zone list, network/subnetwork and a service account
(Workload Identity Federation or a key); Azure takes a subscription, one
resource group, a subnet and a service principal. Hakopod ships a Terraform
snippet per cloud that creates exactly the role it needs:

- AWS: `ec2:CreateLaunchTemplate`, `DeleteLaunchTemplate`, `CreateFleet`,
  `RunInstances`, `CreateTags` on create only, `Describe*`,
  `TerminateInstances` conditioned on the `hakopod-installation` tag,
  `ssm:GetParameters` on Canonical's public parameters, and
  `iam:CreateServiceLinkedRole` for the fleet and spot service roles. Warm
  pools and `hakopod-minimal` add `StartInstances`, `ModifyInstanceAttribute`,
  `GetConsoleOutput`, `CreateTags` (only the slot, pool and pool-state keys),
  `CreateImage`, `DeregisterImage` and `DeleteSnapshot`, all conditioned on the
  installation tag (`aws:RequestTag` for the image and snapshot `CreateImage`
  creates). No `StopInstances`: standbys power themselves off. No
  `iam:PassRole`: runners get no instance profile. The policy and a Terraform
  snippet are in managed-actions.md.
- GCP: `compute.instanceAdmin.v1` on the project, `iam.serviceAccountUser` on the
  runner's service account.
- Azure: Virtual Machine Contributor and Network Contributor on the one resource
  group, never subscription-wide Contributor.

A pool opts in by naming the capacity:

```toml
[services.ci]
replicas = 10

[services.ci.actions]
organization = "acme"
credential = "github-runner-token"
labels = ["hakopod-spot"]
idle_seconds = 120
capacity = "aws-spot"        # new; omit for pods on this installation
spot_retries = 2             # new; 0 disables automatic reruns
```

`size`, `resources`, `architecture`, `node_name`, `workspace_size_gib` and
`cache` do not apply to VM pools; the capacity decides the machine. Validation
refuses them together with `capacity`, and refuses `capacity` for GitLab and
Bitbucket pools. Release acceptance refuses an active pool whose project and
environment the capacity does not list.

## Slot runtime

`internal/api/actions.go` already talks to its runtime through the
`actionsRuntime` interface (start, phase, delete, save config). A VM pool gets a
second implementation behind the same calls:

| Pod runtime | VM runtime |
|---|---|
| `SaveActionsConfig` writes a Secret | config is sealed with the authentication encryption key into the slot row until launch, then dropped |
| `StartActionsPod` | `Launch`: one instance, tagged `hakopod-installation`, `hakopod-capacity`, `hakopod-pool`, `hakopod-slot`; an instance already tagged with the slot is adopted instead |
| `ActionsPodPhase` | instance state mapped to the same phases (`Succeeded` once it shuts down); `missing` when the cloud no longer has it |
| `DeleteActionsPod` | terminate every instance tagged with the slot |
| `HasActionsConfig` | true only before the first launch, so a vanished VM is never relaunched with a spent configuration |

The VM runtime is chosen per slot from the slot's own configuration, so a pool
moved between pods and VMs still cleans up its old slots. `max_instances` is
checked before a runner is registered and enforced again, under a
per-capacity lock, when the slot reserves its place. A launch that started
nothing (no capacity for any listed type) retires the slot so a fresh one
retries; the instance and its ID are recorded on the slot.

Each cloud is a small package (`internal/actions/vm/aws`, `gcp`, `azure`) with
`Launch`, `State`, `Terminate`, `List(tags)` and `Check`. AWS speaks the EC2
and STS Query APIs over `net/http` (`internal/awsquery`), signed with the core
SDK module already in `go.mod`; adding the `config`, `ec2` and `sts` modules
would change `go.mod`, which requalifies every managed database runtime. For GCP and Azure, plain REST over `net/http` with their token
endpoints is a few hundred lines and avoids two large SDK trees; revisit if it
grows.

Launch details:

- AWS: a throwaway launch template, then `CreateFleet` type `instant`,
  price-capacity-optimized across every listed type and subnet,
  `InstanceInitiatedShutdownBehavior=terminate`, IMDSv2 required with hop limit
  1, an encrypted gp3 root volume, and the image resolved at launch from
  Canonical's public SSM parameter for Ubuntu 24.04. The template is deleted
  right after, since its user data holds the configuration. No client token is
  used: a fleet that started nothing would replay that failure for the token.
- GCP: `instances.insert` with `provisioningModel=SPOT`,
  `instanceTerminationAction=DELETE` and `maxRunDuration` set from
  `timeout_minutes`.
- Azure: `priority=Spot`, `evictionPolicy=Delete`, `maxPrice=-1`.

The instance boots the capacity's image (below). The boot script installs
Docker and the runner release pinned by version and SHA-256 only if the image
lacks them, writes the JIT configuration, runs `run.sh --jitconfig` once and
powers off.
The JIT configuration is delivered in user data. It is single-use and only
registers this one runner, and the VM is destroyed after the job; the
installation's GitHub credential never leaves the control plane.

The VM needs outbound HTTPS to GitHub and nothing inbound. It never talks to
Hakopod, so it works the same for an installation behind NAT.

## Images and warm pool

Measured in us-east-2 on on-demand `t4g.small` (x86: `t3a.small`), from the
launch (or claim) call, on the instance's clock; median [min–max] of three runs
(two on x86). "First job" is an image pull, a shallow `git clone` and reading
the runner's files (about 460 MB on arm64).

| Start | Runner starting | Docker answers | First job done |
|---|---|---|---|
| cold, stock Ubuntu (Docker and runner installed at boot, one run) | 73 s | 74 s | |
| cold, `runs-on-full` | 15.6 [14.7–16.6] s | 25.9 s | 42.8 s |
| cold, `hakopod-minimal` | 24.2 [22.1–42.3] s | 30.5 s | 53.7 s |
| cold, `hakopod-minimal`, 300 MiB/s volume initialization | 21.9 [20.9–36.3] s | 27.6 s | 38.8 s |
| standby, `runs-on-full` | 15.0 [14.9–15.4] s | 19.4 s | 31.9 s |
| standby, `hakopod-minimal` | 15.2 [15.1–19.3] s | 19.8 s | 32.0 s |
| x86 cold, `runs-on-full` | 18.4 s | 30.0 s | 54.1 s |
| x86 cold, `hakopod-minimal` | 50.8 s | 89.0 s | 227.5 s |

The claim itself (tags, two attribute changes, start) takes about 3 s of API
calls, included above. A `hakopod-minimal` build takes about 11 minutes, most
of it waiting for the snapshot.

What the numbers say: most of the gain is the image, and `runs-on-full` wins
or ties every cold launch, so it is the default. A freshly built image is slow
cold because every new volume lazily reads its blocks from the snapshot; the
first launch after a build is the slowest (31 to 42 s to the runner), and x86
is much worse (Docker and containerd took 15 to 18 s each). Provisioned volume
initialization (`VolumeInitializationRate`, about $0.03 a launch at 300 MiB/s
for an 8 GiB snapshot) makes the first job faster but not the runner start. A
standby removes the difference: both images start the runner in about 15 s. So
`hakopod-minimal` is for those who will not boot a third-party image, paired
with a warm pool.

Stage 1, images. A capacity names `image`:

- `runs-on-full` (default): RunsOn's public GitHub-compatible Ubuntu 24.04
  image, looked up at launch by owner `135269210855` and name
  `runs-on-v2.2-ubuntu24-full-<x64|arm64>-*`, newest first, cached an hour.
  Docker and RunsOn's build of the runner (2.338.2 at the time of writing) are
  preinstalled; the runner lives in `/home/runner`. Its root snapshot is
  30 GiB. RunsOn's image repository is MIT licensed and says the images are
  for RunsOn "or for your own usage"; RunsOn's commercial license does not say
  whether it covers them outside RunsOn. managed-actions.md says so to admins.
- `hakopod-minimal`: built in the customer's account by the Actions worker, one
  step per sweep, so a restart resumes it: launch stock Ubuntu with an 8 GiB
  disk and shutdown behaviour `stop`, install Docker, the pinned runner and
  `hakopod-runner.service`, mask unneeded units, power off; `CreateImage` with
  the image and snapshot tagged on creation; wait for `available`; terminate
  the builder; deregister older images of that capacity and delete their
  snapshots, tag-guarded. State lives in `actions_capacity_images`.
- `ami-…` or `resolve:ssm:/…`: the customer's own Ubuntu image.

The boot script is the same everywhere and skips what the image already has.

Stage 2, a stopped warm pool, after RunsOn and Depot. `warm_pool` standbys per
capacity are on-demand instances (EC2 cannot stop a one-time spot instance)
tagged `hakopod-pool-state=standby` and `hakopod-image`. Each boots once with
user data that sets up the runner user, reads the runner directory and starts
Docker, so the stopped EBS volume holds those blocks, then powers off. A job
claims one: a unique index on the slot's `instance_id` decides between
concurrent claims, then `CreateTags`, `ModifyInstanceAttribute` (terminate on
shutdown, then the job's user data) and `StartInstances`. A claimed standby
reads as starting for three minutes so the slot is not mistaken for finished.
If no standby is stopped, the slot launches cold, spot by default.

User data must run again on the standby's next boot. cloud-init runs user data
scripts once per instance, so on every image but `hakopod-minimal` the script
is sent as a MIME multipart document whose `text/cloud-config` part sets
`cloud_final_modules: [[scripts-user, always]]`; cloud-init fetches the new
user data at boot and runs it. Verified on AWS: a standby given new user data
while stopped ran it on its next start. `hakopod-minimal` turns cloud-init's
user-data modules off and runs the plain script from its own unit, which reads
user data over IMDSv2 on every boot.

One worker (an advisory lock) refills pools every 30 seconds within
`max_instances` minus running slots, and terminates standbys of a superseded
image, extras, and any stuck booting or stopping for 15 minutes. Slots reserve
against `max_instances` without counting standbys; the sweep trims extras
instead. The reaper leaves standbys and builders alone.

## Reaper

A worker loop lists instances tagged with this installation and terminates any
that:

- belong to no slot;
- are a second instance for a slot that already recorded another (a lost
  launch response);
- have run longer than `timeout_minutes` plus 15 minutes, idle or not;
- belong to a pool that was removed.

A capacity cannot be deleted while it is in use, and a pool moved to another
capacity drains its old slots through the normal retirement path. Slots in
`cleanup` are not reaped: a draining slot is marked `cleanup` while its job
still runs, and the reconcile terminates the VM once the runner is idle. The VM also
stops its runner after the same time limit on its own.

It also removes GitHub runners whose instance is gone, using the existing
cleanup path. `max_instances` is checked before every launch; reaching it leaves
the slot queued and says so in the pool status.

## Spot interruptions

GitHub does not requeue a job whose runner disappears; it fails with "lost
communication". So Hakopod reruns it:

1. When a slot's instance goes away, ask the cloud why: AWS state reason
   `Server.SpotInstanceTermination`, the GCP `compute.instances.preempted`
   operation, the Azure eviction event. Record the eviction (kept 30 days, shown
   in pool status).
2. Find the job. A `workflow_job` delivery for that slot's runner names it. The
   webhook is only the fast path: otherwise the worker searches GitHub's workflow
   runs for a job whose runner is `hakopod-<slot id>`. There is one search per
   pool, however many VMs were lost, with at most 8 requests per pass, and it is
   saved so the next pass or a restarted server continues it. An idle runner
   ends quietly as "no job was running". Each group of interruptions has 20
   seconds per pass and a search stops after 10, so a slow GitHub delays neither
   other pools nor the alarms. Results are saved even when the time is over.
   Two answers 403 end a search, and a request that Hakopod held back
   because the credential is paused does not count as a failure.
3. Wait. GitHub answers 403 both for a run that is still going and for a missing
   permission, so the worker reads the run first and asks only once it has
   ended. After that a 403 means a refusal. Rate limits are told apart by their
   response headers; response bodies are never read or kept.
4. Look once for a newer run of the same workflow, branch and event. The same
   commit counts as the same work only for push, pull request, merge queue and
   schedule events; others can have other inputs. If there is one, do not rerun: record it for pull requests, raise the
   alarm for other events. If the check fails, try again later.
5. Rerun. One lost job uses `POST /repos/{repo}/actions/jobs/{job_id}/rerun`.
   Several lost jobs of one attempt use
   `POST /repos/{repo}/actions/runs/{run_id}/rerun-failed-jobs`, because GitHub
   refuses a second job rerun after the first has started. So does a lost job
   beside cancelled jobs when none failed by itself, which is what `fail-fast`
   leaves. A failed job that started after the lost one ended, such as a last
   check with `if: always()`, does not count as failed by itself. If another failed job's runner is not settled yet, the worker waits up
   to 10 minutes to learn whether it was reclaimed too, counted from the end of
   the run or from this interruption, whichever is later.

   `rerun-failed-jobs` does not know pools. It is not used when a failed or
   cancelled job, in this attempt or an earlier one, belongs to a pool with no
   reruns left, to a pool with `spot_retries = 0` or to runner pods, or when nothing
   tells which pool it belongs to (no labels, or a Hakopod runner that is not
   known). Then one lost job is rerun alone, with its own pool's credential. The
   others are given up only after GitHub accepted that request, and cancelled jobs
   that are left out raise the alarm too. `decideRerun` makes this choice from facts
   alone, without requests.

   A pool of another project has a say only where GitHub accepted one of its
   runners (`actions_pools.accepted_target`). Otherwise any project could switch off
   another's reruns by naming its repository.

   GitHub's documentation speaks only of
   [failed jobs](https://docs.github.com/en/rest/actions/workflow-runs#re-run-failed-jobs-from-a-workflow-run).
   That cancelled jobs are repeated too is published by others: billet
   [measured it](https://billet.readthedocs.io/en/latest/reference/records/job-reruns.html)
   on a cancelled run, and actions-gateway
   [relies on it](https://github.com/actions-gateway/github-actions-gateway/pull/2607)
   for cancelled matrix jobs. Hakopod has not measured it.
6. The request is recorded before it is sent. After a crash or a lost answer the
   worker compares the run's attempt number before it asks again, so the rerun
   is neither lost nor repeated. A run attempt has one open request at a time,
   whichever pool made it. The record says what the request repeats, so a job that
   is found later is known to be part of it or not.
7. Each rerun grants the pool one on-demand launch per lost job. In a
   scale-to-zero pool the worker also reads the new attempt's queued jobs and
   counts them as demand, since no delivery may announce them. The demand ends when
   a runner takes a job, so one rerun does not start two runners.
8. A job that could not be rerun raises the alarm `actions-job-not-rerun` through
   the existing alarm inbox, email and Slack. It does not open the
   `active_incident` exception of agent policies: a lost build is no reason to
   lift a deploy gate.
9. An instance type evicted three times in 30 minutes is skipped for an hour;
   if every type is skipped, launches go on-demand.

`actions_evictions.state` holds where each interruption stands. Migration 118
gives interruptions from older versions an outcome and nothing left to check, so
the upgrade neither reruns old runs nor raises old alarms.

Jobs that must not run twice, such as deploys, belong in a pool with
`spot_retries = 0` or on pods. Runner pods on spot nodes joined to the cluster are
not covered.

## Interfaces

- Dashboard: capacity settings page; pool form gets a "Run on" choice (this
  installation / a capacity) and shows per-slot instance ID, type, spot or
  on-demand, and evictions.
- API, CLI and MCP: capacity CRUD under installation administration; pool status
  adds the instance fields and evictions. `hakopod actions capacity test NAME`
  assumes the role and reads the network settings; with `--launch` it also
  launches and terminates one small on-demand instance. MCP reads go through
  the generic `api_call`.

## Plan

1. AWS end to end: capacity settings, VM runtime, cloud-init, reaper,
   eviction reruns, docs. Implemented and unit-tested against fakes of EC2 and
   GitHub. Still open: acceptance in CI against a real account with a small
   budget (one job on spot, one forced interruption, one orphan reaped), and
   the dashboard pages.
2. GCP: implemented in `internal/actions/vm/gcp` and unit-tested against a
   fake Compute Engine API. Still open: a run against a real project. See
   "Compute Engine" below.
3. Azure.
4. Prebuilt images and a stopped warm pool: done for AWS (see "Images and warm
   pool"). Still open: a schedule for the pool size, and switching demand to
   `actions/scaleset` long polling once it leaves preview, so missed webhooks
   stop mattering.

Rough effort: two to three weeks for step 1, about a week each for 2 and 3.

## Compute Engine

The GCP provider implements the same `vm.Provider` over the Compute Engine
REST API with the standard library, so no Google SDK module enters go.mod.

- Identity: Hakopod's own token (metadata server, or a service account key
  file) is exchanged with `generateAccessToken` for one of the capacity's
  service account. This mirrors AssumeRole; no key is stored per capacity.
  Workload identity federation (for a control plane on AWS) is left until
  someone needs it.
- Tags become labels for filtering. Label values allow only `[a-z0-9_-]`, so
  values such as `application/service` or an image path are labelled by hash,
  and the exact tags are kept in instance metadata (`hakopod-tags`) and in an
  image's description. Listings filter by label and then compare exact tags.
- Instance IDs are `zone/name`; names are `hakopod-<slot>-<random>`, which also
  lets an IAM condition confine the role to Hakopod's VMs.
- Launch tries every machine type in every zone in order. Insert operations
  report `ZONE_RESOURCE_POOL_EXHAUSTED` or quota errors only once done, so each
  attempt waits for its operation.
- Spot VMs use `instanceTerminationAction = STOP`, so a preempted VM stays
  readable. The zone's `compute.instances.preempted` operations mark it
  interrupted. Compute Engine never deletes a VM on guest shutdown, so the
  slot and the sweep delete stopped runners; the sweep now reaps stopped
  instances that are not standbys or builders.
- The notice is 30 seconds, an ACPI shutdown. The runner receives the shutdown
  signal and GitHub fails the job at once, as measured on AWS, so there is no
  IMDS watcher on GCP. Because the failure can now arrive before any sweep, the
  `workflow_job` handler looks the slot's VM up before attaching the run.
- Runners boot cloud-init user data from the `user-data` metadata key, which
  Ubuntu's Compute Engine images read. The `hakopod-minimal` boot unit reads it
  from the Compute Engine metadata server when the DMI product name says it is
  on Compute Engine, and from IMDSv2 otherwise.
- Cloud Run jobs were considered and rejected: no Docker daemon (Docker actions
  and service containers fail), and a vCPU-hour costs several times a Spot
  VM's.

## Azure

The Azure provider implements the same `vm.Provider` over the Azure Resource
Manager REST API (compute `2024-07-01`, network `2024-05-01`) with the
standard library, so no Azure SDK module enters go.mod.

- Identity: Hakopod's own token, from AKS workload identity (a federated
  client assertion), an app registration's client secret, or the IMDS managed
  identity, in that order. The customer assigns that identity a custom role on
  the runners' resource group and on the VNet; nothing is stored per
  capacity. There is no impersonation step as on Google Cloud: the role
  assignment plays the part of the trust policy.
- Tags hold the exact Hakopod tags; Azure tag values take 256 characters, so
  nothing is hashed. Listings read the resource group's VMs, compare tags
  client side and read each match's instance view for its power state.
- Instance IDs are `resourceGroup/name`; names are `hakopod-<slot>-<random>`.
- Launch is one PUT of the VM with an inline NIC and Standard public IP,
  `deleteOption: Delete` on NIC, IP and OS disk, boot diagnostics on managed
  storage, a throwaway SSH key and the boot script as `customData`. Each size
  is tried in each zone; allocation errors (`SkuNotAvailable`,
  `AllocationFailed`, `ZonalAllocationFailed`, `Overconstrained…`, quota and
  `SpotVM…` codes) arrive in the async operation, so each attempt waits for
  it and deletes the failed VM before the next, which gets a new name.
- Spot VMs use `evictionPolicy: Deallocate` and `maxPrice: -1`. Hakopod never
  deallocates a runner, so a deallocated Spot VM is reported interrupted. A
  runner that powers off is `stopped`, still allocated and billed, and is
  deleted by the slot or the sweep as on Compute Engine.
- The notice is a `Preempt` scheduled event, at least 30 seconds ahead. The
  boot script recognises Azure by DMI (`Microsoft Corporation`, or Azure's
  chassis asset tag), polls `metadata/scheduledevents` and stops the runner
  as soon as an event names its VM.
- Not yet: warm pools (stopping and restarting a VM with new `customData` is
  not possible; `userData` would be) and `hakopod-minimal` images (a managed
  image or gallery version from a generalised VM). Validation refuses both,
  and every Claim and image call returns an error.

## Spending

`actions_vm_usage` (migration 119) has one row per VM, keyed by the cloud's
instance ID, because `actions_slots` rows are deleted at cleanup. It has no
foreign keys, so it cannot make a launch fail. Deleting the application deletes
its rows; rows otherwise go 400 days after the VM ended.

Writing it so that nothing is lost, doubled or left open:

- The statement that records an instance on its slot also inserts its row, so a
  restart cannot fall between them. A second insert for the same instance does
  nothing.
- The reaper's sweep writes what each listing shows. It opens the row of a VM
  whose launch response was lost (from its pool tag), corrects the start to the
  cloud's launch time, and ends a VM the cloud says has stopped, at the cloud's
  own stop time where it gives one.
- `seen_at` is the last news of a VM. One that a complete listing no longer
  shows ends within a minute of it, not when the outage ended. An open row
  without news for a day, because its capacity is gone, ends the same way.
- A look at the cloud that is older than `seen_at` cannot reopen a row, so late
  or repeated sweeps by several replicas agree. A newer look that shows the VM
  running does reopen it: listings can miss a VM.
- `ran` is set once the cloud shows the VM got to running. A launch can answer
  with a VM that never does (Azure waiting for room, Compute Engine
  provisioning), so a row that ends without it is deleted, and the sweep opens a
  row only for a VM that ran. One gap is accepted: a VM that ran and ended
  before any sweep or answer showed it running is not counted.
- The first end stays. Clouds move the stop time when a stopped VM is deleted,
  and that time is not charged. Only an estimated end, of a VM that vanished,
  gives way to the cloud's own. A later look may still show that the
  interruption was free.
- Statements that change several rows lock them in the order of their instance
  IDs, so overlapping sweeps wait for each other instead of deadlocking.
- A ledger error is logged and the next sweep repeats it. It never stops a job
  or a cleanup.

A standby counts from its claim. Its preparation belongs to the capacity and not
to a pool, and capacities are shared by applications, so preparing standbys,
their stopped disks and image builds are left out and the view says so.

Prices are filled in by a separate worker each minute, with its own lock and
timeouts, a cache, and a backoff from a minute to an hour. AWS spot is priced at
launch and again after the end, when the hours it ran are known. The amount is
computed in SQL as `numeric` and returned in millionths of the currency. The
last reason for a missing price is kept in `price_error`, so the view does not
promise a retry that will not come or blame a permission that is not missing.

Days are cut at the first moment of each local date. Where the clock skips
midnight (Santiago, Havana), that is 01:00, and no day is cut twice. A VM counts
once in a day, week or total it touches, so weeks are computed on the server and
not added up from days. The query marks the first piece of each VM instead of
counting distinct IDs: with 300,000 VMs over 90 days on a busy developer machine
it took 1.1 to 2.6 seconds, against 8.7 to 10 with `count(DISTINCT)`, which
sorted on disk five times. The tab refreshes each minute up to 7 days and every
5 minutes above that.

Billing rules applied, from the clouds' documentation:

- EC2 charges per second in `running`, at least 60 seconds:
  https://aws.amazon.com/ec2/pricing/on-demand/ and
  https://docs.aws.amazon.com/AWSEC2/latest/UserGuide/ec2-instance-lifecycle.html
- EC2 spot charges each UTC hour at the price in effect when it began:
  https://aws.amazon.com/ec2/spot/faqs/. The history covers 90 days:
  https://docs.aws.amazon.com/AWSEC2/latest/APIReference/API_DescribeSpotPriceHistory.html
- EC2 charges nothing for a Linux spot instance it interrupts in its first hour,
  and the seconds used if we end it:
  https://docs.aws.amazon.com/AWSEC2/latest/UserGuide/billing-for-interrupted-spot-instances.html.
  A runner that powers itself off during the notice counts as charged: that page
  does not name the case.
- Compute Engine charges per second, at least a minute:
  https://cloud.google.com/compute/vm-instance-pricing. A spot VM preempted in
  its first minute is free: https://cloud.google.com/compute/docs/instances/spot
- Azure charges whole minutes, rounded down (6 minutes 45 seconds as 6):
  https://azure.microsoft.com/en-us/pricing/details/virtual-machines/linux/. A
  stopped VM is charged until it is deallocated:
  https://learn.microsoft.com/en-us/azure/virtual-machines/states-billing
- On-demand prices: https://docs.aws.amazon.com/aws-cost-management/latest/APIReference/API_pricing_GetProducts.html
  and https://learn.microsoft.com/en-us/rest/api/cost-management/retail-prices/azure-retail-prices

Boot time is counted as running, which can add some seconds per VM on EC2, where
`pending` is free. Azure has no price history, so a spot VM keeps the price read
soon after its launch. Compute Engine prices would need the Cloud Billing Catalog
API enabled and SKUs matched to machine types by their description; they are
left unknown.

## Open questions

- Should capacity be shareable across projects, or bound to one project and
  environment like other installation grants? The draft binds it to a list of
  project environments.
- Windows and macOS runners are out of scope.
- GitHub's postponed per-minute fee for self-hosted runners would apply here too
  if it comes back.

## References

- GitHub JIT runners: https://docs.github.com/en/rest/actions/self-hosted-runners
- Rerun failed jobs: https://docs.github.com/en/rest/actions/workflow-runs#re-run-failed-jobs-from-a-workflow-run
- AWS spot interruptions: https://docs.aws.amazon.com/AWSEC2/latest/UserGuide/spot-instance-termination-notices.html
- GCP spot VMs: https://cloud.google.com/compute/docs/instances/spot
- Azure spot VMs: https://learn.microsoft.com/en-us/azure/virtual-machines/spot-vms
- actions/scaleset: https://github.com/actions/scaleset
- RunsOn runner images: https://github.com/runs-on/runner-images-for-aws
- Run user data on every boot: https://repost.aws/knowledge-center/execute-user-data-ec2
- Prior art: RunsOn spot handling (https://runs-on.com/configuration/spot-instances/), github-aws-runners/terraform-aws-github-runner, cloudbase/garm
