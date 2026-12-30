package git

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/format/index"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/go-git/go-git/v5/storage/filesystem"
)

func commandIndexPath(dir, name string) string {
	if root, _, err := mainGitDir(dir); err == nil {
		dir = root
	}
	resolved, err := ResolvePath(dir, name, true)
	if err != nil {
		return name
	} // Exec checks this before dispatch.
	return resolved
}

// openRepo opens the git repository at or above dir. A ".git" FILE
// (linked worktree or submodule-style gitdir pointer) opens with
// go-git's commondir support so objects/refs resolve from the shared
// store; without it every read in a linked worktree fails with
// "object not found". Plain directories are unaffected.
func openRepo(dir string) (*gogit.Repository, error) {
	r, err := openLinkedAt(dir, true)
	if err != nil {
		return nil, err
	}
	r = withAlternates(r)
	if name := os.Getenv("GIT_INDEX_FILE"); name != "" {
		name = commandIndexPath(dir, name)
		name, err = filepath.Abs(name)
		if err != nil {
			return nil, err
		}
		storage, ok := r.Storer.(*filesystem.Storage)
		if !ok {
			return nil, ErrUnsupported
		}
		storage.SetIndexPath(name)
	}
	return r, nil
}

// objectPresent reports a missing object. go-git's HasEncodedObject does not
// look in the stores that objects/info/alternates names; its reader does.
func objectPresent(repo *gogit.Repository, hash plumbing.Hash) error {
	err := repo.Storer.HasEncodedObject(hash)
	if errors.Is(err, plumbing.ErrObjectNotFound) {
		_, err = repo.Storer.EncodedObject(plumbing.AnyObject, hash)
	}
	return err
}

// makeInfoDir makes the info and hooks folders that git's template brings:
// people and tools write info/exclude or hooks/* without making their folders.
func makeInfoDir(gitDir string) error {
	for _, sub := range []string{"info", "hooks"} {
		if err := os.MkdirAll(filepath.Join(gitDir, sub), 0o755); err != nil {
			return err
		}
	}
	return nil
}

// withAlternates reopens r with an unconfined alternates reader when its
// object store borrows objects through objects/info/alternates (clone
// --reference, submodules). Without it go-git cannot see those objects
// and reports every file as a staged addition; see openStatusRepository.
// Linked worktrees (commondir) keep the plain open.
func withAlternates(r *gogit.Repository) *gogit.Repository {
	wt, err := r.Worktree()
	if err != nil {
		return r
	}
	root := wt.Filesystem.Root()
	gitDir, err := resolveGitDir(root)
	if err != nil {
		return r
	}
	if _, err := os.Stat(filepath.Join(gitDir, "commondir")); err == nil {
		return r
	}
	if _, err := os.Stat(filepath.Join(gitDir, "objects", "info", "alternates")); err != nil {
		return r
	}
	if alt, err := openStatusRepository(root); err == nil {
		return alt
	}
	return r
}

func resolveRevParseObject(repo *gogit.Repository, dir, spec string) (plumbing.Hash, string, error) {
	if strings.HasPrefix(spec, ":0:") {
		spec = ":" + spec[3:]
	}
	if strings.HasPrefix(spec, ":") && len(spec) > 1 && !strings.HasPrefix(spec, ":/") && !strings.HasPrefix(spec, ":.") && !(len(spec) > 2 && spec[2] == ':') {
		idx, err := repo.Storer.Index()
		if err != nil {
			return plumbing.ZeroHash, "", err
		}
		for _, entry := range idx.Entries {
			if entry.Name == spec[1:] && entry.Stage == 0 {
				return entry.Hash, "", nil
			}
		}
		return plumbing.ZeroHash, "", plumbing.ErrObjectNotFound
	}
	return resolveReadObjectWithWarn(repo, dir, spec)
}
func nativeRevParse(ctx context.Context, dir string, args []string) (*ExecResult, error) {
	if len(args) == 0 {
		return nil, ErrUnsupported
	}

	if format, ok := strings.CutPrefix(args[0], "--path-format="); ok {
		if format != "absolute" && format != "relative" || len(args) < 2 {
			return nil, ErrUnsupported
		}
		var result ExecResult
		for i := 1; i < len(args); i++ {
			query := args[i : i+1]
			if args[i] == "--git-path" && i+1 < len(args) {
				query = args[i : i+2]
				i++
			}
			part, err := nativeRevParse(ctx, dir, query)
			if err != nil || part.ExitCode != 0 {
				return part, err
			}
			switch query[0] {
			case "--git-dir", "--git-common-dir", "--git-path", "--show-toplevel":
				path := strings.TrimSuffix(part.Stdout, "\n")
				base, err := filepath.Abs(dir)
				if err != nil {
					return nil, err
				}
				if physical, e := filepath.EvalSymlinks(base); e == nil {
					base = physical
				}
				if !filepath.IsAbs(path) {
					path = filepath.Join(base, path)
				}
				if query[0] == "--git-path" && filepath.Clean(query[1]) == filepath.Join("info", "grafts") {
					if v, ok := os.LookupEnv("GIT_GRAFT_FILE"); ok && v == "" {
						return &ExecResult{ExitCode: 128, Stderr: "fatal: The empty string is not a valid path\n"}, nil
					}
					if resolved, e := filepath.EvalSymlinks(path); e == nil {
						path = resolved
					}
				}
				if format == "relative" {
					path, err = filepath.Rel(base, path)
					if err != nil {
						return nil, err
					}
				}
				if format == "relative" && (path == "." || filepath.Base(path) == "..") {
					path += string(filepath.Separator)
				}
				part.Stdout = filepath.ToSlash(path) + "\n"
			}
			result.Stdout += part.Stdout
		}
		return &result, nil
	}
	queries := []string{"--show-cdup", "--show-toplevel", "--show-prefix", "--git-dir", "--absolute-git-dir", "--git-common-dir", "--is-inside-work-tree", "--is-inside-git-dir", "--is-bare-repository", "--git-path"}
	if len(args) > 1 && slices.Contains(queries, args[0]) && !(len(args) == 2 && args[0] == "--git-path") {
		var result ExecResult
		for len(args) > 0 {
			if !slices.Contains(queries, args[0]) {
				return nil, ErrUnsupported
			}
			n := 1
			if args[0] == "--git-path" {
				n = 2
			}
			if len(args) < n {
				return nil, ErrUnsupported
			}
			part, err := nativeRevParse(ctx, dir, args[:n])
			if err != nil {
				return nil, err
			}
			result.Stdout += part.Stdout
			if part.ExitCode != 0 {
				result.ExitCode, result.Stderr = part.ExitCode, part.Stderr
				break
			}
			args = args[n:]
		}
		return &result, nil
	}

	// Identify supported flag shapes first. Unrecognized flags return ErrUnsupported
	// immediately so callers fall back to the host git binary.
	switch {
	case args[0] == "--git-path" && len(args) == 2:
	case args[0] == "--git-common-dir" && len(args) == 1:
	case args[0] == "--show-cdup" && len(args) == 1:
	case args[0] == "--symbolic-full-name" && len(args) == 2:
	case args[0] == "--show-toplevel" && len(args) == 1:
	case args[0] == "--show-prefix" && len(args) == 1:
	case args[0] == "--git-dir" && len(args) == 1:
	case args[0] == "--absolute-git-dir" && len(args) == 1:
	case args[0] == "--is-inside-work-tree" && len(args) == 1:
	case args[0] == "--is-inside-git-dir" && len(args) == 1:
	case args[0] == "--is-bare-repository" && len(args) == 1:
	case args[0] == "--abbrev-ref" && len(args) == 2:
	case (args[0] == "--short" || strings.HasPrefix(args[0], "--short=")) && len(args) <= 2:
	case args[0] == "--verify" || (len(args) > 1 && (args[0] == "-q" || args[0] == "--quiet" || args[1] == "--verify")):
	case args[0] != "" && !strings.HasPrefix(args[0], "-"):
	default:
		return nil, ErrUnsupported
	}

	repo, err := openRepo(dir)
	if err != nil {
		return &ExecResult{
			Stderr:   "fatal: not a git repository (or any of the parent directories): .git\n",
			ExitCode: 128,
		}, nil
	}

	absDir, aerr := filepath.Abs(dir)
	if aerr == nil {
		if r, rerr := filepath.EvalSymlinks(absDir); rerr == nil {
			absDir = r
		}
	} else {
		absDir = dir
	}
	absDir = filepath.Clean(absDir)

	var worktreeRoot string
	var wt *gogit.Worktree
	var wtErr error
	if repo != nil {
		wt, wtErr = repo.Worktree()
		if wtErr == nil && wt != nil && wt.Filesystem != nil {
			worktreeRoot = wt.Filesystem.Root()
			if r, rerr := filepath.EvalSymlinks(worktreeRoot); rerr == nil {
				worktreeRoot = r
			}
			worktreeRoot = filepath.Clean(worktreeRoot)
		}
	}

	var gitDir string
	if s, ok := repoFilesystemStorage(repo.Storer); ok && s.Filesystem() != nil {
		gitDir = s.Filesystem().Root()
	} else if wt != nil && wt.Filesystem != nil {
		gitDir = filepath.Join(wt.Filesystem.Root(), ".git")
	}
	if gitDir != "" {
		if r, rerr := filepath.EvalSymlinks(gitDir); rerr == nil {
			gitDir = r
		}
		gitDir = filepath.Clean(gitDir)
	}

	switch {
	case args[0] == "--symbolic-full-name":
		for _, pattern := range plumbing.RefRevParseRules {
			ref, e := repo.Reference(plumbing.ReferenceName(fmt.Sprintf(pattern, args[1])), true)
			if e == nil {
				return &ExecResult{Stdout: ref.Name().String() + "\n"}, nil
			}
		}
		if _, _, e := resolveRevParseObject(repo, dir, args[1]); e != nil {
			return nil, ErrUnsupported
		}
		return &ExecResult{}, nil
	case args[0] == "--show-cdup":
		if worktreeRoot == "" || absDir == gitDir || strings.HasPrefix(absDir, gitDir+string(filepath.Separator)) {
			return &ExecResult{}, nil
		}
		rel, e := filepath.Rel(absDir, worktreeRoot)
		if e != nil {
			return nil, e
		}
		if rel == "." {
			rel = ""
		} else {
			rel = filepath.ToSlash(rel) + "/"
		}
		return &ExecResult{Stdout: rel + "\n"}, nil
	case args[0] == "--show-toplevel":
		if wtErr != nil || worktreeRoot == "" {
			return &ExecResult{
				Stderr:   "fatal: this operation must be run in a work tree\n",
				ExitCode: 128,
			}, nil
		}
		// Host git prints forward slashes on every OS (C:/... on Windows).
		return &ExecResult{Stdout: filepath.ToSlash(worktreeRoot) + "\n"}, nil

	case args[0] == "--show-prefix":
		if wtErr != nil || worktreeRoot == "" {
			return &ExecResult{Stdout: "\n"}, nil
		}
		rel, relErr := filepath.Rel(worktreeRoot, absDir)
		if relErr != nil || rel == "." || rel == "" || strings.HasPrefix(rel, "..") {
			return &ExecResult{Stdout: "\n"}, nil
		}
		prefix := filepath.ToSlash(rel)
		if !strings.HasSuffix(prefix, "/") {
			prefix += "/"
		}
		return &ExecResult{Stdout: prefix + "\n"}, nil

	case args[0] == "--git-common-dir" || args[0] == "--git-path":
		common := gitDir
		if worktreeRoot != "" {
			_, common, err = mainGitDir(worktreeRoot)
			if err != nil {
				return nil, err
			}
		}
		base := common
		if args[0] == "--git-path" {
			name := filepath.Clean(args[1])
			if file, ok := os.LookupEnv("GIT_GRAFT_FILE"); ok && name == filepath.Join("info", "grafts") {
				if file == "" {
					file = "./"
				} else if !filepath.IsAbs(file) && worktreeRoot != "" {
					if absDir != worktreeRoot {
						file, err = filepath.Rel(absDir, filepath.Join(worktreeRoot, file))
						if err != nil {
							return nil, err
						}
					} else {
						file = strings.TrimPrefix(file, "./")
					}
				}
				return &ExecResult{Stdout: filepath.ToSlash(file) + "\n"}, nil
			}
			if name == "index" && os.Getenv("GIT_INDEX_FILE") != "" {
				return &ExecResult{Stdout: os.Getenv("GIT_INDEX_FILE") + "\n"}, nil
			}
			if args[1] == "hooks" || strings.HasPrefix(args[1], "hooks/") {
				hooks, found := ConfigOverridesFromContext(ctx)["core.hookspath"]
				if !found {
					if hooks, found, err = ConfigGet(dir, "core.hookspath"); err != nil {
						return nil, err
					}
				}
				if found {
					if rest, ok := strings.CutPrefix(hooks, "~/"); ok {
						home, err := os.UserHomeDir()
						if err != nil {
							return nil, err
						}
						hooks = filepath.Join(home, rest)
					} else if hooks == "" || hooks[0] == '~' {
						return nil, ErrUnsupported
					}
					if !filepath.IsAbs(hooks) && worktreeRoot != "" {
						if hooks, err = filepath.Rel(absDir, filepath.Join(worktreeRoot, hooks)); err != nil {
							return nil, err
						}
					}
					return &ExecResult{Stdout: filepath.ToSlash(hooks) + strings.TrimPrefix(args[1], "hooks") + "\n"}, nil
				}
			}
			if mapper, ok := repoFilesystemStorage(repo.Storer); ok {
				if mapped, ok := mapper.Filesystem().(interface{ PathRoot(string) string }); ok {
					base = mapped.PathRoot(name)
				}
			}
			base = filepath.Join(base, name)
		}
		if worktreeRoot != "" && gitDir == filepath.Join(worktreeRoot, ".git") {
			base, err = filepath.Rel(absDir, base)
			if err != nil {
				return nil, err
			}
		}
		return &ExecResult{Stdout: filepath.ToSlash(base) + "\n"}, nil
	case args[0] == "--git-dir":
		if absDir == gitDir {
			return &ExecResult{Stdout: ".\n"}, nil
		}
		if absDir == worktreeRoot && filepath.Base(gitDir) == ".git" && filepath.Dir(gitDir) == worktreeRoot {
			return &ExecResult{Stdout: ".git\n"}, nil
		}
		return &ExecResult{Stdout: filepath.ToSlash(gitDir) + "\n"}, nil

	case args[0] == "--absolute-git-dir":
		return &ExecResult{Stdout: filepath.ToSlash(gitDir) + "\n"}, nil

	case args[0] == "--is-inside-work-tree":
		if wtErr != nil || worktreeRoot == "" {
			return &ExecResult{Stdout: "false\n"}, nil
		}
		if gitDir != "" && (absDir == gitDir || strings.HasPrefix(absDir, gitDir+string(filepath.Separator))) {
			return &ExecResult{Stdout: "false\n"}, nil
		}
		return &ExecResult{Stdout: "true\n"}, nil

	case args[0] == "--is-inside-git-dir":
		if gitDir != "" && (absDir == gitDir || strings.HasPrefix(absDir, gitDir+string(filepath.Separator))) {
			return &ExecResult{Stdout: "true\n"}, nil
		}
		return &ExecResult{Stdout: "false\n"}, nil

	case args[0] == "--is-bare-repository":
		cfg, err := repo.Config()
		if err != nil {
			return nil, err
		}
		return &ExecResult{Stdout: fmt.Sprintf("%t\n", cfg.Core.IsBare)}, nil

	case args[0] == "--abbrev-ref":
		refName := args[1]
		if refName == "HEAD" {
			head, herr := repo.Head()
			if herr != nil {
				return &ExecResult{Stderr: "fatal: HEAD not found\n", ExitCode: 128}, nil
			}
			if head.Name().IsBranch() {
				return &ExecResult{Stdout: head.Name().Short() + "\n"}, nil
			}
			return &ExecResult{Stdout: "HEAD\n"}, nil
		}
		ref, rerr := repo.Reference(plumbing.ReferenceName(refName), true)
		if rerr == nil {
			return &ExecResult{Stdout: ref.Name().Short() + "\n"}, nil
		}
		return &ExecResult{Stdout: refName + "\n"}, nil

	case args[0] == "--short" || strings.HasPrefix(args[0], "--short="):
		shortLen := 0 // the repository's default abbreviation
		if strings.HasPrefix(args[0], "--short=") {
			nStr := strings.TrimPrefix(args[0], "--short=")
			n, perr := strconv.Atoi(nStr)
			if perr != nil || n < 0 {
				return nil, ErrUnsupported
			}
			shortLen = max(4, n)
		}
		if len(args) < 2 {
			return &ExecResult{Stderr: "fatal: Needed a single revision\n", ExitCode: 128}, nil
		}
		refName := args[1]
		hash, warn, rerr := resolveRevParseObject(repo, dir, refName)
		if errors.Is(rerr, ErrUnsupported) {
			return nil, rerr
		}
		if rerr != nil {
			return &ExecResult{Stderr: "fatal: Needed a single revision\n", ExitCode: 128}, nil
		}
		abbr, aerr := newAbbreviator(repo)
		if aerr != nil {
			return nil, ErrUnsupported
		}
		return &ExecResult{Stdout: abbr.abbrev(hash, shortLen) + "\n", Stderr: warn}, nil

	case args[0] == "--verify" || (len(args) > 1 && (args[0] == "-q" || args[0] == "--quiet" || args[1] == "--verify")):
		quiet := false
		var refName string
		for _, a := range args {
			switch a {
			case "--verify":
			case "-q", "--quiet":
				quiet = true
			default:
				if strings.HasPrefix(a, "-") {
					return nil, ErrUnsupported
				}
				if refName == "" {
					refName = a
				} else {
					return nil, ErrUnsupported
				}
			}
		}
		if refName == "" {
			return nil, ErrUnsupported
		}
		hash, warn, rerr := resolveRevParseObject(repo, dir, refName)
		if errors.Is(rerr, ErrUnsupported) {
			return nil, rerr
		}
		if rerr != nil {
			if quiet {
				return &ExecResult{ExitCode: 1}, nil
			}
			return &ExecResult{Stderr: "fatal: Needed a single revision\n", ExitCode: 128}, nil
		}
		if quiet {
			warn = ""
		}
		return &ExecResult{Stdout: hash.String() + "\n", Stderr: warn}, nil

	case args[0] != "" && !strings.HasPrefix(args[0], "-"):
		var out, warns strings.Builder
		for _, refName := range args {
			if refName == "" || strings.HasPrefix(refName, "-") || strings.Contains(refName, "..") && !strings.Contains(refName, ":") {
				return nil, ErrUnsupported
			}
			hash, warn, err := resolveRevParseObject(repo, dir, refName)
			if errors.Is(err, ErrUnsupported) {
				return nil, err
			}
			if err != nil {
				if len(args) != 1 {
					return nil, ErrUnsupported
				}
				fmt.Fprintln(&out, refName)
				if !strings.ContainsAny(refName, ":^~@") {
					path := refName
					if !filepath.IsAbs(path) {
						path = filepath.Join(dir, path)
					}
					if _, err := os.Lstat(path); err == nil {
						return &ExecResult{Stdout: out.String()}, nil
					}
				}
				return &ExecResult{Stdout: out.String(), Stderr: fmt.Sprintf("fatal: ambiguous argument '%s': unknown revision or path not in the working tree.\n", refName), ExitCode: 128}, nil
			}
			warns.WriteString(warn)
			fmt.Fprintln(&out, hash)
		}
		return &ExecResult{Stdout: out.String(), Stderr: warns.String()}, nil

	default:
		return nil, ErrUnsupported
	}
}

// nativeStatus serves short and porcelain v1 (including -z), and long status.
func nativeStatus(ctx context.Context, dir string, args []string) (*ExecResult, error) {
	short, porcelain, branch, ignored, long := false, false, false, false, false
	nul, version2 := false, false
	untracked := ""
	var specs []string
flags:
	for i, a := range args {
		switch a {
		case "--":
			specs = append(specs, args[i+1:]...)
			break flags
		case "-z":
			nul = true
		case "-zb", "-bz":
			nul, branch = true, true
		case "-sb", "-bs":
			short, branch = true, true
		case "-b", "--branch":
			branch = true
		case "--long":
			long, short = true, false
		case "--short", "-s":
			long, short = false, true
		case "--porcelain", "--porcelain=v1":
			short, porcelain, version2 = true, true, false
		case "--porcelain=v2":
			short, porcelain, version2 = true, true, true
		case "-uall", "--untracked-files=all", "-u", "--untracked-files":
			untracked = "all"
		case "-unormal", "--untracked-files=normal":
			untracked = "normal"
		case "-uno", "--untracked-files=no":
			untracked = "no"
		case "--ignored", "--ignored=traditional":
			ignored = true
		case "--ignored=no":
			ignored = false
		default:
			if strings.HasPrefix(a, "-") {
				return nil, ErrUnsupported
			}
			specs = append(specs, a)
		}
	}
	if nul {
		short, porcelain = true, true
	}
	if long && porcelain {
		return nil, ErrUnsupported
	}
	repo, err := openRepo(dir)
	if errors.Is(err, gogit.ErrRepositoryNotExists) {
		return &ExecResult{Stderr: "fatal: not a git repository (or any of the parent directories): .git\n", ExitCode: 128}, nil
	}
	if err != nil {
		return nil, ErrUnsupported
	}
	wt, err := repo.Worktree()
	if errors.Is(err, gogit.ErrIsBareRepository) {
		return &ExecResult{Stderr: "fatal: this operation must be run in a work tree\n", ExitCode: 128}, nil
	}
	if err != nil {
		return nil, ErrUnsupported
	}
	root := wt.Filesystem.Root()
	config := func(key string) (string, error) {
		value, _, err := ConfigGetWithContext(ctx, root, key)
		return strings.ToLower(value), err
	}
	if !short && !long {
		value, err := config("status.short")
		if err != nil {
			return nil, err
		}
		short = enabledStatusBool(value)
	}
	if untracked == "" {
		untracked, err = config("status.showUntrackedFiles")
		if err != nil {
			return nil, err
		}
		switch untracked {
		case "":
			untracked = "normal"
		case "normal", "all", "no":
		default:
			return nil, ErrUnsupported
		}
	}
	diffIgnore, err := config("diff.ignoreSubmodules")
	if err != nil {
		return nil, err
	}
	ps, err := loadPorcelainStateConfigured(repo, wt, true, untracked, diffIgnore)
	if err != nil || (ps.unsupported != "" && (ps.unsupported != unsupportedRenames || version2)) {
		return nil, ErrUnsupported
	}
	// A clean status is a read. Git can also refresh stale stat data
	// for unchanged files, which would require the post-index-change hook.
	if commandRun(ctx) != nil || hookLimited(ctx) {
		if _, hookErr := checkCommandConfig(WithHookLimit(ctx), dir, "status", []string{"post-index-change"}, false, ""); hookErr != nil {
			for _, entry := range ps.idx.Entries {
				if entry.Stage != 0 || entry.SkipWorktree || entry.AssumeValid || entry.IntentToAdd || !entry.Mode.IsFile() {
					continue
				}
				if y := ps.tracked[entry.Name][1]; y != 0 && y != ' ' {
					continue
				}
				if symlinkedParent(root, entry.Name) != "" {
					continue
				}
				if changed, e := indexStatChanged(filepath.Join(root, entry.Name), entry, false, false); e != nil || changed {
					return &ExecResult{ExitCode: 128, Stderr: "fatal: " + hookErr.Error() + "\n"}, nil
				}
			}
		}
	}
	prefix := filepath.ToSlash(relToRepoRoot(root, dir, "."))
	var includes, excludes []string
	for _, spec := range specs {
		pattern, exclude := splitExcludePathspec(spec)
		name, err := writePath(root, dir, pattern)
		if err != nil {
			return writePathFailure(err)
		}
		if exclude {
			excludes = append(excludes, name)
		} else {
			includes = append(includes, name)
		}
	}
	matches := func(name string) bool {
		return statusMatches(includes, name) && (len(excludes) == 0 || !statusMatches(excludes, name))
	}
	var ignoredPaths []string
	if ignored && untracked != "no" {
		ignoredPaths, err = ignoredFiles(wt.Filesystem.Root(), ps)
		if err != nil {
			return nil, err
		}
		ignoredPaths = slices.DeleteFunc(ignoredPaths, func(p string) bool { return !matches(p) })
		if untracked == "normal" {
			ignoredPaths = ps.collapseIgnored(ignoredPaths, matches)
		}
	}
	if len(specs) != 0 {
		for name := range ps.tracked {
			if !matches(name) {
				delete(ps.tracked, name)
			}
		}
		ps.untracked = slices.DeleteFunc(ps.untracked, func(p string) bool { return !matches(p) })
	}
	var renames map[string]string
	if ps.unsupported == unsupportedRenames {
		cfg, err := repo.Config()
		if err != nil {
			return nil, ErrUnsupported
		}
		renameMode := cfg.Raw.Section("status").Option("renames")
		if renameMode == "" {
			renameMode = cfg.Raw.Section("diff").Option("renames")
		}
		if !strings.EqualFold(renameMode, "false") {
			renames, err = statusRenames(repo, ps)
			if err != nil {
				return nil, ErrUnsupported
			}
		}
	}
	var others []string
	switch untracked {
	case "all":
		others = ps.untracked
	case "normal":
		others = ps.collapseUntracked(matches)
	}
	relative, err := config("status.relativePaths")
	if err != nil {
		return nil, err
	}
	if disabledStatusBool(relative) && !porcelain {
		prefix = "."
	}
	quote, err := config("core.quotePath")
	if err != nil {
		return nil, err
	}
	display := func(p string) string {
		if !porcelain && prefix != "." {
			if rel, err := filepath.Rel(filepath.FromSlash(prefix), filepath.FromSlash(p)); err == nil {
				if strings.HasSuffix(p, "/") {
					rel += "/"
				}
				p = filepath.ToSlash(rel)
			}
		}
		if nul {
			return p
		}
		return quoteStatusPath(p, short, !disabledStatusBool(quote))
	}
	if !short {
		hints, err := config("advice.statusHints")
		if err != nil {
			return nil, err
		}
		return longPathStatus(repo, root, ps, others, display, longStatusOptions{
			hideUntracked: untracked == "no", hints: !disabledStatusBool(hints), diffIgnore: diffIgnore, ignored: ignoredPaths, renames: renames,
		})
	}
	if version2 {
		if prefix != "." && !nul {
			value, _, err := ConfigGetWithContext(ctx, wt.Filesystem.Root(), "status.relativePaths")
			if err != nil {
				return nil, err
			}
			switch strings.ToLower(value) {
			case "false", "no", "off", "0":
				prefix = "."
			case "", "true", "yes", "on", "1":
			default:
				return nil, ErrUnsupported
			}
		}
		return porcelainV2(repo, wt, ps, others, ignoredPaths, prefix, branch, nul)
	}
	lineEnd := byte('\n')
	if nul {
		lineEnd = 0
	}
	var b strings.Builder
	if branch {
		head, err := repo.Reference(plumbing.HEAD, false)
		if err != nil {
			return nil, ErrUnsupported
		}
		label := "HEAD (no branch)"
		if head.Type() == plumbing.SymbolicReference {
			label = head.Target().Short()
			tip, err := repo.Head()
			switch {
			case errors.Is(err, plumbing.ErrReferenceNotFound):
				label = "No commits yet on " + label
			case err != nil:
				return nil, ErrUnsupported
			default:
				cfg, err := repo.Config()
				if err != nil {
					return nil, ErrUnsupported
				}
				if br := cfg.Branches[label]; br != nil && br.Merge != "" {
					note, ok := trackingNote(repo, tip, br.Remote, br.Merge)
					if !ok {
						return nil, ErrUnsupported
					}
					label += "..." + br.Remote + "/" + br.Merge.Short()
					if note != "" {
						label += " " + note
					}
				}
			}
		}
		fmt.Fprintf(&b, "## %s", label)
		b.WriteByte(lineEnd)
	}
	for _, p := range ps.sortedTracked() {
		xy := ps.tracked[p]
		if porcelain && (xy[1] == 'm' || xy[1] == '?') {
			xy[1] = 'M' // v1 has no submodule-content letters
		}
		b.WriteByte(xy[0])
		b.WriteByte(xy[1])
		b.WriteByte(' ')
		if source, ok := renames[p]; ok && !nul {
			b.WriteString(display(source))
			b.WriteString(" -> ")
		}
		b.WriteString(display(p))
		b.WriteByte(lineEnd)
		if source, ok := renames[p]; ok && nul {
			b.WriteString(display(source))
			b.WriteByte(lineEnd)
		}
	}
	for _, p := range others {
		b.WriteString("?? ")
		b.WriteString(display(p))
		b.WriteByte(lineEnd)
	}
	for _, p := range ignoredPaths {
		b.WriteString("!! ")
		b.WriteString(display(p))
		b.WriteByte(lineEnd)
	}
	return &ExecResult{Stdout: b.String()}, nil
}

func nativeLog(_ context.Context, dir string, args []string) (*ExecResult, error) {
	for i, arg := range args {
		if arg == "--" {
			break
		}
		if arg == "-g" || arg == "--walk-reflogs" {
			return showReflog(dir, slices.Delete(slices.Clone(args), i, i+1), true)
		}
	}
	repo, err := openRepo(dir)
	if err != nil {
		return nil, ErrUnsupported
	}

	// Parse flags
	graph, decorate, fullRefs := false, false, false
	var noMerges bool
	date := logDate{now: time.Now()}
	limit := -1
	tabWidth := 8
	oneline, fullHash := false, false
	firstParent := false
	reverse := false
	mode := ""
	nul := false
	var rawPaths []string
	formatStr := ""
	customFormat, terminator := false, true
	var sinceTime, untilTime *time.Time
	var grepPats, authorPats []string
	var allRefs, negate bool
	grepIgnoreCase, allMatch, invertGrep := false, false, false
	var excludeRevs []string
	var symLeft, symRight string
	hasSymDiff := false
	hasFrom := false
	logOpts := &gogit.LogOptions{
		Order: gogit.LogOrderCommitterTime,
	}

flags:
	for i := 0; i < len(args); i++ {
		switch {
		case args[i] == "--no-merges":
			noMerges = true
		case args[i] == "--graph":
			graph = true
		case args[i] == "--decorate" || args[i] == "--decorate=short" || args[i] == "--decorate=full":
			decorate, fullRefs = true, args[i] == "--decorate=full"
		case args[i] == "--no-decorate" || args[i] == "--decorate=no" || args[i] == "--decorate=auto":
			decorate, fullRefs = false, false
		case args[i] == "--oneline":
			oneline, customFormat, fullHash = true, false, false
		case args[i] == "--expand-tabs":
			tabWidth = 8
		case args[i] == "--no-expand-tabs":
			tabWidth = 0
		case strings.HasPrefix(args[i], "--expand-tabs="):
			n, perr := strconv.Atoi(strings.TrimPrefix(args[i], "--expand-tabs="))
			if perr != nil || n < 0 {
				return nil, ErrUnsupported
			}
			tabWidth = n
		case args[i] == "-z":
			nul = true
		case args[i] == "--all":
			if negate {
				return nil, ErrUnsupported
			}
			allRefs = true
		case args[i] == "--not":
			negate = !negate
		case args[i] == "-p" || args[i] == "--patch":
			if mode != "" && mode != "patch" {
				return nil, ErrUnsupported
			}
			mode = "patch"
		case args[i] == "--reverse":
			reverse = true
		case args[i] == "--stat" || args[i] == "--name-only" || args[i] == "--name-status":
			if mode != "" && mode != args[i] {
				return nil, ErrUnsupported
			}
			mode = args[i]
		case args[i] == "--first-parent":
			firstParent = true
		case args[i] == "-i" || args[i] == "--regexp-ignore-case":
			grepIgnoreCase = true
		case args[i] == "--all-match":
			allMatch = true
		case args[i] == "--invert-grep":
			invertGrep = true
		case strings.HasPrefix(args[i], "--grep="):
			grepPats = append(grepPats, strings.TrimPrefix(args[i], "--grep="))
		case args[i] == "--grep" && i+1 < len(args):
			i++
			grepPats = append(grepPats, args[i])
		case strings.HasPrefix(args[i], "-") && len(args[i]) > 1 && args[i][1] >= '0' && args[i][1] <= '9':
			limit, err = strconv.Atoi(args[i][1:])
			if err != nil {
				return nil, ErrUnsupported
			}
		case args[i] == "-n" || strings.HasPrefix(args[i], "-n") || strings.HasPrefix(args[i], "--max-count="):
			n := strings.TrimPrefix(args[i], "-n")
			if value, ok := strings.CutPrefix(args[i], "--max-count="); ok {
				n = value
			}
			if args[i] == "-n" && i+1 < len(args) {
				i++
				n = args[i]
			}
			limit, err = strconv.Atoi(n)
			if err != nil {
				return nil, ErrUnsupported
			}
		case strings.HasPrefix(args[i], "--format=") || strings.HasPrefix(args[i], "--pretty="):
			_, value, _ := strings.Cut(args[i], "=")
			formatStr, customFormat, oneline, terminator, err = parseReadPretty(value)
			fullHash = value == "oneline"
			if err != nil {
				return nil, err
			}
		case args[i] == "--format" && i+1 < len(args):
			i++
			formatStr, customFormat, oneline, terminator, err = parseReadPretty(args[i])
			fullHash = args[i] == "oneline"
			if err != nil {
				return nil, err
			}
		case strings.HasPrefix(args[i], "--since=") || strings.HasPrefix(args[i], "--after="):
			_, val, _ := strings.Cut(args[i], "=")
			if t, err := parseGitDate(val); err == nil {
				sinceTime = &t
			} else {
				if os.Getenv(gitConfinedEnv) != "" {
					return &ExecResult{ExitCode: 1, Stderr: "Cannot read that date; use --since=2026-12-30 or --since=yesterday.\n"}, nil
				}
				return nil, ErrUnsupported
			}
		case strings.HasPrefix(args[i], "--until=") || strings.HasPrefix(args[i], "--before="):
			_, val, _ := strings.Cut(args[i], "=")
			if t, err := parseGitDate(val); err == nil {
				untilTime = &t
			} else {
				if os.Getenv(gitConfinedEnv) != "" {
					return &ExecResult{ExitCode: 1, Stderr: "Cannot read that date; use --since=2026-12-30 or --since=yesterday.\n"}, nil
				}
				return nil, ErrUnsupported
			}
		case strings.HasPrefix(args[i], "--date="):
			date.mode = strings.TrimPrefix(args[i], "--date=")
			switch date.mode {
			case "default", "raw", "short", "iso", "iso8601", "relative", "human":
			default:
				if !strings.HasPrefix(date.mode, "format:") {
					return nil, ErrUnsupported
				}
			}
		case strings.HasPrefix(args[i], "--author="):
			authorPats = append(authorPats, strings.TrimPrefix(args[i], "--author="))
		case args[i] == "--author" && i+1 < len(args):
			i++
			authorPats = append(authorPats, args[i])
		case args[i] == "--":
			rawPaths = append(rawPaths, args[i+1:]...)
			break flags
		case !strings.HasPrefix(args[i], "-"):
			rev := args[i]
			switch {
			case negate:
				if strings.Contains(rev, "..") || strings.HasPrefix(rev, "^") {
					return nil, ErrUnsupported
				}
				excludeRevs = append(excludeRevs, rev)
			case strings.HasPrefix(rev, "^"):
				excludeRevs = append(excludeRevs, strings.TrimPrefix(rev, "^"))
			case strings.Contains(rev, "..."):
				left, right, _ := strings.Cut(rev, "...")
				if left == "" {
					left = "HEAD"
				}
				if right == "" {
					right = "HEAD"
				}
				symLeft, symRight, hasSymDiff = left, right, true
			case strings.Contains(rev, ".."):
				if hasFrom {
					return nil, ErrUnsupported
				}
				left, right, _ := strings.Cut(rev, "..")
				if left == "" {
					left = "HEAD"
				}
				if right == "" {
					right = "HEAD"
				}
				fromHash, herr := resolveLogCommit(repo, right)
				if herr != nil {
					return nil, ErrUnsupported
				}
				logOpts.From = fromHash
				hasFrom = true
				excludeRevs = append(excludeRevs, left)
			default:
				fromHash, herr := resolveLogCommit(repo, rev)
				if herr != nil {
					if slices.Contains(args, "--") {
						return nil, ErrUnsupported
					}
					if _, err := os.Lstat(filepath.Join(dir, rev)); err != nil {
						return nil, ErrUnsupported
					}
					rawPaths = append(rawPaths, rev)
					continue
				}
				if hasFrom || len(rawPaths) != 0 {
					return nil, ErrUnsupported
				}
				logOpts.From = fromHash
				hasFrom = true
			}
		default:
			// Unsupported flags (e.g., path specs)
			return nil, ErrUnsupported
		}
	}

	if graph && (noMerges || mode != "" || nul || reverse || hasSymDiff || len(rawPaths)+len(grepPats)+len(authorPats)+len(excludeRevs) > 0 || sinceTime != nil || untilTime != nil) {
		return nil, ErrUnsupported
	}
	var labels map[plumbing.Hash]string
	if decorate || customFormat && (strings.Contains(formatStr, "%d") || strings.Contains(formatStr, "%D")) {
		labels, err = logDecorations(repo, fullRefs)
		if err != nil {
			return nil, ErrUnsupported
		}
	}
	for _, path := range rawPaths {
		if result := linkedParentRefusal(dir, path); result != nil {
			return result, nil
		}
	}
	paths, err := readPathspecs(repo, dir, rawPaths, true)
	if err != nil {
		return nil, err
	}

	var authorREs []*regexp.Regexp
	for _, pat := range authorPats {
		re, ok := compileBRE(pat, grepIgnoreCase)
		if !ok {
			return nil, ErrUnsupported
		}
		authorREs = append(authorREs, re)
	}
	matchAuthor := func(c *object.Commit) bool {
		return len(authorREs) == 0 || slices.ContainsFunc(authorREs, func(re *regexp.Regexp) bool {
			return re.MatchString(c.Author.Name + " <" + c.Author.Email + ">")
		})
	}
	var grepREs []*regexp.Regexp
	for _, pat := range grepPats {
		re, ok := compileBRE(pat, grepIgnoreCase)
		if !ok {
			return nil, ErrUnsupported
		}
		grepREs = append(grepREs, re)
	}
	matchGrep := func(msg string) bool {
		if len(grepREs) == 0 {
			return true
		}
		matched := false
		if allMatch {
			matched = true
			for _, re := range grepREs {
				if !re.MatchString(msg) {
					matched = false
					break
				}
			}
		} else {
			for _, re := range grepREs {
				if re.MatchString(msg) {
					matched = true
					break
				}
			}
		}
		if invertGrep {
			return !matched
		}
		return matched
	}
	collectAncestors := func(h plumbing.Hash) (map[plumbing.Hash]bool, error) {
		seen := make(map[plumbing.Hash]bool)
		queue := []plumbing.Hash{h}
		for len(queue) > 0 {
			cur := queue[0]
			queue = queue[1:]
			if seen[cur] {
				continue
			}
			seen[cur] = true
			c, cerr := repo.CommitObject(cur)
			if cerr != nil {
				return nil, cerr
			}
			for _, p := range c.ParentHashes {
				if !seen[p] {
					queue = append(queue, p)
				}
			}
		}
		return seen, nil
	}
	excluded := map[plumbing.Hash]bool{}
	for _, ex := range excludeRevs {
		eh, herr := resolveLogCommit(repo, ex)
		if herr != nil {
			return nil, ErrUnsupported
		}
		anc, aerr := collectAncestors(eh)
		if aerr != nil {
			return nil, ErrUnsupported
		}
		for h := range anc {
			excluded[h] = true
		}
	}
	if hasSymDiff {
		if allRefs {
			return nil, ErrUnsupported
		}
		if firstParent || hasFrom || len(excludeRevs) > 0 || mode != "" || len(paths) != 0 || reverse {
			return nil, ErrUnsupported
		}
		lh, lerr := resolveLogCommit(repo, symLeft)
		rh, rerr := resolveLogCommit(repo, symRight)
		if lerr != nil || rerr != nil {
			return nil, ErrUnsupported
		}
		leftAnc, laerr := collectAncestors(lh)
		rightAnc, raerr := collectAncestors(rh)
		if laerr != nil || raerr != nil {
			return nil, ErrUnsupported
		}
		for h := range leftAnc {
			if rightAnc[h] {
				excluded[h] = true
			}
		}
		// Collect non-common commits from both sides, sorted newest-first.
		var commits []*object.Commit
		seenBoth := map[plumbing.Hash]bool{}
		for h := range leftAnc {
			if excluded[h] || seenBoth[h] {
				continue
			}
			if c, cerr := repo.CommitObject(h); cerr == nil {
				commits = append(commits, c)
				seenBoth[h] = true
			}
		}
		for h := range rightAnc {
			if excluded[h] || seenBoth[h] {
				continue
			}
			if c, cerr := repo.CommitObject(h); cerr == nil {
				commits = append(commits, c)
				seenBoth[h] = true
			}
		}
		sort.Slice(commits, func(i, j int) bool {
			return commits[i].Committer.When.After(commits[j].Committer.When)
		})
		var b strings.Builder
		count := 0
		var abbr *abbreviator
		if nul && (!customFormat || mode != "--name-only" && mode != "--name-status") {
			return nil, ErrUnsupported
		}
		var abbrErr error
		for _, c := range commits {
			if sinceTime != nil && c.Committer.When.Before(*sinceTime) {
				continue
			}
			if untilTime != nil && c.Committer.When.After(*untilTime) {
				continue
			}
			if noMerges && c.NumParents() > 1 || !matchGrep(c.Message) || !matchAuthor(c) {
				continue
			}
			if limit >= 0 && count >= limit {
				break
			}
			count++
			if oneline {
				if abbr == nil && abbrErr == nil {
					abbr, abbrErr = newAbbreviator(repo)
				}
				hashStr := c.Hash.String()[:7]
				if abbr != nil {
					hashStr = abbr.abbrev(c.Hash, 0)
				}
				if fullHash {
					hashStr = c.Hash.String()
				}
				msg, _ := commitSubjectBody(c.Message)
				b.WriteString(hashStr)
				if decorate {
					b.WriteString(decoration(labels[c.Hash]))
				}
				if msg != "" {
					b.WriteString(" " + msg)
				}
				b.WriteByte('\n')
			} else if customFormat {
				if abbr == nil && needsFormatAbbrev(formatStr) {
					if abbr, abbrErr = newAbbreviator(repo); abbrErr != nil {
						return nil, ErrUnsupported
					}
				}
				line, ok := date.formatCommitExact(formatStr, c, abbr, labels[c.Hash])
				if !ok {
					return nil, ErrUnsupported
				}
				if !terminator && count > 1 {
					b.WriteByte('\n')
				}
				b.WriteString(line)
				if terminator && formatStr != "" {
					b.WriteByte('\n')
				}
			} else {
				if count > 1 {
					b.WriteByte('\n')
				}
				b.WriteString(date.logHeader(c, tabWidth, decorate, labels[c.Hash], abbr))
			}
		}
		return &ExecResult{Stdout: b.String()}, nil
	}

	if len(excludeRevs) > 0 && !hasFrom && !hasSymDiff && !allRefs {
		// e.g. `git log ^side`: no positive revision, so host git prints nothing.
		return &ExecResult{Stdout: ""}, nil
	}
	if sinceTime != nil {
		logOpts.Since = sinceTime
	}
	if untilTime != nil {
		logOpts.Until = untilTime
	}
	unborn := func() (*ExecResult, error) {
		branch := "main"
		if ref, rerr := repo.Reference(plumbing.HEAD, false); rerr == nil && ref.Target().IsBranch() {
			branch = ref.Target().Short()
		}
		return &ExecResult{
			Stderr:   fmt.Sprintf("fatal: your current branch '%s' does not have any commits yet\n", branch),
			ExitCode: 128,
		}, nil
	}
	// --first-parent follows only the first parent of each commit, so the
	// walk is one unambiguous line even through merges. The date limits stop
	// that walk by host git's own rules and stay with host git.
	var tip *object.Commit
	var iter object.CommitIter
	ordered := sinceTime == nil && untilTime == nil && len(paths) == 0 && mode == ""
	if allRefs {
		if firstParent || hasFrom || sinceTime != nil || untilTime != nil || len(paths) != 0 {
			return nil, ErrUnsupported
		}
	} else if firstParent || ordered {
		if sinceTime != nil || untilTime != nil {
			return nil, ErrUnsupported
		}
		from := logOpts.From
		if from.IsZero() {
			head, herr := repo.Head()
			if errors.Is(herr, plumbing.ErrReferenceNotFound) {
				return unborn()
			}
			if herr != nil {
				return nil, ErrUnsupported
			}
			from = head.Hash()
		}
		if tip, err = repo.CommitObject(from); err != nil {
			return nil, ErrUnsupported
		}
	} else if iter, err = repo.Log(logOpts); err != nil {
		if errors.Is(err, plumbing.ErrReferenceNotFound) {
			return unborn()
		}
		return nil, ErrUnsupported
	}

	var b strings.Builder
	count := 0
	var abbr *abbreviator
	var abbrErr error
	var entries []logEntry
	emit := func(c *object.Commit) error {
		if excluded[c.Hash] {
			return nil
		}
		if noMerges && c.NumParents() > 1 || !matchGrep(c.Message) || !matchAuthor(c) {
			return nil
		}
		if !graph && limit >= 0 && count >= limit {
			return fmt.Errorf("stop")
		}
		if !ordered && c.NumParents() > 1 && (mode != "" || len(paths) > 0 || !oneline) {
			// Past a merge host git orders by commit date with its own
			// tie rules (and the default format adds a "Merge:" line);
			// go-git walks depth-first. Decline rather than reorder.
			return ErrUnsupported
		}

		var summary string
		if mode != "" || len(paths) > 0 {
			base, target, err := historyTrees(c)
			if err != nil {
				return err
			}
			if len(paths) > 0 {
				rows, err := readTreeChanges(base, target, true, paths)
				if err != nil {
					return err
				}
				if len(rows) == 0 {
					return nil
				}
			}
			if mode != "" {
				if mode == "patch" {
					if nul {
						return ErrUnsupported
					}
					wt, e := repo.Worktree()
					if e != nil {
						return e
					}
					indent, e := diffIndentHeuristic(repo)
					if e != nil {
						return e
					}
					if abbr == nil {
						abbr, e = newAbbreviator(repo)
						if e != nil {
							return e
						}
					}
					summary, err = treePatch(wt.Filesystem.Root(), base, target, paths, false, indent, abbr)
				} else {
					summary, err = historySummary(repo, base, target, paths, mode, nul)
				}
				if err != nil {
					return err
				}
			}
		}
		count++
		entries = append(entries, logEntry{commit: c, summary: summary})
		return nil
	}

	if allRefs {
		err = walkAllLog(repo, emit)
	} else if firstParent {
		for c := tip; ; {
			if err = emit(c); err != nil || c.NumParents() == 0 {
				break
			}
			if c, err = c.Parent(0); err != nil {
				break
			}
		}
	} else if ordered {
		err = walkLogTips(repo, []*object.Commit{tip}, emit)
	} else {
		err = iter.ForEach(emit)
	}
	// "stop" error is our sentinel, not a real error.
	if err != nil && err.Error() != "stop" {
		return nil, ErrUnsupported
	}

	if reverse {
		slices.Reverse(entries)
	}
	var drawing logGraph
	if graph {
		entries = graphOrder(entries, firstParent)
		if limit >= 0 && limit < len(entries) {
			entries = entries[:limit]
		}
		if !oneline && !customFormat {
			abbr, err = newAbbreviator(repo)
			if err != nil {
				return nil, ErrUnsupported
			}
		}
	}
	result := &b
	for i, entry := range entries {
		var record strings.Builder
		b := result
		if graph {
			b = &record
		}
		c := entry.commit
		if oneline {
			hashStr := ""
			if abbr == nil && abbrErr == nil {
				abbr, abbrErr = newAbbreviator(repo)
			}
			if abbr != nil {
				hashStr = abbr.abbrev(c.Hash, 0)
			} else {
				hashStr = c.Hash.String()[:7]
			}
			if fullHash {
				hashStr = c.Hash.String()
			}
			b.WriteString(hashStr)
			if decorate {
				b.WriteString(decoration(labels[c.Hash]))
			}
			msg, _ := commitSubjectBody(c.Message)
			if msg != "" {
				b.WriteString(" " + msg)
			}
			b.WriteByte('\n')
		} else if customFormat {
			if abbr == nil && needsFormatAbbrev(formatStr) {
				if abbr, abbrErr = newAbbreviator(repo); abbrErr != nil {
					return nil, ErrUnsupported
				}
			}
			line, ok := date.formatCommitExact(formatStr, c, abbr, labels[c.Hash])
			if !ok {
				return nil, ErrUnsupported
			}
			if !graph && !terminator && i > 0 {
				if nul {
					b.WriteByte(0)
				} else {
					b.WriteByte('\n')
				}
			}
			b.WriteString(line)
			if terminator && formatStr != "" {
				if nul {
					b.WriteByte(0)
				} else {
					b.WriteByte('\n')
				}
			}
		} else {
			if len(c.ParentHashes) > 1 && abbr == nil {
				abbr, err = newAbbreviator(repo)
				if err != nil {
					return nil, ErrUnsupported
				}
			}
			if !graph && i > 0 {
				b.WriteByte('\n')
			}
			b.WriteString(date.logHeader(c, tabWidth, decorate, labels[c.Hash], abbr))
		}
		if graph {
			body := record.String()
			if terminator || !customFormat {
				body = strings.TrimSuffix(body, "\n")
			}
			line, e := drawing.draw(c, firstParent, body, i > 0 && !oneline && !customFormat)
			if e != nil {
				return nil, e
			}
			result.WriteString(line)
			if !customFormat || terminator || i+1 < len(entries) {
				result.WriteByte('\n')
			}
			continue
		}
		appendHistoryDiff(b, entry.summary, oneline, customFormat, formatStr)
	}

	return &ExecResult{Stdout: b.String()}, nil
}

// formatCommit expands one recognized pretty-format placeholder.
func (date logDate) formatCommit(placeholder string, c *object.Commit) (string, bool) {
	subject, body := commitSubjectBody(c.Message)
	switch placeholder {
	case "%H":
		return c.Hash.String(), true
	case "%T":
		return c.TreeHash.String(), true
	case "%P":
		parents := make([]string, len(c.ParentHashes))
		for i, hash := range c.ParentHashes {
			parents[i] = hash.String()
		}
		return strings.Join(parents, " "), true
	case "%s":
		return subject, true
	case "%b":
		return body, true
	case "%B":
		return c.Message, true
	case "%an":
		return c.Author.Name, true
	case "%ae":
		return c.Author.Email, true
	case "%cn":
		return c.Committer.Name, true
	case "%ce":
		return c.Committer.Email, true
	}
	if len(placeholder) == 3 && (placeholder[1] == 'a' || placeholder[1] == 'c') {
		when := c.Author.When
		if placeholder[1] == 'c' {
			when = c.Committer.When
		}
		return date.formatGitDate(placeholder[2], when)
	}
	return "", false
}

// formatGitDate renders the date of the %a?/%c? placeholder families, in the
// commit's own recorded offset as git does.
func (date logDate) formatGitDate(kind byte, when time.Time) (string, bool) {
	switch kind {
	case 'd': // --date=default
		return date.render(when), true
	case 'r':
		return date.relative(when), true
	case 'h':
		return date.human(when), true
	case 'D': // RFC 2822
		return when.Format("Mon, 2 Jan 2006 15:04:05 -0700"), true
	case 'i': // ISO 8601-like
		return when.Format("2006-01-02 15:04:05 -0700"), true
	case 'I': // strict ISO 8601; current git writes a zero offset as "Z"
		return when.Format(time.RFC3339), true
	case 's': // short YYYY-MM-DD
		return when.Format("2006-01-02"), true
	case 't': // UNIX timestamp
		return strconv.FormatInt(when.Unix(), 10), true
	}
	return "", false
}

// commitSubjectBody splits the first nonblank paragraph from the message body.
func commitSubjectBody(message string) (string, string) {
	var subject []string
	message = strings.TrimLeft(message, " \t\r\n")
	for message != "" {
		line, rest, _ := strings.Cut(message, "\n")
		message = rest
		line = strings.TrimRight(line, " \t\r")
		if line == "" {
			break
		}
		subject = append(subject, line)
	}
	for message != "" {
		line, rest, _ := strings.Cut(message, "\n")
		if strings.TrimSpace(line) != "" {
			break
		}
		message = rest
	}
	return strings.Join(subject, " "), message
}

// diffStatusLetter maps a go-git status code to its git diff-filter
// letter. '?' covers Unmodified/Untracked, which plain diff never lists.
func diffStatusLetter(code gogit.StatusCode) byte {
	switch code {
	case gogit.Added:
		return 'A'
	case gogit.Modified:
		return 'M'
	case gogit.Deleted:
		return 'D'
	case gogit.Renamed:
		return 'R'
	case gogit.Copied:
		return 'C'
	case gogit.UpdatedButUnmerged:
		return 'U'
	default:
		return '?'
	}
}

// diffFilterKeep applies a --diff-filter string (host rules: uppercase
// selects, lowercase excludes) to one entry letter.
func diffFilterKeep(filter string, letter byte) bool {
	if letter == '?' {
		return false
	}
	if filter == "" {
		return true
	}
	included := false
	hasUpper := false
	for i := 0; i < len(filter); i++ {
		c := filter[i]
		if c >= 'a' && c <= 'z' {
			if c-'a'+'A' == letter {
				return false
			}
			continue
		}
		hasUpper = true
		if c == letter {
			included = true
		}
	}
	if !hasUpper {
		return true
	}
	return included
}

// diffPathspecs turns the paths of a diff, given relative to dir, into names
// below the repository root: files, or directories without a trailing slash.
// No paths means the whole repository. It declines what it cannot match rather
// than match nothing, which would read as "no differences".
func diffPathspecs(repo *gogit.Repository, dir string, specs []string) ([]string, error) {
	return readPathspecs(repo, dir, specs, false)
}

func readPathspecs(repo *gogit.Repository, dir string, specs []string, wildcards bool) ([]string, error) {
	if len(specs) == 0 {
		return nil, nil
	}
	wt, err := repo.Worktree()
	if err != nil {
		return nil, ErrUnsupported
	}
	root, err := filepath.EvalSymlinks(wt.Filesystem.Root())
	if err != nil {
		return nil, ErrUnsupported
	}
	if dir == "" {
		dir = "."
	}
	abs, err := filepath.Abs(dir)
	if err == nil {
		abs, err = filepath.EvalSymlinks(abs)
	}
	if err != nil {
		return nil, ErrUnsupported
	}
	prefix, err := filepath.Rel(root, abs)
	if err != nil {
		return nil, ErrUnsupported
	}
	prefix = filepath.ToSlash(prefix)
	if prefix == "." {
		prefix = ""
	} else {
		prefix += "/"
	}
	var out []string
	whole := false
	for _, spec := range specs {
		if spec == "" || strings.HasPrefix(spec, ":") || (!wildcards && strings.ContainsAny(spec, "*?[\\")) {
			return nil, ErrUnsupported // pathspec magic and wildcards
		}
		name, ok, err := normalizePathspec(root, prefix, filepath.ToSlash(spec))
		if err != nil || !ok {
			return nil, ErrUnsupported // outside the repository
		}
		if trimmed := strings.TrimSuffix(name, "/"); trimmed != name {
			if info, err := os.Lstat(filepath.Join(root, filepath.FromSlash(trimmed))); err == nil && !info.IsDir() {
				return nil, ErrUnsupported // "file/" matches nothing in git
			}
			name = trimmed
		}
		if name == "" {
			whole = true
		}
		out = append(out, name)
	}
	if whole {
		return nil, nil
	}
	return out, nil
}

// diffNameLine is one entry of `diff --name-only`: C-quoted on a line of its
// own, or raw and NUL-terminated under -z.
func diffNameLine(name string, nul bool) string {
	if nul {
		return name + "\x00"
	}
	return quotePath(name, false) + "\n"
}

func diffRenamesConfig(ctx context.Context, dir string) (noRenames, copies bool, bad *ExecResult, err error) {
	v, found, err := ConfigGetWithContext(ctx, dir, "diff.renames")
	if err != nil || !found {
		return false, false, nil, err
	}
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "", "true", "yes", "on", "1":
		return false, false, nil, nil
	case "false", "no", "off", "0":
		return true, false, nil, nil
	case "copies", "copy":
		return false, true, nil, nil
	default:
		return false, false, &ExecResult{
			ExitCode: 128,
			Stderr:   fmt.Sprintf("fatal: bad boolean config value '%s' for 'diff.renames'\n", v),
		}, nil
	}
}

func nativeDiff(ctx context.Context, dir string, args []string) (result *ExecResult, retErr error) {
	repo, err := openRepo(dir)
	if err != nil {
		return nil, ErrUnsupported
	}
	noRenames, copies, badRes, err := diffRenamesConfig(ctx, dir)
	if err != nil {
		return nil, err
	}
	if badRes != nil {
		return badRes, nil
	}

	binaryPatch := false
	defer func() {
		if binaryPatch && retErr == nil && result != nil && strings.Contains(result.Stdout, "\nBinary files ") {
			result = nil
			retErr = ErrUnsupported
		}
	}()
	cached := false
	check := false
	stat := false
	var summary string
	opts := patchOptions{contextLines: 3}
	quiet := false
	nameOnly := false
	nameStatus, exitCode := false, false
	var excludes []string
	nul := false
	diffFilter := ""
	ignoreSubmodules := false
	var operands, paths []string
	var revs []plumbing.Hash
	dashDash := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case dashDash:
			if spec, ok := strings.CutPrefix(arg, ":!"); ok {
				excludes = append(excludes, spec)
			} else {
				paths = append(paths, arg)
			}
		case arg == "--":
			dashDash = true
		case arg == "--cached" || arg == "--staged":
			cached = true
		case arg == "--no-renames":
			noRenames, copies = true, false
		case arg == "-M" || arg == "--find-renames" || arg == "-M50" || arg == "-M50%" || arg == "--find-renames=50" || arg == "--find-renames=50%":
			noRenames, copies = false, false
		case arg == "--ignore-submodules":
			ignoreSubmodules = true
		case strings.HasPrefix(arg, "--ignore-submodules="):
			val := strings.TrimPrefix(arg, "--ignore-submodules=")
			if !strings.EqualFold(val, "none") {
				ignoreSubmodules = true
			}
		case arg == "--binary" || arg == "-p" || arg == "--patch" || arg == "--color=never" || arg == "--no-color" || arg == "--no-ext-diff":
			binaryPatch = binaryPatch || arg == "--binary"
			// --binary only matters for binary files, which stagedPatch
			// refuses (ErrUnsupported) rather than emitting a stub.
		case arg == "--shortstat" || arg == "--numstat":
			summary = arg
		case arg == "-w":
			opts.ignoreSpace = true
		case strings.HasPrefix(arg, "-U") && len(arg) > 2:
			n, e := strconv.Atoi(arg[2:])
			if e != nil || n < 0 || n > 1000000 {
				return nil, ErrUnsupported
			}
			opts.contextLines = n
		case arg == "--stat":
			stat = true
		case arg == "--check":
			check = true
		case arg == "--quiet":
			quiet = true
		case arg == "--exit-code":
			exitCode = true
		case arg == "--name-status":
			nameStatus = true
		case arg == "--name-only":
			nameOnly = true
		case arg == "-z":
			nul = true
		case arg == "--diff-filter" && i+1 < len(args):
			i++
			diffFilter += args[i]
		case strings.HasPrefix(arg, "--diff-filter="):
			diffFilter += strings.TrimPrefix(arg, "--diff-filter=")
		case strings.HasPrefix(arg, "-"):
			return nil, ErrUnsupported
		default:
			operands = append(operands, arg)
		}
	}

	if copies && !quiet {
		return nil, ErrUnsupported
	}
	if exitCode {
		if check {
			return nil, ErrUnsupported
		}
		defer func() {
			if retErr == nil && result != nil && result.ExitCode == 0 && result.Stdout != "" {
				result.ExitCode = 1
			}
		}()
	}
	if nul && (!(nameOnly || nameStatus) || stat) {
		return nil, ErrUnsupported // -z is served for the name list only
	}

	// Interpret positionals after parsing flags so --stat may follow its revisions.
	for _, arg := range operands {
		_, pathErr := os.Stat(filepath.Join(dir, arg))
		if left, right, ok := strings.Cut(arg, "..."); ok && pathErr != nil && !cached {
			if left == "" {
				left = "HEAD"
			}
			if right == "" {
				right = "HEAD"
			}
			lhs, e := resolveRevisionCommit(repo, left)
			if e != nil {
				return nil, e
			}
			rhs, e := resolveRevisionCommit(repo, right)
			if e != nil {
				return nil, e
			}
			bases, e := lhs.MergeBase(rhs)
			if e != nil || len(bases) != 1 {
				return nil, ErrUnsupported
			}
			revs = append(revs, bases[0].Hash, rhs.Hash)
			continue
		}
		a, b, rangeArg := strings.Cut(arg, "..")
		if rangeArg && !strings.HasPrefix(b, ".") && !strings.Contains(b, "..") && pathErr != nil && !cached {
			if a == "" {
				a = "HEAD"
			}
			if b == "" {
				b = "HEAD"
			}
			for _, endpoint := range []string{a, b} {
				hash, err := resolveReadObject(repo, dir, endpoint)
				if err != nil {
					if errors.Is(err, ErrUnsupported) {
						return nil, err
					}
					return &ExecResult{ExitCode: 128, Stderr: fmt.Sprintf("fatal: bad revision '%s'\n", endpoint)}, nil
				}
				tree, notTree, err := peelTreeObject(repo, hash)
				if err != nil || notTree {
					return nil, ErrUnsupported
				}
				revs = append(revs, tree.Hash)
			}
			continue
		}
		if pathErr != nil && arg != "" && !strings.HasPrefix(arg, ".") {
			if h, err := repo.ResolveRevision(plumbing.Revision(arg)); err == nil {
				revs = append(revs, *h)
				continue
			}
		}
		if pathErr != nil {
			wt, err := repo.Worktree()
			if err != nil {
				return nil, ErrUnsupported
			}
			st, err := worktreeStatus(wt)
			if _, ok := st[filepath.ToSlash(filepath.Clean(arg))]; err != nil || !ok {
				return nil, ErrUnsupported
			}
		}
		paths = append(paths, arg)
	}
	if paths, err = diffPathspecs(repo, dir, paths); err != nil {
		return nil, err
	}
	var conversion *stageConversion
	if !cached && len(revs) < 2 {
		if wt, e := repo.Worktree(); e == nil {
			root := wt.Filesystem.Root()
			conversion = newStageConversion(ctx, repo, root, root)
			if enabledStatusBool(conversion.mode) {
				conversion.mode = "warn"
			}
			defer conversion.report(&result)
		}
	}
	if summary != "" || opts.ignoreSpace || opts.contextLines != 3 || (nameStatus && !cached && len(revs) == 0 && len(excludes) == 0) {
		if len(excludes) > 0 || ignoreSubmodules || check || len(revs) > 2 || cached && len(revs) > 1 {
			return nil, ErrUnsupported
		}
		var base, target *object.Tree
		if len(revs) > 0 {
			base, err = resolveTree(repo, revs[0])
		} else if cached {
			if h, e := repo.Head(); e == nil {
				base, err = resolveTree(repo, h.Hash())
			} else if errors.Is(e, plumbing.ErrReferenceNotFound) {
				base = &object.Tree{}
			} else {
				return nil, e
			}
		} else {
			base, err = indexTree(repo)
		}
		if err != nil {
			return nil, ErrUnsupported
		}
		if len(revs) == 2 {
			target, err = resolveTree(repo, revs[1])
		} else if cached {
			target, err = indexTree(repo)
		} else {
			target, err = trackedWorktreeTree(repo, conversion, paths)
		}
		if err != nil {
			return nil, err
		}
		var out string
		switch {
		case summary != "":
			if opts.ignoreSpace || nameOnly || nameStatus || stat || quiet || nul {
				return nil, ErrUnsupported
			}
			entries, e := treeStatEntries(repo, base, target, paths, noRenames, diffFilter)
			if e != nil {
				return nil, e
			}
			var b strings.Builder
			plus, minus := 0, 0
			for _, v := range entries {
				plus += v.ins
				minus += v.del
				if summary == "--numstat" {
					if v.isBinary {
						fmt.Fprintf(&b, "-\t-\t%s\n", v.displayPath())
					} else {
						fmt.Fprintf(&b, "%d\t%d\t%s\n", v.ins, v.del, v.displayPath())
					}
				}
			}
			if summary == "--shortstat" && len(entries) > 0 {
				b.WriteString(renderShortStat(len(entries), plus, minus))
			}
			out = b.String()
		case nameStatus || nameOnly:
			if opts.ignoreSpace {
				return nil, ErrUnsupported
			}
			out, err = diffTreeNames(base, target, nil, paths, nil, noRenames, nul, nameStatus, diffFilter)
		default:
			if stat || diffFilter != "" {
				return nil, ErrUnsupported
			}
			out, err = renderTreePatchConfigured(repo, base, target, paths, noRenames, opts)
		}
		if err != nil {
			return nil, err
		}
		if quiet && out != "" {
			return &ExecResult{ExitCode: 1}, nil
		}
		return &ExecResult{Stdout: out}, nil
	}
	if (nameOnly || nameStatus || quiet) && !cached && !stat && !ignoreSubmodules && len(revs) > 0 && len(revs) <= 2 {
		excludeAll := len(excludes) > 0
		excludes, err = diffPathspecs(repo, dir, excludes)
		if err != nil {
			return nil, err
		}
		if excludeAll && len(excludes) == 0 {
			return &ExecResult{}, nil
		}
		out, err := diffNameOnlyRevisions(repo, revs, paths, excludes, noRenames, nul, nameStatus, diffFilter)
		if err != nil {
			return nil, err
		}
		if quiet {
			if out != "" {
				return &ExecResult{ExitCode: 1}, nil
			}
			return &ExecResult{}, nil
		}
		return &ExecResult{Stdout: out}, nil
	}
	if nameStatus && cached && len(revs) <= 1 && !stat && !ignoreSubmodules && !check && len(excludes) == 0 {
		base := &object.Tree{}
		if len(revs) == 1 {
			base, err = resolveTree(repo, revs[0])
		} else if head, e := repo.Head(); e == nil {
			base, err = resolveTree(repo, head.Hash())
		} else if !errors.Is(e, plumbing.ErrReferenceNotFound) {
			return nil, e
		}
		if err != nil {
			return nil, err
		}
		out, err := cachedNameStatus(repo, base, paths, noRenames, nul, diffFilter)
		if err != nil {
			return nil, err
		}
		if quiet {
			if out != "" {
				return &ExecResult{ExitCode: 1}, nil
			}
			return &ExecResult{}, nil
		}
		return &ExecResult{Stdout: out}, nil
	}
	if nameStatus || len(excludes) > 0 {
		return nil, ErrUnsupported
	}
	if quiet && cached && len(revs) == 1 && !ignoreSubmodules && !check && !stat {
		base, err := resolveTree(repo, revs[0])
		if err != nil {
			return nil, err
		}
		tree, err := indexTree(repo)
		if err != nil {
			return nil, err
		}
		changes, err := object.DiffTree(base, tree)
		if err != nil {
			return nil, err
		}
		if diffFilter != "" {
			return nil, ErrUnsupported
		}
		for _, c := range changes {
			name := c.To.Name
			if name == "" {
				name = c.From.Name
			}
			if len(paths) == 0 || pathspecMatch(paths, name) {
				return &ExecResult{ExitCode: 1}, nil
			}
		}
		return &ExecResult{}, nil
	}
	if len(revs) > 2 || (cached && len(revs) > 1) || ((stat || len(revs) > 0) && (quiet || nameOnly)) {
		return nil, ErrUnsupported
	}
	rev := ""
	if len(revs) > 0 {
		rev = revs[0].String()
	}
	if stat && !cached && len(revs) > 0 {
		out, err := diffStatRevisions(repo, revs, paths, noRenames, diffFilter)
		if err != nil {
			return nil, err
		}
		return &ExecResult{Stdout: out}, nil
	}
	if !cached && len(revs) >= 1 {
		if diffFilter != "" || ignoreSubmodules {
			return nil, ErrUnsupported
		}
		base, err := resolveTree(repo, revs[0])
		if err != nil {
			return nil, err
		}
		var target *object.Tree
		if len(revs) == 2 {
			target, err = resolveTree(repo, revs[1])
		} else {
			target, err = trackedWorktreeTree(repo, conversion, paths)
		}
		if err != nil {
			return nil, err
		}
		patch, err := renderTreePatch(repo, base, target, paths, noRenames)
		if err != nil {
			return nil, err
		}
		if check {
			return diffCheckResult(patch)
		}
		return &ExecResult{Stdout: patch}, nil
	}
	wt, err := repo.Worktree()
	if err != nil {
		return nil, ErrUnsupported
	}
	ps, err := loadPorcelainState(repo, wt)
	// For --cached --name-only with a filter that keeps both A and R and
	// drops D (e.g. --diff-filter=ACMR), rename pairing cannot change the
	// printed path set: the destination is emitted either way and the source
	// is excluded either way.
	renamesOK := noRenames || (cached && nameOnly && !stat && !quiet &&
		diffFilterKeep(diffFilter, 'A') && diffFilterKeep(diffFilter, 'R') && !diffFilterKeep(diffFilter, 'D'))
	if err == nil && ps.unsupported == unsupportedRenames && len(revs) == 0 && diffFilter == "" && !ignoreSubmodules && !check {
		base, e := indexTree(repo)
		if e != nil {
			return nil, e
		}
		target := base
		if cached {
			base = &object.Tree{}
			head, e := repo.Head()
			if e == nil {
				base, e = resolveTree(repo, head.Hash())
			}
			if e != nil && !errors.Is(e, plumbing.ErrReferenceNotFound) {
				return nil, e
			}
		} else {
			target, e = worktreeTree(repo, wt, ps, conversion, paths)
			if e != nil {
				return nil, e
			}
		}
		var out string
		switch {
		case nameOnly || nameStatus || quiet:
			out, e = diffTreeNames(base, target, nil, paths, nil, noRenames, nul, nameStatus, diffFilter)
		case stat:
			out, e = diffStatTrees(repo, base, target, paths, noRenames, diffFilter)
		default:
			if diffFilter != "" {
				return nil, ErrUnsupported
			}
			out, e = renderTreePatch(repo, base, target, paths, noRenames)
		}
		if e != nil {
			return nil, e
		}
		if quiet {
			return diffQuietResult(out != "")
		}
		return &ExecResult{Stdout: out}, nil
	}
	if err != nil || (ps.unsupported != "" && !(renamesOK && ps.unsupported == unsupportedRenames)) {
		return nil, ErrUnsupported
	}
	// When --ignore-submodules is given, gitlink paths are excluded from
	// the diff entirely (both the index pin and the worktree dirt).
	var submoduleSet map[string]bool
	if ignoreSubmodules {
		submoduleSet = map[string]bool{}
		for _, e := range ps.idx.Entries {
			if e.Mode == filemode.Submodule {
				submoduleSet[e.Name] = true
			}
		}
		if headMap, err := headEntries(repo); err == nil {
			for p, e := range headMap {
				if e.Mode == filemode.Submodule {
					submoduleSet[p] = true
				}
			}
		}
	}
	// changed lists the paths this diff covers, with their letter in the
	// compared column: X (index vs HEAD) for --cached, Y (worktree vs
	// index) otherwise. A submodule with dirty content counts as a
	// worktree change, as in host git; --ignore-submodules drops those.
	changed := func() []string {
		var out []string
		for _, path := range ps.sortedTracked() {
			if len(paths) > 0 && !pathspecMatch(paths, path) {
				continue
			}
			if ignoreSubmodules && submoduleSet[path] {
				continue
			}
			c := ps.tracked[path][1]
			if cached {
				c = ps.tracked[path][0]
			}
			switch c {
			case ' ':
				continue
			case 'm', '?':
				c = 'M'
			}
			if diffFilterKeep(diffFilter, c) {
				out = append(out, path)
			}
		}
		return out
	}

	// --quiet reports only via exit status: 0 = no differences, 1 =
	// differences. Combined with --cached this is the "are there staged
	// changes?" predicate loom uses to skip empty commits.
	if quiet {
		if len(changed()) > 0 {
			return &ExecResult{ExitCode: 1}, nil
		}
		return &ExecResult{ExitCode: 0}, nil
	}

	if nameOnly {
		var b strings.Builder
		for _, p := range changed() {
			b.WriteString(diffNameLine(p, nul))
		}
		return &ExecResult{Stdout: b.String()}, nil
	}

	if stat {
		if cached {
			out, err := diffStatCached(repo, rev, paths, noRenames, diffFilter)
			if err != nil {
				return nil, err
			}
			return &ExecResult{Stdout: out}, nil
		}
		out, err := diffStatWorktree(repo, wt, ps, paths, diffFilter, noRenames, conversion)
		if err != nil {
			return nil, err
		}
		return &ExecResult{Stdout: out}, nil
	}

	// Patches: gitlink hunks ("Subproject commit …") are host-git only.
	for _, path := range changed() {
		for _, e := range ps.idx.Entries {
			if e.Name == path && e.Mode == filemode.Submodule {
				return nil, ErrUnsupported
			}
		}
	}

	if cached {
		patch, err := stagedPatch(repo, rev, paths, noRenames)
		if err != nil {
			return nil, err
		}
		if check {
			return diffCheckResult(patch)
		}
		return &ExecResult{Stdout: patch}, nil
	}
	if rev != "" {
		return nil, ErrUnsupported
	}

	// Reuse the cached patch renderer with the index as the base.
	if diffFilter != "" || ignoreSubmodules {
		return nil, ErrUnsupported
	}
	if len(changed()) == 0 {
		return &ExecResult{}, nil
	}
	base, err := diffIndexTree(repo, ps)
	if err != nil {
		return nil, err
	}
	target, err := worktreeTree(repo, wt, ps, conversion, paths)
	if err != nil {
		return nil, err
	}
	patch, err := renderTreePatch(repo, base, target, paths, noRenames)
	if err != nil {
		return nil, err
	}
	if check {
		return diffCheckResult(patch)
	}
	return &ExecResult{Stdout: patch}, nil
}

// compileBRE serves only plain text, '.', one leading '^', one trailing '$',
// and \| between such parts, anchored per line via (?m). Any pattern with
// another backslash, '[', '*', or a '^'/'$' elsewhere returns ok=false.
func compileBRE(pat string, ignoreCase bool) (*regexp.Regexp, bool) {
	parts := strings.Split(pat, `\|`)
	var b strings.Builder
	if ignoreCase {
		b.WriteString("(?mi)")
	} else {
		b.WriteString("(?m)")
	}
	for pi, part := range parts {
		if pi > 0 {
			b.WriteByte('|')
		}
		lead := false
		if strings.HasPrefix(part, "^") {
			lead = true
			part = part[1:]
		}
		trail := false
		if strings.HasSuffix(part, "$") {
			trail = true
			part = part[:len(part)-1]
		}
		// Reject any unsupported metacharacter or misplaced ^/$.
		if strings.ContainsAny(part, `\[*^$`) {
			return nil, false
		}
		if lead {
			b.WriteByte('^')
		}
		for i := 0; i < len(part); i++ {
			ch := part[i]
			switch ch {
			case '+', '?', '(', ')', '{', '}', '|':
				b.WriteByte('\\')
				b.WriteByte(ch)
			default:
				b.WriteByte(ch)
			}
		}
		if trail {
			b.WriteByte('$')
		}
	}
	re, err := regexp.Compile(b.String())
	if err != nil {
		return nil, false
	}
	return re, true
}

// diffCheckResult inspects a unified diff for whitespace errors and leftover
// conflict markers, matching host git diff --check (exit 0 when clean, 2 with
// FILE:LINE diagnostics otherwise). Refuses (ErrUnsupported) when an added
// marker line also ends in whitespace, or when blank/whitespace-only lines
// are added at the end of a file.
func diffCheckResult(patch string) (*ExecResult, error) {
	var out strings.Builder
	file := ""
	lineNo := 0
	inHunk := false
	blankEOF := false
	for _, raw := range strings.Split(patch, "\n") {
		switch {
		case strings.HasPrefix(raw, "diff --git "):
			if blankEOF {
				return nil, ErrUnsupported
			}
			inHunk = false
		case strings.HasPrefix(raw, "+++ b/"):
			file = strings.TrimSuffix(strings.TrimPrefix(raw, "+++ b/"), "\t")
			inHunk = false
			blankEOF = false
		case strings.HasPrefix(raw, "+++ /dev/null"):
			file = ""
			inHunk = false
			blankEOF = false
		case strings.HasPrefix(raw, "@@ "):
			blankEOF = false
			if _, rest, ok := strings.Cut(raw, " +"); ok {
				numStr, _, _ := strings.Cut(rest, ",")
				numStr, _, _ = strings.Cut(numStr, " ")
				if n, err := strconv.Atoi(numStr); err == nil {
					lineNo = n
					inHunk = true
				}
			}
		case !inHunk || file == "":
			continue
		case strings.HasPrefix(raw, "+"):
			content := raw[1:]
			isMarker := len(content) >= 7 &&
				(content[:7] == "<<<<<<<" || content[:7] == "=======" || content[:7] == ">>>>>>>" || content[:7] == "|||||||") &&
				(len(content) == 7 || content[7] == ' ')
			trailingWS := strings.HasSuffix(content, " ") || strings.HasSuffix(content, "\t") || strings.HasSuffix(content, "\r")
			if isMarker {
				if trailingWS {
					return nil, ErrUnsupported
				}
				blankEOF = false
				fmt.Fprintf(&out, "%s:%d: leftover conflict marker\n", file, lineNo)
			} else {
				var reasons []string
				if trailingWS {
					reasons = append(reasons, "trailing whitespace")
				}
				sawSpace := false
				for i := 0; i < len(content); i++ {
					if content[i] == ' ' {
						sawSpace = true
					} else if content[i] == '\t' {
						if sawSpace {
							reasons = append(reasons, "space before tab in indent")
							break
						}
					} else {
						break
					}
				}
				if len(reasons) > 0 {
					fmt.Fprintf(&out, "%s:%d: %s.\n+%s\n", file, lineNo, strings.Join(reasons, ", "), content)
				}
				blankEOF = strings.Trim(content, " \t\r") == ""
			}
			lineNo++
		case strings.HasPrefix(raw, " "):
			blankEOF = false
			lineNo++
		case strings.HasPrefix(raw, "-"):
			blankEOF = false
		}
	}
	if blankEOF {
		return nil, ErrUnsupported
	}
	if out.Len() > 0 {
		return &ExecResult{Stdout: out.String(), ExitCode: 2}, nil
	}
	return &ExecResult{ExitCode: 0}, nil
}

func nativeMergeBase(_ context.Context, dir string, args []string) (*ExecResult, error) {
	isAncestorMode := false
	var pos []string
	for _, a := range args {
		switch a {
		case "--is-ancestor":
			isAncestorMode = true
		default:
			if strings.HasPrefix(a, "-") {
				return nil, ErrUnsupported
			}
			pos = append(pos, a)
		}
	}
	if len(pos) != 2 {
		return nil, ErrUnsupported
	}

	repo, err := openRepo(dir)
	if err != nil {
		return nil, ErrUnsupported
	}

	hash1, err := repo.ResolveRevision(plumbing.Revision(pos[0]))
	if err != nil {
		return nil, ErrUnsupported
	}

	hash2, err := repo.ResolveRevision(plumbing.Revision(pos[1]))
	if err != nil {
		return nil, ErrUnsupported
	}

	// --is-ancestor reports the answer through exit status only: 0 when
	// hash1 is an ancestor of (or equal to) hash2, 1 otherwise.
	if isAncestorMode {
		anc, err := isAncestor(repo, *hash1, *hash2)
		if err != nil {
			return nil, ErrUnsupported
		}
		if anc {
			return &ExecResult{ExitCode: 0}, nil
		}
		return &ExecResult{ExitCode: 1}, nil
	}

	commit1, err := repo.CommitObject(*hash1)
	if err != nil {
		return nil, ErrUnsupported
	}

	commit2, err := repo.CommitObject(*hash2)
	if err != nil {
		return nil, ErrUnsupported
	}

	bases, err := commit1.MergeBase(commit2)
	if err != nil || len(bases) == 0 {
		return nil, ErrUnsupported
	}

	return &ExecResult{Stdout: bases[0].Hash.String() + "\n"}, nil
}

// nativeRevList serves git's revision model: positive revisions, ^neg
// exclusions and A..B ranges, with --count for any shape. Listing hashes
// is served for linear history only (host git orders merges by commit
// date with its own tie rules); A...B and other flags decline.
func nativeRevList(_ context.Context, dir string, args []string) (*ExecResult, error) {
	count, leftRight := false, false
	limit := -1
	var symmetric string
	var pos, neg []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--count":
			count = true
		case arg == "--left-right":
			leftRight = true
		case arg == "--max-count" || arg == "-n" || strings.HasPrefix(arg, "--max-count=") || strings.HasPrefix(arg, "-n"):
			num := strings.TrimPrefix(arg, "-n")
			if arg == "--max-count" || arg == "-n" {
				if i+1 == len(args) {
					return nil, ErrUnsupported
				}
				i++
				num = args[i]
			} else if value, ok := strings.CutPrefix(arg, "--max-count="); ok {
				num = value
			}
			n, err := strconv.Atoi(num)
			if err != nil || n < 0 {
				return nil, ErrUnsupported
			}
			limit = n
		case strings.Contains(arg, "...") && !strings.HasPrefix(arg, "-"):
			if symmetric != "" {
				return nil, ErrUnsupported
			}
			symmetric = arg
		case strings.HasPrefix(arg, "-"):
			return nil, ErrUnsupported
		case strings.HasPrefix(arg, "^"):
			neg = append(neg, arg[1:])
		case strings.Contains(arg, ".."):
			parts := strings.SplitN(arg, "..", 2)
			if parts[0] == "" {
				parts[0] = "HEAD"
			}
			if parts[1] == "" {
				parts[1] = "HEAD"
			}
			neg = append(neg, parts[0])
			pos = append(pos, parts[1])
		default:
			pos = append(pos, arg)
		}
	}
	if len(pos) == 0 && symmetric == "" {
		return nil, ErrUnsupported
	}
	repo, err := openRepo(dir)
	if err != nil {
		return nil, ErrUnsupported
	}
	resolve := func(revs []string) ([]plumbing.Hash, error) {
		var out []plumbing.Hash
		for _, r := range revs {
			h, err := resolveLogCommit(repo, r)
			if err != nil {
				return nil, err
			}
			out = append(out, h)
		}
		return out, nil
	}
	if symmetric != "" {
		if !count || len(pos)+len(neg) != 0 || limit >= 0 {
			return nil, ErrUnsupported
		}
		l, r, _ := strings.Cut(symmetric, "...")
		if l == "" {
			l = "HEAD"
		}
		if r == "" {
			r = "HEAD"
		}
		tips, err := resolve([]string{l, r})
		if err != nil {
			return nil, ErrUnsupported
		}
		left, right := map[plumbing.Hash]bool{}, map[plumbing.Hash]bool{}
		if err := walkAncestors(repo, tips[0], func(c *object.Commit) { left[c.Hash] = true }); err != nil {
			return nil, err
		}
		if err := walkAncestors(repo, tips[1], func(c *object.Commit) { right[c.Hash] = true }); err != nil {
			return nil, err
		}
		common := 0
		for h := range left {
			if right[h] {
				common++
			}
		}
		if leftRight {
			return &ExecResult{Stdout: fmt.Sprintf("%d\t%d\n", len(left)-common, len(right)-common)}, nil
		}
		return &ExecResult{Stdout: fmt.Sprintf("%d\n", len(left)+len(right)-2*common)}, nil
	}
	if leftRight {
		return nil, ErrUnsupported
	}

	posH, err := resolve(pos)
	if err != nil {
		return nil, ErrUnsupported
	}
	negH, err := resolve(neg)
	if err != nil {
		return nil, ErrUnsupported
	}
	excluded := map[plumbing.Hash]bool{}
	for _, h := range negH {
		if err := walkAncestors(repo, h, func(c *object.Commit) { excluded[c.Hash] = true }); err != nil {
			return nil, ErrUnsupported
		}
	}
	seen := map[plumbing.Hash]bool{}
	var commits []*object.Commit
	merges := false
	for _, h := range posH {
		err := walkAncestors(repo, h, func(c *object.Commit) {
			if excluded[c.Hash] || seen[c.Hash] {
				return
			}
			seen[c.Hash] = true
			commits = append(commits, c)
			merges = merges || c.NumParents() > 1
		})
		if err != nil {
			return nil, ErrUnsupported
		}
	}
	if count {
		n := len(commits)
		if limit >= 0 {
			n = min(n, limit)
		}
		return &ExecResult{Stdout: fmt.Sprintf("%d\n", n)}, nil
	}
	if merges || len(posH) > 1 {
		return nil, ErrUnsupported
	}
	if limit >= 0 {
		commits = commits[:min(len(commits), limit)]
	}
	var b strings.Builder
	for _, c := range commits { // first-parent walk of linear history: newest first
		b.WriteString(c.Hash.String())
		b.WriteByte('\n')
	}
	return &ExecResult{Stdout: b.String()}, nil
}

// walkAncestors visits from and every commit reachable from it, once each,
// newest-first along first parents for linear history.
func walkAncestors(repo *gogit.Repository, from plumbing.Hash, visit func(*object.Commit)) error {
	seen := map[plumbing.Hash]bool{}
	stack := []plumbing.Hash{from}
	for len(stack) > 0 {
		h := stack[0]
		stack = stack[1:]
		if seen[h] {
			continue
		}
		seen[h] = true
		c, err := repo.CommitObject(h)
		if err != nil {
			return err
		}
		visit(c)
		next := make([]plumbing.Hash, 0, len(c.ParentHashes)+len(stack))
		next = append(next, c.ParentHashes...)
		stack = append(next, stack...)
	}
	return nil
}

func nativeConfig(ctx context.Context, dir string, args []string) (*ExecResult, error) {
	if len(args) == 4 && args[0] == "--global" && args[1] == "--add" && strings.EqualFold(args[2], "safe.directory") {
		if err := appendSafeDirectory(args[3]); err != nil {
			return &ExecResult{ExitCode: 128, Stderr: "fatal: " + err.Error() + "\n"}, nil
		}
		return &ExecResult{}, nil
	}
	if len(args) == 0 {
		return nil, ErrUnsupported
	}

	var key, scope, file string
	all, getRegexp, list, hasVal := false, false, false, false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--local" || arg == "--global" || arg == "--system":
			if scope != "" || file != "" {
				return nil, ErrUnsupported
			}
			scope = arg
		case arg == "-f" || arg == "--file":
			if i+1 >= len(args) || scope != "" || file != "" {
				return nil, ErrUnsupported
			}
			i++
			file = args[i]
		case strings.HasPrefix(arg, "--file="):
			if scope != "" || file != "" {
				return nil, ErrUnsupported
			}
			file = strings.TrimPrefix(arg, "--file=")
		case arg == "--get":
			all = false
		case arg == "--get-all":
			all = true
		case arg == "--get-regexp":
			getRegexp = true
		case arg == "-l" || arg == "--list":
			list = true
		default:
			if strings.HasPrefix(arg, "-") {
				return nil, ErrUnsupported
			}
			if key == "" {
				key = arg
			} else if !hasVal {
				hasVal = true
			} else {
				return nil, ErrUnsupported
			}
		}
	}
	if file != "" {
		cfgPath := file
		if !filepath.IsAbs(cfgPath) {
			cfgPath = filepath.Join(dir, cfgPath)
		}
		data, rerr := os.ReadFile(cfgPath)
		if rerr != nil {
			if errors.Is(rerr, os.ErrNotExist) {
				return &ExecResult{
					Stderr:   fmt.Sprintf("fatal: unable to read config file '%s': No such file or directory\n", file),
					ExitCode: 128,
				}, nil
			}
			return nil, ErrUnsupported
		}
		cfg, perr := config.ReadConfig(strings.NewReader(string(data)))
		if perr != nil {
			return &ExecResult{
				Stderr:   fmt.Sprintf("fatal: bad config file '%s'\n", file),
				ExitCode: 128,
			}, nil
		}
		// Writes with -f would drop comments/formatting via go-git's Marshal;
		// refuse loudly so the caller can use --external=true.
		if hasVal {
			return nil, ErrUnsupported
		}
		// Collect entries from cfg.Raw (so comments/quoting match git),
		// using the raw lines only to distinguish 'flag' (no '=') from 'empty ='.
		type cfgEntry struct {
			key   string
			val   string
			hasEq bool
		}
		collectEntries := func() []cfgEntry {
			valueless := map[string]bool{}
			secName, subName := "", ""
			for _, rawLine := range strings.Split(string(data), "\n") {
				line := strings.TrimSpace(rawLine)
				if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
					continue
				}
				if strings.HasPrefix(line, "[") {
					end := strings.IndexByte(line, ']')
					if end < 0 {
						continue
					}
					hdr := strings.TrimSpace(line[1:end])
					secName, subName = "", ""
					if sp := strings.IndexAny(hdr, " \t"); sp >= 0 {
						secName = strings.ToLower(hdr[:sp])
						rest := strings.TrimSpace(hdr[sp+1:])
						if len(rest) >= 2 && rest[0] == '"' && rest[len(rest)-1] == '"' {
							rest = rest[1 : len(rest)-1]
						}
						subName = rest
					} else {
						secName = strings.ToLower(hdr)
					}
					continue
				}
				if secName == "" {
					continue
				}
				if !strings.ContainsRune(line, '=') {
					k := secName + "."
					if subName != "" {
						k += subName + "."
					}
					valueless[k+strings.ToLower(line)] = true
				}
			}
			var out []cfgEntry
			for _, sec := range cfg.Raw.Sections {
				sn := strings.ToLower(sec.Name)
				for _, opt := range sec.Options {
					k := sn + "." + strings.ToLower(opt.Key)
					hasEq := !(opt.Value == "" && valueless[k])
					out = append(out, cfgEntry{key: k, val: opt.Value, hasEq: hasEq})
				}
				for _, sub := range sec.Subsections {
					prefix := sn + "." + sub.Name + "."
					for _, opt := range sub.Options {
						k := prefix + strings.ToLower(opt.Key)
						hasEq := !(opt.Value == "" && valueless[k])
						out = append(out, cfgEntry{key: k, val: opt.Value, hasEq: hasEq})
					}
				}
			}
			return out
		}
		if list {
			if key != "" {
				return nil, ErrUnsupported
			}
			var b strings.Builder
			for _, kv := range collectEntries() {
				if kv.hasEq {
					b.WriteString(kv.key + "=" + kv.val + "\n")
				} else {
					b.WriteString(kv.key + "\n")
				}
			}
			return &ExecResult{Stdout: b.String()}, nil
		}
		if getRegexp {
			if key == "" {
				return nil, ErrUnsupported
			}
			re, rerr := regexp.Compile("(?i)" + key)
			if rerr != nil {
				return &ExecResult{ExitCode: 1}, nil
			}
			var b strings.Builder
			found := false
			for _, kv := range collectEntries() {
				if re.MatchString(kv.key) {
					if kv.hasEq {
						b.WriteString(kv.key + " " + kv.val + "\n")
					} else {
						b.WriteString(kv.key + "\n")
					}
					found = true
				}
			}
			if !found {
				return &ExecResult{ExitCode: 1}, nil
			}
			return &ExecResult{Stdout: b.String()}, nil
		}
		_ = cfg
		if key == "" {
			return nil, ErrUnsupported
		}
		section, subsection, name, kerr := splitConfigKey(key)
		if kerr != nil {
			return &ExecResult{ExitCode: 1}, nil
		}
		values := rawLookupAll(cfg, section, subsection, name)
		if len(values) == 0 {
			return &ExecResult{ExitCode: 1}, nil
		}
		if !all {
			values = values[len(values)-1:]
		}
		return &ExecResult{Stdout: strings.Join(values, "\n") + "\n"}, nil
	}
	if getRegexp || list || hasVal {
		return nil, ErrUnsupported
	}
	if key == "" {
		return nil, ErrUnsupported
	}
	values, err := configValues(dir, key, scope)
	if err != nil {
		if scope == "--local" && errors.Is(err, gogit.ErrRepositoryNotExists) {
			return &ExecResult{ExitCode: 128, Stderr: "fatal: --local can only be used inside a git repository\n"}, nil
		}
		return nil, ErrUnsupported
	}
	if scope == "" {
		if v, ok := ConfigOverridesFromContext(ctx)[normalizeConfigKey(key)]; ok {
			values = append(values, v)
		}
	}
	if len(values) == 0 {
		return &ExecResult{ExitCode: 1}, nil
	}
	if !all {
		values = values[len(values)-1:]
	}
	return &ExecResult{Stdout: strings.Join(values, "\n") + "\n"}, nil
}

func nativeAdd(ctx context.Context, dir string, args []string) (res *ExecResult, err error) {
	repo, err := openRepo(dir)
	if err != nil {
		return nil, fmt.Errorf("not a git repository: %w", err)
	}

	wt, err := repo.Worktree()
	if err != nil {
		return nil, ErrUnsupported
	}
	unlock, err := lockWriteIndex(repo, wt)
	if err != nil {
		return nil, err
	}
	defer func() { unlock(res != nil && res.ExitCode == 0, &err) }()
	return addToIndexConfigured(ctx, repo, wt, dir, args)
}

func addToIndex(repo *gogit.Repository, wt *gogit.Worktree, dir string, args []string) (res *ExecResult, err error) {
	return addToIndexConfigured(nil, repo, wt, dir, args)
}

func addToIndexConfigured(ctx context.Context, repo *gogit.Repository, wt *gogit.Worktree, dir string, args []string) (res *ExecResult, err error) {
	storage, ok := repo.Storer.(interface{ WithIndexBatch(func() error) error })
	if !ok {
		return nil, ErrUnsupported
	}
	err = storage.WithIndexBatch(func() error {
		var e error
		res, e = stageAddPaths(ctx, repo, wt, dir, args)
		if e == nil && res.ExitCode != 0 {
			return errStageRefused
		}
		return e
	})
	if errors.Is(err, errStageRefused) {
		return res, nil
	}
	return res, err
}

var errStageRefused = errors.New("staging refused")

func stageAddPaths(ctx context.Context, repo *gogit.Repository, wt *gogit.Worktree, dir string, args []string) (res *ExecResult, err error) {
	root := wt.Filesystem.Root()

	var all, update, dashDash, force, dry, intent bool
	var paths []string
	for _, arg := range args {
		switch {
		case dashDash || !strings.HasPrefix(arg, "-"):
			paths = append(paths, arg)
		case arg == "--":
			dashDash = true
		case arg == "-N" || arg == "--intent-to-add":
			intent = true
		case arg == "-f" || arg == "--force":
			force = true
		case arg == "-n" || arg == "--dry-run":
			dry = true
		case arg == "-A" || arg == "--all":
			all, update = true, false
		case arg == "-u" || arg == "--update":
			all, update = false, true
		case !strings.HasPrefix(arg, "--"):
			for _, flag := range arg[1:] {
				switch flag {
				case 'f':
					force = true
				case 'n':
					dry = true
				case 'A':
					all, update = true, false
				case 'u':
					all, update = false, true
				default:
					return nil, ErrUnsupported
				}
			}
		default:
			return nil, ErrUnsupported
		}
	}
	idx, err := repo.Storer.Index()
	if err != nil {
		return nil, err
	}
	known := map[string]bool{}
	for _, e := range idx.Entries {
		if nestedWorktreePath(root, e.Name) && e.Mode != filemode.Submodule {
			return nil, fmt.Errorf("indexed path %s belongs to a nested repository", e.Name)
		}
		known[e.Name] = true
	}
	links := indexedGitlinks(idx)
	var scopes []string
	var status gogit.Status
	for _, arg := range paths {
		name, err := writePath(root, dir, arg)
		if err != nil {
			return writePathFailure(err)
		}
		if name == "" {
			name = "."
		}
		if strings.HasSuffix(name, "/") {
			if e, err := idx.Entry(strings.TrimSuffix(name, "/")); err == nil && e.Mode == filemode.Submodule {
				name = e.Name
			}
		}
		if err := submoduleAncestor(links, name); err != nil {
			return nil, err
		}
		if parent := nestedParent(root, filepath.ToSlash(filepath.Dir(strings.TrimSuffix(name, "/")))); parent != "" {
			return &ExecResult{ExitCode: 128, Stderr: fmt.Sprintf("fatal: Pathspec '%s' is in submodule '%s'\n", arg, parent)}, nil
		}
		wildcard := strings.ContainsAny(name, "*?[\\")
		if wildcard && !update && status == nil {
			status, err = repositoryWorktreeStatus(repo, wt)
			if err != nil {
				return nil, err
			}
		}
		info, statErr := os.Lstat(filepath.Join(root, name))
		if statErr == nil && strings.HasSuffix(name, "/") {
			leaf, err := os.Lstat(filepath.Join(root, strings.TrimSuffix(name, "/")))
			if err != nil || !leaf.IsDir() {
				return &ExecResult{ExitCode: 128, Stderr: fmt.Sprintf("fatal: pathspec '%s' is not a directory\n", arg)}, nil
			}
		}
		matched := false
		for file := range known {
			if name == "." || pathspecItemMatch(name, file) != psMatchNone {
				matched = true
				break
			}
		}
		if wildcard && !update && !matched {
			for file := range status {
				if pathspecItemMatch(name, file) != psMatchNone {
					matched = true
					break
				}
			}
		}
		if symlinkedParent(root, strings.TrimSuffix(name, "/")) != "" {
			return &ExecResult{ExitCode: 128, Stderr: fmt.Sprintf("fatal: pathspec '%s' is beyond a symbolic link\n", arg)}, nil
		}
		if !matched && (statErr != nil || update) {
			return &ExecResult{ExitCode: 128, Stderr: fmt.Sprintf("fatal: pathspec '%s' did not match any files\n", arg)}, nil
		}
		if statErr == nil && !matched && !update {
			ignored, err := ignoredAddPath(wt, name, info.IsDir())
			if err != nil {
				return nil, err
			}
			if ignored && !force {
				return &ExecResult{ExitCode: 1, Stderr: fmt.Sprintf("The following paths are ignored by one of your .gitignore files:\n%s\n", arg)}, nil
			}
		}
		if force && !update && (wildcard || info != nil && info.IsDir()) {
			return nil, fmt.Errorf("%w: forced directory or wildcard add", ErrUnsupported)
		}
		scopes = append(scopes, name)
	}
	// GIT_INDEX_VERSION only selects the format of a new index.
	if v, ok := os.LookupEnv("GIT_INDEX_VERSION"); !dry && ok && v != "2" && v != "3" && v != "4" {
		if _, err := os.Lstat(repoIndexPath(repo, wt)); os.IsNotExist(err) {
			return nil, refused("invalid GIT_INDEX_VERSION")
		} else if err != nil {
			return nil, err
		}
	}
	if intent {
		if len(scopes) == 0 || all || update || dry {
			return nil, ErrUnsupported
		}
		for _, name := range scopes {
			if known[name] {
				continue
			}
			info, err := wt.Filesystem.Lstat(name)
			if err != nil {
				return nil, err
			}
			mode, err := filemode.NewFromOSFileMode(info.Mode())
			if err != nil || !mode.IsFile() {
				return nil, ErrUnsupported
			}
			entry := idx.Add(name)
			entry.Mode = mode
			entry.IntentToAdd = true
		}
		empty, err := stashBlob(repo, nil)
		if err != nil {
			return nil, err
		}
		for _, e := range idx.Entries {
			if e.IntentToAdd {
				e.Hash = empty
			}
		}
		if idx.Version < 3 {
			idx.Version = 3
		}
		return &ExecResult{}, repo.Storer.SetIndex(idx)
	}
	if err := checkAddAttributes(repo, wt, scopes, update); err != nil {
		return &ExecResult{ExitCode: 128, Stderr: "fatal: " + err.Error() + "\n"}, nil
	}
	if force && len(paths) == 0 {
		return nil, ErrUnsupported
	}
	if dry {
		if len(scopes) == 0 && !all && !update {
			return nil, ErrUnsupported
		}
		st, err := repositoryWorktreeStatus(repo, wt)
		if err != nil {
			return nil, err
		}
		lines := map[string]string{}
		for name, state := range st {
			if (slices.Contains(scopes, ".") || statusMatches(scopes, name)) && (!update || known[name]) && state.Worktree != gogit.Unmodified {
				action := "add"
				if state.Worktree == gogit.Deleted {
					action = "remove"
				}
				lines[name] = action
			}
		}
		if force && !update {
			for _, name := range scopes {
				if !known[name] {
					lines[name] = "add"
				}
			}
		}
		var out strings.Builder
		names := make([]string, 0, len(lines))
		for name := range lines {
			names = append(names, name)
		}
		sort.Slice(names, func(i, j int) bool {
			if known[names[i]] != known[names[j]] {
				return known[names[i]]
			}
			return names[i] < names[j]
		})
		for _, name := range names {
			fmt.Fprintf(&out, "%s '%s'\n", lines[name], name)
		}
		return &ExecResult{Stdout: out.String()}, nil
	}
	// What go-git stages raw is converted afterwards, the way host git's add
	// stores it.
	before, beforeMode := indexSnapshot(repo), indexModes(repo)

	staged := func() (*ExecResult, error) {
		filter := newStageConversion(ctx, repo, root, root)
		if err := filter.finishAdd(before, beforeMode); err != nil {
			return nil, err
		}
		idx, err := repo.Storer.Index()
		if err != nil {
			return nil, err
		}
		var warning strings.Builder
		advice, _, err := ConfigGet(root, "advice.addEmbeddedRepo")
		if err != nil {
			return nil, err
		}
		for _, entry := range idx.Entries {
			if entry.Mode != filemode.Submodule || known[entry.Name] {
				continue
			}
			first := warning.Len() == 0
			fmt.Fprintf(&warning, "warning: adding embedded git repository: %s\n", entry.Name)
			if first && !disabledStatusBool(advice) {
				fmt.Fprintf(&warning, `hint: You've added another git repository inside your current repository.
hint: Clones of the outer repository will not contain the contents of
hint: the embedded repository and will not know how to obtain it.
hint: If you meant to add a submodule, use:
hint:
hint: 	git submodule add <url> %[1]s
hint:
hint: If you added this path by mistake, you can remove it from the
hint: index with:
hint:
hint: 	git rm --cached %[1]s
hint:
hint: See "git help submodule" for more information.
hint: Disable this message with "git config set advice.addEmbeddedRepo false"
`, entry.Name)
			}
		}
		return &ExecResult{Stderr: filter.warnings.String() + warning.String()}, nil
	}

	// addBelow stages every change in scope, a folder relative to the root.
	addBelow := func(scope string) error {
		if !strings.ContainsAny(scope, "*?[\\") {
			if _, err := collapseUnmerged(repo, root, strings.TrimSuffix(scope, "/")); err != nil {
				return err
			}
		}
		status, err := repositoryWorktreeStatus(repo, wt)
		if err != nil {
			return err
		}
		var selected []string
		for path, state := range status {
			if (update && !known[path]) || state.Worktree == gogit.Unmodified {
				continue
			}
			if scope != "." && pathspecItemMatch(scope, path) == psMatchNone {
				continue
			}
			selected = append(selected, path)
		}
		return stageLeaves(repo, wt, selected, update)
	}
	if len(paths) == 0 {
		if !all && !update {
			return nil, fmt.Errorf("%w: add needs a path, -A, or -u", ErrUnsupported)
		}
		if err := addBelow("."); err != nil { // the whole tree, from any folder
			return nil, err
		}
		return staged()
	}

	// Add specific paths
	var leaves []string
	for i := range paths {
		relPath := scopes[i]
		info, statErr := os.Lstat(filepath.Join(root, relPath))
		if relPath == "." || update || strings.ContainsAny(relPath, "*?[\\") || statErr == nil && info.IsDir() || statErr != nil && !known[relPath] {
			if err := addBelow(relPath); err != nil {
				return nil, err
			}
			continue
		}
		leaves = append(leaves, relPath)
	}
	if err := stageLeaves(repo, wt, sortedUnique(leaves), update); err != nil {
		return nil, err
	}
	return staged()
}

type commitInputKey struct{}

func WithCommitInput(ctx context.Context, r io.Reader) context.Context {
	return context.WithValue(ctx, commitInputKey{}, r)
}

func nativeCommit(ctx context.Context, dir string, args []string) (outcome *ExecResult, returnErr error) {
	// Each -m/--message is its own paragraph, joined by a blank line, as git does.
	var msgs []string
	var messageFile string
	fromFile := false
	amend := false
	var noRewrite bool
	var resetAuthor, shortStatus, dryRun, noVerify, noSign bool
	var explicitAuthor string
	var hasAuthor bool
	quiet := false
	all := false
	allowEmpty := false
	only, include := false, false
	// Paths to commit, and nothing else (git-commit(1) <pathspec>...).
	var paths []string

	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--":
			paths = append(paths, args[i+1:]...)
			i = len(args)
		case arg == "-o" || arg == "--only":
			only = true
		case arg == "-i" || arg == "--include":
			include = true
		case arg != "" && !strings.HasPrefix(arg, "-"):
			paths = append(paths, arg)
		case arg == "-m":
			if i+1 >= len(args) {
				return nil, ErrUnsupported
			}
			i++
			msgs = append(msgs, args[i])
		case strings.HasPrefix(arg, "-m"):
			msgs = append(msgs, arg[2:])
		case arg == "--message":
			if i+1 >= len(args) {
				return nil, ErrUnsupported
			}
			i++
			msgs = append(msgs, args[i])
		case strings.HasPrefix(arg, "--message="):
			msgs = append(msgs, strings.TrimPrefix(arg, "--message="))
		case arg == "--file":
			if i+1 >= len(args) {
				return &ExecResult{Stderr: "error: option `file' requires a value\n", ExitCode: 129}, nil
			}
			i++
			messageFile, fromFile = args[i], true
		case strings.HasPrefix(arg, "--file="):
			messageFile, fromFile = strings.TrimPrefix(arg, "--file="), true
		case arg == "-q" || arg == "--quiet":
			quiet = true
		case arg == "-a" || arg == "--all":
			all = true
		case arg == "--author":
			if i+1 == len(args) {
				return nil, ErrUnsupported
			}
			i++
			explicitAuthor, hasAuthor = args[i], true
		case strings.HasPrefix(arg, "--author="):
			explicitAuthor, hasAuthor = strings.TrimPrefix(arg, "--author="), true
		case arg == "--reset-author":
			resetAuthor = true
		case arg == "--short" || arg == "-s":
			shortStatus = true
		case arg == "--dry-run":
			dryRun = true
		case arg == "--no-post-rewrite":
			noRewrite = true
		case arg == "--amend":
			amend = true
		case arg == "--allow-empty":
			allowEmpty = true
		case arg == "--no-verify" || arg == "-n":
			noVerify = true
		case arg == "--no-gpg-sign":
			noSign = true
		case arg == "--no-edit":
		case strings.HasPrefix(arg, "-") && !strings.HasPrefix(arg, "--") && len(arg) > 1:
			// Clustered short flags, e.g. -qm, -am, -qam, -qa, etc.
			matched := true
			for j := 1; j < len(arg); j++ {
				switch arg[j] {
				case 'q':
					quiet = true
				case 'i':
					include = true
				case 'a':
					all = true
				case 'o':
					only = true
				case 'm', 'F':
					option, value := arg[j], arg[j+1:]
					if value == "" {
						if i+1 >= len(args) {
							if option == 'F' {
								return &ExecResult{Stderr: "error: switch `F' requires a value\n", ExitCode: 129}, nil
							}
							return nil, ErrUnsupported
						}
						i++
						value = args[i]
					}
					if option == 'F' {
						messageFile, fromFile = value, true
					} else {
						msgs = append(msgs, value)
					}
					j = len(arg) // consumed remainder
				default:
					matched = false
				}
				if !matched {
					break
				}
			}
			if !matched {
				return nil, ErrUnsupported
			}
		default:
			return nil, ErrUnsupported
		}
	}
	for _, path := range append(slices.Clone(paths), messageFile) {
		if result := linkedParentRefusal(dir, path); result != nil {
			return result, nil
		}
	}
	if resetAuthor && (!amend || hasAuthor) {
		return &ExecResult{Stderr: "fatal: --reset-author requires --amend and cannot be combined with --author\n", ExitCode: 128}, nil
	}
	if hasAuthor {
		name, email, ok := strings.Cut(explicitAuthor, "<")
		email, close := strings.CutSuffix(email, ">")
		name, email = strings.TrimSpace(name), strings.TrimSpace(email)
		if !ok || !close || name == "" || email == "" || strings.ContainsAny(name+email, "<>\r\n\x00") {
			return nil, ErrUnsupported
		}
		ctx = WithAuthor(ctx, name, email)
	}
	if shortStatus {
		if all || amend || len(paths) > 0 || fromFile {
			return nil, ErrUnsupported
		}
		res, err := nativeStatus(ctx, dir, []string{"--short"})
		if err != nil || res.ExitCode != 0 {
			return res, err
		}
		repo, err := openRepo(dir)
		if err != nil {
			return nil, err
		}
		wt, err := repo.Worktree()
		if err != nil {
			return nil, err
		}
		ps, err := loadPorcelainState(repo, wt)
		if err != nil || ps.unsupported != "" {
			return nil, ErrUnsupported
		}
		res.ExitCode = 1
		for _, xy := range ps.tracked {
			if xy[0] != ' ' {
				res.ExitCode = 0
				break
			}
		}
		return res, nil
	}
	if dryRun {
		return nil, ErrUnsupported
	}
	if only && len(paths) == 0 || include && (only || all || len(paths) == 0) {
		return nil, ErrUnsupported
	}
	if fromFile && len(msgs) > 0 {
		return &ExecResult{Stderr: "fatal: Option -m cannot be combined with -F\n", ExitCode: 128}, nil
	}
	if all && len(paths) > 0 {
		return &ExecResult{Stderr: fmt.Sprintf("fatal: paths '%s ...' with -a does not make sense\n", paths[0]), ExitCode: 128}, nil
	}
	sign := "commit.gpgsign"
	if noSign {
		sign = ""
	}
	names := commitHooks
	if amend && !noRewrite {
		names = append(slices.Clone(names), "post-rewrite")
	}
	warn, err := checkCommandConfig(ctx, dir, "commit", names, noVerify, sign)
	if err != nil {
		return &ExecResult{ExitCode: 128, Stderr: "fatal: " + err.Error() + "\n"}, nil
	}
	defer func() {
		if returnErr == nil && outcome != nil && outcome.ExitCode == 0 {
			outcome.Stderr += warn
		}
	}()
	msg := strings.Join(msgs, "\n\n")

	repo, err := openRepo(dir)
	if err != nil {
		return nil, ErrUnsupported
	}

	if err := rememberCommandTip(repo); err != nil {
		return nil, err
	}
	if fromFile {
		var data []byte
		if messageFile == "-" {
			input, _ := ctx.Value(commitInputKey{}).(io.Reader)
			if input == nil {
				input = os.Stdin
			}
			data, err = io.ReadAll(input)
		} else {
			path := messageFile
			if path != "" && !filepath.IsAbs(path) {
				path = filepath.Join(dir, path)
			}
			data, err = os.ReadFile(path)
		}
		if err != nil {
			return &ExecResult{Stderr: fmt.Sprintf("fatal: could not read commit message: %v\n", err), ExitCode: 128}, nil
		}
		msg = string(data)
	}

	hooks := commandRun(ctx)
	if fromFile || len(msgs) > 0 {
		msg = cleanCommitMessage(msg)
		if msg == "" && !hooks.exists("prepare-commit-msg") && !(!noVerify && (hooks.exists("pre-commit") || hooks.exists("commit-msg"))) {
			return &ExecResult{Stderr: "Aborting commit due to empty commit message.\n", ExitCode: 1}, nil
		}
	} else if !amend && slices.Contains(args, "--no-edit") {
		root, _, e := mainGitDir(dir)
		if e != nil || !mergeInProgress(root) {
			return nil, ErrUnsupported
		}
		admin, e := resolveGitDir(root)
		if e != nil {
			return nil, e
		}
		data, e := os.ReadFile(filepath.Join(admin, "MERGE_MSG"))
		if e != nil {
			return nil, e
		}
		msg = cleanCommitMessage(string(data))
	} else {
		// Git stops before starting the editor or prepare-commit-msg
		// when a plain --no-verify commit has nothing to commit.
		if !amend {
			if noVerify && !all && !allowEmpty && len(paths) == 0 {
				wt, e := repo.Worktree()
				if e != nil {
					return nil, e
				}
				if !mergeInProgress(wt.Filesystem.Root()) {
					idx, e := repo.Storer.Index()
					if e != nil {
						return nil, e
					}
					if res, e := checkHookCommitIndex(repo, wt, dir, idx, false, false); res != nil || e != nil {
						return res, e
					}
				}
			}
			return nil, ErrUnsupported
		}
		// --amend without a supplied message keeps the HEAD message.
		headRef, herr := repo.Head()
		if herr != nil {
			return nil, ErrUnsupported
		}
		headCommit, herr := repo.CommitObject(headRef.Hash())
		if herr != nil {
			return nil, ErrUnsupported
		}
		msg = headCommit.Message
	}

	wt, err := repo.Worktree()
	if err != nil {
		return nil, ErrUnsupported
	}

	admin, err := resolveGitDir(wt.Filesystem.Root())
	if err != nil {
		return nil, err
	}
	indexPath := repoIndexPath(repo, wt)
	var prior plumbing.Hash
	if head, e := repo.Head(); e == nil {
		prior = head.Hash()
	}
	var hash plumbing.Hash
	defer func() {
		if hooks != nil && outcome != nil && outcome.ExitCode == 0 && returnErr == nil {
			env := []string{"GIT_INDEX_FILE=" + hooks.relative(indexPath), "GIT_EDITOR=:"}
			hooks.run(ctx, "post-commit", nil, env)
			if amend && !noRewrite {
				hooks.run(ctx, "post-rewrite", strings.NewReader(prior.String()+" "+hash.String()+"\n"), nil, "amend")
			}
		}
	}()
	unlock, err := lockWriteIndex(repo, wt)
	if err != nil {
		return nil, err
	}
	defer func() {
		if unlock != nil {
			unlock(outcome != nil && outcome.ExitCode == 0, &returnErr)
		}
	}()
	var stageWarnings string
	defer func() {
		if outcome != nil {
			outcome.Stderr = stageWarnings + outcome.Stderr
		}
	}()
	flushObjects, cleanupBufferedObjects, err := bufferRepoObjects(repo)
	if err != nil {
		return nil, err
	}
	defer cleanupBufferedObjects()
	if include {
		idx, err := repo.Storer.Index()
		if err != nil {
			return nil, err
		}
		known := map[string]bool{}
		for _, entry := range idx.Entries {
			known[entry.Name] = true
		}
		_, invalid, err := selectWritePaths(wt.Filesystem.Root(), dir, paths, known, true)
		if invalid != nil || err != nil {
			if invalid != nil {
				invalid.ExitCode = 128
			}
			return invalid, err
		}

		res, err := addToIndexConfigured(ctx, repo, wt, dir, append([]string{"-u", "--"}, paths...))
		if err != nil || res.ExitCode != 0 {
			return res, err
		}
		stageWarnings += res.Stderr
		paths = nil
	}

	opts := &gogit.CommitOptions{Amend: amend, All: all, AllowEmptyCommits: allowEmpty}
	if amend || len(paths) > 0 {
		// Refuse before anything is staged.
		if _, err := prepareMergeCommit(repo, wt.Filesystem.Root(), opts, amend, len(paths) > 0); err != nil {
			return &ExecResult{Stderr: fmt.Sprintf("fatal: %v\n", err), ExitCode: 128}, nil
		}
	}
	if all {
		res, err := addToIndexConfigured(ctx, repo, wt, dir, []string{"-u"})
		if err != nil || res.ExitCode != 0 {
			return res, err
		}
		stageWarnings += res.Stderr
		opts.All = false
	}

	if strictCommitIdentity(ctx) {
		author, committer, err := identities(ctx, repo)
		if err != nil {
			return &ExecResult{Stderr: fmt.Sprintf("fatal: %v\n", err), ExitCode: 128}, nil
		}
		name, email := authorFromContext(ctx)
		author = orElse(object.Signature{Name: name, Email: email, When: author.When}, author)
		if author.Name == "" || author.Email == "" {
			return &ExecResult{Stderr: "fatal: no author identity is configured; set it with bashy git config --global user.name NAME and bashy git config --global user.email EMAIL, or pass --author-name and --author-email\n", ExitCode: 128}, nil
		}
		committer = orElse(committer, author)
		opts.Author, opts.Committer = &author, &committer
	} else if opts.Author, opts.Committer, err = commitIdentities(ctx, repo); err != nil {
		return &ExecResult{Stderr: fmt.Sprintf("fatal: %v\n", err), ExitCode: 128}, nil
	}
	if amend {
		freshAuthor := opts.Author
		if err := prepareAmend(repo, opts); err != nil {
			return nil, ErrUnsupported
		}
		if resetAuthor {
			opts.Author = freshAuthor
		}
	}
	if name, email := authorFromContext(ctx); name != "" || email != "" {
		*opts.Author = orElse(object.Signature{Name: name, Email: email, When: opts.Author.When}, *opts.Author)
	}
	for _, name := range []string{opts.Author.Name, opts.Committer.Name} {
		if strings.TrimFunc(name, func(c rune) bool { return c <= 32 || strings.ContainsRune(",;<>\"\\", c) }) == "" {
			return &ExecResult{ExitCode: 128, Stderr: "fatal: name consists only of disallowed characters\n"}, nil
		}
	}
	mergeDone := func() {}
	if !amend && len(paths) == 0 {
		if mergeDone, err = prepareMergeCommit(repo, wt.Filesystem.Root(), opts, false, false); err != nil {
			if names, stageErr := unmergedNames(repo); stageErr == nil && len(names) > 0 {
				var out strings.Builder
				for _, name := range names {
					fmt.Fprintf(&out, "U\t%s\n", quotePath(name, false))
				}
				return &ExecResult{Stdout: out.String(), Stderr: "error: Committing is not possible because you have unmerged files.\nfatal: Exiting because of an unresolved conflict.\n", ExitCode: 128}, nil
			}
			return &ExecResult{Stderr: fmt.Sprintf("fatal: %v\n", err), ExitCode: 128}, nil
		}
	}

	var commitIndex *index.Index
	if hooks != nil {
		a := opts.Author
		hooks.authorEnv = []string{"GIT_AUTHOR_NAME=" + a.Name, "GIT_AUTHOR_EMAIL=" + a.Email, fmt.Sprintf("GIT_AUTHOR_DATE=@%d %s", a.When.Unix(), a.When.Format("-0700"))}
	}
	runHooks := func(path string) (*ExecResult, error) {
		indexFile := path
		if !strings.HasSuffix(path, ".lock") {
			path = hooks.relative(path)
		}
		env := []string{"GIT_INDEX_FILE=" + path, "GIT_EDITOR=:"}
		initial, e := readHookIndex(indexFile)
		if e != nil {
			return nil, e
		}
		if !noVerify && hooks.run(ctx, "pre-commit", nil, env) != 0 {
			return &ExecResult{ExitCode: 1}, nil
		}
		source := []string{"message"}
		if len(opts.Parents) > 1 && !fromFile && len(msgs) == 0 {
			source = []string{"merge"}
		}
		if amend && len(msgs) == 0 && !fromFile {
			source = []string{"commit", "HEAD"}
		}
		check := func() (*ExecResult, error) {
			if res, e := checkHookCommitIndex(repo, wt, dir, initial, amend, opts.AllowEmptyCommits); res != nil || e != nil {
				return res, e
			}
			// The eligible commit may become empty when pre-commit resets its index.
			opts.AllowEmptyCommits = true
			commitIndex, e = readHookIndex(indexFile)
			return nil, e
		}
		var res *ExecResult
		msg, res, err = hooks.message(ctx, admin, "COMMIT_EDITMSG", msg, env, noVerify, check, source...)
		return res, err
	}
	var partialHooks func(*index.Index) (*ExecResult, error)
	if hooks.exists("prepare-commit-msg") || hooks.exists("post-commit") || amend && !noRewrite && hooks.exists("post-rewrite") || !noVerify && (hooks.exists("pre-commit") || hooks.exists("commit-msg")) {
		if len(paths) == 0 {
			if e := flushObjects(); e != nil {
				return nil, e
			}
		}
		if all || include || len(paths) > 0 {
			partialHooks = func(idx *index.Index) (*ExecResult, error) {
				if e := flushObjects(); e != nil {
					return nil, e
				}
				res, e := hookIndex(admin, idx, runHooks)
				if e == nil && res == nil {
					*idx = *commitIndex
				}
				return res, e
			}
			if len(paths) == 0 {
				idx, e := repo.Storer.Index()
				if e != nil {
					return nil, e
				}
				if e := repo.Storer.SetIndex(idx); e != nil {
					return nil, e
				}
				storage, ok := repoFilesystemStorage(repo.Storer)
				if !ok {
					return nil, ErrUnsupported
				}
				if e := storage.BeforeIndexHook(); e != nil {
					return nil, e
				}
				res, e := runHooks(indexPath + ".lock")
				if adoptErr := storage.RefreshHookIndex(); adoptErr != nil {
					return nil, adoptErr
				}
				if res != nil || e != nil {
					return res, e
				}
			}
		} else {
			unlock(false, &err)
			unlock = nil
			if err != nil {
				return nil, err
			}
			if res, e := runHooks(indexPath); res != nil || e != nil {
				return res, e
			}
			unlock, err = lockWriteIndex(repo, wt)
			if err != nil {
				return nil, err
			}
		}
	}
	action := "commit"
	if _, err := repo.Head(); errors.Is(err, plumbing.ErrReferenceNotFound) {
		action += " (initial)"
	} else if amend {
		action += " (amend)"
	}
	var releaseLogs func()
	defer func() {
		if releaseLogs != nil {
			releaseLogs()
		}
	}()
	prepareLogs := func() (*ExecResult, error) {
		// A hook may have switched branches. Git updates the new HEAD
		// only if it still points at the original commit.
		if hooks != nil && hooks.started {
			dest, ref, e := refDestination(repo, plumbing.HEAD, "")
			if e != nil {
				return nil, e
			}
			var current plumbing.Hash
			if ref != nil {
				current = ref.Hash()
			}
			if current != prior {
				return &ExecResult{ExitCode: 128, Stderr: fmt.Sprintf("fatal: cannot lock ref 'HEAD': is at %s but expected %s\n", current, prior)}, nil
			}
			if storage, ok := repoFilesystemStorage(repo.Storer); ok {
				storage.ExpectedTip = plumbing.NewHashReference(dest, prior)
			}
		}
		subject, _, _ := strings.Cut(msg, "\n")
		releaseLogs, err = prepareHeadLogs(ctx, repo, dir, action+": "+subject)
		if err != nil {
			return &ExecResult{ExitCode: 128, Stderr: fmt.Sprintf("fatal: %v\n", err)}, nil
		}
		return nil, nil
	}
	var beforeCommitOnly func() (*ExecResult, error)
	if len(paths) > 0 {
		if partialHooks != nil {
			prepareIndex := partialHooks
			partialHooks = func(idx *index.Index) (*ExecResult, error) {
				if res, e := prepareIndex(idx); res != nil || e != nil {
					return res, e
				}
				return prepareLogs()
			}
			beforeCommitOnly = func() (*ExecResult, error) {
				return nil, flushObjects()
			}
		} else {
			beforeCommitOnly = func() (*ExecResult, error) {
				if e := flushObjects(); e != nil {
					return nil, e
				}
				return prepareLogs()
			}
		}
	}
	var summary string
	var abbrev *abbreviator
	_, headErr := repo.Head()
	initial := errors.Is(headErr, plumbing.ErrReferenceNotFound)
	if len(paths) > 0 {
		var refusal *ExecResult
		var report *string
		if !quiet {
			report = &summary
		}
		filter := newStageConversion(ctx, repo, wt.Filesystem.Root(), wt.Filesystem.Root())
		defer filter.report(&outcome)
		hash, refusal, err = commitOnlyPaths(filter, repo, wt, dir, paths, &msg, opts, report, partialHooks, beforeCommitOnly)
		if err != nil || refusal != nil {
			return refusal, err
		}
		if !quiet {
			abbrev, err = newAbbreviator(repo)
			if err != nil {
				return nil, err
			}
		}
	} else {
		if !quiet && len(opts.Parents) < 2 {
			idx, err := repo.Storer.Index()
			if err != nil {
				return nil, err
			}
			if commitIndex != nil {
				idx = commitIndex
			}
			previewTree, _, err := previewIndexTree(repo, idx)
			if err != nil {
				return nil, err
			}
			summary, err = partialCommitSummaryTree(repo, previewTree, amend)
			if err != nil {
				return nil, err
			}
		}
		if err := flushObjects(); err != nil {
			return nil, err
		}
		if res, e := prepareLogs(); res != nil || e != nil {
			return res, e
		}
		if !quiet {
			abbrev, err = newAbbreviator(repo)
			if err != nil {
				return nil, err
			}
		}
		hash, err = wt.CommitIndex(msg, opts, commitIndex)
		if errors.Is(err, gogit.ErrEmptyCommit) {
			return commitNoChanges(repo, wt, dir)
		}
		if err != nil {
			return nil, err
		}
	}

	mergeDone()

	if quiet {
		return &ExecResult{Stdout: ""}, nil
	}
	// Format output similar to git commit
	head, _ := repo.Head()
	branchName := "HEAD"
	if head != nil && head.Name().IsBranch() {
		branchName = head.Name().Short()
	}

	firstLine := strings.SplitN(msg, "\n", 2)[0]
	id := hash.String()[:7]
	if abbrev != nil {
		id = abbrev.abbrev(hash, 0)
	}
	if initial {
		branchName += " (root-commit)"
	} else if abbrev != nil && branchName == "HEAD" {
		branchName = "detached HEAD"
	}
	out := fmt.Sprintf("[%s %s] %s\n", branchName, id, firstLine)
	if opts.Author.Name != opts.Committer.Name || opts.Author.Email != opts.Committer.Email {
		out += fmt.Sprintf(" Author: %s <%s>\n", opts.Author.Name, opts.Author.Email)
	}
	return &ExecResult{Stdout: out + summary}, nil
}

// cleanCommitMessage applies git's default whitespace cleanup for an unedited message.
func cleanCommitMessage(msg string) string {
	var cleaned strings.Builder
	blank := false
	for line := range strings.SplitSeq(msg, "\n") {
		line = strings.TrimRight(line, " \t\r\v\f")
		if line == "" {
			blank = cleaned.Len() > 0
			continue
		}
		if blank {
			cleaned.WriteByte('\n')
			blank = false
		}
		cleaned.WriteString(line)
		cleaned.WriteByte('\n')
	}
	return cleaned.String()
}

func nativeBranch(ctx context.Context, dir string, args []string) (*ExecResult, error) {
	repo, err := openRepo(dir)
	if err != nil {
		return nil, ErrUnsupported
	}

	if len(args) > 0 && (args[0] == "-m" || args[0] == "--move") {
		return renameBranch(repo, dir, args[1:])
	}

	// `git branch --show-current` prints the current branch name, or
	// nothing in detached HEAD state (documented behavior).
	if len(args) == 1 && args[0] == "--show-current" {
		if head, herr := repo.Head(); herr == nil {
			if head.Name().IsBranch() {
				return &ExecResult{Stdout: head.Name().Short() + "\n"}, nil
			}
			return &ExecResult{Stdout: ""}, nil
		}
		if ref, rerr := repo.Reference(plumbing.HEAD, false); rerr == nil && ref.Type() == plumbing.SymbolicReference {
			target := ref.Target()
			if target.IsBranch() {
				return &ExecResult{Stdout: target.Short() + "\n"}, nil
			}
		}
		return &ExecResult{Stdout: ""}, nil
	}
	for _, a := range args {
		if a == "--show-current" {
			return nil, ErrUnsupported
		}
	}

	if len(args) > 0 && (args[0] == "-f" || args[0] == "--force") {
		if len(args) < 2 || len(args) > 3 || strings.HasPrefix(args[1], "-") {
			return nil, ErrUnsupported
		}
		name := plumbing.NewBranchReferenceName(args[1])
		if name.Validate() != nil || args[1] == "HEAD" {
			return &ExecResult{Stderr: fmt.Sprintf("fatal: '%s' is not a valid branch name\n", args[1]), ExitCode: 128}, nil
		}
		worktrees, err := collectWorktrees(dir)
		if err != nil {
			return nil, ErrUnsupported
		}
		for _, wt := range worktrees {
			if wt.branch == args[1] {
				return &ExecResult{Stderr: fmt.Sprintf("fatal: cannot force update the branch '%s' used by worktree at '%s'\n", args[1], wt.path), ExitCode: 128}, nil
			}
		}
		start := "HEAD"
		if len(args) == 3 {
			start = args[2]
		}
		target, err := writeCommitTarget(repo, start)
		if err != nil {
			return nil, ErrUnsupported
		}
		args := []string{"-m", "branch: Reset to " + start, name.String(), target.Hash.String()}
		return nativeUpdateRef(ctx, dir, args)
	}

	// Parse list flags. Unknown flags fail here, structurally — never
	// fall into a positional slot (GAPS.md section D).
	listRemote := false
	list, deleteFlag := false, false
	listAll := false
	verbose := false
	containsRef, mergedRef := "", ""
	veryVerbose := false
	var format string
	var hasFormat bool
	nonFlagArgs := []string{}
flags:
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--":
			if !list {
				return nil, ErrUnsupported
			}
			nonFlagArgs = append(nonFlagArgs, args[i+1:]...)
			break flags
		case "-vv":
			verbose, veryVerbose = true, true
		case "--merged":
			mergedRef, list = "HEAD", true
			if i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
				i++
				mergedRef = args[i]
			}
		case "-v", "--verbose":
			verbose = true
		case "--list":
			list = true
		case "--format":
			if i+1 == len(args) {
				return nil, ErrUnsupported
			}
			i++
			format, hasFormat, list = args[i], true, true
		case "-r", "--remotes":
			listRemote = true
		case "-a", "--all":
			listAll = true
		case "--contains":
			if i+1 < len(args) {
				i++
				containsRef = args[i]
			} else {
				return nil, ErrUnsupported
			}
		case "-D", "-d":
			deleteFlag = true
			// Delete verbs: consumed positionally below (args[0]).
			nonFlagArgs = append(nonFlagArgs, args[i])
		default:
			if value, ok := strings.CutPrefix(args[i], "--merged="); ok && value != "" {
				mergedRef, list = value, true
			} else if value, ok := strings.CutPrefix(args[i], "--format="); ok {
				format, hasFormat, list = value, true, true
			} else if strings.HasPrefix(args[i], "--contains=") {
				containsRef = strings.TrimPrefix(args[i], "--contains=")
			} else if strings.HasPrefix(args[i], "-") {
				return nil, ErrUnsupported
			} else {
				nonFlagArgs = append(nonFlagArgs, args[i])
			}
		}
	}

	// branchVerbose decorates one branch line with tip hash + subject.
	// Resolution failures degrade to the plain line: verbosity must
	// never break listing.
	var abbr *abbreviator
	if verbose {
		if abbr, err = newAbbreviator(repo); err != nil {
			return nil, ErrUnsupported
		}
	}
	branchVerbose := func(ref *plumbing.Reference) string {
		if !verbose {
			return ""
		}
		c, err := repo.CommitObject(ref.Hash())
		if err != nil {
			return ""
		}
		subj, _, _ := strings.Cut(strings.TrimSpace(c.Message), "\n")
		return " " + abbr.abbrev(ref.Hash(), 0) + " " + subj
	}

	// Listing mode: no non-flag args, or only -v/-r/-a/--contains
	isListMode := len(nonFlagArgs) == 0 || (len(args) > 0 && (args[0] == "-v" || args[0] == "-r" || args[0] == "-a"))

	if hasFormat && (listAll || listRemote || verbose) {
		return nil, ErrUnsupported
	}
	if list && deleteFlag {
		return nil, ErrUnsupported
	}
	if list || (isListMode && len(nonFlagArgs) == 0) {
		match := func(name string) bool {
			if len(nonFlagArgs) == 0 {
				return true
			}
			// Wildcards in branch patterns can also match '/'.
			return slices.ContainsFunc(nonFlagArgs, func(pattern string) bool {
				return wildmatchFlat(pattern, name)
			})
		}
		head, _ := repo.Head()
		if head != nil && !head.Name().IsBranch() && !listRemote && (!list || len(nonFlagArgs) == 0 || slices.ContainsFunc(nonFlagArgs, func(p string) bool { return strings.ContainsAny(p, "*?[(") })) {
			// Detached HEAD: host git leads with "* (HEAD detached at
			// <rev>)", where <rev> is how HEAD was reached; decline.
			return nil, ErrUnsupported
		}

		// Resolve --contains commit hash if specified
		var containsHash *plumbing.Hash
		if containsRef != "" {
			h, err := repo.ResolveRevision(plumbing.Revision(containsRef))
			if err != nil {
				return &ExecResult{
					Stderr:   fmt.Sprintf("error: no such commit '%s'\n", containsRef),
					ExitCode: 129,
				}, nil
			}
			containsHash = h
		}

		// Host git lists refs in refname order: locals, then remotes —
		// "remotes/"-prefixed under -a — with a symbolic remote ref as
		// "origin/HEAD -> origin/main".
		type row struct {
			mark, name, sym, track, worktree string
			ref                              *plumbing.Reference
		}
		var rows []row
		var mergedHash plumbing.Hash
		if mergedRef != "" {
			unmerged, err := unmergedNames(repo)
			if err != nil {
				return nil, err
			}
			if len(unmerged) != 0 {
				return &ExecResult{Stderr: "error: Merging is not possible because you have unmerged files.\nfatal: Exiting because of an unresolved conflict.\n", ExitCode: 128}, nil
			}
			commit, err := writeCommitTarget(repo, mergedRef)
			if err != nil {
				return nil, ErrUnsupported
			}
			mergedHash = commit.Hash
		}
		contains := func(ref *plumbing.Reference) bool {
			return (containsHash == nil || branchContainsCommit(repo, ref.Hash(), *containsHash)) &&
				(mergedRef == "" || branchContainsCommit(repo, mergedHash, ref.Hash()))
		}

		if !listRemote {
			refs, err := repo.Branches()
			if err != nil {
				return nil, ErrUnsupported
			}
			var locals []*plumbing.Reference
			if err := refs.ForEach(func(ref *plumbing.Reference) error {
				locals = append(locals, ref)
				return nil
			}); err != nil {
				return nil, ErrUnsupported
			}
			sort.Slice(locals, func(i, j int) bool { return locals[i].Name() < locals[j].Name() })
			cfg, cerr := repo.Config()
			checkedOut := map[string]string{}
			if worktrees, err := collectWorktrees(dir); err == nil {
				for _, wt := range worktrees {
					checkedOut[wt.branch] = wt.path
				}
			}
			for _, ref := range locals {
				if !contains(ref) {
					continue
				}
				name := ref.Name().Short()
				if !match(name) {
					continue
				}
				track := ""
				if verbose {
					if cerr != nil {
						return nil, ErrUnsupported
					}
					if bc, ok := cfg.Branches[name]; ok && bc.Merge != "" {
						t, ok := trackingNote(repo, ref, bc.Remote, bc.Merge)
						if !ok {
							return nil, ErrUnsupported
						}
						track = t
					}
				}
				mark := "  "
				if head != nil && ref.Name() == head.Name() {
					mark = "* "
				} else if checkedOut[name] != "" {
					mark = "+ "
				}
				var worktree string
				if veryVerbose && mark == "+ " {
					worktree = checkedOut[name]
				}
				if veryVerbose {
					if bc := cfg.Branches[name]; bc != nil && bc.Merge != "" {
						upstream := bc.Merge.Short()
						if bc.Remote != "." {
							upstream = bc.Remote + "/" + upstream
						}
						if track == "" {
							track = "[" + upstream + "]"
						} else {
							track = "[" + upstream + ": " + track[1:]
						}
					}
				}
				rows = append(rows, row{mark: mark, name: name, ref: ref, track: track, worktree: worktree})
			}
		}

		if listRemote || listAll {
			allRefs, err := repo.References()
			if err != nil {
				return nil, ErrUnsupported
			}
			var remotes []*plumbing.Reference
			if err := allRefs.ForEach(func(ref *plumbing.Reference) error {
				if ref.Name().IsRemote() {
					remotes = append(remotes, ref)
				}
				return nil
			}); err != nil {
				return nil, ErrUnsupported
			}
			sort.Slice(remotes, func(i, j int) bool { return remotes[i].Name() < remotes[j].Name() })
			prefix := ""
			if listAll {
				prefix = "remotes/"
			}
			for _, ref := range remotes {
				name := prefix + ref.Name().Short()
				if !match(name) {
					continue
				}
				if ref.Type() == plumbing.SymbolicReference {
					if containsHash != nil || mergedRef != "" {
						tip, err := repo.Reference(ref.Name(), true)
						if errors.Is(err, plumbing.ErrReferenceNotFound) {
							continue
						}
						if err != nil {
							return nil, ErrUnsupported
						}
						if !contains(tip) {
							continue
						}
					}
					rows = append(rows, row{mark: "  ", name: name, sym: ref.Target().Short()})
					continue
				}
				if !contains(ref) {
					continue
				}
				rows = append(rows, row{mark: "  ", name: name, ref: ref})
			}
		}

		// -v pads names to the widest listed one (symbolic refs excluded).
		width := 0
		for _, r := range rows {
			if r.sym == "" && len(r.name) > width {
				width = len(r.name)
			}
		}
		var b strings.Builder
		for _, r := range rows {
			if hasFormat {
				line, err := branchFormat(repo, r.ref, r.ref.Target(), r.mark == "* ", format)
				if err != nil {
					return nil, err
				}
				fmt.Fprintln(&b, line)
				continue
			}
			b.WriteString(r.mark)
			switch {
			case r.sym != "":
				fmt.Fprintf(&b, "%s -> %s", r.name, r.sym)
			case verbose:
				v := branchVerbose(r.ref)
				if r.track != "" || r.worktree != "" {
					if v == "" {
						return nil, ErrUnsupported
					}
					var notes string
					if r.worktree != "" {
						notes = " (" + r.worktree + ")"
					}
					if r.track != "" {
						notes += " " + r.track
					}
					if sp := strings.Index(v[1:], " "); sp >= 0 {
						v = v[:sp+1] + notes + v[sp+1:]
					}
				}
				fmt.Fprintf(&b, "%-*s%s", width, r.name, v)
			default:
				b.WriteString(r.name)
			}
			b.WriteByte('\n')
		}

		return &ExecResult{Stdout: b.String()}, nil
	}

	// No args or -v: list branches (original simple path)
	if len(args) == 0 || (len(args) == 1 && args[0] == "-v") {
		head, _ := repo.Head()
		refs, err := repo.Branches()
		if err != nil {
			return nil, ErrUnsupported
		}

		var b strings.Builder
		err = refs.ForEach(func(ref *plumbing.Reference) error {
			name := ref.Name().Short()
			if head != nil && ref.Name() == head.Name() {
				b.WriteString("* ")
			} else {
				b.WriteString("  ")
			}
			b.WriteString(name)
			b.WriteString(branchVerbose(ref))
			b.WriteByte('\n')
			return nil
		})
		if err != nil {
			return nil, ErrUnsupported
		}
		return &ExecResult{Stdout: b.String()}, nil
	}

	if deleteFlag && (len(args) != 2 || args[0] != "-D" && args[0] != "-d") {
		return nil, ErrUnsupported
	}

	// Delete branch: -D forces, -d refuses an unmerged branch.
	if args[0] == "-D" || args[0] == "-d" {
		if len(args) != 2 {
			return nil, ErrUnsupported
		}
		branchName := args[1]
		force := args[0] == "-D"
		refName := plumbing.NewBranchReferenceName(branchName)
		if refName.Validate() != nil {
			return nil, ErrUnsupported
		}
		worktrees, err := collectWorktrees(dir)
		if err != nil {
			return nil, ErrUnsupported
		}
		for _, wt := range worktrees {
			if wt.branch == branchName {
				return &ExecResult{Stderr: fmt.Sprintf("error: cannot delete branch '%s' used by worktree\n", branchName), ExitCode: 1}, nil
			}
		}
		ref, err := repo.Reference(refName, false)
		if err != nil {
			return &ExecResult{
				Stderr:   fmt.Sprintf("error: branch '%s' not found.\n", branchName),
				ExitCode: 1,
			}, nil
		}
		abbr, err := newAbbreviator(repo)
		if err != nil || ref.Type() != plumbing.HashReference {
			return nil, ErrUnsupported
		}
		if !force {
			cfg, err := repo.Config()
			if err != nil {
				return nil, err
			}
			if bc := cfg.Branches[branchName]; bc != nil && bc.Merge != "" {
				return nil, ErrUnsupported
			}
			if head, herr := repo.Head(); herr == nil {
				if head.Name() == refName {
					return &ExecResult{
						Stderr:   fmt.Sprintf("error: cannot delete branch '%s' used by worktree\n", branchName),
						ExitCode: 1,
					}, nil
				}
				if merged, aerr := isAncestor(repo, ref.Hash(), head.Hash()); aerr != nil {
					return nil, aerr
				} else if !merged {
					return &ExecResult{
						Stderr:   fmt.Sprintf("error: the branch '%s' is not fully merged.\n", branchName),
						ExitCode: 1,
					}, nil
				}
			}
		}
		res, err := nativeUpdateRef(ctx, dir, []string{"-d", refName.String(), ref.Hash().String()})
		if err != nil || res.ExitCode != 0 {
			return res, err
		}
		_, _ = dropConfigSection(dir, "branch", branchName) // best-effort config cleanup
		return &ExecResult{Stdout: fmt.Sprintf("Deleted branch %s (was %s).\n", branchName, abbr.abbrev(ref.Hash(), 0))}, nil
	}

	// Create branch at HEAD or an explicit start point.
	if (len(args) == 1 || len(args) == 2) && !strings.HasPrefix(args[0], "-") {
		branchName := args[0]
		refName := plumbing.NewBranchReferenceName(branchName)
		if err := refName.Validate(); err != nil {
			return &ExecResult{Stderr: fmt.Sprintf("fatal: '%s' is not a valid branch name\n", branchName), ExitCode: 128}, nil
		}
		if _, err := repo.Reference(refName, false); err == nil {
			return &ExecResult{Stderr: fmt.Sprintf("fatal: a branch named '%s' already exists\n", branchName), ExitCode: 128}, nil
		} else if !errors.Is(err, plumbing.ErrReferenceNotFound) {
			return nil, ErrUnsupported
		}
		start := "HEAD"
		if len(args) == 2 {
			start = args[1]
		}
		commit, err := writeCommitTarget(repo, start)
		if err != nil {
			return &ExecResult{Stderr: fmt.Sprintf("fatal: not a valid object name: '%s'\n", start), ExitCode: 128}, nil
		}
		tracks := &tracking{}
		if len(args) == 2 {
			if tracks, err = branchTracking(repo, dir, branchName, start); err != nil {
				return trackingRefusal(err), nil
			}
			defer tracks.drop()
		}
		res, err := nativeUpdateRef(ctx, dir, []string{"-m", "branch: Created from " + start, refName.String(), commit.Hash.String(), plumbing.ZeroHash.String()})
		if err == nil && res.ExitCode == 0 {
			text, err := tracks.commit()
			if err != nil {
				return trackingRefusal(err), nil
			}
			res.Stdout += text
		}
		return res, err
	}

	return nil, ErrUnsupported
}

func nativeCheckout(ctx context.Context, dir string, args []string) (*ExecResult, error) {
	return checkout(ctx, dir, args, false, false)
}

func nativeSwitch(ctx context.Context, dir string, args []string) (*ExecResult, error) {
	return checkout(ctx, dir, args, true, false)
}

type CheckoutArgsOptions struct {
	RunHooks bool // Only for an explicit user command.
}

// CheckoutArgs runs `git checkout ARGS` as Exec does, except that a new branch
// in a clone that has no index yet also gets its files. Git only moves HEAD
// there, and every file then counts as deleted.
func CheckoutArgs(dir string, args []string, options ...CheckoutArgsOptions) (*ExecResult, error) {
	if err := repositoryEnvironment(dir, "checkout"); err != nil {
		return &ExecResult{ExitCode: 128, Stderr: "fatal: " + err.Error() + "\n"}, nil
	}
	ctx := context.Background()
	if len(options) > 0 && options[0].RunHooks {
		ctx = hookContext(ctx, dir, "checkout")
	}
	warn, err := commandHooks(ctx, dir, "checkout", args)
	if err != nil {
		return &ExecResult{ExitCode: 128, Stderr: "fatal: " + err.Error() + "\n"}, nil
	}
	res, err := checkout(ctx, dir, args, false, true)
	if h := commandRun(ctx); h != nil && res != nil {
		res.Stderr += h.output.String()
	}

	if err == nil && res != nil && res.ExitCode == 0 {
		res.Stderr += warn
	}
	return res, err
}

func checkout(ctx context.Context, dir string, args []string, switching, populate bool) (result *ExecResult, retErr error) {
	if len(args) == 0 {
		return nil, ErrUnsupported
	}

	repo, err := openRepo(dir)
	if err != nil {
		return nil, ErrUnsupported
	}

	wt, err := repo.Worktree()
	if err != nil {
		return nil, ErrUnsupported
	}

	hooks := commandRun(ctx)
	flag := "1"
	var old plumbing.Hash
	if hooks != nil {
		if head, e := repo.Head(); e == nil {
			old = head.Hash()
		}
		defer func() {
			if retErr == nil && result != nil && result.ExitCode == 0 && hooks.exists("post-checkout") {
				var newHash plumbing.Hash
				if head, e := repo.Head(); e == nil {
					newHash = head.Hash()
				}
				result.ExitCode = hooks.run(ctx, "post-checkout", nil, nil, old.String(), newHash.String(), flag)
				if flag == "1" && result.ExitCode != 0 {
					result.ExitCode = 1
				}
			}
		}()
	}
	quiet := false
	defer func() {
		if quiet && retErr == nil && result != nil && result.ExitCode == 0 {
			result.Stdout = ""
			result.Stderr = ""
		}
	}()
	unlock, err := lockWriteIndex(repo, wt)
	if err != nil {
		return nil, err
	}
	defer func() { unlock(result != nil && result.ExitCode == 0, &retErr) }()

	// -f/--force discards local changes on branch switches (host parity
	// for the switch itself).
	force, detach := false, false
flags:
	for len(args) > 0 {
		switch args[0] {
		case "-f", "--force":
			if switching {
				return nil, ErrUnsupported
			}
			force = true
		case "--detach", "-d":
			detach = true
		case "-q", "--quiet":
			quiet = true
		default:
			break flags
		}
		args = args[1:]
	}
	if detach {
		if len(args) == 0 {
			args = []string{"HEAD"}
		}
		if len(args) != 1 || strings.HasPrefix(args[0], "-") {
			return nil, ErrUnsupported
		}
		return checkoutExisting(repo, wt, hooks != nil, args[0], force, true)
	}
	if len(args) == 0 {
		return nil, ErrUnsupported
	}
	if len(args) == 1 && args[0] == "-" {
		name, err := previousCheckout(wt.Filesystem.Root())
		if err != nil {
			return &ExecResult{ExitCode: 128, Stderr: "fatal: no previous branch\n"}, nil
		}
		return checkoutExisting(repo, wt, hooks != nil, name, force, false)
	}

	// `git checkout NAME --` says that NAME is no file.
	noFile := !switching && len(args) == 2 && args[1] == "--" && !strings.HasPrefix(args[0], "-")
	if noFile {
		args = args[:1]
	}
	// A name that is only a branch of a remote becomes a branch here.
	guess := func() (*ExecResult, bool, error) {
		start, refused := guessRemoteBranch(repo, args[0])
		if start == "" && refused == nil {
			return nil, false, nil
		}
		if !switching && !noFile {
			if _, err := os.Lstat(filepath.Join(dir, filepath.FromSlash(args[0]))); err == nil {
				if refused != nil {
					return nil, false, nil // git takes the file then
				}
				return &ExecResult{ExitCode: 128, Stderr: fmt.Sprintf("fatal: '%s' could be both a local file and a tracking branch.\nPlease use -- (and optionally --no-guess) to disambiguate\n", args[0])}, true, nil
			}
		}
		if refused != nil {
			return refused, true, nil
		}
		res, err := checkoutNewBranch(repo, wt, hooks != nil, []string{"-b", args[0], start}, force, false)
		return res, true, err
	}

	if switching {
		if args[0] == "--" && len(args) == 2 {
			args = args[1:]
		}
		switch args[0] {
		case "-c", "--create", "-C", "--force-create":
			return checkoutNewBranch(repo, wt, hooks != nil, args, false, false)
		}
		if len(args) == 1 && !strings.HasPrefix(args[0], "-") {
			if _, err := repo.Reference(plumbing.NewBranchReferenceName(args[0]), true); err == nil {
				return checkoutExisting(repo, wt, hooks != nil, args[0], false, false)
			} else if errors.Is(err, plumbing.ErrReferenceNotFound) {
				if _, err := writeCommitTarget(repo, args[0]); err != nil {
					if res, done, err := guess(); done || err != nil {
						return res, err
					}
				}
				return &ExecResult{ExitCode: 128, Stderr: fmt.Sprintf("fatal: invalid reference: %s\n", args[0])}, nil
			}
		}
		return nil, ErrUnsupported
	}

	for i, arg := range args {
		if arg != "--" || args[0] == "--ours" || args[0] == "--theirs" {
			continue
		}
		if i > 1 || force || i+1 == len(args) || i == 1 && strings.HasPrefix(args[0], "-") {
			return nil, ErrUnsupported
		}
		if i == 0 {
			flag = "0"
			return restorePaths(repo, wt, dir, "", args[1:], false, true, true)
		}
		flag = "0"
		return restorePaths(repo, wt, dir, args[0], args[2:], true, true, true)
	}

	// git checkout -b|-B <new-branch> [<start-point>]: create the branch at
	// <start-point> (default HEAD) and switch to it. -B resets the branch
	// to <start-point> when it already exists instead of failing.
	if args[0] == "-b" || args[0] == "-B" {
		return checkoutNewBranch(repo, wt, hooks != nil, args, force, populate)
	}

	if !strings.HasPrefix(args[0], "-") {
		_, branchErr := repo.Reference(plumbing.NewBranchReferenceName(args[0]), true)
		if len(args) == 1 {
			if branchErr == nil {
				return checkoutExisting(repo, wt, hooks != nil, args[0], force, false)
			}
			if _, err := writeCommitTarget(repo, args[0]); err == nil {
				return checkoutExisting(repo, wt, hooks != nil, args[0], force, false)
			}
			if res, done, err := guess(); done || err != nil {
				return res, err
			}
			if noFile {
				return &ExecResult{ExitCode: 128, Stderr: fmt.Sprintf("fatal: invalid reference: %s\n", args[0])}, nil
			}
		}
		hash, treeErr := resolveReadObject(repo, dir, args[0])
		if treeErr == nil {
			_, notTree, err := peelTreeObject(repo, hash)
			treeErr = err
			if notTree && err == nil {
				treeErr = ErrUnsupported
			}
		}
		if errors.Is(treeErr, ErrUnsupported) && strings.ContainsAny(args[0], "^~@") {
			return nil, treeErr
		}
		for _, arg := range args[1:] {
			if strings.HasPrefix(arg, "-") {
				return nil, ErrUnsupported
			}
		}
		if force {
			return nil, ErrUnsupported
		}
		if treeErr == nil && len(args) > 1 {
			if _, statErr := os.Lstat(filepath.Join(dir, filepath.FromSlash(args[0]))); statErr == nil {
				return &ExecResult{
					ExitCode: 128,
					Stderr:   fmt.Sprintf("fatal: ambiguous argument '%s': both revision and filename\nUse '--' to separate paths from revisions, like this:\n'git <command> [<revision>...] -- [<file>...]'\n", args[0]),
				}, nil
			}
			flag = "0"
			return restorePaths(repo, wt, dir, args[0], args[1:], true, true, true)
		}
		flag = "0"
		return restorePaths(repo, wt, dir, "", args, false, true, true)
	}

	// checkout --theirs/--ours [--] <paths>: resolve unmerged index
	// stages back into the worktree (conflict triage). Stage 3 is
	// theirs, stage 2 ours; the index collapses to the chosen side.
	// Our own merges are all-or-nothing and never leave U state, so in
	// practice this serves host-created conflicts in shared repos.
	if len(args) > 0 && (args[0] == "--theirs" || args[0] == "--ours") {
		flag = "0"
		return checkoutSide(repo, wt, dir, args[0] == "--theirs", args[1:])
	}

	return nil, ErrUnsupported
}

// checkoutExisting switches to an existing branch, or detaches HEAD at any
// other revision.
func checkoutExisting(repo *gogit.Repository, wt *gogit.Worktree, runHooks bool, name string, force, detach bool) (*ExecResult, error) {
	oldHead, err := repo.Storer.Reference(plumbing.HEAD)
	if err != nil {
		return nil, checkoutUnsupported("cannot read HEAD before checkout: %v", err)
	}
	var target plumbing.Hash
	var newHead *plumbing.Reference
	var done *ExecResult
	var upstream strings.Builder
	stay := (name == "HEAD" || name == "@") && !detach
	branchRef := plumbing.NewBranchReferenceName(name)
	ref, err := repo.Reference(branchRef, true)
	switch {
	case stay:
		head, err := repo.Head()
		if err != nil {
			return nil, checkoutUnsupported("cannot resolve HEAD: %v", err)
		}
		target, newHead, done = head.Hash(), oldHead, &ExecResult{}
		if oldHead.Type() == plumbing.SymbolicReference {
			if err := statusUpstream(&upstream, repo, oldHead.Target().Short(), target, true); err != nil {
				return nil, err
			}
		}
	case err == nil && !detach:
		if oldHead.Type() != plumbing.SymbolicReference || oldHead.Target() != branchRef {
			if where, used := branchUsedByOtherWorktree(wt, branchRef); used {
				return &ExecResult{Stderr: fmt.Sprintf("fatal: '%s' is already used by worktree at '%s'\n", name, where), ExitCode: 128}, nil
			}
		}
		target = ref.Hash()
		newHead = plumbing.NewSymbolicReference(plumbing.HEAD, branchRef)
		line := "Switched to branch"
		if oldHead.Type() == plumbing.SymbolicReference && oldHead.Target() == branchRef {
			line = "Already on"
		}
		done = &ExecResult{Stderr: fmt.Sprintf("%s '%s'\n", line, name)}
		if err := statusUpstream(&upstream, repo, name, target, true); err != nil {
			return nil, err
		}
	case detach || errors.Is(err, plumbing.ErrReferenceNotFound):
		commit, err := writeCommitTarget(repo, name)
		if err != nil {
			return &ExecResult{Stderr: fmt.Sprintf("fatal: invalid reference: %s\n", name), ExitCode: 128}, nil
		}
		target = commit.Hash
		newHead = plumbing.NewHashReference(plumbing.HEAD, target)
		subject := strings.SplitN(commit.Message, "\n", 2)[0]
		done = &ExecResult{Stderr: fmt.Sprintf("HEAD is now at %s %s\n", target.String()[:7], subject)}
	default:
		return nil, checkoutUnsupported("cannot read branch %q: %v", name, err)
	}
	record := func() error { return nil }
	if !stay {
		var cleanup func() error
		record, cleanup, err = checkoutLog(repo, wt.Filesystem.Root(), oldHead, target, name)
		if err != nil {
			return nil, err
		}
		defer cleanup()
	}
	if force {
		if res, ok := unsafeTarget(repo, wt, target); ok {
			return res, nil
		}
		if err := forceCheckout(repo, wt, runHooks, target, newHead); err != nil {
			return nil, checkoutUnsupported("worktree checkout failed: %v", err)
		}
		if err := record(); err != nil {
			return nil, err
		}
		if upstream.Len() > 0 {
			done.Stdout = strings.TrimRight(upstream.String(), "\n") + "\n"
		}
		return done, nil
	}
	names, err := unmergedNames(repo)
	if err != nil {
		return nil, err
	}
	if len(names) > 0 {
		var out strings.Builder
		for _, name := range names {
			fmt.Fprintf(&out, "%s: needs merge\n", name)
		}
		return &ExecResult{Stdout: out.String(), Stderr: "error: you need to resolve your current index first\n", ExitCode: 1}, nil
	}
	if mergeInProgress(wt.Filesystem.Root()) {
		return switchDuringMerge(), nil
	}
	setHead := func() error {
		if stay {
			return nil
		}
		return repo.Storer.SetReference(newHead)
	}
	if err := moveCheckout(repo, wt, runHooks, target, setHead); err != nil {
		if res, ok := checkoutRefusal(err); ok {
			return res, nil
		}
		return nil, checkoutUnsupported("%v", err)
	}
	if err := record(); err != nil {
		return nil, err
	}
	done.Stdout, err = worktreeChanges(repo, wt, true)
	if err != nil {
		return nil, err
	}
	if upstream.Len() > 0 {
		done.Stdout += strings.TrimRight(upstream.String(), "\n") + "\n"
	}
	return done, nil
}

// switchDuringMerge refuses to leave a merge that is not committed yet: the
// next commit on the other branch would record the merged side.
func switchDuringMerge() *ExecResult {
	return &ExecResult{Stderr: "fatal: cannot switch branch while merging\nConclude the merge with git commit, or give it up with git reset --hard.\n", ExitCode: 128}
}

// forceCheckout points HEAD at newHead and resets everything tracked to target.
func forceCheckout(repo *gogit.Repository, wt *gogit.Worktree, runHooks bool, target plumbing.Hash, newHead *plumbing.Reference) error {
	if e := guardCheckoutTarget(runHooks, repo, wt.Filesystem.Root(), wt.Filesystem.Root(), target); e != nil {
		return e
	}
	commit, err := repo.CommitObject(target)
	if err != nil {
		return err
	}
	return hardResetThen(repo, wt, commit, func() error { return repo.Storer.SetReference(newHead) })
}

// unsafeTarget refuses a forced checkout of a commit that must not be written
// before go-git, which moves HEAD first, gets to it.
func unsafeTarget(repo *gogit.Repository, wt *gogit.Worktree, target plumbing.Hash) (*ExecResult, bool) {
	_, err := checkoutPaths(repo, wt, target)
	return unsafePathResult(err)
}

// checkoutBlob replaces the directory entry without following symlinks or
// truncating a hard link to another file.
func checkoutBlob(repo *gogit.Repository, root, name string, hash plumbing.Hash, mode filemode.FileMode) error {
	if nestedWorktreePath(root, name) {
		return fmt.Errorf("path %s belongs to a nested repository", name)
	}
	tree, err := os.OpenRoot(root)
	if err != nil {
		return err
	}
	defer tree.Close()
	// Do not follow a replaced directory into another tracked directory.
	parent := filepath.Dir(name)
	for d := parent; d != "."; d = filepath.Dir(d) {
		if fi, err := tree.Lstat(d); err == nil && !fi.IsDir() {
			return fmt.Errorf("checkout: restore directory %q before checking out %q", d, name)
		}
	}
	if err := tree.MkdirAll(parent, 0o755); err != nil {
		return err
	}
	// Replace the directory entry, never truncate a symlink or hardlink target.
	tmp := filepath.Join(parent, ".checkout-"+rand.Text())
	var file *os.File
	var reader io.ReadCloser
	create := func() error { return nil }
	if mode == filemode.Symlink && linksDisabled(repo) {
		mode = filemode.Regular
	}
	if mode == filemode.Symlink {
		target, e := blobBytes(repo, hash)
		if e != nil {
			return e
		}
		create = func() error { return tree.Symlink(string(target), tmp) }
	} else {
		blob, e := repo.BlobObject(hash)
		if e != nil {
			return e
		}
		reader, e = blob.Reader()
		if e != nil {
			return e
		}
		defer reader.Close()
		perms, e := mode.ToOSFileMode()
		if e != nil {
			return e
		}
		create = func() error {
			var e error
			file, e = tree.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, perms.Perm()|0222)
			return e
		}
	}
	release, e := filesystem.OwnTemporary(func() (func(), error) {
		if e := create(); e != nil {
			return nil, e
		}
		return func() {
			if file != nil {
				file.Close()
			}
			tree.Remove(tmp)
		}, nil
	})
	if e != nil {
		return e
	}
	defer release()
	if file != nil {
		_, e := io.Copy(file, reader)
		if e = errors.Join(e, file.Close()); e != nil {
			return e
		}
	}

	if err := tree.Rename(tmp, name); err != nil {
		tree.Remove(tmp)
		return err
	}
	return nil
}

func repoIndexPath(repo *gogit.Repository, wt *gogit.Worktree) string {
	if s, ok := repoFilesystemStorage(repo.Storer); ok && s.Filesystem() != nil {
		return s.IndexPath()
	}
	if wt != nil && wt.Filesystem != nil {
		root := wt.Filesystem.Root()
		dotgit := filepath.Join(root, ".git")
		if fi, err := os.Stat(dotgit); err == nil {
			if fi.IsDir() {
				return filepath.Join(dotgit, "index")
			}
			if raw, err := os.ReadFile(dotgit); err == nil {
				line := strings.TrimSpace(string(raw))
				if strings.HasPrefix(line, "gitdir: ") {
					admin := strings.TrimPrefix(line, "gitdir: ")
					if !filepath.IsAbs(admin) {
						admin = filepath.Join(root, admin)
					}
					return filepath.Join(admin, "index")
				}
			}
		}
	}
	return ""
}

func checkoutUnsupported(format string, args ...any) error {
	return fmt.Errorf("%w: checkout: %s", ErrUnsupported, fmt.Sprintf(format, args...))
}

// checkoutNewBranch implements the documented branch-creating forms of
// git-checkout(1):
//
//	git checkout -b <new-branch> [<start-point>]
//	git checkout -B <new-branch> [<start-point>]
//
// <start-point> defaults to HEAD. -b refuses an existing branch; -B
// creates it or, if it exists, resets it to <start-point> ("transactional
// equivalent of git branch -f <branch> [<start-point>]; git checkout
// <branch>"). args[0] is the creation flag. Messages and exit codes
// follow host git; forms not modelled here (--track, --orphan, pathspecs
// after --) return ErrUnsupported before any write.
func checkoutNewBranch(repo *gogit.Repository, wt *gogit.Worktree, runHooks bool, args []string, force, populate bool) (*ExecResult, error) {
	switching := args[0] != "-b" && args[0] != "-B"
	reset := args[0] == "-B" || args[0] == "-C" || args[0] == "--force-create"
	if len(args) < 2 {
		if strings.HasPrefix(args[0], "--") {
			return &ExecResult{Stderr: fmt.Sprintf("error: option `%s' requires a value\n", args[0][2:]), ExitCode: 129}, nil
		}
		return &ExecResult{Stderr: fmt.Sprintf("error: switch `%s' requires a value\n", strings.TrimPrefix(args[0], "-")), ExitCode: 129}, nil
	}
	for _, a := range args[1:] {
		if strings.HasPrefix(a, "-") {
			return nil, checkoutUnsupported("%s with %q is not implemented natively", args[0], a)
		}
	}
	branchName := args[1]
	if len(args) > 3 {
		if switching {
			return &ExecResult{Stderr: "fatal: only one reference expected\n", ExitCode: 128}, nil
		}
		// Operands after <start-point> are pathspecs, which git rejects
		// in combination with a branch switch.
		return &ExecResult{Stderr: fmt.Sprintf("fatal: Cannot update paths and switch to branch '%s' at the same time.\n", branchName), ExitCode: 128}, nil
	}
	startPoint := "HEAD"
	if len(args) == 3 {
		startPoint = args[2]
	}
	commit, err := resolveCommit(repo, startPoint)
	if err != nil {
		if len(args) == 2 {
			// Implicit HEAD that does not resolve: an unborn branch.
			return nil, checkoutUnsupported("cannot resolve HEAD: %v", err)
		}
		if switching {
			return &ExecResult{Stderr: fmt.Sprintf("fatal: invalid reference: %s\n", startPoint), ExitCode: 128}, nil
		}
		return &ExecResult{Stderr: fmt.Sprintf("fatal: '%s' is not a commit and a branch '%s' cannot be created from it\n", startPoint, branchName), ExitCode: 128}, nil
	}

	branchRef := plumbing.NewBranchReferenceName(branchName)
	if err := branchRef.Validate(); err != nil {
		return &ExecResult{Stderr: fmt.Sprintf("fatal: '%s' is not a valid branch name\n", branchName), ExitCode: 128}, nil
	}
	oldBranch, err := repo.Storer.Reference(branchRef)
	switch {
	case err == nil:
		if !reset {
			return &ExecResult{Stderr: fmt.Sprintf("fatal: a branch named '%s' already exists\n", branchName), ExitCode: 128}, nil
		}
	case errors.Is(err, plumbing.ErrReferenceNotFound):
		oldBranch = nil
	default:
		return nil, checkoutUnsupported("cannot read branch %q: %v", branchName, err)
	}
	oldHead, err := repo.Storer.Reference(plumbing.HEAD)
	if err != nil {
		return nil, checkoutUnsupported("cannot read HEAD before checkout: %v", err)
	}
	record, cleanup, err := checkoutLog(repo, wt.Filesystem.Root(), oldHead, commit.Hash, branchName)
	if err != nil {
		return nil, err
	}
	defer cleanup()
	current := oldHead.Type() == plumbing.SymbolicReference && oldHead.Target() == branchRef
	if oldBranch != nil && !current {
		// -B must not move a branch out from under another worktree.
		if where, used := branchUsedByOtherWorktree(wt, branchRef); used {
			return &ExecResult{Stderr: fmt.Sprintf("fatal: '%s' is already used by worktree at '%s'\n", branchName, where), ExitCode: 128}, nil
		}
	}

	var upstream strings.Builder
	if oldBranch != nil {
		if err := statusUpstream(&upstream, repo, branchName, commit.Hash, true); err != nil {
			return nil, err
		}
	}

	_, common, err := mainGitDir(wt.Filesystem.Root())
	if err != nil {
		return nil, err
	}
	action := "branch: Created from "
	var before plumbing.Hash
	if oldBranch != nil {
		before = oldBranch.Hash()
		action = "branch: Reset to "
	}
	tracks := &tracking{}
	if len(args) == 3 {
		if tracks, err = branchTracking(repo, wt.Filesystem.Root(), branchName, startPoint); err != nil {
			return trackingRefusal(err), nil
		}
		defer tracks.drop()
	}
	recordBranch := func() error { return nil }
	if before != commit.Hash {
		var cleanup func() error
		recordBranch, cleanup, err = lockRefLog(context.Background(), repo, common, branchRef, before, commit.Hash, action+startPoint)
		if err != nil {
			return nil, err
		}
		defer cleanup()
	}
	setRefs := func() error {
		err := repo.Storer.SetReference(plumbing.NewHashReference(branchRef, commit.Hash))
		if err == nil {
			err = repo.Storer.SetReference(plumbing.NewSymbolicReference(plumbing.HEAD, branchRef))
		}
		if err != nil {
			// Do not leave a partial native attempt for RunExternal to trip
			// over: restore the branch (or drop the new one) and HEAD.
			if oldBranch == nil {
				_ = repo.Storer.RemoveReference(branchRef)
			} else {
				_ = repo.Storer.SetReference(oldBranch)
			}
			_ = repo.Storer.SetReference(oldHead)
			return fmt.Errorf("set branch %q: %w", branchName, err)
		}
		return nil
	}
	fill := false
	if populate {
		_, err := os.Stat(repoIndexPath(repo, wt))
		fill = errors.Is(err, os.ErrNotExist)
	}
	switch {
	case force:
		if res, ok := unsafeTarget(repo, wt, commit.Hash); ok {
			return res, nil
		}
		if err := hardResetThen(repo, wt, commit, setRefs); err != nil {
			return nil, fmt.Errorf("worktree checkout failed: %w", err)
		}
	case len(args) == 2 && (switching || !reset) && !fill:
		// At HEAD only references change: the index and the working tree
		// are left alone, whatever they hold.
		if err := setRefs(); err != nil {
			return nil, checkoutUnsupported("%v", err)
		}
	default:
		if mergeInProgress(wt.Filesystem.Root()) {
			return switchDuringMerge(), nil
		}
		if err := moveCheckout(repo, wt, runHooks, commit.Hash, setRefs); err != nil {
			if res, ok := checkoutRefusal(err); ok {
				return res, nil
			}
			return nil, checkoutUnsupported("%v", err)
		}
	}

	msg := fmt.Sprintf("Switched to a new branch '%s'\n", branchName)
	switch {
	case oldBranch != nil && current:
		msg = fmt.Sprintf("Reset branch '%s'\n", branchName)
	case oldBranch != nil:
		msg = fmt.Sprintf("Switched to and reset branch '%s'\n", branchName)
	}
	if err := recordBranch(); err != nil {
		return nil, err
	}
	if err := record(); err != nil {
		return nil, err
	}
	var changes string
	if !force && (len(args) == 3 || reset && !switching) {
		changes, err = worktreeChanges(repo, wt, true)
		if err != nil {
			return nil, err
		}
	}
	follows, err := tracks.commit()
	if err != nil {
		return trackingRefusal(err), nil
	}
	if upstream.Len() > 0 && follows == "" {
		changes += strings.TrimRight(upstream.String(), "\n") + "\n"
	}
	return &ExecResult{Stdout: changes + follows, Stderr: msg}, nil
}

// branchUsedByOtherWorktree reports whether branchRef is checked out by
// the main worktree or a linked worktree of the repository holding wt,
// returning that worktree's path. The caller has already established the
// branch is not checked out in wt itself.
func branchUsedByOtherWorktree(wt *gogit.Worktree, branchRef plumbing.ReferenceName) (string, bool) {
	if wt == nil || wt.Filesystem == nil {
		return "", false
	}
	_, mainGit, err := mainGitDir(wt.Filesystem.Root())
	if err != nil {
		return "", false
	}
	want := branchRef.String()
	if ref, _, err := mainHEAD(mainGit); err == nil && ref == want {
		return filepath.Dir(mainGit), true
	}
	admins, _ := worktreeAdmins(mainGit)
	for _, name := range admins {
		if ref, _, wp, err := worktreeAdminHEAD(mainGit, name); err == nil && ref == want {
			return wp, true
		}
	}
	return "", false
}

// checkoutSide implements `checkout --theirs|--ours [--] <paths...>`.
func checkoutSide(repo *gogit.Repository, wt *gogit.Worktree, dir string, theirs bool, args []string) (*ExecResult, error) {
	if len(args) > 0 && args[0] == "--" {
		args = args[1:]
	} else {
		for _, arg := range args {
			if strings.HasPrefix(arg, "-") {
				return nil, ErrUnsupported
			}
		}
	}
	if len(args) == 0 {
		return nil, ErrUnsupported
	}
	want := index.OurMode
	if theirs {
		want = index.TheirMode
	}
	idx, err := repo.Storer.Index()
	if err != nil {
		return nil, err
	}
	known := map[string]bool{}
	source := map[string]object.TreeEntry{}
	for _, e := range idx.Entries {
		known[e.Name] = true
		if e.Stage == 0 || e.Stage == want {
			source[e.Name] = object.TreeEntry{Mode: e.Mode, Hash: e.Hash}
		}
	}
	names, res, err := selectWritePaths(wt.Filesystem.Root(), dir, args, known, true)
	if res != nil || err != nil {
		return res, err
	}
	for _, name := range names {
		if _, ok := source[name]; !ok {
			return &ExecResult{ExitCode: 1, Stderr: fmt.Sprintf("error: path '%s' does not have the requested version\n", name)}, nil
		}
	}
	return applyPathSelection(repo, wt, idx, source, names, nil, false, true, nil)
}

func nativeRemote(ctx context.Context, dir string, args []string) (*ExecResult, error) {
	// Bare `remote` lists names; `remote -v` lists name + URL (both via
	// the typed Remotes helper — weave's template bootstrap uses these).
	if len(args) == 0 || (len(args) == 1 && args[0] == "-v") {
		root, _, err := mainGitDir(dir)
		if err != nil {
			root = dir // a bare repository
		}
		_, entries, err := listRemotes(root)
		if err != nil {
			return nil, ErrUnsupported
		}
		var b strings.Builder
		for _, e := range entries {
			if len(args) == 1 {
				url := ""
				if len(e.URLs) > 0 {
					url = e.URLs[0]
				}
				fmt.Fprintf(&b, "%s\t%s (fetch)\n%s\t%s (push)\n", e.Name, url, e.Name, url)
				continue
			}
			b.WriteString(e.Name + "\n")
		}
		return &ExecResult{Stdout: b.String()}, nil
	}
	if len(args) < 2 {
		return nil, ErrUnsupported
	}

	repo, err := openRepo(dir)
	if (args[0] == "remove" || args[0] == "rm") && errors.Is(err, config.ErrRefSpecMalformedSeparator) {
		repo, err = openRemoval(dir)
	}
	if err != nil {
		return nil, ErrUnsupported
	}
	remoteName := args[1]

	switch args[0] {
	case "add":
		// `remote add <name> <url>`: exactly one URL, like host git.
		if len(args) != 3 {
			return nil, ErrUnsupported
		}
		if res := addRemote(repo, dir, remoteName, args[2]); res != nil {
			return res, nil
		}
		return &ExecResult{Stdout: ""}, nil
	case "get-url":
		remote, err := repo.Remote(remoteName)
		if err != nil {
			return &ExecResult{
				Stderr:   fmt.Sprintf("fatal: No such remote '%s'\n", remoteName),
				ExitCode: 2,
			}, nil
		}
		urls := remote.Config().URLs
		if len(urls) == 0 {
			return &ExecResult{ExitCode: 1}, nil
		}
		return &ExecResult{Stdout: urls[0] + "\n"}, nil

	case "set-url":
		// `remote set-url <name> <url>` only; flags and <oldurl> decline.
		if len(args) != 3 || strings.HasPrefix(args[1], "-") || strings.HasPrefix(args[2], "-") {
			return nil, ErrUnsupported
		}
		cfg, cerr := repo.Config()
		if cerr != nil {
			return nil, ErrUnsupported
		}
		if _, ok := cfg.Remotes[remoteName]; !ok {
			return &ExecResult{
				Stderr:   fmt.Sprintf("error: No such remote '%s'\n", remoteName),
				ExitCode: 2,
			}, nil
		}
		if _, err := configSet(ctx, dir, "remote."+remoteName+".url", args[2], false, false); err != nil {
			return trackingRefusal(err), nil
		}
		return &ExecResult{Stdout: ""}, nil

	case "remove", "rm":
		if len(args) != 2 || strings.HasPrefix(remoteName, "-") {
			return nil, ErrUnsupported
		}
		if found, err := removeRemote(repo, dir, remoteName); errors.Is(err, ErrUnsupported) {
			return nil, ErrUnsupported
		} else if err != nil {
			return trackingRefusal(err), nil
		} else if !found {
			return &ExecResult{
				Stderr:   fmt.Sprintf("fatal: No such remote: '%s'\n", remoteName),
				ExitCode: 2,
			}, nil
		}
		return &ExecResult{Stdout: ""}, nil

	default:
		return nil, ErrUnsupported
	}
}

// showStagedPath serves `show :PATH`, the file as it is staged. Only a file
// named in full from the root is answered; `:N:path`, `:/text`, `:./path`, a
// submodule and a path that is not in the index stay refusals.
func showStagedPath(repo *gogit.Repository, name string) (*ExecResult, error) {
	idx, err := repo.Storer.Index()
	if err != nil || (len(name) > 1 && name[0] >= '0' && name[0] <= '3' && name[1] == ':') {
		return nil, ErrUnsupported
	}
	for _, e := range idx.Entries {
		if e.Name != name || e.Stage != 0 || e.IntentToAdd || e.Mode == filemode.Submodule {
			continue
		}
		notice, err := confinedBlobNotice(repo.Storer, e.Hash, name)
		if err != nil {
			return nil, ErrUnsupported
		}
		if notice != "" {
			return &ExecResult{Stdout: notice}, nil
		}
		data, err := blobBytes(repo, e.Hash)
		if err != nil {
			return nil, ErrUnsupported
		}
		return &ExecResult{Stdout: string(data)}, nil
	}
	return nil, ErrUnsupported
}

// showRevPath prints a blob as stored, a symlink's target, or a directory's
// entry names. The simple :path spelling reads a stage-zero index entry.
func showRevPath(dir, spec string) (*ExecResult, error) {
	repo, err := openRepo(dir)
	if err != nil {
		return nil, ErrUnsupported
	}
	if cfg, err := repo.Config(); err != nil {
		return nil, ErrUnsupported
	} else {
		for _, sub := range cfg.Raw.Section("diff").Subsections {
			if sub.Option("textconv") != "" {
				return nil, ErrUnsupported
			}
		}
	}
	rev, p, _ := SplitRevPath(spec)
	if rev == "" {
		return showStagedPath(repo, p)
	}
	rp, err := resolveReadPath(repo, dir, rev, p)
	switch {
	case errors.Is(err, ErrPathNotInRev):
		return &ExecResult{Stderr: "fatal: " + strings.TrimPrefix(err.Error(), ErrPathNotInRev.Error()+": ") + "\n", ExitCode: 128}, nil
	case errors.Is(err, plumbing.ErrReferenceNotFound):
		return &ExecResult{Stderr: fmt.Sprintf("fatal: invalid object name '%s'.\n", rev), ExitCode: 128}, nil
	case err != nil:
		return nil, ErrUnsupported
	}
	switch rp.Mode {
	case filemode.Dir:
		tree, err := repo.TreeObject(rp.Hash)
		if err != nil {
			return nil, ErrUnsupported
		}
		var b strings.Builder
		fmt.Fprintf(&b, "tree %s\n\n", spec)
		for _, e := range tree.Entries {
			b.WriteString(e.Name)
			if e.Mode == filemode.Dir {
				b.WriteByte('/')
			}
			b.WriteByte('\n')
		}
		return &ExecResult{Stdout: b.String()}, nil
	case filemode.Regular, filemode.Executable, filemode.Symlink, filemode.Deprecated:
		notice, err := confinedBlobNotice(repo.Storer, rp.Hash, p)
		if err != nil {
			return nil, ErrUnsupported
		}
		if notice != "" {
			return &ExecResult{Stdout: notice}, nil
		}
		data, err := blobBytes(repo, rp.Hash)
		if err != nil {
			return nil, ErrUnsupported
		}
		return &ExecResult{Stdout: string(data)}, nil
	}
	return nil, ErrUnsupported
}

func nativeShow(_ context.Context, dir string, args []string) (*ExecResult, error) {
	mode := "patch"
	patchAsked := false
	format := ""
	tabWidth := 8
	custom, oneline, terminator := false, false, true
	fullHash := false
	var rev, value string
	var operands []string
	var rawPaths []string
	var err error
flags:
	for i, arg := range args {
		switch {
		case arg == "--":
			rawPaths = append(rawPaths, args[i+1:]...)
			break flags
		case arg == "--patch":
			// Git prints a summary and the patch together; only one of
			// them is rendered here.
			if mode != "" && mode != "patch" {
				return nil, ErrUnsupported
			}
			mode, patchAsked = "patch", true
		case arg == "--no-ext-diff" || arg == "--no-color" || arg == "--color=never":
			// These are already the native engine defaults.
		case arg == "-s" || arg == "--no-patch":
			mode = ""
		case arg == "--stat" || arg == "--shortstat" || arg == "--numstat" || arg == "--name-only" || arg == "--name-status":
			if mode != "" && mode != "patch" && mode != arg || patchAsked {
				return nil, ErrUnsupported
			}
			mode = arg
		case arg == "--oneline":
			format, custom, oneline, terminator = "", false, true, true
			fullHash = false
		case arg == "--expand-tabs":
			tabWidth = 8
		case arg == "--no-expand-tabs":
			tabWidth = 0
		case strings.HasPrefix(arg, "--expand-tabs="):
			n, perr := strconv.Atoi(strings.TrimPrefix(arg, "--expand-tabs="))
			if perr != nil || n < 0 {
				return nil, ErrUnsupported
			}
			tabWidth = n
		case strings.HasPrefix(arg, "--format=") || strings.HasPrefix(arg, "--pretty="):
			_, value, _ = strings.Cut(arg, "=")
			format, custom, oneline, terminator, err = parseReadPretty(value)
			fullHash = value == "oneline"
			if err != nil {
				return nil, err
			}
		case strings.HasPrefix(arg, "-"):
			return nil, ErrUnsupported
		default:
			operands = append(operands, arg)
		}
	}
	if len(operands) > 0 {
		rev, operands = operands[0], operands[1:]
	}
	if rev == "" {
		rev = "HEAD"
	}
	if strings.Contains(rev, ":") {
		if mode == "patch" && !custom && !oneline && len(rawPaths) == 0 && len(operands) == 0 {
			return showRevPath(dir, rev)
		}
		return nil, ErrUnsupported
	}
	repo, err := openRepo(dir)
	if err != nil {
		return nil, ErrUnsupported
	}
	hash, err := resolveObjectName(repo, rev)
	if !slices.Contains(args, "--") {
		if errors.Is(err, plumbing.ErrReferenceNotFound) {
			if _, statErr := os.Lstat(filepath.Join(dir, rev)); statErr == nil {
				operands = append([]string{rev}, operands...)
				hash, err = resolveObjectName(repo, "HEAD")
			}
		}
		for _, name := range operands {
			if _, statErr := os.Lstat(filepath.Join(dir, name)); statErr != nil {
				return nil, ErrUnsupported
			}
			if _, revErr := resolveObjectName(repo, name); revErr == nil {
				return nil, ErrUnsupported
			}
		}
		rawPaths = append(rawPaths, operands...)
	} else if len(operands) != 0 {
		return nil, ErrUnsupported
	}
	if errors.Is(err, ErrUnsupported) {
		return nil, err
	}
	if err != nil {
		if rev == "HEAD" && os.Getenv(gitConfinedEnv) != "" && errors.Is(err, plumbing.ErrReferenceNotFound) {
			return &ExecResult{Stderr: "There is no commit yet on this branch. Run git status to see pending changes.\n", ExitCode: 128}, nil
		}
		return &ExecResult{
			Stderr:   fmt.Sprintf("fatal: ambiguous argument '%s': unknown revision or path not in the working tree.\n", rev),
			ExitCode: 128,
		}, nil
	}
	var tagHeader string
	if tag, tagErr := repo.TagObject(hash); tagErr == nil {
		if !custom || format != "" || len(rawPaths) != 0 || mode != "--name-only" && mode != "--name-status" {
			return nil, ErrUnsupported
		}
		if tag.PGPSignature != "" || tag.Message != "" && !strings.HasSuffix(tag.Message, "\n") {
			return nil, ErrUnsupported
		}
		tagHeader = fmt.Sprintf("tag %s\nTagger: %s <%s>\n\n%s", tag.Name, tag.Tagger.Name, tag.Tagger.Email, tag.Message)
		hash, err = resolveObjectName(repo, rev+"^{commit}")
		if err != nil {
			return nil, err
		}
	}
	commit, err := repo.CommitObject(hash)
	if err != nil {
		return &ExecResult{Stderr: fmt.Sprintf("fatal: bad object %s\n", rev), ExitCode: 128}, nil
	}
	if commit.NumParents() > 1 && (mode != "" || !custom || len(rawPaths) != 0) {
		return nil, ErrUnsupported
	}
	paths, err := readPathspecs(repo, dir, rawPaths, true)
	if err != nil {
		return nil, err
	}
	var b strings.Builder
	b.WriteString(tagHeader)
	var abbr *abbreviator
	if (oneline && !fullHash) || (custom && needsFormatAbbrev(format)) || mode == "patch" {
		abbr, err = newAbbreviator(repo)
		if err != nil {
			return nil, ErrUnsupported
		}
	}
	switch {
	case oneline:
		subject, _ := commitSubjectBody(commit.Message)
		if fullHash {
			b.WriteString(commit.Hash.String())
		} else {
			b.WriteString(abbr.abbrev(commit.Hash, 0))
		}
		if subject != "" {
			b.WriteString(" " + subject)
		}
		b.WriteByte('\n')
	case custom:
		var labels map[plumbing.Hash]string
		if strings.Contains(format, "%d") || strings.Contains(format, "%D") {
			labels, err = logDecorations(repo, false)
			if err != nil {
				return nil, ErrUnsupported
			}
		}
		line, ok := (logDate{now: time.Now()}).formatCommitExact(format, commit, abbr, labels[commit.Hash])
		if !ok {
			return nil, ErrUnsupported
		}
		b.WriteString(line)
		if terminator && format != "" {
			b.WriteByte('\n')
		}
	default:
		b.WriteString(mediumHeaderTabs(commit, tabWidth))
	}
	if mode == "" && len(paths) == 0 {
		return &ExecResult{Stdout: b.String()}, nil
	}
	base, target, err := historyTrees(commit)
	if err != nil {
		return nil, err
	}
	if len(paths) > 0 {
		rows, err := readTreeChanges(base, target, true, paths)
		if err != nil {
			return nil, ErrUnsupported
		}
		if len(rows) == 0 {
			return &ExecResult{}, nil
		}
	}
	var summary string
	switch mode {
	case "":
	case "patch":
		wt, err := repo.Worktree()
		if err != nil {
			return nil, ErrUnsupported
		}
		indent, err := diffIndentHeuristic(repo)
		if err != nil {
			return nil, err
		}
		summary, err = treePatch(wt.Filesystem.Root(), base, target, paths, false, indent, abbr)
		if err != nil {
			return nil, ErrUnsupported
		}
	default:
		summary, err = historySummary(repo, base, target, paths, mode)
		if err != nil {
			return nil, err
		}
	}
	appendHistoryDiff(&b, summary, oneline, custom, format)
	return &ExecResult{Stdout: b.String()}, nil
}

func nativeMerge(ctx context.Context, dir string, args []string) (outcome *ExecResult, returnErr error) {
	var noAutostash bool
	for key, value := range ConfigOverridesFromContext(ctx) {
		if key == "merge.autostash" && disabledStatusBool(strings.ToLower(value)) {
			noAutostash = true
			continue
		}
		if !slices.Contains([]string{"user.name", "user.email", "author.name", "author.email", "committer.name", "committer.email", "commit.gpgsign", "core.hookspath"}, key) {
			return nil, ErrUnsupported
		}
	}
	if slices.Equal(args, []string{"--abort"}) {
		return abortMerge(dir)
	}
	var noFF, ffOnly, quiet, noVerify, noSign bool
	var message, target string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--no-verify":
			noVerify = true
		case arg == "--no-gpg-sign":
			noSign = true
		case arg == "--no-ff":
			noFF, ffOnly = true, false
		case arg == "--ff-only":
			ffOnly, noFF = true, false
		case arg == "--no-autostash":
			noAutostash = true
		case arg == "--no-edit":
			// The built-in merge message is used without a terminal editor.
		case arg == "-q" || arg == "--quiet":
			quiet = true
		case arg == "-m" || arg == "--message":
			if i+1 == len(args) {
				return nil, ErrUnsupported
			}
			i++
			message = args[i]
		case strings.HasPrefix(arg, "--message="):
			message = strings.TrimPrefix(arg, "--message=")
		case strings.HasPrefix(arg, "-m"):
			message = arg[2:]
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
	wt, err := repo.Worktree()
	if err != nil {
		return nil, ErrUnsupported
	}
	root := wt.Filesystem.Root()
	if mergeInProgress(root) {
		return &ExecResult{Stderr: fmt.Sprintf("fatal: %v\n", errMergeUnfinished), ExitCode: 128}, nil
	}
	commit, err := writeCommitTarget(repo, target)
	if err != nil {
		return &ExecResult{Stderr: fmt.Sprintf("merge: '%s' - not something we can merge\n", target), ExitCode: 1}, nil
	}
	head, err := repo.Head()
	if err != nil || !head.Name().IsBranch() && head.Name() != plumbing.HEAD {
		return nil, ErrUnsupported
	}
	cfg, err := repo.Config()
	if err != nil || !ffOnly && !noFF && cfg.Raw.Section("merge").Option("ff") != "" ||
		!noAutostash && cfg.Raw.Section("merge").Option("autostash") != "" || cfg.Raw.Section("branch").Subsection(head.Name().Short()).Option("mergeoptions") != "" {
		return nil, ErrUnsupported
	}
	behind, err := isAncestor(repo, commit.Hash, head.Hash())
	if err != nil {
		return nil, err
	}
	ff, err := isAncestor(repo, head.Hash(), commit.Hash)
	if err != nil {
		return nil, err
	}
	ffDenied := !behind && !ff && ffOnly
	// The default message depends on the kind of ref spelling Git merged.
	if !ffDenied && !behind && (!ff || noFF) {
		if !head.Name().IsBranch() {
			return nil, ErrUnsupported
		}
		if message == "" {
			if ref, err := repo.Reference(plumbing.NewBranchReferenceName(target), true); err == nil && ref.Hash() == commit.Hash {
				message = fmt.Sprintf("Merge branch '%s'", target)
				patterns := cfg.Raw.Section("merge").Options.GetAll("suppressdest")
				if len(patterns) == 0 {
					patterns = []string{"master", "main"}
				}
				suppress := false
				for _, pattern := range patterns {
					if pattern == "" {
						suppress = false
						continue
					}
					match, err := path.Match(pattern, head.Name().Short())
					if err != nil {
						return nil, ErrUnsupported
					}
					suppress = suppress || match
				}
				if !suppress {
					message += " into " + head.Name().Short()
				}
			} else {
				return nil, ErrUnsupported
			}
		}
		message = cleanCommitMessage(message)
		if message == "" {
			return nil, ErrUnsupported
		}
	}
	base := head.Hash()
	if !ffDenied && !behind {
		if _, err := safePathsBetween(repo, root, head.Hash(), commit.Hash); err != nil {
			if res, ok := unsafePathResult(err); ok {
				return res, nil
			}
			return nil, err
		}
	}
	if !ffDenied && !behind && !ff {
		base, err = preflightDivergentMerge(repo, head.Hash(), commit.Hash)
		if res, ok := unsafePathResult(err); ok {
			return res, nil
		}
		if err != nil {
			return nil, fmt.Errorf("%w: %v", ErrUnsupported, err)
		}
	}
	var output string
	if !quiet && !ffDenied {
		if behind {
			output = "Already up to date.\n"
		} else {
			stat, err := mergeDiffStat(repo, base, commit.Hash)
			if err != nil {
				return nil, err
			}
			switch strings.ToLower(cfg.Raw.Section("merge").Option("stat")) {
			case "", "true":
			case "false":
				stat = ""
			default:
				return nil, ErrUnsupported
			}
			if ff && !noFF {
				abbr, err := newAbbreviator(repo)
				if err != nil {
					return nil, err
				}
				output = fmt.Sprintf("Updating %s..%s\nFast-forward\n", abbr.abbrev(head.Hash(), 0), abbr.abbrev(commit.Hash, 0)) + stat
			} else {
				output = "Merge made by the 'ort' strategy.\n" + stat
			}
		}
	}
	hooks := commandRun(ctx)
	var mergeStateDir string
	hookEnv := []string{"GIT_REFLOG_ACTION=merge " + target}
	if value, ok := os.LookupEnv("GIT_REFLOG_ACTION"); ok {
		hookEnv = []string{"GIT_REFLOG_ACTION=" + value}
	}
	defer func() {
		if !behind && hooks != nil && returnErr == nil && outcome != nil && outcome.ExitCode == 0 {
			hooks.run(ctx, "post-merge", nil, hookEnv, "0")
			if mergeStateDir != "" {
				removeState(mergeStateDir, "MERGE_MSG", "MERGE_HEAD", "MERGE_MODE")
			}
		}
	}()
	unlock, err := lockWriteIndex(repo, wt)
	if err != nil {
		return nil, err
	}
	defer func() {
		if unlock != nil {
			unlock(outcome != nil && outcome.ExitCode == 0, &returnErr)
		}
	}()
	finishOrig, err := prepareOrigHead(repo, head.Hash())
	if err != nil {
		return nil, err
	}
	defer finishOrig(false)
	if !ffDenied && !behind {
		action := "Merge made by the 'ort' strategy."
		if ff && !noFF {
			action = "Fast-forward"
		}
		releaseLogs, err := prepareHeadLogs(ctx, repo, dir, "merge "+target+": "+action)
		if err != nil {
			return nil, err
		}
		defer func() {
			if releaseLogs != nil {
				releaseLogs()
			}
		}()
		var rejected *ExecResult
		hookDeclined := errors.New("merge hook declined")

		beforeCommit := func(msg string) (string, error) {
			admin, e := resolveGitDir(root)
			if e != nil {
				return "", e
			}
			unlock(true, &e)
			unlock = nil
			if e != nil {
				return "", e
			}
			if err := finishOrig(true); err != nil {
				return "", err
			}
			releaseLogs()
			releaseLogs = nil
			env := append(append([]string{}, hookEnv...), "GIT_INDEX_FILE="+hooks.relative(repoIndexPath(repo, wt)), "GIT_EDITOR=:")
			if !noVerify && hooks.run(ctx, "pre-merge-commit", nil, env) != 0 {
				rejected = &ExecResult{ExitCode: 1}
			}
			mode := ""
			if noFF {
				mode = "no-ff"
			}
			for _, f := range [][2]string{{"MERGE_MODE", mode}, {"MERGE_HEAD", commit.Hash.String() + "\n"}, {"MERGE_MSG", msg}} {
				if e := os.WriteFile(filepath.Join(admin, f[0]), []byte(f[1]), 0666); e != nil {
					return "", e
				}
			}
			if rejected == nil {
				mergeStateDir = admin
				edited, res, e := hooks.message(ctx, admin, "MERGE_MSG", msg, env, noVerify, nil, "merge")
				if e != nil {
					return "", e
				}
				rejected = res
				if res != nil {
					if e := os.WriteFile(filepath.Join(admin, "MERGE_MSG"), []byte(msg), 0666); e != nil {
						return "", e
					}
				}
				if res == nil {
					unlock, e = lockWriteIndex(repo, wt)
					if e == nil {
						releaseLogs, e = prepareHeadLogs(ctx, repo, dir, "merge "+target+": "+action)
					}
					return edited, e
				}
			}
			return "", hookDeclined
		}
		if !hooks.exists("post-merge") && !hooks.exists("prepare-commit-msg") && (noVerify || !hooks.exists("commit-msg") && !hooks.exists("pre-merge-commit")) {
			beforeCommit = nil
		}
		var merged *Result
		if head.Name() == plumbing.HEAD {
			err = ffUpdate(repo, wt, plumbing.HEAD, head.Hash(), commit.Hash)
		} else {
			merged, err = mergeLocked(repo, wt, MergeOptions{NoVerify: noVerify, NoGPGSign: noSign, RepoPath: root, Ref: commit.Hash.String(), NoFF: noFF, FFOnly: ffOnly, Message: message, Context: ctx}, beforeCommit)
		}
		if err != nil {
			if errors.Is(err, hookDeclined) {
				return rejected, nil
			}
			if res, ok := unsafePathResult(err); ok {
				return res, nil
			}
			var conflict *ConflictError
			switch {
			case errors.As(err, &conflict):
				return &ExecResult{Stderr: err.Error() + " (conflict state not supported by native git)\n", ExitCode: 1}, nil
			case errors.Is(err, errMergeOverwrite):
				code := 2
				if ff && !noFF {
					code = 1
				}
				return &ExecResult{Stderr: err.Error() + "\n", ExitCode: code}, nil
			}
			return nil, fmt.Errorf("merge: %w", err)
		}
		if merged != nil {
			defer func() {
				if outcome != nil && returnErr == nil {
					outcome.Stderr += merged.Warnings
				}
			}()
		}
	}
	if err := finishOrig(true); err != nil {
		return nil, err
	}
	if ffDenied {
		return &ExecResult{Stderr: "fatal: " + errMergeNotFF.Error() + "\n", ExitCode: 128}, nil
	}
	return &ExecResult{Stdout: output}, nil
}

func nativeTag(ctx context.Context, dir string, args []string) (*ExecResult, error) {
	repo, err := openRepo(dir)
	if err != nil {
		return nil, err
	}
	var operands, messages []string
	var annotated, deleteMode, list, noSign bool
	var notes int
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--no-gpg-sign":
			noSign = true
		case arg == "-a" || arg == "--annotate":
			annotated = true
		case arg == "-d" || arg == "--delete":
			deleteMode = true
		case arg == "-l" || arg == "--list":
			list = true
		case strings.HasPrefix(arg, "--list="):
			list = true
			operands = append(operands, strings.TrimPrefix(arg, "--list="))
		case arg == "-n":
			list, notes = true, 1
		case strings.HasPrefix(arg, "-n"):
			notes, err = strconv.Atoi(arg[2:])
			if err != nil || notes < 0 {
				return nil, ErrUnsupported
			}
			list = true
		case arg == "-m" || arg == "--message":
			if i+1 >= len(args) {
				return nil, ErrUnsupported
			}
			i++
			messages = append(messages, args[i])
		case strings.HasPrefix(arg, "-m"):
			messages = append(messages, arg[2:])
		case strings.HasPrefix(arg, "--message="):
			messages = append(messages, strings.TrimPrefix(arg, "--message="))
		case strings.HasPrefix(arg, "-"):
			return nil, ErrUnsupported
		default:
			operands = append(operands, arg)
		}
	}
	if list || len(args) == 0 {
		if deleteMode || annotated || len(messages) != 0 {
			return nil, ErrUnsupported
		}
		return listTags(repo, operands, notes)
	}
	if deleteMode && !annotated && len(messages) == 0 && len(operands) > 1 {
		result := &ExecResult{}
		for _, name := range operands {
			deleted, e := nativeTag(ctx, dir, []string{"-d", name})
			if e != nil {
				return nil, e
			}
			result.Stdout += deleted.Stdout
			result.Stderr += deleted.Stderr
			if deleted.ExitCode != 0 {
				result.ExitCode = deleted.ExitCode
			}
		}
		return result, nil
	}
	if len(operands) == 0 || len(operands) > 2 || (deleteMode && (len(operands) != 1 || annotated || len(messages) > 0)) {
		return nil, ErrUnsupported
	}
	sign := "tag.gpgsign"
	if noSign || deleteMode {
		sign = ""
	}
	if _, err := checkCommandConfig(ctx, dir, "tag", nil, false, sign); err != nil {
		return &ExecResult{ExitCode: 128, Stderr: "fatal: " + err.Error() + "\n"}, nil
	}
	tagName := operands[0]
	refName := plumbing.NewTagReferenceName(tagName)
	if refName.Validate() != nil {
		return &ExecResult{Stderr: fmt.Sprintf("fatal: '%s' is not a valid tag name.\n", tagName), ExitCode: 128}, nil
	}
	if deleteMode {
		ref, err := repo.Reference(refName, false)
		if err != nil {
			return &ExecResult{Stderr: fmt.Sprintf("error: tag '%s' not found.\n", tagName), ExitCode: 1}, nil
		}
		if ref.Type() != plumbing.HashReference {
			return nil, ErrUnsupported
		}
		abbr, err := newAbbreviator(repo)
		if err != nil {
			return nil, err
		}
		id := abbr.abbrev(ref.Hash(), 0)
		res, err := nativeUpdateRef(ctx, dir, []string{"-d", refName.String(), ref.Hash().String()})
		if err != nil || res.ExitCode != 0 {
			return res, err
		}
		return &ExecResult{Stdout: fmt.Sprintf("Deleted tag '%s' (was %s)\n", tagName, id)}, nil
	}

	target := "HEAD"
	if len(operands) == 2 {
		target = operands[1]
	}
	hash, err := resolveReadObject(repo, dir, target)
	if err == nil {
		err = objectPresent(repo, hash)
	}
	if err != nil {
		return &ExecResult{Stderr: fmt.Sprintf("fatal: Failed to resolve '%s' as a valid ref.\n", target), ExitCode: 128}, nil
	}
	var opts *gogit.CreateTagOptions
	if annotated || len(messages) > 0 {
		message := cleanCommitMessage(strings.Join(messages, "\n\n"))
		if message == "" {
			return nil, ErrUnsupported
		}
		_, tagger, err := commitIdentities(ctx, repo)
		if err != nil {
			return &ExecResult{Stderr: fmt.Sprintf("fatal: %v\n", err), ExitCode: 128}, nil
		}
		opts = &gogit.CreateTagOptions{Message: message, Tagger: tagger}
	}
	if _, err = repo.CreateTag(tagName, hash, opts); err != nil {
		if errors.Is(err, gogit.ErrTagExists) {
			return &ExecResult{Stderr: fmt.Sprintf("fatal: tag '%s' already exists\n", tagName), ExitCode: 128}, nil
		}
		return nil, err
	}
	return &ExecResult{}, nil
}

func listTags(repo *gogit.Repository, patterns []string, notes int) (*ExecResult, error) {
	iter, err := repo.Tags()
	if err != nil {
		return nil, err
	}
	var refs []*plumbing.Reference
	if err := iter.ForEach(func(ref *plumbing.Reference) error {
		refs = append(refs, ref)
		return nil
	}); err != nil {
		return nil, err
	}
	sort.Slice(refs, func(i, j int) bool { return refs[i].Name() < refs[j].Name() })
	var b strings.Builder
	for _, ref := range refs {
		name := ref.Name().Short()
		if len(patterns) > 0 && !slices.ContainsFunc(patterns, func(p string) bool { return wildmatchFlat(p, name) }) {
			continue
		}
		if notes == 0 {
			fmt.Fprintln(&b, name)
			continue
		}
		obj, err := repo.Object(plumbing.AnyObject, ref.Hash())
		if err != nil {
			return nil, err
		}
		var msg string
		switch obj := obj.(type) {
		case *object.Tag:
			msg = obj.Message
		case *object.Commit:
			msg = obj.Message
		}
		lines := strings.Split(strings.TrimRight(msg, "\n"), "\n")
		if len(lines) == 1 && lines[0] == "" {
			fmt.Fprintln(&b, name)
			continue
		}
		fmt.Fprintf(&b, "%-15s %s\n", name, lines[0])
		for _, line := range lines[1:min(notes, len(lines))] {
			fmt.Fprintf(&b, "    %s\n", line)
		}
	}
	return &ExecResult{Stdout: b.String()}, nil
}

func nativeFetch(ctx context.Context, dir string, args []string) (*ExecResult, error) {
	repo, err := openRepo(dir)
	if err != nil {
		return nil, ErrUnsupported
	}

	fetchAll := false
	var prune *bool
	var tags, noTags bool
	appendHead := false
	var positionals []string

	for _, arg := range args {
		switch arg {
		case "-p", "--prune", "--no-prune":
			enabled := arg != "--no-prune"
			prune = &enabled
		case "--all":
			fetchAll = true
		case "--no-tags":
			noTags = true
		case "-a", "--append":
			appendHead = true
		case "--tags":
			tags = true
		case "-q", "--quiet":
			// Accept common flags
		default:
			if strings.HasPrefix(arg, "-") {
				return nil, ErrUnsupported
			}
			positionals = append(positionals, arg)
		}
	}

	if tags && noTags {
		return &ExecResult{ExitCode: 1, Stderr: "--tags and --no-tags are incompatible\n"}, nil
	}
	if fetchAll {
		if len(positionals) > 0 {
			return nil, ErrUnsupported
		}
		// Fetch every remote; FETCH_HEAD accumulates across them, as
		// git's --all runs each remote with --append after truncating.
		// Iterate in configuration order so FETCH_HEAD is deterministic
		// and the first remote wins when two tags disagree.
		cfg, err := repo.Config()
		if err != nil {
			return nil, ErrUnsupported
		}
		var afterAll []func() error
		var result ExecResult
		for i, remote := range cfg.Raw.Section("remote").Subsections {
			_, err := fetch(ctx, FetchOptions{RepoPath: dir, Remote: remote.Name, Tags: tags, NoTags: noTags, Append: appendHead || i > 0, Prune: prune}, &afterAll)
			if denied := ownershipResult(err); denied != nil {
				return denied, nil
			}
			if errors.Is(err, gogit.ErrForceNeeded) {
				result.ExitCode = 1
				result.Stderr += err.Error() + "\n"
				continue
			}
			if err != nil {
				// Auth errors etc — fall through
				return nil, ErrUnsupported
			}
		}
		for _, apply := range afterAll {
			if err := apply(); err != nil {
				return trackingRefusal(err), nil
			}
		}
		return &result, nil
	}

	// positionals: [<remote-or-path> [<refspec>...]]. A second-or-later
	// positional is an explicit refspec; the remote may be a configured
	// name or a local path / URL (typed Fetch routes accordingly).
	remote := "origin"
	var refSpecs []string
	if len(positionals) >= 1 {
		remote = positionals[0]
	}
	if len(positionals) >= 2 {
		refSpecs = positionals[1:]
	}

	res, err := fetch(ctx, FetchOptions{RepoPath: dir, Remote: remote, RefSpecs: refSpecs, Tags: tags, NoTags: noTags, Append: appendHead, Prune: prune}, nil)
	if err != nil {
		if errors.Is(err, ErrFetchCheckedOut) {
			return &ExecResult{ExitCode: 128, Stderr: "fatal: " + err.Error() + "\n"}, nil
		}
		if denied := ownershipResult(err); denied != nil {
			return denied, nil
		}
		if errors.Is(err, gogit.ErrForceNeeded) {
			return &ExecResult{ExitCode: 1, Stderr: err.Error() + "\n"}, nil
		}
		// Unsupported transport or remote.
		return nil, ErrUnsupported
	}
	_ = res
	return &ExecResult{Stdout: ""}, nil
}

// nativeLsFiles reads the index (not HEAD), in index order, like host
// git: the default/--cached listing, -s/--stage, -m/--modified,
// -d/--deleted and -o/--others with --exclude-standard, each with -z,
// --full-name, and plain file/directory path filters. --error-unmatch
// also accepts wildcard filters. Index-only listings can show conflict
// stages. Magic pathspecs, --ignored and bare --others decline.
func nativeLsFiles(_ context.Context, dir string, args []string) (*ExecResult, error) {
	z, stage, modified, deleted, others, excludeStd, cached, fullName := false, false, false, false, false, false, false, false
	dashDash, errorUnmatch, unmerged, directory := false, false, false, false
	var noEmptyDirectory bool
	var rawPaths []string
	for _, arg := range args {
		if !dashDash {
			switch arg {
			case "--":
				dashDash = true
				continue
			case "--cached", "-c":
				cached = true
				continue
			case "-z":
				z = true
				continue
			case "--unmerged", "-u":
				unmerged, stage = true, true
				continue
			case "--no-empty-directory":
				noEmptyDirectory = true
				continue
			case "--directory":
				directory = true
				continue
			case "--stage", "-s":
				stage = true
				continue
			case "--modified", "-m":
				modified = true
				continue
			case "--deleted", "-d":
				deleted = true
				continue
			case "--others", "-o":
				others = true
				continue
			case "--exclude-standard":
				excludeStd = true
				continue
			case "--error-unmatch":
				errorUnmatch = true
				continue
			case "--full-name":
				fullName = true
				continue
			}
			if strings.HasPrefix(arg, "--") {
				return nil, ErrUnsupported
			}
			if strings.HasPrefix(arg, "-") {
				if len(arg) == 1 {
					return nil, ErrUnsupported
				}
				for i := 1; i < len(arg); i++ {
					switch arg[i] {
					case 'c':
						cached = true
					case 'z':
						z = true
					case 'u':
						unmerged, stage = true, true
					case 's':
						stage = true
					case 'm':
						modified = true
					case 'd':
						deleted = true
					case 'o':
						others = true
					default:
						return nil, ErrUnsupported
					}
				}
				continue
			}
		}
		if arg == "" || strings.HasPrefix(arg, ":") {
			return nil, ErrUnsupported
		}
		rawPaths = append(rawPaths, arg)
	}
	if !errorUnmatch && slices.ContainsFunc(rawPaths, func(p string) bool { return strings.ContainsAny(p, "*?[\\") }) {
		return nil, ErrUnsupported
	}
	modes := 0
	for _, on := range []bool{cached || stage, modified, deleted, others} {
		if on {
			modes++
		}
	}
	if modes > 1 || (others && !excludeStd) || directory && (!others || len(rawPaths) > 0) || unmerged && errorUnmatch {
		return nil, ErrUnsupported
	}

	repo, err := openRepo(dir)
	if err != nil {
		return nil, ErrUnsupported
	}
	wt, err := repo.Worktree()
	if err != nil {
		return nil, ErrUnsupported
	}
	var ps *porcelainState
	if others || modified || deleted {
		ps, err = loadPorcelainState(repo, wt)
		if err != nil || (ps.unsupported != "" && ps.unsupported != unsupportedRenames) {
			return nil, ErrUnsupported
		}
	} else {
		idx, err := repo.Storer.Index()
		if err != nil {
			return nil, ErrUnsupported
		}
		ps = &porcelainState{idx: idx}
	}
	worktreeRoot := evalSymlinksPartial(wt.Filesystem.Root())
	absDir := evalSymlinksPartial(dir)
	relDir, err := filepath.Rel(worktreeRoot, absDir)
	if err != nil || relDir == ".." || strings.HasPrefix(relDir, ".."+string(filepath.Separator)) {
		return nil, ErrUnsupported
	}
	cwdPrefix := ""
	if relDir != "." && relDir != "" {
		cwdPrefix = filepath.ToSlash(relDir)
	}

	type pathFilter struct {
		prefix  string // repo-root-relative slash path; "" means repo root
		dirOnly bool
	}
	var filters []pathFilter
	if len(rawPaths) > 0 {
		filters = make([]pathFilter, 0, len(rawPaths))
		for _, raw := range rawPaths {
			prefix, dirOnly, ok := resolveWorktreePathSpec(worktreeRoot, absDir, raw)
			if !ok {
				return nil, ErrUnsupported
			}
			filters = append(filters, pathFilter{prefix: prefix, dirOnly: dirOnly})
		}
	} else if cwdPrefix != "" {
		filters = []pathFilter{{prefix: cwdPrefix, dirOnly: true}}
	}

	matched := make([]bool, len(filters))
	matches := func(p string) bool {
		keep := len(filters) == 0
		for i, f := range filters {
			spec := f.prefix
			if spec != "" && f.dirOnly {
				spec += "/"
			}
			if pathspecItemMatch(spec, p) != psMatchNone {
				matched[i], keep = true, true
			}
		}
		return keep
	}

	name := func(p string) string {
		disp := p
		if !fullName && cwdPrefix != "" {
			if rel, rerr := filepath.Rel(filepath.FromSlash(cwdPrefix), filepath.FromSlash(p)); rerr == nil {
				disp = filepath.ToSlash(rel)
				if strings.HasSuffix(p, "/") {
					disp += "/"
				}
			}
		}
		if z {
			return disp + "\x00"
		}
		return quotePath(disp, false) + "\n"
	}

	var b strings.Builder
	switch {
	case others:
		paths := ps.untracked
		if directory {
			paths = (&porcelainState{idx: ps.idx, untracked: slices.DeleteFunc(slices.Clone(paths), func(p string) bool { return !matches(p) })}).collapsedUntracked(cwdPrefix)
			if !noEmptyDirectory {
				paths, err = lsFilesDirectories(worktreeRoot, cwdPrefix, ps, paths)
				if err != nil {
					return nil, err
				}
			}
		}
		for _, p := range paths {
			if matches(p) {
				b.WriteString(name(p))
			}
		}
	case modified, deleted:
		for _, e := range ps.idx.Entries {
			y := ps.tracked[e.Name][1]
			if ((deleted && y == 'D') || (modified && (y == 'D' || y == 'M' || y == 'T'))) && matches(e.Name) {
				b.WriteString(name(e.Name))
			}
		}
	default:
		var lastExact string
		for _, e := range ps.idx.Entries {
			if unmerged && e.Stage == 0 || !matches(e.Name) || e.Name == lastExact {
				continue
			}
			if errorUnmatch && len(rawPaths) != 0 {
				// With --error-unmatch Git emits just the first index row
				// when the file is selected only by exact path arguments.
				nonExact := slices.ContainsFunc(filters, func(f pathFilter) bool {
					spec := f.prefix
					if spec != "" && f.dirOnly {
						spec += "/"
					}
					return spec != e.Name && pathspecItemMatch(spec, e.Name) != psMatchNone
				})
				if !nonExact {
					lastExact = e.Name
				}
			}
			if stage {
				fmt.Fprintf(&b, "%06o %s %d\t", uint32(e.Mode), e.Hash, e.Stage)
			}
			b.WriteString(name(e.Name))
		}
	}
	res := &ExecResult{Stdout: b.String()}
	if errorUnmatch {
		for i, raw := range rawPaths {
			if !matched[i] {
				res.ExitCode = 1
				res.Stderr += fmt.Sprintf("error: pathspec '%s' did not match any file(s) known to git\n", raw)
			}
		}
		if res.ExitCode != 0 {
			res.Stderr += "Did you forget to 'git add'?\n"
		}
	}
	return res, nil
}

// evalSymlinksPartial canonicalizes p by resolving symlinks on the deepest
// existing prefix of p and re-attaching any non-existent trailing segments,
// so deleted or historical paths inside symlinked roots (such as macOS
// /var -> /private/var) resolve cleanly against the worktree root.
func evalSymlinksPartial(p string) string {
	if abs, err := filepath.Abs(p); err == nil {
		p = abs
	}
	p = filepath.Clean(p)
	var tail []string
	cur := p
	for {
		if resolved, err := filepath.EvalSymlinks(cur); err == nil {
			for i := len(tail) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, tail[i])
			}
			return filepath.Clean(resolved)
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return p
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
	}
}

// resolveWorktreePathSpec resolves a raw path argument relative to absDir into
// a repo-root-relative slash prefix and whether the spelling requires a
// directory match (trailing slash, ".", or ".."). ok is false when the path
// escapes worktreeRoot.
func resolveWorktreePathSpec(worktreeRoot, absDir, raw string) (prefix string, dirOnly bool, ok bool) {
	slashed := filepath.ToSlash(raw)
	dirOnly = slashed == "." || slashed == ".." ||
		strings.HasSuffix(slashed, "/") ||
		strings.HasSuffix(slashed, "/.") ||
		strings.HasSuffix(slashed, "/..")
	target := raw
	if !filepath.IsAbs(target) {
		target = filepath.Join(absDir, filepath.FromSlash(raw))
	}
	target = filepath.Clean(target)
	rel, err := filepath.Rel(worktreeRoot, target)
	if err == nil && (rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator))) && filepath.IsAbs(raw) {
		// Resolve an aliased root such as /var without following a tracked
		// symlink at the last path component.
		parent := evalSymlinksPartial(filepath.Dir(target))
		rel, err = filepath.Rel(worktreeRoot, filepath.Join(parent, filepath.Base(target)))
	}
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || symlinkedParent(worktreeRoot, filepath.ToSlash(rel)) != "" {
		return "", false, false
	}
	if rel == "." || rel == "" {
		return "", dirOnly, true
	}
	return filepath.ToSlash(rel), dirOnly, true
}

// nativeBlame declines: host git's default blame format (boundary "^",
// author name, full timestamp, column padding) is not reproduced, and a
// lookalike is worse than a loud decline. The typed Blame API serves
// structured lines.
func nativeBlame(_ context.Context, _ string, _ []string) (*ExecResult, error) {
	return nil, ErrUnsupported
}

// parseGitDate attempts to parse a date string in common git formats.
// Dates without explicit timezone are interpreted in the local timezone,
// matching git's default behavior.
func parseGitDate(s string) (time.Time, error) {
	now := time.Now()
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "today":
		return now, nil
	case "midnight":
		return time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.Local), nil
	case "yesterday":
		return now.AddDate(0, 0, -1), nil
	}
	fields := strings.Fields(strings.ToLower(s))
	if len(fields) == 3 && fields[1] == "days" && fields[2] == "ago" {
		if n, err := strconv.Atoi(fields[0]); err == nil && n >= 0 && n <= 365000 {
			return now.AddDate(0, 0, -n), nil
		}
	}
	formats := []string{
		"2006-01-02",
		"2006-01-02T15:04:05",
		"Jan 2 2006",
		"2 Jan 2006",
	}
	// Try local timezone first (matches git behavior)
	for _, f := range formats {
		if t, err := time.ParseInLocation(f, s, time.Local); err == nil {
			return t, nil
		}
	}
	// Try RFC3339 which includes timezone
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, nil
	}
	return time.Time{}, fmt.Errorf("unsupported date format: %s", s)
}

// branchContainsCommit checks if the branch tip is an ancestor of (or equal to)
// the given commit, meaning the branch contains that commit in its history.
func branchContainsCommit(repo *gogit.Repository, branchTip, target plumbing.Hash) bool {
	if branchTip == target {
		return true
	}
	// Walk backwards from branchTip looking for target
	iter, err := repo.Log(&gogit.LogOptions{From: branchTip})
	if err != nil {
		return false
	}
	found := false
	_ = iter.ForEach(func(c *object.Commit) error {
		if c.Hash == target {
			found = true
			return fmt.Errorf("stop")
		}
		return nil
	})
	return found
}

// mediumHeader is git's default ("medium") commit header: hash, author,
// date, then every message line indented four spaces — blank lines too.
func expandTabStops(line string, width int) string {
	if width <= 0 || strings.IndexByte(line, '\t') < 0 {
		return line
	}
	var b strings.Builder
	col := 0
	for _, r := range line {
		if r == '\t' {
			spaces := width - (col % width)
			for range spaces {
				b.WriteByte(' ')
			}
			col += spaces
		} else {
			b.WriteRune(r)
			col++
		}
	}
	return b.String()
}

func mediumHeader(c *object.Commit) string {
	return mediumHeaderTabs(c, 8)
}

func mediumHeaderTabs(c *object.Commit, tabWidth int) string {
	return logDate{}.logHeader(c, tabWidth, false, "", nil)
}

func (date logDate) logHeader(c *object.Commit, tabWidth int, decorate bool, label string, abbr *abbreviator) string {
	var b strings.Builder
	fmt.Fprintf(&b, "commit %s", c.Hash)
	if decorate {
		b.WriteString(decoration(label))
	}
	if abbr != nil && len(c.ParentHashes) > 1 {
		b.WriteString("\nMerge:")
		for _, p := range c.ParentHashes {
			b.WriteString(" " + abbr.abbrev(p, 0))
		}
	}
	fmt.Fprintf(&b, "\nAuthor: %s <%s>\nDate:   %s\n\n", c.Author.Name, c.Author.Email,
		date.render(c.Author.When))
	for _, line := range strings.Split(strings.TrimRight(c.Message, "\n"), "\n") {
		b.WriteString("    ")
		b.WriteString(expandTabStops(line, tabWidth))
		b.WriteByte('\n')
	}
	return b.String()
}

// gitDefaultDate is host git's --date=default layout (%ad/%cd).
const gitDefaultDate = "Mon Jan 2 15:04:05 2006 -0700"

// formatPlaceholder matches one --format placeholder.
var formatPlaceholder = regexp.MustCompile(`%(an|ae|cn|ce|[ac][dDiIstrh]|x[[:xdigit:]]{2}|[HhTtPpsbBn%]|.)`)

// Decline the whole format if any placeholder is unknown.
func (date logDate) formatCommitExact(format string, c *object.Commit, abbr *abbreviator, label string) (string, bool) {
	ok := true
	out := formatPlaceholder.ReplaceAllStringFunc(format, func(m string) string {
		switch m {
		case "%d":
			return decoration(label)
		case "%D":
			return label
		case "%n":
			return "\n"
		case "%%":
			return "%"
		case "%h", "%t", "%p":
			if abbr == nil {
				ok = false
				return m
			}
			switch m {
			case "%t":
				return abbr.abbrev(c.TreeHash, 0)
			case "%p":
				parents := make([]string, len(c.ParentHashes))
				for i, hash := range c.ParentHashes {
					parents[i] = abbr.abbrev(hash, 0)
				}
				return strings.Join(parents, " ")
			default:
				return abbr.abbrev(c.Hash, 0)
			}
		}
		if len(m) == 4 && strings.HasPrefix(m, "%x") {
			value, _ := strconv.ParseUint(m[2:], 16, 8)
			return string([]byte{byte(value)})
		}
		v, known := date.formatCommit(m, c)
		if !known {
			ok = false
			return m
		}
		return v
	})
	return out, ok
}

// trackingNote is `branch -v`'s upstream annotation: "[ahead N, behind
// M]", "[ahead N]", "[behind M]", "[gone]" when the upstream ref is
// missing, or "" when in sync. ok is false for an upstream it cannot
// resolve the way host git does (for example, a non-branch merge ref).
func trackingNote(repo *gogit.Repository, ref *plumbing.Reference, remote string, merge plumbing.ReferenceName) (string, bool) {
	if remote == "" || !merge.IsBranch() {
		return "", false
	}
	upName := merge
	if remote != "." {
		upName = plumbing.NewRemoteReferenceName(remote, merge.Short())
	}
	up, err := repo.Reference(upName, true)
	if err != nil {
		return "[gone]", true
	}
	ahead, behind, err := trackingCounts(repo, ref.Hash(), up.Hash())
	if err != nil {
		return "", false
	}
	switch {
	case ahead > 0 && behind > 0:
		return fmt.Sprintf("[ahead %d, behind %d]", ahead, behind), true
	case ahead > 0:
		return fmt.Sprintf("[ahead %d]", ahead), true
	case behind > 0:
		return fmt.Sprintf("[behind %d]", behind), true
	}
	return "", true
}

func trackingCounts(repo *gogit.Repository, tip, upstream plumbing.Hash) (int, int, error) {
	if tip == upstream {
		return 0, 0, nil
	}
	reach := func(h plumbing.Hash) (map[plumbing.Hash]bool, error) {
		set := map[plumbing.Hash]bool{}
		err := walkAncestors(repo, h, func(c *object.Commit) { set[c.Hash] = true })
		return set, err
	}
	mine, err := reach(tip)
	if err != nil {
		return 0, 0, err
	}
	theirs, err := reach(upstream)
	if err != nil {
		return 0, 0, err
	}
	ahead, behind := 0, 0
	for h := range mine {
		if !theirs[h] {
			ahead++
		}
	}
	for h := range theirs {
		if !mine[h] {
			behind++
		}
	}
	return ahead, behind, nil
}
