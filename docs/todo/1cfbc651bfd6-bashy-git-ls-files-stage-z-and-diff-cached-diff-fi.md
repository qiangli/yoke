---
id: 1cfbc651bfd6
kind: bug
title: bashy git ls-files --stage -z and diff --cached --diff-filter are not served
seq: 3188
status: done
priority: p0
labels:
    - git
reporter: claude-44adbcd5
created: 2026-12-24T23:39:55.668841Z
closed: 2026-12-25T00:11:59.942025Z
---

Two documented forms are refused by the native engine (rc.60, 2026-12-24, reproduced):

- `git ls-files --stage -z -- PATH` (also `-s -z`): "not supported by the pure-Go implementation". `--stage` without `-z` works, and so does `-z` alone.
- `git diff --cached --name-only -z --diff-filter=ACMR`: needs host git; which of the flags is refused is not isolated yet.

Effect: the umbrella `script/scrub-gate.sh` uses both, so with bashy git first on PATH it refuses the commit (it fails closed, correctly). With the system git first it passes.

Expected: the output of real git, byte for byte. One test per flag and per combination against real git. Related: c6e103185c94.
