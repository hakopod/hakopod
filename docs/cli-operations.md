# Everyday CLI operations

These commands cover the routine work that used to need `hakopod api call`, a
hand-converted specification or the dashboard. They all take the usual
`--project` and `--environment` context and accept an application name or ID.

## See what is running

```sh
hakopod apps                 # one line per application: ID, name, revision, status
hakopod apps --json
hakopod bindings shop        # every service's database and service bindings
hakopod secret list shop     # secret names only; values never leave the server
hakopod virtual-networks     # the environment's virtual networks and their segments
hakopod virtual-networks backend          # one network as canonical TOML
hakopod virtual-networks backend --json   # with its current connections
hakopod networks shop        # the networks one application's services join
```

## Change a running application

Export the live specification instead of keeping a copy in the repository that
can drift. The export plans with no changes, and secrets appear only as
references:

```sh
hakopod export shop > hakopod.toml
hakopod plan --file hakopod.toml        # 0 changes
```

`hakopod manifests shop [--service api]` prints the Deployment, Service and
Ingress Hakopod generates for the current revision, with any
[Kubernetes patches](kubernetes-patches.md) applied, without applying anything.

For the common case of shipping a new image there is no file at all. The
command plans the live specification with one image replaced, prints the
reviewed changes to stderr and deploys that plan:

```sh
hakopod set-image shop --service api --image ghcr.io/acme/api@sha256:DIGEST --wait
```

Restart a service, for example so it reads a changed secret, without editing
`restart_nonce`:

```sh
hakopod restart shop --service api --wait
```

`--service` can be left out when the application has a single service. Both
commands create a new revision through the canonical API and accept
`--idempotency-key` for retries.

## Secrets

Secrets belong to one application. The value is read from a file or from
redirected stdin, never from an argument, so it stays out of shell history and
process listings. A trailing newline is dropped.

```sh
hakopod secret set shop STRIPE_KEY --from-file stripe.key
printf '%s' "$TOKEN" | hakopod secret set shop GITHUB_TOKEN --stdin
hakopod secret delete shop STRIPE_KEY
```

Running pods keep the old value until they restart; `secret set` says so and
names the restart command. To share one value between applications, reference
an external secret provider instead of copying it.

## Tenant hostnames

`hakopod hostnames list|add|show|remove APP [--service S] [HOSTNAME]` manages a
service's [SaaS custom hostnames](custom-hostnames.md); `list` takes
`--status pending_dns` and `--json`.

## Site checks

[Site checks](site-checks.md) look at an address from outside your applications,
or wait for a job to call in:

```sh
hakopod checks list                    # ID, name, status, 30-day uptime, target, last error
hakopod checks add shop --url https://shop.example.com/health --interval 5m
hakopod checks add backup --every 1d --grace 2h
hakopod checks remove shop             # by name or ID, with its history
```

`--url` adds a site. `--expected-status 204` accepts only that status code;
without it any answer from 200 to 399 works. `--every` adds a job and prints its
secret address once, with the line to put in the job:

```sh
your-command && curl -fsS --retry 5 --retry-connrefused -X POST "https://hakopod.example.com/api/v1/webhooks/check-ins/..."
```

`--json` prints the API's answer, including `check_in_url`, for scripts. Reading
needs `deployments:read`; adding and removing need `deployments:write`.

## Models

`hakopod model catalog` lists the open models you can run and whether each fits
your servers. `plan` and `deploy` start one, `list` and `show` follow it, `connect`
gives an application its endpoint and key, and `key create` makes a key for
anything else. `deploy`, `connect`, `disconnect` and `gateway deploy` print the plan
and ask first. Without a terminal, or with `--json`, they need `--plan-digest` from
a reviewed plan instead. See [models](models.md).

## Actions capacity

Installation administrators manage where GitHub pools may run jobs on cloud VMs
with `hakopod actions capacity list [--json]`, `set FILE` (a TOML file of
`[[capacity]]` tables, written at the current revision) and `test NAME`, which
assumes the role and reads the network settings; add `--launch` to also start
and terminate one small instance. `build-image NAME` builds a capacity's
`hakopod-minimal` image in its account; `list` shows each capacity's image,
warm pool size and build state. See
[Run jobs on AWS VMs](managed-actions.md#run-jobs-on-aws-vms).

## Run a command in a pod

`exec` picks the service when there is only one and the pod when exactly one is
ready; otherwise it lists the ready pods to choose from. The container defaults
to `app`.

```sh
hakopod exec shop --command-json '["ls","/data"]' --allow-exec
hakopod exec shop --service api --pod api-7f9c-abcde --command-json '["env"]' --allow-exec
```

Commands still run for at most 20 seconds; use `hakopod terminal` for longer
interactive work.

## Agents

The stdio and HTTP MCP servers offer `secret_names` (names only),
`custom_hostnames` (one page of a service's tenant hostnames) and, with
deployment opt-in, `restart_service`. No MCP tool sets a secret value, so
values never pass through an agent. They also offer
[model tools](models.md#with-an-agent-over-mcp), which never return a key.
