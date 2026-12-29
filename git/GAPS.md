# coreutils/git — gap tracker

The pure-Go native-git tier. The argv dispatch (`Exec` in `exec.go`) routes
**44 subcommands** (`exec.go:34-81`); an unrouted subcommand returns the
sentinel `ErrUnsupported` — callers (outpost `outpost git`, ycode toolexec,
`bashy weave`/loom) then fall back to host git or report it. The package
contract is **"unsupported flags fail loudly, naming the flag — never
approximate"**.

`gaps_test.go` covers gaps already *closed* (the consumer-needed combos:
`clone --local --no-hardlinks --branch`, `fetch --no-tags <path> <refspec>`,
`merge-base --is-ancestor`, `checkout -B`, `diff --cached --quiet`). **This doc
tracks the OPEN gaps**, prioritized by consumer-workflow impact.

> Reality check (2026-06-27): the umbrella branch-cleanup + a regression bisect
> used `git cherry`, `git worktree`, `git revert`, `git push --delete`,
> `git reset --hard`, `git stash`, `git checkout --theirs`, and
> `git diff --name-only --diff-filter=U` — **none of which this tier supports**,
> so all of it would have fallen back to host git. Those are the priorities.

## A. Unrouted subcommands (no dispatch entry → `ErrUnsupported`)

- [x] **`cherry <base> <branch>`** — patch-id equivalence / merge check. **HIGH** —
      gates branch cleanup ("is this branch's work already in master, even under a
      different SHA?"); no easy host-free substitute (patch-id over the range).
      CLOSED 2026-10-08 (sprint 252, S252.1): `nativeCherry` in `cherry.go`,
      routed in `exec.go`, proven by `TestNativeCherry_MissingThenEquivalent`
      (+ then - on replicated change) and `TestNativeCherry_SkipsMerges`
      (merges never listed, post-merge-base equivalence set — both probed
      against host git the same day). `go test -short ./...` green.
- [x] **`revert <commit>` (`--no-edit`)** — reverse-apply a commit. **HIGH** — rollback.
      CLOSED 2026-10-08 (sprint 252, S252.4): `nativeRevert` in `exec_write.go`
      (single-parent reverse patch via the shared all-or-nothing applier,
      `-n`/`--no-commit` stages without committing, conventional Revert
      message; merges, sequencer flags, multi-commit stay loud).
      Proven by `TestNativeRevert_Rollback`.
- [x] **`clean -fd` / `-n`** — remove untracked files/dirs. **MED** — workspace hygiene.
      CLOSED 2026-10-08 (sprint 252, S252.5): `clean.go` — host parity
      (no -d never recurses into untracked dirs, tracked/ignored content
      never touched, embedded repos skipped with a note, bare clean
      fatals 128, single-dash bundles). Proven by
      `TestNativeClean_DryRunAndForce`.
- [x] **`init [-q|--quiet] [--bare] [-b <branch>] [<dir>]`** — repo initialization in Exec. **HIGH** —
      zero-setup agent initialization on hosts without host git.
      CLOSED 2026-10-29 (sprint 531, #2939): `nativeInit` in `exec.go`,
      InitOptions.Quiet in `git.go`. Proven by `TestNativeAgentWorkflow_FreshRepo`
      and `TestNativeInit_Variants`.
- [x] **`-c <name>=<value>` global config overrides** in Exec. **HIGH** —
      transient configuration without mutating on-disk git config.
      CLOSED 2026-10-29 (sprint 531, #2939): `Exec` leading flag parser in `exec.go`,
      `WithConfigOverrides` / `ConfigOverridesFromContext` in `configcmd.go`,
      author/committer signature resolution in `exec_read.go`.
- [ ] `bisect`, `reflog`, `describe`, `submodule`, `gc`, `prune`, `fsck`,
      `verify-tag`, `mktag`, `pack-refs`, `index-pack`, `verify-pack` — **LOW**.

### Native working-tree and index forms

- `restore [-q] [-S|--staged] [-W|--worktree] [-s REV|--source=REV] [--] PATHS`
  supports combined short options, literal paths, directories, `.`, plain
  patterns and exclusion pathspecs (`:!`, `:^`, and `:(exclude)`).
  `checkout [REV] [--] PATHS` uses overlay semantics. Checkout and restore
  can take `--ours` or `--theirs` from an unmerged index and leave all index
  stages intact. `checkout HEAD` (or `checkout @`) preserves the current attachment and
  checkout history. `checkout -B`, detached checkout, and branch creation
  with an explicit start point report carried changes unless quiet.
  `switch --detach [REV]` detaches HEAD and `switch -` reads the latest
  checkout from the worktree's HEAD reflog, including same-branch entries.
- `add -u [-- PATHS]` stages tracked edits and removals. `add -f` supports
  explicit file paths, including ignored files. `add -n` lists paths that
  would be added or removed. A missing operand fails before staging.
- `reset [-q] [REV] [--] PATHS` replaces selected index entries. An
  ambiguous missing path without `--` does not move HEAD. Full resets
  record the previous tip in `ORIG_HEAD`. `reset --keep` and `--merge`
  support resolved indexes and can restore missing tracked files while
  carrying unrelated edits. They stop before writing on overlapping work,
  ambiguous index stat information, unmerged entries, symbolic links that
  need updating, or obstructed paths. `--merge` also declines when its
  target would replace a staged change or an existing worktree file whose
  stat information may have been refreshed since it was edited.
- `mv [-f] [-k] [-n] [-v] [--] SOURCE... DEST` moves tracked files and
  directories while preserving the staged blobs independently of what is
  on disk. Dry runs report planned moves without applying them.
- `commit [-a] -m MSG` records the staged tree or tracked worktree changes,
  including mode changes, with a normal commit summary. Path operands
  default to `--only`, which keeps unrelated staged changes. With `-i`,
  selected tracked paths are staged and committed alongside the rest of
  the index. Merge conclusions report the commit header without file
  statistics. `commit-tree TREE [-p REV]... -m MSG` resolves and verifies
  the tree and parents, uses the configured author and committer
  identities and dates, and ends message paragraphs with a newline.
- `diff A..B [-- PATHS]` renders a native tree patch with the repository's
  object ID abbreviations. It shares the native patch limits for renames,
  binary hunks, user diff drivers, and names that require quoting.
- `update-index [-q] --refresh` and `--really-refresh` check tracked files
  and refresh clean stat entries. `update-index --add` and `--remove` serve
  explicit file operands. `write-tree` writes the index tree, including
  nested trees and gitlinks, and fails on unmerged entries.

Other pathspec magic, alternate indexes, sparse checkout operations, forced
directory or wildcard adds, and file/directory transitions that obstruct a
safe write are refused. Index plumbing does not implement assume-unchanged
updates. Worktree path restoration across a gitlink stays unsupported.
Commits requiring an editor or an unsupported rename or diff-driver
summary are refused.

## B. Routed but stubbed (entry exists, always returns `ErrUnsupported`)

- [x] **`stash push/pop/apply/list/drop/show/clear`**. Push uses the ordinary
  shared `refs/stash` reflog and Git stash commits. A repeated push of the
  same stash object preserves the reflog length. A staged addition can
  be saved even after its worktree file is removed. A scoped push cleans
  only the selected tracked paths. Full pushes can include untracked files
  (`-u`) or keep the staged snapshot in the worktree (`--keep-index`).
  If the saved index is empty, `--keep-index` restores HEAD after saving.
  Pop and apply support conflict-free application on the original base,
  with optional quiet output. List includes legacy JSON entries. Show
  supports stat, shortstat, numstat, name lists, and patches. Drop and
  clear operate on the native reflog.
  Stash application requiring a merge, `--index`, path-scoped
  `--keep-index` or `-u`, a staged deletion with a worktree replacement,
  and legacy stack mutation other than the original pop form are refused.

- [x] **`worktree add [-f] <path> [<commit>]` / `worktree remove --force`**
      — **HIGH** — weave sandbox + bisect isolation.
      CLOSED 2026-10-08 (sprint 252, S252.2): `worktree.go` over real
      gitfile linked worktrees (host-interoperable layout; `list` and
      `--porcelain` included). Branch double-checkout refused without -f,
      dirty removal refused without --force. `openRepo` now opens `.git`
      files with go-git commondir support (plain repos unaffected). Proven
      by `TestNativeWorktree_AddRemoveList` (fresh checkout reads clean
      through go-git).
      Sprint 847: `add --detach <path> [<commit>]`, `add -b NEW <path>
      [<start>]`, and basename branch creation are covered against host Git
      by `TestWorktreeAddForms`; invalid forms leave refs and paths untouched.
- [x] **`clone --shared` / `clone -s`** — Sprint 847: local clone borrows
      source objects through `objects/info/alternates`, with an alternates-aware
      reader installed before fetching. `TestCloneShared` verifies no object
      copies for loose/packed/bare sources and detached HEAD. As with Git,
      borrowed objects must remain available in the source repository.
- [x] **`apply <patch>`** — MED — go-git lacks worktree patch-apply.
      CLOSED 2026-10-08 (sprint 252, S252.5): `apply.go` — real anchored
      hunks with exact context (no fuzz), new/delete/rename files,
      exec-bit flips, --check, multi-file all-or-nothing; mismatches fail
      exit 1 with the tree untouched, binaries/mode-only-beyond-exec/
      -R/--cached/--index/stdin stay loud. Proven by
      `TestNativeApply_Files`.
- [ ] **`read-tree`** (`exec_plumbing.go:215`) — LOW (plumbing).
- [ ] **`for-each-ref`** — advanced atoms, scripting-language quoting, and sorts beyond the fields listed below.

## C. Supported subcommand, missing flags/options we use

| subcommand | missing flags | file:line | prio |
|---|---|---|---|
| **commit** | ~`--amend` (exists in typed `Commit`, `git.go:259` — just wire the argv), `-q`~ CLOSED 2026-10-08 (S252.3, `TestNativeCommit_Amend`) | `exec_write.go:558` | **HIGH** |
| **push** | ~`--delete` / `:<branch>` (delete remote branch)~ CLOSED 2026-10-08 (S252.1, `TestNativePush_Delete`); `-q`, `--dry-run`, `--tags` still open | `exec_write.go:18` | **HIGH** |
| **reset** | ~`--hard`, `--soft`~ CLOSED 2026-10-08 (S252.3, `TestNativeReset_HardSoft`; soft/hard with paths + bad rev fail 128 like host) | `exec_read.go:930,992` | **HIGH** |
| **checkout** | ~`--theirs`, `--ours`, `-f`~ CLOSED 2026-10-08 (S252.5, `TestNativeCheckout_Sides`: unmerged stage 2/3 worktree selection with the index intact, force switches) | `exec_read.go:812` | MED |
| **diff** | `--stat`, ~`--name-only`, `--diff-filter`~ CLOSED 2026-10-08 (S252.4, `TestNativeDiff_NameOnlyFilter`: worktree + `--cached` columns, filter select/exclude, pathspecs, `--quiet` honors filter), full `--cached` output still open | `exec_read.go:255,308-330` | MED |
| **log** | `-S` (pickaxe), `--grep`; `--author` rejected; ~9 `--format` placeholders only; `--date=` ignored | `exec_read.go:129-252` | MED |
| **branch** | `-f` (force create) | `exec_read.go:612` | LOW |
| **tag** | `-F <file>` (annotated message from file; typed `tag.go` also lacks it), `--format` on list | `exec_read.go:1161` | LOW |
| **remote** | `remote remove` and `remote rm` refuse shared or out-of-tree fetch destinations, included config and per-worktree settings. | `nativeRemote` | LOW |
| **ls-tree** | single-path filter, `-d`/`-t`/`-l`/`--name-only` | `exec_plumbing.go:549` | LOW |
| **config** | write ops, scopes (`--global`/`--local`/`--system`), keys beyond `user.name`/`user.email` | `exec_read.go:459` | LOW |
| **fetch** | `-f`, `--depth`, `-q` (`--tags` accepted but ignored) | `exec_read.go:1286` | LOW |
| **cherry-pick** | `--continue`/`--abort`/`--skip`, conflict handling, multi-commit | `exec_write.go:105` | LOW |
| **rebase** | all flags (`-i`/`--onto`/`--continue`/…); linear replay only | `exec_write.go:260` | LOW |
| **show** | `<commit>:<path>` (blob), `--stat`, `--format` | `exec_read.go:1018` | LOW |
| **clone** | `--bare`, `--mirror`, `--recurse-submodules` (`--local`/`--no-hardlinks` are no-ops) | `exec.go:138` | LOW |

## D. Contract violations — "fail loudly" rule silently broken (bugs)

These accept-and-ignore instead of rejecting; per the package rule they should
`ErrUnsupported` (or be implemented). Fixing them is independent of new features.

- [x] **`branch` silently ignores *unknown* flags** — the one real correctness bug; should reject.
      CLOSED 2026-10-08 (sprint 252, S252.5): probed live — every
      unknown-flag shape already returned ErrUnsupported — then made
      structural (rejected up front in the flag loop, never let into
      a positional) and pinned by test (`branch --bogus`).
      Note: the old code *appended* flags to a positional list that no
      downstream path consumed silently; the guarantee is now explicit.
- [x] `branch -v` — parsed then ignored (`_ = verbose`).
      CLOSED 2026-10-08 (S252.5): `-v`/`--verbose` now renders tip hash +
      subject on all three listing paths (degrades to plain on resolve
      failure, never breaks listing).
- [x] `log --date=<fmt>` now declines instead of ignoring the requested date format.
- [x] `status --short` vs `--porcelain` — treated identically; no version distinction.
      CLOSED 2026-10-11: they differ only in submodule-content letters
      (` m`/` ?` short, ` M` porcelain v1), now rendered apart.

## Decision-read parity (2026-10-11)

Callers diff `status` / `diff` / `ls-files` output to decide what to
commit, clean or sync, so for those verbs the contract is strict: the
native output (stdout + exit code) is byte-identical to host git, or the
verb returns `ErrUnsupported`. `TestParityMatrix` (`parity_matrix_test.go`)
enforces it over real repository shapes — submodules registered or not,
dirty submodule content, `.git/info/exclude` and nested `.gitignore`,
staged deletes still on disk, C-quoted names, upstream tracking, detached
HEAD, renames, merge conflicts — and also asserts that the core forms are
served natively, so declining everything cannot pass. A new routed verb
or flag on a decision read belongs in that matrix.

The matrix also covers the read verbs agents inspect history with:
`rev-parse`, `merge-base`, `rev-list`, `log`, `show`, `cat-file`,
`symbolic-ref`, `branch`, `remote`, `grep`, `blame`, `config --get`.

Abbreviated object names (`log --oneline`, `%h`, `rev-parse --short`,
`branch -v`, patch `index` lines) follow host git's `core.abbrev=auto`
rule — `ceil((msb(packed objects)+1)/2)`, at least 7, extended to a
unique prefix (`abbrev.go`); a multi-pack-index declines.

**Patches — clean-room line diff.** Native patches (`diff`, `diff --cached`,
`show <commit>`) take their hunks from `linediff.go`, written from the
published Myers algorithm and git's documented behavior and fitted to
host git black-box (`linediff_oracle_test.go`; git's xdiff is LGPL and
was not used). Established rules: Myers bisection with git's
tie-breaks; lines unique to one side dropped before the search;
"frequent" lines (>= 2^(floor(log4 n)+1) equals) dropped inside long
runs of changed lines (scans capped at 100 lines each way); the bounded
search of git's default (non `--minimal`) mode, which gives up after 256
rounds and splits at the furthest point reached (verified on search
boxes up to 64,000 lines; a give-up on a larger box declines to host
git); group compaction; and
the indent-heuristic slider choice (a size+1 window, top-down scan,
sign-of-indent comparator, penalties fitted on ~46k host decisions).
Measured: 12,000 random edits 100% with and without the heuristic;
large heavily edited files 100%; real history of 19 repositories
(LINEDIFF_REAL_REPOS=... LINEDIFF_REAL_N=400 go test -run
TestLineDiffRealHistory) byte-identical, up from 85% with go-git's
diff. `diff.indentHeuristic` is honored; a `diff.algorithm` other than
Myers declines. Any mismatch found later is a bug: minimize it against
host git and fix the model.

Status supports plain files, directories and wildcards in both short and
long output, including `:!PATH`, `:^PATH` and `:(exclude)PATH`. With only
exclusions, the starting scope is the whole worktree. Branch containment follows symbolic remote
refs. Config reads honor `--local`, `--global` and `--system`.
`show -s --format` can format a merge without computing a combined patch.

Native read forms covered by `TestNativeReadForms` and
`TestNativeReadConflictAndLinkedWorktree`:

| Command | Served |
| --- | --- |
| `symbolic-ref` | `--short` and `-q` / `--quiet` in either order, following symbolic targets |
| `rev-parse` | Multiple object operands, suffixes `^{tree}`, `^{commit}`, `^{blob}`, `^{}`, and `^{object}`, and object lookup by `REV:PATH`, including `./` and `../` from a subfolder. `--verify`, `--quiet --verify`, and `--short` use the same lookup. |
| `branch --list` | Exact and wildcard patterns against local and remote branch names, with linked-worktree markers. Local listings support `--format=` with refname, objectname, subject and HEAD atoms. |
| `show`, `log` | `--stat`, `--name-only`, and `--name-status` with `--format=`, `--pretty=`, or `--oneline` and plain pathspecs. History reports repository-relative names. Show also serves `--shortstat` and `--numstat`, and name lists through annotated tags with empty pretty format. Log serves NUL-delimited name lists with custom formats. |
| `diff-tree` | One commit compared with its parent or two tree-ish operands, with `--no-commit-id`, `--name-only`, `--name-status`, and `-r`. `--root` enables comparison of a root commit against an empty tree. Both `--quiet` and `--exit-code` signal differences. |
| `diff-index`, `diff-files` | `diff-index` compares the index or tracked working tree to a tree-ish, with `--cached`, `--quiet`, `--name-only`, and `--name-status`. `diff-files` checks the working tree against the index with `--quiet` or name output. `--exit-code` signals differences. On Unix, these plumbing commands use the index stat cache, so touching an unchanged file can count as a change until the cache is refreshed. |
| `status --porcelain`, `status -z` | Porcelain v1 conflict codes, with raw NUL-terminated names and unambiguous exact staged renames under `-z` |
| `ls-files --error-unmatch` | Index matches are printed and each unmatched pathspec is diagnosed with exit 1 |
| `grep` | Tracked working files or explicit revisions, with `-n`, `-h`, `-H`, `-q`, `-l`, `-i`, `-E`, `-F`, `-c`, `-v`, `-w`, and repeated `-e` and plain pathspecs |

Complex history walks, strategy-specific merge summaries, similarity renames in history
summaries or `status -z`, and ambiguous exact rename pairs in `status -z`
decline. Custom formatting supports the placeholders in `formatCommitExact`.
Relative dates, ref decorations, and other placeholders decline through the
native CLI. `log` requires an explicit external request for unsupported forms.
Magic pathspecs, reflog and index selectors in `rev-parse`, detached branch
listings that need a reflog-derived label, nonrecursive `diff-tree` with
path filters, intent-to-add in `diff-index`, intent-to-add or skip-worktree
entries in `status -z`, and non-Unix worktree stat
comparisons also decline. Grep does not interpret GNU regular-expression
extensions, backreferences, `REV:PATH` tree operands, unsupported BRE
syntax, or locale-sensitive
regular-expression matches on non-ASCII data.

Long status during rebase, am or bisect, several `--ignored` combinations,
staged renames outside the forms above, bare `ls-files --others`, submodule patch hunks, combined merge patches, diff
drivers in native patches, and `blame` continue to require an external git.
- [ ] `fetch --tags` is accepted without effect. `fetch --prune` and `-p` use the fetch mappings. Separate `--prune-tags` is unsupported.

## Additional native argv forms

| Command | Served |
|---|---|
| `update-ref` | Single-ref updates and deletions, optional expected old object, empty/zero old value for creation, and `-m` reflog messages. Object names resolve before the ref lock is used, and branch refs require a commit. |
| `symbolic-ref`, `tag`, `cat-file` | Symbolic writes validate ref names and reject cycles while allowing unborn targets. Tags accept explicit object names and support `-n[<lines>]` and abbreviated deleted-tag output. `cat-file -t/-s/-p` preserve annotated tag objects when a tag is named directly. |
| `merge` | Quiet, fast-forward-only (including `--no-autostash`), and no-fast-forward merges with explicit messages. Default local branch merge messages include the destination where Git requires it. Diverged merges serve disjoint changes on a clean worktree when no rename or path conflict can affect the result. Abort supports ordinary merge indexes and preserves unrelated working edits. |
| `commit` | Explicit `--author="Name <email>"`, `--amend --reset-author`, and `--dry-run --short` for the existing index. |
| `branch` | `--merged [REV]`, `-vv`, loose branch rename with `-m`, deleted-branch output with the tip abbreviation, and `-f` with checked-out branch protection. Low-level `update-ref` can still update a checked-out branch as in Git. |
| `log`, `rev-list` | `log --all`, author BRE filters, `-p` with supported tree patches, and one positive start with exclusions after `--not`. `rev-list` accepts a count limit and symmetric left/right counts. |
| `for-each-ref` | Ref patterns, row limits, literal text and escapes, and the refname, objectname, objecttype, subject and HEAD atoms. Sort keys include refname (including short names), objectname, objecttype and subject, with per-key descending order. |
| `check-ignore`, `ls-files`, `status` | Named path queries and verbose ignore provenance, unmerged stage rows, untracked directory listings with standard exclusions, and porcelain v1 ignored paths or v2 ordinary and unmerged rows. Default long status shows branch or detached HEAD, staged and unstaged changes, untracked paths, and the ordinary merge, cherry-pick and revert conflict sections and hints. |
| `rm`, `update-index`, `clean` | Remove an unmerged path and its index stages, stage file content with an explicit `--chmod=+x/-x` mode, and remove untracked paths with `clean -x/-X` without entering tracked submodules or nested repositories. |
| `rev-parse` | Multiple repository queries for root, prefix, Git directory, worktree membership, or bare status, in argument order. |
| `stash` | `list --format` supports reflog selectors and subjects and full object IDs for commit-backed entries. `push -a` includes ignored files. `push --staged` saves only staged changes when their paths have no unstaged edits. |
| `worktree add` | `-q`/`--quiet`, `--detach` and `-b`. The checkout summary goes to stdout and preparation messages to stderr. Paths are relative to the invoking directory and both Git implementations can use the resulting linked checkout. Remote tracking setup and reusing registered destinations remain refused. |
| `checkout -B`, `cherry-pick`, `revert`, `config --unset`, `apply --check` | Carried checkout changes, commit summaries for supported replays, exit 5 when an unset matches zero or multiple keys, and exit 128 for an empty patch. |

Single-commit `cherry-pick -n`/`--no-commit` uses the same clean-state
preflight as a committing pick. It stages the result and records the merge
message and result tree without changing HEAD.
Pick and revert refuse when a patch path diverges from the replay base in
content, mode or type, and when a rename or file/directory conflict could
change the result. Sequencer operations, multi-commit replays, non-regular
patch paths and replay with existing staged or unstaged changes remain refused.

Ref transactions, unusual symbolic or worktree-local ref writes, packed or
configured branch renames, ambiguous patch or rename summaries, merge
strategy flags, conflicted merge creation, and abort with autostash remain
outside the native model. Staged stash with overlapping unstaged edits is
refused before saving a stash or modifying either layer. Porcelain v2
refuses staged renames, changed submodules and upstream branch headers.
Ignore queries do not read paths from stdin. Custom ref formats outside the
listed atoms, broad history selectors and combined merge patches are refused.

## Suggested order to close

1. **`cherry` + `push --delete`** — unblock branch-cleanup workflows (high frequency).
2. **Un-stub `worktree` + `stash`** — routed already; core to weave/loom/bisect isolation.
3. **`commit --amend` in the exec layer** (typed already has it) **+ `reset --hard`/`--soft`**.
4. **`revert`** + **`diff --name-only --diff-filter`** (rollback + conflict triage).
5. **Fix the `branch` silent-ignore** (restores the loud-failure contract).

Each closed gap should get a `gaps_test.go` case mirroring the consumer's exact
argv (the pattern already used there), so the surface stays test-pinned.
