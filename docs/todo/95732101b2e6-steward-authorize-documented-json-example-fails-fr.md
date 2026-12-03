---
id: 95732101b2e6
kind: bug
title: 'steward authorize: documented --json example fails (front door rejects --json)'
seq: 3166
status: done
priority: p2
labels:
    - steward
created: 2026-12-03T07:32:09.55729Z
closed: 2026-12-03T15:14:31.148075Z
---

The steward help (pkg/steward/cli.go lines 128 and 381) shows: grant=$(bashy steward authorize --action claim ... --json | jq -r .id). Running it fails with: bashy: --json unsupported for steward authorize. authorize's RunE honours o.asJSON, but the bashy front door refuses --json for this verb. The operator hit this in the sprint 776 real-agent test. Fix: either wire --json through for authorize/claim, or change the example to parse 'authorization <id> minted'. Add a test that runs the documented example.
