---
id: e2d96edcd941
kind: bug
title: pkg/browser/live failed once on Linux with no top-level FAIL line; not reproduced
seq: 3174
status: todo
priority: p3
labels:
    - test
created: 2026-12-07T05:51:18.793584Z
---

2026-12-06, test host (Linux, Chrome for Testing), yoke 55c125e9: 'go test ./pkg/browser/live/ ./cmds/browser/ -count=1 -v' ended 'FAIL pkg/browser/live 73s' with 193 top-level PASS, the usual two SKIPs and no line starting '--- FAIL' (so a subtest, or a failure outside a test). The log was deleted by the same cleanup command before it was read. Three reruns at the same commit (one alone, two with both packages) passed, 127 PASS. Root cause not identified; classification open. Next sighting: keep the log and search it for indented '--- FAIL' and 'panic'.
