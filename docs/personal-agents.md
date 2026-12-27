# Personal Agents

Personal Agents gives you AI agents that run on your own server. You chat with
them in the browser. They remember what you tell them, run routines on a schedule,
and use the apps you connect. You choose the model: one from
[Hakopod Models](models.md), or one you pay for with an API key.

It is a [template](templates.md) that installs [Rakazo](https://github.com/elie222/rakazo),
an open-source project under the Apache 2.0 license, together with its own
PostgreSQL database. Hakopod does not change Rakazo. Its features and its agents'
behaviour come from that project.

**Agents have no computer of their own yet.** Rakazo can give an agent a machine
to browse the web and run programs. This preset turns that off, because running
such machines safely next to your other applications needs more work.

## Before you start

You need:

- **An address with HTTPS.** Sign-in works only at the address you enter during
  setup, so decide on it first, for example `https://agents.example.com`. You connect
  that name to the application after installing it. The address that Hakopod
  generates does not work here, because it is not known before the first deployment.
- **About 1.6 GiB of free memory**, without a model, and 10 GiB of disk.
- **A model.** See the next section.

## Choose a model

| Choice | Where your prompts go | What you need |
| --- | --- | --- |
| A model on this Hakopod server | They stay on your server | A running chat model in the same project and environment, with a context of at least 16,384 tokens |
| Anthropic API key | To Anthropic, which bills you | An API key |
| OpenRouter API key | To OpenRouter and the model's provider, which bill you | An API key |
| Choose after signing in | Depends on the provider you add | Nothing yet |

The context holds the agent's instructions, your conversation, and what its tools
return. In our tests, an agent used about 7,500 tokens by its second message. The
catalog's default is too close to that, so raise the context when you deploy a model
for agents. Choose 32,768 if you have the memory:

```sh
hakopod model deploy MODEL --name brain --context 32768 \
  --project demo --environment production --wait
```

Hakopod checks the context and connects the model for you. The application gets
its own key, which works for that model only.

**Without a GPU, use an API key if you want quick answers.** An agent sends several
thousand tokens with a message, and a CPU needs minutes to read them. We measured this
with one agent on servers with four CPU cores and 16 GB of memory:

| Model | Server | First greeting | Next answer | What it did |
| --- | --- | --- | --- | --- |
| Qwen3.5 4B | x86 | 2 to 3 minutes | 6 minutes | Answered correctly in both runs |
| Qwen3.5 4B | ARM | 6 minutes | 18 minutes | Answered correctly in one run |
| Llama 3.2 3B | x86 | 1 to 3 minutes | 4 to 7 minutes | One clean answer in four runs; the others asked the question back or mixed raw tool commands into the reply |
| Qwen3 0.6B | x86 | 1 minute | 2 minutes | Often repeated its instructions |
| Qwen3 0.6B | ARM | 3 minutes | 12 minutes | Often repeated its instructions |

Choose Qwen3.5 4B or a larger model. The smaller ones are too weak for agents. These
were single short questions, so they do not show how well a model handles long tasks.
A larger server is faster, but expect minutes, not seconds. With a Hakopod model, an
agent waits up to 30 minutes for the model to answer. We have not measured a GPU.

## Install it

1. Open **Catalog** and choose **Personal Agents (Rakazo)**.
2. Choose the project, environment and name.
3. Enter your email address. It becomes the first account and the administrator.
4. Choose the model.
5. Enter the site address, and leave public exposure on.
6. Choose the owner password yourself, and let Hakopod generate the other secrets.
7. Review the plan and deploy it.

A setup job prepares the database and creates your account before the application
starts. When the deployment has succeeded:

1. Open the application's **Domains** page and add the name you entered as the site
   address.
2. Create the two DNS records it shows, and verify them.
3. Deploy the new revision, which activates the domain and requests its certificate.
   [Domains](pending-domains.md) explains these steps.
4. Open the address and sign in with your email address and the owner password.

Nobody else can create an account, because public sign-up is closed.

## Look after it

**Back up the encryption key.** Rakazo encrypts chats and saved credentials with
`encryption-key`. A database backup without this key cannot be read. Keep a copy of
the key outside the server, and never change it.

There are two volumes: `db` holds the database, and `data` holds files that agents
and people save. Back up both.

**Reset a password.** Email is off, so there is no "forgot password" message. Open
a terminal in the `api` service and run:

```sh
node dist/cli/admin.js account password-reset you@example.com --generate
```

It prints a new password once and signs that account out everywhere. Changing the
`owner-password` secret in Hakopod does not change the account.

**Change the model later.** If you change the context of the connected model, or want
to use another Hakopod model, install the new values with a new deployment of this
application. You can also add providers inside the application.

**Change your email address.** If you change the owner's address inside the
application, change `OWNER_EMAIL` and `RAKAZO_ADMIN_EMAILS` in its TOML as well.
Otherwise the next deployment creates a second account with the old address.

## What leaves your server

- Prompts, when agents use an API key. With a Hakopod model they stay on the server.
- Whatever agents send to the apps you connect.
- A request to GitHub for the latest Rakazo release, when an administrator opens the
  administration page.

Rakazo's product analytics are off.
