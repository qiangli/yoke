# Sprint 978: `bashy browser` reports what really happened

Written at the end of the sprint, 28 December 2026.

| Story | Result |
|---|---|
| f78d06e20d45 | Typing several paragraphs into a rich text field is judged by its lines. A second attempt is named in the answer, and text over `maxlength` is refused before anything is typed. |
| f7c2549815c6 | A click on a checkbox reports the change. |
| 15adb14a9582 | A full-page screenshot reaches the bottom of the page, or fails. |
| ac46e1b3892b | Page text no longer contains script source. |
| e5962ab40608 | `bashy browser scroll 500` means down 500. |

Each story has a test on a local page that fails without its fix.

Checks: `go test ./pkg/browser/...` with a test browser (396 passed, 3 skipped), `go test ./cmds/browser/...`, and a review by a reader who did not write the change.

Not covered: Edge, Windows, a visible browser window.

Moved to the backlog: b5208225870b, d634594b6abf, b843a7662b33, 6a339ece49de, 8c7dfc3b74c8.
