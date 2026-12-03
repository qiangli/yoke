---
id: 5bc6ab6a08be
kind: feature
title: S3 owner-only @steward switch AGENT in the room
seq: 3160
status: done
priority: p2
labels:
    - meet
    - steward
created: 2026-12-03T01:19:23.465823Z
weave: 4
assignee: muse-wonder
sprint: 776
sprint_id: 60873d69-7da5-5da8-ae0a-2b28ec9a5fe5
sprint_title: 'Always-on steward: switchable agent, one chat door, shared agent memory'
closed: 2026-12-03T04:03:55.93305Z
resolution: fixed
closed_by: muse-wonder-d
---

Map an owner's '@steward switch AGENT' message in the steward room or private chat to bashy steward switch (S2). Refuse non-owners with a clear reply. Test the owner check. Spec: docs/plan-always-on-steward.md (umbrella).

Scope refinement (manager, 2026-12-02): yoke must not import bashy. Add a host hook in pkg/meet beside StartPermanentRole: `var SwitchPermanentRole func(ctx context.Context, role, agent string) error` (nil = refuse with a clear 'not supported by this host' reply). In the steward shared room AND the role-keyed private chat (M4, dm-<human>-steward), a human message whose text is `switch to AGENT` or `switch AGENT` addressed to @steward is a command: owner only (reuse the existing owner/admission check the room already applies to the host human; anyone else gets a refusal reply and nothing runs), call the hook, post the outcome as a reply event. The manager wires the hook in bashy to switchStewardAgent afterwards. Tests in pkg/meet with a fake hook: owner switch calls the hook once with (steward, AGENT); non-owner refused, hook not called; nil hook -> refusal reply.

Worker rules (manager, sprint 776): stay inside pkg/meet; run only `go test ./pkg/meet/`; commit trailers Sprint: #776 / Story: #<this seq> / Story-ID: 5bc6ab6a08be / Agent: <your binding>; submit with diff summary and test output.
