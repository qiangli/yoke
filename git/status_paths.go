package git

import (
	"errors"
	"fmt"
	"strings"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
)

func statusMatches(specs []string, name string) bool {
	for _, spec := range specs {
		if pathspecItemMatch(spec, name) != psMatchNone {
			return true
		}
	}
	return len(specs) == 0
}

// longPathStatus renders the same filtered paths as short status. A path
// with changes in both columns belongs in both sections.
func longPathStatus(repo *gogit.Repository, ps *porcelainState, others []string, display func(string) string, hideUntracked bool, ignoredPaths ...[]string) (*ExecResult, error) {
	head, err := repo.Reference(plumbing.HEAD, false)
	if err != nil || head.Type() != plumbing.SymbolicReference {
		return nil, ErrUnsupported
	}
	var b strings.Builder
	branch := head.Target().Short()
	fmt.Fprintf(&b, "On branch %s\n", branch)
	tip, err := repo.Head()
	unborn := errors.Is(err, plumbing.ErrReferenceNotFound)
	if unborn {
		b.WriteString("\nNo commits yet\n\n")
	} else if err != nil {
		return nil, ErrUnsupported
	} else if err := statusUpstream(&b, repo, branch, tip.Hash()); err != nil {
		return nil, err
	}

	var staged, unstaged strings.Builder
	deleted := false
	labels := map[byte]string{'A': "new file:", 'M': "modified:", 'D': "deleted:", 'T': "typechange:"}
	for _, name := range ps.sortedTracked() {
		xy := ps.tracked[name]
		for col, dst := range []*strings.Builder{&staged, &unstaged} {
			if xy[col] == ' ' {
				continue
			}
			label, ok := labels[xy[col]]
			if !ok {
				return nil, ErrUnsupported
			}
			fmt.Fprintf(dst, "\t%-12s%s\n", label, display(name))
		}
		deleted = deleted || xy[1] == 'D'
	}
	if staged.Len() > 0 {
		b.WriteString("Changes to be committed:\n")
		if unborn {
			b.WriteString("  (use \"git rm --cached <file>...\" to unstage)\n")
		} else {
			b.WriteString("  (use \"git restore --staged <file>...\" to unstage)\n")
		}
		b.WriteString(staged.String() + "\n")
	}
	if unstaged.Len() > 0 {
		b.WriteString("Changes not staged for commit:\n")
		add := "add"
		if deleted {
			add = "add/rm"
		}
		fmt.Fprintf(&b, "  (use \"git %s <file>...\" to update what will be committed)\n", add)
		if !unborn {
			b.WriteString("  (use \"git restore <file>...\" to discard changes in working directory)\n")
		}
		b.WriteString(unstaged.String() + "\n")
	}
	if len(others) > 0 {
		b.WriteString("Untracked files:\n  (use \"git add <file>...\" to include in what will be committed)\n")
		for _, p := range others {
			fmt.Fprintf(&b, "\t%s\n", display(p))
		}
		b.WriteByte('\n')
	}
	var ignored []string
	if len(ignoredPaths) > 0 {
		ignored = ignoredPaths[0]
	}
	if len(ignored) > 0 {
		b.WriteString("Ignored files:\n  (use \"git add -f <file>...\" to include in what will be committed)\n")
		for _, p := range ignored {
			fmt.Fprintf(&b, "\t%s\n", display(p))
		}
		b.WriteByte('\n')
	}
	switch {
	case staged.Len() > 0:
		if hideUntracked {
			b.WriteString("Untracked files not listed (use -u option to show untracked files)\n")
		}
	case unstaged.Len() > 0:
		b.WriteString("no changes added to commit (use \"git add\" and/or \"git commit -a\")\n")
	case len(others) > 0:
		b.WriteString("nothing added to commit but untracked files present (use \"git add\" to track)\n")
	case hideUntracked:
		b.WriteString("nothing to commit (use -u to show untracked files)\n")
	case unborn:
		b.WriteString("nothing to commit (create/copy files and use \"git add\" to track)\n")
	default:
		b.WriteString("nothing to commit, working tree clean\n")
	}
	return &ExecResult{Stdout: b.String()}, nil
}

func statusUpstream(b *strings.Builder, repo *gogit.Repository, branch string, tip plumbing.Hash) error {
	cfg, err := repo.Config()
	if err != nil {
		return err
	}
	br := cfg.Branches[branch]
	if br == nil || br.Merge == "" || br.Remote == "" {
		return nil
	}
	ref := br.Merge
	if br.Remote != "." {
		ref = plumbing.NewRemoteReferenceName(br.Remote, br.Merge.Short())
	}
	up, err := repo.Reference(ref, true)
	if errors.Is(err, plumbing.ErrReferenceNotFound) {
		fmt.Fprintf(b, "Your branch is based on '%s', but the upstream is gone.\n  (use \"git branch --unset-upstream\" to fixup)\n\n", ref.Short())
		return nil
	}
	if err != nil {
		return err
	}
	ahead, behind, err := trackingCounts(repo, tip, up.Hash())
	if err != nil {
		return err
	}
	plural := "s"
	if ahead+behind == 1 {
		plural = ""
	}
	switch {
	case ahead > 0 && behind > 0:
		fmt.Fprintf(b, "Your branch and '%s' have diverged,\nand have %d and %d different commits each, respectively.\n  (use \"git pull\" if you want to integrate the remote branch with yours)\n\n", ref.Short(), ahead, behind)
	case ahead > 0:
		fmt.Fprintf(b, "Your branch is ahead of '%s' by %d commit%s.\n  (use \"git push\" to publish your local commits)\n\n", ref.Short(), ahead, plural)
	case behind > 0:
		fmt.Fprintf(b, "Your branch is behind '%s' by %d commit%s, and can be fast-forwarded.\n  (use \"git pull\" to update your local branch)\n\n", ref.Short(), behind, plural)
	default:
		fmt.Fprintf(b, "Your branch is up to date with '%s'.\n\n", ref.Short())
	}
	return nil
}
