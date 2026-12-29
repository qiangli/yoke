package git

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/format/index"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/go-git/go-git/v5/storage/filesystem"
	"github.com/mattn/go-runewidth"
)

// This file implements `worktree add/remove/list` over real gitfile linked
// worktrees (the same layout host git uses), so checkouts created here are
// interoperable with host git and vice versa:
//
//	<wt>/.git                          -> "gitdir: <maindir>/worktrees/<name>\n"
//	<maindir>/worktrees/<name>/{HEAD,commondir,gitdir,index}
//
// commondir holds "../.." (the shared object store); gitdir holds the
// worktree .git file path; HEAD is "ref: ..." or a detached hash; index is
// a v2 index written with go-git's encoder so status reads clean. Branch
// double-checkout is refused without -f by scanning main + admin HEADs.

// mainGitDir resolves dir to its worktree root (dir or the nearest folder
// above it that holds .git, as git searches) and main .git dir, following
// a ".git" gitfile (linked worktree or submodule-style) through commondir.
// Returns (workRoot, mainGitDir).
func mainGitDir(dir string) (string, string, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", "", err
	}
	dotgit := filepath.Join(abs, ".git")
	fi, err := os.Stat(dotgit)
	for os.IsNotExist(err) && filepath.Dir(abs) != abs {
		if bareGitDir(abs) {
			return "", "", fmt.Errorf("%s has no worktree", abs)
		}
		abs = filepath.Dir(abs)
		if discoveryCeiling(abs) {
			return "", "", errDiscoveryCeiling
		}
		dotgit = filepath.Join(abs, ".git")
		fi, err = os.Stat(dotgit)
	}
	if err != nil {
		return "", "", err
	}
	if fi.IsDir() {
		return abs, dotgit, nil
	}
	raw, err := os.ReadFile(dotgit)
	if err != nil {
		return "", "", err
	}
	line := strings.TrimSpace(string(raw))
	if !strings.HasPrefix(line, "gitdir: ") {
		return "", "", fmt.Errorf("worktree: malformed .git file")
	}
	admin := strings.TrimPrefix(line, "gitdir: ")
	if !filepath.IsAbs(admin) {
		admin = filepath.Join(abs, admin)
	}
	commRaw, err := os.ReadFile(filepath.Join(admin, "commondir"))
	if os.IsNotExist(err) {
		return abs, admin, nil
	}
	if err != nil {
		return "", "", fmt.Errorf("worktree: cannot read commondir: %w", err)
	}
	comm := strings.TrimSpace(string(commRaw))
	if !filepath.IsAbs(comm) {
		comm = filepath.Join(admin, comm)
	}
	return abs, comm, nil
}

func nativeWorktree(ctx context.Context, dir string, args []string) (*ExecResult, error) {
	for key := range ConfigOverridesFromContext(ctx) {
		switch key {
		case "core.hookspath", "user.name", "user.email", "author.name", "author.email", "committer.name", "committer.email":
		default:
			return nil, ErrUnsupported
		}
	}
	if len(args) == 0 {
		return worktreeList(dir, false)
	}
	switch args[0] {
	case "add":
		return worktreeAddContext(ctx, dir, args[1:])
	case "remove":
		return worktreeRemove(dir, args[1:])
	case "prune":
		if len(args) != 1 {
			return nil, ErrUnsupported
		}
		_, common, err := mainGitDir(dir)
		if err != nil {
			return nil, err
		}
		names, err := worktreeAdmins(common)
		if err != nil {
			return nil, err
		}
		var stale []string
		for _, name := range names {
			admin := filepath.Join(common, "worktrees", name)
			if _, err := os.Lstat(filepath.Join(admin, "locked")); err == nil {
				continue
			} else if !os.IsNotExist(err) {
				return nil, err
			}
			data, err := os.ReadFile(filepath.Join(admin, "gitdir"))
			if err != nil {
				return nil, ErrUnsupported
			}
			gitfile := strings.TrimSpace(string(data))
			if gitfile == "" {
				return nil, ErrUnsupported
			}
			if !filepath.IsAbs(gitfile) {
				gitfile = filepath.Join(admin, gitfile)
			}
			if _, err := os.Lstat(gitfile); os.IsNotExist(err) {
				stale = append(stale, admin)
			} else if err != nil {
				return nil, err
			}
		}
		for _, admin := range stale {
			if err := os.RemoveAll(admin); err != nil {
				return nil, err
			}
		}
		return &ExecResult{}, nil
	case "list":
		porcelain := false
		for _, a := range args[1:] {
			if a == "--porcelain" {
				porcelain = true
			} else {
				return nil, ErrUnsupported
			}
		}
		return worktreeList(dir, porcelain)
	default:
		if strings.HasPrefix(args[0], "-") {
			return nil, ErrUnsupported
		}
		return nil, ErrUnsupported
	}
}

// worktreeAdmins lists linked-worktree admin dirs under mainGit, sorted.
func worktreeAdmins(mainGit string) ([]string, error) {
	entries, err := os.ReadDir(filepath.Join(mainGit, "worktrees"))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var out []string
	for _, e := range entries {
		if e.IsDir() {
			out = append(out, e.Name())
		}
	}
	sort.Strings(out)
	return out, nil
}

// resolveMainRef resolves refName against a main .git dir's loose refs
// (falling back to packed-refs), without opening a worktree.
func resolveMainRef(mainGit, refName string) (plumbing.Hash, error) {
	raw, err := os.ReadFile(filepath.Join(mainGit, filepath.FromSlash(refName)))
	if err == nil {
		if h := plumbing.NewHash(strings.TrimSpace(string(raw))); !h.IsZero() {
			return h, nil
		}
	}
	packed, err := os.ReadFile(filepath.Join(mainGit, "packed-refs"))
	if err != nil {
		return plumbing.ZeroHash, fmt.Errorf("worktree: cannot resolve %s", refName)
	}
	for _, line := range strings.Split(string(packed), "\n") {
		if strings.HasPrefix(line, "#") || strings.HasPrefix(line, "^") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) == 2 && fields[1] == refName {
			return plumbing.NewHash(fields[0]), nil
		}
	}
	return plumbing.ZeroHash, fmt.Errorf("worktree: cannot resolve %s", refName)
}

// mainHEAD reads the main repo's HEAD: ref name ("" when detached) + hash.
func mainHEAD(mainGit string) (string, plumbing.Hash, error) {
	raw, err := os.ReadFile(filepath.Join(mainGit, "HEAD"))
	if err != nil {
		return "", plumbing.ZeroHash, err
	}
	head := strings.TrimSpace(string(raw))
	if rest, ok := strings.CutPrefix(head, "ref: "); ok {
		h, err := resolveMainRef(mainGit, rest)
		if err != nil {
			return "", plumbing.ZeroHash, err
		}
		return rest, h, nil
	}
	return "", plumbing.NewHash(head), nil
}

// worktreeAdminHEAD returns the admin HEAD: ref name ("" when detached),
// hash, and the worktree path recorded in the admin gitdir file.
func worktreeAdminHEAD(mainGit, name string) (ref string, hash plumbing.Hash, wtPath string, err error) {
	admin := filepath.Join(mainGit, "worktrees", name)
	raw, err := os.ReadFile(filepath.Join(admin, "HEAD"))
	if err != nil {
		return "", plumbing.ZeroHash, "", err
	}
	head := strings.TrimSpace(string(raw))
	if rest, ok := strings.CutPrefix(head, "ref: "); ok {
		ref = rest
		h, herr := resolveMainRef(mainGit, rest)
		if herr != nil {
			return "", plumbing.ZeroHash, "", herr
		}
		hash = h
	} else {
		hash = plumbing.NewHash(head)
	}
	gd, err := os.ReadFile(filepath.Join(admin, "gitdir"))
	if err != nil {
		return "", plumbing.ZeroHash, "", err
	}
	gitfile := strings.TrimSpace(string(gd))
	if !filepath.IsAbs(gitfile) {
		gitfile = filepath.Join(admin, gitfile)
	}
	wtPath = filepath.Dir(gitfile)
	return ref, hash, wtPath, nil
}

func worktreeAdd(dir string, args []string) (*ExecResult, error) {
	return worktreeAddContext(context.Background(), dir, args)
}
func worktreeAddContext(ctx context.Context, dir string, args []string) (*ExecResult, error) {
	force, detach, quiet := false, false, false
	newBranch := ""
	var positionals []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch a {
		case "--":
			positionals = append(positionals, args[i+1:]...)
			i = len(args)
		case "-f", "--force":
			force = true
		case "-q", "--quiet":
			quiet = true
		case "-d", "--detach":
			detach = true
		case "-qd", "-dq":
			quiet, detach = true, true
		case "-b":
			if i+1 >= len(args) {
				return &ExecResult{Stderr: "error: -b requires a branch name\n", ExitCode: 129}, nil
			}
			i++
			newBranch = args[i]
			if newBranch == "" {
				return &ExecResult{Stderr: "fatal: empty branch name\n", ExitCode: 128}, nil
			}
		default:
			if strings.HasPrefix(a, "-") {
				return nil, ErrUnsupported
			}
			positionals = append(positionals, a)
		}
	}
	if detach && newBranch != "" {
		return &ExecResult{Stderr: "fatal: options '-b' and '--detach' cannot be used together\n", ExitCode: 128}, nil
	}
	if len(positionals) < 1 || len(positionals) > 2 {
		return nil, ErrUnsupported
	}
	wtPath := positionals[0]
	if !filepath.IsAbs(wtPath) {
		wtPath = filepath.Join(dir, wtPath)
	}
	wtPath, err := filepath.Abs(wtPath)
	if err != nil {
		return nil, err
	}
	name := filepath.Base(wtPath)
	wtPath = evalSymlinksPartial(wtPath)
	commitRev := "HEAD"
	if len(positionals) == 2 {
		commitRev = positionals[1]
	}

	repo, err := openRepo(dir)
	if err != nil {
		return nil, ErrUnsupported
	}
	root, mainGit, err := mainGitDir(dir)
	if err != nil {
		return nil, ErrUnsupported
	}

	// With no explicit commit, Git uses an existing basename branch or
	// creates it at HEAD. Explicit branches attach; other revisions detach.
	branch := ""
	var target *object.Commit
	if len(positionals) == 1 && !detach && newBranch == "" {
		if _, err := repo.Reference(plumbing.NewBranchReferenceName(name), true); err == nil {
			commitRev = name
		} else {
			if err := checkWorktreeTracking(repo, root, name, true); err != nil {
				return nil, err
			}
			newBranch = name
		}
	}
	if newBranch != "" {
		if err := checkWorktreeTracking(repo, root, commitRev, false); err != nil {
			return nil, err
		}
		ref := plumbing.NewBranchReferenceName(newBranch)
		if strings.HasPrefix(newBranch, "-") || ref.Validate() != nil || newBranch == "HEAD" {
			return &ExecResult{Stderr: fmt.Sprintf("fatal: '%s' is not a valid branch name\n", newBranch), ExitCode: 128}, nil
		}
		if _, err := repo.Reference(ref, false); err == nil {
			return &ExecResult{Stderr: fmt.Sprintf("fatal: a branch named '%s' already exists\n", newBranch), ExitCode: 128}, nil
		}
		branch = newBranch
	} else if !detach {
		ref := plumbing.NewBranchReferenceName(commitRev)
		if r, err := repo.Reference(ref, true); err == nil {
			if c, err := repo.CommitObject(r.Hash()); err == nil {
				branch, target = ref.Short(), c
			}
		}
	}
	if target == nil {
		c, rerr := writeCommitTarget(repo, commitRev)
		if rerr != nil {
			return &ExecResult{Stderr: fmt.Sprintf("fatal: invalid reference: %s\n", commitRev), ExitCode: 128}, nil
		}

		target = c
	}

	// Refuse a branch already checked out elsewhere without -f: the
	// main worktree's HEAD plus every linked worktree's admin HEAD.
	if branch != "" && !force {
		want := plumbing.NewBranchReferenceName(branch).String()
		if ref, _, merr := mainHEAD(mainGit); merr == nil && ref == want {
			workRoot := filepath.Dir(mainGit)
			return &ExecResult{Stderr: fmt.Sprintf("fatal: '%s' is already used by worktree at '%s'\n", commitRev, workRoot), ExitCode: 128}, nil
		}
		admins, _ := worktreeAdmins(mainGit)
		for _, name := range admins {
			ref, _, wp, aerr := worktreeAdminHEAD(mainGit, name)
			if aerr != nil {
				continue
			}
			if ref == want {
				return &ExecResult{Stderr: fmt.Sprintf("fatal: '%s' is already used by worktree at '%s'\n", commitRev, wp), ExitCode: 128}, nil
			}
		}
	}

	if e := guardCheckoutTarget(commandRun(ctx) != nil, repo, root, wtPath, target.Hash); e != nil {
		return nil, e
	}
	tree, err := target.Tree()
	if err != nil {
		return nil, ErrUnsupported
	}
	paths, err := safePaths(repo, wtPath, &object.Tree{}, tree, target.Hash)
	if res, ok := unsafePathResult(err); ok {
		return res, nil
	} else if err != nil {
		return nil, ErrUnsupported
	}

	symlinks, _, err := ConfigGet(root, "core.symlinks")
	if err != nil {
		return nil, err
	}
	if disabledStatusBool(strings.ToLower(symlinks)) {
		for _, p := range paths {
			if p.to.Mode == filemode.Symlink {
				return nil, ErrUnsupported
			}
		}
	}

	admins, err := worktreeAdmins(mainGit)
	if err != nil {
		return nil, ErrUnsupported
	}
	for _, name := range admins {
		raw, err := os.ReadFile(filepath.Join(mainGit, "worktrees", name, "gitdir"))
		if err != nil {
			return nil, ErrUnsupported
		}
		gitfile := strings.TrimSpace(string(raw))
		if !filepath.IsAbs(gitfile) {
			gitfile = filepath.Join(mainGit, "worktrees", name, gitfile)
		}
		if evalSymlinksPartial(filepath.Dir(gitfile)) == wtPath {
			return &ExecResult{Stderr: fmt.Sprintf("fatal: '%s' is already registered as a worktree\n", positionals[0]), ExitCode: 128}, nil
		}
	}
	result := &ExecResult{}
	if !quiet {
		abbr, err := newAbbreviator(repo)
		if err != nil {
			return nil, err
		}
		short := abbr.abbrev(target.Hash, 0)
		subject, _ := commitSubjectBody(target.Message)
		result.Stdout = fmt.Sprintf("HEAD is now at %s %s\n", short, subject)
		switch {
		case newBranch != "":
			result.Stderr = fmt.Sprintf("Preparing worktree (new branch '%s')\n", branch)
		case branch != "":
			result.Stderr = fmt.Sprintf("Preparing worktree (checking out '%s')\n", branch)
		default:
			result.Stderr = fmt.Sprintf("Preparing worktree (detached HEAD %s)\n", short)
		}
	}

	// The path must be absent or an empty directory.
	if fi, serr := os.Stat(wtPath); serr == nil {
		if !fi.IsDir() {
			return &ExecResult{Stderr: fmt.Sprintf("fatal: '%s' already exists\n", positionals[0]), ExitCode: 128}, nil
		}
		entries, rerr := os.ReadDir(wtPath)
		if rerr != nil || len(entries) > 0 {
			return &ExecResult{Stderr: fmt.Sprintf("fatal: '%s' already exists\n", positionals[0]), ExitCode: 128}, nil
		}
	} else if !os.IsNotExist(serr) {
		return nil, serr
	}

	adminParent := filepath.Join(mainGit, "worktrees")
	if err := os.MkdirAll(adminParent, 0o755); err != nil {
		return nil, err
	}
	admin, release, err := filesystem.TemporaryDirectory(mainGit, "worktree-add-")
	if err != nil {
		return nil, err
	}
	defer release()
	// Reserve this destination before populating it. Concurrent adds may
	// both have seen an empty directory.
	var published atomic.Bool
	var populate sync.Mutex
	interrupted := false
	started := 0
	markerPath := filepath.Join(wtPath, ".git")
	releaseMarker, err := filesystem.OwnTemporary(func() (func(), error) {
		if err := os.MkdirAll(filepath.Dir(wtPath), 0755); err != nil {
			return nil, err
		}
		mkdirErr := os.Mkdir(wtPath, 0755)
		created := mkdirErr == nil
		if !created && !os.IsExist(mkdirErr) {
			return nil, mkdirErr
		}
		f, err := os.OpenFile(markerPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0644)
		if err != nil {
			return nil, err
		}
		info, err := f.Stat()
		closeErr := f.Close()
		if err == nil {
			err = closeErr
		}
		if err != nil {
			os.Remove(markerPath)
			return nil, err
		}
		return func() {
			populate.Lock()
			defer populate.Unlock()
			interrupted = true
			if !published.Load() {
				if now, err := os.Lstat(markerPath); err == nil && os.SameFile(info, now) {
					// Remove only paths from our checkout plan. Rmdir leaves
					// directories containing unrelated files in place.
					for i := started - 1; i >= 0; i-- {
						full := filepath.Join(wtPath, paths[i].name)
						if symlinkedParent(wtPath, paths[i].name) != "" || nestedWorktreePath(wtPath, paths[i].name) {
							continue
						}
						os.Remove(full)
						for dir := filepath.Dir(full); dir != wtPath; dir = filepath.Dir(dir) {
							if os.Remove(dir) != nil {
								break
							}
						}
					}
					os.Remove(markerPath)
					if created {
						os.Remove(wtPath)
					}
				}
			}
		}, nil
	})
	if err != nil {
		return nil, err
	}
	defer releaseMarker()
	cleanup := func() {
		os.RemoveAll(admin)
	}

	// Populate the worktree from the target tree.
	idx := &index.Index{Version: 2}
	writeEntry := func(p checkoutPath) error {
		populate.Lock()
		defer populate.Unlock()
		if interrupted {
			return fmt.Errorf("worktree add interrupted")
		}
		started++
		if p.to.Mode == filemode.Submodule {
			// An empty folder and its entry, as in git: without the entry the
			// next commit removes the submodule.
			if err := os.MkdirAll(filepath.Join(wtPath, filepath.FromSlash(p.name)), 0o755); err != nil {
				return err
			}
			idx.Entries = append(idx.Entries, &index.Entry{Name: p.name, Hash: p.to.Hash, Mode: p.to.Mode})
			return nil
		}
		if _, err := writeBlobToWorktree(repo, wtPath, p.name, *p.to); err != nil {
			return err
		}
		idx.Entries = append(idx.Entries, &index.Entry{
			Name: p.name,
			Hash: p.to.Hash,
			Mode: p.to.Mode,
		})
		return nil
	}
	for _, p := range paths {
		if err := writeEntry(p); err != nil {
			cleanup()
			return nil, err
		}
	}
	idxFile, err := os.Create(filepath.Join(admin, "index"))
	if err != nil {
		cleanup()
		return nil, ErrUnsupported
	}
	if err := index.NewEncoder(idxFile).Encode(idx); err != nil {
		idxFile.Close()
		cleanup()
		return nil, ErrUnsupported
	}
	idxFile.Close()

	head := target.Hash.String() + "\n"
	if branch != "" {
		head = "ref: " + plumbing.NewBranchReferenceName(branch).String() + "\n"
	}
	for file, content := range map[string]string{
		"HEAD":      head,
		"commondir": "../..\n",
		"gitdir":    filepath.Join(wtPath, ".git") + "\n",
	} {
		if err := os.WriteFile(filepath.Join(admin, file), []byte(content), 0o644); err != nil {
			cleanup()
			return nil, ErrUnsupported
		}
	}
	for _, item := range []struct {
		old plumbing.Hash
		msg string
	}{{plumbing.ZeroHash, ""}, {target.Hash, "reset: moving to HEAD"}} {
		if e := appendLogEntry(repo, admin, plumbing.HEAD, item.old, target.Hash, item.msg); e != nil {
			cleanup()
			return nil, e
		}
	}
	if err := os.WriteFile(filepath.Join(admin, "locked"), []byte("initializing\n"), 0644); err != nil {
		cleanup()
		return nil, err
	}
	for n := 0; ; n++ {
		id := name
		if n > 0 {
			id = fmt.Sprintf("%s%d", name, n)
		}
		dest := filepath.Join(adminParent, id)
		if err := os.Rename(admin, dest); err != nil {
			if _, e := os.Lstat(dest); e == nil {
				continue
			}
			cleanup()
			return nil, err
		}
		admin = dest
		break
	}
	if err := os.WriteFile(filepath.Join(wtPath, ".git"), []byte("gitdir: "+admin+"\n"), 0o644); err != nil {
		cleanup()
		return nil, ErrUnsupported
	}
	linked, err := openLinkedAt(wtPath, false)
	if err == nil {
		err = convertCheckout(linked, wtPath, nil)
	}
	if err != nil {
		cleanup()
		return nil, err
	}
	if newBranch != "" {
		ref := plumbing.NewBranchReferenceName(newBranch)
		st, ok := repo.Storer.(*filesystem.Storage)
		if !ok {
			cleanup()
			return nil, ErrUnsupported
		}
		release, e := st.LockReference(ref, plumbing.ZeroHash)
		if e != nil {
			cleanup()
			return nil, e
		}
		defer release()
		st.BeforeTipUpdate = func(*plumbing.Reference) error {
			return appendLogEntry(repo, mainGit, ref, plumbing.ZeroHash, target.Hash, "branch: Created from "+commitRev)
		}
		defer func() { st.BeforeTipUpdate = nil }()
		if err := repo.Storer.SetReference(plumbing.NewHashReference(ref, target.Hash)); err != nil {
			cleanup()
			return nil, err
		}
	}
	if err := os.Remove(filepath.Join(admin, "locked")); err != nil {
		return nil, err
	}
	published.Store(true)
	if h := commandRun(ctx); h != nil {
		if _, e := checkCommandConfig(ctx, wtPath, "checkout", nil, false, ""); e != nil {
			return nil, e
		}
		h.dir = wtPath
		result.ExitCode = h.run(ctx, "post-checkout", nil, nil, plumbing.ZeroHash.String(), target.Hash.String(), "1")
	}
	return result, nil
}

// New worktree branches use the ordinary local branch defaults. Refuse
// configurations or start points that would require setting up tracking.
func checkWorktreeTracking(repo *gogit.Repository, dir, start string, guess bool) error {
	if guess {
		value, _, err := ConfigGet(dir, "worktree.guessRemote")
		if err != nil || enabledStatusBool(strings.ToLower(value)) {
			return ErrUnsupported
		}
		return nil
	}
	mode, _, err := ConfigGet(dir, "branch.autoSetupMerge")
	if err != nil {
		return err
	}
	switch strings.ToLower(mode) {
	case "", "true", "yes", "on", "1":
	case "false", "no", "off", "0":
		return nil
	default:
		return ErrUnsupported
	}
	refs, err := repo.References()
	if err != nil {
		return err
	}
	return refs.ForEach(func(ref *plumbing.Reference) error {
		if !ref.Name().IsRemote() {
			return nil
		}
		if start == ref.Name().String() || start == ref.Name().Short() {
			return fmt.Errorf("%w: worktree branch tracking", ErrUnsupported)
		}
		return nil
	})
}

func worktreeRemove(dir string, args []string) (*ExecResult, error) {
	force := false
	var positionals []string
	for _, a := range args {
		switch a {
		case "--force":
			force = true
		default:
			if strings.HasPrefix(a, "-") {
				return nil, ErrUnsupported
			}
			positionals = append(positionals, a)
		}
	}
	if len(positionals) != 1 {
		return nil, ErrUnsupported
	}
	wtPath := positionals[0]
	if !filepath.IsAbs(wtPath) {
		wtPath = filepath.Join(dir, wtPath)
	}

	// The path must be a registered linked worktree: its .git file must
	// point into a main repo's worktrees admin dir.
	dotgit, err := os.ReadFile(filepath.Join(wtPath, ".git"))
	if err != nil {
		return &ExecResult{Stderr: fmt.Sprintf("fatal: '%s' is not a working tree\n", positionals[0]), ExitCode: 128}, nil
	}
	line := strings.TrimSpace(string(dotgit))
	if !strings.HasPrefix(line, "gitdir: ") {
		return &ExecResult{Stderr: fmt.Sprintf("fatal: '%s' is a main working tree\n", positionals[0]), ExitCode: 128}, nil
	}
	admin := strings.TrimPrefix(line, "gitdir: ")
	if !filepath.IsAbs(admin) {
		admin = filepath.Join(wtPath, admin)
	}
	// A submodule and a worktree of another repository have such a file too.
	// Removing one of those would delete a whole repository.
	repo, err := openRepo(dir)
	if err != nil {
		return nil, ErrUnsupported
	}
	here, err := repo.Worktree()
	if err != nil {
		return nil, ErrUnsupported
	}
	_, mainGit, err := mainGitDir(here.Filesystem.Root())
	if err != nil {
		return nil, ErrUnsupported
	}
	ours, oursErr := os.Stat(filepath.Join(mainGit, "worktrees"))
	parent, parentErr := os.Stat(filepath.Dir(admin))
	_, headErr := os.Stat(filepath.Join(admin, "HEAD"))
	if oursErr != nil || parentErr != nil || headErr != nil || !os.SameFile(ours, parent) {
		return &ExecResult{Stderr: fmt.Sprintf("fatal: '%s' is not a working tree\n", positionals[0]), ExitCode: 128}, nil
	}
	if reason, err := os.ReadFile(filepath.Join(admin, "locked")); err == nil {
		msg := "fatal: cannot remove a locked working tree"
		if r := strings.TrimSpace(string(reason)); r != "" {
			msg += ", lock reason: " + r
		}
		return &ExecResult{Stderr: msg + "\nunlock it first: remove " + filepath.Join(admin, "locked") + "\n", ExitCode: 128}, nil
	} else if !os.IsNotExist(err) {
		return nil, ErrUnsupported
	}

	// Inspect existing checkouts before go-git status opens submodules.
	if err := guardNestedRepositories(wtPath, "worktree remove"); err != nil {
		return nil, err
	}
	if !force {
		wr, oerr := openRepo(wtPath)
		if oerr != nil {
			return nil, ErrUnsupported
		}
		w, werr := wr.Worktree()
		if werr != nil {
			return nil, ErrUnsupported
		}
		st, serr := worktreeStatus(w)
		if serr != nil {
			return nil, ErrUnsupported
		}
		if !st.IsClean() {
			return &ExecResult{Stderr: fmt.Sprintf("fatal: '%s' contains modified or untracked files, use --force to delete it\n", positionals[0]), ExitCode: 128}, nil
		}
	}
	if err := os.RemoveAll(wtPath); err != nil {
		return nil, ErrUnsupported
	}
	if err := os.RemoveAll(admin); err != nil {
		return nil, ErrUnsupported
	}
	return &ExecResult{Stdout: ""}, nil
}

// worktreeEntry is one row of `worktree list`.
type worktreeEntry struct {
	path   string
	hash   string
	branch string // short branch name, "" when detached/bare
	bare   bool
}

func collectWorktrees(dir string) ([]worktreeEntry, error) {
	if _, err := openRepo(dir); err != nil {
		return nil, err
	}
	workRoot, mainGit, err := mainGitDir(dir)
	if err != nil {
		return nil, err
	}
	var out []worktreeEntry
	if ref, hash, merr := mainHEAD(mainGit); merr == nil {
		if filepath.Base(mainGit) == ".git" {
			workRoot = filepath.Dir(mainGit)
		}
		e := worktreeEntry{path: evalSymlinksPartial(workRoot), hash: hash.String()}
		if ref != "" {
			e.branch = plumbing.ReferenceName(ref).Short()
		}
		out = append(out, e)
	}
	admins, _ := worktreeAdmins(mainGit)
	for _, name := range admins {
		ref, hash, wp, aerr := worktreeAdminHEAD(mainGit, name)
		if aerr != nil || hash == plumbing.ZeroHash {
			continue
		}
		e := worktreeEntry{path: wp, hash: hash.String()}
		if ref != "" {
			e.branch = plumbing.ReferenceName(ref).Short()
		}
		out = append(out, e)
	}
	return out, nil
}

func worktreeList(dir string, porcelain bool) (*ExecResult, error) {
	entries, err := collectWorktrees(dir)
	if err != nil {
		return nil, ErrUnsupported
	}
	width := 0
	for _, e := range entries {
		if n := runewidth.StringWidth(filepath.ToSlash(e.path)); n > width {
			width = n
		}
	}
	var b strings.Builder
	for _, e := range entries {
		e.path = filepath.ToSlash(e.path)
		if porcelain {
			b.WriteString("worktree " + e.path + "\n")
			b.WriteString("HEAD " + e.hash + "\n")
			if e.branch != "" {
				b.WriteString("branch refs/heads/" + e.branch + "\n")
			} else {
				b.WriteString("detached\n")
			}
			b.WriteString("\n")
		} else {
			b.WriteString(e.path + strings.Repeat(" ", width-runewidth.StringWidth(e.path)+2) + e.hash[:7])
			if e.branch != "" {
				b.WriteString(" [" + e.branch + "]")
			} else {
				b.WriteString(" (detached HEAD)")
			}
			b.WriteString("\n")
		}
	}
	return &ExecResult{Stdout: b.String()}, nil
}
