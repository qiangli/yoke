package starter

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/object"
	ygit "github.com/qiangli/yoke/git"
	srchome "github.com/qiangli/yoke/pkg/src/home"
)

const Repo = "qiangli/bashy"

type Lineage struct {
	Path   string
	Commit string
}

func ValidPath(path string) bool {
	dir, name, ok := strings.Cut(path, "/")
	return ok && (dir == "examples" || dir == "optional") &&
		name != "" && name != "." && name != ".." && !strings.ContainsAny(name, "/\\\r\n\x00")
}

func ReadLineage(base *object.Commit) Lineage {
	var lineage Lineage
	var repo string
	// The snapshot writer puts the lineage in the final paragraph.
	message := strings.TrimSpace(base.Message)
	paragraph := message
	if split := strings.LastIndex(message, "\n\n"); split >= 0 {
		paragraph = message[split+2:]
	}
	for _, line := range strings.Split(paragraph, "\n") {
		key, value, _ := strings.Cut(line, ": ")
		switch key {
		case "Upstream-Repo":
			repo = value
		case "Upstream-Path":
			lineage.Path = value
		case "Upstream-Commit":
			lineage.Commit = value
		}
	}
	if repo == Repo && ValidPath(lineage.Path) && plumbing.IsHash(lineage.Commit) {
		return lineage
	}
	return Lineage{}
}

// Source identifies a shipped example in an installed checkout, seed,
// a checkout of the canonical bashy repository, or a checkout with the
// running release object.
func Source(home, source string) (root, path string) {
	if resolved, err := filepath.EvalSymlinks(source); err == nil {
		source = resolved
	}
	parent := filepath.Dir(source)
	path = filepath.Base(parent) + "/" + filepath.Base(source)
	if !ValidPath(path) {
		return "", ""
	}
	root = filepath.Dir(parent)
	flat := filepath.Join(home, "src", "bashy")
	for _, candidate := range []string{
		srchome.RelocatedCheckout(flat),
		filepath.Join(home, "src", "github.com", "qiangli", "bashy"),
		filepath.Join(home, "src", "github.com", "dhnt", "bashy"),
		filepath.Join(home, "seed", "bashy"),
	} {
		if resolved, err := filepath.EvalSymlinks(candidate); err == nil && resolved == root {
			return root, path
		}
	}
	if r, err := gogit.PlainOpen(root); err == nil {
		if release := ReleaseCommit(); plumbing.IsHash(release) {
			if _, err := r.CommitObject(plumbing.NewHash(release)); err == nil {
				return root, path
			}
		}
		if remote, err := r.Remote("origin"); err == nil {
			for _, url := range remote.Config().URLs {
				switch strings.TrimSuffix(url, ".git") {
				case "https://github.com/qiangli/bashy", "git@github.com:qiangli/bashy", "ssh://git@github.com/qiangli/bashy":
					return root, path
				}
			}
		}
	}
	return "", ""
}

func FetchRelease(dir, origin string) error {
	_, err := ygit.Fetch(ygit.FetchOptions{RepoPath: dir, Remote: origin, RefSpecs: []string{"+refs/heads/*:refs/remotes/installation/*"}})
	return err
}

func ResolveRelease(dir, origin, revision string) (string, error) {
	if !plumbing.IsHash(revision) {
		return "", errors.New("a full bashy release SHA is required")
	}
	sha, err := ygit.ResolveCommit(dir, revision)
	if err != nil {
		if strings.TrimSpace(os.Getenv("BASHY_OFFLINE")) == "1" && !filepath.IsAbs(origin) {
			return "", errors.New("offline mode requires a local bashy seed")
		}
		if err := FetchRelease(dir, origin); err != nil {
			return "", err
		}
		if sha, err = ygit.ResolveCommit(dir, revision); err != nil {
			return "", err
		}
	}
	// Follow the examples commit this release pins, fetching its objects
	// when the release carries examples/ as a submodule of its own.
	r, err := gogit.PlainOpen(dir)
	if err != nil {
		return "", err
	}
	release, err := r.CommitObject(plumbing.NewHash(sha))
	if err != nil {
		return "", err
	}
	if err := ensureExamplesObjects(r, release); err != nil {
		return "", err
	}
	return sha, nil
}

// pinnedExamples returns the commit the release tree pins for examples/
// and the URL its .gitmodules names, when examples/ is a submodule.
func pinnedExamples(release *object.Commit) (plumbing.Hash, string, bool, error) {
	tree, err := release.Tree()
	if err != nil {
		return plumbing.ZeroHash, "", false, err
	}
	entry, err := tree.FindEntry("examples")
	if err != nil || entry.Mode != filemode.Submodule {
		return plumbing.ZeroHash, "", false, nil
	}
	f, err := tree.File(".gitmodules")
	if err != nil {
		return entry.Hash, "", true, nil
	}
	contents, err := f.Contents()
	if err != nil {
		return plumbing.ZeroHash, "", false, err
	}
	var url string
	inSection := false
	for _, line := range strings.Split(contents, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "[") {
			inSection = line == `[submodule "examples"]`
			continue
		}
		if !inSection {
			continue
		}
		if k, v, ok := strings.Cut(line, "="); ok && strings.TrimSpace(k) == "url" {
			url = strings.TrimSpace(v)
		}
	}
	return entry.Hash, url, true, nil
}

// ensureExamplesObjects makes the pinned examples commit readable in r,
// fetching it from the submodule URL when the release has moved examples/
// out and the objects are not here yet. Only the pinned commit is accepted.
func ensureExamplesObjects(r *gogit.Repository, release *object.Commit) error {
	pin, url, ok, err := pinnedExamples(release)
	if err != nil || !ok {
		return err
	}
	if _, err := r.CommitObject(pin); err == nil {
		return nil
	}
	if url == "" {
		return fmt.Errorf("starter: release pins examples at %s but names no submodule URL. Fix: fetch bashy again with `bashy src fetch bashy`", pin)
	}
	if strings.TrimSpace(os.Getenv("BASHY_OFFLINE")) == "1" &&
		(strings.Contains(url, "://") && !strings.HasPrefix(url, "file://") || strings.HasPrefix(url, "git@")) {
		return fmt.Errorf("starter: examples %s is not cached and offline mode forbids downloading it from %s. Fix: run `bashy src fetch bashy` again while online", pin, url)
	}
	remote, err := r.CreateRemote(&config.RemoteConfig{
		Name: "examples-fetch",
		URLs: []string{url},
	})
	if err != nil {
		if remote, err = r.Remote("examples-fetch"); err != nil {
			return err
		}
	}
	defer func() { _ = r.DeleteRemote("examples-fetch") }()
	if err := remote.Fetch(&gogit.FetchOptions{
		RemoteName: "examples-fetch",
		RefSpecs:   []config.RefSpec{"+refs/heads/*:refs/remotes/examples-fetch/*"},
	}); err != nil && !errors.Is(err, gogit.NoErrAlreadyUpToDate) {
		return fmt.Errorf("starter: fetch examples from %s: %w", url, err)
	}
	if _, err := r.CommitObject(pin); err != nil {
		return fmt.Errorf("starter: examples commit %s not found in %s after fetching it; the pinned commit is required and a moved branch is not accepted. Fix: fetch bashy again with `bashy src fetch bashy`", pin, url)
	}
	return nil
}

func storeSnapshot(r *gogit.Repository, commit object.Commit) (plumbing.Hash, error) {
	encoded := r.Storer.NewEncodedObject()
	if err := commit.Encode(encoded); err != nil {
		return plumbing.ZeroHash, err
	}
	return r.Storer.SetEncodedObject(encoded)
}

func Snapshot(r *gogit.Repository, lineage Lineage, parent *object.Commit) (*object.Commit, error) {
	release, err := r.CommitObject(plumbing.NewHash(lineage.Commit))
	if err != nil {
		return nil, err
	}
	tree, err := release.Tree()
	if err != nil {
		return nil, err
	}
	var subtree *object.Tree
	if rest, isExamples := strings.CutPrefix(lineage.Path, "examples/"); isExamples {
		// examples/ may be a submodule of its own in this release: take
		// the subtree from the commit the release pins for it.
		if err := ensureExamplesObjects(r, release); err != nil {
			return nil, err
		}
		pin, _, pinned, err := pinnedExamples(release)
		if err != nil {
			return nil, err
		}
		if pinned {
			examplesCommit, err := r.CommitObject(pin)
			if err != nil {
				return nil, err
			}
			examplesTree, err := examplesCommit.Tree()
			if err != nil {
				return nil, err
			}
			subtree, err = examplesTree.Tree(rest)
			if err != nil {
				return nil, fmt.Errorf("%s is missing at %s: %w", lineage.Path, lineage.Commit, err)
			}
		}
	}
	if subtree == nil {
		var err error
		subtree, err = tree.Tree(lineage.Path)
		if err != nil {
			return nil, fmt.Errorf("%s is missing at %s: %w", lineage.Path, lineage.Commit, err)
		}
	}
	snapshot := &object.Commit{
		TreeHash: subtree.Hash, Author: release.Author, Committer: release.Committer,
		Message: fmt.Sprintf("Import shipped example\n\nUpstream-Repo: %s\nUpstream-Path: %s\nUpstream-Commit: %s\n",
			Repo, lineage.Path, lineage.Commit),
	}
	if parent != nil {
		snapshot.ParentHashes = []plumbing.Hash{parent.Hash}
	}
	snapshot.Hash, err = storeSnapshot(r, *snapshot)
	return snapshot, err
}

// RecordImport pins pristine to the shipped tree in a fresh import.
// Differences in the supplied directory are retained as a local commit.
func RecordImport(dir, origin, path string) error {
	sha, err := ResolveRelease(dir, origin, ReleaseCommit())
	if err != nil {
		return err
	}
	r, err := gogit.PlainOpen(dir)
	if err != nil {
		return err
	}
	head, err := r.Head()
	if err != nil {
		return err
	}
	imported, err := r.CommitObject(head.Hash())
	if err != nil {
		return err
	}
	base, err := Snapshot(r, Lineage{Path: path, Commit: sha}, nil)
	if err != nil {
		return err
	}
	local := base.Hash
	if imported.TreeHash != base.TreeHash {
		imported.ParentHashes = []plumbing.Hash{base.Hash}
		imported.Message = "Import local changes to shipped example\n"
		local, err = storeSnapshot(r, *imported)
		if err != nil {
			return err
		}
	}
	if err := r.Storer.SetReference(plumbing.NewHashReference(head.Name(), local)); err != nil {
		return err
	}
	return r.Storer.SetReference(plumbing.NewHashReference(plumbing.NewBranchReferenceName("pristine"), base.Hash))
}
