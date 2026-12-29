package git

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/object"
	treefs "github.com/go-git/go-git/v5/utils/merkletrie/filesystem"
)

func repositoryEnvironment(dir, verb string, args ...string) error {
	// Typed calls have no argv dispatcher. Commands with an explicit
	// selection or command-scope exceptions check those before dispatch.
	if verb != "init" && verb != "clone" && verb != "config" {
		if err := checkRepositoryOwner(context.Background(), dir, false); err != nil {
			return err
		}
	}
	return repositoryEnvironmentWithSelection(dir, verb, false, args...)
}

func repositoryEnvironmentWithSelection(dir, verb string, selected bool, args ...string) error {

	if verb == "commit" || verb == "merge" || verb == "reset" || verb == "cherry-pick" || verb == "revert" || (verb == "stash" && (len(args) == 0 || !slices.Contains([]string{"list", "show"}, args[0]))) {
		if root, _, e := mainGitDir(dir); e == nil {
			if admin, e := resolveGitDir(root); e == nil {
				lock := filepath.Join(admin, "HEAD.lock")
				if _, e := os.Lstat(lock); e == nil {
					return fmt.Errorf("cannot lock HEAD: %s exists", lock)
				} else if !os.IsNotExist(e) {
					return e
				}
			}
		}
	}
	if verb != "config" {
		if err := checkConfiguredWorktree(dir, verb, args...); err != nil {
			return err
		}
	}

	for _, key := range []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_COMMON_DIR", "GIT_OBJECT_DIRECTORY", "GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_NAMESPACE"} {
		if selected && (key == "GIT_DIR" || key == "GIT_WORK_TREE") {
			continue
		}
		v := os.Getenv(key)
		if v == "" {
			continue
		}
		if key == "GIT_INDEX_FILE" && slices.Contains([]string{"read-tree", "write-tree", "update-index", "ls-files", "add", "status", "diff", "commit", "reset"}, verb) {
			name := commandIndexPath(dir, v)
			if st, e := os.Stat(name); e == nil && st.IsDir() {
				return fmt.Errorf("invalid GIT_INDEX_FILE directory %q", name)
			}
		}
		if key == "GIT_INDEX_FILE" && slices.Contains([]string{"read-tree", "write-tree", "update-index", "ls-files", "cat-file", "ls-tree", "diff-tree", "archive", "show", "hash-object", "commit-tree", "add", "status", "diff", "commit", "reset"}, verb) {
			continue
		}
		if key == "GIT_INDEX_FILE" && (verb == "config" || verb == "log" || verb == "rev-parse" || verb == "stash" && len(args) > 0 && args[0] == "list") {
			continue
		}
		root, common, err := mainGitDir(dir)
		if err == nil && verb != "clone" && verb != "init" {
			admin, e := resolveGitDir(root)
			if e == nil {
				var expected string
				switch key {
				case "GIT_DIR":
					expected = admin
				case "GIT_WORK_TREE":
					expected = root
				case "GIT_INDEX_FILE":
					v = commandIndexPath(dir, v)
					expected = filepath.Join(admin, "index")
				case "GIT_ALTERNATE_OBJECT_DIRECTORIES":
					if redundantAlternates(dir, filepath.Join(common, "objects"), v) {
						continue
					}
				case "GIT_OBJECT_DIRECTORY":
					expected = filepath.Join(common, "objects")
				}
				if expected != "" {
					if !filepath.IsAbs(v) {
						v = filepath.Join(dir, v)
					}
					v, _ = filepath.Abs(v)
					if sameGitPath(v, expected) {
						continue
					}
				}
			}
		}
		return fmt.Errorf("native git cannot use %s for %s", key, verb)
	}
	return nil
}

func checkGrafts(root, common, verb string, args []string) error {
	switch verb {
	case "rev-parse":
		if len(args) > 0 && strings.HasPrefix(args[0], "--path-format=") {
			args = args[1:]
		}
		for len(args) >= 2 && args[0] == "--git-path" {
			args = args[2:]
		}
		if len(args) == 0 {
			return nil
		}
	case "rev-list", "log", "merge-base", "merge", "rebase", "cherry", "blame", "show", "branch", "describe", "pull", "push",
		"format-patch", "cherry-pick", "revert", "diff", "diff-tree", "for-each-ref", "commit", "reset", "checkout", "switch", "stash", "archive", "ls-tree", "cat-file", "tag", "fetch", "reflog":
	default:
		return nil
	}
	file := filepath.Join(common, "info", "grafts")
	if override, ok := os.LookupEnv("GIT_GRAFT_FILE"); ok {
		if override == "" {
			return nil
		}
		file = override
		if !filepath.IsAbs(file) {
			file = filepath.Join(root, file)
		}
	}
	if st, e := os.Stat(file); e == nil {
		if st.Size() != 0 || !st.Mode().IsRegular() {
			return refused("native git cannot interpret grafts")
		}
	} else if !os.IsNotExist(e) {
		return e
	}
	return nil
}

func checkConfiguredWorktree(dir, verb string, args ...string) error {
	root, common, err := mainGitDir(dir)
	if err != nil {
		if bareGitDir(dir) {
			return checkGrafts(dir, dir, verb, args)
		}
		return nil
	}
	if err := checkGrafts(root, common, verb, args); err != nil {
		return err
	}
	local, err := localConfigForWorktree(root, common)
	if verb == "remote" && errors.Is(err, config.ErrRefSpecMalformedSeparator) {
		local, err = readRemovalConfig(filepath.Join(common, "config"))
	}
	if err != nil {
		return err
	}
	path, ok := rawLookup(local, "core", "", "worktree")
	if !ok {
		global, err := globalConfigForRepo(root)
		if err != nil {
			return err
		}
		path, ok = rawLookup(global, "core", "", "worktree")
	}
	if ok {
		if !filepath.IsAbs(path) {
			path = filepath.Join(common, path)
		}
		if !sameGitPath(root, path) {
			return fmt.Errorf("native %s cannot apply core.worktree", verb)
		}
	}
	return nil
}

func localConfigForWorktree(root, common string) (*config.Config, error) {
	paths := []string{filepath.Join(common, "config")}
	cfg, err := configFromPaths(root, paths)
	if err != nil {
		return nil, err
	}
	if v, ok := rawLookup(cfg, "extensions", "", "worktreeconfig"); ok && !disabledStatusBool(strings.ToLower(v)) {
		admin, e := resolveGitDir(root)
		if e != nil {
			return nil, e
		}
		return configFromPaths(root, append(paths, filepath.Join(admin, "config.worktree")))
	}
	return cfg, nil
}

var commitHooks = []string{"pre-commit", "prepare-commit-msg", "commit-msg", "post-commit"}

// Extra object directories already recorded by the repository add no search roots.
func redundantAlternates(dir, objects, value string) bool {
	raw, err := os.ReadFile(filepath.Join(objects, "info", "alternates"))
	if err != nil {
		return false
	}
	known := []string{objects}
	for line := range strings.SplitSeq(strings.TrimSpace(string(raw)), "\n") {
		if line == "" {
			continue
		}
		if !filepath.IsAbs(line) {
			line = filepath.Join(objects, line)
		}
		known = append(known, line)
	}
	for _, p := range filepath.SplitList(value) {
		if p == "" {
			return false
		}
		if !filepath.IsAbs(p) {
			p = filepath.Join(dir, p)
		}
		if !slices.ContainsFunc(known, func(k string) bool { return sameGitPath(k, p) }) {
			return false
		}
	}
	return true
}

func sameGitPath(a, b string) bool {
	if filepath.Clean(a) == filepath.Clean(b) {
		return true
	}
	left, err := os.Stat(a)
	if err != nil {
		return false
	}
	right, err := os.Stat(b)
	return err == nil && os.SameFile(left, right)
}

// These hooks are not implemented by the native writer. Refuse before
// it can write refs or the index, including when --no-verify is present.
func unsupportedWriteHooks(verb string, args []string) []string {
	switch verb {
	case "commit", "merge", "pull", "checkout", "switch", "reset", "stash",
		"cherry-pick", "revert", "rebase", "worktree":
		if len(args) > 0 && ((verb == "stash" && slices.Contains([]string{"list", "show"}, args[0])) ||
			(verb == "worktree" && args[0] == "list")) {
			return nil
		}
		return []string{"reference-transaction", "post-index-change"}
	case "branch", "tag":
		list := len(args) == 0
		for _, arg := range args {
			switch {
			case arg == "--list" || arg == "-l", verb == "tag" && (strings.HasPrefix(arg, "-n") || strings.HasPrefix(arg, "--list=")):
				return nil
			case verb == "branch" && (arg == "--show-current" || arg == "--merged" || strings.HasPrefix(arg, "--merged=") || arg == "--format" || strings.HasPrefix(arg, "--format=")):
				return nil
			case verb == "branch" && slices.Contains([]string{"-a", "--all", "-v", "-vv", "--verbose", "-r", "--remotes"}, arg):
				list = true
			default:
				return []string{"reference-transaction"}
			}
		}
		if !list {
			return []string{"reference-transaction"}
		}
	case "symbolic-ref":
		operands := 0
		for _, arg := range args {
			if arg != "-q" && arg != "--quiet" && arg != "--short" {
				operands++
			}
		}
		if operands != 1 {
			return []string{"reference-transaction"}
		}
	case "update-ref", "fetch", "push":
		return []string{"reference-transaction"}
	case "remote":
		if len(args) > 0 && slices.Contains([]string{"remove", "rm", "rename", "prune", "update", "set-head"}, args[0]) {
			return []string{"reference-transaction"}
		}
	case "add", "read-tree", "write-tree", "update-index", "restore", "mv", "rm", "apply":
		return []string{"post-index-change"}
	}
	return nil
}

func refuseUnsupportedWriteHooks(ctx context.Context, dir, verb string, args []string) error {
	if names := unsupportedWriteHooks(verb, args); len(names) > 0 {
		_, err := checkCommandConfig(WithHookLimit(ctx), dir, verb, names, false, "")
		return err
	}
	return nil
}

func commandHooks(ctx context.Context, dir, verb string, args []string) (string, error) {
	if commandRun(ctx) != nil || hookLimited(ctx) {
		if err := refuseUnsupportedWriteHooks(ctx, dir, verb, args); err != nil {
			return "", err
		}
	}
	switch verb {
	case "worktree":
		if len(args) > 0 && args[0] == "add" {
			return checkCommandConfig(ctx, dir, verb, []string{"post-checkout"}, false, "")
		}
	case "push":
		return checkCommandConfig(ctx, dir, verb, []string{"pre-push"}, slices.Contains(args, "--no-verify"), "")
	case "rebase":
		return checkCommandConfig(ctx, dir, verb, []string{"pre-rebase"}, slices.Contains(args, "--no-verify"), "")
	case "checkout", "switch":
		return checkCommandConfig(ctx, dir, verb, []string{"post-checkout"}, false, "")
	case "stash", "merge", "pull", "add", "clean":
		return checkCommandConfig(ctx, dir, verb, nil, false, "")
	}
	return "", nil
}

func checkCommandConfig(ctx context.Context, dir, verb string, names []string, noVerify bool, sign string) (string, error) {
	root, common, err := mainGitDir(dir)
	if err != nil || verb == "receive-pack" {
		repo, e := openLinkedAt(dir, false)
		if verb == "remote" && errors.Is(e, config.ErrRefSpecMalformedSeparator) {
			repo, e = openRemoval(dir)
			if e != nil {
				return "", e
			}
		}
		if e != nil {
			return "", nil
		}
		cfg, e := repo.Config()
		if e != nil {
			return "", e
		}
		if !cfg.Core.IsBare {
			if err != nil {
				return "", err
			}
		} else {
			root, e = filepath.Abs(dir)
			if e != nil {
				return "", e
			}
			common = root
		}
	}
	// Typed callers can enter here without Exec's global option parser.
	inherited, e := EnvironmentConfig(os.LookupEnv)
	if e != nil {
		return "", e
	}
	if len(inherited) > 0 {
		explicit := ConfigOverridesFromContext(ctx)
		ctx = WithConfigOverrides(WithConfigOverrides(ctx, inherited), explicit)
	}
	cfgs, err := readConfigSources(root, "", verb)
	if err != nil {
		return "", err
	}
	lookup := func(key string) (string, bool) {
		if v, ok := ConfigOverridesFromContext(ctx)[normalizeConfigKey(key)]; ok {
			return v, true
		}
		section, sub, k, _ := splitConfigKey(key)
		for i := len(cfgs) - 1; i >= 0; i-- {
			if v, ok := rawLookup(cfgs[i], section, sub, k); ok {
				return v, true
			}
		}
		return "", false
	}
	for k := range ConfigOverridesFromContext(ctx) {
		if strings.HasPrefix(k, "include.") || strings.HasPrefix(k, "includeif.") || strings.HasPrefix(k, "filter.") {
			return "", fmt.Errorf("native %s cannot apply %s", verb, k)
		}
	}
	if sign != "" {
		if v, ok := lookup(sign); ok {
			switch strings.ToLower(v) {
			case "false", "no", "off", "0":
			default:
				return "", fmt.Errorf("native %s cannot sign (%s)", verb, sign)
			}
		}
	}
	// Library calls have no command hook run. Keep the stricter checks
	// for limited commands and server-side receive hooks.
	if commandRun(ctx) == nil && !hookLimited(ctx) && verb != "receive-pack" {
		return "", nil
	}
	path := filepath.Join(common, "hooks")
	displayPath := path
	if sameGitPath(common, filepath.Join(root, ".git")) {
		displayPath = filepath.Join(".git", "hooks")
	}
	if v, ok := lookup("core.hookspath"); ok {
		path = v
		if strings.HasPrefix(path, "~/") {
			home, err := os.UserHomeDir()
			if err != nil {
				return "", err
			}
			path = filepath.Join(home, path[2:])
		}
		displayPath = path
		if !filepath.IsAbs(path) {
			base := root
			if verb == "receive-pack" {
				base = common
			}
			path = filepath.Join(base, path)
		}
	}
	if h := commandRun(ctx); h != nil && !hookLimited(ctx) && (verb == "commit" || verb == "push" || verb == "checkout" || verb == "switch" || verb == "merge" || verb == "worktree" || verb == "pull") {
		h.root, h.path, h.displayPath = root, path, displayPath
		if runtime.GOOS == "windows" {
			for _, name := range names {
				if (!noVerify || name == "prepare-commit-msg" || strings.HasPrefix(name, "post-")) && h.exists(name) {
					_, err := windowsHookShell()
					return "", err
				}
			}
		}
		return "", nil
	}
	var warn string
	for _, name := range names {
		executable, err := executableHook(path, name)
		if err != nil {
			return "", err
		}
		if !executable {
			continue
		}
		if !hookLimited(ctx) && name != "post-checkout" && verb != "receive-pack" && strings.HasPrefix(name, "post-") {
			warn += "warning: native git skipped " + name + " hook\n"
			continue
		}
		if noVerify && name != "prepare-commit-msg" && !strings.HasPrefix(name, "post-") {
			continue
		}
		return "", refused(fmt.Sprintf("native git cannot run %s hook", name))
	}
	return warn, nil
}

func executableHook(path, name string) (bool, error) {
	info, err := os.Stat(filepath.Join(path, name))
	if os.IsNotExist(err) || errors.Is(err, syscall.ENOTDIR) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return info.Mode().IsRegular() && (runtime.GOOS == "windows" || info.Mode()&0111 != 0), nil
}

// Check configured and template hooks before creating the destination.
func refuseNewRepoWriteHooks(ctx context.Context, target, verb, template string, names ...string) error {
	if commandRun(ctx) == nil && !hookLimited(ctx) {
		return nil
	}
	cfgs, err := readConfigSources(target, "", verb)
	if err != nil {
		return err
	}
	var path string
	var ok bool
	for _, cfg := range cfgs {
		if value, found := rawLookup(cfg, "core", "", "hookspath"); found {
			path, ok = value, true
		}
	}
	if override, found := ConfigOverridesFromContext(ctx)["core.hookspath"]; found {
		path, ok = override, true
	}
	if !ok && template == "" {
		return nil
	}
	if !ok {
		path = template
	} else {
		if strings.HasPrefix(path, "~/") {
			home, err := os.UserHomeDir()
			if err != nil {
				return err
			}
			path = filepath.Join(home, path[2:])
		}
		if !filepath.IsAbs(path) {
			path = filepath.Join(target, path)
		}
	}
	for _, name := range names {
		executable, err := executableHook(path, name)
		if err != nil {
			return err
		}
		if executable {
			return refused(fmt.Sprintf("native git cannot run %s hook", name))
		}
	}
	return nil
}

// Keep unregistered worktrees out of recursive native worktree operations.
func guardNestedRepositories(root, verb string) error {
	return filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() || path == root {
			return nil
		}
		if strings.EqualFold(d.Name(), ".git") {
			return filepath.SkipDir
		}
		nested, err := treefs.NestedRepository(os.Lstat, path)
		if err != nil {
			return err
		}
		if !nested {
			return nil
		}
		return fmt.Errorf("native %s cannot traverse nested repository %s", verb, path)
	})
}

// Check both an indexed path and the parents through which it would be written.
func nestedWorktreePath(root, name string) bool {
	return nestedParent(root, name) != ""
}
func nestedParent(root, name string) string {
	current := ""
	for _, part := range strings.Split(filepath.ToSlash(name), "/") {
		if part == "" || part == "." {
			continue
		}
		current = filepath.Join(current, part)
		dir := filepath.Join(root, current)
		fi, e := os.Lstat(dir)
		if e != nil || !fi.IsDir() {
			break
		}
		nested, e := treefs.NestedRepository(os.Lstat, dir)
		if nested || e != nil {
			return filepath.ToSlash(current)
		}
	}
	return ""
}

// The checked-out tree itself may install a hook in a configured hooks directory.
func guardCheckoutTarget(run bool, repo *gogit.Repository, source, destination string, hash plumbing.Hash) error {
	if run || !limitedHookRun() {
		return nil
	}

	dir, ok, err := ConfigGet(source, "core.hookspath")
	if err != nil || !ok {
		return err
	}
	if strings.HasPrefix(dir, "~/") {
		home, e := os.UserHomeDir()
		if e != nil {
			return e
		}
		dir = filepath.Join(home, dir[2:])
	}
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(destination, dir)
	}
	name := filepath.Join(dir, "post-checkout")
	if info, e := os.Stat(name); e == nil && info.Mode().IsRegular() && (runtime.GOOS == "windows" || info.Mode()&0111 != 0) {
		return fmt.Errorf("native git cannot run post-checkout hook")
	}
	rel, e := filepath.Rel(destination, name)
	if e != nil || !filepath.IsLocal(rel) {
		return nil
	}
	c, e := repo.CommitObject(hash)
	if e != nil {
		return e
	}
	tree, e := c.Tree()
	if e != nil {
		return e
	}
	for rel != "." {
		entry, e := tree.FindEntry(filepath.ToSlash(rel))
		if e == nil && (entry.Mode == filemode.Symlink || ((entry.Mode == filemode.Executable || runtime.GOOS == "windows" && entry.Mode == filemode.Regular) && filepath.Base(rel) == "post-checkout")) {
			return fmt.Errorf("native git cannot run post-checkout hook in target tree")
		}
		if e != nil && !errors.Is(e, object.ErrEntryNotFound) && !errors.Is(e, object.ErrDirectoryNotFound) {
			return e
		}
		rel = filepath.Dir(rel)
	}
	return nil
}

type initTemplateEntry struct {
	name string
	mode os.FileMode
	data []byte
}

type initTemplatePlan []initTemplateEntry

// Validate the entire tree and read missing files before init writes anything.
// WalkDir visits parents first, so a destination link cannot redirect a subtree.
func (plan *initTemplatePlan) prepare(directory, admin string) error {
	if fi, err := os.Lstat(admin); err == nil && !fi.IsDir() {
		return refused("native init with a template requires a directory, not a gitfile or link")
	} else if err != nil && !os.IsNotExist(err) {
		return err
	}
	source, err := ResolvePath("", directory, false)
	if err != nil {
		return refused("cannot read init template")
	}
	if rel, err := filepath.Rel(source, admin); err == nil && filepath.IsLocal(rel) {
		return refused("init destination is inside its template")
	}
	return filepath.WalkDir(source, func(name string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if name == source {
			if !entry.IsDir() {
				return refused("invalid init template directory")
			}
			return nil
		}
		if !entry.IsDir() && !entry.Type().IsRegular() {
			return refused("unsupported init template entry")
		}
		if filepath.Dir(name) == source {
			switch entry.Name() {
			case "hooks", "info", "branches":
				if !entry.IsDir() {
					return refused("unsupported init template layout")
				}
			case "description":
				if entry.IsDir() {
					return refused("unsupported init template layout")
				}
			default:
				return refused("unsupported init template layout")
			}
		}
		rel, err := filepath.Rel(source, name)
		if err != nil {
			return err
		}
		if dst, err := os.Lstat(filepath.Join(admin, rel)); err == nil {
			if entry.IsDir() && !dst.IsDir() {
				return refused("init template destination is not a directory: " + rel)
			}
			return nil
		} else if !os.IsNotExist(err) {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		item := initTemplateEntry{name: rel, mode: info.Mode()}
		if !entry.IsDir() {
			item.data, err = os.ReadFile(name)
			if err != nil {
				return err
			}
		}
		*plan = append(*plan, item)
		return nil
	})
}

func (plan initTemplatePlan) install(admin string) error {
	root, err := os.OpenRoot(admin)
	if err != nil {
		return err
	}
	defer root.Close()
	for _, item := range plan {
		if item.mode.IsDir() {
			if err := root.Mkdir(item.name, 0777); err != nil {
				// PlainInit may have created this directory after preflight.
				if fi, e := root.Lstat(item.name); e != nil || !fi.IsDir() {
					return err
				}
			}
			continue
		}
		f, err := root.OpenFile(item.name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0666|item.mode.Perm())
		if err != nil {
			return err
		}
		_, writeErr := f.Write(item.data)
		if err := errors.Join(writeErr, f.Close()); err != nil {
			return err
		}
	}
	return nil
}

func templateDirectory(ctx context.Context, path, directory string) (string, error) {
	if directory == "" {
		if commandRun(ctx) == nil && !hookLimited(ctx) {
			return "", nil
		}
		var ok bool
		directory, ok = os.LookupEnv("GIT_TEMPLATE_DIR")
		if !ok {
			directory, ok = ConfigOverridesFromContext(ctx)["init.templatedir"]
		}
		if !ok {
			cfg, e := globalConfigForRepo(path)
			if e != nil {
				return "", e
			}
			directory, _ = rawLookup(cfg, "init", "", "templatedir")
		}
	}
	if directory == "" {
		return "", nil
	}
	if strings.HasPrefix(directory, "~/") {
		home, e := os.UserHomeDir()
		if e != nil {
			return "", e
		}
		directory = filepath.Join(home, directory[2:])
	}
	if h := commandRun(ctx); h != nil && !filepath.IsAbs(directory) {
		directory = filepath.Join(h.dir, directory)
	}
	return directory, nil
}

func templateHooksPath(ctx context.Context, path string) (string, error) {
	directory, err := templateDirectory(ctx, path, "")
	if err != nil {
		return "", err
	}
	return hooksInTemplate(directory)
}

func hooksInTemplate(directory string) (string, error) {
	if directory == "" {
		return "", nil
	}
	dir := filepath.Join(directory, "hooks")
	_, err := os.Stat(dir)
	if os.IsNotExist(err) {
		return "", nil
	}
	return dir, err
}
