---
id: 2a5e66a25865
kind: bug
title: Private steward chat routes to the seat claimer, not the agent serving the role
seq: 3167
status: done
priority: p1
labels:
    - steward
    - meet
created: 2026-12-03T07:42:04.641946Z
assignee: claude-opus5.5
sprint: 776
sprint_id: 60873d69-7da5-5da8-ae0a-2b28ec9a5fe5
sprint_title: 'Always-on steward: switchable agent, one chat door, shared agent memory'
closed: 2026-12-03T07:47:46.888911Z
closed_by: claude-opus5.5
---

Found in the sprint 776 real-agent test. After the operator's seat claim and steward start --agent codex, the shared steward room's role_holders listed codex-85af6304, but the private chat (dm-<human>-steward) resolved the holder from the board seat (bus.RoleHolderFor), which names whoever CLAIMED the seat, here the claiming session claude-c4dc2cf2. The turn failed: agent CLI "claude-c4dc2cf2" not found. Root cause (product defect): roleDMTurnTarget preferred the seat claimer over the room's role holder; they differ whenever someone other than the backing agent claims the seat, which is the normal attended start. Fix: route to the permanent room's role holder first, fall back to the seat holder. Regression test TestRoleDMRoutesToRoomHolderNotSeatClaimer fails without the fix.
