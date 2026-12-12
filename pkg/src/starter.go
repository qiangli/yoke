package src

import (
	"fmt"
	"strings"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"
	ygit "github.com/qiangli/yoke/git"
	"github.com/qiangli/yoke/pkg/src/starter"
)

func quoteStarterArg(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func adoptStarterCommand(repo string) string {
	return fmt.Sprintf("bashy src upgrade %s <original-release-commit> --adopt <starter-path>", quoteStarterArg(repo))
}

func readPristine(dir string) (*object.Commit, error) {
	r, err := gogit.PlainOpen(dir)
	if err != nil {
		return nil, err
	}
	ref, err := r.Reference(plumbing.NewBranchReferenceName(pristineBranch), true)
	if err != nil {
		return nil, err
	}
	return r.CommitObject(ref.Hash())
}

func prepareStarterUpgrade(home, dir, repo, revision string, lineage starter.Lineage, base *object.Commit) (string, error) {
	fix := fmt.Sprintf("check the release and source with `bashy src upstream show bashy`, then retry `bashy src upgrade %s <release-commit>`", quoteStarterArg(repo))
	if lineage.Commit == "" {
		fix = "retry with the original starter path and release using `" + adoptStarterCommand(repo) + "`"
	}
	origin, err := originFor(home, "bashy")
	if err != nil {
		return "", fmt.Errorf("src: cannot find the bashy source: %w; %s", err, fix)
	}
	sha, err := starter.ResolveRelease(dir, origin, revision)
	if err != nil {
		return "", fmt.Errorf("src: cannot load bashy release %s: %w; %s", shortSHA(revision), err, fix)
	}
	if sha == lineage.Commit {
		return base.Hash.String(), nil
	}
	if lineage.Commit != "" {
		ancestor, err := ygit.IsAncestor(dir, lineage.Commit, sha)
		if err != nil {
			return "", fmt.Errorf("src: cannot verify bashy release ancestry: %w; %s", err, fix)
		}
		if !ancestor {
			return "", fmt.Errorf("src: %s does not descend from bashy release %s; %s", shortSHA(sha), shortSHA(lineage.Commit), fix)
		}
	}
	r, err := gogit.PlainOpen(dir)
	if err != nil {
		return "", fmt.Errorf("src: open starter checkout: %w; %s", err, fix)
	}
	snapshot, err := starter.Snapshot(r, starter.Lineage{Path: lineage.Path, Commit: sha}, base)
	if err != nil {
		return "", fmt.Errorf("src: cannot pin the example: %w; %s", err, fix)
	}
	if lineage.Commit == "" && snapshot.TreeHash != base.TreeHash {
		return "", fmt.Errorf("src: pristine differs from %s at %s; %s", lineage.Path, shortSHA(sha), fix)
	}
	return snapshot.Hash.String(), nil
}
