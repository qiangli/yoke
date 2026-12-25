---
id: c4fcc949185f
kind: feature
title: git clone --shared, bundle create, and checkout -b in a shared clone are refused
seq: 3190
status: todo
priority: p2
labels:
    - git
reporter: claude-b8cad51d
created: 2026-12-25T00:30:14.768953Z
---

Seen 2026-12-24 with rc.60 by an agent building a red/green comparison; it went on with the system git. Reproduced in scratch repositories on current heads.

- `git clone -q --shared SRC DIR`, also `-s`: "unknown flag: --shared". The same holds for `--no-checkout` and `--reference REPO`. The engine (yoke `nativeClone`) already reads `--shared` and `--reference`; bashy's own clone command declares its flags one by one and refuses the rest before the engine sees them.
- `git bundle create -q FILE A..B REF`, and every other `bundle create`: not served by the native engine.
- `git checkout -q -b NAME START` in a clone that borrows its objects (`clone --shared`): refused, and an abbreviated START even gets the wrong answer "is not a commit", exit 128. In an ordinary clone all of these work. The checkout path opens the repository without the borrowed objects.

Expected: as git. Test each form against real git, the checkout ones in a shared clone.
