# Git access UI review

Independent UI review approved on 2027-01-01 for the Git access settings, stopped
builds and the notice on the application page. It followed the
[dashboard checklist](ui-ux-checklist.md).

## Evidence

- Source: the change for v0.1.0-alpha.106 before its release, production build of the
  dashboard.
- The released entrypoint `installer/serve.mjs` ran in front of the real API and a
  PostgreSQL 17 database, all on one computer. The data was made for the review.
- Only the failed removals (500 and 404) were simulated, in the browser.
- No Git provider, cluster or live installation was connected.

## Coverage

| Screen | Person | Checked |
| --- | --- | --- |
| Stopped build, with and without an ignored push | Developer | Light and dark, 1440 and 390 px |
| Stopped build | Administrator | Light at 1440 and 390 px, dark at 1440 px |
| Build list | Developer | Light at 390 px, dark at 1440 and 390 px |
| Application page with the notice | Developer | Light and dark, 1440 and 390 px |
| Application page with the notice | Administrator | Light at 1440 and 390 px, dark at 1440 px |
| Git providers: allowed repositories, builds to review | Administrator | Light at 1440 and 390 px, dark at 1440 px |
| Remove dialog: cancel, failure, already removed, success | Administrator | Light at 390 px |
| Review generated workflow | Administrator | Opened and closed at 1440 px, not committed |

## Checklist result

- [x] No horizontal overflow, also with a very long repository name. Notices start
  at the 24 px desktop and 16 px mobile inset.
- [x] A stopped build says what happened, when and why, that the running application
  is not affected, and who must act. Developers are told to ask an administrator;
  administrators are told to review and install the workflow.
- [x] The build list shows "Stopped, needs approval", "Pushes do not build" and the
  last ignored push. The state never depends on colour alone.
- [x] Text contrast in notices is 5.3:1 in light and 9.1:1 in dark. The "Stopped"
  label has 4.7:1 and 10.3:1.
- [x] Buttons in the checked content are 44 px high at 390 px.
- [x] Tab reaches the controls in reading order with a visible 2 px outline. Enter
  opens a build from the review list.
- [x] The remove dialog starts on Cancel, explains what keeps working, closes with
  Escape and returns focus to its button. Its actions are off while it works.
- [x] After a failed removal the dialog closes, an error is announced, the
  repository stays in the list and focus returns to its button. A repository that
  someone else removed first gives no error.

## Limits

- The application page shows no notice for a build outside the newest 100 of its
  environment, or when builds cannot be loaded. "Builds to review" lists up to 200 builds, stopped builds first.
- Not checked: the remove dialog in dark or at desktop width, the administrator
  screens in dark at 390 px, allowing a repository, and committing a workflow.

## Corrected after the review

A second independent review on 1 January 2027 confirmed these corrections.

- At 390 px, rows without an icon in "Builds to review" no longer indent their second line
  and button.
- After a removal, keyboard focus moves to the heading "Allowed repositories".
- The application page also shows the notice for a build that has never deployed.
