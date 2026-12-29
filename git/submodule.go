package git

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/storage/filesystem"
)

// nativeSubmodule serves `submodule update --init [--recursive] [--] [PATH...]`:
// each selected submodule is cloned from its configured URL and checked out at
// the commit the superproject pins (Sprint 227: building the stack needs yoke's
// source submodules without a host git). --recursive does the same for the
// submodules of each submodule; it is the form a bootstrap script writes, and
// refusing it stopped a source build on a host whose only git is this one
// (todo b0f81504). `submodule [--quiet] foreach [--quiet] [--recursive] CMD`
// is served when the embedder supplies a shell (SubmoduleShell), and
// `submodule status [--cached] [--recursive] [PATH...]` from the top of the
// work tree. Other forms return ErrUnsupported.
func nativeSubmodule(ctx context.Context, dir string, args []string) (*ExecResult, error) {
	quiet := false
	for len(args) > 0 && (args[0] == "--quiet" || args[0] == "-q") {
		quiet, args = true, args[1:]
	}
	if len(args) > 0 && args[0] == "foreach" {
		return nativeSubmoduleForeach(ctx, dir, args[1:], quiet)
	}
	if len(args) > 0 && args[0] == "status" {
		return nativeSubmoduleStatus(dir, args[1:], quiet)
	}
	if len(args) == 0 || args[0] != "update" {
		return nil, ErrUnsupported
	}
	init, recursive := false, false
	var paths []string
	dashdash := false
	for _, a := range args[1:] {
		switch {
		case dashdash:
			paths = append(paths, strings.TrimSuffix(a, "/"))
		case a == "--":
			dashdash = true
		case a == "--init":
			init = true
		case a == "--recursive":
			recursive = true
		case a == "--quiet" || a == "-q":
		case strings.HasPrefix(a, "-"):
			return nil, ErrUnsupported
		default:
			paths = append(paths, strings.TrimSuffix(a, "/"))
		}
	}
	repo, err := openRepo(dir)
	if err != nil {
		return &ExecResult{Stderr: "fatal: not a git repository (or any of the parent directories): .git\n", ExitCode: 128}, nil
	}
	wt, err := repo.Worktree()
	if err != nil {
		return &ExecResult{Stderr: "fatal: this operation must be run in a work tree\n", ExitCode: 128}, nil
	}
	subs, err := wt.Submodules()
	if err != nil {
		return nil, fmt.Errorf("git submodule: read .gitmodules: %w", err)
	}
	want := map[string]bool{}
	for _, p := range paths {
		want[p] = true
	}
	var out strings.Builder
	matched := map[string]bool{}
	hookFailed := false
	for _, sub := range subs {
		p := sub.Config().Path
		if len(want) > 0 && !want[p] {
			continue
		}
		matched[p] = true
		opts := &gogit.SubmoduleUpdateOptions{Init: init}
		if recursive {
			opts.RecurseSubmodules = gogit.DefaultSubmoduleRecursionDepth
		}
		if err := updateSubmodule(ctx, sub, opts); err != nil {
			if denied := ownershipResult(err); denied != nil {
				return denied, nil
			}
			if errors.Is(err, errSubmodulePostCheckout) {
				hookFailed = true
				continue
			}
			return &ExecResult{
				Stdout:   out.String(),
				Stderr:   fmt.Sprintf("fatal: submodule '%s': %v\n", p, err),
				ExitCode: 1,
			}, nil
		}
		st, err := sub.Status()
		if err == nil {
			fmt.Fprintf(&out, "Submodule path '%s': checked out '%s'\n", p, st.Expected)
		}
	}
	for _, p := range paths {
		if !matched[p] {
			return &ExecResult{
				Stdout:   out.String(),
				Stderr:   fmt.Sprintf("error: pathspec '%s' did not match any submodule in .gitmodules\n", p),
				ExitCode: 1,
			}, nil
		}
	}
	if hookFailed {
		return &ExecResult{Stdout: out.String(), Stderr: "post-checkout hook failed\n", ExitCode: 1}, nil
	}
	return &ExecResult{Stdout: out.String()}, nil
}

var errSubmodulePostCheckout = errors.New("post-checkout hook failed")

// updateSubmodule fetches what the pin of sub needs and checks it out as
// `git checkout` does: work that is in the way is refused and kept.
// Submodule.Update of go-git writes over staged and untracked files, and
// refuses any changed file even when nothing has to move.
func updateSubmodule(ctx context.Context, sub *gogit.Submodule, o *gogit.SubmoduleUpdateOptions) error {
	if o.Init {
		if err := sub.Init(); err != nil && !errors.Is(err, gogit.ErrSubmoduleAlreadyInitialized) {
			return err
		}
	}
	st, err := sub.Status()
	if err != nil {
		return err
	}
	repo, err := sub.Repository()
	if err != nil {
		return err
	}
	wt, err := repo.Worktree()
	if err != nil {
		return err
	}
	if err := checkRepositoryOwner(ctx, wt.Filesystem.Root(), false); err != nil {
		return err
	}
	if err := configureCheckoutMode(repo); err != nil {
		return err
	}
	if err := relinkSubmodule(repo, wt.Filesystem.Root()); err != nil {
		return err
	}
	// Without an index nothing is checked out yet, wherever HEAD points.
	_, noIndex := os.Stat(repoIndexPath(repo, wt))
	if st.Current != st.Expected || errors.Is(noIndex, os.ErrNotExist) {
		root := wt.Filesystem.Root()
		if _, err := commandHooks(ctx, root, "checkout", nil); err != nil {
			return err
		}
		if _, err := repo.CommitObject(st.Expected); err != nil {
			if remote, e := repo.Remote("origin"); e == nil && len(remote.Config().URLs) > 0 {
				if err := checkLocalSource(ctx, remote.Config().URLs[0]); err != nil {
					return err
				}
			}
			err := repo.FetchContext(ctx, &gogit.FetchOptions{})
			if err != nil && !errors.Is(err, gogit.NoErrAlreadyUpToDate) {
				return err
			}
		}
		if _, err := repo.CommitObject(st.Expected); err != nil {
			// No branch leads to it: ask the server for the commit itself.
			id := st.Expected.String()
			err := repo.FetchContext(ctx, &gogit.FetchOptions{RefSpecs: []config.RefSpec{config.RefSpec("+" + id + ":" + id)}})
			if err != nil && !errors.Is(err, gogit.NoErrAlreadyUpToDate) {
				return err
			}
		}
		h := commandRun(ctx)
		if err := moveCheckout(repo, wt, h != nil, st.Expected, func() error {
			return repo.Storer.SetReference(plumbing.NewHashReference(plumbing.HEAD, st.Expected))
		}); err != nil {
			return err
		}
		if h.exists("post-checkout") {
			old := st.Current
			if old.IsZero() {
				old = st.Expected
			}
			h.dir = root
			if h.run(ctx, "post-checkout", nil, nil, old.String(), st.Expected.String(), "1") != 0 {
				return errSubmodulePostCheckout
			}
		}
	}
	if o.RecurseSubmodules == gogit.NoRecurseSubmodules {
		return nil
	}
	nested, err := wt.Submodules()
	if err != nil {
		return err
	}
	below := *o
	below.RecurseSubmodules--
	hookFailed := false
	for _, s := range nested {
		if err := updateSubmodule(ctx, s, &below); err != nil {
			if errors.Is(err, errSubmodulePostCheckout) {
				hookFailed = true
				continue
			}
			return fmt.Errorf("%s: %w", s.Config().Path, err)
		}
	}
	if hookFailed {
		return errSubmodulePostCheckout
	}
	return nil
}

// relinkSubmodule gives the folder of a submodule that was deinitialized its
// .git file back. Its old index lists files that are gone, so it goes too.
func relinkSubmodule(repo *gogit.Repository, dir string) error {
	dotgit := filepath.Join(dir, ".git")
	if _, err := os.Lstat(dotgit); !os.IsNotExist(err) {
		return err
	}
	store, ok := repo.Storer.(*filesystem.Storage)
	if !ok {
		return errors.New("its repository is not on disk")
	}
	gitDir := store.Filesystem().Root()
	rel, err := filepath.Rel(dir, gitDir)
	if err != nil {
		return err
	}
	if err := os.Remove(filepath.Join(gitDir, "index")); err != nil && !os.IsNotExist(err) {
		return err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	return os.WriteFile(dotgit, []byte("gitdir: "+filepath.ToSlash(rel)+"\n"), 0o644)
}

// SubmoduleShell runs the command of `submodule foreach` in dir with env
// added to the process environment, and returns what it wrote and its exit
// status. git hands that command to a shell; this package has none, so the
// embedder that is a shell sets it (bashy does, at init). While it is nil,
// foreach returns ErrUnsupported.
var SubmoduleShell func(ctx context.Context, dir, script string, env []string) (stdout, stderr string, exit int, err error)

// nativeSubmoduleForeach serves `submodule foreach [--quiet] [--recursive]
// COMMAND` as git-submodule(1) describes it: COMMAND runs in each checked-out
// submodule, in path order, with $name, $sm_path, $displaypath, $sha1
// and $toplevel set. A submodule that is not checked out is skipped. A
// non-zero status stops the walk.
func nativeSubmoduleForeach(ctx context.Context, dir string, args []string, quiet bool) (*ExecResult, error) {
	recursive := false
	for len(args) > 0 && strings.HasPrefix(args[0], "-") {
		switch args[0] {
		case "--quiet", "-q":
			quiet = true
		case "--recursive":
			recursive = true
		case "--":
			args = args[1:]
			goto parsed
		default:
			return nil, ErrUnsupported
		}
		args = args[1:]
	}
parsed:
	if len(args) == 0 || SubmoduleShell == nil {
		return nil, ErrUnsupported
	}
	script := args[0]
	if len(args) > 1 {
		quoted := make([]string, len(args))
		for i, a := range args {
			quoted[i] = "'" + strings.ReplaceAll(a, "'", `'\''`) + "'"
		}
		script = strings.Join(quoted, " ")
	}
	repo, err := openRepo(dir)
	if err != nil {
		return &ExecResult{Stderr: "fatal: not a git repository (or any of the parent directories): .git\n", ExitCode: 128}, nil
	}
	wt, err := repo.Worktree()
	if err != nil {
		return &ExecResult{Stderr: "fatal: this operation must be run in a work tree\n", ExitCode: 128}, nil
	}
	var out, errOut strings.Builder
	code, err := submoduleForeachIn(ctx, wt.Filesystem.Root(), "", script, quiet, recursive, &out, &errOut)
	if err != nil {
		return nil, err
	}
	return &ExecResult{Stdout: out.String(), Stderr: errOut.String(), ExitCode: code}, nil
}

func submoduleForeachIn(ctx context.Context, top, prefix, script string, quiet, recursive bool, out, errOut *strings.Builder) (int, error) {
	repo, err := openLinkedAt(top, false)
	if err != nil {
		return 0, fmt.Errorf("git submodule foreach: open %s: %w", top, err)
	}
	wt, err := repo.Worktree()
	if err != nil {
		return 0, err
	}
	subs, err := wt.Submodules()
	if err != nil {
		return 0, fmt.Errorf("git submodule foreach: read .gitmodules: %w", err)
	}
	// git walks the index, which is sorted by path; go-git returns map order.
	sort.Slice(subs, func(i, j int) bool { return subs[i].Config().Path < subs[j].Config().Path })
	for _, sub := range subs {
		st, err := sub.Status()
		if err != nil || st.Current.IsZero() {
			continue // not checked out: git skips it too
		}
		cfg := sub.Config()
		display := prefix + cfg.Path
		subDir := filepath.Join(top, filepath.FromSlash(cfg.Path))
		if err := checkRepositoryOwner(ctx, subDir, false); err != nil {
			return 128, err
		}
		if !quiet {
			fmt.Fprintf(out, "Entering '%s'\n", display)
		}
		env := []string{
			"name=" + cfg.Name,
			"sm_path=" + cfg.Path,
			"displaypath=" + display,
			"sha1=" + st.Expected.String(),
			"toplevel=" + top,
		}
		so, se, code, err := SubmoduleShell(ctx, subDir, script, env)
		out.WriteString(so)
		errOut.WriteString(se)
		if err != nil {
			return 0, fmt.Errorf("git submodule foreach: run the command in %s: %w", display, err)
		}
		if code != 0 {
			fmt.Fprintf(errOut, "fatal: run_command returned non-zero status for %s\n.\n", display)
			return 128, nil
		}
		if recursive {
			if code, err := submoduleForeachIn(ctx, subDir, display+"/", script, quiet, recursive, out, errOut); err != nil || code != 0 {
				return code, err
			}
		}
	}
	return 0, nil
}

// nativeSubmoduleStatus serves `submodule status [--cached] [--recursive]
// [--] [PATH...]` as git-submodule(1) describes it: one line per submodule,
// "-" when it is not checked out, "+" when its checkout is not the commit
// the superproject records, a space otherwise; then the commit, the path
// and, for a checked-out submodule, the `git describe` of that commit.
func nativeSubmoduleStatus(dir string, args []string, quiet bool) (*ExecResult, error) {
	cached, recursive, dashdash := false, false, false
	var paths []string
	for _, a := range args {
		switch {
		case dashdash:
			paths = append(paths, strings.TrimSuffix(a, "/"))
		case a == "--":
			dashdash = true
		case a == "--cached":
			cached = true
		case a == "--recursive":
			recursive = true
		case a == "--quiet" || a == "-q":
			quiet = true
		case strings.HasPrefix(a, "-"):
			return nil, ErrUnsupported
		default:
			paths = append(paths, strings.TrimSuffix(a, "/"))
		}
	}
	repo, err := openRepo(dir)
	if err != nil {
		return &ExecResult{Stderr: "fatal: not a git repository (or any of the parent directories): .git\n", ExitCode: 128}, nil
	}
	wt, err := repo.Worktree()
	if err != nil {
		return &ExecResult{Stderr: "fatal: this operation must be run in a work tree\n", ExitCode: 128}, nil
	}
	top := wt.Filesystem.Root()
	// git prints paths relative to where it runs; only the top is served.
	if rel := filepath.ToSlash(relToRepoRoot(top, dir, ".")); rel != "." && rel != "" {
		return nil, ErrUnsupported
	}
	var out strings.Builder
	if err := submoduleStatusIn(top, "", paths, cached, recursive, &out); err != nil {
		var miss *errSubmodulePathspec
		if errors.As(err, &miss) {
			return &ExecResult{Stderr: fmt.Sprintf("error: pathspec '%s' did not match any file(s) known to git\n", miss.path), ExitCode: 1}, nil
		}
		return nil, err
	}
	if quiet {
		return &ExecResult{}, nil
	}
	return &ExecResult{Stdout: out.String()}, nil
}

type errSubmodulePathspec struct{ path string }

func (e *errSubmodulePathspec) Error() string { return "pathspec " + e.path }

func submoduleStatusIn(top, prefix string, paths []string, cached, recursive bool, out *strings.Builder) error {
	repo, err := openLinkedAt(top, false)
	if err != nil {
		return fmt.Errorf("git submodule status: open %s: %w", top, err)
	}
	wt, err := repo.Worktree()
	if err != nil {
		return err
	}
	subs, err := wt.Submodules()
	if err != nil {
		return fmt.Errorf("git submodule status: read .gitmodules: %w", err)
	}
	sort.Slice(subs, func(i, j int) bool { return subs[i].Config().Path < subs[j].Config().Path })
	want, matched := map[string]bool{}, map[string]bool{}
	for _, p := range paths {
		want[p] = true
	}
	for _, sub := range subs {
		p := sub.Config().Path
		if len(want) > 0 && !want[p] {
			continue
		}
		matched[p] = true
		st, err := sub.Status()
		if err != nil {
			return fmt.Errorf("git submodule status: %s: %w", p, err)
		}
		display := prefix + p
		if st.Current.IsZero() {
			fmt.Fprintf(out, "-%s %s\n", st.Expected, display)
			continue
		}
		state, id := " ", st.Expected
		if st.Current != st.Expected {
			state = "+"
			if !cached {
				id = st.Current
			}
		}
		subDir := filepath.Join(top, filepath.FromSlash(p))
		subRepo, err := openLinked(subDir, false)
		if err != nil {
			return fmt.Errorf("git submodule status: open %s: %w", display, err)
		}
		name, err := submoduleRevName(subRepo, id)
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "%s%s %s (%s)\n", state, id, display, name)
		if recursive {
			if err := submoduleStatusIn(subDir, display+"/", nil, cached, recursive, out); err != nil {
				return err
			}
		}
	}
	for _, p := range paths {
		if !matched[p] {
			return &errSubmodulePathspec{p}
		}
	}
	return nil
}
