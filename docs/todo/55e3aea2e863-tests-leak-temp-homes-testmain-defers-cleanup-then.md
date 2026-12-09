---
id: 55e3aea2e863
kind: bug
title: 'tests leak temp homes: TestMain defers cleanup then calls os.Exit (meet, supervise)'
seq: 3180
status: done
priority: p1
labels:
    - test
    - disk
    - follow-up-811
created: 2026-12-09T12:08:37.341992Z
closed: 2026-12-09T13:08:02.943723Z
---

Fixed in yoke dad51796 (merge of run #64): meet and supervise TestMain clean up before os.Exit; meet helper processes reuse the parent's home; pkg/testguard fails on the defer-then-os.Exit pattern. Verified: meet temp dirs before=100 after=100.
