# Deployment notifications

Open an application's **Deployments → Notification settings** page to configure
email, Slack, Discord or generic webhook destinations. Each application supports
up to five destinations, independently enabled for deployment success, failure
and cancellation. There are no destinations enabled by default.

A deployment notification describes the final release result. It is not a
continuous application-health alarm or proof that a subsequent replay succeeded.
Existing deployments are not replayed when a destination is added.

## Configure a destination

1. Give it a recognizable name and choose a channel.
2. Enter one recipient email or the incoming webhook URL.
3. For generic webhooks, choose a random 32–256 character signing secret and
   configure the same secret in your receiver.
4. Select the events and whether to enable the destination.
5. Review and save, then use **Send test** to queue a test message.

Email uses the installation's existing SMTP settings. An administrator must
enable SMTP delivery first; Cloud users cannot change operator SMTP settings.
A destination can be saved paused while SMTP is unavailable.

Slack delivery is a Hakopod Pro capability. In a self-hosted installation, create
and install a Slack app in your own workspace, then connect it from
**Settings → Integrations → Slack**. Hakopod Cloud uses the centrally published
Hakopod Cloud Slack app only; direct Slack incoming-webhook destinations are rejected
in Cloud and must be migrated to **Settings → Integrations → Slack**.

Existing direct Slack incoming webhook destinations remain readable and can be
disabled or deleted after Pro expires. To disable an expired destination, preserve
its name, channel, events and blank credential fields; changing or replacing a
Slack destination requires an active Pro entitlement. Generic webhooks that resolve
to a Slack or Slack Gov hostname follow the same rule. Other generic webhook,
Discord and email destinations remain available under their existing policies.

For Discord, use Server Settings → Integrations → Webhooks and paste its
https://discord.com/api/webhooks/ URL. Slack link previews/markup and Discord
mentions are disabled in sent messages.

Destinations and webhook signing secrets are encrypted using the installation's
authentication encryption key. They are never returned through the settings API.
When editing, blank destination/secret fields retain the saved values. Changing
the channel type requires entering a new destination. A new webhook URL also needs
the signing secret again, because a saved secret is used only for the URL it was
saved with.

Readers need application deployments:read access. Managing destinations and
sending tests require deployments:write access. Keep destination access aligned
with who should receive application deployment metadata.

## Delivery behavior

A PostgreSQL outbox records notification jobs atomically when a deployment moves
to succeeded, failed or cancelled. Sending happens in a bounded background worker;
delivery failures do not change the deployment's result.

- Successful HTTP responses are 2xx. HTTP 408, 429, 5xx and connection failures retry.
  Other responses, including redirects, fail without automatic retry.
- Delivery has at most five attempts, exponential retry delays and a 24-hour deadline.
- Delivery is **at least once**. A receiver may accept a message just before a
  connection/process failure; use the stable event ID to deduplicate retries.
- At most six messages are sent at once, two of one project, and each attempt ends
  after 15 seconds. Projects take turns. A receiver that does not answer holds up
  the messages of its own project; when several projects have such receivers,
  another project's message can wait for one attempt to end.
- The pending queue is capped at 10,000 jobs. Deployments and test messages use at
  most 9,000 of them, 2,500 per project. The rest is for security notifications,
  and a project can hold 250 of those above its share. Without room, the deployment records a notification_skipped event instead
  of blocking its rollout. A project that already holds more when you update keeps
  its jobs and gets new ones once it is below its share.
- Alarm and notification emails use two connections of their own, so they do not
  hold up invitations, address verification and password resets.
- Recent history shows the latest 25 results for the application. Results are
  retained for 30 days; removed destinations also remove their delivery history.
- Changing destination settings skips pending jobs for its old revision. Disabling
  or deleting a destination stops future attempts, but an in-flight send may finish.
- Test messages are limited to one per destination per minute.

Webhook requests only use public HTTPS addresses on port 443. Every connection
resolves and validates addresses before dialing them directly. Private, local,
link-local, cloud metadata and reserved addresses are rejected, environment proxies are not used,
and redirects are not followed. Internal-only webhook receivers are not supported.

Delivery history contains status, attempts and a sanitized failure explanation.
Provider response bodies, webhook URLs, secrets, application configuration,
environment variables and workload logs are not included.

## Generic webhook protocol

Receivers get a JSON POST with Content-Type: application/json and these headers:

- X-Hakopod-Event-ID: stable delivery event ID.
- X-Hakopod-Timestamp: signing time as Unix seconds.
- X-Hakopod-Signature: sha256= followed by the hexadecimal HMAC-SHA256.

Compute the HMAC with your secret over the timestamp string, a literal dot, and
the **exact raw request body**. Compare signatures in constant time, enforce a
short timestamp tolerance (for example five minutes), and deduplicate event IDs.
Do not reserialize the JSON before verifying.

Example payload (fixture values):

```json
{
  "schema_version": 1,
  "event_id": "deployment-id-destination-id",
  "deployment_id": "deployment-id",
  "application_id": "application-id",
  "application_name": "example",
  "project": "demo",
  "environment": "production",
  "revision": 12,
  "status": "succeeded",
  "recovery_state": "",
  "occurred_at": "2026-09-19T00:00:00Z",
  "dashboard_url": "https://hakopod.example/applications/application-id?tab=deployments"
}
```

Test messages have status=test and no deployment_id. The dashboard URL is present
only when the installation's public URL is configured.

## API

- GET /api/v1/applications/{id}/notifications: destinations, history and availability.
- POST /api/v1/applications/{id}/notifications: create with expected_revision=0.
- PUT /api/v1/applications/{id}/notifications/{target}: update using its revision.
- DELETE the target route with expected_revision to remove it.
- POST the target route plus /test with expected_revision to queue a test.

Use the OpenAPI NotificationInput schema for request bodies. These application
settings are exposed through the normal authenticated dashboard transport; the
limited external CI proxy does not expose notification administration.

## Verification

Automated tests use disposable PostgreSQL, a local SMTP fixture and isolated HTTP
receiver mocks. They verify lifecycle enqueueing, duplicate suppression,
authorization, encrypted/redacted settings, provider payloads, webhook HMAC,
retry outcomes, revision changes and destination removal. No real Slack, Discord,
webhook account or external mailbox was contacted during development.
