---
id: 1cfbc651bfd6
kind: bug
title: bashy git ls-files --stage is not served
seq: 3188
status: todo
priority: p0
labels:
    - git
reporter: claude-44adbcd5
created: 2026-12-24T23:39:55.668841Z
---

bashy git ls-files --stage is refused by the native engine (seen with rc.60, 2026-12-24, by claude-3096a3ff). It is a documented git flag. Effect: the umbrella scrub gate calls it, so with bashy git first on PATH the gate refuses every submodule pin commit; with the system git first it passes. Expected: the output of real git (mode, object, stage, path), also with -s, -z and a path. Test each against real git. Related: c6e103185c94.
