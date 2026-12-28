package git

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
)

func statusMatches(specs []string, name string) bool {
	for _, spec := range specs {
		if pathspecItemMatch(spec, name) != psMatchNone {
			return true
		}
	}
	return len(specs) == 0
}

type longStatusOptions struct {
	hideUntracked, hints bool
	diffIgnore           string
	ignored              []string
	renames              map[string]string
}

func enabledStatusBool(value string) bool {
	switch value {
	case "true", "yes", "on", "1":
		return true
	}
	return false
}

func disabledStatusBool(value string) bool {
	switch value {
	case "false", "no", "off", "0":
		return true
	}
	return false
}

func longPathStatus(repo *gogit.Repository, root string, ps *porcelainState, others []string, display func(string) string, opts longStatusOptions) (*ExecResult, error) {
	head, err := repo.Reference(plumbing.HEAD, false)
	if err != nil {
		return nil, ErrUnsupported
	}
	admin, err := resolveGitDir(root)
	if err != nil {
		return nil, err
	}
	for _, name := range []string{"rebase-merge", "rebase-apply", "BISECT_LOG"} {
		if _, err := os.Lstat(filepath.Join(admin, name)); !os.IsNotExist(err) {
			return nil, ErrUnsupported
		}
	}
	var b strings.Builder
	tip, err := repo.Head()
	unborn := errors.Is(err, plumbing.ErrReferenceNotFound)
	if err != nil && !unborn {
		return nil, ErrUnsupported
	}
	if head.Type() == plumbing.SymbolicReference {
		branch := head.Target().Short()
		fmt.Fprintf(&b, "On branch %s\n", branch)
		if unborn {
			b.WriteString("\nNo commits yet\n\n")
		} else if err := statusUpstream(&b, repo, branch, tip.Hash(), opts.hints); err != nil {
			return nil, err
		}
	} else if err := detachedStatus(&b, repo, admin, head.Hash()); err != nil {
		return nil, err
	}

	var staged, unstaged, unmerged strings.Builder
	deleted, conflictDeleted, dirtySubmodule := false, false, false
	gitlinks := map[string]bool{}
	for _, e := range ps.idx.Entries {
		if e.Stage == 0 && e.Mode == filemode.Submodule {
			gitlinks[e.Name] = true
		}
	}
	labels := map[byte]string{'A': "new file:", 'M': "modified:", 'D': "deleted:", 'T': "typechange:", 'R': "renamed:", 'm': "modified:", '?': "modified:"}
	conflicts := map[string]string{
		"DD": "both deleted:", "AU": "added by us:", "UD": "deleted by them:",
		"UA": "added by them:", "DU": "deleted by us:", "AA": "both added:", "UU": "both modified:",
	}
	for _, name := range ps.sortedTracked() {
		xy := ps.tracked[name]
		if label, ok := conflicts[string(xy[:])]; ok {
			fmt.Fprintf(&unmerged, "\t%-17s%s\n", label, display(name))
			conflictDeleted = conflictDeleted || xy[0] == 'D' || xy[1] == 'D'
			continue
		}
		for col, dst := range []*strings.Builder{&staged, &unstaged} {
			if xy[col] == ' ' {
				continue
			}
			label, ok := labels[xy[col]]
			if !ok {
				return nil, ErrUnsupported
			}
			shown := display(name)
			if col == 0 && xy[0] == 'R' {
				shown = display(opts.renames[name]) + " -> " + shown
			}
			if col == 1 && gitlinks[name] && strings.ContainsRune("Mm?", rune(xy[col])) {
				var notes []string
				if xy[col] == 'M' {
					notes = append(notes, "new commits")
				}
				ignore := opts.diffIgnore
				if ignore == "" {
					ignore = submoduleIgnoreMode(repo, root, name)
				}
				var modified, untracked bool
				if ignore != "all" && ignore != "dirty" {
					modified, untracked = submoduleContent(filepath.Join(root, filepath.FromSlash(name)))
					if ignore == "untracked" || opts.hideUntracked {
						untracked = false
					}
				}
				if modified {
					notes = append(notes, "modified content")
				}
				if untracked {
					notes = append(notes, "untracked content")
				}
				dirtySubmodule = dirtySubmodule || modified || untracked
				if len(notes) != 0 {
					shown += " (" + strings.Join(notes, ", ") + ")"
				}
			}
			fmt.Fprintf(dst, "\t%-12s%s\n", label, shown)
		}
		deleted = deleted || xy[1] == 'D'
	}
	operation, err := longStatusOperation(&b, repo, admin, unmerged.Len() != 0, opts.hints)
	if err != nil {
		return nil, err
	}
	hint := func(text string) {
		if opts.hints {
			b.WriteString(text)
		}
	}
	if staged.Len() > 0 {
		b.WriteString("Changes to be committed:\n")
		if unborn {
			hint("  (use \"git rm --cached <file>...\" to unstage)\n")
		} else if operation != "merge" && operation != "cherry-pick" {
			hint("  (use \"git restore --staged <file>...\" to unstage)\n")
		}
		b.WriteString(staged.String() + "\n")
	}
	if unmerged.Len() > 0 {
		b.WriteString("Unmerged paths:\n")
		if operation != "merge" && operation != "cherry-pick" {
			hint("  (use \"git restore --staged <file>...\" to unstage)\n")
		}
		if conflictDeleted {
			hint("  (use \"git add/rm <file>...\" as appropriate to mark resolution)\n")
		} else {
			hint("  (use \"git add <file>...\" to mark resolution)\n")
		}
		b.WriteString(unmerged.String() + "\n")
	}
	if unstaged.Len() > 0 {
		b.WriteString("Changes not staged for commit:\n")
		add := "add"
		if deleted {
			add = "add/rm"
		}
		hint(fmt.Sprintf("  (use \"git %s <file>...\" to update what will be committed)\n", add))
		hint("  (use \"git restore <file>...\" to discard changes in working directory)\n")
		if dirtySubmodule {
			hint("  (commit or discard the untracked or modified content in submodules)\n")
		}
		b.WriteString(unstaged.String() + "\n")
	}
	if len(others) > 0 {
		b.WriteString("Untracked files:\n")
		hint("  (use \"git add <file>...\" to include in what will be committed)\n")
		for _, p := range others {
			fmt.Fprintf(&b, "\t%s\n", display(p))
		}
		b.WriteByte('\n')
	}
	if len(opts.ignored) > 0 {
		b.WriteString("Ignored files:\n")
		hint("  (use \"git add -f <file>...\" to include in what will be committed)\n")
		for _, p := range opts.ignored {
			fmt.Fprintf(&b, "\t%s\n", display(p))
		}
		b.WriteByte('\n')
	}
	switch {
	case staged.Len() > 0:
		if opts.hideUntracked {
			b.WriteString("Untracked files not listed")
			hint(" (use -u option to show untracked files)")
			b.WriteByte('\n')
		}
	case operation == "merge" && unmerged.Len() == 0:
	case unstaged.Len() > 0 || unmerged.Len() > 0:
		b.WriteString("no changes added to commit")
		hint(" (use \"git add\" and/or \"git commit -a\")")
		b.WriteByte('\n')
	case len(others) > 0:
		b.WriteString("nothing added to commit but untracked files present")
		hint(" (use \"git add\" to track)")
		b.WriteByte('\n')
	case unborn:
		b.WriteString("nothing to commit")
		hint(" (create/copy files and use \"git add\" to track)")
		b.WriteByte('\n')
	case opts.hideUntracked:
		b.WriteString("nothing to commit")
		hint(" (use -u to show untracked files)")
		b.WriteByte('\n')
	default:
		b.WriteString("nothing to commit, working tree clean\n")
	}
	return &ExecResult{Stdout: b.String()}, nil
}

func detachedStatus(b *strings.Builder, repo *gogit.Repository, admin string, head plumbing.Hash) error {
	data, err := os.ReadFile(filepath.Join(admin, "logs", "HEAD"))
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	var latestCheckout bool
	lines := strings.Split(string(data), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		fields, msg, _ := strings.Cut(lines[i], "\t")
		move, ok := strings.CutPrefix(msg, "checkout: moving from ")
		_, dest, found := strings.Cut(move, " to ")
		parts := strings.Fields(fields)
		if !ok || !found || len(parts) < 2 {
			continue
		}
		at := plumbing.NewHash(parts[1])
		if dest == "HEAD" && parts[0] == parts[1] {
			latestCheckout = true
			continue
		}
		return writeDetachedStatus(b, repo, head, at, dest)
	}
	if latestCheckout {
		return writeDetachedStatus(b, repo, head, head, "")
	}
	b.WriteString("Not currently on any branch.\n")
	return nil
}

func writeDetachedStatus(b *strings.Builder, repo *gogit.Repository, head, at plumbing.Hash, dest string) error {
	label := ""
	for _, namespace := range []string{"refs/tags/", "refs/heads/", "refs/remotes/"} {
		name := dest
		if !strings.HasPrefix(dest, namespace) {
			name = namespace + dest
		}
		ref := plumbing.ReferenceName(name)
		if _, err := repo.Reference(ref, true); err == nil {
			if commit, err := writeCommitTarget(repo, name); err == nil && commit.Hash == at {
				label = strings.TrimPrefix(strings.TrimPrefix(name, "refs/tags/"), "refs/remotes/")
				break
			}
		}
	}
	if label == "" {
		abbr, err := newAbbreviator(repo)
		if err != nil {
			return err
		}
		label = abbr.abbrev(at, 0)
	}

	where := "at"
	if head != at {
		where = "from"
	}
	fmt.Fprintf(b, "HEAD detached %s %s\n", where, label)
	return nil
}

func longStatusOperation(b *strings.Builder, repo *gogit.Repository, admin string, unmerged, hints bool) (string, error) {
	if _, err := os.Stat(filepath.Join(admin, "MERGE_HEAD")); err == nil {
		if unmerged {
			b.WriteString("You have unmerged paths.\n")
			if hints {
				b.WriteString("  (fix conflicts and run \"git commit\")\n  (use \"git merge --abort\" to abort the merge)\n")
			}
		} else {
			b.WriteString("All conflicts fixed but you are still merging.\n")
			if hints {
				b.WriteString("  (use \"git commit\" to conclude merge)\n")
			}
		}
		b.WriteByte('\n')
		return "merge", nil
	} else if !os.IsNotExist(err) {
		return "", err
	}
	for _, op := range []struct{ file, verb, action string }{
		{"CHERRY_PICK_HEAD", "cherry-pick", "cherry-picking"},
		{"REVERT_HEAD", "revert", "reverting"},
	} {
		data, err := os.ReadFile(filepath.Join(admin, op.file))
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return "", err
		}
		abbr, err := newAbbreviator(repo)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(b, "You are currently %s commit %s.\n", op.action, abbr.abbrev(plumbing.NewHash(strings.TrimSpace(string(data))), 0))
		if hints {
			if unmerged {
				fmt.Fprintf(b, "  (fix conflicts and run \"git %s --continue\")\n", op.verb)
			} else {
				fmt.Fprintf(b, "  (all conflicts fixed: run \"git %s --continue\")\n", op.verb)
			}
			fmt.Fprintf(b, "  (use \"git %s --skip\" to skip this patch)\n", op.verb)
			fmt.Fprintf(b, "  (use \"git %s --abort\" to cancel the %s operation)\n", op.verb, op.verb)
		}
		b.WriteByte('\n')
		return op.verb, nil
	}
	return "", nil
}

func statusUpstream(b *strings.Builder, repo *gogit.Repository, branch string, tip plumbing.Hash, hints bool) error {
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
		fmt.Fprintf(b, "Your branch is based on '%s', but the upstream is gone.\n", ref.Short())
		if hints {
			b.WriteString("  (use \"git branch --unset-upstream\" to fixup)\n")
		}
		b.WriteByte('\n')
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
	var hint string
	switch {
	case ahead > 0 && behind > 0:
		fmt.Fprintf(b, "Your branch and '%s' have diverged,\nand have %d and %d different commits each, respectively.\n", ref.Short(), ahead, behind)
		hint = "  (use \"git pull\" if you want to integrate the remote branch with yours)\n"
	case ahead > 0:
		fmt.Fprintf(b, "Your branch is ahead of '%s' by %d commit%s.\n", ref.Short(), ahead, plural)
		hint = "  (use \"git push\" to publish your local commits)\n"
	case behind > 0:
		fmt.Fprintf(b, "Your branch is behind '%s' by %d commit%s, and can be fast-forwarded.\n", ref.Short(), behind, plural)
		hint = "  (use \"git pull\" to update your local branch)\n"
	default:
		fmt.Fprintf(b, "Your branch is up to date with '%s'.\n", ref.Short())
	}
	if hints {
		b.WriteString(hint)
	}
	b.WriteByte('\n')
	return nil
}

func commitNoChanges(repo *gogit.Repository, wt *gogit.Worktree, dir string) (*ExecResult, error) {
	ps, err := loadPorcelainState(repo, wt)
	if err != nil || ps.unsupported != "" {
		return nil, ErrUnsupported
	}
	prefix := relToRepoRoot(wt.Filesystem.Root(), dir, ".")
	display := func(name string) string {
		rel, err := filepath.Rel(prefix, name)
		if err == nil {
			if strings.HasSuffix(name, "/") {
				rel += "/"
			}
			name = filepath.ToSlash(rel)
		}
		return quotePath(name, false)
	}
	res, err := longPathStatus(repo, wt.Filesystem.Root(), ps, ps.collapsedUntracked(), display, longStatusOptions{hints: true})
	if res != nil {
		res.ExitCode = 1
	}
	return res, err
}
