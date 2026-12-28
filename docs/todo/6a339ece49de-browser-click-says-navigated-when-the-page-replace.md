---
id: 6a339ece49de
kind: bug
title: browser click says navigated when the page replaces its address with the same one
seq: 3195
status: todo
priority: p3
labels:
    - browser
created: 2026-12-27T20:02:20.624882Z
---

In live mode a click handler that calls `history.replaceState` with the
address the page already has is reported as `clicked: navigated`. The browser
sends the extension the same tab event for it as for a reload, and the
extension reports a reload to the same address as navigated on purpose. Over
CDP the same click is correctly `clicked: no-effect`.

Wanted: a reload still reads as navigated, and a page that only rewrites its
own address does not. Whether the page's document was replaced tells the two
apart. The click tests have the case as a page-only one; run it through the
extension too.
