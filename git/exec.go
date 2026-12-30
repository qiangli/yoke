package git

import (
	"context"
	"errors"
	"fmt"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/qiangli/yoke/pkg/atlas"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/go-git/go-git/v5/plumbing/format/index"
	"github.com/go-git/go-git/v5/plumbing/object"
)

// ExecResult is the outcome of one Exec invocation, shaped like a
// process run so argv-style callers (shell builtins, tool executors)
// can relay it without translation.
// Repository hook processes inherit live stderr. Their output has already
// been delivered when the result is returned.
type ExecResult struct {
	Stdout   string
	Stderr   string
	ExitCode int
}

// ErrUnsupported is returned by Exec (and the per-subcommand handlers)
// when the requested subcommand or flag combination is not implemented
// by the pure-Go layer. Callers with a richer fallback (a host git
// binary, a container) should treat it as "try the next tier"; callers
// without one should surface a clear not-supported error.
var ErrUnsupported = errors.New("git: not supported by the pure-Go implementation")

// execFunc handles one subcommand. args excludes the subcommand name.
type execFunc func(ctx context.Context, dir string, args []string) (*ExecResult, error)

// execHandlers maps subcommand → handler. The set mirrors what the
// handlers actually implement; unknown flags inside a handler return
// ErrUnsupported rather than guessing.
var execHandlers = map[string]execFunc{
	// read / inspect
	"reflog":       nativeReflog,
	"rev-parse":    nativeRevParse,
	"status":       nativeStatus,
	"log":          nativeLog,
	"ls-remote":    nativeLsRemote,
	"diff":         nativeDiff,
	"merge-base":   nativeMergeBase,
	"rev-list":     nativeRevList,
	"config":       nativeConfig,
	"grep":         nativeGrep,
	"ls-files":     nativeLsFiles,
	"submodule":    nativeSubmodule,
	"blame":        nativeBlame,
	"for-each-ref": nativeForEachRef,
	"check-ignore": nativeCheckIgnore,
	"remote":       nativeRemote,
	"show":         nativeShow,
	"describe":     nativeDescribe,
	// local writes
	"init":     nativeInit,
	"add":      nativeAdd,
	"clean":    nativeClean,
	"commit":   nativeCommit,
	"branch":   nativeBranch,
	"checkout": nativeCheckout,
	"restore":  nativeRestore,
	"mv":       nativeMv,
	"switch":   nativeSwitch,
	"reset":    nativeReset,
	"stash":    nativeStash,
	"worktree": nativeWorktree,
	"merge":    nativeMerge,
	"tag":      nativeTag,
	"rm":       nativeRm,
	// network
	"fetch": nativeFetch,
	"push":  nativePush,
	"pull":  nativePull,
	"clone": nativeClone,
	// history surgery (linear, conflict-free cases only)
	"cherry":       nativeCherry,
	"cherry-pick":  nativeCherryPick,
	"revert":       nativeRevert,
	"rebase":       nativeRebase,
	"apply":        nativeApply,
	"format-patch": nativeFormatPatch,
	// plumbing
	"archive":      nativeArchive,
	"cat-file":     nativeCatFile,
	"hash-object":  nativeHashObject,
	"read-tree":    nativeReadTree,
	"write-tree":   nativeWriteTree,
	"update-index": nativeRefreshIndex,
	"commit-tree":  nativeCommitTree,
	"symbolic-ref": nativeSymbolicRef,
	"update-ref":   nativeUpdateRef,
	"diff-tree":    nativeDiffTree,
	"diff-index":   nativeDiffIndex,
	"diff-files":   nativeDiffFiles,
	"ls-tree":      nativeLsTree,
	"show-ref":     nativeShowRef,
}

// ExecCommands returns the subcommand names Exec recognizes, sorted.
// Callers that register per-subcommand dispatch (ycode's tool
// executor) use this to stay in lockstep with the handler map.
func ExecCommands() []string {
	names := make([]string, 0, len(execHandlers))
	for name := range execHandlers {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// Exec runs a git command argv-style: args[0] is the subcommand, the
// rest its arguments, dir the working directory. Returns ErrUnsupported
// when the subcommand (or a flag combination inside it) is not
// implemented natively. Global options preceding the subcommand
// (-c key=value, -C dir, --no-pager, …) are parsed and applied.
func Exec(ctx context.Context, dir string, args []string) (result *ExecResult, resultErr error) {
	if os.Getenv(gitConfinedEnv) != "" && len(args) > 0 && atlas.GitReadSubcommand(args[0]) {
		defer func() {
			if recover() != nil {
				result = &ExecResult{ExitCode: 1, Stderr: "The confined read could not be completed.\n"}
				resultErr = nil
			}
			// The caller's wording for a declined form names the outside
			// engine, which nobody reading from away can reach.
			if errors.Is(resultErr, ErrUnsupported) {
				result = &ExecResult{ExitCode: 1, Stderr: "This form of git " + args[0] + " is not available from away. Try it with fewer options, or read it at the machine.\n"}
				resultErr = nil
			}
		}()
	}

	// A caller may pass a logical cwd. Resolve it before any option is read.
	physical, pathErr := ResolvePath("", dir, false)
	if pathErr != nil {
		return &ExecResult{ExitCode: 128, Stderr: "fatal: " + pathErr.Error() + "\n"}, nil
	}
	if dir == "" || dir == "." || strings.Contains(dir, "..") || finalLink(dir) {
		dir = physical
	}
	var worktree string
	var gitdir string
	overrides, configErr := EnvironmentConfig(os.LookupEnv)
	if configErr != nil {
		return &ExecResult{ExitCode: 128, Stderr: "error: " + configErr.Error() + "\nfatal: unable to parse command-line config\n"}, nil
	}
	var noAdvice bool
	i := 0
	for i < len(args) {
		a := args[i]
		if a == "-c" || strings.HasPrefix(a, "-c") && len(a) > 2 {
			parameter := strings.TrimPrefix(a, "-c")
			if a == "-c" {
				if i+1 >= len(args) {
					return &ExecResult{Stderr: "error: -c requires a string of the form 'name=value'\n", ExitCode: 129}, nil
				}
				i++
				parameter = args[i]
			}
			key, value, _ := strings.Cut(parameter, "=")
			key, err := canonicalConfigKey(key)
			if err != nil {
				return &ExecResult{Stderr: "error: " + err.Error() + "\n", ExitCode: 128}, nil
			}
			// A valueless key is an implicit boolean true in Git, but its
			// raw value (as read by config --get) is the empty string.
			// Split only the first '=' and let the last occurrence win.
			// log.showSignature needs no action: native log never verifies
			// signatures, including when this override is false.
			params, ok := ctx.Value(hookConfigKey{}).(string)
			if !ok {
				params = os.Getenv("GIT_CONFIG_PARAMETERS")
			}
			quote := func(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'" }
			rawKey, rawValue, hasValue := strings.Cut(parameter, "=")
			param := quote(rawKey) + "="
			if hasValue {
				param += quote(rawValue)
			}
			ctx = context.WithValue(ctx, hookConfigKey{}, strings.TrimSpace(params+" "+param))
			overrides[key] = value
			i++
			continue
		}
		if strings.HasPrefix(a, "--work-tree=") {
			worktree = strings.TrimPrefix(a, "--work-tree=")
			if worktree == "" {
				return nil, ErrUnsupported
			}
			i++
			continue
		}
		if a == "--git-dir" || a == "--work-tree" {
			if i+1 >= len(args) {
				return &ExecResult{Stderr: "error: " + a + " requires a path\n", ExitCode: 129}, nil
			}
			if args[i+1] == "" {
				return &ExecResult{Stderr: "fatal: empty path for " + a + "\n", ExitCode: 128}, nil
			}
			if a == "--git-dir" {
				gitdir = args[i+1]
			} else {
				worktree = args[i+1]
			}
			i += 2
			continue
		}
		if strings.HasPrefix(a, "--git-dir=") {
			gitdir = strings.TrimPrefix(a, "--git-dir=")
			if gitdir == "" {
				return &ExecResult{Stderr: "fatal: empty path for --git-dir\n", ExitCode: 128}, nil
			}
			i++
			continue
		}
		if a == "-C" {
			if i+1 >= len(args) {
				return &ExecResult{Stderr: "error: -C requires a directory\n", ExitCode: 128}, nil
			}
			cdir := args[i+1]
			if cdir == "" {
				i += 2
				continue
			}
			var err error
			resolved, err := ResolvePath(dir, cdir, false)
			if err != nil {
				return &ExecResult{ExitCode: 128, Stderr: "fatal: cannot change to '" + cdir + "': " + err.Error() + "\n"}, nil
			}
			raw := cdir
			if !filepath.IsAbs(raw) {
				raw = dir + string(filepath.Separator) + raw
			}
			if strings.Contains(cdir, "..") || finalLink(raw) {
				dir = resolved
			} else {
				dir = raw
			}
			i += 2
			continue
		}
		if a == "--no-advice" {
			noAdvice = true
		}
		if a == "--no-pager" || a == "-P" || a == "--paginate" || a == "-p" || a == "--no-optional-locks" || a == "--no-advice" {
			i++
			continue
		}
		break
	}
	args = args[i:]
	// safe.directory has command scope but is multi-valued. The ownership
	// check reads the ordered parameters before dispatch.
	if len(args) > 0 && args[0] != "config" {
		delete(overrides, "safe.directory")
	}
	if len(overrides) > 0 {
		ctx = WithConfigOverrides(ctx, overrides)
	}
	if len(args) == 0 {
		return &ExecResult{Stderr: "usage: " + CLIName + " <subcommand> [args...]\n", ExitCode: 2}, nil
	}
	if args[0] == "config" && len(args) > 1 && (args[1] == "--global" || args[1] == "--system") {
		return nativeConfig(ctx, dir, args[1:])
	}
	if os.Getenv("GIT_EXTERNAL_DIFF") != "" {
		switch args[0] {
		case "diff", "diff-files", "diff-index", "diff-tree", "show":
			var noExtDiff, quiet bool
			for _, a := range args[1:] {
				if a == "--" {
					break
				}
				switch a {
				case "--no-ext-diff":
					noExtDiff = true
				case "--ext-diff":
					noExtDiff = false
				case "--quiet":
					quiet = true
				}
			}
			if !noExtDiff && !(args[0] == "diff" && quiet && externalDiffUntrusted()) {
				return nil, ErrUnsupported
			}
		}
	}
	if tp := os.Getenv("GIT_TRACE_PACKET"); tp != "" && tp != "0" && !strings.EqualFold(tp, "false") {
		if slices.Contains([]string{"fetch", "push", "pull", "clone", "ls-remote"}, args[0]) {
			return nil, ErrUnsupported
		}
	}
	// Several handlers normalize operand paths before opening them. A linked
	// parent followed by .. would then name another file. Refuse before any
	// handler can write until that operand has a dedicated physical-path path.
	// Commit and log validate paths after their handlers have parsed options.
	if args[0] != "commit" && args[0] != "log" && args[0] != "init" {
		for _, arg := range args[1:] {
			path := arg
			if strings.HasPrefix(arg, "-") {
				if _, v, ok := strings.Cut(arg, "="); ok {
					path = v
				}
			}
			if result := linkedParentRefusal(dir, path); result != nil {
				return result, nil
			}
		}
	}
	if noAdvice && args[0] == "status" {
		ctx = WithConfigOverrides(ctx, map[string]string{"advice.statusHints": "false"})
	}
	// Git resolves all path-valued global options after applying every -C.
	// The command-line value wins over the corresponding environment value.
	if gitdir == "" {
		if value, set := os.LookupEnv("GIT_DIR"); set {
			if value == "" {
				return &ExecResult{ExitCode: 128, Stderr: "fatal: not a git repository: ''\n"}, nil
			}
			gitdir = value
		}
	}
	if worktree == "" {
		if value, set := os.LookupEnv("GIT_WORK_TREE"); set {
			if value == "" {
				return &ExecResult{ExitCode: 128, Stderr: "fatal: The empty string is not a valid path\n"}, nil
			}
			worktree = value
		}
	}
	selectedRepository := gitdir != "" || worktree != ""
	if selectedRepository {
		for _, key := range []string{"core.worktree", "core.bare"} {
			if _, ok := overrides[key]; ok {
				return &ExecResult{ExitCode: 128, Stderr: "fatal: native git cannot apply " + key + " with explicit repository selection\n"}, nil
			}
		}
		selected, err := selectExplicitRepository(ctx, dir, gitdir, worktree, args[0], args[1:])
		if err != nil {
			if res := ownershipResult(err); res != nil {
				return res, nil
			}
			message := err.Error()
			if os.Getenv("GIT_DIR") != "" && !strings.Contains(message, "GIT_DIR") {
				message += " (GIT_DIR)"
			}
			if os.Getenv("GIT_WORK_TREE") != "" && !strings.Contains(message, "GIT_WORK_TREE") {
				message += " (GIT_WORK_TREE)"
			}
			return &ExecResult{ExitCode: 128, Stderr: "fatal: " + refused("cannot apply --git-dir/--work-tree: "+message).Error() + "\n"}, nil
		}
		if selected != nil {
			return selected(ctx, args[1:])
		}
	}
	if args[0] != "clone" && args[0] != "init" {
		if err := checkRepositoryOwner(ctx, dir, false); err != nil {
			return &ExecResult{ExitCode: 128, Stderr: "fatal: " + err.Error() + "\n"}, nil
		}
	}
	// A confined read treats the repository as hostile data: every pointer it
	// carries must stay inside the workspace the gateway vetted (read_confine.go).
	if result := confineReadGuard(dir, args[0]); result != nil {
		return result, nil
	}
	if index := os.Getenv("GIT_INDEX_FILE"); index != "" {
		indexBase := dir
		if root, _, err := mainGitDir(dir); err == nil {
			indexBase = root
		}
		if _, err := ResolvePath(indexBase, index, true); err != nil {
			return &ExecResult{ExitCode: 128, Stderr: "fatal: " + err.Error() + "\n"}, nil
		}
	}
	if err := repositoryEnvironmentWithSelection(dir, args[0], selectedRepository, args[1:]...); err != nil {
		return &ExecResult{ExitCode: 128, Stderr: "fatal: " + err.Error() + "\n"}, nil
	}
	ctx = hookContext(ctx, dir, args[0])
	warn, err := commandHooks(ctx, dir, args[0], args[1:])
	if err != nil {
		return &ExecResult{ExitCode: 128, Stderr: "fatal: " + err.Error() + "\n"}, nil
	}
	h, ok := execHandlers[args[0]]
	if !ok {
		return nil, ErrUnsupported
	}
	res, err := h(ctx, dir, args[1:])
	if res := ownershipResult(err); res != nil {
		return res, nil
	}
	var conversion conversionError
	if errors.As(err, &conversion) {
		return &ExecResult{ExitCode: 128, Stderr: "fatal: " + conversion.Error() + "\n"}, nil
	}
	if hooks := commandRun(ctx); hooks != nil && hooks.started && errors.Is(err, ErrUnsupported) {
		res = &ExecResult{ExitCode: 128, Stderr: "fatal: cannot complete native git command after running repository hook\n"}
		err = nil
	}
	if hooks := commandRun(ctx); hooks != nil && res != nil {
		if args[0] == "checkout" || args[0] == "switch" || args[0] == "worktree" {
			res.Stderr += hooks.output.String()
		} else {
			res.Stderr = hooks.output.String() + res.Stderr
		}
	}
	if errors.Is(err, ErrUnsupported) && !errors.Is(err, errHostReads) {
		if read := hostReads(args); errors.Is(read, errHostReads) {
			err = read
		}
	}
	if (err != nil || res != nil && res.ExitCode != 0) && (args[0] == "status" || args[0] == "add" || args[0] == "commit") {
		if name := duplicateHeadPath(dir); name != "" {
			return &ExecResult{ExitCode: 128, Stderr: refused(fmt.Sprintf("fatal: HEAD contains duplicate tree entries for %q. Preserve your work and repair the duplicate entry before retrying", name)).Error() + "\n"}, nil
		}
	}
	var sub *errInSubmodule
	if errors.As(err, &sub) {
		return &ExecResult{ExitCode: 128, Stderr: fmt.Sprintf("fatal: Pathspec '%s' is in submodule '%s'\n", sub.path, sub.sub)}, nil
	}
	var conflict index.PathConflictError
	if errors.As(err, &conflict) {
		return &ExecResult{ExitCode: 128, Stderr: "fatal: " + err.Error() + "\n"}, nil
	}
	var lockErr *indexLockedError
	if errors.As(err, &lockErr) {
		return &ExecResult{ExitCode: 128, Stderr: fmt.Sprintf("fatal: Unable to create '%s.lock': File exists.\n\nAnother git process seems to be running in this repository, e.g.\nan editor opened by 'git commit'. Please make sure all processes\nare terminated then try again. If it still fails, a git process\nmay have crashed in this repository earlier:\nremove the file manually to continue.\n", lockErr.path)}, nil
	}
	if errors.Is(err, ErrUnsupported) || err != nil && strings.Contains(err.Error(), "nested repository") || res != nil && strings.Contains(res.Stderr, "nested repository") {
		switch args[0] {
		case "status", "diff", "add", "commit", "stash", "reset":
			if advice := legacyNestedAdvice(dir); advice != "" {
				msg := ""
				if err != nil {
					msg = err.Error()
				} else {
					msg = res.Stderr
				}
				return &ExecResult{ExitCode: 128, Stderr: strings.TrimRight(msg, "\n") + "\n" + advice}, nil
			}
		}
	}
	if err == nil && res != nil && res.ExitCode == 0 {
		res.Stderr += warn
	}
	return res, err
}

func linkedParentRefusal(dir, path string) *ExecResult {
	if !slices.Contains(strings.Split(filepath.ToSlash(path), "/"), "..") {
		return nil
	}
	physical, err := ResolvePath(dir, path, true)
	clean, cleanErr := ResolvePath(dir, filepath.Clean(path), true)
	if err != nil || cleanErr != nil || physical != clean {
		return &ExecResult{ExitCode: 128, Stderr: "fatal: cannot safely resolve linked parent in operand " + path + "\n"}
	}
	return nil
}

func finalLink(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Mode()&os.ModeSymlink != 0
}

func externalDiffUntrusted() bool {
	switch strings.ToLower(os.Getenv("GIT_EXTERNAL_DIFF_TRUST_EXIT_CODE")) {
	case "", "0", "false", "no", "off":
		return true
	default:
		return false
	}
}

// hostReads wraps the refusal of a reading form that a caller may leave to the
// host git; see WithHostReads.
func hostReads(args []string) error {
	switch args[0] {
	case "ls-remote":
		return errHostReads
	case "log":
		for _, arg := range args[1:] {
			if arg == "--" {
				break
			}
			if strings.HasPrefix(arg, "--format=") || strings.HasPrefix(arg, "--pretty=") {
				return errHostReads
			}
		}
	case "diff":
		var cached, nameOnly bool
		for _, arg := range args[1:] {
			if arg == "--" {
				break
			}
			if arg == "--cached" || arg == "--staged" {
				cached = true
			}
			if arg == "--name-only" {
				nameOnly = true
			}
		}
		if cached && nameOnly {
			return errHostReads
		}
	}
	return ErrUnsupported
}

// nativeInit implements `git init [-q | --quiet] [--bare] [-b <branch> | --initial-branch=<branch>] [--template=<dir>] [directory]`.
func nativeInit(ctx context.Context, dir string, args []string) (*ExecResult, error) {
	quiet := false
	bare := false
	initialBranch := ""
	var template string
	noTemplate := false
	var positional []string

	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "-q" || a == "--quiet":
			quiet = true
		case strings.HasPrefix(a, "--template="):
			template = strings.TrimPrefix(a, "--template=")
			noTemplate = template == ""
		case a == "--bare":
			bare = true
		case (a == "-b" || a == "--initial-branch") && i+1 < len(args):
			i++
			initialBranch = args[i]
		case strings.HasPrefix(a, "--initial-branch="):
			initialBranch = strings.TrimPrefix(a, "--initial-branch=")
		case strings.HasPrefix(a, "-"):
			return nil, ErrUnsupported
		default:
			positional = append(positional, a)
		}
	}

	if len(positional) > 1 {
		return nil, ErrUnsupported
	}

	target := dir
	if len(positional) == 1 {
		target = positional[0]
		if !filepath.IsAbs(target) {
			if dir != "" {
				target = dir + string(filepath.Separator) + target
			}
		}
	} else if target == "" {
		target = "."
	}
	target, err := ResolveCreationPath(dir, target, true)
	if err != nil {
		return &ExecResult{ExitCode: 128, Stderr: "fatal: " + err.Error() + "\n"}, nil
	}

	res, err := initWithContext(ctx, InitOptions{
		Path:          target,
		Quiet:         quiet,
		Bare:          bare,
		InitialBranch: initialBranch,
		NoTemplate:    noTemplate,
		TemplateDir:   template,
	})
	if err != nil {
		return nil, err
	}

	if quiet {
		return &ExecResult{Stdout: ""}, nil
	}
	return &ExecResult{Stdout: res.Message + "\n"}, nil
}

// nativePull delegates to the typed Pull (fetch + fast-forward with
// git-like up-to-date/ahead semantics). Failures — divergence, auth,
// network — return ErrUnsupported so callers with a host git can let
// it take over (it can do real merges); pure-Go callers see Pull's
// clear error by calling the typed API directly.
func nativePull(ctx context.Context, dir string, args []string) (*ExecResult, error) {
	var remote, branch string
	for _, a := range args {
		switch {
		case strings.HasPrefix(a, "-"):
			return nil, ErrUnsupported
		case remote == "":
			remote = a
		case branch == "":
			branch = a
		default:
			return nil, ErrUnsupported
		}
	}
	res, err := pull(ctx, PullOptions{RepoPath: dir, Remote: remote, Branch: branch})
	if denied := ownershipResult(err); denied != nil {
		return denied, nil
	}
	if refused, ok := unsafePathResult(err); ok {
		return refused, nil
	}
	if err != nil {
		return &ExecResult{ExitCode: 1, Stderr: err.Error() + "\n"}, nil
	}
	if h := commandRun(ctx); h != nil && strings.HasPrefix(res.Message, "Updating ") {
		h.run(ctx, "post-merge", nil, []string{"GIT_REFLOG_ACTION=" + strings.Join(append([]string{"pull"}, args...), " ")}, "0")
	}
	return &ExecResult{Stdout: res.Message + "\n", Stderr: res.Warnings}, nil
}

// nativeClone delegates to the typed Clone and preserves its refusal message.
func nativeClone(ctx context.Context, dir string, args []string) (*ExecResult, error) {
	opts := CloneOptions{}
	quiet := false
	dissociate := false
	type refDir struct {
		path   string
		ifAble bool
	}
	var refs []refDir
	rest := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		switch {
		case args[i] == "-q" || args[i] == "--quiet":
			quiet = true
		case args[i] == "--dissociate":
			dissociate = true
		case args[i] == "--reference" || args[i] == "--reference-if-able":
			if i+1 >= len(args) {
				return nil, ErrUnsupported
			}
			refs = append(refs, refDir{args[i+1], args[i] == "--reference-if-able"})
			i++
		case strings.HasPrefix(args[i], "--reference="):
			refs = append(refs, refDir{strings.TrimPrefix(args[i], "--reference="), false})
		case strings.HasPrefix(args[i], "--reference-if-able="):
			refs = append(refs, refDir{strings.TrimPrefix(args[i], "--reference-if-able="), true})
		case args[i] == "--depth" && i+1 < len(args):
			i++
			var n int
			if _, err := fmt.Sscanf(args[i], "%d", &n); err != nil || n <= 0 {
				return nil, ErrUnsupported
			}
			opts.Depth = n
		case args[i] == "--branch" || args[i] == "-b":
			if i+1 >= len(args) {
				return nil, ErrUnsupported
			}
			i++
			opts.Branch = args[i]
		case args[i] == "--no-checkout" || args[i] == "-n":
			opts.NoCheckout = true
		case args[i] == "--shared" || args[i] == "-s":
			opts.Shared = true
		case args[i] == "--single-branch":
			opts.SingleBranch = true
		case args[i] == "--local" || args[i] == "-l" || args[i] == "--no-hardlinks":
			// Local-path clone optimizations. Without --shared, go-git
			// copies objects into the new repo's own store (no hardlinks),
			// so these are effective no-ops — accept them so
			// `git clone --local --no-hardlinks <path>` (weave's workspace
			// allocation) doesn't fall back to host git.
		case strings.HasPrefix(args[i], "-"):
			return nil, ErrUnsupported
		default:
			rest = append(rest, args[i])
		}
	}
	if len(rest) == 0 || len(rest) > 2 {
		return nil, ErrUnsupported
	}
	opts.URL = bundleURLFromDir(dir, rest[0])
	var displayPath string
	if len(rest) == 2 {
		opts.Path = rest[1]
		displayPath = rest[1]
	} else {
		opts.Path = cloneDefaultPath(opts.URL)
		displayPath = opts.Path
	}
	if !filepath.IsAbs(opts.Path) {
		opts.Path = dir + string(filepath.Separator) + opts.Path
	}
	var pathErr error
	opts.Path, pathErr = ResolveCreationPath(dir, opts.Path, true)
	if pathErr != nil {
		return &ExecResult{ExitCode: 128, Stderr: "fatal: " + pathErr.Error() + "\n"}, nil
	}
	// Validate reference repositories before anything is created.
	var alternates []string
	var warn strings.Builder
	for _, r := range refs {
		objs, err := referenceObjects(dir, r.path)
		if err != nil {
			if r.ifAble {
				fmt.Fprintf(&warn, "warning: reference repository '%s' is not a local repository; skipped\n", r.path)
				continue
			}
			return nil, fmt.Errorf("fatal: reference repository '%s' is not a local repository", r.path)
		}
		if err := checkRepositoryOwner(ctx, filepath.Dir(objs), true); err != nil {
			return nil, err
		}
		alternates = append(alternates, objs)
	}
	res, err := cloneWithContext(ctx, dir, opts)
	if err != nil {
		return &ExecResult{ExitCode: 128, Stderr: "fatal: " + err.Error() + "\n"}, nil
	}
	// The clone above is a full one: every object is copied into the new
	// repository, so it is complete without the reference. Without
	// --dissociate we still record the reference in objects/info/alternates
	// as git does; with --dissociate the repository stays independent.
	if len(alternates) > 0 && !dissociate {
		if err := writeAlternates(opts.Path, alternates); err != nil {
			return nil, fmt.Errorf("fatal: cannot record reference: %w", err)
		}
	}
	out := &ExecResult{Stderr: warn.String() + res.Warnings}
	if !quiet {
		out.Stderr = fmt.Sprintf("Cloning into '%s'...\n", displayPath) + out.Stderr
	}
	out.ExitCode, err = cloneHook(ctx, opts)
	if err != nil {
		return nil, err
	}
	return out, nil
}

// referenceObjects returns the absolute objects directory of the local
// repository at ref (relative to dir), or an error if it is not one.
func referenceObjects(dir, ref string) (string, error) {
	if !filepath.IsAbs(ref) {
		ref = filepath.Join(dir, ref)
	}
	for _, c := range []string{filepath.Join(ref, "objects"), filepath.Join(ref, ".git", "objects")} {
		if st, err := os.Stat(c); err == nil && st.IsDir() {
			if _, err := os.Stat(filepath.Join(filepath.Dir(c), "HEAD")); err == nil {
				return filepath.Abs(c)
			}
		}
	}
	return "", fmt.Errorf("not a repository: %s", ref)
}

// writeAlternates appends objs to the repository's objects/info/alternates.
func writeAlternates(repo string, objs []string) error {
	gitDir := filepath.Join(repo, ".git")
	if st, err := os.Stat(gitDir); err != nil || !st.IsDir() {
		gitDir = repo // bare
	}
	info := filepath.Join(gitDir, "objects", "info")
	if err := os.MkdirAll(info, 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(info, "alternates"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.WriteString(strings.Join(objs, "\n") + "\n")
	return err
}

// relToRepoRoot resolves arg (relative to dir) into a path relative to
// the repository root. Both sides are symlink-resolved first: go-git
// reports the physical root, while callers often pass logical paths
// (macOS tempdirs live under /var → /private/var), and a naive
// filepath.Rel across that mismatch fabricates ../../ paths.
func relToRepoRoot(root, dir, arg string) string {
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return arg
	}
	if r, err := filepath.EvalSymlinks(absDir); err == nil {
		absDir = r
	}
	if r, err := filepath.EvalSymlinks(root); err == nil {
		root = r
	}
	rel, err := filepath.Rel(root, filepath.Join(absDir, arg))
	if err != nil {
		return arg
	}
	return rel
}

// Diagnose old malformed commits only on a failed command. Walking the actual
// tree entries retains duplicate names that a flattened tree map would lose.
func duplicateHeadPath(dir string) string {
	repo, err := openRepo(dir)
	if err != nil {
		return ""
	}
	ref, err := repo.Head()
	if err != nil {
		return ""
	}
	tree, err := resolveTree(repo, ref.Hash())
	if err != nil {
		return ""
	}
	walker := object.NewTreeWalker(tree, true, nil)
	defer walker.Close()
	seen := map[string]bool{}
	for {
		name, _, err := walker.Next()
		if err != nil {
			return ""
		}
		if seen[name] {
			return name
		}
		seen[name] = true
	}
}

func cloneHook(ctx context.Context, opts CloneOptions) (int, error) {
	if h := commandRun(ctx); h.exists("post-checkout") && !opts.NoCheckout {
		r, e := openRepo(h.root)
		if e != nil {
			return 0, e
		}
		if head, e := r.Head(); e == nil {
			h.dir = h.root
			return h.run(ctx, "post-checkout", nil, nil, plumbing.ZeroHash.String(), head.Hash().String(), "1"), nil
		}
	}
	return 0, nil
}
