# Hugging Face models: interface review

An independent reviewer who did not write this feature checked these screens on
1 January 2027, at commit `455976bc`.

## Evidence

The reviewer used the real dashboard components with made-up data, in a
development server. No real cluster, account or token was involved. Sizes,
contrast and focus were measured in the browser.

## Coverage

| Screen | Sizes | Themes |
|---|---|---|
| Model lookup and version list | 1280x800, 390x844 | Light and dark |
| Deploy form and review | 390x844 | Dark |
| Model page: access denied, files changed | 390x844 | Dark |

The lookup was checked in these states: versions found, a version named in the
link, no version that fits, no GGUF files with conversions offered, a gated
model without a token, and a token refused, saved and removed.

## Result

- At 1280x800 the first version is visible without scrolling, except when the
  notice that no version fits is shown. At 390x844 it takes one short scroll.
- No page checked scrolls sideways. Deploy buttons are 44 pixels high at 390
  pixels wide.
- The lowest text contrast measured was 6.0:1 in light and 6.2:1 in dark.
- At 390 pixels in light, the lookup, the error link, the token field and the
  remove and keep buttons work from the keyboard, with a visible outline.
- When a token is refused, focus moves to the error and the typed value stays.
  After a token is saved, focus moves to the result. Removing a token asks for
  confirmation first.
- When no version fits the server, the page says so.

## Changes after the review

This section is by the implementer. Nobody else has reviewed these changes, and they
were not checked in a browser or with a screen reader.

- A saved token that this server cannot read now says to save it again or remove it.
  Before, the message suggested trying again, which did not help.
- After a token is saved with a lookup open, the notice that it was accepted is in a
  status area, so a screen reader can announce it.

## Open

- Focus was checked by hand. No automated test covers it.

## Limits

- The deploy form, review and model page were not checked at 1280 pixels or in
  the light theme.
- Some steps were started by a script instead of real key presses: looking up a
  conversion, moving from the deploy form to the review, and saving or removing
  a token without a lookup.
- No screen reader software was used.
- The dashboard was not checked against a running server, and no private or
  gated model was opened with a real token.
