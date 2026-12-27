package git

import (
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/go-git/go-billy/v5/osfs"
	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing/cache"
	"github.com/go-git/go-git/v5/storage/filesystem"
	"github.com/go-git/go-git/v5/storage/filesystem/dotgit"
)

// openLinked opens the repository whose worktree contains dir (searching
// upward when detect is set), resolving a linked worktree's commondir
// itself. go-git's EnableDotGitCommonDir reads commondir without closing
// the file (v5.19 dotGitCommonDirectory): a descriptor leak on Unix, and
// on Windows the open handle makes `worktree remove` fail to delete the
// admin directory.
func openLinked(dir string, detect bool) (*gogit.Repository, error) {
	if err := repositoryEnvironment(dir, "repository access"); err != nil {
		return nil, err
	}
	return openLinkedAt(dir, detect)
}

// openLinkedAt is for internal lookups after checking the command's working
// directory. Relative GIT_DIR values are relative to that original directory.
func openLinkedAt(dir string, detect bool) (*gogit.Repository, error) {
	repo, err := openLinkedStorage(dir, detect)
	if err != nil {
		return nil, err
	}
	st, ok := repo.Storer.(*filesystem.Storage)
	if !ok {
		return repo, nil
	}
	cfg, err := st.Config()
	if err != nil {
		return nil, err
	}
	if cfg.Raw.HasSection("include") || cfg.Raw.HasSection("includeIf") || cfg.Raw.Section("extensions").HasOption("worktreeconfig") {
		root, common, e := mainGitDir(dir)
		if e != nil {
			common = st.Filesystem().Root()
			st.ReadExpandedConfig = func() (*config.Config, error) {
				return configFromPaths(common, []string{filepath.Join(common, "config")})
			}
		} else {
			st.ReadExpandedConfig = func() (*config.Config, error) { return localConfigForWorktree(root, common) }
		}
	}
	return repo, nil
}

func openLinkedStorage(dir string, detect bool) (*gogit.Repository, error) {
	root, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	for {
		if _, err := os.Lstat(filepath.Join(root, ".git")); err == nil {
			break
		}
		if bareGitDir(root) {
			return gogit.PlainOpen(root)
		}
		parent := filepath.Dir(root)
		if detect && discoveryCeiling(parent) && parent != root {
			return nil, errDiscoveryCeiling
		}
		if !detect || parent == root {
			return gogit.PlainOpenWithOptions(dir, &gogit.PlainOpenOptions{DetectDotGit: detect})
		}
		root = parent
	}
	gitDir, err := resolveGitDir(root)
	if err != nil {
		return gogit.PlainOpenWithOptions(root, &gogit.PlainOpenOptions{})
	}
	data, err := os.ReadFile(filepath.Join(gitDir, "commondir"))
	if err != nil {
		// Not a linked worktree: go-git's own open has nothing to leak.
		return gogit.PlainOpenWithOptions(root, &gogit.PlainOpenOptions{})
	}
	common := strings.TrimSpace(string(data))
	if !filepath.IsAbs(common) {
		common = filepath.Join(gitDir, common)
	}
	if _, err := os.Stat(common); err != nil {
		return nil, gogit.ErrRepositoryIncomplete
	}
	fs := dotgit.NewRepositoryFilesystem(osfs.New(gitDir), osfs.New(common))
	return gogit.Open(filesystem.NewStorage(fs, cache.NewObjectLRUDefault()), osfs.New(root))
}

var errDiscoveryCeiling = errors.New("not a git repository (discovery stopped at GIT_CEILING_DIRECTORIES)")

func discoveryCeiling(parent string) bool {
	value := os.Getenv("GIT_CEILING_DIRECTORIES")
	if value == "" || os.Getenv("GIT_DIR") != "" {
		return false
	}
	if physical, e := filepath.EvalSymlinks(parent); e == nil {
		parent = physical
	}
	resolve := true
	for _, entry := range filepath.SplitList(value) {
		if entry == "" {
			resolve = false
			continue
		}
		if !filepath.IsAbs(entry) {
			continue
		}
		if resolve {
			if real, e := filepath.EvalSymlinks(entry); e == nil {
				entry = real
			}
		}
		if filepath.Clean(entry) == parent {
			return true
		}
	}
	return false
}

func bareGitDir(path string) bool {
	if fi, e := os.Stat(filepath.Join(path, "HEAD")); e != nil || !fi.Mode().IsRegular() {
		return false
	}
	fi, e := os.Stat(filepath.Join(path, "objects"))
	return e == nil && fi.IsDir()
}
