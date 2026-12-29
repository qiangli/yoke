package git

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// selectExplicitRepository validates repository selectors before dispatch.
// A nil callback means the selection is identical to ordinary discovery.
// Other selections are accepted only for operations whose repository and
// worktree access can be directed without changing process-global state.
func selectExplicitRepository(ctx context.Context, dir, gitdir, worktree, verb string, argv []string) (func(context.Context, []string) (*ExecResult, error), error) {
	cwd, err := ResolvePath("", dir, false)
	if err != nil {
		return nil, err
	}
	if info, err := os.Stat(cwd); err != nil {
		return nil, err
	} else if !info.IsDir() {
		return nil, fmt.Errorf("%s is not a directory", cwd)
	}
	if gitdir != "" {
		gitdir, err = ResolvePath(cwd, gitdir, false)
		if err != nil {
			return nil, err
		}
	}
	configuredTree, configuredBare := "", false
	if gitdir != "" {
		configuredTree, configuredBare, err = explicitRepositoryConfig(gitdir)
		if err != nil {
			return nil, err
		}
	}
	if worktree != "" {
		worktree, err = ResolvePath(cwd, worktree, false)
		if err != nil {
			return nil, err
		}
	}
	root, _, found := mainGitDir(cwd)
	admin := ""
	if found == nil {
		admin, found = resolveGitDir(root)
	}
	if gitdir == "" && found == nil {
		gitdir = admin
	}
	if worktree == "" {
		if os.Getenv("GIT_DIR") != "" || gitdir != "" {
			if configuredTree != "" {
				worktree = configuredTree
			} else if !configuredBare {
				worktree = cwd
			}
		} else if found == nil {
			worktree = root
		}
	}
	if found == nil && sameGitPath(worktree, root) && (sameGitPath(gitdir, admin) || sameGitPath(gitdir, filepath.Join(root, ".git"))) {
		return nil, nil
	}
	if gitdir == "" {
		return nil, fmt.Errorf("native git cannot apply explicit repository selection to %s", verb)
	}
	// The separate-tree add implementation needs a normal checkout beside
	// the selected .git directory. It stages tracked regular files only.
	base := filepath.Dir(gitdir)
	parentAdmin, parentErr := resolveGitDir(base)
	bare := configuredBare || configuredTree == "" && bareGitDir(gitdir) && (parentErr != nil || !sameGitPath(parentAdmin, gitdir))
	if bare {
		base = gitdir
	}
	if !bare {
		if configuredTree != "" {
			base = configuredTree
		}
		if data, err := os.ReadFile(filepath.Join(gitdir, "gitdir")); err == nil {
			marker := strings.TrimSpace(string(data))
			if !filepath.IsAbs(marker) {
				marker = filepath.Join(gitdir, marker)
			}
			base = filepath.Dir(marker)
		}
	}
	baseAdmin, err := resolveGitDir(base)
	marker := filepath.Join(base, ".git")
	if !bare && (err != nil || !sameGitPath(baseAdmin, gitdir) && !sameGitPath(marker, gitdir)) {
		return nil, fmt.Errorf("native git cannot apply explicit git dir to %s", verb)
	}
	if err := checkRepositoryOwner(ctx, base, false, worktree, gitdir); err != nil {
		return nil, err
	}
	if bare && (verb == "add" || verb == "read-tree" || verb == "write-tree") {
		return nil, fmt.Errorf("native git cannot apply %s in a bare repository", verb)
	}
	if verb == "commit" {
		sign := "commit.gpgsign"
		if slices.Contains(argv, "--no-gpg-sign") {
			sign = ""
		}
		if _, err := checkCommandConfig(ctx, base, verb, commitHooks, slices.Contains(argv, "--no-verify"), sign); err != nil {
			return nil, err
		}
	}
	if verb != "add" && !explicitObjectCommand(verb) {
		return nil, fmt.Errorf("native git cannot apply explicit repository selection to %s", verb)
	}
	return func(ctx context.Context, args []string) (*ExecResult, error) {
		if verb == "add" {
			for key := range ConfigOverridesFromContext(ctx) {
				switch key {
				case "core.safecrlf", "core.autocrlf", "core.eol", "core.hookspath", "user.name", "user.email":
				default:
					return &ExecResult{ExitCode: 128, Stderr: "fatal: native add cannot apply " + key + " with explicit worktree\n"}, nil
				}
			}
		}
		if !sameGitPath(base, cwd) {
			for _, key := range []string{"GIT_OBJECT_DIRECTORY", "GIT_ALTERNATE_OBJECT_DIRECTORIES"} {
				if os.Getenv(key) != "" {
					return &ExecResult{ExitCode: 128, Stderr: "fatal: native git cannot apply " + key + " with explicit repository selection\n"}, nil
				}
			}
		}
		indexPath := os.Getenv("GIT_INDEX_FILE")
		if indexPath != "" && !filepath.IsAbs(indexPath) {
			if verb != "add" {
				return nil, fmt.Errorf("native git cannot apply relative GIT_INDEX_FILE with explicit repository selection")
			}
			indexPath, err = ResolvePath(worktree, indexPath, true)
			if err != nil {
				return &ExecResult{ExitCode: 128, Stderr: "fatal: " + err.Error() + "\n"}, nil
			}
		}
		if indexPath != "" {
			if info, err := os.Stat(indexPath); err == nil && info.IsDir() {
				return &ExecResult{ExitCode: 128, Stderr: "fatal: invalid GIT_INDEX_FILE directory " + indexPath + "\n"}, nil
			}
		}
		if verb != "add" {
			if !explicitObjectArgs(verb, args) {
				return nil, ErrUnsupported
			}
			if usesCurrentFolder(verb, args) && !sameGitPath(cwd, worktree) {
				return &ExecResult{ExitCode: 128, Stderr: "fatal: native git cannot apply names from the current folder with explicit repository selection to " + verb + "\n"}, nil
			}
		}
		if err := repositoryEnvironmentWithSelection(base, verb, true, args...); err != nil {
			return &ExecResult{ExitCode: 128, Stderr: "fatal: " + err.Error() + "\n"}, nil
		}
		if verb == "add" && !sameGitPath(base, worktree) {
			if err := explicitAddHookPath(ctx, base, os.Getenv("GIT_WORK_TREE") != ""); err != nil {
				return &ExecResult{ExitCode: 128, Stderr: "fatal: " + err.Error() + "\n"}, nil
			}
		}
		warn, err := commandHooks(ctx, base, verb, args)
		if err != nil {
			return &ExecResult{ExitCode: 128, Stderr: "fatal: " + err.Error() + "\n"}, nil
		}
		var result *ExecResult
		if verb == "add" {
			result, err = addExplicitWorktree(ctx, base, cwd, worktree, indexPath, args)
		} else {
			result, err = execHandlers[verb](ctx, base, args)
		}
		if err == nil && result != nil && result.ExitCode == 0 {
			result.Stderr += warn
		}
		return result, err
	}, nil
}

// explicitRepositoryConfig reads the selected git directory, including a
// submodule's .git pointer and a linked worktree's config.worktree. Git treats
// relative core.worktree as relative to the administrative directory.
func explicitRepositoryConfig(gitdir string) (string, bool, error) {
	admin := gitdir
	if fi, err := os.Stat(gitdir); err != nil {
		return "", false, err
	} else if !fi.IsDir() {
		data, readErr := os.ReadFile(gitdir)
		if readErr != nil {
			return "", false, readErr
		}
		name, ok := strings.CutPrefix(strings.TrimSpace(string(data)), "gitdir:")
		if !ok {
			return "", false, fmt.Errorf("invalid git dir file %s", gitdir)
		}
		admin, err = ResolvePath(filepath.Dir(gitdir), strings.TrimSpace(name), false)
		if err != nil {
			return "", false, err
		}
	}
	common := admin
	if data, err := os.ReadFile(filepath.Join(admin, "commondir")); err == nil {
		common, err = ResolvePath(admin, strings.TrimSpace(string(data)), false)
		if err != nil {
			return "", false, err
		}
	} else if !os.IsNotExist(err) {
		return "", false, err
	}
	cfg, err := configFromPaths(admin, []string{filepath.Join(common, "config")})
	if err != nil {
		return "", false, err
	}
	if cfg.Raw.HasSection("include") || cfg.Raw.HasSection("includeIf") {
		return "", false, fmt.Errorf("native git cannot apply config includes with explicit repository selection")
	}
	if enabled, ok := rawLookup(cfg, "extensions", "", "worktreeconfig"); ok && !disabledStatusBool(strings.ToLower(enabled)) {
		cfg, err = configFromPaths(admin, []string{filepath.Join(common, "config"), filepath.Join(admin, "config.worktree")})
		if err != nil {
			return "", false, err
		}
		if cfg.Raw.HasSection("include") || cfg.Raw.HasSection("includeIf") {
			return "", false, fmt.Errorf("native git cannot apply worktree config includes with explicit repository selection")
		}
	}
	bare, bareSet := rawLookup(cfg, "core", "", "bare")
	tree, treeSet := rawLookup(cfg, "core", "", "worktree")
	if !bareSet || !treeSet {
		global, err := globalConfigForRepo(admin)
		if err != nil {
			return "", false, err
		}
		if global.Raw.HasSection("include") || global.Raw.HasSection("includeIf") {
			return "", false, fmt.Errorf("native git cannot apply global config includes with explicit repository selection")
		}
		if !bareSet {
			bare, _ = rawLookup(global, "core", "", "bare")
		}
		if !treeSet {
			tree, treeSet = rawLookup(global, "core", "", "worktree")
		}
	}
	bare = strings.ToLower(bare)
	if bare != "" && !slices.Contains([]string{"true", "yes", "on", "1", "false", "no", "off", "0"}, bare) {
		return "", false, fmt.Errorf("native git cannot apply invalid core.bare")
	}
	configuredBare := bare == "true" || bare == "yes" || bare == "on" || bare == "1"
	if !treeSet || tree == "" {
		return "", configuredBare, nil
	}
	tree, err = ResolvePath(admin, tree, false)
	if err != nil {
		return "", configuredBare, fmt.Errorf("native git cannot apply core.worktree: %w", err)
	}
	return tree, configuredBare, nil
}

func explicitAddHookPath(ctx context.Context, base string, externalWorktreeEnv bool) error {
	value, override := ConfigOverridesFromContext(ctx)["core.hookspath"]
	if override {
		if value != "" && !filepath.IsAbs(value) && !strings.HasPrefix(value, "~/") {
			return fmt.Errorf("native add cannot apply relative core.hooksPath with explicit worktree")
		}
	}
	cfgs, err := readConfigSources(base, "", "add")
	if err != nil {
		return err
	}
	if externalWorktreeEnv {
		for i := len(cfgs) - 1; i >= 0; i-- {
			if _, ok := rawLookup(cfgs[i], "core", "", "attributesfile"); ok {
				return fmt.Errorf("native add cannot apply core.attributesFile with explicit GIT_WORK_TREE")
			}
		}
	}
	if override {
		return nil
	}
	for i := len(cfgs) - 1; i >= 0; i-- {
		if value, ok := rawLookup(cfgs[i], "core", "", "hookspath"); ok {
			if value != "" && !filepath.IsAbs(value) && !strings.HasPrefix(value, "~/") {
				return fmt.Errorf("native add cannot apply relative core.hooksPath with explicit worktree")
			}
			return nil
		}
	}
	return nil
}

// usesCurrentFolder reports whether git reads names from the place of the
// current folder in the work tree: the object verbs run in the repository's
// own folder, where such a name means another file.
func usesCurrentFolder(verb string, args []string) bool {
	if verb == "ls-tree" && !slices.Contains(args, "--full-tree") {
		return true
	}
	return slices.ContainsFunc(args, func(a string) bool { return strings.Contains(a, ":./") || strings.Contains(a, ":../") })
}

func explicitObjectCommand(verb string) bool {
	switch verb {
	case "rev-parse", "cat-file", "ls-tree", "read-tree", "write-tree", "commit-tree", "update-ref", "symbolic-ref", "show-ref", "merge-base":
		return true
	}
	return false
}

func explicitObjectArgs(verb string, args []string) bool {
	switch verb {
	case "rev-parse":
		if len(args) == 1 && args[0] == "--absolute-git-dir" {
			return true
		}
		return len(args) == 2 && args[0] == "--verify" && !strings.HasPrefix(args[1], "-")
	case "read-tree":
		return len(args) == 1 && (args[0] == "--empty" || !strings.HasPrefix(args[0], "-"))
	case "write-tree":
		return len(args) == 0
	case "cat-file":
		return len(args) == 2 && (args[0] == "-t" || args[0] == "-s" || args[0] == "-p" || args[0] == "blob" || args[0] == "tree" || args[0] == "commit")
	case "commit-tree":
		return len(args) > 0
	case "update-ref", "symbolic-ref", "show-ref", "merge-base", "ls-tree":
		return true
	}
	return false
}
