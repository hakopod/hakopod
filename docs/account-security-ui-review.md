# Account security UI review

## Independent review

Reviewed on 1 January 2027 in a local browser against a live API with a software passkey and an artificial DNS zone. Dark at 1280 px: first passkey from the keyboard. Recovery codes stay until closed, Escape closes the dialog, and focus returns to Add passkey. People shows 'Address not confirmed' for accounts without recorded proof. 390 px, no sideways scrolling: account security, People, sign-in reset, CLI approval and DNS results in dark; People, required MFA setup, DNS review and DNS results in light. A wrong code says that it is wrong or already used. After verification, focus moves to the confirmation. After a reset, a message appears and focus returns to the row's button. With required MFA, recovery codes stay until 'I saved my codes'; focus then moves to the main content. 'Address not confirmed' has a contrast of 5.6 in light and 11.1 in dark. Not covered: the sign-in code step, light at 1280 px, a full tab-order pass and screen readers.

## Changes made after that review

This section is by the implementer. Nobody else has reviewed these changes.

- A refusal for a missing second factor now has a button that opens Account
  security in a new tab, so values in the open form stay. People, keys, node
  enrollment, backups, mail delivery, CLI approval, host access and the other
  screens with this refusal keep the error code that the button needs.
- The message of that refusal is shorter. At 390 px it no longer scrolls inside
  its box in the People dialog.
- A pressed button loses the focus while its request runs. It now gets the focus
  back when the request fails. This covers Verify code, the sign-in form, the
  security dialogs, People, teams, keys, nodes, backups and CLI approval.
- Custom domains moves the focus to the heading of the section that appears:
  after opening the DNS review, after Create DNS records, and after Dismiss
  results.
- A hostname whose records were not all created now says: "These are the records
  this hostname needs. One of them may already have been written."
- Long labels in review dialogs wrap below 480 px. 'Make … an administrator' was
  cut off.

The implementer checked People, node enrollment, a backup of the management
database, a wrong code and the DNS results in light and dark at 1280 px and in
light at 390 px, with the keyboard for the buttons named above. None of them
scrolled sideways. The test stand had no cluster, so the list of node enrollments
was a stub there; the refusal came from the API. The other screens with the same
button were type checked but not opened. Not covered: a full tab-order pass,
screen readers and dark at 390 px.

## Second independent review

Reviewed on 1 January 2027 against a live API with a software passkey. A session with only the password was refused in five places: People (dark, 1280 px, keyboard), node enrollment (light, 390 px), rotation of an installation key and a management backup (dark, 390 px), and a Git connection (light, 1280 px). Each refusal showed "Open Account security" and kept the form or review open. None scrolled sideways.

For People and the Git connection, the whole path was completed: refused, verified in the new tab, returned, submitted again and saved. Node enrollment passed the proof on the second attempt, but the test cluster could not create the token. Key rotation and the backup were not submitted again.

After verification, focus moves to the confirmation. After a refusal, it returns to the pressed button, except on the Git connection form, where it is lost. In small dialogs the message covers part of the content until it is dismissed; at 390 px it covers the minutes field.

Not covered: a full tab-order pass, screen readers, and the other forms that show this refusal.

## Changes made after the second review

This section is by the implementer. Nobody else has reviewed these changes.

- The pressed button gets the focus back after a refusal on the Git connection form
  and in the other settings with this refusal: Git access, network access, HAProxy,
  secret providers, mail delivery, sign-in providers, VPN, private destinations, the
  cloud account for CI jobs and upgrades. The repository source, import and build
  forms do the same.
- The import and build forms show the button that opens Account security.

These changes were type checked and not opened in a browser.

## Third independent review

Reviewed on 1 January 2027 on the production build, signed in as an administrator whose session had not proven its second factor. Opened: Git providers, editing a Git connection, Network access, VPN, Hakopod Edge, secret provider, email delivery, sign-in provider, private destinations, Actions VM capacity, repository source, import and build. All were opened in dark mode at 1280 px and in light mode at 390 px.

Saving was refused with a clear message and an "Open Account security" button on the Git, Network access, VPN, Edge, secret provider, email, private destination, source and build forms. The import form showed the same with a simulated answer. The focus returned to the pressed button, except in the build form from the second refusal on. In the private destination dialog, the keyboard reaches the "Open Account security" button. Private destinations opens without a bindings file.

Open points: Network access crashed until a policy had been saved (tested with a saved one), and Private destinations was slightly too wide at 390 px. The refusal was not confirmed for sign-in providers and Actions VM capacity. Not covered: light mode at 1280 px, and dark mode at 390 px except for the build review.

## Changes made after the third review

This section is by the implementer. Nobody else has reviewed these changes.

- Network access opens when no policy was saved yet.
- In the build form, the focus moves to the page heading only when the step changes, so
  it stays on the pressed button after every refusal.
- The buttons of Private destinations wrap on a narrow screen.

The implementer opened the three screens in Chrome in dark mode on the production build:
both settings pages at 1280 and 390 px, without sideways scrolling, and the build form at
1280 px with three simulated refusals in a row.
