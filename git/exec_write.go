package git

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/format/diff"
	"github.com/go-git/go-git/v5/plumbing/object"
)

// nativePush implements "git push" via go-git.
func nativePush(_ context.Context, dir string, args []string) (*ExecResult, error) {
	repo, err := openRepo(dir)
	if err != nil {
		return nil, ErrUnsupported
	}

	opts := &gogit.PushOptions{}

	var remote string
	var refSpec string
	var deletes []string // remote branch names to delete ("--delete" or ":<branch>")
	deleteMode := false
	setUpstream := false
	forceWithLease := false

	for i := 0; i < len(args); i++ {
		switch {
		case args[i] == "-u" || args[i] == "--set-upstream":
			setUpstream = true
		case args[i] == "--force-with-lease":
			forceWithLease = true
		case args[i] == "--force" || args[i] == "-f":
			opts.Force = true
		case args[i] == "--delete" || args[i] == "-d":
			deleteMode = true
		// Host git shape: the first positional is always the remote,
		// wherever flags sit; later ones are the refspec (exactly one)
		// or, under --delete, branches to delete.
		case !strings.HasPrefix(args[i], "-"):
			if strings.HasPrefix(args[i], ":") {
				name := strings.TrimPrefix(args[i], ":")
				if name == "" {
					return nil, ErrUnsupported
				}
				deletes = append(deletes, name)
			} else if remote == "" {
				remote = args[i]
			} else if deleteMode {
				deletes = append(deletes, args[i])
			} else if refSpec == "" {
				refSpec = args[i]
			} else {
				return nil, ErrUnsupported
			}
		default:
			return nil, ErrUnsupported
		}
	}

	// A ":<branch>" refspec always means delete, with or without --delete.
	// A lone positional under --delete is the remote (host git: "--delete
	// doesn't make sense without any refs"), never an implied branch.
	if deleteMode && len(deletes) == 0 {
		return &ExecResult{
			Stderr:   "fatal: --delete doesn't make sense without any refs\n",
			ExitCode: 128,
		}, nil
	}

	if remote != "" {
		opts.RemoteName = remote
	} else {
		opts.RemoteName = "origin"
	}

	if forceWithLease {
		opts.ForceWithLease = &gogit.ForceWithLease{}
	}

	upstreamBranch := ""
	if len(deletes) > 0 {
		for _, name := range deletes {
			dst := name
			if !strings.Contains(dst, "refs/") {
				dst = "refs/heads/" + dst
			}
			opts.RefSpecs = append(opts.RefSpecs, config.RefSpec(":"+dst))
		}
	} else if refSpec != "" {
		// A bare name means the same-named branch; a full ref or
		// refspec passes through (colon-less refs normalize to
		// ref:ref, the `push <remote> <ref>` shorthand) — otherwise
		// tag pushes land under a mangled refs/heads/refs/tags/…
		// path (caught by sdlc idempotency through the S252.6 door).
		var spec config.RefSpec
		switch {
		case refSpec == "HEAD":
			head, err := repo.Head()
			if err != nil {
				return nil, ErrUnsupported
			}
			if !head.Name().IsBranch() {
				return &ExecResult{
					Stderr:   fmt.Sprintf("fatal: HEAD is detached; to push to a named branch run:\n\n    git push %s HEAD:refs/heads/<name-of-remote-branch>\n", opts.RemoteName),
					ExitCode: 128,
				}, nil
			}
			branchName := head.Name().Short()
			upstreamBranch = branchName
			spec = config.RefSpec(fmt.Sprintf("refs/heads/%s:refs/heads/%s", branchName, branchName))
		case strings.Contains(refSpec, ":"):
			spec = config.RefSpec(refSpec)
		case strings.Contains(refSpec, "refs/"):
			spec = config.RefSpec(refSpec + ":" + refSpec)
		default:
			upstreamBranch = refSpec
			spec = config.RefSpec(fmt.Sprintf("refs/heads/%s:refs/heads/%s", refSpec, refSpec))
		}
		opts.RefSpecs = []config.RefSpec{spec}
	} else {
		// Push current branch
		head, err := repo.Head()
		if err != nil {
			return nil, ErrUnsupported
		}
		if !head.Name().IsBranch() {
			return nil, ErrUnsupported
		}
		branchName := head.Name().Short()
		spec := config.RefSpec(fmt.Sprintf("refs/heads/%s:refs/heads/%s", branchName, branchName))
		opts.RefSpecs = []config.RefSpec{spec}
	}

	err = pushWithHelper(repo, dir, opts)
	if err != nil {
		if err == gogit.NoErrAlreadyUpToDate {
			return &ExecResult{Stdout: "Everything up-to-date\n"}, nil
		}
		return nil, ErrUnsupported
	}

	if len(deletes) > 0 {
		var b strings.Builder
		b.WriteString("To " + opts.RemoteName + "\n")
		for _, name := range deletes {
			short := name
			if strings.HasPrefix(short, "refs/heads/") {
				short = strings.TrimPrefix(short, "refs/heads/")
			}
			b.WriteString(" - [deleted]         " + short + "\n")
		}
		return &ExecResult{Stderr: b.String()}, nil
	}

	// Set upstream tracking if requested
	if setUpstream && upstreamBranch != "" {
		cfg, err := repo.Config()
		if err == nil {
			cfg.Branches[upstreamBranch] = &config.Branch{
				Name:   upstreamBranch,
				Remote: opts.RemoteName,
				Merge:  plumbing.NewBranchReferenceName(upstreamBranch),
			}
			_ = repo.SetConfig(cfg)
		}
	}

	return &ExecResult{Stdout: ""}, nil
}

// nativeCherryPick implements "git cherry-pick <commit>" via go-git.
// Only supports single commit cherry-pick with no conflicts.
func nativeCherryPick(ctx context.Context, dir string, args []string) (*ExecResult, error) {
	if len(args) == 0 {
		return nil, ErrUnsupported
	}

	// Reject flags
	for _, arg := range args {
		if strings.HasPrefix(arg, "-") {
			return nil, ErrUnsupported
		}
	}

	repo, err := openRepo(dir)
	if err != nil {
		return nil, ErrUnsupported
	}

	// Resolve commit hash
	hash, err := repo.ResolveRevision(plumbing.Revision(args[0]))
	if err != nil {
		return nil, ErrUnsupported
	}

	commit, err := repo.CommitObject(*hash)
	if err != nil {
		return nil, ErrUnsupported
	}

	_, committer, err := commitIdentities(ctx, repo)
	if err != nil {
		return &ExecResult{Stderr: fmt.Sprintf("fatal: %v\n", err), ExitCode: 128}, nil
	}

	// Must have exactly one parent for simple cherry-pick
	if commit.NumParents() != 1 {
		return nil, ErrUnsupported
	}

	parent, err := commit.Parent(0)
	if err != nil {
		return nil, ErrUnsupported
	}

	// Get patch between parent and commit
	patch, err := parent.Patch(commit)
	if err != nil {
		return nil, ErrUnsupported
	}

	// Apply patch to worktree
	wt, err := repo.Worktree()
	if err != nil {
		return nil, ErrUnsupported
	}

	if patch.String() == "" {
		// Empty patch, nothing to do
		return &ExecResult{Stdout: ""}, nil
	}

	// Refuse when the worktree/index has any uncommitted or staged changes,
	// rather than overwriting or sweeping them into the cherry-pick commit.
	if st, serr := worktreeStatus(wt); serr != nil || !st.IsClean() {
		return nil, ErrUnsupported
	}

	// All-or-nothing: plan first so a conflict writes nothing.
	plans, err := planPatchApplication(repo, wt.Filesystem.Root(), patch)
	if res, ok := unsafePathResult(err); ok {
		return res, nil
	} else if err != nil {
		return nil, ErrUnsupported
	}
	if err := writePatchPlans(wt, wt.Filesystem.Root(), plans); err != nil {
		return nil, ErrUnsupported
	}

	// The author and the author's date stay; who picks is the committer.
	_, err = wt.Commit(commit.Message, &gogit.CommitOptions{Author: &commit.Author, Committer: committer})
	if err != nil {
		return nil, ErrUnsupported
	}

	return &ExecResult{Stdout: ""}, nil
}

// nativeRevert implements "git revert [--no-edit] [-n|--no-commit]
// <commit>" via go-git: reverse-apply a single-parent commit, stage, and
// commit with the conventional Revert message. Conflicts (a chunk that no
// longer applies) return ErrUnsupported with the tree untouched — the
// all-or-nothing contract shared with cherry-pick. Sequencer flags
// (--continue/--abort/--skip), -m (merges), and multi-commit reverts stay
// loud ErrUnsupported.
func nativeRevert(ctx context.Context, dir string, args []string) (*ExecResult, error) {
	noCommit := false
	var positionals []string
	for _, arg := range args {
		switch arg {
		case "--no-edit":
			// Non-interactive tier: no editor exists, both forms commit.
		case "-n", "--no-commit":
			noCommit = true
		default:
			if strings.HasPrefix(arg, "-") {
				return nil, ErrUnsupported
			}
			positionals = append(positionals, arg)
		}
	}
	if len(positionals) != 1 {
		return nil, ErrUnsupported
	}

	repo, err := openRepo(dir)
	if err != nil {
		return nil, ErrUnsupported
	}

	author, committer, err := commitIdentities(ctx, repo)
	if err != nil {
		return &ExecResult{Stderr: fmt.Sprintf("fatal: %v\n", err), ExitCode: 128}, nil
	}

	hash, err := repo.ResolveRevision(plumbing.Revision(positionals[0]))
	if err != nil {
		return nil, ErrUnsupported
	}
	commit, err := repo.CommitObject(*hash)
	if err != nil {
		return nil, ErrUnsupported
	}
	if commit.NumParents() != 1 {
		return nil, ErrUnsupported
	}
	parent, err := commit.Parent(0)
	if err != nil {
		return nil, ErrUnsupported
	}

	// The reverse patch: commit → parent.
	patch, err := commit.Patch(parent)
	if err != nil {
		return nil, ErrUnsupported
	}

	wt, err := repo.Worktree()
	if err != nil {
		return nil, ErrUnsupported
	}
	root := wt.Filesystem.Root()
	// Refuse when the worktree/index has any uncommitted or staged changes,
	// rather than overwriting or sweeping them into the revert commit.
	if st, serr := worktreeStatus(wt); serr != nil || !st.IsClean() {
		return nil, ErrUnsupported
	}
	if patch.String() != "" {
		plans, err := planPatchApplication(repo, root, patch)
		if res, ok := unsafePathResult(err); ok {
			return res, nil
		} else if err != nil {
			return nil, ErrUnsupported
		}
		if err := writePatchPlans(wt, root, plans); err != nil {
			return nil, ErrUnsupported
		}
	}

	if noCommit {
		return &ExecResult{Stdout: ""}, nil
	}

	subject, _, _ := strings.Cut(strings.TrimSpace(commit.Message), "\n")
	msg := fmt.Sprintf("Revert %q\n\nThis reverts commit %s.\n", subject, commit.Hash.String())
	copts := &gogit.CommitOptions{Author: author, Committer: committer}
	newHash, err := wt.Commit(msg, copts)
	if err != nil {
		return nil, ErrUnsupported
	}
	head, _ := repo.Head()
	branchName := "HEAD"
	if head != nil && head.Name().IsBranch() {
		branchName = head.Name().Short()
	}
	return &ExecResult{Stdout: fmt.Sprintf("[%s %s] Revert %q\n", branchName, newHash.String()[:7], subject)}, nil
}

// nativeRebase always hands over to host git. Replaying commits safely
// requires full three-way merge, worktree/index cleanliness checks, mode and
// symlink preservation, and conflict/sequencer state.
func nativeRebase(_ context.Context, _ string, _ []string) (*ExecResult, error) {
	return nil, ErrUnsupported
}

// nativeApply lives in apply.go (S252.5): real worktree patch application.

// nativeFormatPatch implements "git format-patch" via go-git.
func nativeFormatPatch(_ context.Context, dir string, args []string) (*ExecResult, error) {
	if len(args) == 0 {
		return nil, ErrUnsupported
	}

	repo, err := openRepo(dir)
	if err != nil {
		return nil, ErrUnsupported
	}

	// Handle -1 <commit> or -<n> <commit>
	count := 0
	var commitRef string
	for i := 0; i < len(args); i++ {
		if args[i] == "-1" {
			count = 1
			if i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
				i++
				commitRef = args[i]
			}
		} else if strings.HasPrefix(args[i], "-") && len(args[i]) > 1 {
			n := 0
			if _, err := fmt.Sscanf(args[i], "-%d", &n); err == nil && n > 0 {
				count = n
			} else {
				return nil, ErrUnsupported
			}
		} else {
			commitRef = args[i]
		}
	}

	if count == 0 && commitRef == "" {
		return nil, ErrUnsupported
	}

	// Default to HEAD if no commit specified
	if commitRef == "" {
		commitRef = "HEAD"
	}

	hash, err := repo.ResolveRevision(plumbing.Revision(commitRef))
	if err != nil {
		return nil, ErrUnsupported
	}

	// Collect commits
	var commits []*object.Commit
	iter, err := repo.Log(&gogit.LogOptions{From: *hash})
	if err != nil {
		return nil, ErrUnsupported
	}

	if count == 0 {
		count = 1
	}

	collected := 0
	err = iter.ForEach(func(c *object.Commit) error {
		if collected >= count {
			return fmt.Errorf("stop")
		}
		commits = append(commits, c)
		collected++
		return nil
	})
	if err != nil && err.Error() != "stop" {
		return nil, ErrUnsupported
	}

	// Format patches (oldest first)
	var b strings.Builder
	for i := len(commits) - 1; i >= 0; i-- {
		c := commits[i]

		// Email-style header
		subject := strings.SplitN(c.Message, "\n", 2)[0]
		b.WriteString(fmt.Sprintf("From %s Mon Sep 17 00:00:00 2001\n", c.Hash.String()))
		b.WriteString(fmt.Sprintf("From: %s <%s>\n", c.Author.Name, c.Author.Email))
		b.WriteString(fmt.Sprintf("Date: %s\n", c.Author.When.Format("Mon, 2 Jan 2006 15:04:05 -0700")))
		b.WriteString(fmt.Sprintf("Subject: [PATCH] %s\n", subject))
		b.WriteString("\n---\n\n")

		// Generate diff
		if c.NumParents() > 0 {
			parent, err := c.Parent(0)
			if err != nil {
				return nil, ErrUnsupported
			}
			patch, err := parent.Patch(c)
			if err != nil {
				return nil, ErrUnsupported
			}
			b.WriteString(patch.String())
		} else {
			// Root commit — diff against empty tree
			parentTree := &object.Tree{}
			commitTree, err := c.Tree()
			if err != nil {
				return nil, ErrUnsupported
			}
			changes, err := parentTree.Diff(commitTree)
			if err != nil {
				return nil, ErrUnsupported
			}
			patch, err := changes.Patch()
			if err != nil {
				return nil, ErrUnsupported
			}
			b.WriteString(patch.String())
		}
		b.WriteString("\n-- \n")
	}

	return &ExecResult{Stdout: b.String()}, nil
}

// nativeStashTier2 is intentionally ErrUnsupported — go-git lacks stash support.
// The base nativeStash in git_native.go already does this; this is here for completeness
// if the map entry needs to reference a tier2 function.

// planPatchApplication computes the resulting worktree contents for every
// file touched by patch, writing nothing. Returned map: path → new content,
// with a nil content meaning "delete path". All-or-nothing: a binary file,
// a missing delete target, or a chunk mismatch aborts the whole plan before
// a byte is written, so callers never leave a half-applied tree.
func planPatchApplication(repo *gogit.Repository, root string, patch *object.Patch) (map[string]*string, error) {
	filter := newEOLFilter(repo, root)
	var names, writes []string
	for _, fp := range patch.FilePatches() {
		from, to := fp.Files()
		// Only regular 0644 files are handled natively; executable bits,
		// symlinks, and submodules hand over to host git.
		if (from != nil && from.Mode() != filemode.Regular) || (to != nil && to.Mode() != filemode.Regular) {
			return nil, fmt.Errorf("non-regular file mode not supported natively")
		}
		if from != nil {
			names = append(names, from.Path())
		}
		if to != nil {
			names, writes = append(names, to.Path()), append(writes, to.Path())
		}
	}
	if err := checkPatchPaths(repo, root, names, writes); err != nil {
		return nil, err
	}
	plans := map[string]*string{}
	for _, fp := range patch.FilePatches() {
		if fp.IsBinary() {
			return nil, fmt.Errorf("binary patch")
		}
		from, to := fp.Files()
		if to == nil {
			// File deleted by the patch.
			path := from.Path()
			fullPath := filepath.Join(root, filepath.FromSlash(path))
			if _, err := os.Stat(fullPath); err != nil {
				return nil, fmt.Errorf("delete missing %s", path)
			}
			plans[filepath.ToSlash(path)] = nil
			continue
		}

		if from == nil {
			// New file — refuse add/add collisions rather than silently overwriting.
			fullPath := filepath.Join(root, filepath.FromSlash(to.Path()))
			if _, err := os.Lstat(fullPath); err == nil {
				return nil, fmt.Errorf("add/add conflict on %s", to.Path())
			}
			content := reconstructContent(fp)
			plans[filepath.ToSlash(to.Path())] = &content
			continue
		}

		// Refuse renames and mode changes rather than guessing or dropping modes.
		if from.Path() != to.Path() {
			return nil, fmt.Errorf("rename %s -> %s not supported natively", from.Path(), to.Path())
		}
		if from.Mode() != to.Mode() {
			return nil, fmt.Errorf("mode change on %s not supported natively", to.Path())
		}

		// Modified file — apply hunks to current bytes with exact line matching.
		// Hand over to host git if any chunk lacks a trailing newline (EOF
		// newline added or removed), since line-split patching does not preserve
		// that distinction byte-for-byte.
		for _, ch := range fp.Chunks() {
			if c := ch.Content(); c != "" && !strings.HasSuffix(c, "\n") {
				return nil, fmt.Errorf("EOF newline change not supported natively")
			}
		}
		fullPath := filepath.Join(root, filepath.FromSlash(to.Path()))
		existing, err := os.ReadFile(fullPath)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", to.Path(), err)
		}
		if name := filepath.ToSlash(to.Path()); filter.action(name).crlf {
			existing = filter.toGit(name, existing, plumbing.ZeroHash)
		}
		if len(existing) > 0 && existing[len(existing)-1] != '\n' {
			return nil, fmt.Errorf("file without trailing newline not supported natively")
		}
		newContent, err := applyChunks(string(existing), fp)
		if err != nil {
			return nil, err
		}
		plans[filepath.ToSlash(to.Path())] = &newContent
	}
	return plans, nil
}

// writePatchPlans carries out a plan from planPatchApplication: deletes,
// directory creation, file writes, then staging of every touched path.
func writePatchPlans(wt *gogit.Worktree, root string, plans map[string]*string) error {
	var paths []string
	for p := range plans {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	// Removals first: a removed path may make room for a written one.
	for _, p := range paths {
		if plans[p] != nil {
			continue
		}
		if err := removeTracked(root, p); err != nil {
			return err
		}
	}
	for _, p := range paths {
		if plans[p] == nil {
			continue
		}
		if err := writeFile(root, p, []byte(*plans[p])); err != nil {
			return err
		}
	}
	status, err := worktreeStatus(wt)
	if err != nil {
		return err
	}
	for path := range status {
		if _, err := wt.Add(path); err != nil {
			return err
		}
	}
	repo, err := openRepo(root)
	if err != nil {
		return err
	}
	return convertCheckout(repo, root, paths)
}

// reconstructContent builds file content from added chunks in a file patch.
func reconstructContent(fp diff.FilePatch) string {
	var b strings.Builder
	for _, chunk := range fp.Chunks() {
		if chunk.Type() == diff.Add {
			b.WriteString(chunk.Content())
		}
	}
	return b.String()
}

// applyChunks applies diff chunks to existing content.
// Returns ErrUnsupported-equivalent error if chunks don't match (conflict).
func applyChunks(content string, fp diff.FilePatch) (string, error) {
	lines := strings.Split(content, "\n")
	var result []string
	lineIdx := 0

	for _, chunk := range fp.Chunks() {
		chunkLines := strings.Split(chunk.Content(), "\n")
		// Remove trailing empty string from split
		if len(chunkLines) > 0 && chunkLines[len(chunkLines)-1] == "" {
			chunkLines = chunkLines[:len(chunkLines)-1]
		}

		switch chunk.Type() {
		case diff.Equal:
			for _, want := range chunkLines {
				if lineIdx >= len(lines) {
					return "", fmt.Errorf("conflict: unexpected end of file")
				}
				if lines[lineIdx] != want {
					return "", fmt.Errorf("conflict: line %d mismatch (got %q, want %q)", lineIdx+1, lines[lineIdx], want)
				}
				result = append(result, lines[lineIdx])
				lineIdx++
			}
		case diff.Add:
			result = append(result, chunkLines...)
		case diff.Delete:
			for _, want := range chunkLines {
				if lineIdx >= len(lines) {
					return "", fmt.Errorf("conflict: unexpected end of file")
				}
				if lines[lineIdx] != want {
					return "", fmt.Errorf("conflict: line %d mismatch (got %q, want %q)", lineIdx+1, lines[lineIdx], want)
				}
				lineIdx++
			}
		}
	}

	// Append remaining lines
	for lineIdx < len(lines) {
		result = append(result, lines[lineIdx])
		lineIdx++
	}

	return strings.Join(result, "\n"), nil
}
