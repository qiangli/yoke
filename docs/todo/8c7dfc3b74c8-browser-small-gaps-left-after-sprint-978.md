---
id: 8c7dfc3b74c8
kind: bug
title: 'Browser: small gaps left after Sprint 978'
seq: 3196
status: todo
priority: p3
created: 2026-12-28T11:48:52.039508Z
---

From the closing review. (1) No test for maxlength with line breaks or characters outside the basic plane, for a field replaced while typing, and for guard_fill. (2) A click on an element with role=checkbox may report no-effect although it toggled. (3) A scroll of an element with nothing to scroll moves the window and does not say so. (4) Text rendered twice more than a second after a second attempt is reported as typed on a second attempt, with a warning, not as an error.
