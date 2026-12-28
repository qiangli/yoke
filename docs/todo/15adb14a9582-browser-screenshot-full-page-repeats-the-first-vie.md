---
id: 15adb14a9582
kind: bug
title: browser screenshot --full-page repeats the first viewport instead of stitching down (Partner Center enroll form)
seq: 3126
status: done
priority: p2
labels:
    - browser
created: 2026-11-16T22:02:57.242411Z
assignee: pool-6xco5cnt72iyfaix
sprint: 978
sprint_id: 8e5afc09-2c46-5e7d-99af-d23d45ee454d
sprint_title: 'Browser fixes: bashy browser reports what really happened'
closed: 2026-12-28T11:49:03.954613Z
closed_by: pool-6xco5cnt72iyfaix
submitted_by: pool-6xco5cnt72iyfaix
submitted: 2026-12-27T21:49:08.933499Z
---

Seen 2026-11-16 in live mode (Edge 0.11.6) on partner.microsoft.com/.../enrollnow/msedgeaddons: the stitched capture repeated the top viewport twice and never reached the lower form (the page likely scrolls an inner container, not the document). Reported success, so the gap was silent. Root cause not yet identified.
