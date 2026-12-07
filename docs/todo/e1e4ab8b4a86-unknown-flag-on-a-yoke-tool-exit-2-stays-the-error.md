---
id: e1e4ab8b4a86
kind: enhancement
title: 'Unknown flag on a yoke tool: exit 2 stays, the error names the nearest flag and the corrected command, and the wish is recorded'
seq: 3176
status: done
priority: p1
labels:
    - agents
created: 2026-12-07T06:42:11.240757Z
closed: 2026-12-07T06:45:54.787268Z
---

Owner decision 2026-12-06 (after discussing accept-any-flag): unknown flags stay a hard usage error (exit 2) so a mistyped --dry-run or --profile never runs something else, but the refusal must cost the agent one round trip at most. Scope: registered yoke tools and bashy's own cobra verbs; never the classic shell or the POSIX coreutils commands (their text and semantics do not change).

1. Error: names the nearest real flag and prints the corrected command in full, runnable as written; with no near flag it names the tool's --help.
2. Wish log: the tool itself appends the flag as written (names only, never values or operands), the tool and the time to $BASHY_HOME/wishes/flags.jsonl; the error says how often this flag was asked for on this host. Recurring wishes are read from the log, nothing is built on one sighting.
Not in scope: accepting unknown flags, a read-only exception for --flag=value (only if the log shows the need).
