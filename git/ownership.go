package git

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing/transport"
)

type ownershipError string

func (e ownershipError) Error() string {
	path := string(e)
	arg := path
	if strings.IndexFunc(path, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("/._-:", r))
	}) >= 0 {
		arg = "'" + strings.ReplaceAll(path, "'", "'\\''") + "'"
	}
	return fmt.Sprintf("detected dubious ownership in repository at '%s'\nTo add an exception for this directory, call:\n\n\tbashy git config --global --add safe.directory %s", path, arg)
}

func ownershipResult(err error) *ExecResult {
	var owner ownershipError
	if errors.As(err, &owner) {
		return &ExecResult{ExitCode: 128, Stderr: "fatal: " + owner.Error() + "\n"}
	}
	return nil
}

// Only protected scopes contribute. Replaying command parameters preserves
// multiple -c entries and empty resets that a last-value map would lose.
func trustedDirectory(ctx context.Context, root, cwd string) bool {
	var paths []string
	for _, scope := range []config.Scope{config.SystemScope, config.GlobalScope} {
		files, err := config.ReadPaths(scope)
		if err != nil {
			return false
		}
		paths = append(paths, files...)
	}
	cfg, err := configFromPaths(root, paths)
	if err != nil {
		return false
	}
	values := rawLookupAll(cfg, "safe", "", "directory")
	if v, ok := ConfigOverridesFromContext(ctx)["safe.directory"]; ok {
		values = append(values, v)
	}
	lookup := func(key string) (string, bool) {
		if key == "GIT_CONFIG_PARAMETERS" {
			if v, ok := ctx.Value(hookConfigKey{}).(string); ok {
				return v, true
			}
		}
		return os.LookupEnv(key)
	}
	if err := visitEnvironmentConfig(lookup, func(k, v string) {
		if k == "safe.directory" {
			values = append(values, v)
		}
	}); err != nil {
		return false
	}
	allowed := false
	for _, v := range values {
		switch v {
		case "":
			allowed = false
		case "*":
			allowed = true
		default:
			if v == "." {
				v = cwd
			}
			if strings.HasPrefix(v, "~/") {
				home, err := os.UserHomeDir()
				if err != nil {
					continue
				}
				v = home + v[1:]
			}
			if !filepath.IsAbs(v) {
				continue
			}
			base, children := strings.CutSuffix(filepath.ToSlash(v), "/*")
			if children {
				base += "/"
			}
			path, err := ResolvePath("", filepath.FromSlash(base), false)
			if err != nil {
				continue
			}
			rel, err := filepath.Rel(path, root)
			if err == nil && ((!children && rel == ".") || (children && rel != "." && filepath.IsLocal(rel))) {
				allowed = true
			}
		}
	}
	return allowed
}

// For a local transfer Git names the source by the administrative
// directory. For ordinary discovery the exception names the worktree.
func checkRepositoryOwner(ctx context.Context, dir string, source bool, extra ...string) error {
	cwd, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	root := cwd
	var admin string
	for {
		marker := filepath.Join(root, ".git")
		if info, err := os.Lstat(marker); err == nil {
			if info.IsDir() {
				admin = marker
			} else {
				extra = append(extra, marker)
				admin, _ = resolveGitDir(root)
			}
			break
		}
		if bareGitDir(root) {
			admin = root
			break
		}
		parent := filepath.Dir(root)
		if source || parent == root || discoveryCeiling(parent) {
			return nil
		}
		root = parent
	}
	extra = append(extra, root)
	if admin != "" {
		if admin != root {
			extra = append(extra, admin)
		}
		if data, e := os.ReadFile(filepath.Join(admin, "commondir")); e == nil {
			common := strings.TrimSpace(string(data))
			if !filepath.IsAbs(common) {
				common = filepath.Join(admin, common)
			}
			extra = append(extra, common)
		}
		if source {
			cwd = "" // A local endpoint is not the invoking directory.
			root = admin
		}
	}
	owned := !enabledStatusBool(strings.ToLower(os.Getenv("GIT_TEST_ASSUME_DIFFERENT_OWNER")))
	for _, name := range extra {
		if !owned {
			break
		}
		if name == "" {
			continue
		}
		owned = ownedByCaller(name)
		if owned {
			if fi, e := os.Lstat(name); e == nil && fi.Mode()&os.ModeSymlink != 0 {
				target, e := filepath.EvalSymlinks(name)
				owned = e == nil && ownedByCaller(target)
			}
		}
	}
	if owned {
		return nil
	}
	if real, e := filepath.EvalSymlinks(root); e == nil {
		root = real
	}
	if trustedDirectory(ctx, root, cwd) {
		return nil
	}
	return ownershipError(filepath.ToSlash(root))
}

func checkLocalSource(ctx context.Context, url string) error {
	ep, err := transport.NewEndpoint(url)
	if err != nil || ep.Protocol != "file" {
		return nil
	}
	return checkRepositoryOwner(ctx, localTransportEndpoint(ep).Path, true)
}

// Resolve a relative remote once, against the worktree. Check and fetch the
// same location even when the embedding program has a different cwd.
func checkedFetchURL(ctx context.Context, base, url string) (string, error) {
	if isRelativeLocalPath(url) {
		path, err := ResolveCreationPath(base, url, true)
		if err != nil {
			return "", err
		}
		url = path
	}
	return url, checkLocalSource(ctx, url)
}
