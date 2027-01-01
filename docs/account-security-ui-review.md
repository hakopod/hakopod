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
