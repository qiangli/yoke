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
)

// Only the argv dispatchers grant permission to execute repository programs.
type hookKey struct{}
type commandHookRun struct {
	verb                         string
	root, dir, path, displayPath string
	output                       bytes.Buffer
}

func limitedHookRun() bool {
	v := strings.ToLower(strings.TrimSpace(os.Getenv(HostFallbackEnv)))
	return v == "refused" || strings.Contains(v, "refused in a run with limits")
}
func hookContext(ctx context.Context, dir, verb string) context.Context {
	if limitedHookRun() {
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
	if !info.Mode().IsRegular() {
		return 0
	}
	if runtime.GOOS != "windows" && info.Mode()&0111 == 0 {
		if v, ok, _ := ConfigGetWithContext(ctx, h.root, "advice.ignoredhook"); ok && disabledStatusBool(strings.ToLower(v)) {
			return 0
		}
		fmt.Fprintf(&h.output, "hint: The '%s' hook was ignored because it's not set as executable.\nhint: You can disable this warning with `git config set advice.ignoredHook false`.\n", filepath.Join(h.displayPath, name))
		return 0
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
	cmd.Stdout = &h.output
	cmd.Stderr = &h.output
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
	cmd.Env = append(cmd.Env, env...)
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
	res, err := run(f.Name())
	if res != nil || err != nil {
		return res, err
	}
	f, err = os.Open(f.Name())
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var changed index.Index
	if err = index.NewDecoder(f).Decode(&changed); err != nil {
		return nil, err
	}
	*idx = changed
	return nil, nil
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

// Git checks the tree after pre-commit has staged its changes and before
// invoking either message hook. The file can be a partial commit's index.
func checkHookCommitIndex(repo *gogit.Repository, wt *gogit.Worktree, dir, indexFile string, prior plumbing.Hash, amend, allowEmpty bool) (*ExecResult, error) {
	if allowEmpty {
		return nil, nil
	}
	idx := &index.Index{Version: 2}
	f, e := os.Open(indexFile)
	if e == nil {
		defer f.Close()
		if e = index.NewDecoder(f).Decode(idx); e != nil {
			return nil, e
		}
	} else if !os.IsNotExist(e) {
		return nil, e
	}
	parent := prior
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
		tree, e := writeIndexTree(repo, idx)
		if e != nil {
			return nil, e
		}
		if tree != c.TreeHash {
			return nil, nil
		}
	}
	return commitNoChanges(repo, wt, dir)
}

// Install the template's post-checkout program at its repository location so
// its relative paths and later checkouts have the same meaning.
func installTemplateHook(root, source string) error {
	dir := filepath.Join(root, ".git", "hooks")
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	destination := filepath.Join(dir, "post-checkout")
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
