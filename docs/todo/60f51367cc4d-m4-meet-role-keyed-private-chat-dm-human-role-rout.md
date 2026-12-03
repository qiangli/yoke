---
id: 60f51367cc4d
kind: feature
title: 'M4 meet: role-keyed private chat dm-<human>-<role> routed to the role holder'
seq: 3163
status: done
priority: p1
labels:
    - memory
    - meet
created: 2026-12-03T02:20:33.083304Z
weave: 3
assignee: codex-gpt6.2-sol
sprint: 776
sprint_id: 60873d69-7da5-5da8-ae0a-2b28ec9a5fe5
sprint_title: 'Always-on steward: switchable agent, one chat door, shared agent memory'
closed: 2026-12-03T03:53:31.596089Z
closed_by: claude-opus5.5
---

After M1 (merged, yoke dd9f8eb7). Manager: may run in parallel with M3; M3 later records handoffs in the index. A private chat addressed to a role (steward first) uses room dm-<human>-steward keyed by the role, not the concrete agent; each turn goes to the current role holder (live session via the existing relay, else the existing one-shot path) with agentmem.Brief(dm:<human>:steward) prepended; the room id is recorded in that key's index. Existing agent-keyed DMs unchanged. Then switch the tray constant to ?dm=steward (bashy examples/tray stewardQuery). Tests in pkg/meet: role DM name, routing to the holder after a holder change keeps one room, brief prepended. Design: docs/design-agent-shared-memory.md (umbrella, operator-approved 2026-12-02).

Worker rules (manager, sprint 776): stay inside the named package(s); run only the targeted package tests listed (no repo-wide builds/tests on this host; disk is tight); commit trailers Sprint: #776 / Story: #<this seq> / Story-ID: <id> / Agent: <your binding>; push your branch; submit with the diff summary and test output.
