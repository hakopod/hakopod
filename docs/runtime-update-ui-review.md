# Runtime update note UI review

## Independent review

Runtime update note on the installation page, checked in a real browser against a live
test host with the older helper, at 1280 px and 390 px, light and dark. The note appears
only while the older runtime is installed. There is no horizontal overflow and the command
wraps at spaces. Tab from "Refresh status" reaches the link, with a visible 2 px outline in
both themes.

## Change after the review, by the implementer

The reviewer asked for a visible underline on the "installer script" link. It now uses
`underline! underline-offset-2`, like the other links inside text. The implementer ran the
type check and the production build, but did not look at the change in a browser, and it
has not been reviewed again.
