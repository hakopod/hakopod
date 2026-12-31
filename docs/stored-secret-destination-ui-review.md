# Stored secret destination UI review

Reviewed commit:

A stored credential belongs to the server or account it was saved for. This record
covers the forms that ask for it again after the destination changed: mail server,
login provider, private access (VPN connector) and notification webhook.

## Independent review

The reviewer used headless Chrome with the real dashboard, API and PostgreSQL and
synthetic data. The mail server, login provider, private access (Tailscale) and
webhook forms were checked at 1440 and 390 px, in light and dark, with the keyboard.

- No horizontal scrolling and no page errors.
- After a changed destination the keep option is disabled and the form says why.
- Entered values stay after an error.
- The review step shows that the credential is replaced.

The reviewer found two problems, corrected afterwards:

1. At 390 px the error message covered the credential control in the private access,
   login provider and mail server forms.
2. "Clear stored credential" was offered where it is not accepted, and the help text
   and the review step of the private access form did not match.

## Check after the correction

The implementer, not the reviewer, checked the corrected forms the same way: headless
Chrome, real dashboard, API and PostgreSQL, synthetic data, 1440 and 390 px, light and
dark, keyboard. The mail server, login provider and private access forms (Tailscale,
IPsec and OpenVPN) were included. The webhook form did not change and was not repeated.

- A credential problem is shown below its control, and the control is described by it.
  No message covers the form. The focus moves to the control on each attempt, and the
  control is on screen and not covered.
- With "Replace credential" chosen, the problem is shown at the input and the entered
  value stays. This was checked with a mail password that is too long.
- Private access never offers to clear the key, because a connector always needs it.
- The login provider form offers it only while sign-in is off, and the mail server form
  only without a username or with delivery off. The help text says so.
- The review step says whether the credential is added, replaced, kept or cleared.
- No horizontal scrolling and no page errors. The only failed requests were the
  installation status, which has no cluster in this setup, and requests refused by the
  rate limit when the script loaded pages too quickly. Those steps were repeated.

## Not checked

The model plan review, touch and screen readers were not checked. No form was used with
a real mail server, identity provider or VPN server. The corrected forms have not had a
second independent review.
