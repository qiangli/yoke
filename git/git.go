// Package git is a self-contained, pure-Go git client built on
// go-git/v5: the typical clone → edit → add → commit → push lifecycle,
// the read/inspect verbs (status, log, diff, branch, show, remote,
// fetch, merge-base, rev-list, ls-files, blame, grep), and the local
// write verbs (merge fast-forward, tag, reset, rm, config). It exists
// for hosts where installing and configuring a system git binary is
// painful (Windows boxes, containers, appliances) — no cgo, no
// shell-out, the same code path on every platform. Even local-path
// remotes go through go-git's in-process server transport (see
// transport.go), never git-upload-pack.
//
// Two API layers share one implementation:
//
//   - Typed functions (Clone, Pull, Merge, …) for CLIs that own their
//     flag parsing — outpost's "outpost git" cobra tree consumes these.
//   - Exec(ctx, dir, args) — an argv-style entry point covering the
//     common porcelain and plumbing subcommands, returning
//     ErrUnsupported for anything it does not implement so callers can
//     fall back (ycode's 3-tier git tool) or report a clear error.
//
// Pull integrates fast-forwards only (preserving local changes that
// don't conflict, like real git). Merge goes further: it fast-forwards
// when it can and otherwise performs a real 3-way merge (with a
// line-level diff3 for both-sides edits), returning a *ConflictError
// without mutating anything when paths can't be reconciled. Still out
// of scope: rebase beyond Exec's linear replay, stash, submodules,
// worktrees, reflog, bisect.
package git

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	"github.com/go-git/go-billy/v5/osfs"
	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/cache"
	"github.com/go-git/go-git/v5/plumbing/format/index"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/go-git/go-git/v5/plumbing/transport"
	githttp "github.com/go-git/go-git/v5/plumbing/transport/http"
	gitssh "github.com/go-git/go-git/v5/plumbing/transport/ssh"
	"github.com/go-git/go-git/v5/storage/filesystem"
)

// CLIName is the command name used in user-facing hint messages
// ("run \"<CLIName> config user.name ...\""). Embedders with their own
// command prefix (e.g. "outpost git", "yc git") may override it at
// init time.
var CLIName = "git"

// Result captures the outcome of a single git operation. Message is
// human-readable; library callers that need machine-readable status
// should branch on the per-operation return type (e.g. []LogEntry).
type Result struct {
	HookExitCode int    // Exit status of post-checkout after a successful clone.
	Warnings     string // Diagnostics to relay on stderr after success.
	Success      bool
	Message      string
}

// StatusEntry is one file's status in the working tree.
type StatusEntry struct {
	File   string
	Status string
	Staged bool
}

// AuthConfig is the set of credentials the user can supply. Empty
// fields mean "not provided"; BuildAuthMethod resolves the final
// auth method, including env-var fallbacks.
type AuthConfig struct {
	Username   string
	Password   string
	SSHKey     string
	SSHKeyPass string
}

// BuildAuthMethod resolves AuthConfig to a go-git transport.AuthMethod.
//
// Order of preference:
//  1. Explicit SSHKey path → public-key auth.
//  2. Explicit Username + Password → HTTP basic.
//  3. $GITHUB_TOKEN / $GIT_TOKEN env var → HTTP basic with
//     username="oauth2", password=<token>. This is GitHub's documented
//     token-over-HTTPS idiom and lets a Windows user set one env var
//     instead of wiring a credential helper.
//
// Returns (nil, nil) for the "no auth" case (public clones over HTTPS,
// or SSH against a host trusted via ~/.ssh/known_hosts + ssh-agent).
func BuildAuthMethod(auth AuthConfig) (transport.AuthMethod, error) {
	if auth.SSHKey != "" {
		return gitssh.NewPublicKeysFromFile("git", auth.SSHKey, auth.SSHKeyPass)
	}
	if auth.Username != "" && auth.Password != "" {
		return &githttp.BasicAuth{
			Username: auth.Username,
			Password: auth.Password,
		}, nil
	}
	if tok := firstNonEmptyEnv("GITHUB_TOKEN", "GIT_TOKEN"); tok != "" {
		return &githttp.BasicAuth{
			Username: "oauth2",
			Password: tok,
		}, nil
	}
	return nil, nil
}

func firstNonEmptyEnv(keys ...string) string {
	for _, k := range keys {
		if v := os.Getenv(k); v != "" {
			return v
		}
	}
	return ""
}

// CloneOptions configures a Clone call.
type CloneOptions struct {
	RunHooks     bool // Only for an explicit user command.
	URL          string
	Path         string
	Depth        int
	Branch       string // ref name to check out after clone (branch or tag); empty = remote HEAD
	SingleBranch bool   // when true with Branch, fetch only that ref
	NoCheckout   bool   // set HEAD, but write no index and no files
	Shared       bool   // borrow local source objects through objects/info/alternates
	Auth         AuthConfig
	Progress     io.Writer
}

// Clone clones URL into Path, defaulting to a directory named after the source.
func Clone(opts CloneOptions) (*Result, error) {
	// Store a local origin relative to the caller, before changing to the clone.
	if isRelativeLocalPath(opts.URL) {
		source, err := ResolvePath(".", opts.URL, false)
		if err != nil {
			return nil, err
		}
		opts.URL = source
	}
	ctx := context.Background()
	if opts.RunHooks {
		ctx = hookContext(ctx, ".", "clone")
	}
	res, err := cloneWithContext(ctx, ".", opts)
	if err != nil {
		return nil, err
	}
	res.HookExitCode, err = cloneHook(ctx, opts)
	if h := commandRun(ctx); h != nil {
		res.Warnings += h.output.String()
	}
	return res, err
}
func cloneWithContext(ctx context.Context, dir string, opts CloneOptions) (result *Result, returnErr error) {
	if strings.HasPrefix(opts.URL, "ext::") {
		return nil, refused("native clone cannot run the ext remote helper")
	}
	if err := checkLocalSource(ctx, opts.URL); err != nil {
		return nil, err
	}
	if opts.Path == "" {
		opts.Path = cloneDefaultPath(opts.URL)
	}
	resolvedClonePath, err := ResolveCreationPath("", opts.Path, true)
	if err != nil {
		return nil, err
	}
	opts.Path = resolvedClonePath
	if err := repositoryEnvironment(opts.Path, "clone"); err != nil {
		return nil, err
	}
	templateHook, err := templateHooksPath(ctx, opts.Path)
	if err != nil {
		return nil, err
	}

	names := []string{"reference-transaction"}
	if !opts.NoCheckout {
		names = append(names, "post-index-change")
	}
	if err := refuseNewRepoWriteHooks(ctx, opts.Path, "clone", templateHook, names...); err != nil {
		return nil, err
	}
	if hookLimited(ctx) && !opts.NoCheckout && templateHook != "" {
		if exists, err := executableHook(templateHook, "post-checkout"); err != nil {
			return nil, err
		} else if exists {
			return nil, fmt.Errorf("native clone cannot run template post-checkout hook")
		}
	}
	if templateHook != "" && commandRun(ctx) != nil {
		defer func() {
			if returnErr == nil {
				admin := filepath.Join(opts.Path, ".git")
				returnErr = installTemplateHooks(admin, templateHook)
			}
		}()
	}
	if entries, err := os.ReadDir(opts.Path); err == nil && len(entries) != 0 || err != nil && !os.IsNotExist(err) {
		return nil, fmt.Errorf("destination path '%s' already exists and is not an empty directory", opts.Path)
	}

	cloneOpts := &gogit.CloneOptions{BeforeCheckout: func(r *gogit.Repository, w *gogit.Worktree, h plumbing.Hash) error {
		return checkCloneTreeContext(ctx, r, w, h)
	},
		URL:        opts.URL,
		NoCheckout: opts.NoCheckout,
		Shared:     opts.Shared,
		Progress:   opts.Progress,
	}
	if opts.Depth > 0 {
		cloneOpts.Depth = opts.Depth
	}
	if opts.Branch != "" {
		// go-git resolves branch-or-tag from a ReferenceName; trying
		// branch first then tag matches `git clone --branch` semantics.
		cloneOpts.ReferenceName = plumbing.NewBranchReferenceName(opts.Branch)
		cloneOpts.SingleBranch = opts.SingleBranch
	}

	auth, err := BuildAuthMethod(opts.Auth)
	if err != nil {
		return nil, fmt.Errorf("build auth: %w", err)
	}
	cloneOpts.Auth = auth

	clone := func() (*gogit.Repository, error) {
		if opts.Shared {
			return cloneShared(opts.Path, cloneOpts)
		}
		return plainClone(opts.Path, cloneOpts)
	}
	r, err := clone()
	if a := challengeAuthIn(ctx, err, cloneOpts.Auth, outsideRepositories(), dir, opts.URL); a != nil {
		cloneOpts.Auth = a
		r, err = clone()
	}
	if opts.Branch == "" && errors.Is(err, plumbing.ErrObjectNotFound) {
		// HEAD is detached at a commit no branch or tag leads to.
		r, err = cloneDetached(opts.Path, cloneOpts)
	}
	if opts.Branch == "" && (errors.Is(err, transport.ErrEmptyRemoteRepository) || errors.Is(err, gogit.NoMatchingRefSpecError{})) {
		return cloneUnborn(opts, cloneOpts, errors.Is(err, transport.ErrEmptyRemoteRepository))
	}
	if err != nil {
		// If the branch lookup failed, retry as a tag — go-git won't
		// auto-fall-back like upstream git does.
		if opts.Branch != "" && errors.Is(err, plumbing.ErrReferenceNotFound) {
			cloneOpts.ReferenceName = plumbing.NewTagReferenceName(opts.Branch)
			if retry, err2 := clone(); err2 == nil {
				return cloneResultContext(ctx, retry, opts)
			}
		}
		return nil, fmt.Errorf("clone failed: %w", err)
	}

	return cloneResultContext(ctx, r, opts)
}

func checkCloneTree(repo *gogit.Repository, wt *gogit.Worktree, hash plumbing.Hash) error {
	return checkCloneTreeContext(context.Background(), repo, wt, hash)
}
func checkCloneTreeContext(ctx context.Context, repo *gogit.Repository, wt *gogit.Worktree, hash plumbing.Hash) error {
	if err := guardCheckoutTarget(commandRun(ctx) != nil, repo, wt.Filesystem.Root(), wt.Filesystem.Root(), hash); err != nil {
		return err
	}
	if _, err := commandHooks(ctx, wt.Filesystem.Root(), "checkout", nil); err != nil {
		return err
	}
	commit, err := repo.CommitObject(hash)
	if err != nil {
		return err
	}
	tree, err := commit.Tree()
	if err != nil {
		return err
	}
	_, err = safePaths(repo, wt.Filesystem.Root(), &object.Tree{}, tree, hash)
	return err
}

func recordCloneOriginHead(r *gogit.Repository) error {
	head, err := r.Head()
	if err != nil || !head.Name().IsBranch() {
		return nil
	}
	target := plumbing.NewRemoteReferenceName("origin", head.Name().Short())
	alias := plumbing.NewRemoteReferenceName("origin", "HEAD")
	if _, err := r.Reference(alias, false); !errors.Is(err, plumbing.ErrReferenceNotFound) {
		return err
	}
	remote, err := r.Reference(target, true)
	if err != nil || remote.Hash() != head.Hash() {
		return nil
	}
	return r.Storer.SetReference(plumbing.NewSymbolicReference(alias, target))
}

func cloneResult(r *gogit.Repository, opts CloneOptions) (*Result, error) {
	return cloneResultContext(context.Background(), r, opts)
}
func cloneResultContext(ctx context.Context, r *gogit.Repository, opts CloneOptions) (*Result, error) {
	path := opts.Path
	done := &Result{Success: true, Message: fmt.Sprintf("Cloned into '%s'", path)}
	// Only a default local checkout supplies a known branch here.
	// Bundles may have selected a fallback branch without advertising HEAD.
	if opts.Branch == "" && !opts.NoCheckout && filepath.IsAbs(opts.URL) {
		if info, err := os.Stat(opts.URL); err == nil && info.IsDir() {
			if err := recordCloneOriginHead(r); err != nil {
				return nil, err
			}
		}
	}
	if err := makeInfoDir(filepath.Join(path, ".git")); err != nil {
		return nil, err
	}
	if opts.NoCheckout {
		return done, configureCheckoutMode(r)
	}
	if err := convertCheckout(r, path, nil); err != nil {
		return nil, fmt.Errorf("checkout: %w", err)
	}
	if err := configureCheckoutMode(r); err != nil {
		return nil, err
	}
	warn, err := commandHooks(ctx, path, "checkout", nil)
	if err != nil {
		return nil, err
	}
	done.Warnings = warn
	return done, nil
}

// configureCheckoutMode follows Git for Windows. Native Windows filesystems
// cannot represent the executable bit, so keep it in the index alone.
// Preserve explicit settings in an existing checkout.
func configureCheckoutMode(r *gogit.Repository) error {
	if runtime.GOOS != "windows" {
		return nil
	}
	cfg, err := r.Config()
	if err != nil {
		return err
	}
	if cfg.Raw.Section("core").Option("filemode") != "" {
		return nil
	}
	dir := ""
	if wt, err := r.Worktree(); err == nil {
		dir = wt.Filesystem.Root()
	} else if st, ok := r.Storer.(*filesystem.Storage); ok {
		dir = st.Filesystem().Root()
	} else {
		return nil
	}
	path, err := localConfigPath(dir)
	if err != nil {
		return err
	}
	pending, err := prepareConfig(path, func(data []byte) ([]byte, error) {
		return editConfig(data, "core", "", "filemode", "false", false)
	})
	if errors.Is(err, ErrConfigLock) {
		return nil // somebody else is writing; the next command sets it
	}
	if err != nil {
		return err
	}
	defer pending.drop()
	return pending.commit()
}

// InitOptions configures an Init call.
type InitOptions struct {
	Path          string
	Quiet         bool
	Bare          bool
	InitialBranch string
	NoTemplate    bool
	TemplateDir   string
}

// Init creates an empty repository at Path (or cwd when Path is empty).
func Init(opts InitOptions) (*Result, error) {
	return initWithContext(hookContext(context.Background(), ".", "init"), opts)
}

func initWithContext(ctx context.Context, opts InitOptions) (*Result, error) {
	if opts.Path == "" {
		opts.Path = "."
	}
	resolvedInitPath, err := ResolveCreationPath("", opts.Path, true)
	if err != nil {
		return nil, fmt.Errorf("init failed: %w", err)
	}
	opts.Path = resolvedInitPath
	if _, e := os.Lstat(filepath.Join(opts.Path, ".git")); e == nil || bareGitDir(opts.Path) {
		if err := checkRepositoryOwner(ctx, opts.Path, false); err != nil {
			return nil, err
		}
	}
	if err := repositoryEnvironment(opts.Path, "init"); err != nil {
		return nil, err
	}
	admin := opts.Path
	if !opts.Bare {
		admin = filepath.Join(admin, ".git")
	}
	var directory string
	if !opts.NoTemplate {
		directory, err = templateDirectory(ctx, opts.Path, opts.TemplateDir)
		if err != nil {
			return nil, err
		}
	}
	var plan initTemplatePlan
	if directory != "" {
		if err := plan.prepare(directory, admin); err != nil {
			return nil, err
		}
	}
	template, err := hooksInTemplate(directory)
	if err != nil {
		return nil, err
	}
	if err := refuseNewRepoWriteHooks(ctx, opts.Path, "init", template, "reference-transaction"); err != nil {
		return nil, err
	}
	if opts.InitialBranch == "" {
		cfg, err := globalConfigForRepo(opts.Path)
		if err != nil {
			return nil, err
		}
		opts.InitialBranch = cfg.Init.DefaultBranch
	}
	if err := os.MkdirAll(opts.Path, 0o755); err != nil {
		return nil, fmt.Errorf("init failed: %w", err)
	}
	absPath, err := filepath.Abs(opts.Path)
	if err != nil {
		absPath = opts.Path
	}
	reinit := false
	var initErr error
	if opts.InitialBranch != "" {
		initOpts := &gogit.PlainInitOptions{
			Bare: opts.Bare,
			InitOptions: gogit.InitOptions{
				DefaultBranch: plumbing.NewBranchReferenceName(opts.InitialBranch),
			},
		}
		_, initErr = gogit.PlainInitWithOptions(opts.Path, initOpts)
	} else {
		_, initErr = gogit.PlainInit(opts.Path, opts.Bare)
	}
	if initErr != nil {
		if errors.Is(initErr, gogit.ErrRepositoryAlreadyExists) {
			reinit = true
		} else {
			return nil, fmt.Errorf("init failed: %w", initErr)
		}
	}
	dotGit := "/.git/"
	if opts.Bare {
		dotGit = "/"
	}
	// A linked worktree's .git is a file: its folder is there already.
	if _, explicit := os.LookupEnv("GIT_TEMPLATE_DIR"); directory != "" {
		if err := plan.install(admin); err != nil {
			return nil, fmt.Errorf("install init template: %w", err)
		}
	} else if info, err := os.Stat(admin); !opts.NoTemplate && !explicit && err == nil && info.IsDir() {
		if err := makeInfoDir(admin); err != nil {
			return nil, fmt.Errorf("init failed: %w", err)
		}
	}
	msg := ""
	if !opts.Quiet {
		verb := "Initialized empty"
		if reinit {
			verb = "Reinitialized existing"
		}
		msg = fmt.Sprintf("%s Git repository in %s%s", verb, filepath.ToSlash(absPath), dotGit)
	}
	return &Result{
		Success: true,
		Message: msg,
	}, nil
}

// AddOptions configures an Add call.
type AddOptions struct {
	RepoPath string
	Path     string
	All      bool
}

// Add stages Path (or everything when All is set).
func Add(opts AddOptions) (outcome *Result, returnErr error) {
	if opts.RepoPath == "" {
		opts.RepoPath = "."
	}
	r, err := openLinked(opts.RepoPath, false)
	if err != nil {
		return nil, fmt.Errorf("not a git repository: %w", err)
	}
	w, err := r.Worktree()
	if err != nil {
		return nil, fmt.Errorf("worktree: %w", err)
	}
	unlock, err := lockWriteIndex(r, w)
	if err != nil {
		return nil, err
	}
	defer func() { unlock(outcome != nil, &returnErr) }()
	args := []string{"--", opts.Path}
	if opts.All {
		args = []string{"-A"}
	}
	result, err := addToIndex(r, w, w.Filesystem.Root(), args)
	if err != nil {
		return nil, err
	}
	if result.ExitCode != 0 {
		return nil, errors.New(strings.TrimSpace(result.Stderr))
	}
	if opts.All {
		return &Result{Success: true, Warnings: result.Stderr, Message: "Added all changes"}, nil
	}
	return &Result{Success: true, Warnings: result.Stderr, Message: fmt.Sprintf("Added %s", opts.Path)}, nil
}

// CommitOptions configures a Commit call. AuthorName / AuthorEmail
// override the author alone, as `git commit --author` does. What they leave
// open comes from the environment and the configuration (see identities); a
// commit without an author is refused.
type CommitOptions struct {
	NoVerify, NoGPGSign bool
	RepoPath            string
	Message             string
	Amend               bool
	All                 bool
	AuthorName          string
	AuthorEmail         string
	// Config holds configuration for this call only, as `git -c KEY=VALUE`
	// gives it.
	Config map[string]string
	// AllowEmpty permits a commit whose tree matches its parent,
	// mirroring `git commit --allow-empty`.
	AllowEmpty bool
}

// Commit records a new commit (or amends HEAD when Amend is set).
func Commit(opts CommitOptions) (outcome *Result, returnErr error) {
	if opts.RepoPath == "" {
		opts.RepoPath = "."
	}
	r, err := openLinked(opts.RepoPath, false)
	if err != nil {
		return nil, fmt.Errorf("not a git repository: %w", err)
	}
	if err := rememberCommandTip(r); err != nil {
		return nil, err
	}
	w, err := r.Worktree()
	if err != nil {
		return nil, fmt.Errorf("worktree: %w", err)
	}
	unlock, err := lockWriteIndex(r, w)
	if err != nil {
		return nil, err
	}
	defer func() { unlock(outcome != nil, &returnErr) }()
	ctx := WithConfigOverrides(context.Background(), opts.Config)
	sign := "commit.gpgsign"
	if opts.NoGPGSign {
		sign = ""
	}
	warn, err := checkCommandConfig(ctx, opts.RepoPath, "commit", commitHooks, opts.NoVerify, sign)
	if err != nil {
		return nil, err
	}
	defer func() {
		if outcome != nil && returnErr == nil {
			outcome.Warnings += warn
		}
	}()
	author, committer, err := identities(ctx, r)
	if err != nil {
		return nil, fmt.Errorf("commit: %w", err)
	}
	commitOpts := &gogit.CommitOptions{All: opts.All, Amend: opts.Amend, AllowEmptyCommits: opts.AllowEmpty, Author: &author, Committer: &committer}

	if opts.All {
		if opts.Amend {
			if _, err := prepareMergeCommit(r, w.Filesystem.Root(), commitOpts, true, false); err != nil {
				return nil, err
			}
		}
		res, err := addToIndexConfigured(ctx, r, w, w.Filesystem.Root(), []string{"-u"})
		if err != nil {
			return nil, err
		}
		if res.ExitCode != 0 {
			return nil, errors.New(strings.TrimSpace(res.Stderr))
		}
		warn += res.Stderr
		commitOpts.All = false
	}
	mergeDone, err := prepareMergeCommit(r, w.Filesystem.Root(), commitOpts, opts.Amend, false)
	if err != nil {
		return nil, fmt.Errorf("commit: %w", err)
	}
	if opts.Amend {
		if err := prepareAmend(r, commitOpts); err != nil {
			return nil, err
		}
		if opts.Message == "" {
			headRef, err := r.Head()
			if err != nil {
				return nil, fmt.Errorf("HEAD: %w", err)
			}
			headCommit, err := r.CommitObject(headRef.Hash())
			if err != nil {
				return nil, fmt.Errorf("HEAD commit: %w", err)
			}
			opts.Message = headCommit.Message
		}
	} else if opts.Message == "" {
		return nil, errors.New("commit message required")
	}
	*commitOpts.Author = orElse(object.Signature{Name: opts.AuthorName, Email: opts.AuthorEmail, When: commitOpts.Author.When}, *commitOpts.Author)
	if commitOpts.Author.Name == "" || commitOpts.Author.Email == "" {
		return nil, fmt.Errorf("commit: %w", gogit.ErrMissingAuthor)
	}
	*commitOpts.Committer = orElse(*commitOpts.Committer, *commitOpts.Author)
	commit, err := w.Commit(opts.Message, commitOpts)
	if err != nil {
		return nil, fmt.Errorf("commit: %w", err)
	}

	mergeDone()
	short := commit.String()
	if len(short) > 7 {
		short = short[:7]
	}
	suffix := ""
	if opts.Amend {
		suffix = " (amended)"
	}
	return &Result{
		Success: true,
		Message: fmt.Sprintf("[%s] %s%s", short, strings.SplitN(opts.Message, "\n", 2)[0], suffix),
	}, nil
}

// Status returns the working-tree state of repoPath. When the tree is
// clean, entries is nil and Result.Message says so; otherwise entries
// has one row per changed file. Callers use entries == nil as the
// clean signal.
func Status(repoPath string) (*Result, []StatusEntry, error) {
	if err := repositoryEnvironment(repoPath, "status"); err != nil {
		return nil, nil, err
	}
	if repoPath == "" {
		repoPath = "."
	}
	r, err := openRepo(repoPath)
	if err != nil {
		return nil, nil, fmt.Errorf("not a git repository: %w", err)
	}
	w, err := r.Worktree()
	if err != nil {
		return nil, nil, fmt.Errorf("worktree: %w", err)
	}
	entries, err := statusEntries(r, w)
	if err != nil {
		return nil, nil, fmt.Errorf("status: %w", err)
	}
	if len(entries) == 0 {
		return &Result{Success: true, Message: "nothing to commit, working tree clean"}, nil, nil
	}
	return &Result{Success: true}, entries, nil
}

// statusEntries computes StatusEntry rows for an open repository and worktree.
// It prefers loadPorcelainState (authoritative index-vs-HEAD comparison,
// staged deletes still on disk, dirty submodule content) and falls back to
// worktreeStatus supplemented by an authoritative stage-0 index-vs-HEAD check
// when porcelainState declines (merge conflicts, staged renames, skip-worktree,
// intent-to-add).
func statusEntries(r *gogit.Repository, w *gogit.Worktree) ([]StatusEntry, error) {
	if ps, perr := loadPorcelainState(r, w); perr == nil && ps.unsupported == "" {
		var entries []StatusEntry
		for _, file := range ps.sortedTracked() {
			xy := ps.tracked[file]
			if xy[0] != ' ' {
				entries = append(entries, StatusEntry{File: file, Status: StatusCode(gogit.StatusCode(xy[0])), Staged: true})
			}
			if y := xy[1]; y != ' ' {
				if y == 'm' || y == '?' {
					y = 'M' // submodule content
				}
				entries = append(entries, StatusEntry{File: file, Status: StatusCode(gogit.StatusCode(y)), Staged: false})
			}
		}
		for _, file := range ps.untracked {
			entries = append(entries, StatusEntry{File: file, Status: "??", Staged: false})
		}
		return entries, nil
	}
	status, err := worktreeStatus(w)
	if err != nil {
		return nil, err
	}
	// Some repositories updated by native Git carry an index cache-tree or
	// legacy 0100664 mode that go-git does not fully reconcile. Compare every
	// claimed staging change to the authoritative index and HEAD objects, and
	// supplement with any stage-0 index-vs-HEAD difference go-git skipped
	// (such as subtrees under skip-worktree entries).
	stagedClean := indexHeadMatches(r)
	var entries []StatusEntry
	seenStaged := map[string]bool{}
	for file, s := range status {
		// go-git marks untracked files in BOTH columns; without this
		// they'd surface as "staged" and render under "Changes to be
		// committed". Keep them as their own ?? bucket like real git.
		if s.Worktree == gogit.Untracked || s.Staging == gogit.Untracked {
			entries = append(entries, StatusEntry{File: file, Status: "??", Staged: false})
			continue
		}
		if s.Staging == gogit.Unmodified && s.Worktree != gogit.Unmodified {
			entries = append(entries, StatusEntry{File: file, Status: StatusCode(s.Worktree), Staged: false})
		}
		if s.Staging != gogit.Unmodified && !stagedClean[file] {
			entries = append(entries, StatusEntry{File: file, Status: StatusCode(s.Staging), Staged: true})
			seenStaged[file] = true
		}
	}
	if head, herr := headEntries(r); herr == nil {
		if idx, ierr := r.Storer.Index(); ierr == nil {
			unmerged := map[string]bool{}
			idxMap := make(map[string]*index.Entry, len(idx.Entries))
			for _, e := range idx.Entries {
				if e.Stage != 0 {
					unmerged[e.Name] = true
					continue
				}
				idxMap[e.Name] = e
			}
			var extra []string
			extraCode := map[string]byte{}
			for name, e := range idxMap {
				if unmerged[name] || seenStaged[name] {
					continue
				}
				he, inHead := head[name]
				if x := indexVsHeadLetter(he, inHead, e, true); x != ' ' {
					extra = append(extra, name)
					extraCode[name] = x
				}
			}
			for name, he := range head {
				if unmerged[name] || seenStaged[name] {
					continue
				}
				if _, inIdx := idxMap[name]; !inIdx {
					if x := indexVsHeadLetter(he, true, nil, false); x != ' ' {
						extra = append(extra, name)
						extraCode[name] = x
					}
				}
			}
			sort.Strings(extra)
			for _, name := range extra {
				entries = append(entries, StatusEntry{File: name, Status: StatusCode(gogit.StatusCode(extraCode[name])), Staged: true})
			}
		}
	}
	return entries, nil
}

// openStatusRepository gives go-git an unconfined filesystem for Git
// alternates. PlainOpen chroots the storage at .git; absolute alternate object
// paths outside that root (common for submodules and shared clones) then appear
// missing and Worktree.Status invents staged additions for otherwise-clean
// files. Git's alternates file is trusted repository metadata, so allowing the
// object reader to reach those declared paths matches native Git semantics.
func openStatusRepository(repoPath string) (*gogit.Repository, error) {
	r, err := openLinkedAt(repoPath, false)
	if err != nil {
		return nil, err
	}
	gitDir, err := resolveGitDir(repoPath)
	if err != nil {
		return r, nil
	}
	if _, err := os.Stat(filepath.Join(gitDir, "objects", "info", "alternates")); err != nil {
		return r, nil
	}
	absRepo, err := filepath.Abs(repoPath)
	if err != nil {
		return nil, err
	}
	altRoot, ok := alternatesRoot(gitDir)
	if !ok {
		return r, nil
	}
	dot := osfs.New(gitDir)
	store := filesystem.NewStorageWithOptions(dot, cache.NewObjectLRUDefault(), filesystem.Options{
		AlternatesFS: osfs.New(altRoot),
	})
	return gogit.Open(store, osfs.New(absRepo))
}

func resolveGitDir(repoPath string) (string, error) {
	absRepo, err := filepath.Abs(repoPath)
	if err != nil {
		return "", err
	}
	marker := filepath.Join(absRepo, ".git")
	info, err := os.Stat(marker)
	if err != nil {
		return "", err
	}
	if info.IsDir() {
		return marker, nil
	}
	data, err := os.ReadFile(marker)
	if err != nil {
		return "", err
	}
	line := strings.TrimSpace(string(data))
	if !strings.HasPrefix(line, "gitdir:") {
		return "", fmt.Errorf("invalid .git file")
	}
	dir := strings.TrimSpace(strings.TrimPrefix(line, "gitdir:"))
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(absRepo, dir)
	}
	return filepath.Clean(dir), nil
}

// indexHeadMatches returns paths whose staged representation already equals
// HEAD. It is deliberately object-based, so it remains pure Go and works on
// hosts where Bashy's embedded Git is the only Git implementation available.
func indexHeadMatches(r *gogit.Repository) map[string]bool {
	matches := make(map[string]bool)
	idx, err := r.Storer.Index()
	if err != nil {
		return matches
	}
	head, err := r.Head()
	if err != nil {
		return matches
	}
	commit, err := r.CommitObject(head.Hash())
	if err != nil {
		return matches
	}
	tree, err := commit.Tree()
	if err != nil {
		return matches
	}
	for _, entry := range idx.Entries {
		headEntry, err := tree.FindEntry(entry.Name)
		if err == nil && headEntry.Hash == entry.Hash && canonicalEntryMode(headEntry.Mode) == canonicalEntryMode(entry.Mode) {
			matches[entry.Name] = true
		}
	}
	return matches
}

// RevParseOptions configures a RevParse call.
type RevParseOptions struct {
	RepoPath string
	// Short, when > 0, abbreviates the SHA to that many leading hex
	// chars. 0 means full 40-char SHA.
	Short int
}

// RevParseResult is the output of resolving HEAD: the full SHA, a
// short (abbreviated) form (when Short > 0), and a Dirty flag computed
// from the worktree status. Build scripts use this to stamp the binary
// with the source commit + dirty state without shelling out to system
// git — the load-bearing case on Windows hosts that rebuild a project
// with only a Go toolchain installed.
type RevParseResult struct {
	Hash  string
	Short string
	Dirty bool
}

// RevParse resolves HEAD of the repo at opts.RepoPath (default ".")
// and reports whether the worktree is dirty (any staged or unstaged
// change relative to HEAD). When opts.Short > 0, Short is filled with
// the abbreviated SHA; otherwise Short is empty.
func RevParse(opts RevParseOptions) (*RevParseResult, error) {
	if opts.RepoPath == "" {
		opts.RepoPath = "."
	}
	if err := repositoryEnvironment(opts.RepoPath, "status"); err != nil {
		return nil, err
	}
	r, err := openRepo(opts.RepoPath)
	if err != nil {
		return nil, fmt.Errorf("not a git repository: %w", err)
	}
	ref, err := r.Head()
	if err != nil {
		return nil, fmt.Errorf("HEAD: %w", err)
	}
	w, err := r.Worktree()
	if err != nil {
		return nil, fmt.Errorf("worktree: %w", err)
	}
	entries, err := statusEntries(r, w)
	if err != nil {
		return nil, fmt.Errorf("status: %w", err)
	}
	full := ref.Hash().String()
	res := &RevParseResult{Hash: full, Dirty: len(entries) > 0}
	if opts.Short > 0 {
		res.Short = full[:min(opts.Short, len(full))]
	}
	return res, nil
}

// StatusCode renders a go-git StatusCode as the XY pair upstream git
// uses in `git status --short`.
func StatusCode(status gogit.StatusCode) string {
	switch status {
	case gogit.Untracked:
		return "??"
	case gogit.Modified:
		return " M"
	case gogit.Added:
		return "A "
	case gogit.Deleted:
		return " D"
	case gogit.Renamed:
		return "R "
	case gogit.Copied:
		return "C "
	case gogit.UpdatedButUnmerged:
		return "UU"
	case gogit.StatusCode('T'):
		return " T"
	default:
		return "  "
	}
}

// LogOptions configures a Log call.
type LogOptions struct {
	RepoPath string
	Number   int
}

// LogEntry is one row of `git log --oneline`.
type LogEntry struct {
	Hash    string
	Message string
}

// errLogDone is a sentinel used to break out of ForEach once Number
// rows have been collected. Callers ignore it.
var errLogDone = errors.New("git: log done")

// Log returns the first opts.Number commits walking back from HEAD.
func Log(opts LogOptions) (*Result, []LogEntry, error) {
	if opts.RepoPath == "" {
		opts.RepoPath = "."
	}
	if opts.Number <= 0 {
		opts.Number = 10
	}
	r, err := openLinked(opts.RepoPath, false)
	if err != nil {
		return nil, nil, fmt.Errorf("not a git repository: %w", err)
	}
	ref, err := r.Head()
	if err != nil {
		return nil, nil, fmt.Errorf("HEAD: %w", err)
	}
	iter, err := r.Log(&gogit.LogOptions{From: ref.Hash()})
	if err != nil {
		return nil, nil, fmt.Errorf("log: %w", err)
	}
	defer iter.Close()

	var entries []LogEntry
	count := 0
	walkErr := iter.ForEach(func(c *object.Commit) error {
		if count >= opts.Number {
			return errLogDone
		}
		entries = append(entries, LogEntry{
			Hash:    c.Hash.String()[:7],
			Message: strings.SplitN(c.Message, "\n", 2)[0],
		})
		count++
		return nil
	})
	// Shallow clones hit plumbing.ErrObjectNotFound at the depth
	// boundary when the walker tries to load a parent commit that
	// isn't local. Treat that as end-of-history rather than an
	// error; we've already collected everything reachable.
	if walkErr != nil &&
		!errors.Is(walkErr, errLogDone) &&
		!errors.Is(walkErr, plumbing.ErrObjectNotFound) {
		return nil, nil, fmt.Errorf("log walk: %w", walkErr)
	}
	return &Result{Success: true}, entries, nil
}

// PushOptions configures a Push call.
type PushOptions struct {
	// SetUpstream records the pushed branch after a successful or up-to-date push.
	SetUpstream bool
	// RunHooks grants hook execution for an explicit user command, subject to write limits.
	// Set it in bashy's internal/agentos/git.go command handler. Leave it false
	// for calls made as part of another operation.
	RunHooks bool
	NoVerify bool
	RepoPath string
	Remote   string
	Branch   string
	Force    bool
	Auth     AuthConfig
}

// NoUpstreamError identifies a branch for which simple push cannot infer a destination.
type NoUpstreamError struct {
	Branch, Remote string
}

func (e *NoUpstreamError) Error() string {
	return fmt.Sprintf("The current branch %s has no upstream branch.", e.Branch)
}

// Push pushes the current HEAD branch to opts.Remote/opts.Branch.
func Push(opts PushOptions) (*Result, error) {
	if err := repositoryEnvironment(opts.RepoPath, "repository access"); err != nil {
		return nil, err
	}
	if opts.RunHooks || limitedHookRun() {
		if err := refuseUnsupportedWriteHooks(context.Background(), opts.RepoPath, "push", nil); err != nil {
			return nil, err
		}
	}
	if opts.RepoPath == "" {
		opts.RepoPath = "."
	}
	r, err := openLinkedAt(opts.RepoPath, false)
	if err != nil {
		return nil, fmt.Errorf("not a git repository: %w", err)
	}
	ctx := context.Background()
	if opts.RunHooks {
		ctx = hookContext(ctx, opts.RepoPath, "push")
		if h := commandRun(ctx); h != nil {
			defer h.output.WriteTo(os.Stderr)
		}
	}
	if opts.Remote == "" {
		opts.Remote = defaultPushRemote(ctx, r, opts.RepoPath, opts.SetUpstream)
	}
	rawBranch := opts.Branch
	var spec config.RefSpec
	if rawBranch == "" {
		ref, err := r.Head()
		if err != nil {
			return nil, fmt.Errorf("HEAD: %w", err)
		}
		if !ref.Name().IsBranch() {
			return nil, refused("git push: HEAD is detached. Create a branch with bashy git switch -c <branch> before pushing")
		}
		spec, err = defaultPushSpec(ctx, r, opts.RepoPath, opts.Remote, ref.Name().Short(), opts.SetUpstream)
		if err != nil {
			return nil, err
		}
	} else {
		branchArg := rawBranch
		if rawBranch == "HEAD" {
			ref, err := r.Head()
			if err != nil {
				return nil, fmt.Errorf("HEAD: %w", err)
			}
			if !ref.Name().IsBranch() {
				return nil, refused("git push: HEAD is detached. Create a branch with bashy git switch -c <branch> before pushing")
			}
			branchArg = ref.Name().Short()
		}
		if _, err := checkCommandConfig(ctx, opts.RepoPath, "push", []string{"pre-push"}, opts.NoVerify, ""); err != nil {
			return nil, err
		}
		spec, err = branchPushSpec(r, branchArg)
		if err != nil {
			return nil, err
		}
	}
	if rawBranch == "" {
		if _, err := checkCommandConfig(ctx, opts.RepoPath, "push", []string{"pre-push"}, opts.NoVerify, ""); err != nil {
			return nil, err
		}
	}
	auth, err := BuildAuthMethod(opts.Auth)
	if err != nil {
		return nil, fmt.Errorf("build auth: %w", err)
	}
	pushOpts := &gogit.PushOptions{
		RemoteName: opts.Remote,
		RefSpecs:   []config.RefSpec{spec},
		Force:      opts.Force,
		Auth:       auth,
	}
	configurePushHook(ctx, r, pushOpts, rawBranch, opts.NoVerify)
	err = pushWithHelper(context.Background(), r, opts.RepoPath, pushOpts)
	upToDate := errors.Is(err, gogit.NoErrAlreadyUpToDate)
	if err != nil && !upToDate {
		return nil, fmt.Errorf("push: %w", err)
	}
	if opts.SetUpstream && !spec.IsWildcard() {
		src := plumbing.ReferenceName(spec.Src())
		dst := spec.Dst(src)
		if src.IsBranch() && dst.IsBranch() {
			if err := setBranchConfig(opts.RepoPath, src.Short(), [][2]string{{"remote", opts.Remote}, {"merge", dst.String()}}); err != nil {
				return nil, fmt.Errorf("push succeeded but could not set upstream: %w", err)
			}
		}
	}
	if upToDate {
		return &Result{Success: true, Message: "Everything up-to-date"}, nil
	}
	return &Result{Success: true, Message: fmt.Sprintf("Pushed to %s", opts.Remote)}, nil
}

// Keep the historical origin fallback for callers that did not request -u.
func pushFallbackRemote(repo *gogit.Repository, setUpstream bool) string {
	if setUpstream {
		if remotes, err := repo.Remotes(); err == nil && len(remotes) == 1 {
			return remotes[0].Config().Name
		}
	}
	return "origin"
}

func defaultPushRemote(ctx context.Context, repo *gogit.Repository, repoPath string, setUpstream bool) string {
	var branchName string
	if head, err := repo.Head(); err == nil && head.Name().IsBranch() {
		branchName = head.Name().Short()
	}
	if branchName != "" {
		if v, ok, _ := ConfigGetWithContext(ctx, repoPath, "branch."+branchName+".pushRemote"); ok && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	if v, ok, _ := ConfigGetWithContext(ctx, repoPath, "remote.pushDefault"); ok && strings.TrimSpace(v) != "" {
		return strings.TrimSpace(v)
	}
	if branchName != "" {
		if v, ok, _ := ConfigGetWithContext(ctx, repoPath, "branch."+branchName+".remote"); ok && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return pushFallbackRemote(repo, setUpstream)
}

func defaultPushSpec(ctx context.Context, repo *gogit.Repository, repoPath, remoteName, branchName string, setUpstream bool) (config.RefSpec, error) {
	if pushDefaultUnsupportedWithContext(ctx, repo, repoPath, remoteName) {
		return "", ErrUnsupported
	}
	mode, _, _ := ConfigGetWithContext(ctx, repoPath, "push.default")
	mode = strings.ToLower(strings.TrimSpace(mode))
	br, _, _ := ConfigGetWithContext(ctx, repoPath, "branch."+branchName+".remote")
	br = strings.TrimSpace(br)
	bm, _, _ := ConfigGetWithContext(ctx, repoPath, "branch."+branchName+".merge")
	bm = strings.TrimSpace(bm)
	sameUpstreamRemote := (br != "" && br == remoteName) || (br == "" && remoteName == pushFallbackRemote(repo, setUpstream))
	dst := "refs/heads/" + branchName
	switch mode {
	case "upstream", "tracking":
		if bm == "" || !sameUpstreamRemote {
			return "", ErrUnsupported
		}
		if !strings.HasPrefix(bm, "refs/") {
			bm = "refs/heads/" + bm
		}
		dst = bm
	case "", "simple":
		if setUpstream && sameUpstreamRemote && bm == "" {
			auto, _, err := ConfigGetWithContext(ctx, repoPath, "push.autoSetupRemote")
			if err != nil {
				return "", err
			}
			switch strings.ToLower(strings.TrimSpace(auto)) {
			case "true", "yes", "on", "1":
			default:
				return "", &NoUpstreamError{Branch: branchName, Remote: remoteName}
			}
		}
		if bm != "" && sameUpstreamRemote && strings.TrimPrefix(bm, "refs/heads/") != branchName {
			return "", ErrUnsupported
		}
	}
	return config.RefSpec("refs/heads/" + branchName + ":" + dst), nil
}

func pushDefaultUnsupportedWithContext(ctx context.Context, repo *gogit.Repository, repoPath, remoteName string) bool {
	if _, ok, _ := ConfigGetWithContext(ctx, repoPath, "remote."+remoteName+".push"); ok {
		return true
	}
	if cfg, err := repo.Config(); err == nil {
		for _, sub := range cfg.Raw.Section("remote").Subsections {
			if sub.Name == remoteName && len(sub.Options.GetAll("push")) > 0 {
				return true
			}
		}
	}
	v, _, _ := ConfigGetWithContext(ctx, repoPath, "push.default")
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "", "simple", "current", "upstream", "tracking":
		return false
	default:
		return true
	}
}

func branchPushSpec(repo *gogit.Repository, arg string) (config.RefSpec, error) {
	raw, force := strings.CutPrefix(arg, "+")
	src, dst, pair := strings.Cut(raw, ":")
	if pair && src == "" {
		return "", ErrUnsupported
	}
	sourceOperand := src
	if pair && strings.HasPrefix(src, "refs/") && strings.HasPrefix(dst, "refs/") && strings.Contains(src, "*") {
		spec := config.RefSpec(arg)
		return spec, spec.Validate()
	}
	if src == "HEAD" {
		head, err := repo.Head()
		if err != nil {
			return "", err
		}
		src = head.Name().String()
	} else if !strings.HasPrefix(src, "refs/") {
		var matched []string
		for _, prefix := range []string{"refs/heads/", "refs/tags/", "refs/remotes/"} {
			cand := prefix + src
			if _, err := repo.Reference(plumbing.ReferenceName(cand), true); err == nil {
				matched = append(matched, cand)
			}
		}
		if len(matched) > 1 {
			return "", fmt.Errorf("error: src refspec %s matches more than one", sourceOperand)
		}
		if len(matched) == 1 {
			src = matched[0]
		} else {
			src = "refs/heads/" + src
		}
	}
	if _, err := repo.Reference(plumbing.ReferenceName(src), true); err != nil {
		return "", fmt.Errorf("src refspec %s does not match any", sourceOperand)
	}
	if !pair {
		dst = src
	} else if !strings.HasPrefix(dst, "refs/") {
		var dstMatched []string
		for _, prefix := range []string{"refs/heads/", "refs/tags/"} {
			cand := prefix + dst
			if _, err := repo.Reference(plumbing.ReferenceName(cand), true); err == nil {
				dstMatched = append(dstMatched, cand)
			}
		}
		if len(dstMatched) > 1 {
			return "", fmt.Errorf("error: dst refspec %s matches more than one", dst)
		}
		if strings.HasPrefix(src, "refs/tags/") {
			dst = "refs/tags/" + dst
		} else {
			dst = "refs/heads/" + dst
		}
	}
	if err := plumbing.ReferenceName(dst).Validate(); err != nil {
		return "", fmt.Errorf("invalid destination %s: %w", dst, err)
	}
	if force {
		src = "+" + src
	}
	spec := config.RefSpec(src + ":" + dst)
	return spec, spec.Validate()
}

// PullOptions configures a Pull call.
type PullOptions struct {
	// RunHooks grants hook execution for an explicit user command, subject to write limits.
	// Set it in bashy's internal/agentos/git.go command handler. Leave it false
	// for calls made as part of another operation.
	RunHooks bool
	RepoPath string
	Remote   string
	Branch   string
	Auth     AuthConfig
}

// Pull fetches from the remote and fast-forwards the current branch,
// mirroring `git pull --ff-only` semantics with git's friendlier
// up-to-date behavior.
//
// Deliberately NOT a wrapper over go-git's Worktree.Pull, which gets
// three things wrong against real `git pull`: it integrates the
// remote's HEAD branch instead of the current branch's upstream when
// no branch is given, it reports "non-fast-forward update" when the
// local branch is merely ahead (real git says "Already up to date."),
// and it refuses any unstaged change even when the incoming commits
// don't touch the dirty files.
//
// Resolution order for what to integrate: explicit opts.Branch >
// branch.<name>.merge from config (set by clone) > current branch
// name on the remote. Diverged histories are an error — merging with
// conflict resolution is out of scope.
func Pull(opts PullOptions) (*Result, error) {
	if err := repositoryEnvironment(opts.RepoPath, "repository access"); err != nil {
		return nil, err
	}
	if opts.RunHooks || limitedHookRun() {
		if err := refuseUnsupportedWriteHooks(context.Background(), opts.RepoPath, "pull", nil); err != nil {
			return nil, err
		}
	}
	ctx := context.Background()
	if opts.RunHooks {
		ctx = hookContext(ctx, opts.RepoPath, "pull")
		if h := commandRun(ctx); h != nil {
			defer h.output.WriteTo(os.Stderr)
		}
	}
	res, e := pull(ctx, opts)
	if e == nil && strings.HasPrefix(res.Message, "Updating ") {
		action := strings.TrimSpace("pull " + opts.Remote + " " + opts.Branch)
		commandRun(ctx).run(ctx, "post-merge", nil, []string{"GIT_REFLOG_ACTION=" + action}, "0")
	}
	return res, e
}
func pull(ctx context.Context, opts PullOptions) (outcome *Result, returnErr error) {
	if opts.RepoPath == "" {
		opts.RepoPath = "."
	}
	r, err := openLinkedAt(opts.RepoPath, false)
	if err != nil {
		return nil, fmt.Errorf("not a git repository: %w", err)
	}
	if err := rememberCommandTip(r); err != nil {
		return nil, err
	}
	w, err := r.Worktree()
	if err != nil {
		return nil, fmt.Errorf("worktree: %w", err)
	}
	unlock, err := lockWriteIndex(r, w)
	if err != nil {
		return nil, err
	}
	defer func() { unlock(outcome != nil, &returnErr) }()
	headRef, err := r.Head()
	if err != nil {
		return nil, fmt.Errorf("pull: HEAD: %w", err)
	}
	if mergeInProgress(w.Filesystem.Root()) {
		return nil, fmt.Errorf("pull: %w", errMergeUnfinished)
	}
	if !headRef.Name().IsBranch() {
		return nil, errors.New("pull: not on a branch (detached HEAD)")
	}
	branchName := headRef.Name().Short()

	warn, err := checkCommandConfig(ctx, opts.RepoPath, "pull", []string{"post-merge"}, false, "")
	if err != nil {
		return nil, err
	}
	var branchCfg *config.Branch
	if cfg, err := r.Config(); err == nil {
		branchCfg = cfg.Branches[branchName]
	}
	remoteName := opts.Remote
	if remoteName == "" && branchCfg != nil && branchCfg.Remote != "" {
		remoteName = branchCfg.Remote
	}
	if remoteName == "" {
		remoteName = "origin"
	}
	target := opts.Branch
	if target == "" && opts.Remote == "" && branchCfg != nil && branchCfg.Merge != "" {
		target = branchCfg.Merge.Short()
	}
	if target == "" {
		target = branchName
	}

	auth, err := BuildAuthMethod(opts.Auth)
	if err != nil {
		return nil, fmt.Errorf("build auth: %w", err)
	}
	fo := &gogit.FetchOptions{RemoteName: remoteName, Auth: auth}
	if remote, e := r.Remote(remoteName); e == nil && len(remote.Config().URLs) > 0 {
		fo.RemoteURL, err = checkedFetchURL(ctx, w.Filesystem.Root(), remote.Config().URLs[0])
		if err != nil {
			return nil, err
		}
	}
	err = r.Fetch(fo)
	if a := challengeAuth(ctx, err, fo.Auth, opts.RepoPath, fo.RemoteURL); a != nil {
		fo.Auth = a
		err = r.Fetch(fo)
	}
	if err != nil && !errors.Is(err, gogit.NoErrAlreadyUpToDate) {
		return nil, fmt.Errorf("fetch %s: %w", remoteName, err)
	}

	remoteRef, err := r.Reference(plumbing.NewRemoteReferenceName(remoteName, target), true)
	if err != nil {
		return nil, fmt.Errorf("pull: no %s/%s after fetching — does branch %q exist on remote %q?", remoteName, target, target, remoteName)
	}

	headHash := headRef.Hash()
	targetHash := remoteRef.Hash()
	if headHash == targetHash {
		return &Result{Success: true, Message: "Already up to date."}, nil
	}
	if behind, err := isAncestor(r, targetHash, headHash); err != nil {
		return nil, err
	} else if behind {
		// Local branch is strictly ahead: nothing to integrate.
		msg := "Already up to date."
		if n, err := countRange(r, targetHash, headHash); err == nil && n > 0 {
			msg = fmt.Sprintf("Already up to date. Your branch is ahead of %s/%s by %d commit(s) — use \"%s push\" to publish them.", remoteName, target, n, CLIName)
		}
		return &Result{Success: true, Message: msg}, nil
	}
	ff, err := isAncestor(r, headHash, targetHash)
	if err != nil {
		return nil, err
	}
	if !ff {
		ahead, _ := countRange(r, targetHash, headHash)
		behind, _ := countRange(r, headHash, targetHash)
		return nil, fmt.Errorf("pull: %s and %s/%s have diverged (%d local and %d remote commits) — this pure-Go git cannot merge or rebase diverged histories; push or discard local commits, or reconcile with full git", branchName, remoteName, target, ahead, behind)
	}
	if err := ffUpdate(r, w, headRef.Name(), headHash, targetHash); err != nil {
		return nil, fmt.Errorf("pull: %w", err)
	}
	return &Result{
		Success:  true,
		Warnings: warn,
		Message:  fmt.Sprintf("Updating %s..%s\nFast-forward", shortHash(headHash), shortHash(targetHash)),
	}, nil
}

// FetchOptions configures a Fetch call.
type FetchOptions struct {
	Prune    *bool // nil uses remote.<name>.prune, then fetch.prune
	RepoPath string
	// Remote is either a configured remote name ("origin") or, when no
	// such remote exists, a URL or local filesystem path fetched
	// anonymously. The local-path form (with RefSpecs) is what weave's
	// `git fetch --no-tags <workspace> branch:branch` needs.
	Remote   string
	RefSpecs []string // e.g. "branch:branch"; bare branch names are expanded to refs/heads/
	Tags     bool     // fetch all tags in addition to the requested refs, without extending prune scope
	NoTags   bool
	// Append adds to .git/FETCH_HEAD instead of overwriting it
	// (git fetch --append; --all appends each remote after the first).
	Append bool
	Auth   AuthConfig
}

// Fetch fetches refs from opts.Remote without updating the working
// tree, and records every fetched ref in .git/FETCH_HEAD exactly as
// git-fetch(1) does — also when nothing new arrived. A refspec with no
// destination ("git fetch origin main") updates only FETCH_HEAD and the
// remote-tracking ref the remote's configured refspec maps it to; it
// never writes a local branch. When opts.Remote is not a configured remote it is treated as a
// URL/path and fetched through an anonymous remote, so a local workspace
// clone can be fetched by path with an explicit refspec.
var ErrFetchCheckedOut = errors.New("refusing to fetch into checked out branch")

func Fetch(opts FetchOptions) (*Result, error) {
	if err := repositoryEnvironment(opts.RepoPath, "repository access"); err != nil {
		return nil, err
	}
	if err := refuseUnsupportedWriteHooks(context.Background(), opts.RepoPath, "fetch", nil); err != nil {
		return nil, err
	}
	return fetch(context.Background(), opts, nil)
}

// Native command dispatch checks hooks with its command-line configuration
// before entering the fetch implementation.
func fetch(ctx context.Context, opts FetchOptions, afterAll *[]func() error) (*Result, error) {
	if opts.Tags && opts.NoTags {
		return nil, fmt.Errorf("--tags and --no-tags are incompatible")
	}
	if opts.RepoPath == "" {
		opts.RepoPath = "."
	}
	if opts.Remote == "" {
		opts.Remote = "origin"
	}
	r, err := openLinkedAt(opts.RepoPath, true)
	if err != nil {
		return nil, fmt.Errorf("not a git repository: %w", err)
	}
	auth, err := BuildAuthMethod(opts.Auth)
	if err != nil {
		return nil, fmt.Errorf("build auth: %w", err)
	}

	// A configured remote name fetches through it; anything else is
	// fetched anonymously by URL/path.
	var rem *gogit.Remote
	var cfgRemote *config.RemoteConfig
	remoteURL := opts.Remote
	if named, rerr := r.Remote(opts.Remote); rerr == nil {
		rem, cfgRemote = named, named.Config()
		if len(cfgRemote.URLs) > 0 {
			remoteURL = cfgRemote.URLs[0]
		}
	} else {
		rem = gogit.NewRemote(r.Storer, &config.RemoteConfig{Name: "anonymous", URLs: []string{opts.Remote}})
	}

	if urls := rem.Config().URLs; len(urls) > 0 {
		base := opts.RepoPath
		if wt, e := r.Worktree(); e == nil {
			base = wt.Filesystem.Root()
		}
		url, err := checkedFetchURL(ctx, base, urls[0])
		if err != nil {
			return nil, err
		}
		if url != urls[0] {
			cfg := *rem.Config()
			cfg.URLs = []string{url}
			rem = gogit.NewRemote(r.Storer, &cfg)
		}
	}
	// The advertisement is the ref map's source of truth: go-git's Fetch
	// reports nothing about what it matched (and nothing at all when the
	// fetch is a no-op), yet FETCH_HEAD must list every fetched ref.
	list := &gogit.ListOptions{Auth: auth, PeelingOption: gogit.AppendPeeled}
	adv, err := rem.List(list)
	if a := challengeAuth(ctx, err, auth, opts.RepoPath, remoteURL); a != nil {
		auth, list.Auth = a, a
		adv, err = rem.List(list)
	}
	if err != nil {
		return nil, fmt.Errorf("fetch: %w", err)
	}
	plan, err := planFetch(r, opts.Remote, cfgRemote, adv, opts.RefSpecs, opts.Tags)
	if err != nil {
		return nil, fmt.Errorf("fetch: %w", err)
	}

	var prune func() error
	enabled, err := fetchPruneEnabled(ctx, opts, cfgRemote != nil)
	if err != nil {
		return nil, err
	}
	if enabled {
		specs := plan.specs
		if len(opts.RefSpecs) == 0 && cfgRemote != nil {
			specs = cfgRemote.Fetch
		}
		prune, err = planPrune(r, opts.RepoPath, specs, adv)
		if err != nil {
			return nil, err
		}
	}

	if wt, e := r.Worktree(); e == nil {
		head, e := r.Reference(plumbing.HEAD, false)
		if e != nil {
			return nil, e
		}
		for _, spec := range plan.specs {
			for _, src := range adv {
				if !spec.Match(src.Name()) {
					continue
				}
				dest := spec.Dst(src.Name())
				if !dest.IsBranch() {
					continue
				}
				if dest == head.Target() {
					return nil, fmt.Errorf("%w %s", ErrFetchCheckedOut, dest)
				}
				if _, used := branchUsedByOtherWorktree(wt, dest); used {
					return nil, fmt.Errorf("%w %s", ErrFetchCheckedOut, dest)
				}
			}
		}
	}

	if storage, ok := r.Storer.(*filesystem.Storage); ok {
		base := storage.Filesystem().Root()
		if _, common, e := mainGitDir(opts.RepoPath); e == nil {
			base = common
		}
		storage.BeforeTipUpdate = func(ref *plumbing.Reference) error {
			if ref.Type() != plumbing.HashReference || strings.HasPrefix(ref.Name().String(), fetchTempNamespace) {
				return nil
			}
			var before plumbing.Hash
			reason := "storing head"
			if ref.Name().IsTag() {
				reason = "storing tag"
			}
			prior, e := r.Reference(ref.Name(), false)
			if e == nil {
				before = prior.Hash()
				if before == ref.Hash() {
					return nil
				}
				reason = "forced-update"
				if ff, _ := isAncestor(r, before, ref.Hash()); ff {
					reason = "fast-forward"
				}
			} else if !errors.Is(e, plumbing.ErrReferenceNotFound) {
				return e
			}
			action := "fetch " + strings.Join(append([]string{opts.Remote}, opts.RefSpecs...), " ") + ": " + reason
			publish, release, e := lockRefLog(context.Background(), r, base, ref.Name(), before, ref.Hash(), action)
			if e != nil {
				return e
			}
			defer release()
			return publish()
		}
		defer func() { storage.BeforeTipUpdate = nil }()
	}
	// Add the implicit mapping only after prune planning. An explicit
	// mapping in the original refspecs still participates in pruning.
	if opts.Tags {
		if plan.specs == nil && cfgRemote != nil {
			plan.specs = append(plan.specs, cfgRemote.Fetch...)
		}
		plan.specs = append(plan.specs, "refs/tags/*:refs/tags/*")
	}
	fo := &gogit.FetchOptions{Auth: auth, RefSpecs: plan.specs}
	if cfgRemote != nil {
		fo.RemoteName = opts.Remote
	}
	// Tags are followed here, not by go-git, which follows them only
	// for glob refspecs.
	fo.Tags = gogit.NoTags
	err = rem.FetchContext(bundleFetchContext(r.Storer), fo)
	if a := challengeAuth(ctx, err, fo.Auth, opts.RepoPath, remoteURL); a != nil {
		fo.Auth = a
		err = rem.FetchContext(bundleFetchContext(r.Storer), fo)
	}
	for _, tmp := range plan.temps {
		_ = r.Storer.RemoveReference(tmp)
	}
	upToDate := errors.Is(err, gogit.NoErrAlreadyUpToDate)
	// A rejected tag still contributes to FETCH_HEAD. Other updates stand.
	var rejected error
	if opts.Tags && errors.Is(err, gogit.ErrForceNeeded) {
		rejected = err
	} else if err != nil && !upToDate {
		return nil, fmt.Errorf("fetch: %w", err)
	}

	// Auto-followed tags are listed not-for-merge, after the ref map.
	refs := plan.refs
	if plan.autoTags && !opts.NoTags && !opts.Tags {
		followed, err := followTags(r, rem, fo, adv)
		if err != nil {
			return nil, fmt.Errorf("fetch: %w", err)
		}
		if len(followed) > 0 {
			upToDate = false
		}
		refs = append(refs, followed...)
	}

	if err := writeFetchHead(r, formatFetchHead(refs, remoteURL), opts.Append); err != nil {
		return nil, fmt.Errorf("fetch: %w", err)
	}
	if prune != nil {
		upToDate = false
		if afterAll != nil {
			*afterAll = append(*afterAll, prune)
		} else if err := prune(); err != nil {
			return nil, fmt.Errorf("prune: %w", err)
		}
	}
	if rejected != nil {
		return nil, fmt.Errorf("fetch: %w", rejected)
	}
	if upToDate {
		return &Result{Success: true, Message: "Already up to date."}, nil
	}
	return &Result{Success: true, Message: fmt.Sprintf("Fetched from %s", opts.Remote)}, nil
}

// normalizeFetchRefSpec expands a git-style refspec into the fully-
// qualified form go-git's config.RefSpec requires. A bare branch name
// on either side gains a refs/heads/ prefix; an existing refs/ prefix
// (or a leading "+" force marker) is preserved. "a:b" → "refs/heads/a:
// refs/heads/b"; "a" → "refs/heads/a:refs/heads/a".
func normalizeFetchRefSpec(rs string) string {
	force := strings.HasPrefix(rs, "+")
	body := strings.TrimPrefix(rs, "+")
	src, dst, hasColon := strings.Cut(body, ":")
	expand := func(ref string) string {
		if ref == "" || strings.HasPrefix(ref, "refs/") {
			return ref
		}
		return "refs/heads/" + ref
	}
	src = expand(src)
	if hasColon {
		dst = expand(dst)
	} else {
		dst = src
	}
	out := src + ":" + dst
	if force {
		out = "+" + out
	}
	return out
}

// BranchOptions configures a Branch call.
type BranchOptions struct {
	RepoPath string
	Name     string
	Delete   bool
	// Force distinguishes `branch -D` (Force) from `branch -d`: a plain
	// -d refuses to delete a branch not fully merged into HEAD.
	Force bool
}

// Branch lists branches when Name is empty, creates a new branch when
// Name is set, or deletes it when Delete is set.
func Branch(opts BranchOptions) (*Result, []string, error) {
	if opts.RepoPath == "" {
		opts.RepoPath = "."
	}
	r, err := openLinked(opts.RepoPath, false)
	if err != nil {
		return nil, nil, fmt.Errorf("not a git repository: %w", err)
	}
	if opts.Name == "" {
		iter, err := r.Branches()
		if err != nil {
			return nil, nil, fmt.Errorf("branches: %w", err)
		}
		defer iter.Close()
		ref, err := r.Head()
		current := ""
		if err == nil {
			current = ref.Name().Short()
		}
		var branches []string
		_ = iter.ForEach(func(ref *plumbing.Reference) error {
			prefix := "  "
			if ref.Name().Short() == current {
				prefix = "* "
			}
			branches = append(branches, prefix+ref.Name().Short())
			return nil
		})
		return &Result{Success: true}, branches, nil
	}
	if opts.Delete {
		branchRef := plumbing.NewBranchReferenceName(opts.Name)
		ref, err := r.Reference(branchRef, false)
		if err != nil {
			return nil, nil, fmt.Errorf("branch %q not found: %w", opts.Name, err)
		}
		if !opts.Force {
			// `git branch -d` refuses a branch not fully merged into HEAD,
			// and refuses to delete the currently checked-out branch.
			head, err := r.Head()
			if err != nil {
				return nil, nil, fmt.Errorf("HEAD: %w", err)
			}
			if head.Name() == branchRef {
				return nil, nil, fmt.Errorf("cannot delete branch %q checked out at HEAD", opts.Name)
			}
			merged, err := isAncestor(r, ref.Hash(), head.Hash())
			if err != nil {
				return nil, nil, err
			}
			if !merged {
				return nil, nil, fmt.Errorf("the branch %q is not fully merged — use force (-D) to delete", opts.Name)
			}
		}
		if err := r.Storer.RemoveReference(branchRef); err != nil {
			return nil, nil, fmt.Errorf("delete branch: %w", err)
		}
		// Best-effort: also drop any branch config (upstream tracking).
		_, _ = dropConfigSection(opts.RepoPath, "branch", opts.Name)
		return &Result{Success: true, Message: fmt.Sprintf("Deleted branch %s", opts.Name)}, nil, nil
	}
	headRef, err := r.Head()
	if err != nil {
		return nil, nil, fmt.Errorf("HEAD: %w", err)
	}
	newRef := plumbing.NewHashReference(plumbing.NewBranchReferenceName(opts.Name), headRef.Hash())
	if err := r.Storer.SetReference(newRef); err != nil {
		return nil, nil, fmt.Errorf("create branch: %w", err)
	}
	return &Result{Success: true, Message: fmt.Sprintf("Created branch %s", opts.Name)}, nil, nil
}

// CheckoutOptions configures a Checkout call.
type CheckoutOptions struct {
	RepoPath string
	Branch   string
	Create   bool // -b: create the branch (errors if it already exists)
	Force    bool // -B: create the branch, or reset it to HEAD if it exists
}

// Checkout switches the working tree to opts.Branch, optionally
// creating it first when Create is set, or creating-or-resetting it to
// HEAD when Force is set (the -B form). Local work is kept; a checkout that
// would overwrite some is refused and changes nothing.
func Checkout(opts CheckoutOptions) (outcome *Result, returnErr error) {
	if opts.RepoPath == "" {
		opts.RepoPath = "."
	}
	r, err := openLinked(opts.RepoPath, false)
	if err != nil {
		return nil, fmt.Errorf("not a git repository: %w", err)
	}
	w, err := r.Worktree()
	if err != nil {
		return nil, fmt.Errorf("worktree: %w", err)
	}
	unlock, err := lockWriteIndex(r, w)
	if err != nil {
		return nil, err
	}
	defer func() { unlock(outcome != nil, &returnErr) }()
	warn, err := commandHooks(context.Background(), opts.RepoPath, "checkout", nil)
	if err != nil {
		return nil, err
	}
	defer func() {
		if outcome != nil && returnErr == nil {
			outcome.Warnings += warn
		}
	}()
	var res *ExecResult
	message := fmt.Sprintf("Switched to branch '%s'", opts.Branch)
	switch {
	case opts.Force:
		message = fmt.Sprintf("Reset branch '%s'", opts.Branch)
		res, err = checkoutNewBranch(r, w, false, []string{"-B", opts.Branch}, false, true)
	case opts.Create:
		res, err = checkoutNewBranch(r, w, false, []string{"-b", opts.Branch}, false, true)
	default:
		res, err = checkoutExisting(r, w, false, opts.Branch, false, false)
		if err == nil && res.ExitCode == 0 && res.Stdout == "" {
			head, herr := r.Head()
			if herr != nil {
				return nil, fmt.Errorf("HEAD: %w", herr)
			}
			message = fmt.Sprintf("HEAD is now at %s (detached)", head.Hash().String()[:7])
		}
	}
	if err != nil {
		return nil, fmt.Errorf("checkout: %w", err)
	}
	if res.ExitCode != 0 {
		return nil, fmt.Errorf("checkout: %s", strings.TrimSpace(res.Stderr))
	}
	return &Result{Success: true, Message: message}, nil
}

// RemoteRemove removes the named remote (`git remote remove <name>`).
// weave uses this to strip `origin` from a workspace clone so an escaped
// agent can't follow it back to the user's real repo.
func RemoteRemove(repoPath, name string) (*Result, error) {
	if repoPath == "" {
		repoPath = "."
	}
	if err := repositoryEnvironment(repoPath, "remote", "remove", name); err != nil {
		return nil, err
	}
	r, err := openLinkedAt(repoPath, false)
	if errors.Is(err, config.ErrRefSpecMalformedSeparator) {
		r, err = openRemoval(repoPath)
	}
	if err != nil {
		return nil, fmt.Errorf("not a git repository: %w", err)
	}
	if err := refuseUnsupportedWriteHooks(context.Background(), repoPath, "remote", []string{"remove", name}); err != nil {
		return nil, err
	}
	if found, err := removeRemote(r, repoPath, name); err != nil {
		return nil, fmt.Errorf("remove remote %q: %w", name, err)
	} else if !found {
		return nil, fmt.Errorf("remove remote %q: not in this repository's own settings", name)
	}
	return &Result{Success: true, Message: fmt.Sprintf("Removed remote %s", name)}, nil
}

// RepoRoot returns the absolute worktree root that contains path — the
// `git rev-parse --show-toplevel` answer — discovered via go-git's
// dot-git detection, so it works from any subdirectory without a system
// git binary.
func RepoRoot(path string) (string, error) {
	if path == "" {
		path = "."
	}
	r, err := openLinked(path, true)
	if err != nil {
		return "", fmt.Errorf("not a git repository: %w", err)
	}
	w, err := r.Worktree()
	if err != nil {
		return "", fmt.Errorf("worktree: %w", err)
	}
	return w.Filesystem.Root(), nil
}

// RemoteEntry is one configured remote.
type RemoteEntry struct {
	Name string
	URLs []string
}

// Remotes lists the configured remotes for repoPath.
func Remotes(repoPath string) (*Result, []RemoteEntry, error) {
	if err := repositoryEnvironment(repoPath, "repository access"); err != nil {
		return nil, nil, err
	}
	return listRemotes(repoPath)
}

func listRemotes(repoPath string) (*Result, []RemoteEntry, error) {
	if repoPath == "" {
		repoPath = "."
	}
	r, err := openLinkedAt(repoPath, false)
	if err != nil {
		return nil, nil, fmt.Errorf("not a git repository: %w", err)
	}
	remotes, err := r.Remotes()
	if err != nil {
		return nil, nil, fmt.Errorf("list remotes: %w", err)
	}
	var entries []RemoteEntry
	for _, remote := range remotes {
		entries = append(entries, RemoteEntry{
			Name: remote.Config().Name,
			URLs: remote.Config().URLs,
		})
	}
	return &Result{Success: true}, entries, nil
}

// ShowOptions configures a Show call.
type ShowOptions struct {
	RepoPath string
	Commit   string
}

// ShowResult is the parsed view of one commit. Patch is the unified
// diff the commit introduced relative to its first parent (empty when
// the diff could not be rendered, e.g. shallow-clone boundary).
type ShowResult struct {
	Hash    string
	Author  string
	Email   string
	Date    string
	Message string
	Patch   string
}

// Show resolves opts.Commit (defaulting to HEAD) and returns its
// metadata.
func Show(opts ShowOptions) (*Result, *ShowResult, error) {
	if opts.RepoPath == "" {
		opts.RepoPath = "."
	}
	if opts.Commit == "" {
		opts.Commit = "HEAD"
	}
	r, err := openLinked(opts.RepoPath, false)
	if err != nil {
		return nil, nil, fmt.Errorf("not a git repository: %w", err)
	}
	var hash plumbing.Hash
	if opts.Commit == "HEAD" {
		ref, err := r.Head()
		if err != nil {
			return nil, nil, fmt.Errorf("HEAD: %w", err)
		}
		hash = ref.Hash()
	} else {
		// Resolve a possibly-short hash or a ref name via go-git's
		// revision resolver (handles "v1.2", "main", "abcdef1", etc.).
		resolved, err := r.ResolveRevision(plumbing.Revision(opts.Commit))
		if err != nil {
			return nil, nil, fmt.Errorf("resolve %q: %w", opts.Commit, err)
		}
		hash = *resolved
	}
	commit, err := r.CommitObject(hash)
	if err != nil {
		return nil, nil, fmt.Errorf("commit %s: %w", hash.String(), err)
	}
	// Patch rendering is best-effort: a shallow clone may not have the
	// parent commit locally, and metadata is still useful without it.
	patch, _ := commitPatch(commit)
	return &Result{Success: true}, &ShowResult{
		Hash:    commit.Hash.String(),
		Author:  commit.Author.Name,
		Email:   commit.Author.Email,
		Date:    commit.Author.When.Format("Mon Jan 2 15:04:05 2006 -0700"),
		Message: commit.Message,
		Patch:   patch,
	}, nil
}

// alternatesRoot is the filesystem root go-git resolves absolute
// alternates paths against: "/" on Unix; on Windows the volume the
// alternates live on ("C:\\"), since go-git makes each path relative to
// that root and "C:/..." is not relative to "\\". Alternates spread over
// several volumes cannot share one root (ok=false).
func alternatesRoot(gitDir string) (string, bool) {
	if runtime.GOOS != "windows" {
		return string(filepath.Separator), true
	}
	data, err := os.ReadFile(filepath.Join(gitDir, "objects", "info", "alternates"))
	if err != nil {
		return "", false
	}
	vol := ""
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") || !filepath.IsAbs(line) {
			continue
		}
		v := strings.ToUpper(filepath.VolumeName(line))
		if vol != "" && v != vol {
			return "", false
		}
		vol = v
	}
	if vol == "" {
		vol = strings.ToUpper(filepath.VolumeName(gitDir))
	}
	return vol + `\`, true
}
