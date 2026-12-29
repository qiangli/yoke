package gomod

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"golang.org/x/mod/modfile"
	"golang.org/x/mod/module"
	"golang.org/x/mod/semver"

	"github.com/qiangli/coreutils/pkg/weavecli"
	coregit "github.com/qiangli/yoke/git"
)

// Runner runs `go args...` in dir with env appended to the environment and
// returns stdout. Tests replace it; nothing here reimplements the go command.
type Runner func(ctx context.Context, dir string, env []string, args ...string) ([]byte, error)

// GoCommand resolves the go command RunGo runs: its executable and the
// environment to run it in. external/gotoolchain sets it at init to the
// toolchain `bashy go` runs (provisioned, GOROOT pinned), so `bashy mod`
// never needs a go on PATH. gomod cannot import that package, which imports
// gomod; a binary that does not link it keeps the go on PATH.
var GoCommand func(ctx context.Context) (goBin string, env []string, err error)

// RunGo is the default Runner: the toolchain GoCommand names, else the go
// on PATH.
var RunGo Runner = func(ctx context.Context, dir string, env []string, args ...string) ([]byte, error) {
	goBin, base := "go", os.Environ()
	if GoCommand != nil {
		bin, benv, err := GoCommand(ctx)
		if err != nil {
			return nil, fmt.Errorf("go %s: provision the go toolchain `bashy go` runs: %w (check it with: bashy go version)", strings.Join(args, " "), err)
		}
		goBin, base = bin, benv
	}
	cmd := exec.CommandContext(ctx, goBin, args...)
	cmd.Dir = dir
	cmd.Env = append(append([]string{}, base...), env...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return out, fmt.Errorf("go %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}

// pinnedEnv makes go build exactly what go.mod declares: no workspace, and
// go.mod may be updated by the command that was asked to update it.
var pinnedEnv = []string{"GOWORK=off", "GOFLAGS=-mod=mod"}

// DirtyFunc lists the tracked files of the repo at dir that have worktree or
// staged modifications, slash-separated and relative to the repo root.
type DirtyFunc func(repo string) ([]string, error)

// DefaultDirty reads git through yoke's pure-Go git. Tests replace it.
var DefaultDirty DirtyFunc = func(repo string) ([]string, error) {
	return coregit.LsFiles(repo, coregit.LsFilesModified)
}

// dirtyModFiles returns the go.mod / go.sum of the sibling module at dir
// that are modified in its repository, as paths relative to the repo root.
// seen caches the listing per repo for one Sync.
func (ws *Workspace) dirtyModFiles(dir string, seen map[string][]string) (repo string, dirty []string, err error) {
	repo = ws.RepoDir(dir)
	modified, ok := seen[repo]
	if !ok {
		if modified, err = DefaultDirty(repo); err != nil {
			return repo, nil, err
		}
		seen[repo] = modified
	}
	rel, err := filepath.Rel(repo, dir)
	if err != nil {
		return repo, nil, err
	}
	for _, name := range []string{"go.mod", "go.sum"} {
		want := filepath.ToSlash(filepath.Join(rel, name))
		for _, f := range modified {
			if filepath.ToSlash(f) == want {
				dirty = append(dirty, want)
			}
		}
	}
	return repo, dirty, nil
}

// Change is one pin Sync moved.
type Change struct {
	Module  string `json:"module"`
	Sibling string `json:"sibling"`
	From    string `json:"from"`
	To      string `json:"to"`
}

// Sync moves every stale or unknown pin of m to its sibling's HEAD with the
// go command — `go get S@HEAD`, or for a versioned fork replace
// `go mod edit -replace` — then runs `go mod tidy` once. A local path replace
// is left alone: dropping it is a migration decision, not a sync. only, when
// non-empty, limits the siblings (by module path or name).
//
// A sibling whose own go.mod or go.sum is modified is refused before anything
// is touched: committing those files moves its HEAD, so a pin taken now would
// be stale as soon as the sibling is committed.
func (ws *Workspace) Sync(ctx context.Context, m *Module, only []string, resolve ResolveFunc, run Runner) ([]Change, error) {
	if run == nil {
		run = RunGo
	}
	want := map[string]bool{}
	for _, o := range only {
		want[o] = true
	}
	reqs := map[string]Require{}
	for _, r := range ws.SiblingRequires(m) {
		reqs[r.Path] = r
	}
	// Plan every edit first, resolving each fork's pseudo-version, so a
	// resolution failure aborts before go.mod is touched.
	type step struct {
		args   []string
		change Change
		head   string
	}
	var steps []step
	modified := map[string][]string{}
	for _, d := range ws.Drift(m, resolve) {
		r := reqs[d.Sibling]
		if d.State == InSync || d.State == Cycle || d.Head == "" || r.Local || !onlyMatch(want, d.Sibling, d.Name) {
			continue
		}
		repo, dirty, err := ws.dirtyModFiles(r.Sibling.Dir, modified)
		if err != nil {
			return nil, &Error{Code: weavecli.ExitPrecondFail, Err: err, Msg: fmt.Sprintf(
				"cannot tell whether sibling %s (%s) has uncommitted go.mod or go.sum changes: %v", d.Sibling, d.Name, err)}
		}
		if len(dirty) > 0 {
			files := strings.Join(dirty, " ")
			return nil, &Error{Code: weavecli.ExitPrecondFail, Msg: fmt.Sprintf(
				"sibling %s (%s) has uncommitted changes to %s: committing them moves its HEAD past %s and leaves this pin stale. Nothing was changed. Commit and push the sibling first, then rerun:\n"+
					"  git -C %s commit -m 'update module pins' -- %s\n"+
					"  git -C %s push\n"+
					"  bashy mod sync %s",
				d.Sibling, d.Name, strings.Join(dirty, ", "), short(d.Head), repo, files, repo, m.Dir)}
		}
		args := []string{"get", d.Sibling + "@" + d.Head}
		if r.Via != "" {
			v, err := forkVersion(ctx, r.Via, d.Head, run)
			if err != nil {
				return nil, err
			}
			old := d.Sibling
			if r.ReplaceOldVersion != "" {
				old += "@" + r.ReplaceOldVersion
			}
			args = []string{"mod", "edit", "-replace=" + old + "=" + r.Via + "@" + v}
		}
		steps = append(steps, step{args, Change{Module: m.Path, Sibling: d.Sibling, From: d.Version}, d.Head})
	}
	// Hold the consumer from before the first write through the last
	// (S936.3): two agents bumping the same consumer's pins race on go.mod and
	// on the commit that follows. Planning above is read-only; nothing has been
	// written when a rival's hold refuses us.
	if len(steps) > 0 && SyncHold != nil {
		var siblings []string
		for _, s := range steps {
			siblings = append(siblings, s.change.Sibling)
		}
		release, err := SyncHold(m.Path, m.Dir, "mod sync: bump "+strings.Join(siblings, ", ")+" in "+m.Dir)
		if err != nil {
			return nil, &Error{Code: weavecli.ExitPrecondFail, Err: err, Msg: fmt.Sprintf(
				"another agent is bumping %s's pins. Nothing was changed.\n%v\n"+
					"See the hold: bashy claim show %s\n"+
					"Wait for it, then sync: bashy claim %s --wait 10m && bashy claim release %s && bashy mod sync %s",
				m.Path, err, SyncHoldName(m.Path), SyncHoldName(m.Path), SyncHoldName(m.Path), m.Dir)}
		}
		if release != nil {
			defer release()
		}
	}
	var changes []Change
	for _, s := range steps {
		if _, err := run(ctx, m.Dir, pinnedEnv, s.args...); err != nil {
			// `go get PATH@COMMIT` asks for a package. When the module
			// proxy does not have a nested module at that commit but has
			// its parent, go answers from the parent ("found, but does not
			// contain package") and never tries the repository. Asking by
			// module version has no such ambiguity, so resolve the commit
			// to its version and retry once.
			if s.args[0] != "get" {
				return changes, err
			}
			v, verr := forkVersion(ctx, s.change.Sibling, s.head, run)
			if verr != nil {
				return changes, err
			}
			if _, rerr := run(ctx, m.Dir, pinnedEnv, "get", s.change.Sibling+"@"+v); rerr != nil {
				return changes, rerr
			}
		}
		changes = append(changes, s.change)
	}
	if len(changes) == 0 {
		return nil, nil
	}
	if _, err := run(ctx, m.Dir, pinnedEnv, "mod", "tidy"); err != nil {
		return changes, err
	}
	if fresh, err := ListWorkspace(ws.WorkFile); err == nil {
		fm := fresh.Module(m.Dir)
		if fm == nil {
			fm, _ = fresh.LoadModule(m.Dir)
		}
		if fm != nil {
			now := map[string]string{}
			for _, r := range fresh.SiblingRequires(fm) {
				now[r.Path] = r.Version
			}
			for i := range changes {
				changes[i].To = now[changes[i].Sibling]
			}
		}
	}
	return changes, nil
}

// onlyMatch reports whether --only selects a sibling: by its module path or
// workspace name, or as a nested module of one, so `yoke` also selects
// yoke/pkg/core (github.com/qiangli/yoke/pkg/core). No --only selects all.
func onlyMatch(only map[string]bool, path, name string) bool {
	if len(only) == 0 {
		return true
	}
	for o := range only {
		if path == o || name == o || strings.HasPrefix(path, o+"/") || strings.HasPrefix(name, o+"/") {
			return true
		}
	}
	return false
}

// SyncHold, when set, takes a host-local hold on the consumer module path
// for the length of a pin bump and returns its release (nil when the caller
// already held it, so a hold the caller took by hand is kept). The claim
// package sets it: gomod cannot import coord, which depends on gomod.
var SyncHold func(modulePath, dir, intent string) (release func(), err error)

// SyncHoldName is the claim name a pin bump of modulePath takes, so an agent
// can see or take the same hold with `bashy claim`.
func SyncHoldName(modulePath string) string { return "mod-sync@" + modulePath }

// forkVersion resolves commit sha of the replacement module via to the
// canonical module version the go command assigns it (a pseudo-version
// honouring a /vN major), outside the consumer module. go.mod can never hold
// a raw commit hash.
func forkVersion(ctx context.Context, via, sha string, run Runner) (string, error) {
	info, err := ModuleDir(ctx, via+"@"+sha, false, run)
	if err != nil {
		return "", fmt.Errorf("resolve %s@%s: %w", via, short(sha), err)
	}
	if err := module.Check(via, info.Version); err != nil || !semver.IsValid(info.Version) {
		return "", &Error{Code: weavecli.ExitDepUnhealthy, Msg: fmt.Sprintf("resolve %s@%s: go resolved %q, not a valid module version", via, short(sha), info.Version)}
	}
	return info.Version, nil
}

// Info is `go mod download -json` for one module version.
type Info struct {
	Path     string  `json:"Path"`
	Version  string  `json:"Version"`
	Error    string  `json:"Error,omitempty"`
	Dir      string  `json:"Dir,omitempty"`
	Zip      string  `json:"Zip,omitempty"`
	Sum      string  `json:"Sum,omitempty"`
	GoModSum string  `json:"GoModSum,omitempty"`
	Origin   *Origin `json:"Origin,omitempty"`
}

// Origin is where the go command fetched a module version from.
type Origin struct {
	VCS    string `json:"VCS,omitempty"`
	URL    string `json:"URL,omitempty"`
	Subdir string `json:"Subdir,omitempty"`
	Hash   string `json:"Hash,omitempty"`
	Ref    string `json:"Ref,omitempty"`
}

// ModuleDir downloads path@version into the module cache (verified against
// go.sum / the checksum database by the go command) and returns its info;
// Info.Dir holds the extracted content, for Go and non-Go modules alike.
// The version must be pinned: a semver tag, a pseudo-version or a commit
// hash, never a moving query like latest or a branch. offline sets
// GOPROXY=off so only the cache answers.
func ModuleDir(ctx context.Context, spec string, offline bool, run Runner) (Info, error) {
	if run == nil {
		run = RunGo
	}
	path, version, ok := strings.Cut(spec, "@")
	if !ok || version == "" {
		return Info{}, &Error{Code: weavecli.ExitInvalidArg, Msg: spec + ": want path@version"}
	}
	if err := module.CheckPath(path); err != nil {
		return Info{}, &Error{Code: weavecli.ExitInvalidArg, Msg: err.Error()}
	}
	if !semver.IsValid(version) && !isHex(version) {
		return Info{}, &Error{Code: weavecli.ExitInvalidArg, Msg: spec + ": version must be pinned (tag, pseudo-version or commit hash)"}
	}
	tmp, err := os.MkdirTemp("", "gomod-dir-")
	if err != nil {
		return Info{}, err
	}
	defer os.RemoveAll(tmp)
	env := pinnedEnv
	if offline {
		env = append(append([]string{}, env...), "GOPROXY=off")
	}
	out, runErr := run(ctx, tmp, env, "mod", "download", "-json", spec)
	var info Info
	if err := json.Unmarshal(out, &info); err != nil {
		if runErr != nil {
			return Info{}, runErr
		}
		return Info{}, fmt.Errorf("go mod download -json: %w", err)
	}
	if info.Error != "" {
		return info, &Error{Code: weavecli.ExitDepUnhealthy, Msg: info.Error}
	}
	if runErr != nil {
		return info, runErr
	}
	return info, nil
}

func isHex(s string) bool {
	if len(s) < 12 || len(s) > 40 {
		return false
	}
	for _, c := range s {
		if !strings.ContainsRune("0123456789abcdef", c) {
			return false
		}
	}
	return true
}

// Tool is a `tool` directive and the module version that provides it.
type Tool struct {
	Package string `json:"package"`
	Module  string `json:"module"`
	Version string `json:"version"`
	Commit  string `json:"commit,omitempty"` // pseudo-version revision, when there is one
}

// Tools lists the tool directives of a go.mod and the pinned version of the
// module providing each (the longest required module path prefixing the
// package; a versioned replace wins). This is how a release names the exact
// build-only sibling it ships: read go.mod at the tag.
func Tools(gomod []byte) ([]Tool, error) {
	f, err := modfile.Parse("go.mod", gomod, nil)
	if err != nil {
		return nil, err
	}
	var out []Tool
	for _, t := range f.Tool {
		tl := Tool{Package: t.Path}
		for _, r := range f.Require {
			p := r.Mod.Path
			if (t.Path == p || strings.HasPrefix(t.Path, p+"/")) && len(p) > len(tl.Module) {
				tl.Module, tl.Version = p, r.Mod.Version
			}
		}
		for _, rp := range f.Replace {
			if rp.Old.Path == tl.Module && rp.New.Version != "" {
				tl.Version = rp.New.Version
			}
		}
		if rev, err := module.PseudoVersionRev(tl.Version); err == nil {
			tl.Commit = rev
		}
		out = append(out, tl)
	}
	return out, nil
}

// Error carries a weavecli exit code with the message and optional wrapped cause.
type Error struct {
	Code int
	Msg  string
	Err  error
}

func (e *Error) Error() string {
	if e.Msg != "" {
		return e.Msg
	}
	if e.Err != nil {
		return e.Err.Error()
	}
	return ""
}

func (e *Error) Unwrap() error { return e.Err }

// ExitCode is the stable weavecli exit code.
func (e *Error) ExitCode() int { return e.Code }

// ExitCodeOf maps err to a weavecli exit code (0 for nil, 1 by default).
func ExitCodeOf(err error) int {
	if err == nil {
		return weavecli.ExitOK
	}
	if e, ok := errors.AsType[*Error](err); ok {
		return e.Code
	}
	return weavecli.ExitGenericFail
}

// ReleasedVersions lists the tagged versions of a module, oldest first.
// Versions the module has retracted are left out by the go command.
func ReleasedVersions(ctx context.Context, path string, run Runner) ([]string, error) {
	if run == nil {
		run = RunGo
	}
	if err := module.CheckPath(path); err != nil {
		return nil, &Error{Code: weavecli.ExitInvalidArg, Msg: err.Error()}
	}
	tmp, err := os.MkdirTemp("", "gomod-list-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)
	out, err := run(ctx, tmp, pinnedEnv, "list", "-m", "-versions", "-json", path)
	if err != nil {
		return nil, err
	}
	var info struct{ Versions []string }
	if err := json.Unmarshal(out, &info); err != nil {
		return nil, fmt.Errorf("go list -m -versions: %w", err)
	}
	return info.Versions, nil
}
