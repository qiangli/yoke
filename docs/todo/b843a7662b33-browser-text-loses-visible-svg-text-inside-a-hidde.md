---
id: b843a7662b33
kind: bug
title: browser text loses visible SVG text inside a hidden group
seq: 3194
status: todo
priority: p3
labels:
    - browser
created: 2026-12-27T20:02:19.594322Z
sprint: 978
sprint_id: 8e5afc09-2c46-5e7d-99af-d23d45ee454d
sprint_title: 'Browser fixes: bashy browser reports what really happened'
---

`browser text` skips an SVG element that is `visibility: hidden` together with
everything in it. Visibility can be turned back on by a child: a `<text>` with
`visibility: visible` in a hidden `<g>` is drawn, and is missing from the
answer.

Wanted: a child that is drawn is read, and `display: none` still hides all of
its subtree. Test on a local page with both, next to the case that a hidden
group without such a child stays out.
