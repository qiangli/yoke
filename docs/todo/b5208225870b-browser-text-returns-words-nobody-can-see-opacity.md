---
id: b5208225870b
kind: bug
title: browser text returns words nobody can see (opacity 0 and the like)
seq: 3192
status: todo
priority: p2
labels:
    - browser
created: 2026-12-27T20:02:06.435257Z
sprint: 978
sprint_id: 8e5afc09-2c46-5e7d-99af-d23d45ee454d
sprint_title: 'Browser fixes: bashy browser reports what really happened'
---

`browser text` and the text `extract` returns leave out what is not rendered,
but not what is rendered and cannot be seen: text with `opacity: 0`, in the
colour of its background, clipped to nothing or moved off the page, and a
frame that is transparent. A page can use that to say something to the agent
that the human beside it does not see.

Wanted: text a person could not see does not reach the agent as page text, or
is marked as hidden. Decide which, and how far to go: opacity (also from an
element around it, and on a frame) and clipping are plain to test; colours
are a guess. Text that only waits for a scroll, or that fades in, must stay.
Test on a local page with one of each, in both frames and shadow roots.
