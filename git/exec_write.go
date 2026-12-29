package git

import (
	"context"
	"errors"
	"fmt"
	"github.com/go-git/go-git/v5/plumbing/protocol/packp"
	"github.com/go-git/go-git/v5/storage/filesystem"
	"os"
	"path/filepath"
	"slices"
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
func nativePush(ctx context.Context, dir string, args []string) (*ExecResult, error) {
	repo, err := openRepo(dir)
	if err != nil {
		return nil, ErrUnsupported
	}

	opts := &gogit.PushOptions{}

	var remote string
	haveRemote := false
	var refSpec string
	haveRefSpec := false
	var deletes []string // remote branch names to delete ("--delete" or ":<branch>")
	deleteMode := false
	setUpstream := false
	forceWithLease := false

	for i := 0; i < len(args); i++ {
		switch {
		case args[i] == "--no-verify":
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
			} else if !haveRemote {
				remote, haveRemote = args[i], true
			} else if deleteMode {
				deletes = append(deletes, args[i])
			} else if !haveRefSpec {
				refSpec, haveRefSpec = args[i], true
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

	if haveRemote && remote == "" {
		return &ExecResult{
			Stderr:   "fatal: bad repository ''\n",
			ExitCode: 128,
		}, nil
	}
	if remote != "" {
		opts.RemoteName = remote
	} else {
		opts.RemoteName = defaultPushRemote(ctx, repo, dir, false)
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
	} else if haveRefSpec && refSpec == "" {
		return nil, ErrUnsupported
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
		default:
			spec, err = branchPushSpec(repo, refSpec)
			if err != nil {
				if errors.Is(err, ErrUnsupported) {
					return nil, err
				}
				return &ExecResult{ExitCode: 1, Stderr: err.Error() + "\n"}, nil
			}
			if !strings.Contains(refSpec, ":") && !strings.HasPrefix(refSpec, "refs/") {
				upstreamBranch = refSpec
			}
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
		spec, err := defaultPushSpec(ctx, repo, dir, opts.RemoteName, head.Name().Short(), false)
		if err != nil {
			return nil, err
		}
		opts.RefSpecs = []config.RefSpec{spec}
	}

	configurePushHook(ctx, repo, opts, refSpec, slices.Contains(args, "--no-verify"))
	err = pushWithHelper(ctx, repo, dir, opts)
	if denied := ownershipResult(err); denied != nil {
		return denied, nil
	}
	if err != nil {
		if err == gogit.NoErrAlreadyUpToDate {
			return &ExecResult{Stdout: "Everything up-to-date\n"}, nil
		}
		if errors.Is(err, ErrUnsupported) {
			return nil, err
		}
		return &ExecResult{ExitCode: 1, Stderr: err.Error() + "\n"}, nil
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
		if err := setBranchConfig(dir, upstreamBranch, [][2]string{{"remote", opts.RemoteName}, {"merge", plumbing.NewBranchReferenceName(upstreamBranch).String()}}); err != nil {
			return &ExecResult{ExitCode: 1, Stderr: "error: " + err.Error() + "\nerror: the push went through, but the branch does not follow it yet\n"}, nil
		}
	}

	return &ExecResult{Stdout: ""}, nil
}

// nativeCherryPick implements "git cherry-pick <commit>" via go-git.
// Only supports single commit cherry-pick with no conflicts.
func nativeCherryPick(ctx context.Context, dir string, args []string) (outcome *ExecResult, returnErr error) {
	for key := range ConfigOverridesFromContext(ctx) {
		switch key {
		case "user.name", "user.email", "author.name", "author.email", "committer.name", "committer.email":
		default:
			return nil, ErrUnsupported
		}
	}
	noCommit := false
	var target string
	for _, arg := range args {
		switch {
		case arg == "-n" || arg == "--no-commit":
			noCommit = true
		case strings.HasPrefix(arg, "-") || arg == "" || target != "":
			return nil, ErrUnsupported
		default:
			target = arg
		}
	}
	if target == "" {
		return nil, ErrUnsupported
	}

	repo, err := openRepo(dir)
	if err != nil {
		return nil, ErrUnsupported
	}
	if err := rememberCommandTip(repo); err != nil {
		return nil, err
	}

	// Resolve commit hash
	commit, err := writeCommitTarget(repo, target)
	if err != nil {
		return nil, ErrUnsupported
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

	unlock, err := lockWriteIndex(repo, wt)
	if err != nil {
		return nil, err
	}
	defer func() { unlock(outcome != nil && outcome.ExitCode == 0, &returnErr) }()

	releaseTip, e := reserveCommandTip(repo)
	if e != nil {
		return nil, e
	}
	defer releaseTip()
	if err := preflightReplay(repo, wt, parent, commit); err != nil {
		return nil, err
	}
	if patch.String() == "" && !noCommit {
		return nil, ErrUnsupported
	}

	// All-or-nothing: plan first so a conflict writes nothing.
	plans, err := planPatchApplication(repo, wt.Filesystem.Root(), patch)
	if err != nil {
		return nil, ErrUnsupported
	}
	if noCommit {
		return &ExecResult{}, stageReplay(repo, wt, patch, plans, commit.Message)
	}
	_, committer, err := commitIdentities(ctx, repo)
	if err != nil {
		return &ExecResult{Stderr: fmt.Sprintf("fatal: %v\n", err), ExitCode: 128}, nil
	}

	summary, err := replaySummary(repo, parent, commit)
	if err != nil {
		return nil, err
	}
	subject, _, _ := strings.Cut(commit.Message, "\n")
	releaseLogs, err := prepareHeadLogs(ctx, repo, dir, "cherry-pick: "+subject)
	if err != nil {
		return nil, err
	}
	defer releaseLogs()
	if err := writePatchPlans(repo, wt, wt.Filesystem.Root(), plans); err != nil {
		return nil, err
	}

	// The author and the author's date stay; who picks is the committer.
	return finishReplay(repo, wt, commit.Message, &commit.Author, committer, summary, true)
}

// nativeRevert implements "git revert [--no-edit] [-n|--no-commit]
// <commit>" via go-git: reverse-apply a single-parent commit, stage, and
// commit with the conventional Revert message. Conflicts (a chunk that no
// longer applies) return ErrUnsupported with the tree untouched — the
// all-or-nothing contract shared with cherry-pick. Sequencer flags
// (--continue/--abort/--skip), -m (merges), and multi-commit reverts stay
// loud ErrUnsupported.
func nativeRevert(ctx context.Context, dir string, args []string) (outcome *ExecResult, returnErr error) {
	for key := range ConfigOverridesFromContext(ctx) {
		switch key {
		case "user.name", "user.email", "author.name", "author.email", "committer.name", "committer.email":
		default:
			return nil, ErrUnsupported
		}
	}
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
	if err := rememberCommandTip(repo); err != nil {
		return nil, err
	}

	author, committer, err := commitIdentities(ctx, repo)
	if err != nil {
		return &ExecResult{Stderr: fmt.Sprintf("fatal: %v\n", err), ExitCode: 128}, nil
	}

	commit, err := writeCommitTarget(repo, positionals[0])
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
	unlock, err := lockWriteIndex(repo, wt)
	if err != nil {
		return nil, err
	}
	defer func() { unlock(outcome != nil && outcome.ExitCode == 0, &returnErr) }()

	root := wt.Filesystem.Root()
	releaseTip, e := reserveCommandTip(repo)
	if e != nil {
		return nil, e
	}
	defer releaseTip()
	if err := preflightReplay(repo, wt, commit, parent); err != nil {
		return nil, err
	}
	if patch.String() == "" && !noCommit {
		return nil, ErrUnsupported
	}
	var summary string
	if patch.String() != "" {
		plans, err := planPatchApplication(repo, root, patch)
		if err != nil {
			return nil, ErrUnsupported
		}
		if !noCommit {
			subject, _ := commitSubjectBody(commit.Message)
			release, e := prepareHeadLogs(ctx, repo, dir, "revert: Revert \""+subject+"\"")
			if e != nil {
				return nil, e
			}
			defer release()
			summary, err = replaySummary(repo, commit, parent)
			if err != nil {
				return nil, err
			}
		}
		if err := writePatchPlans(repo, wt, root, plans); err != nil {
			return nil, err
		}
	}

	if noCommit {
		return &ExecResult{Stdout: ""}, nil
	}

	subject, _ := commitSubjectBody(commit.Message)
	msg := fmt.Sprintf("Revert \"%s\"\n\nThis reverts commit %s.\n", subject, commit.Hash)
	return finishReplay(repo, wt, msg, author, committer, summary, false)
}

// A text patch alone cannot detect delete/modify conflicts involving modes
// or renames. Only replay paths whose base entries still match HEAD.
func preflightReplay(repo *gogit.Repository, wt *gogit.Worktree, base, target *object.Commit) error {
	root := wt.Filesystem.Root()
	ps, err := loadPorcelainState(repo, wt)
	if err != nil || ps.unsupported != "" || len(ps.tracked) != 0 || len(ps.untracked) != 0 {
		return ErrUnsupported
	}
	admin, err := resolveGitDir(root)
	if err != nil {
		return err
	}
	for _, name := range []string{"MERGE_HEAD", "CHERRY_PICK_HEAD", "REVERT_HEAD", "sequencer", "rebase-merge", "rebase-apply"} {
		if _, err := os.Lstat(filepath.Join(admin, name)); !os.IsNotExist(err) {
			return ErrUnsupported
		}
	}
	head, err := repo.Head()
	if err != nil {
		return ErrUnsupported
	}
	ours, err := collectChanges(repo, base.Hash, head.Hash())
	if err != nil {
		return ErrUnsupported
	}
	paths, err := safePathsBetween(repo, root, base.Hash, target.Hash)
	if err != nil {
		return ErrUnsupported
	}
	var incomingAdd, incomingDelete bool
	for _, p := range paths {
		incomingAdd = incomingAdd || p.from == nil
		incomingDelete = incomingDelete || p.to == nil
		for parent := filepath.Dir(p.name); parent != "."; parent = filepath.Dir(parent) {
			info, err := os.Lstat(filepath.Join(root, parent))
			if !os.IsNotExist(err) && (err != nil || !info.IsDir()) {
				return ErrUnsupported
			}
		}
	}
	if len(ours) != 0 && incomingAdd && incomingDelete {
		return ErrUnsupported
	}
	var added, deleted bool
	for name, ch := range ours {
		if ch.deleted {
			deleted = true
		} else {
			// A modified file can also be the destination of a rename.
			added = true
		}
		for _, p := range paths {
			if name == p.name || strings.HasPrefix(name, p.name+"/") || strings.HasPrefix(p.name, name+"/") {
				return ErrUnsupported
			}
		}
	}
	if len(paths) != 0 && added && deleted {
		return ErrUnsupported
	}
	return nil
}

// stageReplay leaves the same message and result tree that Git records
// for a successful cherry-pick --no-commit.
func stageReplay(repo *gogit.Repository, wt *gogit.Worktree, patch *object.Patch, plans map[string]*string, message string) error {
	root := wt.Filesystem.Root()
	admin, err := resolveGitDir(root)
	if err != nil {
		return err
	}
	idx, err := repo.Storer.Index()
	if err != nil {
		return err
	}
	for _, change := range patch.FilePatches() {
		from, to := change.Files()
		if to == nil {
			if _, err := idx.Remove(from.Path()); err != nil {
				return err
			}
			continue
		}
		upsertIndexEntry(idx, to.Path(), to.Hash(), to.Mode(), 0)
	}
	tree, err := writeIndexTree(repo, idx)
	if err != nil {
		return err
	}
	var files []string
	for _, state := range []struct{ name, content string }{
		{"MERGE_MSG", message},
		{"AUTO_MERGE", tree.String() + "\n"},
	} {
		name := filepath.Join(admin, state.name)
		if info, err := os.Lstat(name); err == nil && !info.Mode().IsRegular() {
			return ErrUnsupported
		} else if err != nil && !os.IsNotExist(err) {
			return err
		}
		lock, releaseFile, err := filesystem.CreateOwnedFile(name+".lock", 0o666)
		if err != nil {
			return err
		}
		defer releaseFile()

		_, err = lock.WriteString(state.content)
		if err := errors.Join(err, lock.Close()); err != nil {
			return err
		}
		files = append(files, name)
	}
	if err := writePatchPlans(repo, wt, root, plans); err != nil {
		return err
	}
	for _, name := range files {
		if err := os.Rename(name+".lock", name); err != nil {
			return err
		}
	}
	return nil
}

func replaySummary(repo *gogit.Repository, source, target *object.Commit) (string, error) {
	before, err := source.Tree()
	if err != nil {
		return "", err
	}
	after, err := target.Tree()
	if err != nil {
		return "", err
	}
	return commitTreeSummary(repo, before, after)
}

func finishReplay(repo *gogit.Repository, wt *gogit.Worktree, msg string, author, committer *object.Signature, summary string, picked bool) (*ExecResult, error) {
	abbr, err := newAbbreviator(repo)
	if err != nil {
		return nil, err
	}
	hash, err := wt.Commit(msg, &gogit.CommitOptions{Author: author, Committer: committer})
	if err != nil {
		return nil, err
	}
	head, err := repo.Head()
	if err != nil {
		return nil, err
	}
	branch := "detached HEAD"
	if head.Name().IsBranch() {
		branch = head.Name().Short()
	}
	subject, _ := commitSubjectBody(msg)
	var details strings.Builder
	if author.Name != committer.Name || author.Email != committer.Email {
		fmt.Fprintf(&details, " Author: %s <%s>\n", author.Name, author.Email)
	}
	if picked || os.Getenv("GIT_AUTHOR_DATE") != "" || !author.When.Equal(committer.When) {
		fmt.Fprintf(&details, " Date: %s\n", author.When.Format("Mon Jan 2 15:04:05 2006 -0700"))
	}
	return &ExecResult{Stdout: fmt.Sprintf("[%s %s] %s\n%s%s", branch, abbr.abbrev(hash, 0), subject, details.String(), summary)}, nil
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
			info, err := os.Lstat(filepath.Join(root, filepath.FromSlash(from.Path())))
			if err != nil || !info.Mode().IsRegular() || info.Mode()&0o111 != 0 {
				return nil, fmt.Errorf("worktree file type or mode differs on %s", from.Path())
			}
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
			data, err := os.ReadFile(fullPath)
			if err != nil {
				return nil, err
			}
			if filter.action(path).crlf {
				data = filter.toGit(path, data, plumbing.ZeroHash)
			}
			if plumbing.ComputeHash(plumbing.BlobObject, data) != from.Hash() {
				return nil, fmt.Errorf("delete conflicts with changes to %s", path)
			}
			plans[filepath.ToSlash(path)] = nil
			continue
		}

		if from == nil {
			// New file — refuse add/add collisions rather than silently overwriting.
			fullPath := filepath.Join(root, filepath.FromSlash(to.Path()))
			if _, err := os.Lstat(fullPath); !os.IsNotExist(err) {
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
		if plumbing.ComputeHash(plumbing.BlobObject, existing) != from.Hash() {
			return nil, fmt.Errorf("patch conflicts with changes to %s", to.Path())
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
func writePatchPlans(repo *gogit.Repository, wt *gogit.Worktree, root string, plans map[string]*string) error {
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
	for _, path := range paths {
		if _, err := wt.Add(path); err != nil {
			return err
		}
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

func configurePushHook(ctx context.Context, repo *gogit.Repository, opts *gogit.PushOptions, refSpec string, noVerify bool) {
	if h := commandRun(ctx); h.exists("pre-push") && !noVerify {
		url := opts.RemoteName
		if r, e := repo.Remote(url); e == nil && len(r.Config().URLs) > 0 {
			urls := r.Config().URLs
			url = urls[len(urls)-1]
		}
		opts.BeforePush = func(commands []*packp.Command) error {
			var input strings.Builder
			for _, c := range commands {
				src := "(delete)"
				if !c.New.IsZero() {
					for _, rs := range opts.RefSpecs {
						rev := rs.Reverse()
						if rev.Match(c.Name) {
							src = rev.Dst(c.Name).String()
							break
						}
					}
				}
				if source, _, _ := strings.Cut(strings.TrimPrefix(refSpec, "+"), ":"); source == "HEAD" {
					src = source
				}
				fmt.Fprintf(&input, "%s %s %s %s\n", src, c.New, c.Name, c.Old)
			}
			if h.run(ctx, "pre-push", strings.NewReader(input.String()), nil, opts.RemoteName, url) != 0 {
				return fmt.Errorf("error: failed to push some refs to '%s'", url)
			}
			return nil
		}
	}
}
