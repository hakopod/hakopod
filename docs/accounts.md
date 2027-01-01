# Accounts and registration

The person installing Hakopod chooses the first owner’s name, email and password.
The setup credential only authorizes that first claim. Public registration never
creates an installation administrator.

Public release binaries keep public registration closed, even when an operator
sets `HAKOPOD_SIGNUP_ENABLED=true`, `[auth] signup_enabled = true`, or switches
deployment mode. First-owner setup stays available until the installation is
claimed. Existing accounts can sign in, and explicit invitations can enroll
members when their invitation proofs are valid, including on Free.

Cloud builds require the `hakopod_cloud` build tag, `managed-cloud` deployment
mode, and `HAKOPOD_SIGNUP_ENABLED=true` (or its operator TOML equivalent) to enable
public registration. The `hakopod_selfhosted` tag always disables that capability,
even if both tags are supplied. Public archives use the self-hosted tag. This is
a policy of the built artifact; someone rebuilding modified source controls their
own binary. Invitation validation and project authorization remain enforced.

The same policy controls email signup, verification and OAuth account creation.
Changing to a self-hosted build, changing deployment mode, or turning registration
off prevents unfinished public verification links and provider callbacks from
creating accounts. `/api/v1/auth/status` reports the effective policy so the
dashboard does not offer public signup when the backend disallows it.

Email registration and password recovery use the existing SMTP configuration:
`HAKOPOD_SMTP_ENABLED=true`, `HAKOPOD_SMTP_ADDRESS`, `HAKOPOD_SMTP_FROM`, and any
required username and password. Production SMTP requires STARTTLS. A missing
email service is shown in the form; no temporary password or verification token
is returned by the API.

Registration sends a verification link before creating the account. Links expire
after 15 minutes and can be used once. The email proof stays in a URL fragment so
it is not sent in page requests or referrers. Hakopod stores the token digest and
a password hash, never a plain password. Request responses deliberately do not
tell callers whether an email address already has an account. SMTP failures use
the same response; the person can retry after a minute or contact the operator.

The new account chooses an invitation addressed to its verified email, or a
personal workspace. A personal workspace is one private project with a
development environment. It grants project administration only to that account;
it cannot be shared, invited into, or attached to a team. Team creation,
invitations and fixed shared project roles are included in Free. Installation
administrators retain their existing installation-wide access.

GitHub, GitLab and Google use the same configured OAuth clients for sign-in and
registration. Provider email verification, browser-bound state and PKCE are
required. New accounts require the Cloud signup policy above or a valid
invitation for that verified email. A provider account never gains an installation role.
After authenticating through an invitation link, the person confirms the choice
to join that workspace or create a separate personal workspace.

Forgot-password links can also set an initial password for an account created
through OAuth. Resetting a password retains authenticator settings and passkeys,
revokes all browser and CLI sessions, and denies outstanding device approvals.
The next sign-in still needs an enabled second factor.

API keys are separate credentials, and a reset keeps them so that automation
survives a forgotten password. If somebody else may have used the account, also
revoke its keys under **API keys**. There is one exception: see
[confirmed addresses](#confirmed-addresses).

## Confirmed addresses

An address counts as confirmed only when its owner proved it, by one of these:

- the link in a registration or password reset email
- the link in an invitation email
- a sign-in or connection with a provider that reports the same, verified address

An invitation link copied from the dashboard or the API does not confirm the
address, because the person who created the invitation has seen it. The mailed
message carries a different link that only the mailbox receives. Joining with a
copied link still works, with or without a mail service: the person chooses a
password, signs in and gets the invited role. **Account security** and **People**
then show **Address not confirmed**. The first owner also starts this way.

An account with an unconfirmed address differs in these points:

- A provider sign-in with the same address does not join it. The person signs in
  with the password and connects the provider under **Settings → Account
  security → Sign-in providers**. That asks for the password, and for a second
  factor if the account has one. The provider account must use the same address.
- Alarm emails are not sent to it. The dashboard inbox is not affected.
- The first mailed password reset also revokes the API keys of the account and
  stops the automatic deployments from Git that it set up, because whoever made
  them may not own the address. An automatic deployment acts with the rights of
  that account whenever somebody pushes to its repository. To continue, sign in
  and save the source settings of each application again. A platform migration
  that this account planned no longer starts; plan it again. One that is already
  running can still finish, so cancel it if you did not start it. The access of
  the model gateway stays, since only the server uses it. This does not apply to
  the installation owner.
- A mailed password reset is refused while the account has a passkey, because a
  passkey signs in without the password. The person signs in with the passkey,
  or an administrator resets the sign-in methods. This does not apply to the
  installation owner either.
- Somebody else may have added an authenticator to the account. After the reset,
  sign-in then asks for a code that the person never set up. Ask an administrator
  to [reset the sign-in methods](#a-lost-passkey-or-authenticator).

An address may contain letters outside ASCII. Two characters are refused, the
Kelvin sign and the capital I with a dot, because they turn into the ASCII
letters k and i in lower case and the address would then match another account.

### Accounts from earlier releases

Earlier releases also confirmed an address when a copied invitation link was
used, and did not record how the link was delivered. After the update:

- Existing accounts keep their password, sessions, connected providers, roles
  and alarm emails.
- An account with a password and no recorded proof is asked for one before a new
  provider can join it, and its first mailed reset follows the rules above. A
  recorded proof is a finished registration, a finished password reset or a
  connected provider.
- An invited account that already has both a password and a provider is left as it
  is, since one person usually set up both. Each one is listed in the audit log
  as `account.review`. If the person did not choose the password themselves, let
  them reset it, and check the API keys and passkeys of the account.

## Second factors

An account can have an authenticator app, passkeys or both. Once it has one, a
session must prove a factor before anybody can add, replace or remove a factor,
create recovery codes or connect a provider. A password alone is not enough. An
account without a factor can add its first one with the password, also when the
organization requires MFA.

A password sign-in asks for the authenticator code when the account has one. An
account whose only factor is a passkey can still sign in with its password. That
session is not verified, so it cannot change how the account signs in, and it
cannot work at all while [organization MFA](pro-access.md#organization-mfa) is
required. **Account security** then shows **Verify this session**, which accepts
the passkey, an authenticator code or a recovery code. Signing in with the
passkey itself is always verified.

Somebody with a second factor also needs a verified session for anything that
gives control over accounts or the server, or that would stay open after a
password reset. For an installation administrator this is:

- making somebody an administrator, or enabling a disabled account
- resetting the sign-in methods of another person
- creating or rotating an API key that is not limited to a project, or that has
  the `admin` or `git:manage` permission for one
- approving a CLI sign-in with installation administration or host access
- granting host access
- changing sign-in providers or mail delivery
- creating an enrollment token for a node
- backing up the management database, changing a schedule or destination that
  holds such a backup, and restoring one
- changing access to the server, adding a VPN device, changing HAProxy settings
  and starting an upgrade
- changing a Git connection or integration, a secret provider, a private
  destination or the cloud account for CI jobs
- opening a repository to a project that may not use it yet, by connecting a source,
  saving or installing a build, importing or migrating an application, or allowing it
  in the settings

These rules apply to other accounts too:

- making somebody an administrator of a project or a team, by role or by
  invitation, and adding somebody to a team that administers a project
- opening a host terminal with a host grant
- changing a Git connection of a project from a CLI session, and opening a new
  repository to a project where the installation lets its administrators do so

Without a verified session the answer is `403` with the code
`mfa_verification_required`. Taking access away needs no verification: disabling
an account, removing administrator rights and revoking keys. Ordinary work needs
none either: deployments, keys without `admin` or `git:manage` for one project, other roles and
backups of a project's databases.

A CLI session counts as verified when a verified browser session approved it, so
an older one needs `hakopod login` again. Machine keys are not affected, and an
administrator without a second factor has nothing to verify.

Ten recovery codes are shown once, when the first factor is added. Each works
once. **New recovery codes** replaces the whole set. Accounts that added a
passkey before this release have no codes until somebody creates them there, so
do that while the passkey still works. Removing the last factor deletes the codes.

### A lost passkey or authenticator

1. Sign in with the password and enter a recovery code. Then remove the lost
   factor and add a new one.
2. Without a code, an administrator opens **Settings → Teams & access → People**
   and chooses **Reset sign-in methods**. This removes the authenticator, the
   passkeys and the recovery codes and ends every browser and CLI session. API
   keys stay. The person signs in with the password and adds a new factor. Check
   who is asking before you do this.
3. Administrators cannot reset the installation owner. Run this on the server:

   ```bash
   sudo systemd-run --wait --pipe --quiet --collect --uid=hakopod-api --gid=hakopod-api --property=EnvironmentFile=/etc/hakopod/api.env --setenv=HAKOPOD_ACCESS_RESET_ACTOR="$USER" /opt/hakopod/current/hakopod-server factor-reset owner@example.com
   ```

   It works for any account and needs no dashboard session.

Adding or removing a factor, new recovery codes, resets and connected providers
are written to the audit log.

Authentication work is bounded: two concurrent password operations, two SMTP
connections, 1000 active challenges, 200 human accounts, and one personal
workspace per account. Email requests allow one delivery per address per minute
and three per hour, with at most 1000 active addresses in that hour. These email
limits are durable and store address digests. Public requests return without
waiting for SMTP, with a short response floor; this keeps mail-server latency
from identifying registered addresses. At most two deliveries run in the
background, each with a 15-second deadline. Failed delivery appears as a redacted
audit event. Lists return at most 100 pending invitations. There is no waiting
queue or additional service.

The acceptance tests use temporary PostgreSQL databases, local SMTP listeners
and local OAuth fixtures. They cover registration gating, verified-email
membership, private-workspace isolation, recovery replay, session revocation,
address confirmation and second-factor changes.
Live provider credentials and outbound email delivery must be configured by the
operator; those services are not exercised by the test suite.
