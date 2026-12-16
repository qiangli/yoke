---
id: ba123cf5fe0d
kind: bug
title: 'weave start --resume spins minutes before launching: the resume prompt reloads the weave queue once per board post'
seq: 3182
status: todo
priority: p1
created: 2026-12-15T20:26:43.644924Z
---

Seen 2026-12-15 (S895, bashy run 9 resume): weave start --resume used 4+ CPU-minutes with no agent spawned and an empty log. Stack sample: runWeaveStart -> weaveResumePrompt -> bus.Post.directed -> audienceSnapshot.addressedToRole -> bus.AddressedToRole -> RegisterHostRoles.func1 -> weave.conductorRoles -> loadWeaveQueue, i.e. one full queue load per post. Fix: snapshot conductorRoles once per prompt build (or cache by queue mtime).
