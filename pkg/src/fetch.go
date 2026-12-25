package src

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	ygit "github.com/qiangli/yoke/git"
)

// pristineBranch is the local branch fetch leaves at the release commit: the
// known-good point later fetches and audits compare against.
const pristineBranch = "pristine"

// Fetch pins the OSS repo at $BASHY_HOME/src/<host>/<owner>/<repo> on the running binary's
// release commit, creating a local `pristine` branch there. It is
// fail-closed throughout:
//
//   - repos off the OSS allowlist are refused (proprietary origins never
//     land under src/);
//   - without a known release commit it refuses (set $BASHY_SRC_COMMIT in
//     development builds);
//   - the origin is the Sprint 386 offline seed ($BASHY_HOME/seed/<repo>)
//     when present, else the canonical remote — and offline mode without a
//     seed refuses;
//   - a missing commit (tampered or mismatched seed/remote) aborts and the
//     partial checkout is removed;
//   - an existing checkout anywhere but the release commit is refused, never
//     clobbered; an existing checkout already there is a no-op.
//
// Protected-manifest files land read-only. All git work goes through yoke's
// pure-Go git client: no shell-outs.
func Fetch(home, repo string) (string, error) {
	return fetch(home, repo, os.Stderr)
}

func fetch(home, repo string, notices io.Writer) (string, error) {
	if home == "" {
		home = Home()
	}
	if msg, declared, err := fetchDeclared(home, repo, notices); declared {
		return msg, err
	}
	origin, err := originFor(home, repo)
	if err != nil {
		if _, oss := allowedRepos[repo]; !oss {
			return "", fmt.Errorf("%w. Fix: to bring in a repository of your own, declare it with `bashy src fetch %s --from <url-or-checkout>`", err, repo)
		}
		return "", err
	}
	commit := ReleaseCommit()
	if commit == "" {
		return "", fmt.Errorf("src: no release commit known (development build without VCS stamp; set $%s to fetch)", commitOverrideEnv)
	}
	dest, alias, err := resolveCheckoutWithNotices(home, repo, true, notices)
	stack := repo == dhntBashyCheckout
	if err == nil {
		if stack {
			return fetchExistingStack(dest, commit)
		}
		return fetchExisting(home, dest, alias, commit)
	}
	if !errors.Is(err, errCheckoutMissing) {
		return "", err
	}
	if err := requireVacant(dest); err != nil {
		return "", err
	}
	if !stack {
		repo = alias
	}
	if Offline() && (strings.HasPrefix(origin, "http://") || strings.HasPrefix(origin, "https://") || strings.HasPrefix(origin, "git@")) {
		return "", fmt.Errorf("src: %s is not cached and BASHY_OFFLINE=1 forbids downloading it (install the Sprint 386 seed at %s)",
			repo, filepath.Join(SeedDir(home), repo))
	}
	target := dest
	if err := os.MkdirAll(filepath.Dir(target), 0755); err != nil {
		return "", err
	}
	dest, err = os.MkdirTemp(filepath.Dir(target), ".fetch-*")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dest)
	if _, err := ygit.Clone(ygit.CloneOptions{URL: origin, Path: dest}); err != nil {
		return "", fmt.Errorf("src: clone %s: %w", repo, err)
	}
	if stack {
		// The release commit belongs to the bashy submodule; the stack is
		// pinned at the commit that carries it.
		if commit, err = stackPin(dest, commit); err != nil {
			return "", err
		}
	}
	if _, err := ygit.Checkout(ygit.CheckoutOptions{RepoPath: dest, Branch: commit}); err != nil {
		return "", fmt.Errorf("src: refusing %s: commit %s not found in %s (%v)", repo, shortSHA(commit), origin, err)
	}
	rev, err := ygit.RevParse(ygit.RevParseOptions{RepoPath: dest})
	if err != nil {
		return "", fmt.Errorf("src: verify %s: %w", repo, err)
	}
	if rev.Hash != commit {
		return "", fmt.Errorf("src: refusing %s: checkout at %s, want release commit %s", repo, shortSHA(rev.Hash), shortSHA(commit))
	}
	if err := ensurePristine(dest, repo); err != nil {
		return "", err
	}
	if err := protectFiles(dest, repo); err != nil {
		return "", err
	}
	if err := os.Rename(dest, target); err != nil {
		if present, _ := checkoutExists(target); present {
			if stack {
				return fetchExistingStack(target, commit)
			}
			return fetchExisting(home, target, repo, commit)
		}
		return "", fmt.Errorf("src: install checkout at %s: %w", target, err)
	}
	// Hydrate in place: submodule checkouts record where they live, and
	// a failure here is finished by fetching again.
	if err := hydrateFetched(target, repo, false); err != nil {
		return "", err
	}
	return fmt.Sprintf("fetched %s at %s from %s", repo, shortSHA(commit), origin), nil
}

// fetchExisting handles a present checkout: exact-commit match is a no-op,
// a move an earlier upgrade left pending is finished, and anything else is
// refused (a tampered or mismatched tree must never be silently kept or
// clobbered).
func fetchExisting(home, dest, repo, commit string) (string, error) {
	rev, err := ygit.RevParse(ygit.RevParseOptions{RepoPath: dest})
	if err != nil {
		return "", fmt.Errorf("src: refusing %s: %v", dest, err)
	}
	if rev.Hash != commit && PendingRelease(dest) == commit {
		// An upgrade found the checkout in use and kept it working. This
		// run is the later one that moves it: retry, and keep it again
		// only if its files are still held open.
		result, err := upgradeCheckout(home, dest, repo, commit, "")
		if err != nil {
			return "", err
		}
		if PendingRelease(dest) == commit {
			return fmt.Sprintf("%s kept at %s while it is in use; it moves to %s once nothing runs from it (%s)",
				dest, shortSHA(rev.Hash), shortSHA(commit), inUseFix(repo)), nil
		}
		if err := hydrateFetched(dest, repo, false); err != nil {
			return "", err
		}
		if conflicts := result.Conflicts; len(conflicts) > 0 {
			return fmt.Sprintf("%s moved to %s; review versions wait for: %s", dest, shortSHA(commit), strings.Join(conflicts, ", ")), nil
		}
		return fmt.Sprintf("%s moved to %s (the move kept while it was in use is done)", dest, shortSHA(commit)), nil
	}
	if rev.Hash != commit {
		return "", fmt.Errorf("src: refusing %s: checkout at %s, want release commit %s. Fix: move it to this release, keeping local commits, with `bashy src upgrade %s %s`",
			dest, shortSHA(rev.Hash), shortSHA(commit), quoteStarterArg(repo), commit)
	}
	if err := ensurePristine(dest, repo); err != nil {
		return "", err
	}
	if err := hydrateFetched(dest, repo, false); err != nil {
		return "", err
	}
	return fmt.Sprintf("%s already at %s (no-op)", dest, shortSHA(commit)), nil
}

// ensurePristine creates (or confirms) the local `pristine` branch at HEAD —
// callers guarantee HEAD is the release commit — and checks it out.
func ensurePristine(dest, repo string) error {
	if _, _, err := ygit.Branch(ygit.BranchOptions{RepoPath: dest, Name: pristineBranch}); err != nil {
		return fmt.Errorf("src: branch %s: %w", pristineBranch, err)
	}
	cur, err := currentBranch(dest)
	if err != nil {
		return err
	}
	if cur == pristineBranch {
		return nil
	}
	if err := unlockRepo(dest, repo); err != nil {
		return err
	}
	if _, err := ygit.Checkout(ygit.CheckoutOptions{RepoPath: dest, Branch: pristineBranch}); err != nil {
		_ = relockRepo(dest, repo)
		return fmt.Errorf("src: checkout %s: %w", pristineBranch, err)
	}
	return relockRepo(dest, repo)
}

// protectFiles leaves every file under a protected-manifest prefix read-only.
// The .git directory is excluded: integrity tooling must keep working.
func protectFiles(dest, repo string) error {
	return filepath.WalkDir(dest, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == ".git" {
				return filepath.SkipDir
			}
			return nil
		}
		rel, err := filepath.Rel(dest, path)
		if err != nil {
			return err
		}
		if matchProt(repo, filepath.ToSlash(rel)) == nil {
			return nil
		}
		if err := os.Chmod(path, 0o444); err != nil {
			return fmt.Errorf("src: protect %s: %w", rel, err)
		}
		return nil
	})
}

func shortSHA(s string) string {
	if len(s) > 12 {
		return s[:12]
	}
	return s
}
