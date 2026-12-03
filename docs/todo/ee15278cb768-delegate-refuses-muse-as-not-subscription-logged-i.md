---
id: ee15278cb768
kind: bug
title: delegate refuses muse as not subscription-logged-in while weave fleet --probe reports it USABLE
seq: 3164
status: todo
priority: p2
labels:
    - delegate
    - muse
created: 2026-12-03T03:44:09.124715Z
---

Seen 2026-12-02 19:43 PST on the dev box: 'bashy weave fleet --fleet muse-wonder --probe' -> USABLE (smoke token confirmed); minutes later 'bashy delegate muse-wonder --cwd <weave workspace> ...' -> 'delegate: muse is not logged in with a subscription; log in with the vendor CLI (no metered fallback)'. The two paths judge the same binding differently (delegate_account.go vs fleet.ProbeWorker). Expected: one auth verdict per binding. Root cause not yet investigated.
