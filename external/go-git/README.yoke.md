# external/go-git — managed go-git copy (Sprint 832, story d357b2789007)

Upstream: `github.com/go-git/go-git/v5` at `v5.19.3` (Apache-2.0, see
`LICENSE`). All files are byte-identical to upstream except:

- `go.mod`: the `module` line declares
  `github.com/qiangli/yoke/external/go-git` (same convention as
  `external/go-billy`); the require block is upstream's, unchanged.
- `worktree_aix.go` (new, with a modification notice per Apache-2.0
  §4(b)): the aix variant of `fillSystemInfo` + `isSymlinkWindowsNonAdmin`.
  Upstream defines these per OS (`worktree_{linux,bsd,unix_other,plan9,
  js,windows}.go`) but no file's build tags include aix, so `worktree.go`
  fails with `undefined: isSymlinkWindowsNonAdmin` for `GOOS=aix`. The
  new file mirrors `worktree_unix_other.go` (AIX's `syscall.Stat_t` has
  the same `Atim`/`Dev`/`Ino`/`Uid`/`Gid` fields).
- Changed for `bashy git` (Sprint 980): index and reference files are written
  under git's own lock files and replaced in one step, locks are removed when a
  signal ends the program, index entries keep conflict stages, extensions and
  flags, and settings that git accepts no longer stop a repository from opening:
  `config/config.go`, `config/refspec.go`, `internal/pathutil/tree.go`,
  `options.go`, `plumbing/format/config/decoder.go`,
  `plumbing/format/index/decoder.go`, `plumbing/format/index/encoder.go`,
  `plumbing/format/index/index.go`, `plumbing/transport/server/server.go`,
  `remote.go`, `repository.go`, `repository_extensions.go`,
  `storage/filesystem/config.go`, `storage/filesystem/dotgit/dotgit.go`,
  `storage/filesystem/dotgit/repository_filesystem.go`,
  `storage/filesystem/dotgit/writers.go`,
  `storage/filesystem/dotgit/writers_unix.go`,
  `storage/filesystem/index.go`, `storage/filesystem/reference.go`,
  `storage/filesystem/storage.go`, `storage/memory/storage.go`,
  `utils/merkletrie/filesystem/node.go`, `worktree.go`,
  `worktree_commit.go`, `worktree_fs.go`, `worktree_status.go`.
- New files (Sprint 980): `storage/filesystem/internal/lockcleanup/signal_other.go`,
  `storage/filesystem/internal/lockcleanup/signal_unix.go`,
  `storage/filesystem/lockfile.go`.
- Changed for reads through the gateway (Sprint 1010): the size of a packed
  delta is read from the sizes that open it, a size is found in a shared
  object store, a tree gives the size an entry names, a pack entry is
  unpacked no further than the length its header states, and a size lookup
  under `packfile.LoadLimit` answers for the bases an object is built on:
  `plumbing/format/packfile/packfile.go`, `plumbing/object/tree.go`,
  `storage/filesystem/object.go`.
- Not vendored: `*_test.go`, `_examples/`, `.github/`, `oss-fuzz.sh`,
  `testdata/` dirs, and the test-helper packages `internal/test`,
  `storage/test`, `plumbing/transport/test` (they only exercise upstream
  CI and pull check.v1/testify/go-git-fixtures; nothing non-test imports
  them).

The aix build of go-git also needs billy to compile there; that half is
`external/go-billy/osfs/os_aix.go` (fcntl locking — x/sys/unix has no
`Flock` on aix).

## Why a local replace

`yoke/git` is reached on every GOOS the crossvet aix canary covers
(`pkg/lens/provider -> yoke/git` since c9d52429, `pkg/fleet -> yoke/git`
since 619b0687). The root `go.mod` carries:

```
replace github.com/go-git/go-git/v5 => ./external/go-git
```

Pinned by `git/aix_build_test.go` (`GOOS=aix GOARCH=ppc64 go build ./git`).
`replace` does not propagate: a downstream module (bashy, outpost) that
builds for aix needs the same replace.

## Re-syncing

Copy the new upstream version over this directory with the same file
selection, carry over the Sprint 980 changes listed above, keep the `module` line and `worktree_aix.go` (drop it if
upstream gains an aix-tagged worktree file), then:

```
GOOS=aix GOARCH=ppc64 GOWORK=off go vet ./git
GOWORK=off go vet ./git
GOWORK=off go test ./git/...
```
