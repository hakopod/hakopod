# Models

Models runs open models on your own servers. You pick one from a catalog or
[from Hugging Face](#models-from-hugging-face), review a plan that says whether it fits,
and deploy it. You get an OpenAI-compatible endpoint that asks for a key on every
request. You can also connect an application, which then receives the endpoint and its
own key as environment variables.

Each model is an ordinary Hakopod application running
[Ollama](https://ollama.com), with its own memory limit, disk, logs and revisions.
One small gateway for the whole installation checks keys and passes requests to
the right model. Prompts and answers stay on your servers: the gateway has no
route to the internet and does not log them.

Models is new in this alpha, and only self-hosted installations have it. Read
[what it does not do yet](#limits-of-this-alpha) before you depend on it.

## What your server needs

A model has to fit in memory, together with the text it is working on. Hakopod
works out what it needs like this:

```text
needed = (weights + requests at once × context tokens × memory per token + 512 MiB) × 1.10
```

A chat model can answer 1, 2 or 4 requests at once. More requests mean less waiting
for each other, and each one reserves memory for its own context. When you leave the
choice to Hakopod, it takes the largest number that fits and, on a CPU server, uses
at most half of the memory that would otherwise stay free. The plan shows the number.
Embedding models answer one request at a time.

It compares the need with what the server really has free. Hakopod takes the server's
memory and subtracts the larger of these two:

- what other workloads reserved;
- what is in use now, plus what other models were promised and do not use yet. A
  model that is still downloading or loading counts in full.

It also keeps back 5% of the memory, and at least 512 MiB. If the server does not
report how much memory is in use, the fit is `unknown`.

The disk needs room for the rest of the download plus 5 GiB. The first model on a
server also needs 8.2 GiB for the Ollama image, which later models share.

These are the needs of each catalog model at its default quant and context, for one
request at a time. The
memory column is for the model alone, so the server needs more than that in total.

| Catalog ID | Download | Memory needed | Estimated tokens per second on a CPU |
| --- | --- | --- | --- |
| `qwen3-0.6b` | 0.5 GiB | 1.6 GiB | 22 to 91 |
| `llama3.2-3b` | 1.9 GiB | 3.6 GiB | 5 to 23 |
| `qwen3.5-4b` | 3.1 GiB | 5.1 GiB | 3 to 14 |
| `llama3.1-8b` | 4.6 GiB | 6.7 GiB | 2 to 9 |
| `deepseek-r1-8b` | 4.9 GiB | 7.1 GiB | 2 to 9 |
| `ministral-3-8b` | 5.6 GiB | 7.9 GiB | 1 to 7 |
| `qwen3.5-9b` | 6.1 GiB | 8.4 GiB | 1 to 7 |
| `gemma4-12b` | 7.5 GiB | 11.7 GiB | 1 to 5 |
| `mistral-small3.2-24b` | 14.1 GiB | 17.5 GiB | 1 to 3 |
| `qwen3-30b` | 17.3 GiB | 20.4 GiB | 5 to 23 |
| `muse-glimmer-1.5` | 17.9 GiB | 20.7 GiB | 1 to 2 |
| `nomic-embed-text-v1.5` (embeddings) | 0.3 GiB | 0.9 GiB | not estimated |
| `bge-m3` (embeddings) | 1.1 GiB | 2.6 GiB | not estimated |

A longer context needs more memory. Some models also have a Q8 quant, which keeps
more of the original quality and is larger and slower. The catalog shows both.

### Without a GPU

It works, and it is slow. People read at about four or five tokens per second, so
an 8B model on an ordinary server can feel like watching someone type. That is
fine for summaries, background jobs and trying things out. It is not a
replacement for a hosted chat service, and several people asking at once will
wait for each other. Embedding models and models under about 4B are the most
useful choices on a CPU.

The speeds are estimates from typical server memory speed and the size of the
model. Hakopod does not measure your server.

Muse Glimmer reasons before every answer, which adds to the wait. On a cloud server
with 8 vCPUs and fast memory it wrote about 4 tokens per second. "What is the capital
of France?" took 46 seconds, and reading a 6,000-token conversation took 5 minutes.

Left alone, Ollama starts one thread for every core of the server, even when its
CPU limit is lower. The threads then wait for each other and answers nearly stop.
Hakopod therefore sets the number of threads to half of the whole cores in the
model's CPU limit, rounded up: 5 threads for a limit of 9 cores. On a 10-core
machine we measured this while the pinned Ollama version generated 40 tokens:

| CPU limit | Threads | Result |
| --- | --- | --- |
| 4 cores | 10, Ollama's default | Not finished after 60 seconds |
| 4 cores | 4 | Finished in 0.43 seconds |
| 9 cores, machine busy | 9 | Not finished after 18 seconds, twice |
| 9 cores, machine busy | 5 | 27 and 87 tokens per second |
| 9 cores, machine busy | 4 | 136 tokens per second |

The machine was a virtual machine on a laptop under load. The numbers show the
effect and are not a benchmark of a server.

### With an NVIDIA GPU

GPU support is implemented, but **we have not verified it on real hardware yet**.
If you try it, [tell us how it went](https://github.com/hakopod/hakopod/issues/new).
The server needs:

1. NVIDIA drivers.
2. The
   [NVIDIA container toolkit](https://docs.k3s.io/advanced#nvidia-container-runtime-support),
   installed before K3s starts, so that K3s finds the `nvidia` runtime. Hakopod uses
   that runtime for models only. Your other services with a GPU keep the runtime they
   have.
3. The [NVIDIA device plugin](https://github.com/NVIDIA/k8s-device-plugin), so
   that Kubernetes can hand out the GPU.
4. [GPU feature discovery](https://github.com/NVIDIA/k8s-device-plugin/blob/main/docs/gpu-feature-discovery/README.md),
   which reports how much memory the GPU has. The device plugin's chart leaves it off by
   default.

The whole model has to fit in the GPU's memory, using the "memory needed" column.
The server also needs about 2 GiB of ordinary memory plus an eighth of the
download. Without feature discovery, or when the GPU is shared, Hakopod cannot
know what is free, and the fit is `unknown`.

After loading a model, Hakopod checks that all of it is in GPU memory. If it is
not, the model ends in an error instead of quietly running on the CPU.

### What the plan tells you

| Fit | Meaning | Can you deploy? |
| --- | --- | --- |
| `fits` | Memory, disk and, with a GPU, its memory are known and sufficient | Yes |
| `does_not_fit` | Something is known to be short. The plan tells an administrator what, by how much, and what would fit instead | No |
| `unknown` | Hakopod could not find something out, such as memory use, GPU memory or free disk space | Only after you accept the risk |

The check runs again when you deploy. If the server changed in the meantime, you
get a new plan to review. When two models are deployed at the same moment, the
second one is checked with the first one counted. A retry runs the check too, and
is refused with the reasons when the model no longer fits.

## Deploy a model

The first model also creates the gateway, in its own project called
`model-gateway`. For that reason an installation administrator has to deploy the
first model. After that, anyone who can deploy to a project can add models to it.

In every interface, the model's name is what clients send in their requests. It
has to be unique in the installation.

### In the dashboard

1. Open **Models** and choose a model from the catalog.
2. Choose the quantization, name, project and environment. The context length,
   requests at once and accelerator already have sensible values.
3. Review the plan. It starts with the fit, then lists what will be created.
4. Deploy, and follow the progress on the model's page until it says it is ready.

### With the CLI

```sh
hakopod model catalog
hakopod model plan llama3.2-3b --project demo --environment production
```

The plan starts with the fit and ends with the command that deploys exactly what
you reviewed. In a terminal you can also run `deploy` directly. It prints the
plan and asks before it changes anything:

```sh
hakopod model deploy llama3.2-3b --name helper \
  --project demo --environment production --wait
```

A script has no one to ask, so it has to pass `--plan-digest` from a reviewed
plan. If the fit is unknown, add `--accept-unknown-fit`. `--quant`, `--context`,
`--accelerator` and `--node` change the defaults.

`--wait` prints the progress for up to an hour, or for as long as `--wait-timeout`
says. Stopping it does not stop the download.

```sh
hakopod model list
hakopod model show helper        # status, address and how to call it
```

The commands from here on use the project and environment that `hakopod login`
saved. If you did not set them there, add `--project` and `--environment`.

`show`, `retry`, `delete`, `connect` and `key` accept a model's name or ID. To change
the context or requests at once of a model, or to start a stopped one, plan and deploy
its ID:

```sh
hakopod model plan MODEL_ID --context 16384 --parallel-requests 2
```

Every command takes `--json`. A plan that does not fit exits with code 4, and
`--wait` exits with code 5 if the model fails.

### With an agent over MCP

`list_models`, `inspect_hugging_face_model`, `model_status`, `plan_model` and
`plan_model_connection` only read and plan. `deploy_model` and `connect_model` appear
when the server is started with `--allow-deploy`, and accept only the `plan_id` of a
plan from the last ten minutes. A model that does not fit gets no `plan_id`. An unknown
fit needs `acknowledge_unknown_fit`, which the agent should set only after asking you.

These tools never return a key, and none of them takes a Hugging Face token. Creating a
key, changing a deployed model and deleting one are not among them. See
[agent control](agent-control.md) for the separate permissions those operations need.

## Models from Hugging Face

You can deploy a model that is not in the catalog straight from
[huggingface.co](https://huggingface.co). Hakopod reads what the repository offers,
checks what fits, and shows the same kind of plan. Afterwards the model behaves like
any other: gateway, keys, connections, retry and deletion are the same.

The repository needs **GGUF** files, the format that Ollama runs. Many publishers
offer them in a separate repository whose name ends in `-GGUF`. If you name a
repository without GGUF files, Hakopod says so and lists the conversions that Hugging
Face knows, each with its publisher and number of downloads. It never chooses one for
you, because a conversion by someone else is someone else's file.

Public models need no account and no token.

### Deploy one

**Dashboard.** Open **Models**, **Deploy model**, then **Deploy from Hugging Face**.
Enter `owner/name` or paste the model's address and choose **Look up model**. You see
the publisher, license, access and every version with its size and fit. The suggested
version comes first. **Deploy** next to a version opens the usual form, and the review
adds the exact commit, file and SHA-256.

**CLI.**

```sh
hakopod model inspect hf.co/OWNER/NAME
hakopod model plan hf.co/OWNER/NAME --quant Q4_K_M --name helper
```

Without `--quant`, Hakopod suggests a version that fits: Q4_K_M or the closest one that
fits, otherwise the largest one that does. If none is known to fit, it says so and
suggests nothing. The plan ends with the command that deploys exactly what you reviewed;
it names the commit. `--model-revision` reads another branch or tag than `main`.

**MCP.** `inspect_hugging_face_model` reads a repository, and `plan_model` accepts
`hf.co/OWNER/NAME` as `catalog_id`.

### Private and gated models

Some publishers ask you to accept their terms first (a gated model), and some
repositories are private. For those Hakopod needs a Hugging Face access token:

1. For a gated model, open its page on huggingface.co and accept the terms with your
   account. Some publishers approve each request by hand.
2. Create a token with read access in your
   [Hugging Face settings](https://huggingface.co/settings/tokens). A fine-grained
   token also needs permission to read gated repositories.
3. Save it for the project environment, in the lookup page's token section or with the
   CLI, which asks for it without showing it:

   ```sh
   hakopod model token set --project demo --environment production
   ```

   Scripts can use `--stdin` or `--from-file FILE`. A token is never accepted as an
   argument, because arguments end up in shell history and process lists.

There is one token per project environment. Everyone who can deploy there can use it and
can read the names, sizes and licenses of the repositories it opens. Nobody can read the
token back. Other projects and environments cannot use it. `hakopod model token show`
says whether one is saved, and `token delete` removes it. Saving another one replaces
it. When Hugging Face cannot be asked at that moment, the token is saved and Hakopod
says that it could not be confirmed. To end a token's access everywhere, revoke it on
huggingface.co too.

Hakopod uses the token only after Hugging Face refused the request without it. It sends
the token only to huggingface.co, not to the storage servers that huggingface.co
redirects downloads to, and it never puts the token in the model's application. When the
download is complete, the model no longer needs it.

### What exactly runs

The plan pins the commit and the SHA-256 of every file. Hakopod checks the finished
download against them. When the publisher adds a commit before your download is
complete, Hakopod still downloads the version you approved. When the publisher removed
that commit, Hakopod takes the same files from the current one. If the files are
different there, it stops with `upstream_changed` and shows both values, as for catalog
models. A deployed model does not follow later changes. To get a newer version, look
the model up again and deploy it as a new one.

Nobody at Hakopod has tested these models. Read the license on the model's page: the
plan shows what the publisher states and warns when it is missing or not a known
open-source license.

### If you go back to an earlier release

Releases before alpha.107 do not serve models from Hugging Face. Do not retry or change
such a model there, because that removes the record of its files. After you upgrade
again, choose **Retry**. If a model was retried or changed on the earlier release, delete
it and deploy it again.

### What does not work

- A server that reaches the internet only through an HTTP proxy. Hakopod connects to
  `huggingface.co` directly and does not use proxy settings such as `HTTPS_PROXY`.
- Models without GGUF files, such as safetensors-only repositories. There is no second
  engine and no conversion on your server.
- Architectures that the installed Ollama version cannot run. Hakopod reads the
  architecture from the file and refuses before downloading anything.
- Images and sound. A model that also understands them answers text only, because the
  separate `mmproj` file is not loaded.
- LoRA adapters, draft models and speech, image or reranking models.
- Embedding models work when the file says that it is one. Otherwise they are refused.
- A split model works when all its parts are there, up to 32. An incomplete one is not
  listed.
- A file whose header describes far more than any known model does. Hakopod refuses it
  to protect its own memory.
- Many lookups at once. Three run at the same time, and others wait for up to 15
  seconds before they are asked to try again.
- The estimates come from the file itself rather than from a test, so leave some room.

## What happens after you deploy

| Status | What is happening |
| --- | --- |
| `deploying` | The application and its disk are being created |
| `downloading` | The weights are coming from the Ollama registry or Hugging Face. The progress is real, in bytes |
| `loading` | The weights are on the disk, and the model is answering a first test request |
| `publishing` | The model answers. The gateway is being told about it |
| `ready` | The endpoint works |
| `error` | Hakopod stopped. The model shows the cause and the next step |
| `stopped` | The model is not running, and its weights are still on the disk |

The endpoint only starts to work once the model has answered a request, so a
failed download never leaves a broken endpoint behind. Hakopod can restart during
a download; it picks up where it was.

## Connect an application

Connecting an application is a reviewed deployment of that application. The
application has to be in the same project as the model. In the
dashboard, open the model and choose **Connect application**. With the CLI:

```sh
hakopod model connection-plan helper --application-id shop --service api \
  --model-variable OPENAI_MODEL
hakopod model connect helper --application-id shop --service api \
  --model-variable OPENAI_MODEL --wait
```

The service gets these variables:

| Variable | Value | Change the name with |
| --- | --- | --- |
| `OPENAI_BASE_URL` | The private address of the gateway | `--url-variable` |
| `OPENAI_API_KEY` | The application's own key | `--key-variable` |
| `OPENAI_MODEL` | The model's name. Optional, and off unless you ask for it | `--model-variable` |

If the service already has a variable with one of these names, the plan warns
that it will be replaced. When you connect a second model to the same service, the
address and key variables it already has are used again.

An application has one key for all the models it is connected to. You never see
that key. Only connected services can reach the private address.

In the application's TOML, a connection is two bindings. Removing them by hand
and deploying also removes the access:

```toml
[services.api.bindings.OPENAI_BASE_URL]
model_gateway = "url"

[services.api.bindings.OPENAI_API_KEY]
model_gateway = "key"
models = ["helper"]
```

To disconnect, use **Disconnect** on the model's page or
`hakopod model disconnect helper --application-id shop --service api`. If you gave
the model name another variable than `OPENAI_MODEL`, add `--model-variable` so that
it is removed too.

To give a model to AI agents that you can chat with, install
[Personal Agents](personal-agents.md). It connects the model for you.

## Call it from code

Any OpenAI client works. The official ones read `OPENAI_BASE_URL` and
`OPENAI_API_KEY` by themselves, so a connected application only has to send the
model's name:

```python
from openai import OpenAI

client = OpenAI()
answer = client.chat.completions.create(
    model="helper",
    messages=[{"role": "user", "content": "Say hello in five words."}],
)
print(answer.choices[0].message.content)
```

Streaming works too. The gateway also serves `/v1/completions`, `/v1/embeddings`
and `/v1/models`. Embedding models answer only on `/v1/embeddings`:

```python
vectors = client.embeddings.create(model="search", input=["first text", "second text"])
```

On a CPU a long answer can take minutes. Give your client a generous timeout, or
stream the answer.

## The public endpoint

It is off until an administrator turns it on. Connected applications do not need
it. Turn it on to call your models from a laptop or from another server.

The address is `https://models.<your application domain>/v1`, so the installation
needs an application domain, and that name has to point at your server. In the
dashboard, use the gateway's settings under **Models**. With the CLI:

```sh
hakopod model gateway show
hakopod model gateway plan --public on
hakopod model gateway deploy --public on
```

Only the four API paths above are public, and each of them asks for a key.
`--public off` removes the address again. Without `--public`, the same command
updates the gateway to the version that comes with your Hakopod release.

## Keys

Connected applications get their key by themselves. For anything else, create an
access key on the model's page or with the CLI:

```sh
hakopod model key create helper --name laptop --requests-per-minute 60
```

**The key is shown once.** Store it straight away; Hakopod cannot show it again.
The CLI prints the key alone on standard output, so you can send it to a secret
store without putting it on the screen. Creating a key needs a credential with
`agent:credentials`, which `hakopod login` asks for only with `--allow-credentials`:

```sh
hakopod model key create helper --name ci | your-secret-store put MODEL_KEY
```

An access key can call one model, and a model can have 20 of them. The request
limit is optional. Over the limit, the gateway answers 429 until the next minute.

```sh
hakopod model key list helper
hakopod model key delete helper KEY_ID
```

The gateway stores only hashes of keys. Every change of a key or a model replaces
the gateway with one that has the new settings. That usually takes seconds, and
the old gateway keeps answering until the new one is ready. It also means:

- **A deleted key can stay usable for up to two minutes** on a connection that was
  already open. New connections are refused once the new gateway has taken over.
- **A reply that is still running two minutes after the change is cut.** Send the
  request again.
- **Request limits start again from zero**, so a client can briefly send more than
  its limit.

All keys and models share one gateway configuration of limited size. Access keys
may use half of it, so there is always room to connect applications. When it is
full, Hakopod refuses new keys, connections and models and says what to delete.
Deleting always works.

One project cannot take all of it from others. A project that uses more than a
quarter can add something only while a quarter of the whole is free. That last
quarter is for projects that use less. They share it, so it can run out too when
several projects grow. This holds for the whole configuration and for the half that
access keys may use. Stopped models count towards a project's use.

A project that already uses more keeps all its models, connections and keys, and
can start its stopped models again as long as everything fits. Only additions are
refused until it is smaller. While no other project has an application, one project
can use everything. A project that starts later may then find little space until
the first one removes something.

If the gateway cannot be updated, `hakopod model gateway show` and the dashboard
give the cause. Hakopod stops after five failed attempts with the same settings.
Until an update succeeds, new keys do not work and **deleted keys still do**. Fix
the cause, then save the gateway settings again, for example with
`hakopod model gateway deploy`. Changing a key or a model also starts a new try.

## Delete a model

Disconnect its applications first, and let those deployments finish. Hakopod
refuses to delete a model that an application still uses, and names the application.

Then decide what happens to the download. There is no default:

```sh
hakopod model delete helper --confirm helper --weights keep
hakopod model delete helper --confirm helper --weights delete
```

- **Keep** frees the memory and leaves the model as `stopped`. The weights still
  take up disk space. Deploy the model again to start it without a download.
- **Delete** also removes the weights and the model's application.

Both remove the endpoint and the model's access keys. The gateway stays after the
last model and uses about 14 MiB of memory.

## When something goes wrong

`hakopod model show` and the model's page give the cause and the next step. Hakopod
tries a failed download up to five times, and a failed load up to three times, before it
stops in `error`. Then it waits for you. After fixing the cause, choose **Retry** or run
`hakopod model retry MODEL --wait`.

| Code | Cause | What to do |
| --- | --- | --- |
| `deploy_failed` | The model's application could not be deployed | Open its last deployment to see why, fix that, then retry |
| `download_failed` | The download failed or was interrupted | Check that the server can reach `registry.ollama.ai` or, for a model from Hugging Face, `huggingface.co` over HTTPS, then retry. What was downloaded is kept |
| `upstream_changed` | The model in the registry is no longer the one that was approved. For Hugging Face: the approved commit is gone and the files differ | Compare the digests. Approve the new one with `retry --accept-digest`, or update Hakopod for a newer catalog. Hakopod reads the size of the new version first, and refuses it when the model's volume, the disk or the memory is too small |
| `access_denied` | Hugging Face does not give access to the model | Check that the repository still exists, that its terms are accepted, and that the saved token is valid. Then retry |
| `disk_low` | The disk has too little space | Free enough for the rest of the download plus 5 GiB, then retry |
| `out_of_memory` | The model used more memory than it was given | If you deployed the model before v0.1.0-alpha.98, plan and deploy it again: it could run out of memory after a few long conversations. Otherwise use a shorter context, fewer requests at once or a smaller version |
| `engine_crashed` | Ollama stopped unexpectedly | Read the application's logs. Kubernetes restarts it; retry if it does not recover |
| `gpu_not_used` | The model did not load fully into GPU memory | Check the NVIDIA runtime and device plugin, or deploy on the CPU |
| `load_failed` | The weights are there, but Ollama could not load them | Read the application's logs, then retry |
| `gateway_unavailable` | The gateway is not answering | Check `hakopod model gateway show` and the gateway's logs. The model stays in `publishing` and becomes `ready` by itself once the gateway answers. Other applications keep working |

And these come back from the endpoint itself:

| Status | Cause |
| --- | --- |
| 401 | No key, a wrong key, or a new key that the gateway has not applied yet |
| 403 `model_not_allowed` | The key may not call this model, or the model name is wrong |
| 429 | The key is over its request limit |

## Limits of this alpha

- **One GPU runs one model.** Kubernetes hands out whole GPUs. Further models run
  on the CPU.
- **GPU support is not verified on hardware.** NVIDIA only; AMD and Intel GPUs are
  not supported.
- **A model runs on one server.** It is not split between servers, between GPUs, or
  between a GPU and the CPU. It has one copy and does not scale by itself.
- **Moving a model downloads it again.** The weights are on one server's disk. If
  you lose that server, deploy the model again.
- **No fallback to a hosted provider.** If your model is down, the request fails.
  There are no spending budgets either, because nothing costs money per token.
- **Ollama only.** There is no vLLM engine here. The vLLM [template](templates.md)
  is separate and does not use this gateway.
- **Model names are not secret.** `/v1/models` lists the names of all models to
  anyone with a valid key, including models the key cannot call. Calling them is
  still refused.
- **Keys take a moment.** A newly connected application can start a few seconds
  before the gateway knows its key, and gets a 401 until then. Retry on 401 during
  startup.
- **The quant of a deployed model is fixed.** Deploy another model next to it and
  delete the old one.
- **Only catalog and Hugging Face models.** You cannot upload weights or use another
  registry. See [what does not work](#what-does-not-work) from Hugging Face.

Check the license of a model before you use it. Most catalog models are Apache 2.0
or MIT. The Llama models have Meta's community license, and the plan warns about it.

## Add a model to the catalog

The catalog is `internal/models/catalog.json`. It is built into the server, which
never fetches it from the internet. To add a model that is in the public
[Ollama library](https://ollama.com/library):

1. Add an entry to `items`. You write these fields:

   | Field | Content |
   | --- | --- |
   | `id` | Lowercase letters, digits, dots and hyphens, such as `llama3.2-3b` |
   | `name`, `family`, `description` | What people see. Say plainly what the model is good for |
   | `kind` | `chat` or `embedding` |
   | `parameters` | Such as `8B` |
   | `license`, `license_url` | From the model's publisher |
   | `contexts`, `default_context` | The context sizes to offer, ascending, in multiples of 1024 |
   | `gpu_recommended` | Whether the automatic choice should prefer a free GPU |
   | `default_quant`, `quants` | For each quant, its `name` as the registry reports it, such as `Q4_K_M`, and its `reference`, such as `llama3.2:3b` |

2. Fill in the rest from the registry:

   ```sh
   scripts/update-model-catalog.py
   ```

   It writes the digests, download sizes, context length, memory per token and
   minimum memory, and it updates every other entry whose tag has moved. It reads
   manifests and the start of each model file, never whole weights. Do not type
   these values by hand.

3. Review the diff. A changed digest means the registry now has a different model
   under the same tag.

4. Run the tests, which reject missing fields and numbers that do not match the
   formula above:

   ```sh
   go test ./internal/models
   scripts/update-model-catalog.py --check
   ```

5. Deploy the model once on a development cluster and ask it something. The tests
   cannot tell whether the pinned Ollama version can load it.
