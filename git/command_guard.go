package git

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	raw "github.com/go-git/go-git/v5/plumbing/format/config"
)

func repositoryEnvironment(dir, verb string, args ...string) error {
	if verb == "commit" || verb == "merge" || verb == "reset" {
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
		if err := checkConfiguredWorktree(dir, verb); err != nil {
			return err
		}
	}

	for _, key := range []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_OBJECT_DIRECTORY", "GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_NAMESPACE"} {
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

func checkConfiguredWorktree(dir, verb string) error {
	root, common, err := mainGitDir(dir)
	if err != nil {
		return nil
	}
	file, err := os.Open(filepath.Join(common, "config"))
	if err == nil {
		cfg := raw.New()
		err = raw.NewDecoder(file).Decode(cfg)
		file.Close()
		if err != nil {
			return err
		}
		if cfg.HasSection("include") || cfg.HasSection("includeIf") {
			return fmt.Errorf("native %s cannot verify worktree settings in repository config includes", verb)
		}
		if ext := cfg.Section("extensions"); ext.HasOption("worktreeconfig") && !disabledStatusBool(strings.ToLower(ext.Option("worktreeconfig"))) {
			return fmt.Errorf("native %s cannot apply extensions.worktreeConfig", verb)
		}
		if core := cfg.Section("core"); core.HasOption("worktree") {
			path := core.Option("worktree")
			if !filepath.IsAbs(path) {
				path = filepath.Join(common, path)
			}
			if !sameGitPath(root, path) {
				return fmt.Errorf("native %s cannot apply core.worktree", verb)
			}
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	return nil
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

func commandHooks(ctx context.Context, dir, verb string, args []string) (string, error) {
	switch verb {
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
	for _, key := range []string{"GIT_CONFIG_COUNT", "GIT_CONFIG_PARAMETERS"} {
		if v := os.Getenv(key); v != "" && !(key == "GIT_CONFIG_COUNT" && v == "0") {
			return "", fmt.Errorf("native %s cannot apply %s", verb, key)
		}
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
	path := filepath.Join(common, "hooks")
	if v, ok := lookup("core.hookspath"); ok {
		path = v
		if strings.HasPrefix(path, "~/") {
			home, err := os.UserHomeDir()
			if err != nil {
				return "", err
			}
			path = filepath.Join(home, path[2:])
		}
		if !filepath.IsAbs(path) {
			base := root
			if verb == "receive-pack" {
				base = common
			}
			path = filepath.Join(base, path)
		}
	}
	var warn string
	for _, name := range names {
		info, err := os.Stat(filepath.Join(path, name))
		if os.IsNotExist(err) || errors.Is(err, syscall.ENOTDIR) {
			continue
		}
		if err != nil {
			return "", err
		}
		if !info.Mode().IsRegular() || info.Mode()&0111 == 0 {
			continue
		}
		if verb != "receive-pack" && strings.HasPrefix(name, "post-") {
			warn += "warning: native git skipped " + name + " hook\n"
			continue
		}
		if noVerify && name != "prepare-commit-msg" {
			continue
		}
		return "", fmt.Errorf("native git cannot run %s hook", name)
	}
	return warn, nil
}
