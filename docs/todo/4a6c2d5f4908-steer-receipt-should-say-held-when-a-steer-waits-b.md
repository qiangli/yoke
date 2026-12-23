---
id: 4a6c2d5f4908
kind: task
title: Steer receipt should say held when a steer waits behind the person's typing
seq: 3184
status: todo
priority: p2
created: 2026-12-23T22:55:11.355535Z
---

Removed from Sprint 951 branch aec87b9b on review (claude-44adbcd5): the log-notice + SteerSession Held implementation cost a full 60s poll for every tool with a log (measured 60.06s for one steer, 5ms at ac800ad8) and could never fire for normal chat sessions, whose steers travel by the steer inbox and DialogGuard.Send — that path returns errHeldBeforeWrite, never ErrHeldTyping. A correct version needs a held signal on the steer transport itself (or the inbox receipt), not log scraping.
