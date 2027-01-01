# Threat model

The initial deployment is for one operator organization and trusted developers.
Namespaces and NetworkPolicies are authorization boundaries for ordinary
container traffic; they are not a guarantee against hostile tenants, kernel
exploits, host-network bypasses, or compromised cluster administrators.

`managed-cloud` mode disables public TCP exposure; it does not change this
trust boundary or supply account-level resource budgets. See
[product modes](product-modes.md) for the shared Cloud service's launch requirements.

## Credential boundaries

API keys contain a random 256-bit secret and lookup ID. PostgreSQL stores a
SHA-256 verifier and a short nonsecret prefix, not the key. This is appropriate
for uniformly random tokens; it is not a password-hashing scheme. Human session tokens
are encrypted inside a server-authenticated, HttpOnly, host-scoped session cookie.
The UI server validates session origin and forwards requests to one configured
API. It does not implement orchestration. Do not share dashboard origin with
untrusted application origins.

The CLI requires verified HTTPS except loopback development. Environment
credentials take precedence; missing CI context fails without prompting. Current
human login uses browser consent and an explicitly documented mode-0600 file
fallback. OS keychain integration remains release work.

Installation proof is required before claiming the first owner, and the claim
closes transactionally. The installer supplies their own identity. Passwords use
bcrypt with bounded concurrency. GitHub/Google logins require verified provider
identity and bound state; TOTP/recovery or verified WebAuthn ceremonies protect
enrolled accounts. TOTP keys use separate authenticated encryption, recovery
codes are consumed once, and provider MFA challenges have short lifetimes.

Once an account has a second factor, a session must prove one before a factor is
added, replaced or removed, before recovery codes are issued and before a provider
is connected. An administrator can remove another person's factors, and someone
with root on the server can remove anybody's; both are audited. A session must
therefore also prove a factor before it makes an administrator, issues an
installation-wide key or CLI session, gives host access, opens a host terminal or
changes sign-in providers or mail delivery. A stolen password alone cannot enroll
a factor on such an account, directly or through a second account.

The same proof is needed for what would outlive a password reset or give away the
server: node join tokens, copies of the management database, network access and
VPN devices, trusted proxies, upgrades, Git connections, secret providers, private
destinations, CI cloud accounts, a repository that is new to a project, and keys or
people that administer a project or change its Git connections.
`internal/api/proven_routes.go` lists the guarded routes. A test reads every
changing route from the source and fails until a new one is classified. The MFA
requirement of the organization can be dropped only by an administrator in a
browser session that meets the same rule, never by a CLI session, API key or agent.

It still opens an unverified session on an account whose only factor is a
passkey, unless the organization requires MFA. That session keeps the other
rights of the account. For an administrator these include deployments, project
secrets, automatic deployments and project keys without `admin` or `git:manage`, and the last
two stay after a password reset. Require MFA where administrators sign in with a
password, and check both after a stolen password. Machine keys are bearer
credentials and are not checked for a factor, also not those issued before this
rule. Administrators without a factor are protected by their password only.

An email address is trusted only after its owner proved it. A person who creates an
invitation can use its copied link and choose the password, so that link does not
confirm the address, and a provider sign-in does not join such an account. Accounts
from earlier releases cannot always be told apart; see
[confirmed addresses](accounts.md#confirmed-addresses). An API key survives a
password reset, except for the first reset on an unconfirmed address. That reset
also stops automatic deployments the account set up.

Teams grant project roles; disabled users, role reductions and revoked sessions
are rechecked on requests and before subsequent deployment effects.

A Git connection of the installation, the default ones included, is a shared
privileged credential: its token reaches every repository that it was given. One rule
decides who may use it, for each repository and for each request to the provider:

- An installation administrator may read and write every repository.
- A project may read a repository that an administrator connected to one of its
  applications, allowed for it in the settings, or approved in one of its builds.
  Someone who deploys there can use it in other sources and builds of the project. Such a
  use is not an approval of its own: after an administrator removes the repository from
  the settings, only the applications that are connected to it can still read it.
- Writing (a branch, a workflow or a pull request) needs the Git permission. For these
  connections only installation administrators have it. An administrator can give it to
  project administrators with a setting that is off by default. They can then use every
  repository that the connections reach.
- Work that nobody started, such as an automatic deployment, reads approved repositories
  and never writes.
- A person gets the same answer in the browser and in the CLI. A CLI session is limited
  to one project, so an installation administrator installs builds in the browser. Machine
  keys for one project, and Cloud workspaces, use only connections of their own project.

A connection that belongs to a project follows the same rule, with the people who manage
Git in that project in place of the installation administrators.

Starting or cancelling a build is the one exception. It does not need the Git permission,
because it can only run what someone with that permission installed:

- The repository, workflow file, branch, build arguments, build secrets and image come
  from the installed configuration. Hakopod starts a build only when the workflow in the
  repository is still exactly the installed one.
- A requested commit must be on the build's branch. Only someone with the Git permission
  can build another commit.
- Every change to the build ends the approval until someone with the permission installs
  the build again.
- Cancelling first checks that the run at the provider belongs to this build.

A migration from another platform writes as the person who planned it. The plan needs the
Git permission for every repository. Work in the background reads the rights of that person
again before each request to the provider, so a permission that is taken away also stops a
migration that is running. A branch in a build is one exact name: patterns, and names under `hakopod/`, are
refused, so a branch that waits for review cannot start a workflow.

Machine keys are named, expiring and scoped to project/environment, optionally
application. Deployment/log keys cannot administer nodes or keys and cannot
read secret values. The owning identity is rechecked, including disabling and
permission reductions. Executing application code can expose that application's
injected secrets: developers with deployment permission remain trusted for those
bindings. Stored Kubernetes Secrets are copied only through explicit authorized
service bindings; values are never returned by management listing endpoints.

A stored secret is only ever sent to the destination it was saved for. When the
host, port, TLS mode, issuer, client, account or URL of a saved SMTP password, login
provider secret, VPN connector key or webhook signing secret changes, the caller has
to supply the secret again. This holds for administrators and for agents, so the
right to change settings does not also give away the secret. A private-access policy
that nobody confirms goes back together with the secrets it had before.

An agent also needs `agent:credentials` for a change that decides who can sign in:
the mail server and sender address, a login provider's issuer or client, creating an
invitation and making an administrator, also of a project or a team. Without this rule an agent could receive a
password reset, or invite and promote an account of its own, and act as an owner or
administrator in a browser. An administrator in a browser session can do all of this
and is trusted like an owner in this respect. An administrator who
can supply a client secret still chooses which issuer the installation trusts, and
that issuer can sign in as any account whose verified email address it asserts.

## Requests without a sign-in

Request limits count per client address: the one the
[network access policy](management-network-access.md) resolves, so the client behind a
trusted proxy and not the proxy itself. The addresses of one IPv6 `/64` count together.
A client may send 60 requests at once and then 3 a second, separately for sign-in and for
the API. Each limit remembers 4,096 clients. When it is full, it forgets the client with
the most requests left, so other addresses can neither lock out a new visitor nor give a
client at its limit a fresh start. Someone who controls many networks still gets one limit
for each of them. If your proxy hides its clients and you did not declare it as a trusted
proxy, everyone behind it shares one limit.

Git webhooks have no sign-in, only a signature. Hakopod checks it first. Only deliveries
that fail count against their address, at the same 60 and 3 a second. An address at that
limit still has its deliveries checked, two at a time, so a provider that shares an
address with a stranger gets through. Signed deliveries are limited per connection, to 600
at once and then 30 a second.

Device codes, sign-in challenges and MCP client registrations are created before anyone
signs in, and at most 1,000 of each wait at a time. When the table is full, Hakopod counts
the entries of each large network (an IPv6 `/32` or an IPv4 `/16`). The largest one loses
an entry: inside it the largest `/48` or `/24`, then the largest `/64` or address, then the
oldest entry. Someone with a whole `/48`, a whole `/32` or many rented addresses in a few
networks pushes out their own entries and not those of others. From about 50 unrelated
`/16` networks on, people who share one address, such as an office, start to lose theirs.
Hakopod stores keyed hashes of the
networks for this, and the key never leaves memory. A registered MCP client that nobody
approves goes after an hour. An approved one stays until it is unused for 30 days, and
never while its session is valid.

This does not stop a sender with addresses in about a thousand unrelated networks, such as
a botnet. Everyone then has one entry, and the oldest goes first. For as long as the attack
lasts, waiting sign-ins of others can disappear before they are finished, and those people
have to start again. With fewer networks, people who share a large network with many other
waiting sign-ins are affected first. People who are signed in are not affected. If this
happens, limit who can reach the dashboard with the network access policy.

## Dashboard

Every dashboard response tells the browser not to show it in a frame, so another
site cannot lay its own page over a dashboard button. This includes public status
pages. Pages also carry a content security policy: they run only the dashboard's own
scripts, load data only from the dashboard, and send forms only to the dashboard or
github.com, which GitHub App setup needs. Inline styles stay allowed because the code
editor and the terminal need them. A proxy in front of the dashboard that adds its own
inline script to pages will find that script blocked.

The dashboard passes request bodies for API keys, CLI sessions, MCP and session calls
to the API as they arrive. The API checks the credential first, so a request with an
unknown key costs little dashboard memory and takes no session call place. Routes that
need no login accept at most 64 KiB within 15 seconds, except repository webhooks, which
keep their provider limits and have the same 15 seconds. Bodies
the dashboard has to hold are limited to 32 MiB in total for requests without a login
and 32 MiB for signed-in people, and one sender or session to 8 MiB of that. When this
is full, the upload that has been open longest is dropped first.

When the API answers before an upload ends, the dashboard passes the answer on at once.
It then keeps reading and drops what it reads, because some clients read the answer only
after they have sent everything. It does this for at most 15 seconds, up to the size
limit of the route, for 32 uploads at a time and at 64 MiB per second for all of them
together. Beyond that it closes the connection, and the client may not see the answer.

The API handles 64 requests at a time. At most 32 of them may wait for a slow request
body, so slow uploads leave places for sign-in, health checks and pages. When there are
more, the person with the most waiting uploads loses one: the oldest of their API key or
session that has the most. An API key counts for the person who created it, so one busy
key gives way before that person's other keys and sessions. Uploads without a login count
by address. This also protects an API that clients reach without the dashboard. After the
credential is checked, a body has 30 seconds to arrive. Session call input has 15 seconds.
A dropped or late body receives 408 `body_timeout`, and nothing was started.

A sender is one IPv4 address or one IPv6 /64 network. Behind a proxy, the dashboard
sees one sender. These limits protect memory. They do not replace a rate limit or
connection limit in front of a public dashboard. The API still has two session call
places for the whole process, and one authorized caller can use both.

## Outgoing requests

Requests to an address that a user, a project or DNS supplies go through one shared
address rule. It covers image registries, DNS providers, deployment notifications, site
checks, external databases, secret providers, backup storage of a project, object
storage and mail servers of managed platforms, GitLab and Bitbucket, and Hugging Face. Every address
a name resolves to is checked, and the checked address is the one that is dialed. The rule accepts only
publicly routable addresses. It refuses private and shared ranges, loopback, link-local,
multicast, documentation and reserved ranges, 6to4 and Teredo addresses, and the
metadata addresses `169.254.169.254`, `168.63.129.16`, `100.100.100.200` and
`fd00:ec2::254`. A NAT64 address in `64:ff9b::/96` is judged by the IPv4 address inside
it, so a network with DNS64 can use these features, and a NAT64 form of a private or
metadata address stays refused. Other NAT64 prefixes are refused.

Where a feature lets an administrator allow a private network, that permission cannot
open loopback, link-local or metadata addresses. An installation-wide backup destination
is the exception: only an administrator can save one, and it may use any address.

Two more clients do not use this rule on purpose: the sign-in providers and the mail
server of the installation. Only an installation administrator or the server
configuration can set them, and both often run in a private network. Hakopod connects to
the address they give, including a private one.

## Workload boundaries

Containers run without service-account token mounts, privilege escalation,
host networking or host paths. Capabilities are dropped; seccomp defaults apply.
Resource requests and limits, rollout deadlines and a bounded management work
pool reduce accidental exhaustion. Image resolution rejects private/link-local
registry destinations, validates digest payloads and checks Linux architecture.
Registry credentials are scoped to project/environment and exact registry hosts.
Token-realm restrictions and stripped cross-host redirect authorization prevent
credential forwarding to arbitrary endpoints. Unknown fields are rejected.

DNS and declared network ports are explicitly allowed. External egress excludes
private, management and cloud-metadata ranges. `internal=true` removes ordinary
external egress for services that have only internal network membership. Ordinary
NetworkPolicies have host-traffic limitations; see ADR 0002. Image-pull, node
administration and cluster API traffic are platform operations, not workload
egress privileges. There is no claim of encrypted east-west application traffic.

NetworkPolicies are not in force from a pod's first moment. K3s adds a pod's rules
after the pod starts, in tests up to 1.1 seconds later, and has no working setting that
prevents this. Services, jobs, invocations and managed runner pods therefore start none
of their own containers before the rules are in force. A small `wait-for-isolation`
container checks that cluster DNS answers on port 53 while its metrics port 9153 and the
Kubernetes API, which the rules block, do not. It adds 2 to 3 seconds to each start, cold
starts included, or about 20 seconds if you grant pods access to the Kubernetes API with a
policy of your own. A policy that also opens port 9153 makes pods wait forever. The wait
could still end too early if the API is unreachable just while cluster DNS reloads.
A service gets it with its next deployment. If cluster DNS is down, new pods wait for it.

Pods that Hakopod itself or a database operator runs do not wait: managed databases,
Supabase, Neon and backup or copy helpers. Sandbox sessions without `egress_proxy` cannot
open IP sockets at all. Sessions with `egress_proxy` can still reach blocked addresses for
about the first second. Nor does the check exist where the cluster DNS service has no
metrics port; K3s's own always has one.

After a start of K3s, no rule is added on that machine until K3s has seen a new report
from its node. After a reboot, no rule is in force there until then. Reports used to come
every 5 minutes, and in 17 of 56 test restarts the rules were between 28 seconds and more
than 5 minutes late. With a 10-second report interval the longest delay in 109 test
restarts was 28 seconds. The installer now sets that interval, and K3s reads it at its next
start. The K3s update sets it too. Servers upgraded only from the dashboard and workers that
you join yourself need one manual step, see [network rules after a restart](cockpit.md#network-rules-after-a-restart).

External egress leaves out the ports that control the cluster on every public address of
a node: etcd (TCP 2379-2381), the Kubernetes API (6443-6444), the kubelet and its
neighbours (10248-10260) and the Flannel tunnel (UDP 8472). Other ports on such an address
stay reachable over TCP and UDP, though not by ping. Hakopod takes the
addresses from Kubernetes and from the network interfaces of the server, and updates
running services within a minute of a change. A worker's public address that Kubernetes
does not list is not covered; set `node-external-ip` on that worker. A public address that
a cloud provider translates, such as an AWS Elastic IP, is not covered either unless
Kubernetes lists it: that traffic leaves the machine, and the provider's firewall decides.

## Maintenance inside managed databases

An application owns its logical database but its role is not an administrator. The
owner can set `search_path` and create views, functions and triggers, so Hakopod treats
every name and table in that database as untrusted. PostgreSQL maintenance that needs
the `postgres` role runs with a fixed `search_path` that the database and role settings
cannot override, and the checks name system catalogs with their schema.

The check that a restore target is empty reads only system catalogs. Backups use
`pg_dump`, which sets its own safe `search_path`. Migration lock recovery is the only
other Hakopod operation on a managed PostgreSQL database that opens application tables
as `postgres`. It locks them, confirms they are plain tables with nothing attached that
could run code, and stops otherwise. Restores into managed databases connect as the
application's own role.

Supabase and Neon recovery is not available in released builds. Supabase recovery still
restores an archive as the `postgres` role of the target platform. A test keeps its
release gate closed until that changes.

## Kubernetes patches

[Kubernetes patches](kubernetes-patches.md) are off unless an installation
administrator enables them, and adding or changing one needs `kubernetes:patch`,
so the workload boundaries above hold for every service by default. With them
on, a patch is applied to the generated object and compared with it; anything
that would weaken those boundaries is refused, including service-account
tokens, host namespaces and paths, security contexts, images, added containers,
Secret, ConfigMap and projected volumes, Secret-backed environment, Hakopod
labels (which carry network membership), node-originated probe hosts, external
Service exposure and ingress routing or TLS. The ingress controller watches all
namespaces and reads its annotations from Services and Ingresses, so both are held
to one list of allowed HAProxy annotations. Each has a type, and a value must be
one HAProxy accepts for it, because one refused value would block configuration
updates for the whole installation. Expressions come from a short list that only
reads the request, response or connection at hand, so a patch cannot read or
change another application's traffic. Two things remain shared: applications with
the same `rate-limit-period` count a client's requests together, and a costly
`cors-allow-origin` expression takes time from the one proxy. What a patch can do
is plain too:
tolerations, node selectors and affinity steer pods onto any node whose taints
the patch tolerates, other than Hakopod's own pools, and HAProxy
annotations change how HAProxy treats that one service's traffic. An
administrator who enables patches accepts that people holding `kubernetes:patch`
make those placement and proxy choices. Disabling the setting stops new and
changed patches but leaves existing ones applied until they are removed.

## Models

[Model](models.md) engines have no authentication of their own, so only the model
gateway may reach their port, and only connected services may reach the gateway.
Both rules come from saved specifications. The gateway checks a key on every
request, holds only SHA-256 hashes of 256-bit random keys, and has no route to the
internet. Key values are encrypted in Hakopod's database. An access key is returned
once, and an application's key only ever reaches its own container.

Known open item: a workflow step can print many `::add-mask::` commands, and each new
value rebuilds the list of masked values. The work is bounded, because a log is
withheld once it has more than 4,096 masked forms, which is about 800 values with
their encodings. It still costs the server more time than ordinary log lines: 800
commands took about half a second in a test.

A plan shows people who are not administrators the server their model would run on
and what the model needs, not free capacity or other servers. The gateway's limited
configuration keeps its last quarter for projects that use less than a quarter, as
soon as more than one project has applications. That quarter is shared, not
guaranteed to each of them.

Any valid key can read the names of all models through `/v1/models`, across
projects, but can call only the models it was issued for. The public endpoint is
off until an administrator enables it and then exposes four API paths, never the
gateway's administration port. A request limit protects against a runaway client,
not against a flood of requests: one slow answer can still occupy a model.

A model [from Hugging Face](models.md#models-from-hugging-face) is a file from a
stranger. Three things limit what it can do. Hakopod reads only the file's header, with
bounded sizes, before anything is approved. The plan pins the commit and SHA-256, and
only that content is imported. The engine that parses the whole file runs without
root, without added privileges and without a route to the internet. A flaw in the
engine's parser would still give an attacker that container and the prompts sent to
that model. A model can also simply give bad answers; nobody checks for that.

The control plane contacts only `https://huggingface.co` and follows its download
redirects only to HTTPS hosts under `huggingface.co` and `hf.co`. It refuses to connect
when such a name leads to a private or local address. Users choose names, never
addresses. A saved Hugging Face token is encrypted with the installation's key for one
project environment. It stays in the control plane and is sent only to huggingface.co
itself, not to the hosts it redirects downloads to, not even Hugging Face's own. It
never appears in an API answer, log, event, audit record, process argument or pod.
People who can deploy to the environment can use it, and through it see what its
repositories are called, even private ones. Use a token that reads only what the
environment needs.

Weights come from the public Ollama registry. Hakopod compares the registry's
manifest with the approved digest before it downloads, and stops if they differ.
That proves the file is the reviewed one, not that the model gives safe answers.
Treat model output as untrusted input in your application.

## Custom hostnames

[SaaS custom hostnames](custom-hostnames.md) prove control of a domain only by its
DNS. A CNAME that leads to a service's generated hostname, directly or through other
names, names that service: whoever controls the domain, or a name they pointed it
at, chose it. So anyone holding `hostnames:manage` on the application can attach any
hostname that already CNAMEs there, including a domain whose owner meant it for
another tenant of the same SaaS. Hakopod cannot tell one SaaS's tenants apart; the
SaaS must check that the customer asking owns the domain before calling the API, and
its service should answer only for hostnames its own records know.

The deployer writes the custom `target`, so a CNAME to it proves something only
when the target belongs to the application: when it leads on to the generated
hostname, or when it is a domain the application has verified and lists under
`[domains]` at the moment of the check. That verification happened when the
domain was first activated and is not repeated, so an application that gives up a
domain should remove it there.

Addresses do not name a service: every application shares the ingress
addresses, so a domain whose A or AAAA records point at the installation could
otherwise be claimed by whichever application asked first. A hostname that
reaches the target only by address, or through a target that is not proven,
therefore also needs a TXT record at
`_hakopod-challenge.<hostname>` holding a random 32-byte token issued for that
one hostname record and shown only to callers who can read that application.
Hostnames that Hakopod verified before it checked the target this way stay active;
review the list of a service with a custom target if you do not trust its
deployers.

A certificate is requested only after these checks pass, and HTTP-01 succeeds
only for a domain whose traffic reaches the installation, so a hostname
pointing elsewhere is never routed or issued. A hostname is unique across the
installation and cannot also be an application domain. Uniqueness applies
from the moment a hostname is attached, before it verifies, so an application
can hold a name it cannot prove, blocking others from attaching it, until it
removes the hostname.

## DNS records

A saved DNS provider can often change every record in its zones, so the right to
deploy an application is not enough to change them. A deployer can create records
for a hostname at which nothing exists and can replace only the records that
application wrote. Everything else needs permission to manage the provider; see
[who can write records](dns-providers.md#who-can-write-records). A free hostname
inside the provider's zones can still be taken by the first application that asks.

## Serverless capacity

One [activation gateway](serverless.md) serves the public serverless services of the
whole installation, and anyone on the internet can send requests to them. A project
can use at most half of the gateway's requests, a service at most its own
`max_concurrency`, and requests that wait for a cold start at most half of the
total, so services of one project that never become ready do not stop other
projects. Two projects at their limit can still use the whole gateway between them,
and never-ready services in two projects can block cold starts for everyone. This is
fairness between projects, not protection against a flood of traffic.

## Container daemon access

`container_daemon` does not change the boundaries above. No host path is mounted,
no privileged container is created, no capability is added, and no cluster
credential is handed to an application. The daemon is reached over the network
with mutual TLS using material the operator supplies, and the endpoint validator
refuses sockets and filesystem paths, plaintext schemes, hostnames, loopback,
link-local and metadata addresses, the installer's pod and Service networks, and
the Kubernetes API server address read from the server's own configuration.
Egress is opened to that one address and port, as a `/32`, and to nothing else.

What it does mean is equally plain. A granted service can create containers on a
daemon that is effective root on its own host, and what those containers do is
governed by that daemon, not by Hakopod. Two services granted the same daemon
reach it with equal authority and can see, stop and delete each other's
containers. The platform cannot enforce any isolation inside that daemon: the
daemon's own API is the boundary, and nothing in this platform sits inside it.
Choosing which host runs the daemon, what it will accept, and which services may
reach it is the operator's responsibility, and approving a binding accepts it.

The capability is available self-hosted, and on managed cloud only behind the
dedicated customer-owned BYO node; a shared workload runtime is refused. It is
refused on previews, service transfers, actions pools, serverless services, jobs
and scheduled jobs. Revocation takes effect on the next deployment, because the
grant is resolved again every time and nothing is cached; already-running pods
keep their projected certificate until they are replaced, so urgent revocation
must happen at the daemon. See [container daemon access](container-daemon-access.md).
None of this has been exercised against a real daemon on a real cluster.

## Installer and maintenance helper

The installer and the maintenance helper run as root on the server. `installer.sh`
checks the installer kit against the release's `SHA256SUMS` before it runs any of it.
Checksums over HTTPS show that the files belong to the release; they are not a
signature. Whoever can publish a Hakopod release can run code as root on every server
that installs it.

- The root scripts ignore Python and shell startup variables such as `PYTHONPATH` and
  `BASH_ENV`, never load Python modules from the current directory, and drop relative
  entries from `PATH`. The absolute entries of `PATH` must be trusted; `sudo` normally
  sets them.
- The lock that keeps two installers or upgrades apart is in `/run/hakopod`, which only
  root can enter. Alpha.105 and older used `/run/lock`, where any local user can create
  files. While such a helper is still installed, newer installers take both locks. A local
  user can then still block an upgrade, but cannot make it write to another file. The
  Actions runtime setup still has its own lock file in `/run/lock` with the same limit.
- The API and dashboard cannot replace the helper, Node, Helm or K3s. They can ask the
  helper for a release upgrade by version number only. [Updates of the
  runtime](installation-maintenance.md#update-the-runtime) need a root shell.

## Remaining release risks

Local K3s kubeconfig is an operator credential; keep `.local` out of version
control. Local application ingress binds HTTP/HTTPS only on loopback. Public DNS,
ACME renewal, custom-domain ownership, real private-registry pulls and external
secret synchronization are not claimed operational by local tests. Arbitrary application logs can contain
secrets; users with logs:read must be trusted accordingly. Audit and deployment
retention, backup restoration, disk exhaustion, host installation and platform
upgrades require dedicated verification before a production release.
