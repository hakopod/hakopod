Hakopod 0.1.0-alpha.106 is a security release. We checked the whole product for security problems and fixed what we found. Please upgrade, and read "After the upgrade" below, because some things that worked before now need an approval or a confirmation.

**What is safer now**

- **Accounts.** If your account has a second factor, Hakopod asks for it before a change that would outlive a password reset, such as making an administrator, creating an installation-wide key or changing a Git connection. You also get recovery codes, and an administrator can reset the sign-in methods of somebody who lost a device.
- **Git.** Projects use only repositories that an administrator connected or allowed for them. One new setting lets project administrators connect repositories themselves.
- **Saved secrets.** A saved password or token goes only to the server it was saved for. If you change that server, enter the secret again.
- **Domains.** One application can no longer take over the DNS records or the custom hostname of another.
- **Fair shares.** One project or one visitor can no longer use up the sign-in limits, the serverless gateway, the model gateway, notification delivery or the runner queue for everybody else.
- **Dashboard.** Other sites cannot show the dashboard in a frame, and large or slow uploads cannot use up its memory.
- **Outgoing requests.** Addresses that users enter, such as webhooks, registries and external databases, all follow one rule that refuses private and internal addresses, unless an administrator allowed a private destination.
- **Newer parts.** Node, Helm, K3s, HAProxy, cert-manager, PostgreSQL and the libraries of Hakopod have their current patch releases.

**After the upgrade**

1. **Update the runtime.** `installer.sh --upgrade` also updates Node, Helm and the maintenance helper. An upgrade from the dashboard cannot do that, so run `sudo sh installer.sh --update runtime` on the server once. Updates shows a note until then.
2. **If you use Kubernetes patches, check for a rate limit without a valid period** before you update HAProxy or restart the server. It can stop the public traffic of every application, also in earlier releases. docs/kubernetes-patches.md shows how to find and remove it, under "After an upgrade". `--update ingress` checks for it too.
3. **Then update K3s, HAProxy, cert-manager and PostgreSQL** with `--update k3s`, `ingress`, `cert-manager` and `database`, one at a time and at a quiet moment. `--update ingress` stops public traffic, usually for less than a minute. Do not save HAProxy settings in the dashboard while it runs. Each command says what it interrupts and asks first. If you press Ctrl-C, it puts the old version back or finishes, so wait for it. After a crash or power cut, run the same command again. See "Update the runtime" in docs/installation-maintenance.md.
4. **Open Settings > Git providers > Builds to review.** Some builds that a migration installed are stopped until an administrator installs them again. Their applications keep running, but pushes that arrive in the meantime are not built.
5. **Allow repositories.** Project administrators can no longer connect new repositories, unless you allow each repository or turn the new setting on. Applications that are already connected keep working.
6. **Sign in to the CLI again.** If your account has a second factor, `hakopod login` from a verified browser session is needed before the CLI may make the changes named above. API keys keep working as before.
7. **Create recovery codes** under Account security if you added a passkey in an earlier release.

**What else can behave differently**

- **HAProxy annotations in Kubernetes patches are checked more strictly.** A service with a refused value keeps running, but its next release, restart or rollback fails and names the annotation. The list is in docs/kubernetes-patches.md under "After an upgrade".
- **Custom hostnames** with your own CNAME target can need a TXT record. Verified hostnames stay as they are.
- **DNS records** that an earlier release created count as somebody else's. An administrator has to confirm before Hakopod replaces one.
- **Serverless services** can answer 429 or 503 when one project uses more than half of the gateway.
- **Agents** need the `agent:credentials` permission to change mail delivery or sign-in providers, to invite people, or to make somebody an administrator.
- **Some people show "Address not confirmed"**, for example if they joined with a copied invitation link. They can sign in as before. See docs/accounts.md before you reset such an account by email.
- **Uploads to the API** must arrive within 30 seconds, otherwise the answer is 408.

**Also fixed**

- A new application with several services could stay stuck with "secret not found", because one service removed the saved environment of another that started at the same moment. If a service is stuck like this, deploy it again after the upgrade.

AI agents did this security check and reviewed each other's fixes. No outside company has audited Hakopod, and we do not claim that no problems remain. SECURITY.md says how to report one privately.

Install this prerelease:

```sh
curl --fail --location \
  https://github.com/hakopod/hakopod/releases/download/v0.1.0-alpha.106/installer.sh -o installer.sh &&
sudo sh installer.sh --version 0.1.0-alpha.106
```

Upgrade an alpha.104 or alpha.105 installation:

```sh
curl --fail --location \
  https://github.com/hakopod/hakopod/releases/download/v0.1.0-alpha.106/installer.sh -o installer.sh &&
sudo sh installer.sh --upgrade --version 0.1.0-alpha.106
```

Older installations need a supported intermediate release. The upgrade backs up PostgreSQL and configuration before it restarts the management API and dashboard, and it runs five database migrations. Keep these backups. Replacing binaries does not reverse database migrations.

The OSS release and Cloud production deployment have separate verification.
