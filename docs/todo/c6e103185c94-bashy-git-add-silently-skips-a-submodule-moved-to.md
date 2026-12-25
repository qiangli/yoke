---
id: c6e103185c94
kind: bug
title: bashy git add silently skips a submodule moved to a new commit
seq: 3187
status: done
priority: p0
labels:
    - git
reporter: claude-44adbcd5
created: 2026-12-24T23:37:59.952125Z
closed: 2026-12-25T00:11:59.732975Z
---

bashy git add PATH, where PATH is a submodule whose checked-out commit differs from the pinned one, prints nothing, exits 0 and stages nothing. Seen with rc.60, 2026-12-24, in a superproject pin bump.

Reproduce in a scratch repository: git init s with one commit; git init p; git submodule add ../s s and commit; make a second commit in p/s; in p run bashy git add s. git status --short stays " M s". Real git add s gives "M  s".

Effect: the next git commit fails with "no changes added to commit", or, with other files staged, commits without the pin and says nothing. Every pin bump here depends on this.

Expected: same as git add: the gitlink in the index moves to the submodule HEAD. Cover too: a nested path to the submodule, add of ".", and a submodule with only untracked or modified content (nothing to stage, as in git). Test each against real git. Root cause not looked for yet.
