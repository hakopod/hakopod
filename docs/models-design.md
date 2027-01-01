# Hakopod Models: design

Status: accepted on 2026-12-26, implementation in progress. Based on `main` at
`af9c1b7a` (alpha.95). Upstream facts were checked on 2026-12-26.

## Goal

A user picks an open model from a catalog, reviews a plan that says whether it
fits their server, approves it, and gets an authenticated OpenAI-compatible
endpoint. They can connect a Hakopod application to it, and the application gets
its address and its own key through an ordinary reviewed deployment.

## Decisions

1. **One gateway per installation.** Staging and production share it. It needs a
   small network grant, modelled on the managed-database one.
2. **The public `models.<domain>` route is off until an administrator turns it
   on.** Connected applications use a private address either way.
3. **One engine per model.** Every model is an ordinary application with its own
   limits, logs, volume and delete. Kubernetes hands out whole GPUs, so **a server
   with one GPU runs one GPU model**; further models run on CPU.
4. **The gateway is [agentgateway][agw], not LiteLLM.** LiteLLM needs PostgreSQL
   for [virtual keys][keys], idles at [about 1 GiB][mem], and had compromised
   releases and an unauthenticated SQL injection in 2026 ([summary][cves]).
   agentgateway is one Apache 2.0 process that reads a file. Keys and routes
   become part of an ordinary application revision, so there is no second
   database and no second API to keep in step.

## Where the brief meets the code

| Brief | What is there today | What this design does |
| --- | --- | --- |
| Everything uses the existing pipeline | True for workloads and, with a file-configured gateway, for routes and keys too. | A small loop drives downloads and submits gateway revisions through the same acceptance as any deployment. |
| `models.<domain>` | `DomainAllowed` rejects every name under the installation domain (`internal/store/domains.go:22`). | Allow exactly that name, only for the recorded gateway application. |
| The plan blocks when it does not fit | A blocked preflight returns 409 with no plan body (`internal/api/delivery.go:25`). | The model plan returns 200 with `fit.verdict`; deploy returns 409. The user can see why, and what fits. |
| Use the GPU when present | K3s needs [`runtimeClassName: nvidia`][k3sgpu] unless NVIDIA is its default runtime. Hakopod sets it only through an operator file naming one exact service. Without it the engine can silently use the CPU. | Set the class for model engines when an `nvidia` RuntimeClass exists, and check real GPU use after loading. Other services keep their runtime: K3s installs the class even where the NVIDIA runtime is missing, and pods with it cannot start there. |
| VRAM in the plan | Hakopod reads the GPU count only. VRAM needs [GPU feature discovery][gfd] labels, which the device plugin chart leaves off. | Read the labels. Without them the verdict is `unknown`, never `fits`. |
| Downloads show progress | Deployments wait at most 15 minutes. There are no init containers, and a job cannot share the volume. | The engine starts first. Hakopod then drives the download and records progress on the model. |
| Budgets per key | Budgets count dollars, and local models cost nothing. | A request limit per key. Budgets wait for hosted fallback. |
| Fallback to OpenAI or Anthropic | It needs outbound access from the gateway, a provider key and spend limits. | Not in v1. The gateway supports it, so it is a later increment. |
| Keep weights on delete | Deleting an application retires its name for good, and I found no way to attach its retained disk to a new one. | "Keep weights" removes the services and keeps the empty application. Only "delete weights" deletes it. |

## What runs

```text
app ──key──> gateway application ───────> model application (one per model)
             └ agentgateway (port 4000)   └ ollama (port 11434, weights volume)
control plane ──Kubernetes port-forward──> Ollama API
```

**Model application.** An ordinary application rendered from the catalog. It is
visible under its project and marked as managed by Models.

```toml
schema_version = 1
name = "model-qwen3-8b-4f1c"

[services.engine]
image = "ollama/ollama:0.40.26@sha256:668c3d617fb5909328accbb74eb435e2fde5573a6b8227636c6d90fa0abf52b5"
port = 11434
node_name = "worker-1"             # the server the fit check used
healthcheck = "/api/version"
[services.engine.env]
HOME = "/models"
OLLAMA_MODELS = "/models/store"
OLLAMA_CONTEXT_LENGTH = "8192"
OLLAMA_NUM_PARALLEL = "1"            # requests answered at once: 1, 2 or 4
OLLAMA_MAX_LOADED_MODELS = "1"
OLLAMA_KEEP_ALIVE = "-1"           # the memory is reserved, so stay loaded
OLLAMA_NOPRUNE = "1"               # keep partial downloads across restarts
OLLAMA_NO_CLOUD = "1"
LLAMA_ARG_CACHE_RAM = "0"          # no extra copies of old conversations beyond the memory limit
[services.engine.volume]
mount_path = "/models"
size_gib = 7
[services.engine.resources]
cpu_request = "2"
cpu_limit = "7"                    # always leaves the server at least one core
memory_request = "7320Mi"
memory_limit = "7320Mi"            # equal, so it never borrows memory
```

`OLLAMA_NOPRUNE` matters: Ollama 0.40.26 otherwise deletes partial files older
than an hour when it starts. A GPU deployment adds `gpu.count = 1`. The engine
has no public route and no authentication of its own, so only the gateway may
reach its port.

**Gateway application.** Created with the first model, in its own project
`model-gateway`, and shown in that plan. The first model therefore needs an
administrator. It is one stateless service pinned by version and digest. Its
whole configuration is one read-only file in its specification: routes, SHA-256
hashes of keys, the models each key may call, and request limits. It never
receives a key value. Its network is `internal`, so it cannot reach the internet.
Strict key checking is always on; agentgateway's default lets anonymous requests
through, so a test fails if the setting is ever missing.

Every change of a key or route replaces the gateway through an ordinary revision.
The old one accepts no new connections and has 120 seconds to finish open replies.
A deleted key can therefore keep using an open connection for up to two minutes,
replies that are still running then are cut, and the request counters start again.
Three rules keep one change from holding up another:

- **Space.** Hakopod accepts 64 KiB for one file in a specification. Keys, bindings
  and models are refused once the configuration, with every running model counted
  as published, would pass 60 KiB. Access keys may use half of that, and a model has
  at most 20. A removal is never refused and always makes the file smaller.
- **Delivery.** The gateway's deployments have their own worker lane, reuse the image
  that already runs without asking its registry, and are not blocked by low CPU,
  memory or disk space when they replace a gateway of the same size. The fit check
  leaves 0.1 CPU core free for the replacement.
- **Failure.** After five failures of one configuration Hakopod stops, shows the
  cause and says that deleted keys still work. A changed configuration, or an
  administrator who saves the gateway settings, starts again.

**Threads.** Ollama starts one thread per server core even under a CPU limit. The
threads then wait for each other. We measured 40 tokens with the pinned image on a
10-core machine. With a 4-core limit, the default did not finish in 60 seconds, and
4 threads took 0.43 seconds. With a 9-core limit while the machine was busy, 9
threads did not finish in 18 seconds, twice; 5 threads gave 27 and 87 tokens per
second, and 4 threads gave 136. One thread that waits for a core stalls the others.
Hakopod therefore serves a derived model, `hakopod:latest`, that shares the weights
and sets `num_thread` to half of the whole cores in the limit, rounded up and at
least 1. That is also the number of physical cores on servers with
hyper-threading. The CPU limit itself does not change. The machine was a laptop
virtual machine under load, so the numbers show the effect and are not a benchmark.

**Network.** Connected services may reach the gateway, and the gateway may reach
engines. Both rules derive from saved specifications, as database access does
now. No other application can reach either.

**Engine interface.** `internal/models` holds the only engine-specific code. The
`Engine` interface in `types.go` renders the workload, pulls weights, loads the
model and observes it.

The gateway calls engines through their OpenAI-compatible `/v1` API, which vLLM
also provides, so adding vLLM changes no route, API or screen.

## Catalog

`internal/models/catalog.json`, embedded in the binary and strictly validated.
Adding a model means adding an entry. A maintainer script fills sizes and digests
from the registry; the server never fetches the catalog.

Each entry has an ID, name, family, kind (`chat` or `embedding`), parameter
count, license, model context length, default served context, memory per 1,000
context tokens, and whether a GPU helps. Each quant has its Ollama reference,
manifest digest, download bytes, minimum RAM and minimum VRAM. Minimums are
checked against the formula below, so they cannot drift from it.

Proposed first list, with sizes and licenses read from the Ollama registry:

| Model | Quant and download (GiB) | License |
| --- | --- | --- |
| Qwen3 0.6B (tests, tiny servers) | Q4 0.49 | Apache 2.0 |
| Qwen3.5 4B | Q4 3.10, Q8 4.80 | Apache 2.0 |
| Qwen3.5 9B | Q4 6.10, Q8 9.73 | Apache 2.0 |
| Qwen3 30B mixture of experts | Q4 17.28 | Apache 2.0 |
| Llama 3.2 3B | Q4 1.88, Q8 3.19 | Llama 3.2 Community |
| Llama 3.1 8B | Q4 4.58, Q8 7.95 | Llama 3.1 Community |
| DeepSeek R1 8B | Q4 4.87, Q8 8.24 | MIT |
| Gemma 4 12B | Q4 7.47 | Apache 2.0 |
| Ministral 3 8B | Q4 5.61 | Apache 2.0 |
| Mistral Small 3.2 24B | Q4 14.14 | Apache 2.0 |
| Nomic Embed Text 1.5 (embedding) | F16 0.26 | Apache 2.0 |
| BGE-M3 (embedding) | F16 1.08 | MIT |

Ollama tags can move. Before downloading, Hakopod compares the registry manifest
with the catalog digest. A mismatch stops with `upstream_changed`, and the user
can approve the new digest.

## Models from Hugging Face

Added on 2027-01-01. Facts about Ollama come from the source of the pinned 0.40.26, and
facts about Hugging Face from its live API and documentation on the same day.

**One engine.** Ollama runs GGUF, so only repositories with GGUF files work. For others
the lookup lists the conversions that Hugging Face records with its `base_model`
relation. Hakopod shows the publisher and leaves the choice to the user.

**Hakopod downloads the files itself.** Ollama can pull `hf.co/<owner>/<repo>:<quant>`,
and we did not use that:

| | Ollama pulls from hf.co | Hakopod downloads and imports |
| --- | --- | --- |
| Private and gated models | Need Ollama's own SSH key registered with a Hugging Face account. `/api/pull` accepts a user name and password and ignores them, so there is no place for a token | A token read by the control plane, sent only to huggingface.co |
| Where a secret would live | In the engine's volume | Never outside the control plane |
| What is pinned | A tag, which can move | Commit and SHA-256 of each file |
| Engine's network | Needs the internet | No route out |
| Resume | Yes | Yes, from the bytes on the volume |

`POST /api/blobs` could take the bytes, but it cannot resume, so an interrupted 17 GiB
upload would start again. Hakopod instead writes through a Kubernetes exec into the
engine's own volume, in parts of 256 MiB. Each part is a ranged request with its own
connection. The command gets only a checksum and an offset. After the last part the
container calculates the SHA-256, the file moves to Ollama's blob folder under that
checksum, and `/api/create` with `files` registers it. No publisher text reaches the
engine or a command line.

The cost is that the bytes pass through the control plane and the Kubernetes API. They
are streamed, so memory stays flat, but a model on another node crosses the cluster's
network once more. An init container with the token was the alternative. It would put
the token in a pod and leave the engine's application with internet access.

**The network follows from it.** The engine's application gets an internal network. The
existing policy code then writes no internet rule for it. Catalog models keep theirs,
because Ollama downloads those.

**Reading the header.** The fit needs the architecture, parameter count, context length
and memory per token. Hakopod reads them from the start of the GGUF file with a ranged
request, at most 64 MiB for the first part of a model and 8 MiB for each other part. The
parser treats the file as hostile: every count, length and size is bounded before it is
used, sums are checked for overflow, and the tensor sizes must add up to the real file
size. A fuzz test covers it. Architectures come from a list for the llama.cpp version
inside the pinned Ollama. **Whoever updates the Ollama image must also review
`internal/models/gguf_types.go`.** Embedding models are recognised by their architecture
or by the pooling type in the header.

**Memory.** Anyone who may deploy can name a repository, and its files can be made to cost
memory: one crafted repository held 1.3 GB in a server meant to stay under 192 MiB. So
Hakopod keeps at most 256 KiB per header and refuses a file that needs more; real models
need under 10 KiB. All remembered headers together stay under 4 MiB. The first part of a
split model is read before the others, and the rest is skipped when it cannot run here.
Three lookups run at once. Others wait 15 seconds and then get `hugging_face_busy`.

**The suggested version.** Every version goes through the fit check. The suggestion is the
first of the usual ones, Q4_K_M and its neighbours, that fits, otherwise the largest version
that fits. If servers could be read and nothing is known to fit, there is no suggestion and
the interfaces say so. A version named in the link stays selected and is not called
suggested.

**Pinning.** The selection keeps the repository, the branch, the commit, and the path, size and
SHA-256 of each file, all shown in the plan and part of its digest. One file's SHA-256
is the model's digest; the parts of a split model are hashed together. Before each
download attempt, Hakopod checks that the approved commit still has the approved files,
and uses it even when the branch has moved on. That differs from the Ollama registry,
where a moved tag takes the old manifest away. If the commit is gone, because the
publisher rewrote the history, the same content at the current commit continues and
other content stops with `upstream_changed`.

**The token.** One per project and environment, sealed like model keys, with the
project and environment as bound context, so a copied row does not open elsewhere. Templates keep
their token as an application secret, which did not fit: the token is needed before the
application exists, and must not be readable by it. Whoever may deploy to the
environment may save, replace, remove and use it. It is tried only after an anonymous
request was refused, so a public model never depends on it. It is not part of the plan,
only the fact that it was used is. Saving asks Hugging Face about it first. A refused token
is not saved. When Hugging Face gives no clear answer, the token is saved and the answer
says `confirmed: false`, so that an outage does not stop the work.

**Interfaces.** `GET /models/hugging-face` returns the same entry shape as the catalog, so the
dashboard and CLI reuse their code. A `catalog_id` with a slash means Hugging Face;
catalog IDs cannot contain one. Hugging Face's own refusals are reported as 404, 409 or
503 and never as 401 or 403, which would look like a problem with the Hakopod session.

**Not supported:** safetensors, a second engine, `mmproj` (so vision models answer text only), LoRA
and draft models, other hosts and mirrors, and an HTTP proxy. The server connects directly, because it checks the address it connects to.

## Requests at once

Ollama gives every request it answers at the same time a whole context of its own,
so more requests need more memory. Hakopod accepts 1, 2 or 4 and counts all of them
in the fit check. Embedding models stay at 1, because Ollama allows them no more.

We ran Llama 3.2 3B on a laptop with a 4-core limit and four people asking at once.
Going from one request to four raised the total from 12 to 23 tokens per second and
cut the longest wait for a first word from 27 to 7 seconds. Measured memory rose
from 2.8 to 3.4 GiB. It is one machine and one model, not a benchmark.

We also ran Qwen3 0.6B with exactly the memory Hakopod reserves and gave every request
about 3,550 of its 4,096 tokens. One, two and four requests at once held 1,053, 1,549
and 2,432 MiB, inside limits of 1,605, 2,098 and 3,084 MiB, and nothing was killed.

When a new model's plan names no number, the fit check takes the largest that fits.
On a CPU server the additional contexts may use at most half of the memory that would
otherwise stay free, so other applications keep room. The number never decides whether
or where a model fits. Because it depends on free memory, the clients deploy the number
that was reviewed. A deployed model keeps its number until somebody changes it, and
a model saved before this setting existed keeps answering one request at a time.

## Fit check

A pure function in `internal/models`:
`Fit(entry, quant, context, requests, nodes) → verdict, reasons, suggestion`.

```text
needed    = (weights + requests × context × memory per token + engine overhead) × 1.10
available = allocatable − the larger of (requested) and (measured use + promised) − reserve
promised  = for every other running model on the server, its memory − what its engine uses now
reserve   = the larger of 512 MiB and 5% of the server
```

Measured use matters because K3s reports nearly all memory as allocatable, even
though K3s and Hakopod use some of it. Existing preflight looks only at requests.
If metrics are missing, the verdict is `unknown`. A redeploy excludes the model's
own pod, and a container that is not running uses nothing, so a model can be
planned again after it was killed for using too much memory.

Promised memory matters because an engine uses almost none until its model loads.
Without it, a second model planned during the first one's download would seem to
fit. A model without a pod yet also counts as requested memory, CPU and GPU.

Example: Qwen3 8B at Q4 is 4.87 GiB of weights and about 1.13 GiB for 8,192
tokens. With an assumed 0.5 GiB overhead it needs about 7.1 GiB.

| Verdict | When | Deploy |
| --- | --- | --- |
| `fits` | Memory, disk and, in GPU mode, VRAM are all known and sufficient | Allowed |
| `does_not_fit` | Any one is known to be short | 409, with the largest quant of this model that fits, otherwise the largest catalog model of the same kind |
| `unknown` | Memory use, disk space or VRAM could not be read, or the GPU is shared | Allowed only with an explicit acknowledgement. With unknown VRAM, system memory must be able to hold the whole model, so the worst case is slow rather than killed |

- **GPU mode** needs a free NVIDIA GPU whose VRAM holds the whole model. v1 never
  plans to split a model between GPU and CPU. If VRAM is short, the plan offers
  CPU mode instead.
- **Disk** needs the remaining download plus 5 GiB free, and 8.2 GiB for the engine
  image unless the server has it. That covers the larger of its two platforms,
  amd64: 3.51 GB of compressed layers, which containerd keeps, and an estimated
  5.12 GB unpacked. On arm64 it is 2.64 and 3.74 GB. Local volumes do not enforce
  their size, so the download also stops if free space falls under 5 GiB. A full
  disk would take the control plane down with it.
- **Speed** is a range from memory bandwidth and model size, labelled "Estimate".
  For Qwen3 8B on a typical CPU server that is roughly 2 to 9 tokens per second.
- **The chosen server** is written to `node_name`, so the plan describes the
  machine that runs the model. If that server is lost, redeploy to download again.
- The check runs at plan time and again when the deployment is accepted. Two
  deployments can pass it at the same moment, so acceptance takes a lock and
  compares the models now on that server with the ones the check counted. If there
  is another one, the check runs again.
- A retry runs the check too. Approving a new digest reads its size from the
  registry first, and is refused if the volume, disk or memory is too small.
- The plan also lists the workload, volume, gateway route, domain, connected
  applications, and whether the weights are already on disk.

## Data model

Migration `116_models.sql`:

- **`model_gateway`**: at most one row. Application ID, the scoped grant used for
  its revisions, public route on or off, status, last observation.
- **`models`**: project, environment, name (also the route, unique across the
  installation), application ID, engine, the resolved selection, desired state (`running`, `stopped`, `deleted`),
  revision, status, error code, the digest found upstream, download progress, retry
  time, lease columns.
- **`model_keys`**: kind (`application` or `access`), application ID, name, sealed
  key and its hash, allowed models, request limit.

Migration `125_model_hugging_face.sql` adds `model_hugging_face_tokens`: one sealed token
per project and environment.

Keys are sealed like managed-database credentials. Hakopod's database is the
source of truth; the gateway file is rendered from it.

## API

All under `/api/v1`, with the existing project and environment permissions.
Gateway settings need an administrator.

| Route | Purpose |
| --- | --- |
| `GET /models/catalog` | Catalog, optionally with a verdict per entry for this installation |
| `GET /models`, `GET /models/{id}` | Models with status and progress |
| `GET /models/hugging-face` | What a Hugging Face repository offers, with a verdict per version |
| `GET`, `PUT`, `DELETE /models/hugging-face/token` | Whether the environment has a token, save one, remove it. The value is never returned |
| `POST /models/plan`, `POST /models` | Review, then deploy |
| `POST /models/{id}/plan`, `POST /models/{id}/deploy` | Change context or requests at once, or start a stopped model |
| `POST /models/{id}/retry` | Retry a failed download, optionally approving a new digest |
| `DELETE /models/{id}` | `{confirm_name, weights: "keep" or "delete"}`, with no default |
| `GET /models/{id}/connections`, `POST /models/{id}/connection-plan`, `/connect` | Application wiring; disconnecting is a flag on the same two requests |
| `GET`, `POST`, `DELETE /models/{id}/keys` | Personal access keys, shown once at creation |
| `GET /model-gateway`, `POST /model-gateway/plan`, `/deploy` | Public route and version update |

Plans extend the normal plan body with `fit`, `effects` and `plan_digest`. Deploy
sends the same input with `expected_revision`, `plan_digest` and an idempotency
key. The server recomputes the plan and returns 409 if anything material changed,
much as template deployment compares the reviewed TOML. No review table is needed.

## Deploy flow

1. **Accept.** One transaction checks the fit again, writes the model row and
   accepts the model deployment. For the first model, the gateway goes through the
   same acceptance under a stable idempotency key, so a crash cannot duplicate it.
2. **Start.** The existing worker deploys the engine. No model is loaded yet.
3. **Reconcile.** `RunModels`, a leased loop like the external-database one, moves
   each model one step at a time from what it observes:

```text
deploying → downloading → loading → publishing → ready
     └──────────┴───────────┴───────────┴───────→ error → retry
```

| Status | Evidence |
| --- | --- |
| `deploying` | The application's own deployment status |
| `downloading` | Byte counts from Ollama's pull stream |
| `loading` | The digest is on disk; a one-token request is in progress |
| `publishing` | That request succeeded, `/api/ps` lists the model and, in GPU mode, it is fully in VRAM |
| `ready` | The gateway revision containing the route is active |

The route is added only once the model answers, so a failed download never leaves
a published endpoint. The loop renders the gateway file from saved models and
keys, and submits a revision only when it differs from the current one, so
repeating a step changes nothing.

At most one download runs at a time. Deploying the same model and name again
returns the existing one. Deleting twice succeeds twice.

## Connecting an application

A new binding kind, beside `managed_database` and `external_database`:

```toml
[services.web.bindings.OPENAI_BASE_URL]
model_gateway = "url"

[services.web.bindings.OPENAI_API_KEY]
model_gateway = "key"
models = ["qwen3-8b"]
```

A binding, rather than plain variables, because Hakopod already rejects `API_KEY`
names in `env`, and because access then follows the specification: removing the
binding from the TOML by hand also removes network access and the key.

- There is one key per application, allowed to call the union of its listed
  models. Connecting a second model changes `models`, not the key.
- Applications must send a model name, and no standard variable carries it. The
  connection screen shows it and offers an optional plain `OPENAI_MODEL`.
- An existing `OPENAI_API_KEY` is shown as a replacement in the plan.
- The key is deleted once neither the saved nor the running revision uses it.
- A new key works after the gateway's own revision is applied, usually seconds
  after the application starts. Until then the gateway answers 401.
- An application may use models in any environment of the same project, if the
  user can deploy to both. Managed databases allow only the same environment. This
  is wider because running a second copy for staging is often impossible.

## Deleting

A connected model cannot be deleted; the error names the applications to
disconnect. This matches managed databases. Then:

1. Remove the gateway route and personal keys, and confirm they are gone.
2. Deploy an empty revision, which removes the engine and keeps the volume.
3. For "keep weights", stop: the model shows as stopped and its disk use stays
   visible. For "delete weights", delete the application and reclaim its volume.

The gateway stays after the last model and cannot be removed on its own. It idles
at about 14 MiB. Generic edit and delete of a managed application are refused with
a link to Models, the way previews restrict them today.

## Failures

Every failure has a code, a plain cause and a next step, shown identically in the
dashboard, CLI and API, and logged without keys.

| Failure | What happens | What the user is told |
| --- | --- | --- |
| Does not fit | Nothing is created | What is short, by how much, and what fits |
| Registry unreachable or download interrupted | Resume with growing delays, five attempts, then `error` | Check outbound access, then retry; progress is kept |
| Digest changed upstream | Stop before downloading and record the new digest | Both digests; approve or update Hakopod |
| Disk low | Stop the download, no route | Space needed and free |
| Out of memory | Remove the route after repeated kills | Smaller version or context, or fewer requests at once |
| Engine crash | Kubernetes restarts it with backoff; status leaves `ready` | Last exit reason and a log link |
| GPU requested but not used | `error`, no route | Check the NVIDIA runtime and device plugin |
| Gateway update fails | The old configuration keeps running; stop after five attempts | Cause, and that new keys do not work yet and deleted keys still do |
| Gateway down | Models show "endpoint unavailable"; other applications are unaffected | Gateway status and logs |
| Control plane restarts mid-download | The lease expires and the download resumes | Nothing; progress continues |

Stopping an unhealthy engine after repeated failures means scaling through a
normal revision, so it stays visible and reversible.

## Security

- **Inputs.** Users choose catalog IDs, quants and context sizes from lists.
  Names use the existing name rules. No user value enters a command or a config
  file as text; the gateway file is produced by an encoder from typed values.
- **Public route.** Only `/v1/chat/completions`, `/v1/completions`,
  `/v1/embeddings` and `/v1/models` are routed, through a small generic field,
  `public_paths`, on public services. The gateway's admin port is never public.
- **Keys** never appear in list responses, logs, events or plans. The gateway file
  holds only hashes of 256-bit random keys. Prompt logging stays off.
- **Containers** run without root and with no added privileges, like every other
  workload.

## CLI, MCP and dashboard

- **CLI:** `hakopod model catalog | plan | deploy | list | show | retry | delete |
  connection-plan | connect | disconnect | key`, following `hakopod database`:
  flags for confirmation, JSON output, `--file` optional.
- **MCP:** `list_models`, `inspect_hugging_face_model`, `model_status`, `plan_model` and `plan_model_connection`
  are read-only. `deploy_model` and `connect_model` need `--allow-deploy` and
  accept only a `plan_id`, like `deploy`. Deletion stays in the generic operations
  with their existing opt-ins. Tools never return a key.
- **Dashboard:** a Models entry beside Databases: catalog, a review page led by
  the fit result, a detail page with real progress, and a connect page.

## Delivery

Each step is its own pull request, tested and usable without the next.

| Step | Contents | Main tests |
| --- | --- | --- |
| a | Catalog and fit check, no API | Table-driven model × quant × server; catalog validation |
| b | Tables, engine, loop, plan, deploy, delete, GPU runtime class | Crash and retry at each step; no-fit, download failure, engine crash |
| c | Gateway, routes, keys, limits, public route | Configuration rendering; key lifecycle; strict authentication |
| d | Binding, connection plan, disconnect | Removal by TOML; revocation; network denial |
| e | Dashboard | UI tests and the independent review `AGENTS.md` requires |
| f, g | CLI, then MCP | Flag parsing; refusal without `--allow-deploy` |

A live test, `internal/cluster/live_models_test.go`, runs on the `hakopod-dev`
cluster behind `HAKOPOD_MODELS_TEST=1` in its own workflow. With Qwen3 0.6B it
proves deploy, an authenticated `/v1/chat/completions`, an injected variable used
from a second application, and full cleanup.

**GPU support needs a real machine.** CI has none, and the repository records no
GPU run so far. Until someone tests it on one, the docs will say GPU support is
implemented but not verified.

README and guide updates land with the step that makes them true.

## Proven, and still to prove

Proven with the pinned images: Ollama and agentgateway run as a non-root user with
a read-only root file system, downloads through a port-forward work, and the thread
finding above.

Proven on a development cluster on 2026-12-26, with `bge-m3` from the real registry:
the control plane was killed during the download, and after its restart the download
continued from the same 225 MB. With the registry blocked, the model stopped after
five attempts with a clear error, and one retry finished the download once the
connection was back. `scripts/run-development-models-acceptance.py` does not cover
this; it was a manual run.

Proven on 2027-01-01 with files from huggingface.co and the engine of the pinned arm64
image, in a container without internet: the plan came from the real GGUF header, a
download that was stopped at 44.0 of 88.2 MB continued from the same byte, the
SHA-256 matched, and the engine loaded `bartowski/SmolLM2-135M-Instruct-GGUF` and
answered a chat request. The same run with `CompendiumLabs/bge-small-en-v1.5-gguf`
returned embeddings. This ran the real download code over `docker exec`, without
Kubernetes. The streaming over Kubernetes exec has its own tests against a local server.

Still to prove: a download resumes when the engine's pod restarts too, a Hugging Face
download on a real cluster, a private or gated repository with a real token, and
everything about GPUs.

## Out of scope for v1

Hosted fallback and dollar budgets, vLLM and SGLang, splitting a model across servers or GPUs, fine-tuning, image,
audio and video models, autoscaling and scale to zero, billing, a public model
marketplace, uploading weights, AMD and Intel GPUs, private registries, more than
one gateway replica, sharing models between projects, changing the quant of a
running model (deploy another instead), and Hakopod Cloud, whose hosted policy
refuses GPU workloads today.

[cves]: https://cloudsail.com/blog/litellm-production-security
[keys]: https://docs.litellm.ai/docs/proxy/virtual_keys
[mem]: https://github.com/BerriAI/litellm/issues/58546
[k3sgpu]: https://docs.k3s.io/advanced#nvidia-container-runtime-support
[gfd]: https://github.com/NVIDIA/k8s-device-plugin/blob/main/docs/gpu-feature-discovery/README.md
[agw]: https://github.com/agentgateway/agentgateway
