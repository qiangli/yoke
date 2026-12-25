---
id: addfc0d25f93
kind: bug
title: bashy git clean and git rm delete files that real git keeps
seq: 3191
status: done
priority: p0
labels:
    - git
created: 2026-12-25T01:12:50.301705Z
---

Second half of the data-loss work in 1cde30297c94 (reset, stash, worktree remove: fixed and checked). Holds rc.61 until all cases pass on the release candidate.

## Cases, each in a throwaway repository, compared with the system git

| Case | Real git | rc.60 | yoke main 077769bb with bashy main |
|---|---|---|---|
| `reset --hard`, untracked and ignored files | kept | deleted | kept |
| `stash`, ignored file | kept | deleted, `pop` does not restore it | kept |
| `worktree remove`: submodule with its `.git/modules` history | refused | deleted | refused |
| `worktree remove`: locked worktree | refused | deleted | refused |
| `worktree remove`: worktree of another repository | refused | deleted | refused |
| `checkout -f BRANCH`, `checkout -f -b NEW` | kept | flag refused, nothing lost | flag refused, nothing lost |
| `clean -fd` in a subfolder, file above it | kept | **deleted** | **deleted** |
| `clean -fd`, untracked folder holding an ignored file | file kept | **deleted** | **deleted** |
| `clean -fd`, untracked folder holding a repository | repository kept | **deleted** | **deleted** |
| `rm FILE` with unsaved changes | refused | **deleted** | **deleted** |

Every loss exits 0. Reported as well, not in the script yet: `clean -f` without `-d` deletes files in untracked folders below tracked ones.

## What they share

Not only untracked files: `rm` loses changes to a tracked file, `worktree remove` lost unpushed history. The common gap is that a command deletes without asking whether the content is saved in git and whether the path is its to remove. Check that every deleting verb goes through that question, instead of one repair per verb.

## Work

- `rm`: fixed in the bashy front end, not pushed yet (release manager, 2026-12-24).
- `clean`: `git/clean.go`, in work.

## Done when

All cases pass with the release-candidate binary, each has a test against real git in the repository, and `clean -f` without `-d` is covered.

## Result

All cases of the table are SAFE on a bashy built with these commits. The review of the other verbs found one more: `submodule update` wrote over untracked and staged work in the submodule; fixed. `merge`, `checkout` of a file, `apply`, `stash pop`, `rm` and the refusals of `cherry-pick` and `revert` are compared with real git too. Tests: `git/clean_test.go`, `git/keep_work_test.go`, `git/keep_untracked_test.go`, `git/worktree_remove_test.go`; `rm` in bashy: `internal/agentos/git_subfolder_test.go`.
