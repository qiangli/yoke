---
id: d634594b6abf
kind: bug
title: 'browser screenshot --full-page: a sticky header hides rows at every seam'
seq: 3193
status: todo
priority: p2
labels:
    - browser
created: 2026-12-27T20:02:18.38537Z
sprint: 978
sprint_id: 8e5afc09-2c46-5e7d-99af-d23d45ee454d
sprint_title: 'Browser fixes: bashy browser reports what really happened'
---

A stitched capture hides `position: fixed` elements while it tiles, but not
`position: sticky` ones. A sticky header of a scroll area stays at the top of
each tile and covers the rows under it: with a 50 px header, 50 px of rows are
missing at every seam, the header shows up in the middle of the picture, and
the capture reports success.

Wanted: every row is in the picture once and the header only where it belongs;
or the capture fails. Taking tiles that overlap by the height of what sticks
is one way, and works for a sticky footer too. Applies to the page and to
inner scroll areas, in the extension and in the CDP stitcher alike. The shared
fake pages of the full-page tests take a new case.
