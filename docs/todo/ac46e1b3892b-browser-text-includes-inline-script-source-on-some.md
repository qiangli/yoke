---
id: ac46e1b3892b
kind: bug
title: browser text includes inline <script> source on some pages (Partner Center)
seq: 3125
status: done
priority: p2
labels:
    - browser
created: 2026-11-16T22:02:57.153163Z
assignee: pool-6xco5cnt72iyfaix
sprint: 978
sprint_id: 8e5afc09-2c46-5e7d-99af-d23d45ee454d
sprint_title: 'Browser fixes: bashy browser reports what really happened'
closed: 2026-12-28T11:49:04.235541Z
closed_by: pool-6xco5cnt72iyfaix
submitted_by: pool-6xco5cnt72iyfaix
submitted: 2026-12-27T21:49:09.401506Z
---

Seen 2026-11-16 in live mode (Edge 0.11.6) on partner.microsoft.com/dashboard/home: 'bashy browser text' returned the page's inline script source (obfuscated td_* JS) among the visible text. Visible-text extraction should skip script/style/noscript content. Root cause not yet identified (frame walk vs. textContent of a hidden node?).
