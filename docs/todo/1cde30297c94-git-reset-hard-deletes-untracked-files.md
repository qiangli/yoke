---
id: 1cde30297c94
kind: bug
title: git reset --hard deletes untracked files
seq: 3189
status: done
priority: p0
labels:
    - git
created: 2026-12-25T00:22:53.980094Z
---

`bashy git reset --hard` (rc.60 and before) removes every untracked file in the repository. Real git keeps them. The help text names it as a caveat, but an agent that runs the usual command loses work without a word.

Reproduce in a scratch repository with one commit: create a new file, run `bashy git reset --hard`; the file is gone.

Cause: go-git's hard reset cleans the worktree. The typed `Reset` in `git/worktree_ops.go` passes it through. `stash` already works around it with `shelterUntracked`.

Look first at the callers of `Reset` with `ResetHard` in `pkg/src`: some may count on the clean-up. Expected: the command keeps untracked files, as git does; test against real git, also for an untracked file inside a new folder. Until then the command is refused below the top folder; lift that refusal in bashy with the fix.

Fixed. The hard reset now takes the list of paths that the index and the commit name, so nothing else is touched; `checkout -f` and `stash` had the same fault. `src upgrade` was the only caller that counted on the clean-up, after a failed replay; it cleans up itself now. The check of the callers also found that `worktree remove` deleted submodules and worktrees of other repositories; fixed too. Tests: `git/keep_untracked_test.go`, `git/worktree_remove_test.go`.
