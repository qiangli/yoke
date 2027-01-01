package src

import (
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/qiangli/yoke/pkg/shape/slot"
	"github.com/qiangli/yoke/pkg/shape/state"
	"golang.org/x/mod/semver"
)

// Derive the restore list from existing shape release tags. Do not prune the
// tags themselves: history, compatibility comparisons and offers need them.
func checkpointLimit() int {
	limit, err := strconv.Atoi(os.Getenv("BASHY_SHAPE_CHECKPOINTS"))
	if err != nil || limit < 1 || limit > 3 {
		limit = 3
	}
	return limit
}

func checkpoints(releases []ReleaseTag) []ReleaseTag {
	limit := checkpointLimit()
	var kept []ReleaseTag
	for _, r := range releases {
		if !r.checkpoint {
			continue
		}
		kept = append(kept, r)
		if len(kept) == limit {
			break
		}
	}
	return kept
}

func checkpointError(app string, kept []ReleaseTag, last string) error {
	var names []string
	for _, r := range kept {
		names = append(names, r.Version)
	}
	list, fix := "none", "bashy shape history "+app
	if len(names) > 0 {
		list = strings.Join(names, ", ")
		fix = "bashy shape restore " + app + " " + names[0]
	} else if last != "" {
		fix = "bashy shape undo " + app
	}
	return fmt.Errorf("src: restore refused: choose a kept checkpoint (%s) or the last known good version; run %s", list, fix)
}

func requireCheckpoint(home, app, principal, revision, last string) error {
	if revision != "" && revision == last {
		return nil
	}
	tags, err := Releases(home, app, principal)
	if err != nil {
		return err
	}
	kept := checkpoints(tags)
	for _, r := range kept {
		if r.Revision == revision {
			return nil
		}
	}
	return checkpointError(app, kept, last)
}

// CheckProgramRestore guards a resolved host revision before its program gate.
func CheckProgramRestore(home, app, principal, revision string) error {
	store, err := state.OpenAt(home, app, principal)
	if err != nil {
		return err
	}
	st, err := store.Read()
	if err != nil {
		return err
	}
	if err = requireCheckpoint(home, app, principal, revision, st.LastKnownGood); err != nil {
		return err
	}
	dir, err := repoDir(home, app)
	if err != nil {
		return err
	}
	if err := checkForwardOnly(home, app, dir, principal, st.ActiveRevision, revision); err != nil {
		return err
	}
	return checkReadable(dir, revision, st.DataSchema)
}

// Build files are shared, unlike the restore lists. Retire a private release
// only when enough newer public or same-principal checkpoints displace it.
// Public releases stay while any principal could still restore them.
func pruneCheckpointBuilds(home, app string, repo *gogit.Repository) error {
	tags, err := collectReleases(repo, func(string) bool { return true })
	if err != nil {
		return err
	}
	kept, retired := map[string]bool{}, map[string]bool{}
	seen := map[string]int{}
	limit := checkpointLimit()
	for _, tag := range tags {
		if !tag.checkpoint {
			continue
		}
		ns := semver.Prerelease(tag.Version)
		count := seen[""]
		if ns != "" {
			count += seen[ns]
		}
		seen[ns]++
		if count >= limit {
			retired[tag.Revision] = true
		} else {
			kept[tag.Revision] = true
		}
	}
	if len(retired) == 0 {
		return nil
	}
	// Never evict an active or last-known-good build, even after pruning its label.
	selected, err := state.SelectedRevisions(home, app)
	if err != nil {
		return err
	}
	for _, rev := range selected {
		kept[rev] = true
	}
	for rev := range kept {
		delete(retired, rev)
	}
	slots := slot.Store{Home: home, App: app}
	if err = slots.Prune(retired); err != nil {
		return err
	}

	// Web server binaries are keyed by Git tree, not revision.
	if _, err = os.Stat(filepath.Join(home, "shape-cache", app)); os.IsNotExist(err) {
		return nil
	}
	trees := map[string]bool{}
	for rev := range retired {
		c, err := repo.CommitObject(plumbing.NewHash(rev))
		if err != nil {
			return err
		}
		trees[c.TreeHash.String()] = true
	}
	for rev := range kept {
		if c, err := repo.CommitObject(plumbing.NewHash(rev)); err == nil {
			delete(trees, c.TreeHash.String())
		}
	}
	root, err := os.OpenRoot(home)
	if err != nil {
		return err
	}
	defer root.Close()
	for tree := range trees {
		dir := path.Join("shape-cache", app, tree)
		// "server" is a build from before the name carried the check's version.
		builds, err := fs.Glob(root.FS(), path.Join(dir, "server*"))
		if err != nil {
			return err
		}
		for _, name := range builds {
			if err = root.Remove(filepath.FromSlash(name)); err != nil && !os.IsNotExist(err) {
				return err
			}
		}
	}
	return nil
}
