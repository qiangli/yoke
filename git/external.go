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
// unrouted verb fails loud (128), never silently. Only credential fill supplies
// stdin, to consult a configured helper after an HTTPS challenge.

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

// errCompatibilityFallback marks documented forms whose native handler
// cannot reproduce host Git behavior for this invocation.
var errCompatibilityFallback = fmt.Errorf("git: host compatibility required: %w", ErrUnsupported)

// ErrNeedsExternal wraps ErrUnsupported with the actionable hint that
// the verb or flag combination is outside the native engine and a host
// git is reachable only via --external=true.
func ErrNeedsExternal(args []string) error {
	return fmt.Errorf("git %s is not served by the native git engine; retry with --external=true to run it on a host git: %w",
		strings.Join(args, " "), ErrUnsupported)
}

// ExecOrExternal is the door contract in one call: the native engine
// first. The verbatim argv goes to host Git for compatibility fallbacks,
// or for any unsupported form when external is true.
func ExecOrExternal(ctx context.Context, dir string, args []string, external bool) (*ExecResult, error) {
	if external {
		return RunExternal(ctx, dir, args)
	}
	res, err := Exec(ctx, dir, args)
	if errors.Is(err, errCompatibilityFallback) {
		return runHost(ctx, dir, args)
	}
	if errors.Is(err, ErrUnsupported) {
		return nil, ErrNeedsExternal(args)
	}
	return res, err
}

func runHost(ctx context.Context, dir string, args []string) (*ExecResult, error) {
	return runHostInput(ctx, dir, args, nil)
}

func runHostInput(ctx context.Context, dir string, args []string, input io.Reader) (*ExecResult, error) {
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
	cmd := exec.CommandContext(ctx, path, args...)
	if dir != "" {
		cmd.Dir = dir
	}
	cmd.Env = withEnv(os.Environ(), HostFallbackEnv, path)
	if input != nil {
		cmd.Stdin = input
		cmd.Env = withEnv(cmd.Env, "GIT_TERMINAL_PROMPT", "0")
		cmd.Env = withEnv(cmd.Env, "GIT_ASKPASS", "")
		cmd.Env = withEnv(cmd.Env, "SSH_ASKPASS", "")
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if rerr := cmd.Run(); rerr != nil {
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

func gitInvocation(args []string) string {
	if len(args) == 0 {
		return "git"
	}
	return "git " + strings.Join(args, " ")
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

// RunChecked runs argv through RunExternal and maps a non-zero exit to
// a Go error carrying the verb, code and stderr tail, so migrated call
// sites keep their `if err != nil` shapes. Stdout comes back on success.
func RunChecked(ctx context.Context, dir string, args []string) (string, error) {
	res, err := RunExternal(ctx, dir, args)
	if err != nil {
		return "", err
	}
	if res.ExitCode != 0 {
		msg := strings.TrimSpace(res.Stderr)
		if msg == "" {
			msg = strings.TrimSpace(res.Stdout)
		}
		return "", fmt.Errorf("git %s: exit status %d: %s", strings.Join(args, " "), res.ExitCode, msg)
	}
	return res.Stdout, nil
}
