---
id: 1f623f889294
kind: bug
title: Private steward chat with no steward running returns an error instead of starting one or saying how
seq: 3165
status: done
priority: p1
labels:
    - meet
    - steward
created: 2026-12-03T04:12:16.970352Z
weave: 5
assignee: muse-wonder
sprint: 776
sprint_id: 60873d69-7da5-5da8-ae0a-2b28ec9a5fe5
sprint_title: 'Always-on steward: switchable agent, one chat door, shared agent memory'
closed: 2026-12-03T04:18:15.4814Z
resolution: fixed
closed_by: muse-wonder-e
---

Found in the sprint 776 gate-host smoke (bashy df588054, isolated HOME): POST /api/dms/steward/messages {text:'hello steward'} with no steward running -> {"error":"meet: no agent currently holds the steward role"}. The shared steward room lazily starts the role via StartPermanentRole; the role-keyed private chat (M4) does not, so the tray's Chat with steward is a dead end until someone runs bashy steward start. Fix: when no holder, call StartPermanentRole for the steward role (same policy as the shared room) and queue the message for the new holder; if no host hook or start fails, reply in the chat with the exact remedy (bashy steward start, or enable the steward service unit). Test in pkg/meet with fake hooks.
