package git

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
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
	"github.com/go-git/go-git/v5/plumbing/storer"
	"github.com/go-git/go-git/v5/storage/filesystem"
)

// openRepo opens the git repository at or above dir. A ".git" FILE
// (linked worktree or submodule-style gitdir pointer) opens with
// go-git's commondir support so objects/refs resolve from the shared
// store; without it every read in a linked worktree fails with
// "object not found". Plain directories are unaffected.
func openRepo(dir string) (*gogit.Repository, error) {
	r, err := openLinked(dir, true)
	if err != nil {
		return nil, err
	}
	return withAlternates(r), nil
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

func nativeRevParse(_ context.Context, dir string, args []string) (*ExecResult, error) {
	if len(args) == 0 {
		return nil, ErrUnsupported
	}

	// Identify supported flag shapes first. Unrecognized flags return ErrUnsupported
	// immediately so callers fall back to the host git binary.
	switch {
	case args[0] == "--show-toplevel" && len(args) == 1:
	case args[0] == "--show-prefix" && len(args) == 1:
	case args[0] == "--git-dir" && len(args) == 1:
	case args[0] == "--absolute-git-dir" && len(args) == 1:
	case args[0] == "--is-inside-work-tree" && len(args) == 1:
	case args[0] == "--is-inside-git-dir" && len(args) == 1:
	case args[0] == "--abbrev-ref" && len(args) == 2:
	case (args[0] == "--short" || strings.HasPrefix(args[0], "--short=")) && len(args) <= 2:
	case args[0] == "--verify" || (len(args) > 1 && (args[0] == "-q" || args[0] == "--quiet" || args[1] == "--verify")):
	case len(args) == 1 && !strings.HasPrefix(args[0], "-"):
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
	if s, ok := repo.Storer.(*filesystem.Storage); ok && s.Filesystem() != nil {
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

	case args[0] == "--git-dir":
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
			var n int
			if _, perr := fmt.Sscanf(nStr, "%d", &n); perr != nil || n <= 0 {
				return nil, ErrUnsupported
			}
			shortLen = n
		}
		if len(args) < 2 {
			return &ExecResult{Stderr: "fatal: Needed a single revision\n", ExitCode: 128}, nil
		}
		refName := args[1]
		var hash plumbing.Hash
		if refName == "HEAD" {
			head, herr := repo.Head()
			if herr != nil {
				return &ExecResult{Stderr: "fatal: Needed a single revision\n", ExitCode: 128}, nil
			}
			hash = head.Hash()
		} else {
			h, rerr := repo.ResolveRevision(plumbing.Revision(refName))
			if rerr != nil {
				return &ExecResult{Stderr: "fatal: Needed a single revision\n", ExitCode: 128}, nil
			}
			hash = *h
		}
		abbr, aerr := newAbbreviator(repo)
		if aerr != nil {
			return nil, ErrUnsupported
		}
		return &ExecResult{Stdout: abbr.abbrev(hash, shortLen) + "\n"}, nil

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
		var hash plumbing.Hash
		if refName == "HEAD" {
			head, herr := repo.Head()
			if herr != nil {
				if quiet {
					return &ExecResult{ExitCode: 1}, nil
				}
				return &ExecResult{Stderr: "fatal: Needed a single revision\n", ExitCode: 128}, nil
			}
			hash = head.Hash()
		} else {
			h, rerr := repo.ResolveRevision(plumbing.Revision(refName))
			if rerr != nil {
				if quiet {
					return &ExecResult{ExitCode: 1}, nil
				}
				return &ExecResult{Stderr: "fatal: Needed a single revision\n", ExitCode: 128}, nil
			}
			hash = *h
		}
		return &ExecResult{Stdout: hash.String() + "\n"}, nil

	case len(args) == 1 && !strings.HasPrefix(args[0], "-"):
		refName := args[0]
		var hash plumbing.Hash
		if refName == "HEAD" {
			head, herr := repo.Head()
			if herr != nil {
				return &ExecResult{
					Stdout:   refName + "\n", // host git echoes an unresolved argument
					Stderr:   fmt.Sprintf("fatal: ambiguous argument '%s': unknown revision or path not in the working tree.\n", refName),
					ExitCode: 128,
				}, nil
			}
			hash = head.Hash()
		} else if rev, p, ok := SplitRevPath(refName); ok {
			// REV:PATH names the object at PATH in REV (a submodule's pinned
			// commit, a blob, a tree). go-git's ResolveRevision ignores the
			// path and would answer for REV itself: never guess.
			rp, rerr := ResolveRevPath(repo, rev, p)
			if errors.Is(rerr, ErrRevPathForm) {
				return nil, ErrUnsupported
			}
			if rerr != nil {
				return &ExecResult{
					Stderr:   fmt.Sprintf("fatal: %v\n", rerr),
					ExitCode: 128,
				}, nil
			}
			hash = rp.Hash
		} else {
			h, rerr := repo.ResolveRevision(plumbing.Revision(refName))
			if rerr != nil {
				return &ExecResult{
					Stdout:   refName + "\n",
					Stderr:   fmt.Sprintf("fatal: ambiguous argument '%s': unknown revision or path not in the working tree.\n", refName),
					ExitCode: 128,
				}, nil
			}
			hash = *h
		}
		return &ExecResult{Stdout: hash.String() + "\n"}, nil

	default:
		return nil, ErrUnsupported
	}
}

// nativeStatus serves short and porcelain status, and long status for paths.
func nativeStatus(_ context.Context, dir string, args []string) (*ExecResult, error) {
	short, porcelain, branch, ignored := false, false, false, false
	untracked := "normal"
	var specs []string
flags:
	for i, a := range args {
		switch a {
		case "--":
			specs = append(specs, args[i+1:]...)
			break flags
		case "-sb", "-bs":
			short, branch = true, true
		case "-b", "--branch":
			branch = true
		case "--short", "-s":
			short = true
		case "--porcelain", "--porcelain=v1":
			short, porcelain = true, true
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
	if !short && len(specs) == 0 && untracked != "all" {
		return nil, ErrUnsupported
	}
	// --ignored is modelled for the file-by-file listing (-uall) of the
	// whole worktree; directory collapsing and pathspecs stay host git's.
	if ignored && (untracked != "all" || len(specs) > 0) {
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
	ps, err := loadPorcelainState(repo, wt)
	if err != nil || ps.unsupported != "" {
		return nil, ErrUnsupported
	}
	prefix := filepath.ToSlash(relToRepoRoot(wt.Filesystem.Root(), dir, "."))
	for i, spec := range specs {
		if spec == "" || strings.HasPrefix(spec, ":") {
			return nil, ErrUnsupported
		}
		name, ok, err := normalizePathspec(wt.Filesystem.Root(), prefix+"/", filepath.ToSlash(spec))
		if err != nil || !ok {
			return nil, ErrUnsupported
		}
		specs[i] = name
	}
	if len(specs) != 0 {
		for name := range ps.tracked {
			if !statusMatches(specs, name) {
				delete(ps.tracked, name)
			}
		}
		ps.untracked = slices.DeleteFunc(ps.untracked, func(p string) bool { return !statusMatches(specs, p) })
	}
	var others []string
	switch untracked {
	case "all":
		others = ps.untracked
	case "normal":
		others = ps.collapsedUntracked(specs...)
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
		return quotePath(p, short)
	}
	if !short {
		var igPaths []string
		if ignored {
			var igErr error
			igPaths, igErr = ignoredFiles(wt.Filesystem.Root(), ps)
			if igErr != nil {
				return nil, igErr
			}
		}
		return longPathStatus(repo, ps, others, display, untracked == "no", igPaths)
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
		fmt.Fprintf(&b, "## %s\n", label)
	}
	for _, p := range ps.sortedTracked() {
		xy := ps.tracked[p]
		if porcelain && (xy[1] == 'm' || xy[1] == '?') {
			xy[1] = 'M' // v1 has no submodule-content letters
		}
		b.WriteByte(xy[0])
		b.WriteByte(xy[1])
		b.WriteByte(' ')
		b.WriteString(display(p))
		b.WriteByte('\n')
	}
	for _, p := range others {
		b.WriteString("?? ")
		b.WriteString(display(p))
		b.WriteByte('\n')
	}
	if ignored {
		paths, err := ignoredFiles(wt.Filesystem.Root(), ps)
		if err != nil {
			return nil, err
		}
		for _, p := range paths {
			b.WriteString("!! ")
			b.WriteString(display(p))
			b.WriteByte('\n')
		}
	}
	return &ExecResult{Stdout: b.String()}, nil
}

func nativeLog(_ context.Context, dir string, args []string) (*ExecResult, error) {
	repo, err := openRepo(dir)
	if err != nil {
		return nil, ErrUnsupported
	}

	// Parse flags
	limit := 0
	oneline := false
	firstParent := false
	formatStr := ""
	customFormat, terminator, dateOverride := false, true, false
	var sinceTime, untilTime *time.Time
	var grepPats []string
	grepIgnoreCase, allMatch, invertGrep := false, false, false
	var excludeRevs []string
	var symLeft, symRight string
	hasSymDiff := false
	hasFrom := false
	logOpts := &gogit.LogOptions{
		Order: gogit.LogOrderCommitterTime,
	}

	for i := 0; i < len(args); i++ {
		switch {
		case args[i] == "--oneline":
			oneline = true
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
			fmt.Sscanf(args[i], "-%d", &limit)
		case strings.HasPrefix(args[i], "-n"):
			if args[i] == "-n" && i+1 < len(args) {
				i++
				fmt.Sscanf(args[i], "%d", &limit)
			} else {
				fmt.Sscanf(args[i][2:], "%d", &limit)
			}
		case strings.HasPrefix(args[i], "--format=") || strings.HasPrefix(args[i], "--pretty="):
			_, formatStr, _ = strings.Cut(args[i], "=")
			customFormat = true
			switch {
			case strings.HasPrefix(formatStr, "format:"):
				formatStr = strings.TrimPrefix(formatStr, "format:")
				terminator = false
			case strings.HasPrefix(formatStr, "tformat:"):
				formatStr = strings.TrimPrefix(formatStr, "tformat:")
				terminator = true
			case formatStr == "" || strings.Contains(formatStr, "%"):
				terminator = true
			default:
				return nil, ErrUnsupported
			}
		case args[i] == "--format" && i+1 < len(args):
			i++
			formatStr = args[i]
			customFormat, terminator = formatStr != "", true
		case strings.HasPrefix(args[i], "--since="):
			val := strings.TrimPrefix(args[i], "--since=")
			if t, err := parseGitDate(val); err == nil {
				sinceTime = &t
			} else {
				return nil, ErrUnsupported
			}
		case strings.HasPrefix(args[i], "--until="):
			val := strings.TrimPrefix(args[i], "--until=")
			if t, err := parseGitDate(val); err == nil {
				untilTime = &t
			} else {
				return nil, ErrUnsupported
			}
		case strings.HasPrefix(args[i], "--date="):
			dateOverride = true
		case strings.HasPrefix(args[i], "--author="):
			// Author filter — fall through to host git for now
			return nil, ErrUnsupported
		case args[i] == "--":
			// End of flags. If path follows, fall through to ErrUnsupported
			if i+1 < len(args) {
				return nil, ErrUnsupported
			}
		case !strings.HasPrefix(args[i], "-"):
			rev := args[i]
			switch {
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
				fromHash, herr := repo.ResolveRevision(plumbing.Revision(right))
				if herr != nil {
					return nil, ErrUnsupported
				}
				logOpts.From = *fromHash
				hasFrom = true
				excludeRevs = append(excludeRevs, left)
			default:
				if hasFrom {
					return nil, ErrUnsupported
				}
				fromHash, herr := repo.ResolveRevision(plumbing.Revision(rev))
				if herr != nil {
					return nil, ErrUnsupported
				}
				logOpts.From = *fromHash
				hasFrom = true
			}
		default:
			// Unsupported flags (e.g., path specs)
			return nil, ErrUnsupported
		}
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
		eh, herr := repo.ResolveRevision(plumbing.Revision(ex))
		if herr != nil {
			return nil, ErrUnsupported
		}
		anc, aerr := collectAncestors(*eh)
		if aerr != nil {
			return nil, ErrUnsupported
		}
		for h := range anc {
			excluded[h] = true
		}
	}
	if hasSymDiff {
		if firstParent || hasFrom || len(excludeRevs) > 0 {
			return nil, ErrUnsupported
		}
		lh, lerr := repo.ResolveRevision(plumbing.Revision(symLeft))
		rh, rerr := repo.ResolveRevision(plumbing.Revision(symRight))
		if lerr != nil || rerr != nil {
			return nil, ErrUnsupported
		}
		leftAnc, laerr := collectAncestors(*lh)
		rightAnc, raerr := collectAncestors(*rh)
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
		var abbrErr error
		for _, c := range commits {
			if sinceTime != nil && c.Committer.When.Before(*sinceTime) {
				continue
			}
			if untilTime != nil && c.Committer.When.After(*untilTime) {
				continue
			}
			if !matchGrep(c.Message) {
				continue
			}
			if limit > 0 && count >= limit {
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
				msg := strings.SplitN(c.Message, "\n", 2)[0]
				b.WriteString(hashStr + " " + msg + "\n")
			} else if customFormat {
				if abbr == nil && strings.Contains(formatStr, "%h") {
					if abbr, abbrErr = newAbbreviator(repo); abbrErr != nil {
						return nil, ErrUnsupported
					}
				}
				line, ok := formatCommitExact(formatStr, c, abbr)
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
				b.WriteString(mediumHeader(c))
			}
		}
		return &ExecResult{Stdout: b.String()}, nil
	}

	if customFormat && (oneline || dateOverride) {
		return nil, ErrUnsupported
	}
	if len(excludeRevs) > 0 && !hasFrom && !hasSymDiff {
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
	if firstParent {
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
	emit := func(c *object.Commit) error {
		if excluded[c.Hash] {
			return nil
		}
		if !matchGrep(c.Message) {
			return nil
		}
		if limit > 0 && count >= limit {
			return fmt.Errorf("stop")
		}
		count++
		if c.NumParents() > 1 && !oneline && !(firstParent && customFormat) {
			// Past a merge host git orders by commit date with its own
			// tie rules (and the default format adds a "Merge:" line);
			// go-git walks depth-first. Decline rather than reorder.
			return ErrUnsupported
		}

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
			b.WriteString(hashStr)
			b.WriteByte(' ')
			// First line of commit message
			msg := strings.SplitN(c.Message, "\n", 2)[0]
			b.WriteString(msg)
			b.WriteByte('\n')
		} else if customFormat {
			if abbr == nil && strings.Contains(formatStr, "%h") {
				if abbr, abbrErr = newAbbreviator(repo); abbrErr != nil {
					return ErrUnsupported
				}
			}
			line, ok := formatCommitExact(formatStr, c, abbr)
			if !ok {
				return ErrUnsupported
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
			b.WriteString(mediumHeader(c))
		}
		return nil
	}
	if firstParent {
		for c := tip; ; {
			if err = emit(c); err != nil || c.NumParents() == 0 {
				break
			}
			if c, err = c.Parent(0); err != nil {
				break
			}
		}
	} else {
		err = iter.ForEach(emit)
	}
	// "stop" error is our sentinel, not a real error.
	if err != nil && err.Error() != "stop" {
		return nil, ErrUnsupported
	}

	return &ExecResult{Stdout: b.String()}, nil
}

// formatCommit expands one --format placeholder the way host git renders it
// (git-log(1) PRETTY FORMATS). ok is false for a placeholder it does not
// render exactly: the relative/human dates (%ar %cr %ah %ch) depend on the
// wall clock and git's own rounding rules, so they stay with host git.
func formatCommit(placeholder string, c *object.Commit) (string, bool) {
	subject, body := commitSubjectBody(c.Message)
	switch placeholder {
	case "%H":
		return c.Hash.String(), true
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
		return formatGitDate(placeholder[2], when)
	}
	return "", false
}

// formatGitDate renders the date of the %a?/%c? placeholder families, in the
// commit's own recorded offset as git does.
func formatGitDate(kind byte, when time.Time) (string, bool) {
	switch kind {
	case 'd': // --date=default
		return when.Format(gitDefaultDate), true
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
		if spec == "" || strings.HasPrefix(spec, ":") || strings.ContainsAny(spec, "*?[\\") {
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

func nativeDiff(_ context.Context, dir string, args []string) (*ExecResult, error) {
	repo, err := openRepo(dir)
	if err != nil {
		return nil, ErrUnsupported
	}

	cached := false
	check := false
	noRenames := false
	stat := false
	quiet := false
	nameOnly := false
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
			paths = append(paths, arg)
		case arg == "--":
			dashDash = true
		case arg == "--cached" || arg == "--staged":
			cached = true
		case arg == "--no-renames":
			noRenames = true
		case arg == "--ignore-submodules":
			ignoreSubmodules = true
		case strings.HasPrefix(arg, "--ignore-submodules="):
			val := strings.TrimPrefix(arg, "--ignore-submodules=")
			if !strings.EqualFold(val, "none") {
				ignoreSubmodules = true
			}
		case arg == "--binary" || arg == "-p" || arg == "--patch" || arg == "--no-color" || arg == "--no-ext-diff":
			// --binary only matters for binary files, which stagedPatch
			// refuses (ErrUnsupported) rather than emitting a stub.
		case arg == "--stat":
			stat = true
		case arg == "--check":
			check = true
		case arg == "--quiet":
			quiet = true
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

	if nul && (!nameOnly || stat) {
		return nil, ErrUnsupported // -z is served for the name list only
	}

	// Interpret positionals after parsing flags so --stat may follow its revisions.
	for _, arg := range operands {
		_, pathErr := os.Stat(filepath.Join(dir, arg))
		if pathErr != nil && (cached || stat || nameOnly) {
			candidates := []string{arg}
			if (stat || nameOnly) && !cached {
				if a, b, ok := strings.Cut(arg, ".."); ok {
					candidates = []string{a, b}
				}
			}
			var resolved []plumbing.Hash
			for _, r := range candidates {
				if r == "" || strings.HasPrefix(r, ".") {
					break
				}
				h, err := repo.ResolveRevision(plumbing.Revision(r))
				if err != nil {
					break
				}
				resolved = append(resolved, *h)
			}
			if len(resolved) == len(candidates) {
				revs = append(revs, resolved...)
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
	if nameOnly && !cached && !stat && !quiet && len(revs) > 0 && len(revs) <= 2 {
		out, err := diffNameOnlyRevisions(repo, revs, paths, noRenames, nul, diffFilter)
		if err != nil {
			return nil, err
		}
		return &ExecResult{Stdout: out}, nil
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
		out, err := diffStatWorktree(repo, wt, ps, paths, diffFilter, noRenames)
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
	base, err := indexTree(repo)
	if err != nil {
		return nil, err
	}
	target, err := worktreeTree(repo, wt, ps)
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
	count := false
	var pos, neg []string
	for _, arg := range args {
		switch {
		case arg == "--count":
			count = true
		case strings.HasPrefix(arg, "-"), strings.Contains(arg, "..."):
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
	if len(pos) == 0 {
		return nil, ErrUnsupported
	}
	repo, err := openRepo(dir)
	if err != nil {
		return nil, ErrUnsupported
	}
	resolve := func(revs []string) ([]plumbing.Hash, error) {
		var out []plumbing.Hash
		for _, r := range revs {
			h, err := repo.ResolveRevision(plumbing.Revision(r))
			if err != nil {
				return nil, err
			}
			out = append(out, *h)
		}
		return out, nil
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
		return &ExecResult{Stdout: fmt.Sprintf("%d\n", len(commits))}, nil
	}
	if merges || len(posH) > 1 {
		return nil, ErrUnsupported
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

func nativeAdd(_ context.Context, dir string, args []string) (res *ExecResult, err error) {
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
	root := wt.Filesystem.Root()
	// What go-git stages raw is converted afterwards, the way host git's add
	// stores it.
	before, beforeMode := indexSnapshot(repo), indexModes(repo)
	restore := keepIndex(repo, wt)
	defer func() {
		if err != nil || res != nil && res.ExitCode != 0 {
			restore() // a refused add stages nothing
		}
	}()
	staged := func() (*ExecResult, error) {
		if err := finishAdd(repo, root, before, beforeMode); err != nil {
			return nil, ErrUnsupported
		}
		return &ExecResult{Stdout: ""}, nil
	}

	all, dashDash := false, false
	var paths []string
	for _, arg := range args {
		switch {
		case dashDash || !strings.HasPrefix(arg, "-"):
			paths = append(paths, arg)
		case arg == "--":
			dashDash = true
		case arg == "-A" || arg == "--all":
			all = true
		default:
			return nil, ErrUnsupported
		}
	}
	// addBelow stages every change in scope, a folder relative to the root.
	addBelow := func(scope string) error {
		scope = filepath.ToSlash(filepath.Clean(scope))
		if _, err := collapseUnmerged(repo, root, scope); err != nil {
			return err
		}
		status, err := worktreeStatus(wt)
		if err != nil {
			return err
		}
		for path := range status {
			if scope != "." && path != scope && !strings.HasPrefix(path, scope+"/") {
				continue
			}
			if err := addPath(repo, wt, path); err != nil {
				return err
			}
		}
		return nil
	}
	if len(paths) == 0 {
		if !all {
			return nil, ErrUnsupported
		}
		if err := addBelow("."); err != nil { // the whole tree, from any folder
			return nil, ErrUnsupported
		}
		return staged()
	}

	// Add specific paths
	for _, arg := range paths {
		relPath := relToRepoRoot(root, dir, arg)
		if arg == "." || filepath.Clean(relPath) == "." {
			if err := addBelow(relPath); err != nil {
				return nil, ErrUnsupported
			}
			continue
		}
		if err := addPath(repo, wt, relPath); err != nil {
			var inside *errInSubmodule
			if errors.As(err, &inside) {
				return &ExecResult{Stderr: fmt.Sprintf("fatal: Pathspec '%s' is in submodule '%s'\n", arg, inside.sub), ExitCode: 128}, nil
			}
			return nil, ErrUnsupported
		}
	}
	return staged()
}

func nativeCommit(ctx context.Context, dir string, args []string) (*ExecResult, error) {
	// Each -m/--message is its own paragraph, joined by a blank line, as git does.
	var msgs []string
	var messageFile string
	fromFile := false
	amend := false
	quiet := false
	all := false
	allowEmpty := false
	// Paths to commit, and nothing else (git-commit(1) <pathspec>...).
	var paths []string

	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--":
			paths = append(paths, args[i+1:]...)
			i = len(args)
		case arg == "-o" || arg == "--only":
			// The default whenever paths are given.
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
		case arg == "--amend":
			amend = true
		case arg == "--allow-empty":
			allowEmpty = true
		case arg == "--no-verify":
			// Accepted: go-git never runs hooks, so skipping them is exact.
		case strings.HasPrefix(arg, "-") && !strings.HasPrefix(arg, "--") && len(arg) > 1:
			// Clustered short flags, e.g. -qm, -am, -qam, -qa, etc.
			matched := true
			for j := 1; j < len(arg); j++ {
				switch arg[j] {
				case 'q':
					quiet = true
				case 'a':
					all = true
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
	if fromFile && len(msgs) > 0 {
		return &ExecResult{Stderr: "fatal: Option -m cannot be combined with -F\n", ExitCode: 128}, nil
	}
	if all && len(paths) > 0 {
		return &ExecResult{Stderr: fmt.Sprintf("fatal: paths '%s ...' with -a does not make sense\n", paths[0]), ExitCode: 128}, nil
	}
	msg := strings.Join(msgs, "\n\n")

	repo, err := openRepo(dir)
	if err != nil {
		return nil, ErrUnsupported
	}

	if fromFile {
		var data []byte
		if messageFile == "-" {
			data, err = io.ReadAll(os.Stdin)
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

	if fromFile || len(msgs) > 0 {
		msg = cleanCommitMessage(msg)
		if msg == "" {
			return &ExecResult{Stderr: "Aborting commit due to empty commit message.\n", ExitCode: 1}, nil
		}
	} else {
		// --amend without a supplied message keeps the HEAD message.
		if !amend {
			return nil, ErrUnsupported
		}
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

	opts := &gogit.CommitOptions{Amend: amend, All: all, AllowEmptyCommits: allowEmpty}
	if amend || len(paths) > 0 {
		// Refuse before anything is staged.
		if _, err := prepareMergeCommit(repo, wt.Filesystem.Root(), opts, amend, len(paths) > 0); err != nil {
			return &ExecResult{Stderr: fmt.Sprintf("fatal: %v\n", err), ExitCode: 128}, nil
		}
	}
	committed := false
	if all {
		restore := keepIndex(repo, wt)
		defer func() {
			if !committed {
				restore() // a refused commit -a stages nothing
			}
		}()
		if _, err := collapseUnmerged(repo, wt.Filesystem.Root(), "."); err != nil {
			return nil, ErrUnsupported
		}
	}
	if all && stagesAllHere(repo, wt.Filesystem.Root()) {
		st, err := worktreeStatus(wt)
		if err != nil {
			return nil, ErrUnsupported
		}
		before, beforeMode := indexSnapshot(repo), indexModes(repo)
		for path, fs := range st {
			switch fs.Worktree {
			case gogit.Modified:
				if err := addPath(repo, wt, path); err != nil {
					return nil, ErrUnsupported
				}
			case gogit.Deleted:
				if _, err := wt.Remove(path); err != nil {
					return nil, ErrUnsupported
				}
			}
		}
		if err := finishAdd(repo, wt.Filesystem.Root(), before, beforeMode); err != nil {
			return nil, ErrUnsupported
		}
		opts.All = false
	}

	if opts.Author, opts.Committer, err = commitIdentities(ctx, repo); err != nil {
		return &ExecResult{Stderr: fmt.Sprintf("fatal: %v\n", err), ExitCode: 128}, nil
	}
	if amend {
		if err := prepareAmend(repo, opts); err != nil {
			return nil, ErrUnsupported
		}
	}
	if name, email := authorFromContext(ctx); name != "" || email != "" {
		*opts.Author = orElse(object.Signature{Name: name, Email: email, When: opts.Author.When}, *opts.Author)
	}
	mergeDone := func() {}
	if !amend && len(paths) == 0 {
		if mergeDone, err = prepareMergeCommit(repo, wt.Filesystem.Root(), opts, false, false); err != nil {
			return &ExecResult{Stderr: fmt.Sprintf("fatal: %v\n", err), ExitCode: 128}, nil
		}
	}

	var hash plumbing.Hash
	if len(paths) > 0 {
		var refusal *ExecResult
		hash, refusal, err = commitOnlyPaths(repo, wt, dir, paths, msg, opts)
		if err != nil || refusal != nil {
			return refusal, err
		}
	} else if hash, err = wt.Commit(msg, opts); err != nil {
		return nil, ErrUnsupported
	}
	committed = true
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
	out := fmt.Sprintf("[%s %s] %s\n", branchName, hash.String()[:7], firstLine)
	return &ExecResult{Stdout: out}, nil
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

func nativeBranch(_ context.Context, dir string, args []string) (*ExecResult, error) {
	repo, err := openRepo(dir)
	if err != nil {
		return nil, ErrUnsupported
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

	// Parse list flags. Unknown flags fail here, structurally — never
	// fall into a positional slot (GAPS.md section D).
	listRemote := false
	listAll := false
	verbose := false
	containsRef := ""
	nonFlagArgs := []string{}
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "-v", "--verbose":
			verbose = true
		case "-r":
			listRemote = true
		case "-a":
			listAll = true
		case "--contains":
			if i+1 < len(args) {
				i++
				containsRef = args[i]
			} else {
				return nil, ErrUnsupported
			}
		case "-D", "-d":
			// Delete verbs: consumed positionally below (args[0]).
			nonFlagArgs = append(nonFlagArgs, args[i])
		default:
			if strings.HasPrefix(args[i], "--contains=") {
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

	if isListMode && (len(nonFlagArgs) == 0) {
		head, _ := repo.Head()
		if head != nil && !head.Name().IsBranch() && !listRemote {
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
			mark, name, sym, track string
			ref                    *plumbing.Reference
		}
		var rows []row
		contains := func(ref *plumbing.Reference) bool {
			return containsHash == nil || branchContainsCommit(repo, ref.Hash(), *containsHash)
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
			for _, ref := range locals {
				if !contains(ref) {
					continue
				}
				name := ref.Name().Short()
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
				}
				rows = append(rows, row{mark: mark, name: name, ref: ref, track: track})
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
				if ref.Type() == plumbing.SymbolicReference {
					if containsHash != nil {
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
			b.WriteString(r.mark)
			switch {
			case r.sym != "":
				fmt.Fprintf(&b, "%s -> %s", r.name, r.sym)
			case verbose:
				v := branchVerbose(r.ref)
				if r.track != "" {
					// " <abbrev> <subject>" → " <abbrev> [ahead N] <subject>"
					if sp := strings.Index(v[1:], " "); sp >= 0 {
						v = v[:sp+1] + " " + r.track + v[sp+1:]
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

	// Delete branch: -D forces, -d refuses an unmerged branch.
	if args[0] == "-D" || args[0] == "-d" {
		if len(args) < 2 {
			return nil, ErrUnsupported
		}
		branchName := args[1]
		force := args[0] == "-D"
		refName := plumbing.NewBranchReferenceName(branchName)
		ref, err := repo.Reference(refName, false)
		if err != nil {
			return &ExecResult{
				Stderr:   fmt.Sprintf("error: branch '%s' not found.\n", branchName),
				ExitCode: 1,
			}, nil
		}
		if !force {
			if head, herr := repo.Head(); herr == nil {
				if head.Name() == refName {
					return &ExecResult{
						Stderr:   fmt.Sprintf("error: cannot delete branch '%s' used by worktree\n", branchName),
						ExitCode: 1,
					}, nil
				}
				if merged, aerr := isAncestor(repo, ref.Hash(), head.Hash()); aerr == nil && !merged {
					return &ExecResult{
						Stderr:   fmt.Sprintf("error: the branch '%s' is not fully merged.\n", branchName),
						ExitCode: 1,
					}, nil
				}
			}
		}
		if err := repo.Storer.RemoveReference(refName); err != nil {
			return &ExecResult{
				Stderr:   fmt.Sprintf("error: branch '%s' not found.\n", branchName),
				ExitCode: 1,
			}, nil
		}
		_ = repo.DeleteBranch(branchName) // best-effort config cleanup
		return &ExecResult{Stdout: fmt.Sprintf("Deleted branch %s\n", branchName)}, nil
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
		hash, err := repo.ResolveRevision(plumbing.Revision(start))
		if err != nil {
			return &ExecResult{Stderr: fmt.Sprintf("fatal: not a valid object name: '%s'\n", start), ExitCode: 128}, nil
		}
		ref := plumbing.NewHashReference(refName, *hash)
		if err := repo.Storer.SetReference(ref); err != nil {
			return nil, ErrUnsupported
		}
		return &ExecResult{Stdout: ""}, nil
	}

	return nil, ErrUnsupported
}

func nativeCheckout(_ context.Context, dir string, args []string) (*ExecResult, error) {
	return checkout(dir, args, false, false)
}

func nativeSwitch(_ context.Context, dir string, args []string) (*ExecResult, error) {
	return checkout(dir, args, true, false)
}

// CheckoutArgs runs `git checkout ARGS` as Exec does, and also populates a
// clone that has no index yet, which Exec leaves to a host git.
func CheckoutArgs(dir string, args []string) (*ExecResult, error) {
	return checkout(dir, args, false, true)
}

func checkout(dir string, args []string, switching, populate bool) (result *ExecResult, retErr error) {
	quiet := false
	defer func() {
		if quiet && retErr == nil && result != nil && result.ExitCode == 0 {
			result.Stdout = ""
			result.Stderr = ""
		}
	}()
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

	idxPath := repoIndexPath(repo, wt)
	var origIndex []byte
	var origMode os.FileMode = 0o644
	var hadIndex bool
	if idxPath != "" {
		if fi, err := os.Stat(idxPath); err == nil {
			origMode = fi.Mode()
			if data, err := os.ReadFile(idxPath); err == nil {
				origIndex = data
				hadIndex = true
			}
		} else if errors.Is(err, os.ErrNotExist) && !populate {
			return nil, checkoutUnsupported("unborn index requires initial checkout by host git")
		}
	}
	restoreIndex := func() {
		if idxPath == "" {
			return
		}
		if hadIndex {
			_ = os.WriteFile(idxPath, origIndex, origMode)
		} else {
			_ = os.Remove(idxPath)
		}
	}

	// -f/--force discards local changes on branch switches (host parity
	// for the switch itself).
	force := false
flags:
	for len(args) > 0 {
		switch args[0] {
		case "-f", "--force":
			if switching {
				return nil, ErrUnsupported
			}
			force = true
		case "-q", "--quiet":
			quiet = true
		default:
			break flags
		}
		args = args[1:]
	}
	if len(args) == 0 {
		return nil, ErrUnsupported
	}

	if switching {
		switch args[0] {
		case "-c", "--create", "-C", "--force-create":
			return checkoutNewBranch(repo, wt, args, false, restoreIndex)
		}
		if len(args) == 1 && !strings.HasPrefix(args[0], "-") {
			if _, err := repo.Reference(plumbing.NewBranchReferenceName(args[0]), true); err == nil {
				return checkoutExisting(repo, wt, args[0], false, restoreIndex)
			}
		}
		return nil, ErrUnsupported
	}

	if !force && len(args) == 2 && args[0] == "--" {
		return checkoutIndexFile(repo, wt.Filesystem.Root(), dir, args[1])
	}

	// git checkout -b|-B <new-branch> [<start-point>]: create the branch at
	// <start-point> (default HEAD) and switch to it. -B resets the branch
	// to <start-point> when it already exists instead of failing.
	if args[0] == "-b" || args[0] == "-B" {
		return checkoutNewBranch(repo, wt, args, force, restoreIndex)
	}

	if len(args) == 1 && !strings.HasPrefix(args[0], "-") {
		return checkoutExisting(repo, wt, args[0], force, restoreIndex)
	}

	// checkout --theirs/--ours [--] <paths>: resolve unmerged index
	// stages back into the worktree (conflict triage). Stage 3 is
	// theirs, stage 2 ours; the index collapses to the chosen side.
	// Our own merges are all-or-nothing and never leave U state, so in
	// practice this serves host-created conflicts in shared repos.
	if len(args) > 0 && (args[0] == "--theirs" || args[0] == "--ours") {
		res, err := checkoutSide(repo, wt, wt.Filesystem.Root(), args[0] == "--theirs", args[1:])
		if err != nil {
			restoreIndex()
		}
		return res, err
	}

	return nil, ErrUnsupported
}

// checkoutExisting switches to an existing branch, or detaches HEAD at any
// other revision.
func checkoutExisting(repo *gogit.Repository, wt *gogit.Worktree, name string, force bool, restoreIndex func()) (*ExecResult, error) {
	oldHead, err := repo.Storer.Reference(plumbing.HEAD)
	if err != nil {
		return nil, checkoutUnsupported("cannot read HEAD before checkout: %v", err)
	}
	var target plumbing.Hash
	var newHead *plumbing.Reference
	var done *ExecResult
	branchRef := plumbing.NewBranchReferenceName(name)
	ref, err := repo.Reference(branchRef, true)
	switch {
	case err == nil:
		if oldHead.Type() != plumbing.SymbolicReference || oldHead.Target() != branchRef {
			if where, used := branchUsedByOtherWorktree(wt, branchRef); used {
				return &ExecResult{Stderr: fmt.Sprintf("fatal: '%s' is already used by worktree at '%s'\n", name, where), ExitCode: 128}, nil
			}
		}
		target = ref.Hash()
		newHead = plumbing.NewSymbolicReference(plumbing.HEAD, branchRef)
		done = &ExecResult{Stdout: fmt.Sprintf("Switched to branch '%s'\n", name)}
	case errors.Is(err, plumbing.ErrReferenceNotFound):
		commit, err := resolveCommit(repo, name)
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
	if force {
		if res, ok := unsafeTarget(repo, wt, target); ok {
			return res, nil
		}
		if err := forceCheckout(repo, wt, target, newHead); err != nil {
			_ = repo.Storer.SetReference(oldHead)
			restoreIndex()
			return nil, checkoutUnsupported("worktree checkout failed: %v", err)
		}
		return done, nil
	}
	if mergeInProgress(wt.Filesystem.Root()) {
		return switchDuringMerge(), nil
	}
	if err := moveCheckout(repo, wt, target, func() error { return repo.Storer.SetReference(newHead) }); err != nil {
		if res, ok := checkoutRefusal(err); ok {
			return res, nil
		}
		return nil, checkoutUnsupported("%v", err)
	}
	return done, nil
}

// switchDuringMerge refuses to leave a merge that is not committed yet: the
// next commit on the other branch would record the merged side.
func switchDuringMerge() *ExecResult {
	return &ExecResult{Stderr: "fatal: cannot switch branch while merging\nConclude the merge with git commit, or give it up with git reset --hard.\n", ExitCode: 128}
}

// forceCheckout points HEAD at newHead and resets everything tracked to target.
func forceCheckout(repo *gogit.Repository, wt *gogit.Worktree, target plumbing.Hash, newHead *plumbing.Reference) error {
	commit, err := repo.CommitObject(target)
	if err != nil {
		return err
	}
	if err := repo.Storer.SetReference(newHead); err != nil {
		return err
	}
	return hardReset(repo, wt, commit)
}

// unsafeTarget refuses a forced checkout of a commit that must not be written
// before go-git, which moves HEAD first, gets to it.
func unsafeTarget(repo *gogit.Repository, wt *gogit.Worktree, target plumbing.Hash) (*ExecResult, bool) {
	_, err := checkoutPaths(repo, wt, target)
	return unsafePathResult(err)
}

// checkoutIndexFile restores one literal file without moving HEAD or staging it.
func checkoutIndexFile(repo *gogit.Repository, root, dir, arg string) (*ExecResult, error) {
	prefix := filepath.ToSlash(relToRepoRoot(root, dir, ".")) + "/"
	name, ok, err := normalizePathspec(root, prefix, filepath.ToSlash(arg))
	if err != nil || !ok || !filepath.IsLocal(name) || strings.HasPrefix(arg, ":") {
		return nil, ErrUnsupported
	}
	idx, err := repo.Storer.Index()
	if err != nil {
		return nil, err
	}
	entry, err := idx.Entry(name)
	if err != nil || entry.SkipWorktree {
		return &ExecResult{ExitCode: 1, Stderr: fmt.Sprintf("error: pathspec '%s' did not match any file(s) known to git\n", arg)}, nil
	}
	if entry.Stage != 0 {
		return &ExecResult{ExitCode: 1, Stderr: fmt.Sprintf("error: path '%s' is unmerged\n", name)}, nil
	}
	if !entry.Mode.IsFile() {
		return nil, ErrUnsupported
	}
	tree, err := os.OpenRoot(root)
	if err != nil {
		return nil, err
	}
	defer tree.Close()
	// Do not follow a replaced directory into another tracked directory.
	parent := filepath.Dir(name)
	for d := parent; d != "."; d = filepath.Dir(d) {
		if fi, err := tree.Lstat(d); err == nil && !fi.IsDir() {
			return nil, fmt.Errorf("checkout: restore directory %q before checking out %q", d, name)
		}
	}
	if err := tree.MkdirAll(parent, 0o755); err != nil {
		return nil, err
	}
	// Replace the directory entry, never truncate a symlink or hardlink target.
	tmp := filepath.Join(parent, ".checkout-"+rand.Text())
	if entry.Mode == filemode.Symlink {
		target, err := blobBytes(repo, entry.Hash)
		if err != nil {
			return nil, err
		}
		if err := tree.Symlink(string(target), tmp); err != nil {
			return nil, err
		}
	} else {
		blob, err := repo.BlobObject(entry.Hash)
		if err != nil {
			return nil, err
		}
		reader, err := blob.Reader()
		if err != nil {
			return nil, err
		}
		defer reader.Close()
		mode, err := entry.Mode.ToOSFileMode()
		if err != nil {
			return nil, err
		}
		f, err := tree.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode.Perm())
		if err != nil {
			return nil, err
		}
		_, err = io.Copy(f, reader)
		closeErr := f.Close()
		if err := errors.Join(err, closeErr); err != nil {
			tree.Remove(tmp)
			return nil, err
		}
	}
	if err := tree.Rename(tmp, name); err != nil {
		tree.Remove(tmp)
		return nil, err
	}
	if err := convertCheckout(repo, root, []string{name}); err != nil {
		return nil, err
	}
	return &ExecResult{}, nil
}

func repoIndexPath(repo *gogit.Repository, wt *gogit.Worktree) string {
	if s, ok := repo.Storer.(*filesystem.Storage); ok && s.Filesystem() != nil {
		if root := s.Filesystem().Root(); root != "" {
			return filepath.Join(root, "index")
		}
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
func checkoutNewBranch(repo *gogit.Repository, wt *gogit.Worktree, args []string, force bool, restoreIndex func()) (*ExecResult, error) {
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
	current := oldHead.Type() == plumbing.SymbolicReference && oldHead.Target() == branchRef
	if oldBranch != nil && !current {
		// -B must not move a branch out from under another worktree.
		if where, used := branchUsedByOtherWorktree(wt, branchRef); used {
			return &ExecResult{Stderr: fmt.Sprintf("fatal: '%s' is already used by worktree at '%s'\n", branchName, where), ExitCode: 128}, nil
		}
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
	_, statErr := os.Stat(repoIndexPath(repo, wt))
	switch {
	case force:
		if res, ok := unsafeTarget(repo, wt, commit.Hash); ok {
			return res, nil
		}
		if err := setRefs(); err != nil {
			return nil, checkoutUnsupported("%v", err)
		}
		if err := hardReset(repo, wt, commit); err != nil {
			if oldBranch == nil {
				_ = repo.Storer.RemoveReference(branchRef)
			} else {
				_ = repo.Storer.SetReference(oldBranch)
			}
			_ = repo.Storer.SetReference(oldHead)
			restoreIndex()
			return nil, checkoutUnsupported("worktree checkout failed: %v", err)
		}
	case len(args) == 2 && !errors.Is(statErr, os.ErrNotExist):
		// At HEAD only references change: the index and the working tree
		// are left alone, whatever they hold.
		if err := setRefs(); err != nil {
			return nil, checkoutUnsupported("%v", err)
		}
	default:
		if mergeInProgress(wt.Filesystem.Root()) {
			return switchDuringMerge(), nil
		}
		if err := moveCheckout(repo, wt, commit.Hash, setRefs); err != nil {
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
	return &ExecResult{Stderr: msg}, nil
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
func checkoutSide(repo *gogit.Repository, wt *gogit.Worktree, root string, theirs bool, args []string) (*ExecResult, error) {
	var paths []string
	for _, a := range args {
		if a == "--" {
			continue
		}
		if strings.HasPrefix(a, "-") {
			return nil, ErrUnsupported
		}
		paths = append(paths, filepath.ToSlash(filepath.Clean(a)))
	}
	if len(paths) == 0 {
		return nil, ErrUnsupported
	}
	want := index.OurMode
	if theirs {
		want = index.TheirMode
	}

	idx, err := repo.Storer.Index()
	if err != nil {
		return nil, ErrUnsupported
	}
	for _, p := range paths {
		var pick *index.Entry
		unmerged := false
		for _, e := range idx.Entries {
			if e.Name != p {
				continue
			}
			if e.Stage != index.Merged {
				unmerged = true
			}
			if e.Stage == want {
				pick = e
			}
		}
		if !unmerged || pick == nil {
			return &ExecResult{Stderr: fmt.Sprintf("error: pathspec '%s' did not match any unmerged file(s)\n", p), ExitCode: 1}, nil
		}
		blob, err := repo.BlobObject(pick.Hash)
		if err != nil {
			return nil, ErrUnsupported
		}
		r, err := blob.Reader()
		if err != nil {
			return nil, ErrUnsupported
		}
		raw, err := io.ReadAll(r)
		r.Close()
		if err != nil {
			return nil, ErrUnsupported
		}
		if err := writeFile(root, p, raw); err != nil {
			return nil, ErrUnsupported
		}
		// Collapse every stage of this path to the chosen blob: the
		// picked entry itself survives (re-staged merged), the other
		// stages for this path go.
		pick.Stage = index.Merged
		var rebuilt []*index.Entry
		for _, e := range idx.Entries {
			if e.Name == p && e != pick {
				continue
			}
			rebuilt = append(rebuilt, e)
		}
		idx.Entries = rebuilt
		if ist, ok := repo.Storer.(storer.IndexStorer); ok {
			if err := ist.SetIndex(idx); err != nil {
				return nil, ErrUnsupported
			}
		} else {
			return nil, ErrUnsupported
		}
	}
	if err := convertCheckout(repo, root, paths); err != nil {
		return nil, err
	}
	return &ExecResult{Stdout: ""}, nil
}

func nativeRemote(_ context.Context, dir string, args []string) (*ExecResult, error) {
	// Bare `remote` lists names; `remote -v` lists name + URL (both via
	// the typed Remotes helper — weave's template bootstrap uses these).
	if len(args) == 0 || (len(args) == 1 && args[0] == "-v") {
		root, _, err := mainGitDir(dir)
		if err != nil {
			root = dir // a bare repository
		}
		_, entries, err := Remotes(root)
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
		if _, err := repo.CreateRemote(&config.RemoteConfig{Name: remoteName, URLs: []string{args[2]}}); err != nil {
			return &ExecResult{Stderr: fmt.Sprintf("fatal: remote %s already exists\n", remoteName), ExitCode: 128}, nil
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
		rc, ok := cfg.Remotes[remoteName]
		if !ok {
			return &ExecResult{
				Stderr:   fmt.Sprintf("error: No such remote '%s'\n", remoteName),
				ExitCode: 2,
			}, nil
		}
		if len(rc.URLs) == 0 {
			rc.URLs = []string{args[2]}
		} else {
			rc.URLs[0] = args[2]
		}
		if serr := repo.SetConfig(cfg); serr != nil {
			return nil, ErrUnsupported
		}
		return &ExecResult{Stdout: ""}, nil

	case "remove", "rm":
		if err := repo.DeleteRemote(remoteName); err != nil {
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

func nativeForEachRef(_ context.Context, _ string, _ []string) (*ExecResult, error) {
	// Complex format parsing — fall through for now
	return nil, ErrUnsupported
}

func nativeReset(_ context.Context, dir string, args []string) (*ExecResult, error) {
	repo, err := openRepo(dir)
	if err != nil {
		return nil, ErrUnsupported
	}

	wt, err := repo.Worktree()
	if err != nil {
		return nil, ErrUnsupported
	}

	// reset [--soft|--mixed|--hard] [<commit>] [-- <paths>]; default mixed.
	// Last mode flag wins, like host git.
	mode := gogit.MixedReset
	target := "HEAD"
	var files []string
	dashDash := false
	for _, arg := range args {
		switch {
		case arg == "--":
			dashDash = true
		case arg == "--soft" && !dashDash:
			mode = gogit.SoftReset
		case arg == "--mixed" && !dashDash:
			mode = gogit.MixedReset
		case arg == "--hard" && !dashDash:
			mode = gogit.HardReset
		case dashDash:
			files = append(files, arg)
		case strings.HasPrefix(arg, "-"):
			return nil, ErrUnsupported
		case target == "HEAD":
			target = arg
		default:
			return nil, ErrUnsupported
		}
	}

	// Only mixed reset takes paths; soft/hard with paths is a host fatal.
	if len(files) > 0 && mode != gogit.MixedReset {
		kind := "soft"
		if mode == gogit.HardReset {
			kind = "hard"
		}
		return &ExecResult{Stderr: fmt.Sprintf("fatal: Cannot do %s reset with paths.\n", kind), ExitCode: 128}, nil
	}

	if len(files) > 0 {
		// Reset specific files: re-read HEAD tree and update index entries
		head, err := repo.Head()
		if err != nil {
			return nil, ErrUnsupported
		}
		commit, err := repo.CommitObject(head.Hash())
		if err != nil {
			return nil, ErrUnsupported
		}
		tree, err := commit.Tree()
		if err != nil {
			return nil, ErrUnsupported
		}

		// Get status first to determine which files are staged
		status, err := worktreeStatus(wt)
		if err != nil {
			return nil, ErrUnsupported
		}

		for _, file := range files {
			fs := status.File(file)
			if fs.Staging == gogit.Unmodified {
				continue
			}
			// Check if file exists in HEAD tree
			_, err := tree.File(file)
			if err != nil {
				// File doesn't exist in HEAD — remove from index
				// This is equivalent to git reset HEAD -- <newfile>
				// go-git doesn't have a direct "unstage" API, fall through
				return nil, ErrUnsupported
			}
			// File exists in HEAD: re-add from worktree to reset staging
			// Actually, go-git's worktree doesn't have a reset-file API
			// Fall through to host git for this case
			return nil, ErrUnsupported
		}
		return &ExecResult{Stdout: ""}, nil
	}

	// No specific files: reset to the target in the requested mode.
	commit, err := resolveCommit(repo, target)
	if err != nil {
		return &ExecResult{Stderr: fmt.Sprintf("fatal: ambiguous argument '%s': unknown revision\n", target), ExitCode: 128}, nil
	}
	err = resetTo(repo, wt, commit, mode)
	if errors.Is(err, errSoftInMerge) {
		return &ExecResult{Stderr: fmt.Sprintf("fatal: %v\n", err), ExitCode: 128}, nil
	}
	if res, ok := unsafePathResult(err); ok {
		return res, nil
	}
	if err != nil {
		return nil, ErrUnsupported
	}

	// Host git announces the landing commit on --hard; soft/mixed stay
	// quiet (mixed keeps its "" shape from before this story).
	if mode == gogit.HardReset {
		first := strings.SplitN(commit.Message, "\n", 2)[0]
		return &ExecResult{Stdout: fmt.Sprintf("HEAD is now at %s %s\n", shortHash(commit.Hash), first)}, nil
	}
	return &ExecResult{Stdout: ""}, nil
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
		data, err := blobBytes(repo, e.Hash)
		if err != nil {
			return nil, ErrUnsupported
		}
		return &ExecResult{Stdout: string(data)}, nil
	}
	return nil, ErrUnsupported
}

// nativeShow serves `show <commit>` for a commit with at most one parent:
// git's medium header and the patch from treePatch (renames, binary and
// C-quoted names decline there). Flags, rev:path, tags and merges decline.
// showRevPath is `git show REV:PATH`: a blob prints its bytes as stored
// (a symlink its target), a tree prints "tree SPEC", a blank line, and its
// entry names with "/" after subtrees. Textconv drivers, gitlinks and the
// index forms (:path) stay host git's.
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
	rp, err := ResolveRevPath(repo, rev, p)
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
		data, err := blobBytes(repo, rp.Hash)
		if err != nil {
			return nil, ErrUnsupported
		}
		return &ExecResult{Stdout: string(data)}, nil
	}
	return nil, ErrUnsupported
}

func nativeShow(_ context.Context, dir string, args []string) (*ExecResult, error) {
	noPatch := false
	format := ""
	var revs []string
	for _, a := range args {
		switch {
		case a == "-s" || a == "--no-patch":
			noPatch = true
		case strings.HasPrefix(a, "--format="):
			format = strings.TrimPrefix(a, "--format=")
		case strings.HasPrefix(a, "--pretty=format:"):
			format = strings.TrimPrefix(a, "--pretty=format:")
		case strings.HasPrefix(a, "-"):
			return nil, ErrUnsupported
		default:
			revs = append(revs, a)
		}
	}
	if len(revs) == 0 {
		revs = []string{"HEAD"}
	}
	if len(revs) == 1 && strings.Contains(revs[0], ":") && !noPatch && format == "" {
		return showRevPath(dir, revs[0])
	}
	if len(revs) != 1 || strings.Contains(revs[0], ":") || (format != "" && !noPatch) {
		return nil, ErrUnsupported
	}
	repo, err := openRepo(dir)
	if err != nil {
		return nil, ErrUnsupported
	}
	hash, err := repo.ResolveRevision(plumbing.Revision(revs[0]))
	if err != nil {
		return &ExecResult{
			Stderr:   fmt.Sprintf("fatal: ambiguous argument '%s': unknown revision or path not in the working tree.\n", revs[0]),
			ExitCode: 128,
		}, nil
	}
	commit, err := repo.CommitObject(*hash)
	if err != nil || (commit.NumParents() > 1 && format == "") {
		return nil, ErrUnsupported
	}
	if format != "" {
		var abbr *abbreviator
		if strings.Contains(format, "%h") {
			if abbr, err = newAbbreviator(repo); err != nil {
				return nil, ErrUnsupported
			}
		}
		line, ok := formatCommitExact(format, commit, abbr)
		if !ok {
			return nil, ErrUnsupported
		}
		return &ExecResult{Stdout: line + "\n"}, nil
	}
	var b strings.Builder
	b.WriteString(mediumHeader(commit))
	if noPatch {
		return &ExecResult{Stdout: b.String()}, nil
	}
	parentTree := &object.Tree{}
	if commit.NumParents() == 1 {
		parent, err := commit.Parent(0)
		if err != nil {
			return nil, ErrUnsupported
		}
		if parentTree, err = parent.Tree(); err != nil {
			return nil, ErrUnsupported
		}
	}
	commitTree, err := commit.Tree()
	if err != nil {
		return nil, ErrUnsupported
	}
	abbr, err := newAbbreviator(repo)
	if err != nil {
		return nil, ErrUnsupported
	}
	wt, err := repo.Worktree()
	if err != nil {
		return nil, ErrUnsupported
	}
	indent, err := diffIndentHeuristic(repo)
	if err != nil {
		return nil, err
	}
	patch, err := treePatch(wt.Filesystem.Root(), parentTree, commitTree, nil, false, indent, abbr)
	if err != nil {
		return nil, ErrUnsupported
	}
	if patch != "" {
		b.WriteByte('\n')
		b.WriteString(patch)
	}
	return &ExecResult{Stdout: b.String()}, nil
}

func nativeMerge(ctx context.Context, dir string, args []string) (*ExecResult, error) {
	if len(args) == 0 {
		return nil, ErrUnsupported
	}

	// Parse flags
	noFF := false
	var targetBranch string
	for _, arg := range args {
		switch arg {
		case "--no-ff":
			noFF = true
		case "--squash":
			return nil, ErrUnsupported
		case "--abort":
			return nil, ErrUnsupported
		default:
			if strings.HasPrefix(arg, "-") {
				return nil, ErrUnsupported
			}
			targetBranch = arg
		}
	}

	if targetBranch == "" {
		return nil, ErrUnsupported
	}

	// An unresolvable target is a user error (exit 1, git's "not
	// something we can merge"), not a fall-back-to-host-git case —
	// resolve it up front so the message matches git.
	if repo, err := openRepo(dir); err == nil {
		if _, rerr := repo.ResolveRevision(plumbing.Revision(targetBranch)); rerr != nil {
			return &ExecResult{
				Stderr:   fmt.Sprintf("merge: '%s' - not something we can merge\n", targetBranch),
				ExitCode: 1,
			}, nil
		}
		if wt, err := repo.Worktree(); err == nil && mergeInProgress(wt.Filesystem.Root()) {
			return &ExecResult{Stderr: fmt.Sprintf("fatal: %v\n", errMergeUnfinished), ExitCode: 128}, nil
		}
	}

	// Delegate to the typed Merge: fast-forward, --no-ff merge commit,
	// and real diverged 3-way merge all share that one code path. A
	// conflict comes back as *ConflictError, which we render git-style
	// with exit 1 and no mutation (the all-or-nothing contract).
	res, err := Merge(MergeOptions{RepoPath: dir, Ref: targetBranch, NoFF: noFF, Context: ctx})
	if err != nil {
		var ce *ConflictError
		if errors.As(err, &ce) {
			var b strings.Builder
			for _, f := range ce.Files {
				fmt.Fprintf(&b, "CONFLICT (content): Merge conflict in %s\n", f)
			}
			b.WriteString("Automatic merge failed; fix conflicts and then commit the result.\n")
			return &ExecResult{Stdout: b.String(), ExitCode: 1}, nil
		}
		if res, ok := unsafePathResult(err); ok {
			return res, nil
		}
		// Unresolvable revision, dirty tree, missing identity, etc. —
		// fall through to host git, which has the full toolset.
		return nil, ErrUnsupported
	}
	return &ExecResult{Stdout: res.Message + "\n"}, nil
}

func nativeTag(ctx context.Context, dir string, args []string) (*ExecResult, error) {
	repo, err := openRepo(dir)
	if err != nil {
		return nil, ErrUnsupported
	}

	// No args or -l: list tags
	if len(args) == 0 {
		return listTags(repo, "")
	}

	// Parse flags
	annotated := false
	delete := false
	message := ""
	pattern := ""
	var tagName string

	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "-l":
			if i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
				i++
				pattern = args[i]
			}
			return listTags(repo, pattern)
		case "-a":
			annotated = true
		case "-d":
			delete = true
			if i+1 < len(args) {
				i++
				tagName = args[i]
			}
		case "-m":
			if i+1 < len(args) {
				i++
				message = args[i]
			}
		default:
			if strings.HasPrefix(args[i], "-m") {
				message = args[i][2:]
			} else if !strings.HasPrefix(args[i], "-") {
				tagName = args[i]
			} else {
				return nil, ErrUnsupported
			}
		}
	}

	if delete {
		if tagName == "" {
			return nil, ErrUnsupported
		}
		err := repo.DeleteTag(tagName)
		if err != nil {
			return &ExecResult{
				Stderr:   fmt.Sprintf("error: tag '%s' not found.\n", tagName),
				ExitCode: 1,
			}, nil
		}
		return &ExecResult{
			Stdout: fmt.Sprintf("Deleted tag '%s'\n", tagName),
		}, nil
	}

	if tagName == "" {
		return listTags(repo, "")
	}

	head, err := repo.Head()
	if err != nil {
		return nil, ErrUnsupported
	}

	if annotated || message != "" {
		// Create annotated tag
		_, tagger, ierr := commitIdentities(ctx, repo)
		if ierr != nil {
			return &ExecResult{Stderr: fmt.Sprintf("fatal: %v\n", ierr), ExitCode: 128}, nil
		}
		_, err = repo.CreateTag(tagName, head.Hash(), &gogit.CreateTagOptions{Message: message, Tagger: tagger})
	} else {
		// Create lightweight tag
		_, err = repo.CreateTag(tagName, head.Hash(), nil)
	}
	if err != nil {
		return &ExecResult{
			Stderr:   fmt.Sprintf("fatal: tag '%s' already exists\n", tagName),
			ExitCode: 128,
		}, nil
	}

	return &ExecResult{Stdout: ""}, nil
}

func listTags(repo *gogit.Repository, pattern string) (*ExecResult, error) {
	iter, err := repo.Tags()
	if err != nil {
		return nil, ErrUnsupported
	}

	var b strings.Builder
	err = iter.ForEach(func(ref *plumbing.Reference) error {
		name := ref.Name().Short()
		if pattern != "" {
			matched, _ := filepath.Match(pattern, name)
			if !matched {
				return nil
			}
		}
		b.WriteString(name)
		b.WriteByte('\n')
		return nil
	})
	if err != nil {
		return nil, ErrUnsupported
	}

	return &ExecResult{Stdout: b.String()}, nil
}

func nativeFetch(_ context.Context, dir string, args []string) (*ExecResult, error) {
	repo, err := openRepo(dir)
	if err != nil {
		return nil, ErrUnsupported
	}

	fetchAll := false
	noTags := false
	appendHead := false
	var positionals []string

	for _, arg := range args {
		switch arg {
		case "--all":
			fetchAll = true
		case "--no-tags":
			noTags = true
		case "-a", "--append":
			appendHead = true
		case "-q", "--quiet", "--tags", "--prune":
			// Accept common flags
		default:
			if strings.HasPrefix(arg, "-") {
				return nil, ErrUnsupported
			}
			positionals = append(positionals, arg)
		}
	}

	if fetchAll {
		if len(positionals) > 0 {
			return nil, ErrUnsupported
		}
		// Fetch every remote; FETCH_HEAD accumulates across them, as
		// git's --all runs each remote with --append after truncating.
		remotes, err := repo.Remotes()
		if err != nil {
			return nil, ErrUnsupported
		}
		for i, remote := range remotes {
			_, err := Fetch(FetchOptions{RepoPath: dir, Remote: remote.Config().Name, NoTags: noTags, Append: appendHead || i > 0})
			if err != nil {
				// Auth errors etc — fall through
				return nil, ErrUnsupported
			}
		}
		return &ExecResult{Stdout: ""}, nil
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

	res, err := Fetch(FetchOptions{RepoPath: dir, Remote: remote, RefSpecs: refSpecs, NoTags: noTags, Append: appendHead})
	if err != nil {
		// Auth errors, network issues, bad remote — fall through to host git.
		return nil, ErrUnsupported
	}
	_ = res
	return &ExecResult{Stdout: ""}, nil
}

func nativeGrep(_ context.Context, dir string, args []string) (*ExecResult, error) {
	if len(args) == 0 {
		return nil, ErrUnsupported
	}

	// Parse flags
	caseInsensitive := false
	filesOnly := false
	lineNumbers := false
	var pathSpecs []string
	var pattern string
	afterDash := false

	for i := 0; i < len(args); i++ {
		if args[i] == "--" {
			afterDash = true
			continue
		}
		if afterDash {
			pathSpecs = append(pathSpecs, args[i])
			continue
		}
		switch args[i] {
		case "-i":
			caseInsensitive = true
		case "-l":
			filesOnly = true
		case "-n":
			lineNumbers = true
		default:
			if strings.HasPrefix(args[i], "-") {
				return nil, ErrUnsupported
			}
			if pattern == "" {
				pattern = args[i]
			} else {
				// Additional non-flag args after pattern are pathspecs
				pathSpecs = append(pathSpecs, args[i])
			}
		}
	}

	// The search is a literal substring match over HEAD's tree. That is
	// host git's answer only when the pattern has no BRE metacharacter
	// and tracked files on disk equal HEAD (git greps the working tree).
	if pattern == "" || strings.ContainsAny(pattern, `\.^$*[]`) {
		return nil, ErrUnsupported
	}

	repo, err := openRepo(dir)
	if err != nil {
		return nil, ErrUnsupported
	}
	if wt, werr := repo.Worktree(); werr != nil {
		return nil, ErrUnsupported
	} else if ps, perr := loadPorcelainState(repo, wt); perr != nil || ps.unsupported != "" || len(ps.tracked) > 0 {
		return nil, ErrUnsupported
	}

	head, err := repo.Head()
	if err != nil {
		return nil, ErrUnsupported
	}

	commit, err := repo.CommitObject(head.Hash())
	if err != nil {
		return nil, ErrUnsupported
	}

	tree, err := commit.Tree()
	if err != nil {
		return nil, ErrUnsupported
	}

	// Build search pattern
	searchPattern := pattern
	if caseInsensitive {
		searchPattern = strings.ToLower(pattern)
	}

	var b strings.Builder
	matchedFiles := make(map[string]bool)

	err = tree.Files().ForEach(func(f *object.File) error {
		// Check pathspec
		if len(pathSpecs) > 0 {
			matched := false
			for _, ps := range pathSpecs {
				if m, _ := filepath.Match(ps, f.Name); m {
					matched = true
					break
				}
				if strings.HasPrefix(f.Name, ps) {
					matched = true
					break
				}
			}
			if !matched {
				return nil
			}
		}

		// Skip binary files
		// git reports "Binary file X matches"; not rendered here.
		if isBinary, _ := f.IsBinary(); isBinary {
			if c, cerr := f.Contents(); cerr == nil {
				if caseInsensitive {
					c = strings.ToLower(c)
				}
				if strings.Contains(c, searchPattern) {
					return ErrUnsupported
				}
			}
			return nil
		}

		contents, err := f.Contents()
		if err != nil {
			return nil
		}

		lines := strings.Split(contents, "\n")
		for lineNum, line := range lines {
			searchLine := line
			if caseInsensitive {
				searchLine = strings.ToLower(line)
			}
			if strings.Contains(searchLine, searchPattern) {
				if quotePath(f.Name, false) != f.Name {
					return ErrUnsupported // host git C-quotes this name
				}
				if filesOnly {
					if !matchedFiles[f.Name] {
						matchedFiles[f.Name] = true
						b.WriteString(f.Name)
						b.WriteByte('\n')
					}
					return nil
				}
				if lineNumbers {
					b.WriteString(fmt.Sprintf("%s:%d:%s\n", f.Name, lineNum+1, line))
				} else {
					b.WriteString(fmt.Sprintf("%s:%s\n", f.Name, line))
				}
			}
		}
		return nil
	})
	if err != nil {
		return nil, ErrUnsupported
	}

	if b.Len() == 0 {
		return &ExecResult{Stdout: "", ExitCode: 1}, nil
	}

	return &ExecResult{Stdout: b.String()}, nil
}

// nativeLsFiles reads the index (not HEAD), in index order, like host
// git: the default/--cached listing, -s/--stage, -m/--modified,
// -d/--deleted and -o/--others with --exclude-standard, each with -z,
// --full-name, and literal file/directory path filters. Wildcard/magic
// pathspecs, --ignored, a bare --others (which must list ignored files)
// and an index with unmerged/intent-to-add/skip-worktree entries decline.
func nativeLsFiles(_ context.Context, dir string, args []string) (*ExecResult, error) {
	z, stage, modified, deleted, others, excludeStd, cached, fullName := false, false, false, false, false, false, false, false
	dashDash := false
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
		if arg == "" || strings.ContainsAny(arg, "*?[:") {
			return nil, ErrUnsupported
		}
		rawPaths = append(rawPaths, arg)
	}
	modes := 0
	for _, on := range []bool{cached || stage, modified, deleted, others} {
		if on {
			modes++
		}
	}
	if modes > 1 || (others && !excludeStd) {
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
	ps, err := loadPorcelainState(repo, wt)
	if err != nil {
		return nil, ErrUnsupported
	}
	switch ps.unsupported {
	case "unmerged index entries", "intent-to-add index entries", "skip-worktree index entries":
		return nil, ErrUnsupported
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

	matches := func(p string) bool {
		if len(filters) == 0 {
			return true
		}
		for _, f := range filters {
			if f.prefix == "" {
				return true
			}
			if f.dirOnly {
				if strings.HasPrefix(p, f.prefix+"/") {
					return true
				}
			} else if p == f.prefix || strings.HasPrefix(p, f.prefix+"/") {
				return true
			}
		}
		return false
	}

	name := func(p string) string {
		disp := p
		if !fullName && cwdPrefix != "" {
			if rel, rerr := filepath.Rel(filepath.FromSlash(cwdPrefix), filepath.FromSlash(p)); rerr == nil {
				disp = filepath.ToSlash(rel)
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
		for _, p := range ps.untracked {
			if matches(p) {
				b.WriteString(name(p))
			}
		}
	case modified, deleted:
		for _, e := range ps.idx.Entries {
			if !matches(e.Name) {
				continue
			}
			y := ps.tracked[e.Name][1]
			if (deleted && y == 'D') || (modified && (y == 'D' || y == 'M' || y == 'T')) {
				b.WriteString(name(e.Name))
			}
		}
	default:
		for _, e := range ps.idx.Entries {
			if !matches(e.Name) {
				continue
			}
			if stage {
				fmt.Fprintf(&b, "%06o %s %d\t", uint32(e.Mode), e.Hash, e.Stage)
			}
			b.WriteString(name(e.Name))
		}
	}
	return &ExecResult{Stdout: b.String()}, nil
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
	target = evalSymlinksPartial(target)
	rel, err := filepath.Rel(worktreeRoot, target)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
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
func mediumHeader(c *object.Commit) string {
	var b strings.Builder
	fmt.Fprintf(&b, "commit %s\nAuthor: %s <%s>\nDate:   %s\n\n",
		c.Hash, c.Author.Name, c.Author.Email,
		c.Author.When.Format("Mon Jan 2 15:04:05 2006 -0700"))
	for _, line := range strings.Split(strings.TrimRight(c.Message, "\n"), "\n") {
		b.WriteString("    ")
		b.WriteString(line)
		b.WriteByte('\n')
	}
	return b.String()
}

// gitDefaultDate is host git's --date=default layout (%ad/%cd).
const gitDefaultDate = "Mon Jan 2 15:04:05 2006 -0700"

// formatPlaceholder matches one --format placeholder.
var formatPlaceholder = regexp.MustCompile(`%(an|ae|cn|ce|[ac][dDiIstrh]|[HhsbBn%]|.)`)

// formatCommitExact expands a --format string only when every placeholder
// is one formatCommit renders exactly as host git does (%H %h %s %b %B %an
// %ae %cn %ce, the %a?/%c? dates d D i I s t, %n %%); ok is false otherwise
// and the caller declines.
func formatCommitExact(format string, c *object.Commit, abbr *abbreviator) (string, bool) {
	ok := true
	out := formatPlaceholder.ReplaceAllStringFunc(format, func(m string) string {
		switch m {
		case "%n":
			return "\n"
		case "%%":
			return "%"
		case "%h":
			if abbr == nil {
				ok = false
				return m
			}
			return abbr.abbrev(c.Hash, 0)
		}
		v, known := formatCommit(m, c)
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
// resolve the way host git does (a local "." remote, an odd merge ref).
func trackingNote(repo *gogit.Repository, ref *plumbing.Reference, remote string, merge plumbing.ReferenceName) (string, bool) {
	if remote == "" || remote == "." || !merge.IsBranch() {
		return "", false
	}
	upName := plumbing.NewRemoteReferenceName(remote, merge.Short())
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
