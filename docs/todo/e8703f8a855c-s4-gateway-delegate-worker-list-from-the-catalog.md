---
id: e8703f8a855c
kind: bug
title: S4 gateway delegate worker list from the catalog
seq: 3161
status: done
priority: p1
labels:
    - gateway
created: 2026-12-03T01:19:23.765934Z
weave: 2
assignee: muse-wonder
sprint: 776
sprint_id: 60873d69-7da5-5da8-ae0a-2b28ec9a5fe5
sprint_title: 'Always-on steward: switchable agent, one chat door, shared agent memory'
closed: 2026-12-03T02:25:50.141612Z
resolution: fixed
closed_by: muse-wonder-b
---

pkg/weave/gateway_directive.go hard-codes claude/codex/agy/muse for the delegate directive, so zcode and ycode are refused. Resolve allowed workers from the fleet catalog + rosters/weave.yaml; keep fleet.ProbeWorker. Root cause: closed list predates zcode/ycode tools. Test: zcode accepted when signed in, refused with a clear error when not. Spec: docs/plan-always-on-steward.md (umbrella).

Tests: go test ./pkg/weave/ -run Gateway (and ./pkg/fleet/ if touched).

Worker rules (manager, sprint 776): stay inside the named package(s); run only the targeted package tests listed (no repo-wide builds/tests on this host; disk is tight); commit trailers Sprint: #776 / Story: #<this seq> / Story-ID: <id> / Agent: <your binding>; push your branch; submit with the diff summary and test output.
