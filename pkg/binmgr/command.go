package binmgr

import (
	"context"
	"os/exec"
	"sync/atomic"
)

type commandStartedKey struct{}

// WithCommandStarted returns a child context and a probe that reports whether
// Command has been called with a context derived from it. Callers use this
// on Unix to distinguish a SIGTERM that arrived while downloading a tool
// (cancel immediately) from one that arrived after the tool command was
// created (let the process group deliver SIGTERM directly to the tool).
func WithCommandStarted(ctx context.Context) (context.Context, func() bool) {
	if ctx == nil {
		ctx = context.Background()
	}
	var started atomic.Bool
	return context.WithValue(ctx, commandStartedKey{}, &started), started.Load
}

// Command is the one way to run a binmgr-managed tool: exec.CommandContext
// with the pre-run adaptation every managed tool gets. Front doors call it
// instead of exec.Command for a binary binmgr provisioned, so a change here
// reaches all of them.
//
// The adaptation is per OS (prepare_windows.go, prepare_other.go): on Windows
// the shell's POSIX drive paths ("/c/Users/x", "--dir=/c/x") become native
// ("C:\Users\x"), which a native tool cannot otherwise read; Linux and macOS
// need none. Only managed tools get it; the shell's own spelling is unchanged
// everywhere else (Bash# relies on it).
func Command(ctx context.Context, bin string, args ...string) *exec.Cmd {
	if ctx == nil {
		ctx = context.Background()
	}
	if started, ok := ctx.Value(commandStartedKey{}).(*atomic.Bool); ok && started != nil {
		started.Store(true)
	}
	cmd := exec.CommandContext(ctx, bin, PrepareArgs(args)...)
	configureCancel(cmd)
	return cmd
}
