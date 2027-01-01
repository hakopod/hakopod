# Security policy

## Report a vulnerability

Report it privately through GitHub:
[open a private report](https://github.com/hakopod/hakopod/security/advisories/new).
Do not put exploitable details, credentials or production logs in a public issue, discussion
or pull request.

Please include:

- the Hakopod version or commit, and how it was installed
- the steps that reproduce the problem, as few as possible
- what an attacker needs before they start, and what they gain
- whether real secrets or customer data were exposed

Test only on installations that you own or may test. If a credential may have leaked, rotate
it first and keep the audit records.

We publish confirmed problems as a GitHub security advisory together with the fixed release.
We do not promise a response time.

## Supported versions

Hakopod is in alpha. Only the newest release gets security fixes, so update before you report
a problem. Older releases are not patched.

## What Hakopod protects, and what it does not

[The threat model](docs/threat-model.md) describes the boundaries between people, projects,
applications and servers, and the gaps that remain. Hakopod has not had an audit by an
outside firm.

Dependencies are pinned and change through review. We run the Go vulnerability scanner and a
package audit when we prepare a release. Passing these checks does not prove that there are
no vulnerabilities.
