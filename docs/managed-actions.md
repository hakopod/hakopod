# Managed Actions

Open **Catalog → Automation → Managed Actions** to create an organization or repository
GitHub Actions runner pool. Each replica is one concurrent job slot. This is a
Pro capability (`managed_actions` in the signed installation license).

## Installation

The installation needs the dedicated `hakopod-actions` sandbox. On a completed
installer-managed Linux installation, extract and verify the installer kit for
your installed Hakopod release, then run from that kit on the server:

```sh
sudo python3 ./installer/modules.py managed-actions
```

Run this during a maintenance window: it restarts the installer-owned K3s unit.
It preserves the existing containerd template, adds a separate pinned gVisor
runtime, and leaves the default runtime unchanged. It refuses an unowned
runtime, edited managed configuration, an external cluster, or any node that
publishes Actions eligibility without this installation's ownership label.
Other runtimes in the containerd configuration, such as a separately installed
gVisor handler named `runsc`, are left alone as long as they do not use the
`hakopod-actions` name or forward its workspace annotations.
Existing installations retain their original maintenance helpers on upgrade;
use the new release's verified kit for this optional module.

A first-time server installation tries the shared workspace profile
(`shared-overlay2-v1`), which runs Docker on overlay2 instead of VFS. If the
node's qualification probe fails, the node keeps VFS and the next maintenance
run qualifies it again. Existing installations keep their saved profile and
can enable it explicitly from that same verified installer kit:

```sh
sudo python3 ./installer/modules.py managed-actions --workspace-profile shared-overlay2-v1
```

This maintenance action withdraws the node's workspace capability before it
restarts K3s. It publishes the versioned capability only after the runtime
configuration and an isolated workspace probe pass. A failed probe leaves the
node ineligible for this profile. Enabling it affects only fresh GitHub job
pods scheduled on a node carrying the matching capability; running pods,
GitLab runners and Bitbucket runners keep their existing storage behavior.
This profile does not provide a build-speed guarantee. Check the release's
verification record before enabling it in production.

To return future jobs to VFS, run another maintenance action:

```sh
sudo python3 ./installer/modules.py managed-actions --workspace-profile vfs
```

Jobs already running keep their original workspace until they finish. Omitting
`--workspace-profile` preserves the profile previously selected by the
installer; a first-time server installation tries `shared-overlay2-v1` and falls
back to VFS. Agents use VFS.

## Additional runner nodes

An installer-managed server can run Managed Actions on additional Linux
machines, for example cloud spot instances, joined as K3s agents. Each machine
is prepared on its own host because the runtime check reads that host's
generated containerd configuration and verifies the pinned gVisor files there.
No server credential is copied to the agent.

Status: covered by installer and placement unit tests. It has not yet been
exercised on a real multi-node installation; treat the first rollout as an
acceptance run.

Requirements for each agent: Linux on AMD64 or ARM64 with systemd, Python 3.11
or newer (for example Ubuntu 24.04 or Debian 12), outbound HTTPS to GitHub for
the pinned runtime download, and the server's exact K3s release.

1. **Join the machine as a dedicated runner node.** In the dashboard, create a
   short-lived worker enrollment (see [the cockpit guide](cockpit.md)). It
   shows the server URL and an expiring token. Then, on the new machine:

   ```sh
   curl -sfL https://get.k3s.io | INSTALL_K3S_VERSION=<server's K3s release> \
     K3S_URL=https://<supervisor_host>:6443 K3S_TOKEN=<enrollment token> \
     sh -s - agent --node-name <name> --node-ip <private address> \
     --node-taint hakopod.io/actions-only=true:NoSchedule
   ```

   `kubectl get nodes -o wide` on the server shows its K3s release. The
   `hakopod.io/actions-only=true:NoSchedule` taint reserves the machine for
   runner pods: application workloads never schedule there, so interrupting
   the machine cannot take an application down. Runner pods tolerate only
   this exact taint; any other NoSchedule or NoExecute taint makes the node
   unavailable for Actions. Leave the taint out only if the machine should
   also run applications.

   The simplest network is the server's own private network, for example the
   same AWS VPC. Across networks, a tunnel such as Tailscale must make the
   server's `supervisor_host` and `node_ip` reachable from the agent, and the
   agent's node IP reachable from the server. Flannel VXLAN traffic is not
   encrypted and must not cross the public internet. Allow TCP 6443 from
   agents to the server, and TCP 10250 and UDP 8472 between nodes only.

2. **Adopt it on the server.** Only the server operator makes a node part of
   the installation:

   ```sh
   sudo python3 ./installer/modules.py managed-actions --adopt-node <name>
   ```

   Adoption refuses a control-plane node, a node that is not ready, a node of
   another installation, and an agent that is not on the server's exact K3s
   release. It warns when the dedicated taint is missing and prints the
   command for step 4, including the installation ID.

3. **Publish the RuntimeClass.** Run `modules.py managed-actions` on the server
   once as described above. To keep CI off the server and avoid restarting
   its K3s, publish only the RuntimeClass instead:

   ```sh
   sudo python3 ./installer/modules.py managed-actions --runtime-class-only
   ```

4. **Prepare the agent.** Copy the same verified installer kit to the agent and
   run on the agent:

   ```sh
   sudo python3 ./installer/actions_runtime.py agent --node <name> \
     --installation-id <id>
   ```

   The K3s binary and data directory are read from the running service, so a
   custom data directory or binary location works. Pass `--unit` if the
   agent's systemd unit is not `k3s-agent`. The command refuses, before
   changing anything, a node that is not adopted by that installation, a
   different host (the node's machine ID must match `/etc/machine-id`), a
   control-plane node, a K3s release that differs from the server's, a K3s
   binary writable by anyone but root, and a missing or changed RuntimeClass.
   It then withdraws the node's Actions label, installs the pinned runtime,
   restarts the agent's K3s, verifies the generated configuration and runtime
   files, and only then publishes `hakopod.io/actions-runtime=ready` with the
   node's own kubelet identity. Kubernetes restricts that identity to its own
   node.

   The command also shortens the node's report interval, so that K3s applies network
   rules soon after a restart. See
   [network rules after a restart](cockpit.md#network-rules-after-a-restart).

A runner pod starts Docker and its job only once the network rules that isolate it
are in force. If K3s has just restarted, or cluster DNS does not answer, the job waits,
and the `docker` container's log says so.

Automatic placement then uses any ready, schedulable node carrying that label;
nodes without it are never used. A pool pinned to a node stays on it and waits
while the node is unavailable. Agents support the default VFS workspace
profile only: the `shared-overlay2-v1` qualification probe needs the server's
administrator credential and binary on the probed host. If the server has
qualified `shared-overlay2-v1`, automatic GitHub placement prefers qualified
nodes, so keep the server on VFS or pin pools to agents when CI must run there.

### Operating runner nodes

- **Maintenance.** Step 4 restarts the agent's K3s. Cordon and drain the node
  first if it is running jobs you do not want to lose.
- **Upgrades.** After upgrading Hakopod, repeat step 4 on every agent with the
  new release's kit so it runs the release's pinned runtime. After upgrading
  the server's K3s, upgrade each agent's K3s to the same release and repeat
  step 4.
- **Interruption.** A reclaimed spot machine ends its running jobs, and GitHub
  reports them as failed. A cloud interruption handler that cordons and drains
  the node on the interruption notice, such as AWS Node Termination Handler,
  avoids starting new jobs on a machine about to disappear. Delete the Node
  object of a terminated machine (`kubectl delete node <name>`) so its runner
  pods are released and replacements start on remaining eligible nodes.
- **Replacement.** A replacement machine, even with the same name, must be
  joined, adopted and prepared again.
- **Removal.** To stop new jobs on a node, remove its label with
  `kubectl label node <name> hakopod.io/actions-runtime-`, then drain it.
  Pools pinned to that node wait until it is prepared again.
- **Trust.** An adopted agent is a cluster member. Its kubelet can change its
  own node's labels, so join only machines you administer and protect their
  root access like the server's.
- **Availability.** The server's database and control plane remain on one
  machine. Agents add CI capacity, not availability.

External cluster operators must provision the same pinned runtime on eligible
nodes and the RuntimeClass scheduling selector. Do not run the CI setup script
on an operator cluster: it deliberately replaces a disposable k3d configuration.
The module is not an automatic Cloud or BYOD node migration.

## Create a pool

1. Choose a project and environment, then open Managed Actions in the catalog.
   Existing pools use the same guided flow from **Configure pool**.
2. In **GitHub**, name the pool and choose an organization (the default) or one
   repository (`owner/repository`). Service names, credential references and
   optional runner groups are under the advanced disclosure.
3. In **Compute**, choose concurrent jobs, architecture and resources. Keep
   automatic placement or select a prepared runner node to put CI work on
   separate compute. A pinned pool waits if its node is unavailable; it never
   silently moves to another node. Nodes outside your environment allocation
   are not exposed. Resource cards show per-runner reservations and limits;
   the pool total reflects the selected concurrency. Existing custom values
   are preserved until you change them.
4. In **Jobs**, set workflow labels, maximum lifetime and temporary disk. Copy
   the displayed `runs-on` labels into your workflow. Caching is configured in
   the workflow, not enabled automatically by pool creation.
5. In **Review**, check the planned changes and capacity, save any missing
   credential, then deploy. Returning to a step or a failed request preserves
   the draft. The server checks the reviewed application revision before
   accepting deployment.

Organization pools use the GitHub default runner group unless you enter a
   runner group ID. Set which repositories can use the group in GitHub under
   **Organization Settings → Actions → Runner groups**. Hakopod does not change
   that access policy. A repository is not required for an organization pool.
During review, save an application-scoped fine-grained GitHub token with
   **Self-hosted runners: read and write** organization permission, or
   **Administration: read and write** for a repository pool. Both scopes also
   need **Actions: Read-only** under repository permissions for job steps and
   completed logs. A pool on spot VMs needs **Actions: Read and write** instead,
   because Hakopod reruns the jobs that an interruption stops. If the pool has a
   separate `jobs_credential`, that one needs it. Give the token access to every
   repository whose jobs the pool will run, including private repositories. Do not
   put the token itself in TOML or Git.
The service page shows GitHub-observed runner
   state and the time of its last observation.

The pool form and secret-entry review both include **How to create the GitHub
token**. In GitHub, open **Settings → Developer settings → Personal access
tokens → Fine-grained tokens**, create a token, and choose the organization or
account that owns the repositories as its **Resource owner**. Set a name and
expiration, select repositories, add the permissions above, then generate the
token and save it in Hakopod. If the organization requires approval, an owner
must approve the token before it can access those repositories.

Under **Resources per runner**, set CPU and memory reservations separately from
their limits. The form shows the total reservation across all concurrent slots.
Each slot includes the runner, Docker and sandbox overhead: reserve at least
200m CPU and 768Mi memory, with a memory limit of at least 4Gi. Requests must not
exceed their limits. CPU accepts cores or millicores (`0.25` or `250m`); memory
accepts quantities such as `1024Mi` or `1Gi`.

Scheduling checks reserved capacity, not current usage. For example, five slots
at 1200m each reserve six CPU cores even when the machine is idle. Lower CPU
reservations allow jobs to share spare CPU up to their limits, with slower builds
under contention. Capacity failures report the requested and available CPU and
memory and the shortage. Cloud allowances still apply. Editing an existing pool
preserves its resource overrides and inherited defaults until you change them.

Automatic node placement lets Kubernetes choose an eligible sandbox node.
Selecting a node keeps the pool on that exact node and preserves architecture,
resource, scheduling-taint and trusted Cloud allocation checks. The picker marks
nodes without a ready Managed Actions sandbox unavailable. A missing or
unavailable selected node never falls back to a different node; choose another
eligible node or restore the selected node before deploying.

Use your configured label in a workflow:

```yaml
jobs:
  test:
    runs-on: [hakopod]
    steps:
      - run: echo 'Hello from my runner'
```

The same configuration can be submitted through the API, CLI or TOML workflow:

```toml
schema_version = 1
name = "team-actions"

[services.runner]
size = "compute"
replicas = 2

[services.runner.actions]
organization = "your-team"
# runner_group_id = 42 # Optional; omit to discover GitHub’s default group.
credential = "github-runner-token"
labels = ["hakopod"]
timeout_minutes = 60
```

For a dedicated repository pool, replace `organization` with
`repository = "your-team/your-repository"` and omit `runner_group_id`.
Exactly one of `organization` or `repository` is required. Existing repository
configurations remain valid. Scope or group changes drain old runners using their
original registration scope before starting replacements. Keep the old credential
available until cleanup finishes.

The engine supplies the digest-pinned runner image. A runner application cannot
contain ordinary services, persistent volumes or custom host access. Create a
separate application for databases and application workloads. Runner pools
cannot be copied into previews or moved between applications.

## Scale to zero

A GitHub pool can stop all runners while no jobs are waiting. Set
`idle_seconds` and `replicas` becomes the maximum number of concurrent jobs:

```toml
[services.runner]
replicas = 4

[services.runner.actions]
organization = "your-team"
credential = "github-runner-token"
labels = ["hakopod"]
idle_seconds = 300
# min_replicas = 1 # Optional; keeps one runner online while idle.
```

| Setting | Default | Allowed values |
| --- | --- | --- |
| `idle_seconds` | Omitted (fixed pool) | 60–86,400 seconds |
| `min_replicas` | 0 | 0 up to `replicas`; requires `idle_seconds` |

The pool wakes from GitHub `workflow_job` webhook deliveries. Each queued job
whose `runs-on` labels all appear on the pool (its labels plus `self-hosted`,
`linux` and its architecture) and whose repository matches the pool's
repository or organization starts one runner, up to `replicas`. Idle runners
stay online for `idle_seconds` after the last job event, then the pool returns
to `min_replicas`. A runner that finishes its job is not replaced unless more
jobs are queued or `min_replicas` requires it. Busy jobs are never interrupted. An idle pool appears as
**Sleeping** on its service.

Deliveries arrive through a GitHub connection under **Settings → Git**. New
GitHub Apps created with builds enabled subscribe to **Workflow jobs**
automatically. For an existing App, or a repository or organization webhook
pointing at the connection's webhook URL, enable the **Workflow jobs** event in
GitHub. A connection limited to a project and environment only wakes pools in
that scope; the installation-wide connection can wake any matching pool. One
delivery wakes at most 50 pools of each project environment.

GitHub does not retry failed webhook deliveries on its own. If Hakopod is
unreachable when a job is queued, that job waits until another job event for
the pool arrives, a runner from `min_replicas` picks it up, or you redeliver it
from the webhook's **Recent Deliveries** page. GitHub cancels jobs still queued
after 24 hours, and Hakopod forgets demand at the same limit. Use
`min_replicas = 1` where a missed delivery must not delay a job. GitLab and
Bitbucket pools keep a fixed size.

Each wake-up starts a fresh runner, so the first job after an idle period also
waits for runner and Docker startup.

### Live verification

`actions-live.yml` with `scale_to_zero` runs `TestActionsScaleToZeroGitHubLive`
on a GitHub-hosted machine. It deploys a pool with `idle_seconds = 60` to a fresh
named `k3d-hakopod-dev` cluster with the gVisor sandbox, checks that it deploys
asleep with no runner pods, then lets a companion job in the same workflow run
queue on the pool's label.

Real in this run: PostgreSQL, the deployment path, the webhook endpoint and its
HMAC check, demand recording, the scheduled reconciler, the sandboxed runner pod,
GitHub assigning and running the queued job on that runner, the job's
conclusion, and the pool returning to zero runners after the idle window.

Simulated: GitHub cannot reach a disposable CI machine, so the test builds each
signed `workflow_job` delivery from the real job's ID, labels and status, read
with the run's read-only token. CI never holds the repository administration
token, so the registrations are two pre-issued single-job JIT configurations,
and the runner's online and busy state comes from its pod and the real job record
rather than the self-hosted runners API. The JIT registration the idle window
keeps warm is not deleted from GitHub; GitHub removes the unused offline runner
later.

A repository administrator mints the registrations and dispatches the run:

```sh
label=hakopod-scale-$(date +%s)
scripts/actions/mint-scale-jit.sh hakopod/hakopod "$label"
gh workflow run actions-live.yml --repo hakopod/hakopod --ref <branch> \
  -f scale_to_zero=true -f runner_label="$label" -f jit_secret=HAKOPOD_ACTIONS_SCALE_JIT
```

Mint fresh registrations with a new label for each run.

## Run jobs on AWS VMs

A GitHub pool can run each job on a single-use EC2 instance in your own AWS
account instead of a runner pod. Concurrency is then bounded by your AWS quota
rather than by this installation's nodes, and Docker runs natively on the VM,
without gVisor. Spot capacity is the default.

This is new. Launches, images, standbys and the IAM policy below have been run
against a real AWS account (see [Acceptance in a real account](#acceptance-in-a-real-account)),
but no production pool has used it yet. Try it with a small `max_instances` first.

How it works:

- Demand, `replicas`, `idle_seconds` and `min_replicas` behave as for pods.
- For each slot the control plane requests one single-use JIT configuration
  from GitHub and launches one instance with it in user data. The pool's GitHub
  credential never leaves the control plane.
- The instance boots the capacity's [image](#runner-images), runs one job as
  the `runner` user (with passwordless sudo, as on GitHub-hosted runners) and
  powers off. Shutdown terminates the instance. An image without Docker or the
  runner gets Docker from Ubuntu and GitHub runner 2.337.0, checked against its
  published SHA-256, at boot.
- With a [warm pool](#warm-pool), a job starts a stopped standby instead of
  launching one.
- Instances need outbound HTTPS to GitHub and nothing inbound. They never
  contact Hakopod.

### Prepare the AWS account

Read the installation's external ID and installation ID first:

```sh
hakopod actions capacity list
```

Create a role for Hakopod to assume. Its trust policy names the AWS identity
Hakopod runs as and requires the external ID. Hakopod finds its own identity in
this order: `AWS_ACCESS_KEY_ID`, `AWS_SECRET_ACCESS_KEY` and
`AWS_SESSION_TOKEN` in its environment; a web identity token
(`AWS_WEB_IDENTITY_TOKEN_FILE` and `AWS_ROLE_ARN`, as EKS sets for a pod role);
then the EC2 instance role over IMDSv2. It does not read `~/.aws/config`,
credential files, profiles or SSO.

```json
{
  "Version": "2012-10-17",
  "Statement": [{
    "Effect": "Allow",
    "Principal": {"AWS": "arn:aws:iam::111111111111:role/hakopod-control-plane"},
    "Action": "sts:AssumeRole",
    "Condition": {"StringEquals": {"sts:ExternalId": "hakopod-EXTERNAL_ID"}}
  }]
}
```

Its permissions let it launch tagged instances, and start, change, image and
terminate only instances tagged with this installation:

```json
{
  "Version": "2012-10-17",
  "Statement": [
    {
      "Sid": "Read",
      "Effect": "Allow",
      "Action": "ec2:Describe*",
      "Resource": "*"
    },
    {
      "Sid": "LaunchTemplates",
      "Effect": "Allow",
      "Action": ["ec2:CreateLaunchTemplate", "ec2:DeleteLaunchTemplate"],
      "Resource": "*"
    },
    {
      "Sid": "Launch",
      "Effect": "Allow",
      "Action": ["ec2:CreateFleet", "ec2:RunInstances"],
      "Resource": "*"
    },
    {
      "Sid": "TagOnCreate",
      "Effect": "Allow",
      "Action": "ec2:CreateTags",
      "Resource": "*",
      "Condition": {"StringEquals": {"ec2:CreateAction": ["CreateLaunchTemplate", "CreateFleet", "RunInstances", "CreateImage"]}}
    },
    {
      "Sid": "TerminateOwnInstances",
      "Effect": "Allow",
      "Action": "ec2:TerminateInstances",
      "Resource": "*",
      "Condition": {"StringEquals": {"ec2:ResourceTag/hakopod-installation": "INSTALLATION_ID"}}
    },
    {
      "Sid": "WarmPool",
      "Effect": "Allow",
      "Action": ["ec2:StartInstances", "ec2:ModifyInstanceAttribute", "ec2:GetConsoleOutput"],
      "Resource": "*",
      "Condition": {"StringEquals": {"ec2:ResourceTag/hakopod-installation": "INSTALLATION_ID"}}
    },
    {
      "Sid": "ClaimTags",
      "Effect": "Allow",
      "Action": "ec2:CreateTags",
      "Resource": "arn:aws:ec2:*:*:instance/*",
      "Condition": {
        "StringEquals": {"ec2:ResourceTag/hakopod-installation": "INSTALLATION_ID"},
        "ForAllValues:StringEquals": {"aws:TagKeys": ["hakopod-pool", "hakopod-slot", "hakopod-pool-state"]}
      }
    },
    {
      "Sid": "ImageFromOwnInstance",
      "Effect": "Allow",
      "Action": "ec2:CreateImage",
      "Resource": "arn:aws:ec2:*:*:instance/*",
      "Condition": {"StringEquals": {"ec2:ResourceTag/hakopod-installation": "INSTALLATION_ID"}}
    },
    {
      "Sid": "TaggedImage",
      "Effect": "Allow",
      "Action": "ec2:CreateImage",
      "Resource": ["arn:aws:ec2:*::image/*", "arn:aws:ec2:*::snapshot/*"],
      "Condition": {"StringEquals": {"aws:RequestTag/hakopod-installation": "INSTALLATION_ID"}}
    },
    {
      "Sid": "RemoveOwnImages",
      "Effect": "Allow",
      "Action": ["ec2:DeregisterImage", "ec2:DeleteSnapshot"],
      "Resource": "*",
      "Condition": {"StringEquals": {"ec2:ResourceTag/hakopod-installation": "INSTALLATION_ID"}}
    },
    {
      "Sid": "UbuntuImage",
      "Effect": "Allow",
      "Action": "ssm:GetParameters",
      "Resource": "arn:aws:ssm:*::parameter/aws/service/canonical/*"
    },
    {
      "Sid": "FleetServiceRoles",
      "Effect": "Allow",
      "Action": "iam:CreateServiceLinkedRole",
      "Resource": "*",
      "Condition": {"StringEquals": {"iam:AWSServiceName": ["ec2fleet.amazonaws.com", "spot.amazonaws.com"]}}
    },
    {
      "Sid": "OnDemandPrices",
      "Effect": "Allow",
      "Action": "pricing:GetProducts",
      "Resource": "*"
    }
  ]
}
```

`OnDemandPrices` is optional. It lets the [spending view](#spending) price
on-demand VMs and compare spot with on-demand. Without it jobs run the same and
on-demand VMs are listed without a price. Spot prices are covered by
`ec2:Describe*`.

No `iam:PassRole` is needed: runners get no instance profile. Hakopod also
checks the installation tag itself before it terminates, starts, changes or
images an instance, or deletes an image. `ec2:StopInstances` is not needed:
standbys and image builders power themselves off. The `WarmPool`, `ClaimTags`,
image statements and `CreateImage` in `TagOnCreate` are only used by a warm
pool and by `hakopod-minimal`; leave them out if you use neither. A
`resolve:ssm:` image also needs `ssm:GetParameters` on that parameter.

The same in Terraform, with a security group that allows outbound traffic only:

```hcl
variable "hakopod_principal_arn" {}
variable "external_id" {}
variable "installation_id" {}
variable "vpc_id" {}

resource "aws_iam_role" "hakopod_actions" {
  name = "hakopod-actions"
  assume_role_policy = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Effect    = "Allow"
      Principal = { AWS = var.hakopod_principal_arn }
      Action    = "sts:AssumeRole"
      Condition = { StringEquals = { "sts:ExternalId" = var.external_id } }
    }]
  })
}

resource "aws_iam_role_policy" "hakopod_actions" {
  role = aws_iam_role.hakopod_actions.id
  policy = jsonencode({
    Version = "2012-10-17"
    Statement = [
      { Effect = "Allow", Action = "ec2:Describe*", Resource = "*" },
      { Effect = "Allow", Action = ["ec2:CreateLaunchTemplate", "ec2:DeleteLaunchTemplate", "ec2:CreateFleet", "ec2:RunInstances"], Resource = "*" },
      { Effect = "Allow", Action = "ec2:CreateTags", Resource = "*",
        Condition = { StringEquals = { "ec2:CreateAction" = ["CreateLaunchTemplate", "CreateFleet", "RunInstances", "CreateImage"] } } },
      { Effect = "Allow", Resource = "*",
        Action = ["ec2:TerminateInstances", "ec2:StartInstances", "ec2:ModifyInstanceAttribute", "ec2:GetConsoleOutput", "ec2:DeregisterImage", "ec2:DeleteSnapshot"],
        Condition = { StringEquals = { "ec2:ResourceTag/hakopod-installation" = var.installation_id } } },
      { Effect = "Allow", Action = "ec2:CreateTags", Resource = "arn:aws:ec2:*:*:instance/*",
        Condition = {
          StringEquals                = { "ec2:ResourceTag/hakopod-installation" = var.installation_id }
          "ForAllValues:StringEquals" = { "aws:TagKeys" = ["hakopod-pool", "hakopod-slot", "hakopod-pool-state"] }
        } },
      { Effect = "Allow", Action = "ec2:CreateImage", Resource = "arn:aws:ec2:*:*:instance/*",
        Condition = { StringEquals = { "ec2:ResourceTag/hakopod-installation" = var.installation_id } } },
      { Effect = "Allow", Action = "ec2:CreateImage", Resource = ["arn:aws:ec2:*::image/*", "arn:aws:ec2:*::snapshot/*"],
        Condition = { StringEquals = { "aws:RequestTag/hakopod-installation" = var.installation_id } } },
      { Effect = "Allow", Action = "ssm:GetParameters", Resource = "arn:aws:ssm:*::parameter/aws/service/canonical/*" },
      { Effect = "Allow", Action = "iam:CreateServiceLinkedRole", Resource = "*",
        Condition = { StringEquals = { "iam:AWSServiceName" = ["ec2fleet.amazonaws.com", "spot.amazonaws.com"] } } },
      # Optional: prices of on-demand VMs in the spending view.
      { Effect = "Allow", Action = "pricing:GetProducts", Resource = "*" },
    ]
  })
}

resource "aws_security_group" "hakopod_runners" {
  name   = "hakopod-runners"
  vpc_id = var.vpc_id
  egress {
    from_port   = 0
    to_port     = 0
    protocol    = "-1"
    cidr_blocks = ["0.0.0.0/0"]
  }
}

output "role_arn" { value = aws_iam_role.hakopod_actions.arn }
output "security_group_id" { value = aws_security_group.hakopod_runners.id }
```

Use subnets with a route to the internet (a NAT gateway, or a public subnet with
public IPs assigned on launch).

### Define the capacity

An installation administrator describes each account and region as a named
capacity. Write `capacity.toml`:

```toml
[[capacity]]
name = "aws-spot"
cloud = "aws"
region = "eu-central-1"
role_arn = "arn:aws:iam::123456789012:role/hakopod-actions"
# external_id = "..."               # optional; defaults to the installation's
subnet_ids = ["subnet-0abc1234"]
security_group_ids = ["sg-0abc1234"]
instance_types = ["c7i.xlarge", "c6i.xlarge", "m7i.xlarge"]
architecture = "amd64"              # or arm64, with Graviton types
spot = true                         # false: on-demand only
disk_gib = 100                      # encrypted gp3 root volume
max_instances = 20                  # hard ceiling across every pool, standbys included
image = "runs-on-full"              # default; or hakopod-minimal, ami-..., resolve:ssm:/...
warm_pool = 0                       # stopped standbys kept ready; see Warm pool
environments = ["shop/production"]  # project/environment pairs, or "*"
```

```sh
hakopod actions capacity set capacity.toml
hakopod actions capacity test aws-spot            # assume the role, read subnets and security groups
hakopod actions capacity test aws-spot --launch   # also start and terminate one t3.micro or t4g.micro
hakopod actions capacity build-image aws-spot     # hakopod-minimal only; list shows progress
```

The same is available as `GET`/`PUT /api/v1/settings/actions-capacity` with
`expected_revision`, and `POST /api/v1/settings/actions-capacity/{name}/test`.
Every change is audited. A capacity that a pool still uses cannot be removed;
move the pool off it first. In the dashboard, installation administrators
manage capacities under Settings → Actions VM capacity, and the runner pool
form's Capacity step picks between runner pods and a capacity.

| Setting | Allowed values |
| --- | --- |
| `instance_types` | 1–20 types of the capacity's architecture |
| `subnet_ids` | 1–10 subnets |
| `security_group_ids` | 1–5 groups; `test` warns about inbound rules |
| `disk_gib` | 20–2,000; default 100; at least 30 for `runs-on-full` |
| `max_instances` | 1–1,000 |
| `image` | `runs-on-full` (default), `hakopod-minimal`, `ami-…` or `resolve:ssm:/…` |
| `warm_pool` | 0–50, at most `max_instances`; default 0 |

### Use it from a pool

```toml
[services.ci]
replicas = 10

[services.ci.actions]
organization = "acme"
credential = "github-runner-token"
labels = ["hakopod-spot"]
idle_seconds = 120
capacity = "aws-spot"
spot_retries = 2   # default; 0 disables automatic reruns and raises an alarm
```

`capacity` is for GitHub pools only. The capacity decides the machine, so
`size`, `resources`, `architecture`, `node_name`, `workspace_size_gib` and
`cache` are refused alongside it. A release is refused if the pool's project and
environment are not listed in the capacity's `environments`.

When every instance of `max_instances` is in use, the pool waits without
registering more runners and its status says which capacity is full. Pool
status (`GET /api/v1/applications/{id}/actions`) shows each slot's instance ID,
type and spot or on-demand lifecycle, and the pool's spot interruptions.

### Runner images

| `image` | What boots | Runner start after launch¹ |
| --- | --- | --- |
| stock Ubuntu (before this setting) | Canonical's Ubuntu 24.04; Docker and the runner are installed on every boot | 73 s |
| `runs-on-full` | RunsOn's public copy of GitHub's Ubuntu 24.04 runner image: Docker, its runner build (2.338.2 in November 2026) and the GitHub-hosted toolchains | 16 s (x86: 18 s) |
| `hakopod-minimal` | Ubuntu 24.04 with Docker, runner 2.337.0 and a boot unit, built in your account | 24 s (x86: 51 s)² |
| `ami-…`, `resolve:ssm:/…` | your own Ubuntu-based image | depends on the image |

¹ Median of three on-demand launches of `t4g.small` (x86: two of `t3a.small`)
in us-east-2, from the launch call to the boot script starting `run.sh`, on the
instance's clock. GitHub then needs a few seconds to hand the runner its job.
² Every new volume reads its blocks lazily from the image's snapshot, so
`hakopod-minimal` pays for its first reads on every cold launch, and most on
the first launch after a build (31 to 42 s). A small first job (an image pull,
a shallow clone and reading the runner's files) finished 54 s after launch
against 43 s on `runs-on-full`; on x86 it took 3 to 4.5 minutes. Standbys of
either image start the runner in about 15 s, so use `hakopod-minimal` with a
warm pool, and not cold on x86.

`runs-on-full` is the default because it is as fast or faster than
`hakopod-minimal` on every cold launch, on both architectures, and needs no
image build.

**`runs-on-full`** resolves at launch to the newest image owned by AWS account
`135269210855` named `runs-on-v2.2-ubuntu24-full-x64-*` or `…-arm64-*`, cached
for an hour. RunsOn replaces these images about every 15 days; IDs are never
pinned. The runner is preinstalled in `/home/runner` (RunsOn's rebuild of the
upstream release, from github.com/runs-on/runner) and is used as is. The root
snapshot is 30 GiB, so `disk_gib` must be at least 30.

These images are published by RunsOn, not by Hakopod or GitHub. The image
repository (github.com/runs-on/runner-images-for-aws, MIT licensed) says they
are for use with RunsOn "or for your own usage". RunsOn's commercial license for
its own software also lists AMIs among what paying customers may use and
forbids offering the software as a hosted or runner service; it does not say
whether that covers the public images used without RunsOn. If that matters to
you, ask RunsOn, or use `hakopod-minimal` or your own image.

**`hakopod-minimal`** is built in the capacity's own account:

```sh
hakopod actions capacity build-image aws-spot
hakopod actions capacity list    # shows building, available or failed, and the AMI ID
```

The Actions worker launches stock Ubuntu 24.04 on one of the capacity's
instance types with an 8 GiB disk, installs Docker, runner 2.337.0 (SHA-256
checked) and its dependencies, masks snap, apt timers and other units a runner
does not need, and adds `hakopod-runner.service`, which reads the instance's
user data over IMDSv2 on every boot and runs it. The builder powers itself off;
Hakopod images it, tags the image and its snapshot with `hakopod-installation`
and `hakopod-capacity`, terminates the builder, and deregisters older Hakopod
images of that capacity with their snapshots. A build takes about
10 minutes, most of it waiting for the snapshot. A failed install leaves the builder running; the build is
marked failed after 45 minutes with the end of its console output. Launches
keep using the previous image until a new one is available, and wait with a
message if there is none yet. Rebuild to pick up Ubuntu updates.

**Your own image** must be Ubuntu-based with cloud-init. If it has Docker and
the runner in `/home/runner` or `/home/runner/actions-runner`, they are used;
anything missing is installed at boot.

### Warm pool

`warm_pool = N` keeps N stopped on-demand instances of the capacity's image.
A standby is launched with shutdown behaviour `stop`, boots once with user data
that sets up the runner user, reads the runner and Docker files (so its EBS
volume no longer fetches them lazily from the snapshot) and powers off. A
stopped standby costs only its EBS volume: with `disk_gib = 100`, about $8 a
month each.

When a job needs a runner, Hakopod claims a stopped standby (the database
decides which slot gets it), tags it with the slot, switches it to terminate on
shutdown, replaces its user data with the job's single-use JIT configuration
and starts it. The runner runs on that boot: on `hakopod-minimal` the boot unit
runs the new user data; on every other image the user data is a MIME multipart
document whose cloud-config runs `scripts-user` on every boot. The instance
powers off after its job and is terminated, like any runner. When no standby is
stopped, the job launches a cold instance (spot if the capacity uses spot).

Every 30 seconds the Actions worker refills the pool. Standbys count toward
`max_instances`: the pool holds at most `max_instances` minus the running
slots. Standbys of a superseded image (a new RunsOn release, a rebuilt
`hakopod-minimal`, a changed `image`) and standbys stuck booting or stopping
for 15 minutes are terminated and replaced. Set `warm_pool = 0` and wait a
minute before removing a capacity, so its standbys are terminated.

Measured on `t4g.small` in us-east-2: a standby takes 70 to 100 seconds to
prepare. From the claim to the runner starting took 15 s on both images
(median of three), against 16 s and 24 s for a cold launch, and Docker answered
about 19 s after the claim on both. Starting a
stopped instance is barely faster than launching one; what a standby saves is
the first, lazy reads of its EBS volume, which matter most for a freshly built
image. Pool status shows each slot's `instance_source`, `cold` or `standby`.

### Spot interruptions

GitHub fails a job whose runner disappears; it does not requeue it. When the
cloud reclaims a spot VM, Hakopod records the interruption, finds the job that
ran on it, waits for its workflow run to end and asks GitHub to rerun it. Nobody
has to do anything, and it works the same on AWS, Google Cloud and Azure.

1. **Find the job.** The **Workflow jobs** webhook described under
   [Scale to zero](#scale-to-zero) names it right away if it is set up. It is
   optional: without a delivery, Hakopod looks through the workflow runs of the
   pool's repository for a job that ran on exactly this runner. For an
   organization pool it looks through the 30 most recently pushed repositories
   that had a push in the last 30 days.
   The first look is 1 to 3 minutes after the interruption.
2. **Wait for the run.** GitHub refuses a rerun while any job of the run is
   queued or in progress. Hakopod reads the run about every 30 seconds at first
   and every 5 minutes later, for up to 24 hours. Pool status says **Waiting for the
   run to finish**.
3. **Check for newer work.** A rerun joins its concurrency group again, so it
   could cancel a newer run or put an old deploy over a newer one. If a newer run
   of the same workflow, branch and event exists, Hakopod does not rerun. For pull
   requests the old result no longer matters and pool status says so. For other
   events an alarm asks a person to decide. A later run of the same commit is not
   newer for `push`, `pull_request`, `merge_group` and `schedule` events. It is for
   every other event: two manual deploys of one commit can have other inputs.
4. **Rerun.** One lost job is rerun alone, together with the jobs that depend on
   it. Hakopod uses GitHub's **Re-run failed jobs** instead when the run lost
   several jobs, because GitHub refuses a second single-job rerun once the first
   has started, or when GitHub cancelled other jobs and none failed by itself. That
   is what a `fail-fast` matrix does to the healthy jobs beside a lost one.

Hakopod uses the pool's `jobs_credential` (or `credential`). It needs **Actions
read and write** permission on the repository, and must be able to list the
repositories of an organization pool.

**Re-run failed jobs does not know pools.** It repeats every failed and cancelled
job of the run, whichever runners they use. Hakopod does not use it when one of
those jobs belongs to a pool with `spot_retries = 0`, to runner pods, or to a pool
that has used its reruns for this run. It then reruns one lost job alone. If
GitHub refuses that job, Hakopod tries the next lost one with the credential of its
own pool. An alarm covers the lost jobs that are left. If GitHub had cancelled
other jobs, they stay cancelled and the run stays red, so an alarm asks you to
rerun them. The same happens to cancelled jobs when another job failed by itself.

A job without a known runner counts for every pool that has its labels. Jobs
outside Hakopod's pools, for example on GitHub's own runners, are repeated. A job
without any label (`runs-on` with only a runner group) could belong to any pool, so
Hakopod does not repeat it. A pool of another project counts once GitHub has
accepted one of its runners for this repository or its organization; a pool that
only names the repository does not.

Not every interrupted runner leads to a rerun. Hakopod leaves the run alone when
the runner was idle, the job finished in time, the run was cancelled, or
somebody else already reran the run. Jobs that failed on a VM that was not
reclaimed never start a rerun.

- `spot_retries` limits automatic reruns per workflow run. Put jobs that must
  not run twice, such as deploys, in a pool of their own labels with
  `spot_retries = 0`, or on pods. One exception remains: rerunning a job also
  runs the jobs that depend on it, on any pool. A deploy that `needs` a lost test
  job starts once the test passes. If such a job has `if: always()` and already
  ran, it runs a second time. GitHub's API does not show these dependencies, so
  Hakopod cannot check them.
- Each rerun lets the pool's next launches use on-demand capacity, one per lost
  job. A runner that is already idle may still pick the rerun up on spot. A
  scale-to-zero pool starts the runners its rerun needs, with or without the
  webhook.
- An instance type interrupted three times within 30 minutes is skipped for an
  hour. If every listed type is skipped, the pool launches on-demand.

**When a job is not rerun**, Hakopod raises the [alarm](alarms.md)
`actions-job-not-rerun` in the pool's project and environment. It names the
repository, the run and what to do, and uses the email and Slack settings that
other alarms use. The reasons are:

- GitHub refused the rerun or hid the run from the credential.
- The run used all its `spot_retries`, or `spot_retries` is 0.
- A newer run of the workflow exists and the event is not a pull request.
- The run lost several jobs, but Hakopod could rerun only one of them, or had
  already rerun another one when it learned about this one.
- The lost job was rerun, but GitHub had cancelled other jobs that Hakopod did not
  repeat.
- The job was running but was not found within the limits below.
- GitHub gave no usable answer for about 3 hours, or the run did not end within
  24 hours.

A rate limit, a server error or a network failure is retried and is not a
refusal. The alarm recovers when the run gets a new attempt, for example because
you rerun it in GitHub; Hakopod looks every 30 minutes. Its own rerun of a single
other job does not count. The alarm ends after 7 days otherwise. A successful automatic
rerun raises no alarm and stays in pool status.

Limits:

- A search covers runs created up to 7 days before the interruption: 500 runs
  of a repository, or 100 runs of each organization repository. It ends after 3
  hours. It also ends after GitHub refused two of its requests (HTTP 403), because
  each refusal pauses the credential for the pool's runners too.
- Hakopod reads at most 500 jobs of a run. A lost job beyond that raises an alarm
  if Hakopod knows that a job was running, and in a run that large only one lost
  job is rerun, alone.
- If no job was seen on the runner and some repositories, runs or jobs were left
  out, pool status says **Not checked** instead of **No job was running**. That
  includes organization repositories without a push in the last 30 days. A webhook
  that names the job within 24 hours of the interruption still starts the rerun.
- GitHub's API also says "cancelled" for a job that ran into `timeout-minutes`, so
  such a job can be repeated with the cancelled ones.
- A failed job that started after the lost one ended, such as a final check with
  `if: always()`, counts as a result of the lost job, not as a job that failed by
  itself. If GitHub also cancelled other jobs, it is repeated with them.
- A newer run is recognized by its workflow, branch and event. Two tags are two
  branches to GitHub, so a newer tag does not stop the rerun of an older one. Nor
  does a newer run from another event: a manual deploy does not stop the rerun of an
  older push deploy.
- For a push, a schedule, a merge queue, `pull_request` and `pull_request_target`,
  a newer run of the same commit counts as the same work and does not stop the
  rerun. If one workflow deploys a preview and removes it when the pull request
  closes, a lost deploy can be rerun after the removal. Run such a deploy on a pool
  with `spot_retries = 0`.
- Hakopod does not notice a rollback that you make by rerunning an older run in
  GitHub. That gives the older run a new attempt, not a newer run, so a lost deploy
  of the later run can be rerun over the rollback. Put deploys on a pool with
  `spot_retries = 0`, or roll back with a new run.
- If you remove the pool while a rerun is still waiting, Hakopod stops checking
  the run. Pool status is gone with the pool, and no alarm is raised.
- GitHub does not say why a job failed. A job that fails by itself on a VM that
  the cloud reclaims moments later counts as lost.
- If somebody else reran the run before Hakopod asked, Hakopod does not check that
  the new attempt includes the lost job. It does know what its own reruns include.
- A run whose result is "cancelled" is left alone without an alarm. GitHub does not
  say who cancelled it: a person, a newer run of its concurrency group, or a runner
  that reported its lost job as cancelled when nothing else failed.
- After the upgrade to this version, an idle pool of another project counts from
  its next runner on, if none of its runners or jobs were on record.
- An interruption is recorded only while the cloud still lists the VM. If Hakopod
  or its access to the cloud is down until the VM drops off that list, the job is
  not rerun and no alarm is raised.
- Azure stops reporting an eviction it has not finished yet once the VM is gone.
  If the runner is cleaned up in that short window, the interruption is not
  recorded and the job is not rerun.
- Interruptions recorded before the upgrade to this version are not looked at
  again.
- This covers jobs on single-use cloud VMs and GitHub only. Jobs in runner pods
  on spot nodes that you joined to the cluster are not rerun.

### Cleanup

The Actions worker sweeps every capacity every 30 seconds and terminates instances
tagged with this installation that belong to no slot or to a removed pool, a
second instance launched for the same slot, and any that have run longer than
`timeout_minutes` plus 15 minutes. Standbys and image builders are left to the
warm pool and the image build, which remove their own. A slot being drained keeps its VM until its
job finishes; the pool then terminates it. That includes idle runners: a VM waiting for a job is replaced after
that time. Each VM also stops its runner after the same limit on its own, so it
does not outlive an unreachable control plane. GitHub runners of vanished
instances are removed by the normal slot cleanup.

### Acceptance in a real account

`.github/workflows/actions-vm-acceptance.yml` runs by hand only. It exchanges
the workflow's GitHub OIDC token for the role through Hakopod's own web
identity code, assumes the same role again with the external ID as a capacity
would, checks the subnet and security group, launches one `t4g.nano` spot
instance whose user data powers it off, finds it by its tags, makes sure a
client for another installation refuses to terminate it, then terminates it.
A run takes a few minutes and costs a fraction of a cent.

The role trusts the repository's `main` branch through GitHub OIDC and itself
with the external ID, and carries the policy above. Store its ARN as the
repository secret `HAKOPOD_ACTIONS_VM_ROLE_ARN`, and pass a subnet with
outbound internet access and an egress-only security group when starting the
workflow.

```hcl
variable "repository" { default = "hakopod/hakopod" }

data "aws_caller_identity" "current" {}

resource "aws_iam_openid_connect_provider" "github" {
  url            = "https://token.actions.githubusercontent.com"
  client_id_list = ["sts.amazonaws.com"]
}

resource "aws_iam_role" "hakopod_acceptance" {
  name = "hakopod-actions-acceptance"
  assume_role_policy = jsonencode({
    Version = "2012-10-17"
    Statement = [
      {
        Effect    = "Allow"
        Principal = { Federated = aws_iam_openid_connect_provider.github.arn }
        Action    = "sts:AssumeRoleWithWebIdentity"
        Condition = {
          StringEquals = {
            "token.actions.githubusercontent.com:aud" = "sts.amazonaws.com"
            "token.actions.githubusercontent.com:sub" = "repo:${var.repository}:ref:refs/heads/main"
          }
        }
      },
      {
        # The workflow then assumes the role again, as a capacity would.
        Effect    = "Allow"
        Principal = { AWS = "arn:aws:iam::${data.aws_caller_identity.current.account_id}:role/hakopod-actions-acceptance" }
        Action    = "sts:AssumeRole"
        Condition = { StringEquals = { "sts:ExternalId" = "hakopod-acceptance" } }
      },
    ]
  })
}
```

Give it the permissions policy above, with the `TerminateInstances` condition
changed to `StringLike` on `acceptance-*`: each run tags its instance with a
fresh `acceptance-...` installation ID. Create the role before adding the second
trust statement if IAM rejects a principal that does not exist yet.

`TestAcceptanceRunnerImages` in `internal/actions/vm/aws/acceptance_test.go`
(same variables, run by hand with `HAKOPOD_AWS_ACCEPTANCE=1`) measures runner
start on `t4g.small` on-demand: a cold launch from stock Ubuntu, from
`runs-on-full` and from a `hakopod-minimal` image it builds, and a standby of
each image prepared, stopped, claimed with new user data and started. It
replaces `run.sh` with a check that Docker answers and `config.sh --version`
runs, so no GitHub runner is registered, and proves with a nonce that the new
user data ran on the standby's next boot. It needs the policy above with the
warm pool and image statements. A run takes about 15 minutes, mostly waiting
for the image, and costs a few cents; it terminates its instances and deletes
its image and snapshot.

Not verified yet: an actual spot interruption followed by a rerun, and a real
GitHub job on a VM (the acceptance tests stop where `run.sh` would start).

## Run jobs on Google Cloud VMs

A capacity with `cloud = "gcp"` runs each job on a single-use Compute Engine
VM in your own project, Spot by default. Everything under
[Run jobs on AWS VMs](#run-jobs-on-aws-vms) applies (the pool settings, the
single-use JIT configuration, the warm pool, reruns and cleanup), with these
differences:

- **Credentials.** Hakopod impersonates a service account in your project from
  its own Google identity. That identity is the metadata server's service
  account when Hakopod runs on a GCE VM or GKE, or the service account key file
  named by `GOOGLE_APPLICATION_CREDENTIALS`. Workload identity federation files
  and gcloud user credentials are not read yet. Runner VMs get no service
  account, so a job holds no Google credential.
- **Images.** RunsOn publishes no Compute Engine image, so the default is
  `hakopod-minimal`: the Actions worker builds it in your project on its own the
  first time, from Ubuntu 24.04, in about ten minutes. Until it is available,
  launches are refused with a message. You can also name your own Ubuntu image
  as `projects/PROJECT/global/images/NAME`, or an image family as
  `projects/PROJECT/global/images/family/FAMILY`; a family is resolved to its
  current image at launch.
- **Shutdown.** Compute Engine stops a VM that powers itself off; it does not
  delete it. Hakopod deletes a runner once its slot is done, and the sweep
  deletes stopped runners that no longer belong to a slot.
- **Spot preemption.** Compute Engine gives a Spot VM 30 seconds and then stops
  it. Hakopod reads the zone's `compute.instances.preempted` operations to tell
  a preemption from a normal shutdown, and checks the VM again when the job's
  failure arrives, so the rerun does not depend on a sweep seeing the
  preemption first.
- **Network.** Runners get an ephemeral external IP for outbound traffic.
  Nothing inbound is needed. `test` warns about firewall rules that let the
  internet reach every VM on the network, such as the default network's
  `default-allow-ssh`. Project-wide SSH keys are blocked on runner VMs.

This has been tested against a fake Compute Engine API only, not yet against a
real project. Try it with a small `max_instances` first.

### Prepare the Google Cloud project

Create a service account for Hakopod to impersonate, a custom role with only
what the capacity uses, and let Hakopod's own identity impersonate it.
`HAKOPOD_IDENTITY` is that identity's email, for example the GKE workload's
service account.

```sh
PROJECT=my-project
gcloud services enable compute.googleapis.com iamcredentials.googleapis.com --project "$PROJECT"
gcloud iam service-accounts create hakopod-actions --project "$PROJECT"
gcloud iam roles create hakopodActions --project "$PROJECT" --title "Hakopod Actions runners" --permissions \
compute.instances.create,compute.instances.get,compute.instances.list,compute.instances.delete,\
compute.instances.start,compute.instances.setLabels,compute.instances.setMetadata,\
compute.instances.getSerialPortOutput,compute.disks.create,compute.disks.setLabels,compute.disks.useReadOnly,\
compute.subnetworks.get,compute.subnetworks.use,compute.subnetworks.useExternalIp,\
compute.zoneOperations.get,compute.zoneOperations.list,compute.globalOperations.get,\
compute.images.create,compute.images.get,compute.images.list,compute.images.delete,\
compute.images.useReadOnly,compute.images.getFromFamily,compute.firewalls.list
gcloud projects add-iam-policy-binding "$PROJECT" \
  --member "serviceAccount:hakopod-actions@$PROJECT.iam.gserviceaccount.com" \
  --role "projects/$PROJECT/roles/hakopodActions"
gcloud iam service-accounts add-iam-policy-binding "hakopod-actions@$PROJECT.iam.gserviceaccount.com" \
  --project "$PROJECT" --member "serviceAccount:$HAKOPOD_IDENTITY" \
  --role roles/iam.serviceAccountTokenCreator
```

Hakopod checks the `hakopod-installation` label and the matching tags in
instance metadata before it changes or deletes anything, as it checks tags on
AWS. Compute Engine IAM cannot require a label on delete. To confine the role
to Hakopod's VMs as well, add an IAM condition to the project binding:
`resource.type != "compute.googleapis.com/Instance" || resource.name.extract("/instances/{name}").startsWith("hakopod-")`
(not yet tried against a real project).
Every runner, standby and image builder is named `hakopod-…`.

### Define a Google Cloud capacity

```toml
[[capacity]]
name = "gcp-spot"
cloud = "gcp"
project = "my-project"
region = "us-central1"
zones = ["us-central1-a", "us-central1-b", "us-central1-f"]   # tried in order
service_account = "hakopod-actions@my-project.iam.gserviceaccount.com"
subnet_ids = ["default"]                     # one subnetwork in the region
instance_types = ["t2a-standard-2", "c4a-standard-2"]         # machine types, tried in order
architecture = "arm64"                       # or amd64, with e2, n2d, c3 and similar types
spot = true
disk_gib = 100                               # pd-balanced, or hyperdisk-balanced on c4, c4a, n4 and similar series
max_instances = 20
image = "hakopod-minimal"                    # default; or projects/PROJECT/global/images/[family/]NAME
warm_pool = 0
environments = ["shop/production"]
```

`hakopod actions capacity test gcp-spot` impersonates the service account,
reads the subnetwork and lists firewall rules. With `--launch`, it also starts
and deletes one `e2-micro` (amd64) or `t2a-standard-1` (arm64). Each machine
type is tried in each zone until Compute Engine has capacity, so list more
than one of both where you can.

| Setting | Allowed values |
| --- | --- |
| `project` | a project ID |
| `zones` | 1–10 zones of `region` |
| `service_account` | a service account email |
| `subnet_ids` | exactly one subnetwork name in `region` |
| `instance_types` | 1–20 machine types of the capacity's architecture |
| `image` | `hakopod-minimal` (default) or `projects/…/global/images/[family/]…` |

`role_arn`, `external_id` and `security_group_ids` are AWS settings and are
refused on a Google Cloud capacity.

## Run jobs on Azure VMs

A capacity with `cloud = "azure"` runs each job on a single-use Azure VM in a
resource group of your own subscription, Spot by default. Everything under
[Run jobs on AWS VMs](#run-jobs-on-aws-vms) applies (the pool settings, the
single-use JIT configuration, reruns and cleanup), with these differences:

- **Credentials.** Hakopod calls Azure as its own identity, which you grant a
  custom role on the runners' resource group. Hakopod looks for it in this
  order: AKS workload identity (`AZURE_TENANT_ID`, `AZURE_CLIENT_ID` and
  `AZURE_FEDERATED_TOKEN_FILE`), an app registration's client secret
  (`AZURE_TENANT_ID`, `AZURE_CLIENT_ID` and `AZURE_CLIENT_SECRET`), then the
  managed identity of the Azure VM it runs on (a user-assigned one when
  `AZURE_CLIENT_ID` is set). A Hakopod outside Azure, for example on EC2, uses
  the client secret. Nothing is stored per capacity, and runner VMs get no
  identity, so a job holds no Azure credential.
- **Images.** The default, `ubuntu-24.04`, is Canonical's Ubuntu 24.04 LTS
  marketplace image (`Canonical:ubuntu-24_04-lts:server:latest`, or
  `server-arm64`); the boot script installs Docker and the pinned runner on
  every job, which adds a minute or two to its start. You can name another
  Ubuntu image as a marketplace URN `publisher:offer:sku:version` or as an
  image or gallery image version resource ID. `runs-on-full` and
  `hakopod-minimal` are not available on Azure yet, and neither is the warm
  pool: `warm_pool` must be 0.
- **Shutdown.** A VM that powers itself off is stopped but still allocated,
  and Azure keeps billing it. Hakopod deletes a runner once its slot is done,
  and the sweep deletes stopped runners that no longer belong to a slot. The
  NIC, public IP and OS disk are created with the VM and deleted with it.
- **Spot eviction.** Spot VMs use the `Deallocate` eviction policy and a
  maximum price of -1 (never evicted for price), so an evicted VM stays
  readable as deallocated; Hakopod never deallocates a runner, so a
  deallocated Spot VM counts as interrupted. Azure gives at least 30 seconds'
  notice as a `Preempt` scheduled event; the runner watches the instance
  metadata service for one naming its VM and stops the runner at once.
- **Network.** Each runner gets a Standard public IP, which admits nothing
  inbound unless an NSG rule allows it and gives the runner its way out to
  GitHub, so no NAT gateway is needed. `test` refuses a subnet outside the
  capacity's region and warns about NSG rules on the subnet that allow inbound
  traffic from the internet. Password login is off, and the VM's only SSH key
  is a throwaway whose private half Hakopod never keeps.
- **Launch time.** Azure reports a VM created once it has booted far enough
  to report in, so a launch takes a minute or more; `test --launch` waits up
  to four minutes.

This has been tested against a fake Azure Resource Manager API only, not yet
against a real subscription. Try it with a small `max_instances` first.

### Prepare the Azure subscription

First find Hakopod's own identity and its principal ID:

```sh
# Hakopod on an Azure VM: its system-assigned managed identity
az vm identity assign --resource-group HAKOPOD_RG --name HAKOPOD_VM --query systemAssignedIdentity -o tsv
# Hakopod on AKS with workload identity: the user-assigned identity
az identity show --resource-group HAKOPOD_RG --name HAKOPOD_IDENTITY --query principalId -o tsv
# Hakopod outside Azure: an app registration. Set its appId, password and
# tenant as AZURE_CLIENT_ID, AZURE_CLIENT_SECRET and AZURE_TENANT_ID in
# Hakopod's environment and restart it.
az ad sp create-for-rbac --name hakopod-control-plane
az ad sp show --id APP_ID --query id -o tsv
```

Save this custom role as `hakopod-role.json`, with your subscription ID. It
lets Hakopod create, read and delete VMs with their NICs, public IPs and
disks, join the subnet, and read what `test` checks.

```json
{
  "Name": "Hakopod Actions runners",
  "Description": "Launch and delete single-use GitHub Actions runner VMs.",
  "Actions": [
    "Microsoft.Resources/subscriptions/resourceGroups/read",
    "Microsoft.Compute/virtualMachines/read",
    "Microsoft.Compute/virtualMachines/write",
    "Microsoft.Compute/virtualMachines/delete",
    "Microsoft.Compute/virtualMachines/retrieveBootDiagnosticsData/action",
    "Microsoft.Compute/disks/read",
    "Microsoft.Compute/disks/write",
    "Microsoft.Compute/disks/delete",
    "Microsoft.Compute/locations/operations/read",
    "Microsoft.Network/networkInterfaces/read",
    "Microsoft.Network/networkInterfaces/write",
    "Microsoft.Network/networkInterfaces/delete",
    "Microsoft.Network/networkInterfaces/join/action",
    "Microsoft.Network/publicIPAddresses/read",
    "Microsoft.Network/publicIPAddresses/write",
    "Microsoft.Network/publicIPAddresses/delete",
    "Microsoft.Network/publicIPAddresses/join/action",
    "Microsoft.Network/virtualNetworks/read",
    "Microsoft.Network/virtualNetworks/subnets/read",
    "Microsoft.Network/virtualNetworks/subnets/join/action",
    "Microsoft.Network/networkSecurityGroups/read"
  ],
  "AssignableScopes": ["/subscriptions/SUBSCRIPTION_ID"]
}
```

Then create the resource group, a network if you have none in the region,
the role, and its assignments: on the resource group, and on the VNet for
the subnet join (skip the second when the VNet is in the same resource
group). Give runners a resource group of their own: Hakopod only changes VMs
tagged with its `hakopod-installation`, but the role covers the whole group.

```sh
SUBSCRIPTION=00000000-0000-0000-0000-000000000000
RG=hakopod-runners
LOCATION=eastus
HAKOPOD_PRINCIPAL=00000000-0000-0000-0000-000000000000   # from above
az account set --subscription "$SUBSCRIPTION"
az group create --name "$RG" --location "$LOCATION"
az network vnet create --resource-group "$RG" --location "$LOCATION" --name hakopod-runners \
  --address-prefixes 10.42.0.0/16 --subnet-name runners --subnet-prefixes 10.42.0.0/20
SUBNET=$(az network vnet subnet show --resource-group "$RG" --vnet-name hakopod-runners --name runners --query id -o tsv)
az role definition create --role-definition @hakopod-role.json
az role assignment create --assignee-object-id "$HAKOPOD_PRINCIPAL" --assignee-principal-type ServicePrincipal \
  --role "Hakopod Actions runners" --scope "/subscriptions/$SUBSCRIPTION/resourceGroups/$RG"
az role assignment create --assignee-object-id "$HAKOPOD_PRINCIPAL" --assignee-principal-type ServicePrincipal \
  --role "Hakopod Actions runners" --scope "${SUBNET%/subnets/*}"
```

To use your own gallery image, also grant the identity
`Microsoft.Compute/galleries/images/versions/read` on it. Spot VMs draw on
the subscription's separate Spot vCPU quota for the region; raise it under
**Quotas** if launches report `QuotaExceeded`.

### Define an Azure capacity

```toml
[[capacity]]
name = "azure-spot"
cloud = "azure"
subscription_id = "00000000-0000-0000-0000-000000000000"
resource_group = "hakopod-runners"
region = "eastus"                            # an Azure location
zones = ["1", "2", "3"]                      # optional; tried in order
subnet_ids = ["/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/hakopod-runners/providers/Microsoft.Network/virtualNetworks/hakopod-runners/subnets/runners"]
instance_types = ["Standard_D4as_v5", "Standard_D4s_v5", "Standard_D4ads_v5"]   # VM sizes, tried in order
architecture = "amd64"                       # or arm64, with Dpsv5, Dpsv6 and similar sizes
spot = true
disk_gib = 100                               # Standard SSD OS disk
max_instances = 20
image = "ubuntu-24.04"                       # default; or a URN or image resource ID
environments = ["shop/production"]
```

`hakopod actions capacity test azure-spot` reads the resource group, the
subnet's virtual network and the subnet's network security group. With
`--launch`, it also starts and deletes one `Standard_B1s` (amd64) or
`Standard_B2pts_v2` (arm64), on-demand. Each VM size is tried in each zone
until Azure has capacity; a create that fails for capacity, such as
`SkuNotAvailable`, `AllocationFailed`, `ZonalAllocationFailed` or a quota
error, is deleted and the next size or zone is tried.

| Setting | Allowed values |
| --- | --- |
| `subscription_id` | a subscription ID (GUID) |
| `resource_group` | a resource group name: 1–90 letters, digits, `-_.()`, not ending in `.` |
| `region` | an Azure location such as `eastus` |
| `zones` | optional, up to 3 availability zones such as `"1"`; empty launches without a zone |
| `subnet_ids` | exactly one subnet resource ID in `region` |
| `instance_types` | 1–20 VM sizes `Standard_…` of the capacity's architecture |
| `image` | `ubuntu-24.04` (default), a `publisher:offer:sku:version` URN, or an image resource ID |
| `warm_pool` | 0 |

`role_arn`, `external_id`, `security_group_ids`, `project` and
`service_account` are AWS and Google Cloud settings and are refused on an
Azure capacity.

## Spending

An application with a pool on VMs has a **Spending** tab: the estimated compute
cost for the last 24 hours, 7, 30 or 90 days or your own dates, split into spot
and on-demand by day (by hour for a day or less, by week above 92 days), with VM
hours, interruptions, and a breakdown by pool, instance type and repository.
Days begin at midnight in your browser's time zone, and weeks on Monday. The same figures come from
`GET /api/v1/applications/{id}/actions/spending`, which agents can read over MCP
and the CLI calls by its operation name. It needs `deployments:read` on the
application:

```sh
hakopod api call getApplicationActionsSpending --project shop --environment production \
  --path-json '{"id":"APPLICATION_ID"}' \
  --query-json '{"from":"2027-01-01T00:00:00Z","time_zone":"Europe/Berlin"}'
```

Counting starts when the version with this feature is installed. Nothing
recorded VMs before that, so earlier spending cannot be shown; the tab names
the date.

What is counted:

- Every VM that ran for a pool, from its launch until the cloud says it stopped,
  including the time it booted or waited for a job. A running VM counts up to
  now. If Hakopod could not see the VM end, it ends within a minute of the last
  time it was seen.
- Not a launch that never ran, for example because the cloud had no room or
  refused it.
- A [warm pool](#warm-pool) standby from the moment a job claims it.
- The clouds' own rules: at least one minute on AWS and Google Cloud, whole
  minutes rounded down on Azure, and nothing for a spot VM that AWS took back
  in its first hour or Google Cloud in its first minute.

What is left out: disks, public IPv4 addresses, data transfer, preparing and
storing waiting standbys, `hakopod-minimal` image builds, test launches, tax,
discounts, savings plans and credits. **The figures are an estimate. The cloud
bill is the authority.** They have not been compared with a real cloud bill.

Prices are read from the cloud and never built in:

| Cloud | Spot | On-demand |
| --- | --- | --- |
| AWS | Price history of the type and zone; each UTC hour at the price it began with | Price List API, with the optional `pricing:GetProducts` permission |
| Azure | Public Retail Prices API, the price when the VM was priced | Public Retail Prices API |
| Google Cloud | Not read | Not read |

Google Cloud publishes prices only through the Cloud Billing Catalog API, which
the setup below does not enable, so its VMs are listed with their hours and
without a price. A VM without a price is never counted as 0: the tab says how
many are missing from the total and why. Hakopod keeps trying, at most once an
hour while a price is refused or not listed, and fills it in for past VMs too.
It cannot fill in an AWS spot price for a VM older than 89 days, whose price
history is gone, or for one that ended before its zone was known, and the tab
says so. Prices are read
apart from launches and jobs, which never wait for one. Only the machine type
and region (and zone on AWS) are sent. Amounts in different currencies are
shown side by side and never added.

"Saved by using spot" compares spot VMs with the on-demand price of the same
type, for the VMs where both prices are known.

Usage is kept for 400 days after a VM ends, also when its pool is removed or
renamed. Deleting the application deletes its usage.

## Isolation and capacity

Each single-job runner has its own Docker daemon inside gVisor. Docker actions,
job containers, service containers and Docker builds use that daemon. No host
Docker socket, host directory or Kubernetes credential is mounted. This is a
Linux sandbox; arbitrary devices, kernel modules and nested VMs are unavailable.

The declared per-slot CPU and memory budget includes the runner, Docker sidecar
and 512 MiB/100m sandbox allowance. At least 4 GiB of memory limit is required.
Workspaces default to 2 GiB of temporary disk. Set `actions.workspace_size_gib`
to 2–16 GiB for larger jobs. Source, tools, Docker images and build files share
this disk allowance. The node reserves it plus container/log headroom before
scheduling each slot; all workspace and Docker data is deleted after every job.
VFS is the fallback Docker storage driver. On a node that has passed the
`shared-overlay2-v1` qualification, fresh GitHub job pods use the same
bounded workspace for overlay2 data. Each job still receives a clean workspace;
the profile does not persist Docker layers or files between jobs. The maximum
lifetime includes startup and waiting for a job. Jobs requiring more disk or a
different runtime must use another runner type.

The GitHub runner-management token stays in control-plane secret storage. A pod
gets only its one-job JIT registration. Configuring this pool does not replace
Hakopod's application build provider.

## Reusing dependencies across jobs

Each job starts with a clean workspace, including with the optional shared
workspace profile. Use GitHub's `actions/cache` or the
cache option in an official setup action to download dependencies saved by a
previous job. GitHub stores the cache; runner workspaces and Docker daemons
remain private to one job. No extra Hakopod secret or persistent volume is
needed. Existing pools use the same workflow configuration after an upgrade.

For example, cache npm's downloaded packages using the lockfile as the key:

```yaml
steps:
  - uses: actions/checkout@v4
  - uses: actions/setup-node@v4
    with:
      node-version: '22'
  - uses: actions/cache@caa296126883cff596d87d8935842f9db880ef25 # v5
    with:
      path: ~/.npm
      key: ${{ runner.os }}-${{ runner.arch }}-npm-${{ hashFiles('**/package-lock.json') }}
      restore-keys: |
        ${{ runner.os }}-${{ runner.arch }}-npm-
  - run: npm ci
```

Choose the Node version required by your project; a cache does not install the
toolchain. `actions/setup-node` with `cache: npm` is an
alternative to a separate cache step. For other languages, cache the package
manager's download directory and include the dependency lockfile, operating
system and architecture in the key. Compiled dependencies also need a matching
compiler or runtime version. Run the package manager after restoration so a
fallback cache cannot replace lockfile validation.

GitHub enforces repository and branch access for these caches. The default
branch's cache may be restored from other branches, and pull requests can read
caches available to their base branch. Cache dependency downloads and build
outputs, never tokens, credentials or private files that a repository's pull
request authors should not read. Caches are an optimization: GitHub can evict
them, and a missing cache must leave the workflow able to install dependencies.

Runner 2.337.0 supports the current cache service and `actions/cache@v5`.
The promoted runner image includes tar and zstd, with archive round trips
smoke-tested on AMD64 and ARM64. The cache action selects zstd when present,
otherwise gzip. Existing saved image references remain valid: after the server
upgrade, busy runners finish their job and replacement runners use the promoted
image. Compression is part of GitHub's cache version, so the first zstd job can
miss an older gzip cache and populate a new one. A job container must provide
its own compatible archive tools. Installation firewalls must allow
GitHub Actions cache traffic, including `results-receiver.actions.githubusercontent.com`
and `*.blob.core.windows.net`, over HTTPS. The managed namespace's public egress
rule already permits this traffic without granting private-network access.

The cache mode in `actions-live.yml` saves a bounded fixture in one real managed
job, restores it in a different single-job runner, and checks an exact cache hit
and SHA-256. Its run-specific key can be removed after acceptance. A successful
archive smoke check alone does not verify GitHub upload, download or cross-job
reuse; consult the release verification record for the completed cache run.

## Docker Hub pull-through mirror

Every job starts with an empty Docker data directory, so each job pulls its
service and job images again. The managed-actions module also installs a Docker
Hub pull-through mirror, `registry-mirror` in the `hakopod-actions-mirror`
namespace. Runner Docker daemons try the mirror first. After the first pull,
public Docker Hub images such as `postgres` and `redis` come from inside the
cluster.

- The mirror caches public Docker Hub images only. It has no credentials. A
  private Docker Hub image fails on the mirror and Docker pulls it from Docker
  Hub directly with the job's own login, which is never sent to the mirror.
- Images from other registries, such as GHCR, are not mirrored.
- If the mirror is missing or down, Docker pulls from Docker Hub directly.
  Existing installations get the mirror the next time the managed-actions
  module runs.
- Runner pods can reach this one pod on TCP 5000 and nothing else in the
  cluster. A runner on an internal-only network gets no mirror access.
- The mirror is shared by every pool in the installation. A job can tell from
  pull timing whether another job recently pulled the same public image. Image
  contents are verified by digest, so a job cannot change what another job
  receives.
- The cache is an `emptyDir` of at most 20 GiB. A restart empties it, and Docker
  Hub entries expire after seven days.
- GitHub and GitLab runners use the mirror. Bitbucket runners do not yet.

## Building images for another architecture

`docker/setup-qemu-action` registers interpreters through the kernel's
`binfmt_misc` filesystem. The managed gVisor sandbox does not provide this
filesystem, so that action fails with `cannot mount binfmt_misc` even when the
nested Docker container requests `--privileged`. Do not add host mounts or
switch runners to a privileged host runtime to bypass this failure.

BuildKit has a separate user-space emulator path for Dockerfile `RUN`
instructions. The [runtime acceptance run](https://github.com/hakopod/hakopod/actions/runs/36533856191)
verified both AMD64 and ARM64 Dockerfile `RUN` instructions from each host
architecture with the pinned BuildKit image below, inside the managed gVisor
sandbox. This does not enable foreign
architecture `docker run` commands or arbitrary cross-architecture job containers.

For a BuildKit cross-build, omit `docker/setup-qemu-action` and configure a
container builder with its bundled emulators and native snapshotter:

```yaml
steps:
  - uses: actions/checkout@v4
  - uses: docker/setup-buildx-action@v3
    with:
      driver: docker-container
      # The single-job pod removes its whole private workspace on exit.
      cleanup: false
      driver-opts: |
        image=moby/buildkit:v0.33.0@sha256:6c2fa84a6b61ccd72899dde4239f8d5717f05f9a8ca6f3cad185fb1a95a94de3
      buildkitd-flags: --oci-worker-snapshotter=native
  # Authenticate to your registry before a build that pushes images.
  - uses: docker/build-push-action@v6
    with:
      context: .
      platforms: linux/amd64,linux/arm64
      push: false
      outputs: type=oci,dest=/tmp/image.tar
```

Both emulation and the native snapshotter consume the same per-job CPU, memory
and workspace limits. Emulated compilation may be substantially slower than a
native build. Native pools for each architecture remain an alternative for large
builds.

For languages with a native cross-compiler, keep compilation on the runner's
architecture and use emulation only for target execution. For example, a Go
build can use `FROM --platform=$BUILDPLATFORM golang:...` in its compile stage,
declare `ARG TARGETARCH`, and run `CGO_ENABLED=0 GOARCH="$TARGETARCH" go build`.
Use your verified digest-pinned compiler image. This avoids emulating the Go
compiler; CGO and architecture-specific system dependencies need a matching
cross-toolchain or a native pool. The runtime gate measures this route
separately from the fully emulated compiler route and executes both resulting
programs on their target architectures.

Local BuildKit cache disappears when an ephemeral runner is removed. To reuse
cache across jobs, add a private, repository-scoped registry cache to the
`docker/build-push-action` configuration after registry authentication:

```yaml
cache-from: type=registry,ref=ghcr.io/your-team/your-app:buildcache
cache-to: type=registry,ref=ghcr.io/your-team/your-app:buildcache,mode=max
```

Give unrelated repositories or trust boundaries separate cache references and
appropriate registry permissions. Registry cache is configured by the workflow;
Hakopod does not share private runner workspaces or Docker daemons between jobs.
The same-builder warm-cache result in the runtime report does not measure remote
cache download time or prove a cache hit in a subsequent GitHub job.

Use `cleanup: false` on `docker/setup-buildx-action` for these ephemeral runners.
Buildx's default cleanup deletes the compiler cache file by file through the
nested Docker API; the larger runtime acceptance build exceeded that API
request deadline on both host architectures. The pod owns its private Docker
daemon and workspace, so pod removal already reclaims them after the job. For
manual builders, `docker buildx rm --keep-state <builder>` stops the builder
without traversing its cache; retained state lasts only until the pod is removed.
Do not use this cleanup advice for a persistent shared runner.

## Updates and removal

Scaling down, pausing, configuration changes and license expiry drain busy jobs.
Draining and cleanup-pending runners continue to count against the pool's replica
limit. Completed runners are removed before replacements are registered.

Deleting a service cancels its running jobs. GitHub cleanup retries after API
outages; the application's Services page retains the cleanup status after its
service card disappears. Keep the application credential until cleanup finishes.
Application metadata cannot be deleted while registration cleanup remains.

Cloud requires a trusted Cloud Team grant and a separately provisioned eligible
sandbox node. User TOML cannot enable a Cloud entitlement. A runtime with no
trusted Cloud entitlement resolver fails closed.

## Verification

The implementation has tests for interrupted registration, missing JIT config,
draining capacity, expiry, deletion retries, secret isolation and lost controller
claims. These use real isolated PostgreSQL with deterministic provider failures.
`actions-live.yml` separately exercises real GitHub jobs through the product pod
builder; its credentials are single-job registrations, never the repository
administration token. Consult the release verification record for actual runs
and architecture coverage.

`actions-runtime.yml` runs a separate credential-free acceptance gate on both
AMD64 and ARM64 GitHub-hosted machines. The harness exports the product's runner
pod, namespace policies and quotas, then applies them only to a fresh named
`k3d-hakopod-dev` cluster. It checks:

- Compilation and execution of a Go checksum program on both target
  architectures, including execution of the compiler through BuildKit's
  user-space emulator.
- A multi-architecture manifest pushed to an isolated registry inside the
  sandbox, both platform images pulled back, and their programs executed again.
- Two simultaneous BuildKit requests with two worker operations allowed at a
  time, an intentionally failed build and successful reuse of its builder.
- Service DNS, workspace bind mounts, published loopback ports, namespace
  ingress and egress denial, and Kubernetes API denial with live reachability
  controls.
- Observation of the actual running runner image and removal of that observation
  after its pod is deleted; Docker sidecar restart before a build starts.
- A bounded 2.25 GiB write to a 2 GiB workspace, eviction within three minutes of
  the write, and a new pod for the same slot with no previous workspace, images
  or containers.

The gate runs on relevant pull requests, changes to `main`, and manual
dispatches. It tests the image digest pinned by that engine revision. Changes to
runner-image source are built and smoke-tested by `actions-runner-image.yml`;
promoting that image also requires updating the engine's digest pin and passing
this runtime gate. A pass against the previous pin does not qualify an
unpublished candidate image.

The `actions-runtime-<host>` artifact contains `report.json`, bounded fixture
logs and pod diagnostics. The report records phase times, manifest digest,
configured limits, sampled CPU, memory and disk peaks, and cleanup outcomes.
Startup is split using Kubernetes container timestamps, including the runner
file-copy step. Build timing separates builder startup, cold compilation and
push, native versus emulated compiler vertices, a warm-cache repeat and the
native cross-compiler route. The latter reuses already-downloaded base images.
Peaks are lower bounds sampled between checks; they are not continuous resource
profiles. A failed or missing gate is not successful runtime evidence.

This gate establishes a bounded acceptance workload, not an enterprise fleet
capacity claim: one active runner with a 2-core/4 GiB slot budget, an 8 GiB
workspace and two concurrent build requests on a 6 GiB disposable node. The
isolation probe adds a separate 64 MiB test pod briefly. Node loss, multi-node
scheduling, long-running fleet churn and provider quota behavior need their own
capacity and failure evidence. Do not extrapolate this workload's timings to a
larger fleet or an application's compiler, dependency graph and registry.

The slot budget includes the sandbox and is split between its containers. In
this 2-core fixture, the runner container and the Docker sidecar each have a
950m CPU limit, with 100m reserved for the sandbox. A shell compilation and a
BuildKit compilation therefore have different CPU ceilings. The pod's declared
2-core total is not a 2-core limit for each container. Startup timings on these
fresh CI nodes also include cold image pulls; a node with cached pinned images
has a different startup workload.

The [September 29 runtime run](https://github.com/hakopod/hakopod/actions/runs/36538906615)
passed both host architectures at engine commit `d2f055b`. These are single-run
observations from the bounded fixture above, using its isolated local registry:

| Measurement | AMD64 host | ARM64 host |
| --- | ---: | ---: |
| Runner and Docker checkpoint, including cold image pulls | 33.36 s | 28.40 s |
| Runner file copy | 7 s | 5 s |
| Cold two-architecture build and push | 563.21 s | 378.90 s |
| Native compiler instruction | 77.98 s | 62.81 s |
| Emulated compiler instruction | 299.64 s | 227.85 s |
| Identical build and push using the same builder cache | 0.44 s | 0.42 s |
| Native cross-compilation and both target executions, base images cached | 80.58 s | 57.69 s |
| Two simultaneous readback builds on one runner | 3.09 s | 1.97 s |
| Stop builder while retaining state until pod deletion | 0.69 s | 0.55 s |
| Sampled runner working-set memory peak | 1.09 GiB | 1.07 GiB |
| Sampled ephemeral-storage peak | 6.34 GiB | 5.62 GiB |

The two host types use different CI hardware. These timings do not establish
architecture speed rankings or a production latency promise. The native
cross-compiler path avoids emulating the compiler, while the sub-second warm
result requires an existing builder cache. Neither measurement is a GitHub job
queue time or a restore from an external cache. Both hosts also passed actual
workspace eviction, replacement with a fresh workspace, physical volume
removal, namespace deletion and removal of the deleted runner's observed image.

Before migrating an existing workflow, `TestManagedActionsCandidateJobLive` can
run one disposable registration in `k3d-hakopod-dev`. It uses the product pod
builder with a 4 GiB memory budget and 8 GiB workspace. Set
`HAKOPOD_ACTIONS_CANDIDATE_TEST=1`, `HAKOPOD_TEST_KUBECONFIG` and
`HAKOPOD_ACTIONS_CANDIDATE_JIT_FILE` (a mode-0600 file containing only that JIT
configuration), then run the test with a 118-minute Go test timeout. An optional
`HAKOPOD_ACTIONS_CANDIDATE_LOG_FILE` saves at most 4 MiB of private diagnostics to
a new mode-0600 file before cleanup. Run candidates sequentially. A runner exiting
successfully does not establish a successful workflow: check GitHub's job
conclusion and recorded runner identity separately.
