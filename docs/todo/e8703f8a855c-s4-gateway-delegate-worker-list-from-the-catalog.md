---
id: e8703f8a855c
kind: bug
title: S4 gateway delegate worker list from the catalog
seq: 3161
status: todo
priority: p1
labels:
    - gateway
created: 2026-12-03T01:19:23.765934Z
sprint: 776
sprint_id: 60873d69-7da5-5da8-ae0a-2b28ec9a5fe5
sprint_title: 'Always-on steward: switchable agent, one chat door, shared agent memory'
---

pkg/weave/gateway_directive.go hard-codes claude/codex/agy/muse for the delegate directive, so zcode and ycode are refused. Resolve allowed workers from the fleet catalog + rosters/weave.yaml; keep fleet.ProbeWorker. Root cause: closed list predates zcode/ycode tools. Test: zcode accepted when signed in, refused with a clear error when not. Spec: docs/plan-always-on-steward.md (umbrella).
