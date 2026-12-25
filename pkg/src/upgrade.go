package src

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"
	ygit "github.com/qiangli/yoke/git"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/src/starter"
)

// replayPrincipalLines replays every per-principal version line onto newSHA,
// which pristine already points at. Lines are independent: a line whose
// replay conflicts stays exactly where it was (lossless, as with the host
// branch) and gains a review version under its own namespace, while the
// other lines proceed. Commits already contained in the new release are
// skipped, and empty replays are dropped, so shared history never
// double-applies. It returns one entry per stuck line.
func replayPrincipalLines(home, dir, repo, oldPristine, newSHA, cur string, isCarried func(string) (bool, error)) ([]string, error) {
	lines, err := PrincipalLines(dir)
	if err != nil {
		return nil, err
	}
	if len(lines) == 0 {
		return nil, nil
	}
	if err := requireClean(dir); err != nil {
		return nil, err
	}
	if err := unlockRepo(dir, repo); err != nil {
		return nil, err
	}
	back := cur
	if back == "" {
		back = pristineBranch
	}
	if isCarried == nil {
		var carried map[string]bool
		isCarried = func(text string) (bool, error) {
			if carried == nil {
				carried, err = upstreamDigests(dir, oldPristine, newSHA)
				if err != nil {
					return false, err
				}
			}
			return carried[commitDiffDigest(text)], nil
		}
	}
	var conflicts []string
	var stuck []string
	for _, ln := range lines {
		if ln.Tip == newSHA {
			continue
		}
		if entry := replayOnePrincipalLine(home, dir, repo, ln, oldPristine, newSHA, back, isCarried); entry != "" {
			conflicts = append(conflicts, entry)
			stuck = append(stuck, ln.Slug)
		}
	}
	if len(stuck) > 0 {
		return conflicts, fmt.Errorf("src: upgrade kept %d principal line(s) for review (%s); the rest proceeded",
			len(stuck), strings.Join(stuck, ", "))
	}
	return nil, nil
}

// replayOnePrincipalLine replays one version line onto newSHA on a scratch
// branch. On success it moves the line ref and returns "". On conflict it
// leaves the line untouched, records a review version at the stuck tip, and
// returns the conflict entry.
func replayOnePrincipalLine(home, dir, repo string, ln PrincipalLine, oldPristine, newSHA, back string, isCarried func(string) (bool, error)) string {
	stuck := func(format string, args ...any) string {
		_ = checkoutUnlocked(home, dir, repo, back)
		if sha, err := ygit.ResolveCommit(dir, back); err == nil {
			discardReplay(dir, sha)
		}
		ref, recErr := recordReviewVersion(dir, ln.Slug, ln.Tip, newSHA)
		if recErr != nil {
			return fmt.Sprintf("principal %s: %s (review not recorded: %v)", ln.Slug, fmt.Sprintf(format, args...), recErr)
		}
		return fmt.Sprintf("principal %s: %s (review %s)", ln.Slug, fmt.Sprintf(format, args...), ref)
	}
	commits, err := localCommitsSince(dir, oldPristine, ln.Tip)
	if err != nil {
		return stuck("does not descend from the old release")
	}
	tmp := "tmp/shaping/" + ln.Slug
	r, err := gogit.PlainOpen(dir)
	if err != nil {
		return stuck("open: %v", err)
	}
	tmpRef := plumbing.NewBranchReferenceName(tmp)
	_ = r.Storer.RemoveReference(tmpRef)
	if err := r.Storer.SetReference(plumbing.NewHashReference(tmpRef, plumbing.NewHash(ln.Tip))); err != nil {
		return stuck("scratch branch: %v", err)
	}
	cleanup := func() {
		_ = checkoutUnlocked(home, dir, repo, back)
		_ = r.Storer.RemoveReference(tmpRef)
	}
	if err := checkoutUnlocked(home, dir, repo, tmp); err != nil {
		cleanup()
		return stuck("checkout: %v", err)
	}
	if _, err := ygit.Reset(ygit.ResetOpts{RepoPath: dir, Mode: ygit.ResetHard, Commit: newSHA}); err != nil {
		cleanup()
		return stuck("reset to %s: %v", shortSHA(newSHA), err)
	}
	for _, c := range commits {
		anc, err := ygit.IsAncestor(dir, c.hash, newSHA)
		if err != nil {
			cleanup()
			return stuck("ancestry of %s: %v", shortSHA(c.hash), err)
		}
		if anc {
			continue // already in the new release; never double-apply.
		}
		text, err := diffText(dir, c.parent, c.hash)
		if err != nil {
			cleanup()
			return stuck("diff %s: %v", shortSHA(c.hash), err)
		}
		files := parseDiffFiles(text)
		if len(files) == 0 || patchUpstream(dir, c.hash, newSHA, files) {
			continue // nothing to replay, or the release already carries it
		}
		patch, err := os.CreateTemp("", "src-upgrade-line-*.patch")
		if err != nil {
			cleanup()
			return stuck("temp patch: %v", err)
		}
		patchName := patch.Name()
		_, _ = patch.WriteString(text)
		_ = patch.Close()
		res, execErr := ygit.Exec(context.Background(), dir, []string{"apply", patchName})
		_ = os.Remove(patchName)
		if execErr != nil {
			cleanup()
			return stuck("replay %s: %v", shortSHA(c.hash), execErr)
		}
		if res.ExitCode != 0 {
			if ok, err := isCarried(text); err != nil {
				cleanup()
				return stuck("carried %s: %v", shortSHA(c.hash), err)
			} else if ok {
				continue
			}
			paths := applyFailurePaths(res.Stderr)
			if len(paths) == 0 {
				paths = overlap(dir, oldPristine, newSHA, files)
			}
			cleanup()
			return stuck("replay %s conflicts on %s", shortSHA(c.hash), strings.Join(paths, ", "))
		}
		if err := stageAll(dir); err != nil {
			cleanup()
			return stuck("stage %s: %v", shortSHA(c.hash), err)
		}
		if _, entries, err := ygit.Status(dir); err != nil {
			cleanup()
			return stuck("status: %v", err)
		} else if len(entries) == 0 {
			continue // already upstream; drop the empty replay.
		}
		name, email := c.authorName, c.authorEmail
		if name == "" {
			name = agentName()
		}
		if email == "" {
			email = "bashy@localhost"
		}
		if err := commitAll(dir, c.message, name, email); err != nil {
			cleanup()
			return stuck("commit %s: %v", shortSHA(c.hash), err)
		}
	}
	finalTip, err := ygit.ResolveCommit(dir, tmp)
	if err != nil {
		cleanup()
		return stuck("read back replay: %v", err)
	}
	if err := setRefTarget(dir, shapingRefRoot+ln.Slug+"/line", finalTip); err != nil {
		cleanup()
		return stuck("move line: %v", err)
	}
	cleanup()
	return ""
}

// replayCommit is one local commit to re-apply onto the new release.
type replayCommit struct {
	hash        string
	parent      string
	message     string
	authorName  string
	authorEmail string
}

// localCommitsSince walks the first-parent chain from tip down to base
// (exclusive), oldest first. Merge commits ride along as their net diff
// against their first parent — the rebase linearizes them, as `git
// rebase` does by default.
func localCommitsSince(dir, base, tip string) ([]replayCommit, error) {
	r, err := gogit.PlainOpen(dir)
	if err != nil {
		return nil, fmt.Errorf("src: open %s: %w", dir, err)
	}
	baseHash := plumbing.NewHash(base)
	tipHash := plumbing.NewHash(tip)
	var rev []replayCommit
	c, err := r.CommitObject(tipHash)
	if err != nil {
		return nil, fmt.Errorf("src: commit %s: %w", shortSHA(tip), err)
	}
	for c.Hash != baseHash {
		if len(rev) > 100000 {
			return nil, fmt.Errorf("src: history walk exceeded 100000 commits")
		}
		if c.NumParents() == 0 {
			return nil, fmt.Errorf("src: %s does not descend from %s", shortSHA(tip), shortSHA(base))
		}
		parent, err := c.Parent(0)
		if err != nil {
			return nil, fmt.Errorf("src: parent of %s: %w", shortSHA(c.Hash.String()), err)
		}
		rev = append(rev, replayCommit{
			hash: c.Hash.String(), parent: parent.Hash.String(),
			message: c.Message, authorName: c.Author.Name, authorEmail: c.Author.Email,
		})
		c = parent
	}
	for i, j := 0, len(rev)-1; i < j; i, j = i+1, j-1 {
		rev[i], rev[j] = rev[j], rev[i]
	}
	return rev, nil
}

// moveBranchTo points branch at sha with a hard reset of its checkout.
// The tree must be clean; nothing is lost.
// moveBranch moves a branch to a release commit; tests replace it to
// inject an in-use failure.
var moveBranch = moveBranchTo

// upgradeInUse reports a move that failed because the checkout's files are
// held open. go-git may flatten the errno into text, so Windows' sharing
// violation is also matched by its message.
func upgradeInUse(err error) bool {
	if checkoutInUse(err, runtime.GOOS) {
		return true
	}
	return runtime.GOOS == "windows" && strings.Contains(err.Error(), "being used by another process") ||
		runtime.GOOS == "windows" && strings.Contains(err.Error(), "cannot access the file")
}

// inUseFix names what frees a checkout and finishes the move. Service units
// the bashy supervisord monitor keeps up run adapter scripts from the
// checkout; stopping the outpost daemon leaves them running.
func inUseFix(repo string) string {
	arg := repo
	if !plainCheckoutArg.MatchString(arg) {
		arg = quoteStarterArg(arg)
	}
	return fmt.Sprintf("stop what runs from it: `bashy service status` lists the running units, `bashy service stop NAME` stops one; then run `bashy src fetch %s` and `bashy service start NAME`", arg)
}

// pendingReleaseFile records a release commit a checkout could not move to
// because it was in use.
func pendingReleaseFile(dir string) string {
	return filepath.Join(dir, ".git", "bashy-pending-release")
}

func writePendingRelease(dir, sha string) error {
	return os.WriteFile(pendingReleaseFile(dir), []byte(sha+"\n"), 0o644)
}

func clearPendingRelease(dir string) { _ = os.Remove(pendingReleaseFile(dir)) }

// PendingRelease returns the release commit a checkout was kept from because
// it was in use, or "".
func PendingRelease(dir string) string {
	b, err := os.ReadFile(pendingReleaseFile(dir))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

func moveBranchTo(home, dir, repo, branch, sha string) error {
	if err := checkoutUnlocked(home, dir, repo, branch); err != nil {
		return err
	}
	if _, err := ygit.Reset(ygit.ResetOpts{RepoPath: dir, Mode: ygit.ResetHard, Commit: sha}); err != nil {
		return fmt.Errorf("src: reset %s to %s: %w", branch, shortSHA(sha), err)
	}
	return relockRepo(dir, repo)
}

// discardReplay takes a failed replay back to sha. An upgrade starts from a
// clean tree, so what is untracked now came from the patch that failed;
// ignored files stay.
func discardReplay(dir, sha string) {
	if _, err := ygit.Reset(ygit.ResetOpts{RepoPath: dir, Mode: ygit.ResetHard, Commit: sha}); err == nil {
		_, _ = ygit.Exec(context.Background(), dir, []string{"clean", "-fd"})
	}
}

// overlap returns paths changed on both sides: the replay patch and the
// upstream release range. It is the fallback conflict report when apply's
// own stderr names nothing.
func overlap(dir, base, upstream string, patchFiles []string) []string {
	upText, err := diffText(dir, base, upstream)
	if err != nil {
		return patchFiles
	}
	up := map[string]bool{}
	for _, f := range parseDiffFiles(upText) {
		up[f] = true
	}
	var out []string
	for _, f := range patchFiles {
		if up[f] {
			out = append(out, f)
		}
	}
	if len(out) == 0 {
		return patchFiles
	}
	return out
}

// DroppedCommit identifies a local commit already carried upstream.
type DroppedCommit struct {
	Hash, Subject string
}

// UpgradeResult reports conflicts and local commits skipped during replay.
type UpgradeResult struct {
	Conflicts []string
	Dropped   []DroppedCommit
}

// Upgrade moves repo to the new release commit: it fetches, points
// `pristine` at newCommit, and rebases `local` onto it by replaying every
// local commit past the old pristine. On conflict it aborts — `local`,
// `pristine`, and the worktree files are exactly as they were — and
// returns the conflicting paths alongside the error. A dirty worktree, an
// unknown commit, or a non-descendant release is refused before anything
// moves. Nothing is ever pushed; no remote ref is written.
//
// After the host branches move, every per-principal version line is replayed
// onto the new release the same way. A line that conflicts is left exactly
// where it was and gains a review version under its own namespace while the
// other lines proceed; the returned error then names the stuck lines. The
// per-principal state records (active revision, last-known-good) are never
// rewritten by an upgrade.
func Upgrade(home, repo, newCommit string) ([]string, error) {
	result, err := UpgradeWithReport(home, repo, newCommit)
	return result.Conflicts, err
}

// UpgradeWithReport is like Upgrade but also identifies dropped local commits.
func UpgradeWithReport(home, repo, newCommit string) (UpgradeResult, error) {
	return upgradeWithReport(home, repo, newCommit, "")
}

func upgradeWithReport(home, repo, newCommit, adopt string) (UpgradeResult, error) {
	if repo != dhntBashyCheckout {
		dir, err := repoDir(home, repo)
		if err != nil {
			return UpgradeResult{}, err
		}
		result, err := upgradeCheckout(home, dir, repo, newCommit, adopt)
		if err != nil {
			return result, err
		}
		return result, hydrateFetched(dir, repo, false)
	}
	// The stack is addressed by its checkout path and moves its submodules
	// with it.
	dir, err := ResolveCheckout(home, repo)
	if err != nil {
		return UpgradeResult{}, err
	}
	result, err := upgradeCheckout(home, dir, repo, newCommit, adopt)
	if err != nil {
		return result, err
	}
	return result, hydrateFetched(dir, repo, false)
}

func upgradeCheckout(home, dir, repo, newCommit, adopt string) (UpgradeResult, error) {
	base, err := readPristine(dir)
	if err != nil {
		return UpgradeResult{}, err
	}
	lineage := starter.ReadLineage(base)
	_, oss := allowedRepos[repo]
	oss = oss || repo == dhntBashyCheckout
	// A user-declared repo (src fetch NAME --from) has its own upstream
	// history, like an OSS sibling: it needs no starter lineage.
	if !oss {
		if up, private, derr := declaredRecord(home, repo); derr == nil && (up != "" || private) {
			oss = true
		}
	}
	if lineage.Commit == "" && plumbing.IsHash(fleet.SnapshotRevision(base)) {
		return UpgradeResult{}, fmt.Errorf("src: %s tracks an owner snapshot; open its upstream controls from `bashy app show %s`", repo, quoteStarterArg(repo))
	}
	if adopt != "" {
		if oss || lineage.Commit != "" || !starter.ValidPath(adopt) {
			return UpgradeResult{}, fmt.Errorf("src: adoption requires a checkout with no lineage and an examples/<name> or optional/<name> path; inspect it with `bashy src status %s`", quoteStarterArg(repo))
		}
		lineage.Path = adopt
	} else if lineage.Commit == "" && !oss {
		r, err := gogit.PlainOpen(dir)
		if err != nil {
			return UpgradeResult{}, fmt.Errorf("src: open %s: %w; inspect the checkout with `bashy src status %s`", repo, err, quoteStarterArg(repo))
		}
		// Git clones already have release history. Directory imports need
		// an explicit starter path and release before they can be upgraded.
		if _, err := r.Remote("origin"); err == gogit.ErrRemoteNotFound {
			return UpgradeResult{}, fmt.Errorf("src: %s has no lineage; adopt it with `%s` (use the original starter path and release commit)", repo, adoptStarterCommand(repo))
		} else if err != nil {
			return UpgradeResult{}, fmt.Errorf("src: read %s origin: %w; check the checkout's Git configuration", repo, err)
		}
	}
	if err := requireClean(dir); err != nil {
		return UpgradeResult{}, err
	}
	oldPristine := base.Hash.String()
	var newSHA string
	if lineage.Path != "" {
		newSHA, err = prepareStarterUpgrade(home, dir, repo, newCommit, lineage, base)
	} else {
		origin, fetchErr := originFor(home, repo)
		if fetchErr == nil {
			fetchErr = starter.FetchRelease(dir, origin)
		}
		newSHA, err = ygit.ResolveCommit(dir, newCommit)
		if err != nil && repo == dhntBashyCheckout {
			// A bashy release commit names the stack commit that pins it.
			if newSHA, err = stackPin(dir, newCommit); err != nil && fetchErr == nil {
				return UpgradeResult{}, err
			}
		}
		if err != nil && fetchErr != nil {
			return UpgradeResult{}, fmt.Errorf("src: upgrade %s: fetch: %v; unknown commit %s; check the upstream with `bashy src upstream show %s`", repo, fetchErr, shortSHA(newCommit), quoteStarterArg(repo))
		}
		if err != nil {
			return UpgradeResult{}, fmt.Errorf("src: upgrade %s: unknown commit %s; check the upstream with `bashy src upstream show %s`", repo, shortSHA(newCommit), quoteStarterArg(repo))
		}
	}
	if err != nil {
		return UpgradeResult{}, err
	}
	if newSHA == oldPristine {
		return UpgradeResult{}, nil
	}
	// Before anything moves, make sure the examples this release pins can
	// be had at all: offline, a failed download, or a missing pin refuse
	// here, with the checkout exactly as it was.
	if repo == dhntBashyCheckout {
		if err := ensureStackExamplesPinned(dir, repo, newCommit); err != nil {
			return UpgradeResult{}, err
		}
	} else if err := ensureExamplesPinned(dir, repo, newSHA); err != nil {
		return UpgradeResult{}, err
	}
	anc, err := ygit.IsAncestor(dir, oldPristine, newSHA)
	if err != nil {
		return UpgradeResult{}, err
	}

	local := localBranch
	var hasLocal bool
	if lineage.Path != "" {
		local, hasLocal, err = hostBranch(dir, repo)
	} else {
		hasLocal, err = branchExists(dir, local)
	}
	if err != nil {
		return UpgradeResult{}, err
	}
	localTip := oldPristine
	if hasLocal {
		if localTip, err = ygit.ResolveCommit(dir, local); err != nil {
			return UpgradeResult{}, err
		}
	}
	// A release may be cut off the main line (a hotfix release), so the next
	// release need not descend from it. A checkout with no local commits has
	// nothing to lose: it moves to the new release. Local commits on a
	// release the new one does not descend from are refused, never replayed
	// across a history jump.
	if !anc && localTip != oldPristine {
		return UpgradeResult{}, fmt.Errorf("src: refusing upgrade: %s is not a descendant of %s and %s carries local commits (would clobber history); inspect them with `bashy src diff %s --base pristine`",
			shortSHA(newSHA), shortSHA(oldPristine), quoteStarterArg(repo), quoteStarterArg(repo))
	}
	cur, err := currentBranch(dir)
	if err != nil {
		return UpgradeResult{}, err
	}
	restore := cur
	if restore == "" {
		restore, err = ygit.ResolveCommit(dir, "HEAD")
		if err != nil {
			return UpgradeResult{}, err
		}
		// Older releases left a fetched checkout detached at the release
		// commit. That checkout is on the release, not on a commit someone
		// chose: it follows pristine, or the tree stays at the old release
		// and src fetch keeps refusing it.
		if restore == oldPristine {
			restore = pristineBranch
		}
	}
	restoreBranch := func() {
		_, _ = ygit.Checkout(ygit.CheckoutOptions{RepoPath: dir, Branch: restore})
		_ = relockRepo(dir, repo)
	}

	// No local divergence: slide both pins forward, no replay.
	if localTip == oldPristine {
		if err := unlockRepo(dir, repo); err != nil {
			return UpgradeResult{}, err
		}
		if err := moveBranch(home, dir, repo, pristineBranch, newSHA); err != nil {
			if !upgradeInUse(err) {
				restoreBranch()
				return UpgradeResult{}, err
			}
			// Files in the checkout are held open (Windows: outpost's
			// supervisord runs scripts from it). Keep it working at its
			// commit for this run and finish the move on a later run.
			_ = checkoutUnlocked(home, dir, repo, pristineBranch)
			_, _ = ygit.Reset(ygit.ResetOpts{RepoPath: dir, Mode: ygit.ResetHard, Commit: oldPristine})
			restoreBranch()
			if werr := writePendingRelease(dir, newSHA); werr != nil {
				return UpgradeResult{}, fmt.Errorf("%w; record the pending move: %v", err, werr)
			}
			fmt.Fprintf(os.Stderr, "src: keeping %s at %s because it is in use (%v); it moves to %s on a later run (%s).\n",
				dir, shortSHA(oldPristine), err, shortSHA(newSHA), inUseFix(repo))
			return UpgradeResult{}, nil
		}
		clearPendingRelease(dir)
		if hasLocal {
			if err := moveBranchTo(home, dir, repo, local, newSHA); err != nil {
				restoreBranch()
				return UpgradeResult{}, err
			}
		}
		lineConflicts, lineErr := replayPrincipalLines(home, dir, repo, oldPristine, newSHA, cur, nil)
		restoreBranch()
		if lineErr != nil {
			return UpgradeResult{Conflicts: lineConflicts}, lineErr
		}
		return UpgradeResult{}, nil
	}

	commits, err := localCommitsSince(dir, oldPristine, localTip)
	if err != nil {
		return UpgradeResult{}, err
	}
	var carried map[string]bool
	isCarried := func(text string) (bool, error) {
		if carried == nil {
			carried, err = upstreamDigests(dir, oldPristine, newSHA)
			if err != nil {
				return false, err
			}
		}
		return carried[commitDiffDigest(text)], nil
	}
	var result UpgradeResult
	drop := func(c replayCommit) {
		subject, _, _ := strings.Cut(strings.TrimSpace(c.message), "\n")
		result.Dropped = append(result.Dropped, DroppedCommit{Hash: c.hash, Subject: subject})
	}
	if err := unlockRepo(dir, repo); err != nil {
		return UpgradeResult{}, err
	}
	abort := func(conflicts []string, format string, args ...any) (UpgradeResult, error) {
		_, _ = ygit.Checkout(ygit.CheckoutOptions{RepoPath: dir, Branch: local})
		discardReplay(dir, localTip)
		restoreBranch()
		return UpgradeResult{Conflicts: conflicts}, fmt.Errorf("src: upgrade aborted: %s; inspect the edits with `bashy src diff %s --base pristine` and reconcile them before retrying", fmt.Sprintf(format, args...), quoteStarterArg(repo))
	}
	// Stage local at the new release, then replay.
	if err := checkoutUnlocked(home, dir, repo, local); err != nil {
		restoreBranch()
		return UpgradeResult{}, err
	}
	if _, err := ygit.Reset(ygit.ResetOpts{RepoPath: dir, Mode: ygit.ResetHard, Commit: newSHA}); err != nil {
		return abort(nil, "reset to %s: %v", shortSHA(newSHA), err)
	}
	// A person's own commits inside the old plain examples/ folder cannot
	// be replayed onto a release where examples/ is a submodule of its
	// own. Carry them across instead: their examples/ delta is committed
	// inside the submodule the release pins, and the checkout's examples
	// pointer follows it, so the upgrade finishes with the change kept.
	carriedExamples, err := carryExamplesAcrossMove(home, dir, repo, oldPristine, localTip, newSHA, commits)
	if err != nil {
		return abort(nil, "carry examples: %v", err)
	}
	if carriedExamples {
		// Pristine only moves its pin here: checking it out would trip
		// over the freshly populated submodule, which stays in place.
		if res, err := ygit.Exec(context.Background(), dir, []string{"update-ref", "refs/heads/" + pristineBranch, newSHA}); err != nil || res.ExitCode != 0 {
			if err == nil {
				err = fmt.Errorf("%s", strings.TrimSpace(res.Stderr))
			}
			return abort(nil, "move pristine: %v", err)
		}
		lineConflicts, lineErr := replayPrincipalLines(home, dir, repo, oldPristine, newSHA, cur, isCarried)
		restoreBranch()
		result.Conflicts = lineConflicts
		return result, lineErr
	}
	for _, c := range commits {
		text, err := diffText(dir, c.parent, c.hash)
		if err != nil {
			return abort(nil, "diff %s: %v", shortSHA(c.hash), err)
		}
		files := parseDiffFiles(text)
		if len(files) == 0 {
			continue
		}
		anc, err := ygit.IsAncestor(dir, c.hash, newSHA)
		if err != nil {
			return abort(nil, "ancestry of %s: %v", shortSHA(c.hash), err)
		}
		if anc || patchUpstream(dir, c.hash, newSHA, files) {
			drop(c)
			continue
		}
		tmp, err := os.CreateTemp("", "src-upgrade-*.patch")
		if err != nil {
			return abort(nil, "temp patch: %v", err)
		}
		tmpName := tmp.Name()
		_, _ = tmp.WriteString(text)
		_ = tmp.Close()
		res, execErr := ygit.Exec(context.Background(), dir, []string{"apply", tmpName})
		_ = os.Remove(tmpName)
		if execErr != nil {
			return abort(overlap(dir, oldPristine, newSHA, files), "replay %s: %v", shortSHA(c.hash), execErr)
		}
		if res.ExitCode != 0 {
			if ok, err := isCarried(text); err != nil {
				return abort(nil, "carried %s: %v", shortSHA(c.hash), err)
			} else if ok {
				drop(c)
				continue
			}
			conflicts := applyFailurePaths(res.Stderr)
			if len(conflicts) == 0 {
				conflicts = overlap(dir, oldPristine, newSHA, files)
			}
			return abort(conflicts, "replay %s conflicts on %s", shortSHA(c.hash), strings.Join(conflicts, ", "))
		}
		if err := stageAll(dir); err != nil {
			return abort(nil, "stage %s: %v", shortSHA(c.hash), err)
		}
		if _, entries, err := ygit.Status(dir); err != nil {
			return abort(nil, "status: %v", err)
		} else if len(entries) == 0 {
			drop(c)
			continue
		}
		name, email := c.authorName, c.authorEmail
		if name == "" {
			name = agentName()
		}
		if email == "" {
			email = "bashy@localhost"
		}
		if err := commitAll(dir, c.message, name, email); err != nil {
			return abort(nil, "commit %s: %v", shortSHA(c.hash), err)
		}
	}
	// Replay held: move pristine under the rebased local.
	if err := moveBranchTo(home, dir, repo, pristineBranch, newSHA); err != nil {
		return abort(nil, "move pristine: %v", err)
	}
	// Replay every per-principal version line onto the new release. A line
	// that conflicts stays exactly where it was and gains a review version
	// under its own namespace; the other lines proceed independently.
	lineConflicts, lineErr := replayPrincipalLines(home, dir, repo, oldPristine, newSHA, cur, isCarried)
	restoreBranch()
	result.Conflicts = lineConflicts
	return result, lineErr
}

// upstreamDigests visits oldPristine..newSHA across all parents. Merge
// commits lead to their constituent changes but aren't themselves patches.
func upstreamDigests(dir, oldPristine, newSHA string) (map[string]bool, error) {
	r, err := gogit.PlainOpen(dir)
	if err != nil {
		return nil, err
	}
	old, err := r.CommitObject(plumbing.NewHash(oldPristine))
	if err != nil {
		return nil, err
	}
	tip, err := r.CommitObject(plumbing.NewHash(newSHA))
	if err != nil {
		return nil, err
	}
	excluded := make(map[plumbing.Hash]bool)
	err = object.NewCommitPreorderIter(old, nil, nil).ForEach(func(c *object.Commit) error {
		excluded[c.Hash] = true
		return nil
	})
	if err != nil {
		return nil, err
	}
	carried := make(map[string]bool)
	err = object.NewCommitPreorderIter(tip, excluded, nil).ForEach(func(c *object.Commit) error {
		if c.NumParents() != 1 {
			return nil
		}
		parent, err := c.Parent(0)
		if err != nil {
			return err
		}
		patch, err := parent.Patch(c)
		if err != nil {
			return err
		}
		if key := commitDiffDigest(patch.String()); key != "" {
			carried[key] = true
		}
		return nil
	})
	return carried, err
}

// commitDiffDigest ignores file order, text blob IDs and hunk offsets.
// Context distinguishes identical edits in different parts of a file.
// Binary patches need their blob IDs because they have no textual hunks.
func commitDiffDigest(text string) string {
	var blocks []string
	for _, block := range strings.Split("\n"+strings.TrimSuffix(text, "\n"), "\ndiff --git ")[1:] {
		binary := strings.Contains(block, "\nBinary files ")
		var normalized strings.Builder
		normalized.WriteString("diff --git ")
		for line := range strings.SplitSeq(block, "\n") {
			switch {
			case !binary && strings.HasPrefix(line, "index "):
				_, mode, ok := strings.Cut(line[len("index "):], " ")
				if !ok {
					continue
				}
				line = "index " + mode
			case strings.HasPrefix(line, "@@ -"):
				line = "@@"
			}
			normalized.WriteString(line)
			normalized.WriteByte('\n')
		}
		blocks = append(blocks, normalized.String())
	}
	if len(blocks) == 0 {
		return ""
	}
	sort.Strings(blocks)
	return fmt.Sprintf("%x", sha256.Sum256([]byte(strings.Join(blocks, ""))))
}

// patchUpstream reports whether the release already carries a local commit's
// change: every path the commit touches is, at newSHA, exactly what the
// commit made it (same blob and mode, or absent where the commit deleted it).
// A change proposed upstream comes back as a different commit (rebuilt on
// the upstream's head, signed off), so ancestry cannot see it, and replaying
// it with git apply fails because its edits are already there.
func patchUpstream(dir, commit, newSHA string, files []string) bool {
	repo, err := gogit.PlainOpen(dir)
	if err != nil {
		return false
	}
	tree := func(rev string) *object.Tree {
		c, err := repo.CommitObject(plumbing.NewHash(rev))
		if err != nil {
			return nil
		}
		t, err := c.Tree()
		if err != nil {
			return nil
		}
		return t
	}
	mine, release := tree(commit), tree(newSHA)
	if mine == nil || release == nil {
		return false
	}
	for _, name := range files {
		a, errA := mine.FindEntry(name)
		b, errB := release.FindEntry(name)
		switch {
		case errA != nil && errB != nil:
			continue // deleted by the commit and absent from the release
		case errA != nil || errB != nil:
			return false
		case a.Hash != b.Hash || a.Mode != b.Mode:
			return false
		}
	}
	return true
}
