package git

import (
	"bytes"
	"context"
	"errors"
	"fmt"

	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/format/index"
	"github.com/go-git/go-git/v5/storage"
)

// hookKey identifies one explicitly requested command.
type hookKey struct{}
type hookConfigKey struct{}
type commandHookRun struct {
	verb                         string
	root, dir, path, displayPath string
	started                      bool
	authorEnv                    []string
	output                       bytes.Buffer
}

func limitedHookRun() bool {
	v := strings.ToLower(strings.TrimSpace(os.Getenv(HostFallbackEnv)))
	return v == "refused" || strings.Contains(v, "refused in a run with limits")
}

type hookLimitKey struct{}

// WithHookLimit refuses repository hooks for a direct Git call under a guard.
// An @effects declaration alone does not set this marker.
func WithHookLimit(ctx context.Context) context.Context {
	return context.WithValue(ctx, hookLimitKey{}, true)
}

func hookLimited(ctx context.Context) bool {
	return limitedHookRun() || ctx.Value(hookLimitKey{}) != nil
}
func hookContext(ctx context.Context, dir, verb string) context.Context {
	if hookLimited(ctx) || ctx.Value(internalGitKey{}) != nil {
		return ctx
	}
	return context.WithValue(ctx, hookKey{}, &commandHookRun{dir: dir, verb: verb})
}
func commandRun(ctx context.Context) *commandHookRun {
	h, _ := ctx.Value(hookKey{}).(*commandHookRun)
	return h
}
func (h *commandHookRun) relative(path string) string {
	if h.root != "" && sameGitPath(filepath.Dir(filepath.Dir(path)), h.root) && filepath.Base(filepath.Dir(path)) == ".git" {
		return filepath.Join(".git", filepath.Base(path))
	}
	return path
}
func (h *commandHookRun) exists(name string) bool {
	if h == nil || h.path == "" {
		return false
	}
	_, err := os.Stat(filepath.Join(h.path, name))
	return !os.IsNotExist(err) && !errors.Is(err, syscall.ENOTDIR)
}
func (h *commandHookRun) run(ctx context.Context, name string, input io.Reader, env []string, args ...string) int {
	if !h.exists(name) {
		return 0
	}
	path := filepath.Join(h.path, name)
	info, err := os.Stat(path)
	if err != nil {
		fmt.Fprintln(&h.output, err)
		return 1
	}
	if !info.Mode().IsRegular() && !info.IsDir() {
		return 0
	}
	if runtime.GOOS != "windows" && info.Mode()&0111 == 0 {
		if v, ok, _ := ConfigGetWithContext(ctx, h.root, "advice.ignoredhook"); ok && disabledStatusBool(strings.ToLower(v)) {
			return 0
		}
		fmt.Fprintf(&h.output, "hint: The '%s' hook was ignored because it's not set as executable.\nhint: You can disable this warning with `git config set advice.ignoredHook false`.\n", filepath.Join(h.displayPath, name))
		return 0
	}
	path = filepath.Join(h.displayPath, name)
	if !strings.ContainsAny(path, "/\\") {
		path = "." + string(filepath.Separator) + path
	}
	cmd := exec.CommandContext(ctx, path, args...)
	if runtime.GOOS == "windows" {
		sh, e := windowsHookShell()
		if e != nil {
			fmt.Fprintln(&h.output, e)
			return 1
		}
		cmd = exec.CommandContext(ctx, sh, append([]string{path}, args...)...)
	}
	cmd.Dir = h.root
	cmd.Stdin = input
	cmd.Stdout = os.Stderr
	cmd.Stderr = os.Stderr
	cwd, _ := filepath.Abs(h.dir)
	if p, e := filepath.EvalSymlinks(cwd); e == nil {
		cwd = p
	}
	base := h.root
	if p, e := filepath.EvalSymlinks(base); e == nil {
		base = p
	}
	prefix, _ := filepath.Rel(base, cwd)
	if prefix == "." {
		prefix = ""
	} else {
		prefix = filepath.ToSlash(prefix) + "/"
	}

	cmd.Env = cmd.Environ()
	if h.verb != "clone" {
		cmd.Env = append(cmd.Env, "GIT_PREFIX="+prefix)
	}
	if admin, e := resolveGitDir(h.root); e == nil && (h.verb == "clone" || h.verb != "worktree" && !sameGitPath(filepath.Join(h.root, ".git"), admin)) {
		cmd.Env = append(cmd.Env, "GIT_DIR="+admin)
	}
	if params, ok := ctx.Value(hookConfigKey{}).(string); ok {
		cmd.Env = append(cmd.Env, "GIT_CONFIG_PARAMETERS="+params)
	}
	cmd.Env = append(cmd.Env, h.authorEnv...)
	cmd.Env = append(cmd.Env, env...)
	h.started = true
	err = cmd.Run()
	if errors.Is(err, syscall.ENOEXEC) && runtime.GOOS != "windows" {
		shell := exec.CommandContext(ctx, "/bin/sh", append([]string{path}, args...)...)
		shell.Dir, shell.Env, shell.Stdin, shell.Stdout, shell.Stderr = cmd.Dir, cmd.Env, cmd.Stdin, cmd.Stdout, cmd.Stderr
		err = shell.Run()
	}
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() > 0 {
			return exit.ExitCode()
		}
		fmt.Fprintln(&h.output, err)
		return 1
	}
	return 0
}

func (h *commandHookRun) message(ctx context.Context, admin, file, msg string, env []string, noVerify bool, check func() (*ExecResult, error), source ...string) (string, *ExecResult, error) {
	path := filepath.Join(admin, file)
	body := strings.TrimRight(msg, "\n")
	if file == "COMMIT_EDITMSG" {
		body += "\n"
	}
	if err := os.WriteFile(path, []byte(body), 0666); err != nil {
		return "", nil, err
	}
	if check != nil {
		if res, e := check(); res != nil || e != nil {
			return "", res, e
		}
	}
	arg := h.relative(path)
	if h.run(ctx, "prepare-commit-msg", nil, env, append([]string{arg}, source...)...) != 0 || !noVerify && h.run(ctx, "commit-msg", nil, env, arg) != 0 {
		return "", &ExecResult{ExitCode: 1}, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", nil, err
	}
	msg = cleanCommitMessage(string(data))
	if msg == "" {
		return "", &ExecResult{ExitCode: 1, Stderr: "Aborting commit due to empty commit message.\n"}, nil
	}
	return msg, nil, nil
}

// A partial or automatically staged commit gives hooks their own writable index.
// Hook processes can replace it atomically with git add while the real index is reserved.
func hookIndex(admin string, idx *index.Index, run func(string) (*ExecResult, error)) (*ExecResult, error) {
	f, err := os.CreateTemp(admin, "next-index-*.lock")
	if err != nil {
		return nil, err
	}
	defer os.Remove(f.Name())
	err = index.NewEncoder(f).Encode(idx)
	closeErr := f.Close()
	if err != nil {
		return nil, err
	}
	if closeErr != nil {
		return nil, closeErr
	}
	return run(f.Name())
}

func windowsHookShell() (string, error) {
	if sh, e := exec.LookPath("sh"); e == nil {
		return sh, nil
	}
	if git, e := exec.LookPath("git"); e == nil {
		dir := filepath.Dir(git)
		for _, sh := range []string{filepath.Join(dir, "sh.exe"), filepath.Join(dir, "..", "bin", "sh.exe"), filepath.Join(dir, "..", "usr", "bin", "sh.exe")} {
			if st, e := os.Stat(sh); e == nil && st.Mode().IsRegular() {
				return sh, nil
			}
		}
	}
	return "", errors.New("cannot run repository hook because sh is missing from PATH and the Git installation")
}

func readHookIndex(path string) (*index.Index, error) {
	idx := &index.Index{Version: 2}
	f, e := os.Open(path)
	if os.IsNotExist(e) {
		return idx, nil
	}
	if e != nil {
		return nil, e
	}
	defer f.Close()
	return idx, index.NewDecoder(f).Decode(idx)
}

// Status uses the initial index but observes HEAD and the working tree after
// pre-commit. A read-only view avoids disturbing any staging left by the hook.
type hookStatusStore struct {
	storage.Storer
	initial *index.Index
}

func (s hookStatusStore) Index() (*index.Index, error) { return s.initial, nil }

func checkHookCommitIndex(repo *gogit.Repository, wt *gogit.Worktree, dir string, idx *index.Index, amend, allowEmpty bool) (*ExecResult, error) {
	if allowEmpty {
		return nil, nil
	}
	var parent plumbing.Hash
	head, e := repo.Head()
	if e == nil {
		parent = head.Hash()
	} else if !errors.Is(e, plumbing.ErrReferenceNotFound) {
		return nil, e
	}
	if amend && !parent.IsZero() {
		c, e := repo.CommitObject(parent)
		if e != nil {
			return nil, e
		}
		parent = plumbing.ZeroHash
		if len(c.ParentHashes) > 0 {
			parent = c.ParentHashes[0]
		}
	}
	if parent.IsZero() {
		for _, entry := range idx.Entries {
			if !entry.IntentToAdd {
				return nil, nil
			}
		}
	} else {
		c, e := repo.CommitObject(parent)
		if e != nil {
			return nil, e
		}
		_, tree, e := previewIndexTree(repo, idx)
		if e != nil {
			return nil, e
		}
		if tree != c.TreeHash {
			return nil, nil
		}
	}
	view, e := gogit.Open(hookStatusStore{repo.Storer, idx}, wt.Filesystem)
	if e != nil {
		return nil, e
	}
	worktree, e := view.Worktree()
	if e != nil {
		return nil, e
	}
	return commitNoChanges(view, worktree, dir)
}

func installTemplateHooks(admin, sourceDir string) error {
	entries, err := os.ReadDir(sourceDir)
	if err != nil {
		return err
	}
	dir := filepath.Join(admin, "hooks")
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	for _, entry := range entries {
		if !entry.Type().IsRegular() && entry.Type()&os.ModeSymlink == 0 {
			continue
		}
		if err := installTemplateHook(filepath.Join(dir, entry.Name()), filepath.Join(sourceDir, entry.Name())); err != nil && !os.IsExist(err) {
			return err
		}
	}
	return nil
}
func installTemplateHook(destination, source string) error {
	info, err := os.Lstat(source)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		target, err := os.Readlink(source)
		if err != nil {
			return err
		}
		return os.Symlink(target, destination)
	}
	src, err := os.Open(source)
	if err != nil {
		return err
	}
	defer src.Close()
	dst, err := os.OpenFile(destination, os.O_CREATE|os.O_EXCL|os.O_WRONLY, info.Mode().Perm())
	if err != nil {
		return err
	}
	_, err = io.Copy(dst, src)
	closeErr := dst.Close()
	if err != nil {
		return err
	}
	return closeErr
}
