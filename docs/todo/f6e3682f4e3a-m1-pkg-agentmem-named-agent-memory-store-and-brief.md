---
id: f6e3682f4e3a
kind: feature
title: 'M1 pkg/agentmem: named-agent memory store and Brief assembler'
seq: 3162
status: done
priority: p1
labels:
    - memory
created: 2026-12-03T02:20:32.757087Z
weave: 1
assignee: codex-gpt6.2-sol
sprint: 776
sprint_id: 60873d69-7da5-5da8-ae0a-2b28ec9a5fe5
sprint_title: 'Always-on steward: switchable agent, one chat door, shared agent memory'
closed: 2026-12-03T02:28:18.748053Z
resolution: fixed
closed_by: codex-gpt6.2-sol-a
---

New package yoke/pkg/agentmem (stdlib only; must NOT import pkg/meet, pkg/weave or pkg/sprint - those will import it).
- Key: ParseKey(s) for role:<address> (e.g. role:steward, role:conductor:776), agent:<fleet-name>, dm:<human>:<role>; Key.String(); Key.Slug() filesystem-safe and collision-free.
- DefaultDir(): $BASHY_AGENT_MEMORY_DIR, else <bashy home>/agents (reuse the existing bashy home helper the other yoke stores use; ~/.bashy by default). Dirs 0700, files 0600.
- Open(dir, key) (*Store, error). Notes() string; AppendNote(text, author) appends a dated entry; ReplaceNotes(text); cap 16 KiB: AppendNote past the cap returns ErrNotesFull (never truncates).
- index.json: Index{Rooms []string; LatestHandoff string; SprintUUID string; UpdatedAt time.Time}; LoadIndex/SaveIndex with atomic write (temp+rename).
- Sources interface {HandoffBrief(id) (continuity, next string, err); SprintContinuity(uuid) (string, error); RoomTail(roomID string, turns, maxBytes int) (string, error)}; a nil source or a missing pointer is skipped, not an error. Provide HandoffSource backed by yoke/pkg/handoff (Load from handoff.DefaultDir).
- Brief(store, src) (string, error): deterministic Markdown sections in order Notes, Latest handoff (continuity + next action), Sprint continuity, Recent conversation (last 20 turns, <=8 KiB); whole brief <=24 KiB (trim oldest conversation first, then sprint, never notes silently - mark '[trimmed]').
- dm: keys are only ever read through their own Store; Brief never merges another key.
Tests (go test ./pkg/agentmem/): key parse/slug table incl. bad keys, perms 0700/0600, note cap -> ErrNotesFull, index round-trip, Brief ordering + caps + skipping missing sources with a fake Sources. Design: docs/design-agent-shared-memory.md (umbrella, operator-approved 2026-12-02).

Worker rules (manager, sprint 776): stay inside the named package(s); run only the targeted package tests listed (no repo-wide builds/tests on this host; disk is tight); commit trailers Sprint: #776 / Story: #<this seq> / Story-ID: <id> / Agent: <your binding>; push your branch; submit with the diff summary and test output.
