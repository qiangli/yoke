---
id: f7c2549815c6
kind: bug
title: 'browser click on a checkbox reports clicked: no-effect although the box toggles'
seq: 3117
status: done
priority: p2
labels:
    - browser
created: 2026-11-16T14:11:20.839961Z
assignee: pool-6xco5cnt72iyfaix
sprint: 978
sprint_id: 8e5afc09-2c46-5e7d-99af-d23d45ee454d
sprint_title: 'Browser fixes: bashy browser reports what really happened'
closed: 2026-12-28T11:49:03.674703Z
closed_by: pool-6xco5cnt72iyfaix
submitted_by: pool-6xco5cnt72iyfaix
submitted: 2026-12-27T21:49:08.165919Z
---

Seen 2026-11-16 (S529.1 screenshot run, live mode, extension 0.11.1): bashy browser click '#terms' on <input type=checkbox> printed 'clicked: no-effect' while document.querySelector('#terms').checked was true afterwards. The effect classifier likely ignores property-only state changes (checked/value) that mutate no attribute. Root cause not yet identified; reproduce in probe/solo too before fixing.

Also 2026-11-16: click on a Partner Center SPA nav link (client-side route change to Programs) reported clicked: no-effect while the page navigated. Same classifier gap: route/property changes without a reload or attribute mutation.
