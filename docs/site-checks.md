# Site checks and status pages

Hakopod's readiness alarms only see your cluster. A site can be down for its
visitors while every pod is ready: the DNS record changed, the certificate
expired, the proxy sends the wrong page. A site check asks the question a visitor
asks. It requests an address from the Hakopod server and raises an
[alarm](alarms.md) when the answer is wrong.

A check can also wait for a job. Backups, imports and reports usually fail in
silence. The job calls a secret address when it finishes, and Hakopod raises an
alarm when the call does not come.

## Add a site

Open Checks in the dashboard, or use the CLI:

```sh
hakopod checks add shop --url https://shop.example.com/health --interval 5m
```

- **Address**: `http` or `https`, without a user name, password or `#` part.
- **Expected status**: any answer from 200 to 399 works unless you name one exact
  code. Redirects are not followed, so a 301 is an answer like any other. Check
  the final address if you want to know that the page behind it works.
- **Interval**: from one minute to one hour. A failing site is looked at every
  minute.
- **Failures before an alarm**: from 1 to 10 in a row, 3 by default. The outage
  starts at the first of them. One good look ends it.

Each look is a single `GET` on a new connection with the user agent
`Hakopod-Site-Check/1`. DNS, connection, TLS and the first part of the answer
have 10 seconds together. Certificates are verified. Page content is not stored
or shown. When a look fails, the check says why in plain words, for example "The
site answered with status 502." or, if you named an exact code, "The site answered
with status 502 instead of 204."

Changing the address starts the check again from pending. Pausing a check ends an
open outage and resolves its alarms.

## What uptime means

For a site, uptime is the share of the watched time in which it worked. The time
between two looks counts as what the first of them found, also when a failure did
not last long enough for an alarm. Pausing a check or changing its address or
interval counts the time so far first, with the old settings. If the monitor was off, only the first two
intervals of the gap count and the rest counts as neither up nor down. The figure
is as fine as the interval: with one look an hour, an outage of a few minutes can
stay unseen, and a longer one is counted from the look that first saw it.

For a job, uptime is the share of expected calls that arrived and reported
success. Both figures are rounded down, so a check with a failure never shows 100.

## Add a job

```sh
hakopod checks add backup --every 1d --grace 2h
```

Hakopod prints an address once and keeps only a hash of it. Call it with `POST`
after a successful run:

```sh
your-command && curl -fsS --retry 5 --retry-connrefused -X POST "https://hakopod.example.com/api/v1/webhooks/check-ins/TOKEN"
```

The retries carry the call over a short network problem or a restart of Hakopod.

Add `/fail` to the address to report a failure at once. The request body is
ignored and the answer is empty with status 204.

Nothing is expected before the first call. After a call, the next one is due
within the period plus the grace time. A missing call marks the job as down with
one alarm, and the next successful call ends it. Every further missed period
counts as another failure in the uptime figure without a second alarm.

A job that you pause and resume is due again within one full period plus the grace
time from that moment, if it has ever called. One that never called stays open
until its first call.

Anyone with the address can call it, so treat it like a password. If it leaks,
replace it on the check's page; the old one stops at once. The address works from
any network, also when the installation admits only
[listed networks](management-network-access.md).

If Hakopod itself was off for more than two minutes, jobs that became due in that
time get it back before they count as late, up to one full period plus the grace
time from the restart.

## How alarms reach you

A failed check opens an alarm in the inbox. Email and Slack follow the
[alarm settings](alarms.md) of the project and environment, and email is off until
someone turns it on. The hold time does not apply, because a check counts its own
failures. A second alarm warns when the certificate a site serves has less than 14
days left, or less than a third of its lifetime if that is shorter.

## Status pages

A status page shows chosen checks to people without an account, at
`/status/your-name` on the dashboard address. It has a title, a message, a label
for each check, the uptime of the last 90 days and the times of recent outages. It
never shows addresses, error texts or the names you use inside Hakopod.

Words that could look official, such as `login`, `support` or `hakopod`, cannot be
used as the address of a page.

A page is private until you publish it. A check that is paused, new or not looked
at recently shows as unknown, never as working. If the installation admits only
listed networks, visitors from other networks cannot open the page; the settings
page says so.

Other sites cannot show a status page in a frame. Link to it instead.

## Limits

- 50 checks and 10 status pages in each environment, 20 checks on a page.
- History is kept per day and per outage, both for 90 days.
- At most 16 looks run at the same time in each API process, and at most 4 for one
  project across all of them. A free place goes first to the project with the
  fewest looks in progress. API replicas share the work through the database. An
  edit frees its check's place at once, so for a few seconds a project can have
  slightly more. A project with about a hundred or more sites that all time out is
  looked at so slowly that some of them show as stale.
- A visitor can see a status page up to 10 seconds late. A change of the page shows
  at once on the API process that took it, and within 10 seconds on the others,
  also when you unpublish it.
- Each job may call about 3 times a second, with room for a burst of 60. The same
  limit applies to each visitor for status pages that are not in memory and for
  made-up check-in addresses. A visitor is one IPv4 address or one IPv6 /64
  network. Behind a proxy, Hakopod sees visitors apart only if the
  [access policy](management-network-access.md) names that proxy as trusted.
- One person can test one address at a time.
- Reading needs `deployments:read`, changing needs `deployments:write`.
- Only public addresses can be checked. On a self-hosted installation the
  operator can allow private networks with
  `HAKOPOD_CHECK_PRIVATE_CIDRS=10.20.0.0/16,192.168.1.0/24`. Every address a name
  resolves to must be allowed. Loopback, link-local, site-local and cloud
  metadata addresses are always refused. Hakopod Cloud checks only ports 80 and 443.

## What this cannot tell you

The looks run from the Hakopod server. If that whole machine or its network is
off, nobody is told, and the status page is off with it. A site on the same server
goes down at the same moment as the monitor that should report it. To cover this,
let a second Hakopod installation in another place, or an outside monitoring
service, check this one.

A server may also reach its own public address differently from visitors. Some
networks route it inside, past the firewall or the CDN, and some do not route it
at all. A check of a site on the same server can therefore work while visitors see
an error, or fail while they see the page.

After a pause of the monitor a site shows as stale until the next look, because
its last state is no longer known.
