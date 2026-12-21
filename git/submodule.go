package git

import (
	"context"
	"fmt"
	"strings"

	gogit "github.com/go-git/go-git/v5"
)

// nativeSubmodule serves `submodule update --init [--recursive] [--] [PATH...]`:
// each selected submodule is cloned from its configured URL and checked out at
// the commit the superproject pins (Sprint 227: building the stack needs yoke's
// source submodules without a host git). --recursive does the same for the
// submodules of each submodule; it is the form a bootstrap script writes, and
// refusing it stopped a source build on a host whose only git is this one
// (todo b0f81504). Other forms return ErrUnsupported.
func nativeSubmodule(_ context.Context, dir string, args []string) (*ExecResult, error) {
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
		if err := sub.Update(opts); err != nil {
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
	return &ExecResult{Stdout: out.String()}, nil
}
