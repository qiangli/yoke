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
	"regexp"
	"runtime"
	"strings"
)

// HostFallbackEnv marks child processes spawned by runHost so a PATH git
// shim that delegates back into bashy/yoke git fails fast with exit 128
// instead of recursing until the host process limit is exhausted.
const HostFallbackEnv = "BASHY_GIT_HOST_FALLBACK"

// currentExecutable resolves the running binary; tests may override it when
// platform symlink privileges are unavailable.
var currentExecutable = os.Executable

// This file is the "one door" for host git (sprint 252, S252.6): every
// production call site that shells out to a system git binary comes
// through here, never a raw exec.Command, so the set of external-git
// users is enumerable with one grep.
//
// Two entries, one contract each:
//
//   - Exec is native-only: anything unrouted or unflagged returns
//     ErrUnsupported, never touching the host.
//   - RunExternal is external-capable: it runs the native tier first
//     and replays the verbatim argv against the host git binary ONLY on
//     ErrUnsupported. Callers that know they need the host (ls-remote,
//     auth-URL pushes) still come here — they get native automatically
//     the day those verbs route, with no call-site change.
//
// Both preserve exit codes in ExecResult. A missing host binary with an
// unrouted verb fails loud (128), never silently.

// RunExternal runs a git argv through the native tier, falling back to
// the host git binary with the verbatim argv on ErrUnsupported.
// Environment passes through (GIT_*, SSH, credential helpers all work).
func RunExternal(ctx context.Context, dir string, args []string) (*ExecResult, error) {
	res, err := Exec(ctx, dir, args)
	if err == nil {
		return res, nil
	}
	if !errors.Is(err, ErrUnsupported) {
		return nil, err
	}
	return runHost(ctx, dir, args)
}

// Only unsupported forms are eligible for an explicit retry. A safety
// refusal (for example a disallowed hook) must never trigger that retry.
type unsupportedForm struct{ error }

func (unsupportedForm) Unwrap() error { return ErrUnsupported }

// IsUnsupportedForm distinguishes a formatted refusal (possibly with advice)
// from a handler error wrapping the bare sentinel.
func IsUnsupportedForm(err error) bool {
	var form unsupportedForm
	return errors.As(err, &form)
}

// HostRestricted reports whether the current call must stay native.
func HostRestricted() bool { return activeHostFallback() != "" }

func refused(reason string) error {
	return errors.New(reason + "; nothing was changed")
}

// ErrNeedsExternal retains its original API for callers of ExecOrExternal.
// Report the verb and option names only. Operands, config assignments and
// attached values can contain credentials.
func ErrNeedsExternal(args []string) error {
	names := []string{"git"}
	haveVerb := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			break
		}
		if !strings.HasPrefix(arg, "-") {
			if !haveVerb {
				names = append(names, hideSignIn(arg))
				haveVerb = true
			}
			continue
		}
		name, _, attached := strings.Cut(arg, "=")
		if !attached {
			switch name {
			case "--password", "--username", "--ssh-key", "--ssh-key-pass":
				i++
			case "-c", "-C", "--git-dir", "--work-tree":
				if !haveVerb {
					i++
				}
			}
		}
		if !strings.HasPrefix(name, "--") && len(name) > 2 {
			name = name[:2]
		}
		names = append(names, hideSignIn(name))
	}
	return unsupportedForm{refused(strings.Join(names, " ") + " is not served by bashy git")}
}

// errHostReads marks a form of log, diff --cached --name-only or ls-remote that
// the native engine does not serve.
var errHostReads = fmt.Errorf("git: a reading form for the host git: %w", ErrUnsupported)

type hostReadsKey struct{}

// WithHostReads lets ExecOrExternal run the reading forms that the engine does
// not serve (more of log, diff --cached --name-only and ls-remote) on the host
// git, without --external. The host git can start programs that the settings of
// a repository name: a caller that limits what a run may do must not ask for it.
func WithHostReads(ctx context.Context) context.Context {
	return context.WithValue(ctx, hostReadsKey{}, true)
}

// ExecOrExternal is the door contract in one call: the native engine
// first. Unsupported forms require the caller to explicitly enable host Git.
func ExecOrExternal(ctx context.Context, dir string, args []string, external bool) (*ExecResult, error) {
	if external {
		return RunExternal(ctx, dir, args)
	}
	res, err := Exec(ctx, dir, args)
	if errors.Is(err, errHostReads) && ctx.Value(hostReadsKey{}) != nil && activeHostFallback() == "" {
		if path, e := exec.LookPath("git"); e == nil {
			if self, _ := currentExecutable(); !isSameExecutable(self, path) {
				return runHost(ctx, dir, args)
			}
		}
	}
	if errors.Is(err, ErrUnsupported) {
		return nil, ErrNeedsExternal(args)
	}
	return res, err
}

func runHost(ctx context.Context, dir string, args []string) (*ExecResult, error) {
	self, _ := currentExecutable()
	if marker := activeHostFallback(); marker != "" {
		return &ExecResult{
			Stderr: fmt.Sprintf(
				"git: %q needs host Git, but host-git fallback (%s=%s) re-entered %s (git on PATH delegates back here); put a real git first on PATH, or use a native form\n",
				gitInvocation(args), HostFallbackEnv, marker, fallbackTargetName(self),
			),
			ExitCode: 128,
		}, nil
	}
	path, lerr := exec.LookPath("git")
	if lerr != nil {
		return &ExecResult{
			Stderr:   fmt.Sprintf("git: %q needs host Git but no git binary is on PATH; add its directory to PATH and retry git %s\n", firstArg(args), firstArg(args)),
			ExitCode: 128,
		}, nil
	}
	if isSameExecutable(self, path) {
		return &ExecResult{
			Stderr: fmt.Sprintf(
				"git: %q needs host Git, but git on PATH (%s) resolves to the running %s executable (recursive host-git fallback refused); put a real git first on PATH, or use a native form\n",
				gitInvocation(args), path, fallbackExecutableName(self),
			),
			ExitCode: 128,
		}, nil
	}
	if ctx.Value(internalGitKey{}) != nil {
		args = append([]string{"-c", "core.hooksPath=" + os.DevNull}, args...)
	}
	cmd := exec.CommandContext(ctx, path, args...)
	if dir != "" {
		cmd.Dir = dir
	}
	cmd.Env = withEnv(os.Environ(), HostFallbackEnv, path)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	rerr := cmd.Run()
	if rerr != nil {
		var exitErr *exec.ExitError
		if errors.As(rerr, &exitErr) {
			return &ExecResult{Stdout: stdout.String(), Stderr: stderr.String(), ExitCode: exitErr.ExitCode()}, nil
		}
		return nil, rerr
	}
	return &ExecResult{Stdout: stdout.String(), Stderr: stderr.String()}, nil
}

func activeHostFallback() string {
	v := strings.TrimSpace(os.Getenv(HostFallbackEnv))
	switch strings.ToLower(v) {
	case "", "0", "false", "no", "off":
		return ""
	default:
		return v
	}
}

func isSameExecutable(self, candidate string) bool {
	if self == "" || candidate == "" {
		return false
	}
	selfInfo, selfErr := os.Stat(self)
	candInfo, candErr := os.Stat(candidate)
	if selfErr == nil && candErr == nil && os.SameFile(selfInfo, candInfo) {
		return true
	}
	selfReal, err1 := filepath.EvalSymlinks(self)
	candReal, err2 := filepath.EvalSymlinks(candidate)
	if err1 != nil || err2 != nil {
		return false
	}
	abs1, err1 := filepath.Abs(selfReal)
	abs2, err2 := filepath.Abs(candReal)
	if err1 != nil || err2 != nil {
		return false
	}
	if runtime.GOOS == "windows" {
		return strings.EqualFold(abs1, abs2)
	}
	return abs1 == abs2
}

func withEnv(env []string, key, value string) []string {
	out := make([]string, 0, len(env)+1)
	for _, kv := range env {
		k, _, ok := strings.Cut(kv, "=")
		if ok && strings.EqualFold(k, key) {
			continue
		}
		out = append(out, kv)
	}
	return append(out, key+"="+value)
}

var signInInURL = regexp.MustCompile(`(://)[^/@\s'"]+@`)

// hideSignIn drops what stands before the host in every URL of a message: a
// caller may push to a URL that holds a token.
func hideSignIn(s string) string { return signInInURL.ReplaceAllString(s, "${1}***@") }

func gitInvocation(args []string) string {
	if len(args) == 0 {
		return "git"
	}
	return hideSignIn("git " + strings.Join(args, " "))
}

func fallbackTargetName(self string) string {
	if CLIName != "" && CLIName != "git" {
		return CLIName
	}
	return fallbackExecutableName(self)
}

func fallbackExecutableName(self string) string {
	if CLIName != "" && CLIName != "git" {
		if fields := strings.Fields(CLIName); len(fields) > 0 {
			return fields[0]
		}
	}
	base := filepath.Base(self)
	if runtime.GOOS == "windows" && len(base) > 4 && strings.EqualFold(base[len(base)-4:], ".exe") {
		base = base[:len(base)-4]
	}
	if base != "" && base != "." && base != string(filepath.Separator) {
		return base
	}
	return "bashy"
}

func firstArg(args []string) string {
	if len(args) > 0 {
		return args[0]
	}
	return "(no subcommand)"
}

// ForwardResult replays a captured result onto streams and maps failure
// to a Go error, so call sites that used to wire a subprocess's Stdout/
// Stderr live keep their output shape across the migration.
func ForwardResult(stdout, stderr io.Writer, args []string, res *ExecResult, runErr error) error {
	if res != nil {
		if res.Stdout != "" {
			fmt.Fprint(stdout, res.Stdout)
		}
		if res.Stderr != "" {
			fmt.Fprint(stderr, res.Stderr)
		}
	}
	if runErr != nil {
		return runErr
	}
	if res != nil && res.ExitCode != 0 {
		return fmt.Errorf("git %s: exit status %d", strings.Join(args, " "), res.ExitCode)
	}
	return nil
}

// RunChecked runs native argv and maps a non-zero exit to
// a Go error carrying the verb, code and stderr tail, so migrated call
// sites keep their `if err != nil` shapes. Stdout comes back on success.
func RunChecked(ctx context.Context, dir string, args []string) (string, error) {
	res, err := ExecOrExternal(context.WithValue(ctx, internalGitKey{}, true), dir, args, false)
	return checked(args, res, err)
}

// RunCheckedExternal is RunChecked for a caller that allows the host git to
// run what the native engine does not serve.
func RunCheckedExternal(ctx context.Context, dir string, args []string) (string, error) {
	res, err := ExecOrExternal(context.WithValue(ctx, internalGitKey{}, true), dir, args, true)
	return checked(args, res, err)
}

// Internal library operations suppress repository hooks in both the native
// engine and a host git selected by RunCheckedExternal. Weave uses its own
// scope-aware runner for user checkout operations.
type internalGitKey struct{}

// RunInternalExternal preserves both output streams for internal callers
// that allow host fallback. Neither engine should run repository hooks.
func RunInternalExternal(ctx context.Context, dir string, args []string) (*ExecResult, error) {
	return RunExternal(context.WithValue(ctx, internalGitKey{}, true), dir, args)
}

func checked(args []string, res *ExecResult, err error) (string, error) {
	if err != nil {
		return "", err
	}
	if res.ExitCode != 0 {
		msg := strings.TrimSpace(res.Stderr)
		if msg == "" {
			msg = strings.TrimSpace(res.Stdout)
		}
		return "", errors.New(hideSignIn(fmt.Sprintf("%s: exit status %d: %s", gitInvocation(args), res.ExitCode, msg)))
	}
	return res.Stdout, nil
}
