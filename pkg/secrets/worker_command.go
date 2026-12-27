package secrets

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// NativeAgentCredentialNames returns the environment sign-in contract for
// known bare vendor CLIs.
func NativeAgentCredentialNames(tool string) []string {
	switch strings.TrimSuffix(strings.ToLower(filepath.Base(tool)), ".exe") {
	case "claude":
		return []string{"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN"}
	case "codex":
		return []string{"CODEX_API_KEY", "OPENAI_API_KEY"}
	case "agy":
		return []string{"GEMINI_API_KEY", "GOOGLE_API_KEY"}
	}
	return nil
}

// WorkerCommand builds a command with the worker environment and a resolved
// provider credential contract. The caller controls where notices are written.
func WorkerCommand(ctx context.Context, program string, args []string, identity string, names []string, aliases map[string][]string) *exec.Cmd {
	parent := os.Environ()
	cmd := exec.CommandContext(ctx, program, args...)
	cmd.Env = WorkerEnv(identity, parent, parent, names, aliases, os.Stderr)
	return cmd
}

// BareWorkerCommand is for configurable completers without a model binding.
func BareWorkerCommand(ctx context.Context, program string, args ...string) *exec.Cmd {
	return WorkerCommand(ctx, program, args, "", NativeAgentCredentialNames(program), nil)
}
