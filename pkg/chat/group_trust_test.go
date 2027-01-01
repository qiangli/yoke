//go:build !windows

package chat

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/fleet"
)

func TestNoTrustOneShotSkipsPreseedAndStopsPermission(t *testing.T) {
	pinCatalog(t)
	isolateRoom(t)
	home := shortTempDir(t)
	setTestHome(t, home)
	t.Setenv("BASHY_FORCE_AGENT_SHELL", "0")
	t.Setenv("BASHY_CHAT_INBOX", "off")
	t.Setenv("BASHY_NO_COACH", "1")
	t.Setenv("BASHY_ACP", "0")
	t.Setenv("CLAUDE_CONFIG_DIR", "")

	binDir := t.TempDir()
	bin := filepath.Join(binDir, "faketrust")
	script := `#!/bin/sh
case "${FAKE_PROMPT_MODE:-ok}" in
  trust)
    echo "PROMPTED" >> "$FAKE_TRACE"
    printf 'Quick safety check: Do you trust the files in /private/secret-chat-trust?\r\n  1. Yes, I trust this folder\r\n❯ 2. No, exit\r\n'
    key=$(dd bs=1 count=1 2>/dev/null || true)
    if [ -n "$key" ]; then
      echo "ACCEPTED:$key" >> "$FAKE_TRACE"
    fi
    exit 0
    ;;
  approval)
    echo "PROMPTED" >> "$FAKE_TRACE"
    printf 'Do you want to allow running /private/secret-cmd?\r\n  1. Allow once\r\n  2. Always allow\r\n  3. Deny\r\n' >&2
    key=$(dd bs=1 count=1 2>/dev/null || true)
    if [ -n "$key" ]; then
      echo "ACCEPTED:$key" >> "$FAKE_TRACE"
    fi
    exit 0
    ;;
  blocked_tool_json)
    printf '{"type":"assistant","message":{"content":[{"type":"tool_use","id":"tu1","name":"Write","input":{"file_path":"blocked.txt"}}]},"session_id":"s1"}\n'
    printf '{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"tu1","is_error":true,"content":"Error: Write is disallowed; do you want to allow this tool? Allow once is unavailable in read-only mode"}]},"session_id":"s1"}\n'
    printf '{"type":"assistant","message":{"content":[{"type":"text","text":"Cannot create files in read-only mode; answering with text only."}]},"session_id":"s1"}\n'
    printf '{"type":"result","subtype":"success","is_error":false,"permission_denials":[{"tool_name":"Write"}],"session_id":"s1"}\n'
    exit 0
    ;;
  blocked_tool_stderr)
    printf 'Tool write_file blocked: requires permission (do you want to allow? denied by read-only settings)\n' >&2
    printf 'Valid answer despite blocked tool call.\n'
    exit 0
    ;;
  *)
    printf 'clean answer\n'
    ;;
esac
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	tool := fleet.Tool{
		Name: "faketrust",
		Kind: fleet.ToolKindCLI,
		CLI: fleet.ToolCLI{
			Binary: bin,
			Launch: fleet.ToolLaunch{
				Exec:         "faketrust -p {prompt}",
				SteerExec:    "faketrust",
				TrustPreseed: ".claude.json",
				TrustClear:   "say:1",
				SupportsSay:  true,
			},
		},
	}
	if err := newCatalog().SaveTool(tool); err != nil {
		t.Fatal(err)
	}
	if err := fleet.New().SaveTool(tool); err != nil {
		t.Fatal(err)
	}

	claudeJSON := filepath.Join(home, ".claude.json")

	t.Run("oneshot pipe NoTrust stops trust prompt and invokes diagnostic test hook", func(t *testing.T) {
		trace := filepath.Join(t.TempDir(), "trace")
		t.Setenv("FAKE_TRACE", trace)
		t.Setenv("FAKE_PROMPT_MODE", "trust")
		work := t.TempDir()

		var hookMu sync.Mutex
		var hookStream, hookTail string
		restore := SetPermissionPromptTestHook(func(stream, tail string) {
			hookMu.Lock()
			hookStream, hookTail = stream, tail
			hookMu.Unlock()
		})
		defer restore()

		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		res, err := Invoke(ctx, Options{
			Agent:       "faketrust",
			Instruction: "test",
			Full:        true,
			Cwd:         work,
			PTY:         false,
			ReadOnly:    true,
			NoTrust:     true,
		}, nil)
		if !errors.Is(err, ErrPermissionRequired) {
			t.Fatalf("Invoke err = %v, want ErrPermissionRequired", err)
		}
		if res.Output != "" {
			t.Errorf("Invoke output = %q, want empty without sensitive prompt text", res.Output)
		}
		if _, statErr := os.Stat(claudeJSON); !os.IsNotExist(statErr) {
			t.Errorf(".claude.json was created under NoTrust: %v", statErr)
		}
		b, readErr := os.ReadFile(trace)
		if readErr != nil || !strings.Contains(string(b), "PROMPTED") {
			t.Fatalf("trust stand-in trace = %q (err=%v), want PROMPTED", string(b), readErr)
		}
		if strings.Contains(string(b), "ACCEPTED") {
			t.Errorf("trust prompt was auto-accepted: trace=%q", string(b))
		}
		hookMu.Lock()
		gotStream, gotTail := hookStream, hookTail
		hookMu.Unlock()
		if gotStream != "stdout" || !strings.Contains(gotTail, "secret-chat-trust") {
			t.Errorf("diagnostic test hook got stream=%q tail=%q, want stdout with synthetic prompt", gotStream, gotTail)
		}
	})

	t.Run("oneshot pipe NoTrust stops stderr approval menu", func(t *testing.T) {
		trace := filepath.Join(t.TempDir(), "trace")
		t.Setenv("FAKE_TRACE", trace)
		t.Setenv("FAKE_PROMPT_MODE", "approval")
		work := t.TempDir()

		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		res, err := Invoke(ctx, Options{
			Agent:       "faketrust",
			Instruction: "test",
			Full:        true,
			Cwd:         work,
			PTY:         false,
			ReadOnly:    true,
			NoTrust:     true,
		}, nil)
		if !errors.Is(err, ErrPermissionRequired) {
			t.Fatalf("Invoke err = %v, want ErrPermissionRequired", err)
		}
		if res.Output != "" {
			t.Errorf("Invoke output = %q, want empty", res.Output)
		}
		b, readErr := os.ReadFile(trace)
		if readErr != nil || !strings.Contains(string(b), "PROMPTED") || strings.Contains(string(b), "ACCEPTED") {
			t.Fatalf("approval trace = %q (err=%v), want PROMPTED without ACCEPTED", string(b), readErr)
		}
	})

	t.Run("oneshot PTY NoTrust skips preseed and stops trust prompt", func(t *testing.T) {
		trace := filepath.Join(t.TempDir(), "trace")
		t.Setenv("FAKE_TRACE", trace)
		t.Setenv("FAKE_PROMPT_MODE", "trust")
		work := t.TempDir()
		sock := filepath.Join(home, "oneshot-trust.sock")

		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		res, err := Invoke(ctx, Options{
			Agent:       "faketrust",
			Instruction: "test",
			Full:        true,
			Cwd:         work,
			PTY:         true,
			CtlSock:     sock,
			ReadOnly:    true,
			NoTrust:     true,
		}, nil)
		if !errors.Is(err, ErrPermissionRequired) {
			t.Fatalf("Invoke err = %v, want ErrPermissionRequired", err)
		}
		if res.Output != "" {
			t.Errorf("Invoke output = %q, want empty", res.Output)
		}
		if _, statErr := os.Stat(claudeJSON); !os.IsNotExist(statErr) {
			t.Errorf(".claude.json was created under NoTrust: %v", statErr)
		}
	})

	t.Run("blocked tool invocation in stream-json does not discard valid answer", func(t *testing.T) {
		t.Setenv("FAKE_PROMPT_MODE", "blocked_tool_json")
		work := t.TempDir()

		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		res, err := Invoke(ctx, Options{
			Agent:       "faketrust",
			Instruction: "create a file",
			Full:        true,
			Cwd:         work,
			PTY:         false,
			ReadOnly:    true,
			NoTrust:     true,
		}, nil)
		if err != nil {
			t.Fatalf("blocked tool in JSON stream must not fail turn: err=%v out=%q", err, res.Output)
		}
		if !strings.Contains(res.Output, "Cannot create files in read-only mode; answering with text only.") {
			t.Errorf("valid answer lost: out=%q", res.Output)
		}
	})

	t.Run("blocked tool notice on stderr does not discard valid answer", func(t *testing.T) {
		t.Setenv("FAKE_PROMPT_MODE", "blocked_tool_stderr")
		work := t.TempDir()

		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		res, err := Invoke(ctx, Options{
			Agent:       "faketrust",
			Instruction: "create a file",
			Full:        true,
			Cwd:         work,
			PTY:         false,
			ReadOnly:    true,
			NoTrust:     true,
		}, nil)
		if err != nil {
			t.Fatalf("blocked tool notice on stderr must not fail turn: err=%v out=%q", err, res.Output)
		}
		if !strings.Contains(res.Output, "Valid answer despite blocked tool call.") {
			t.Errorf("valid answer lost: out=%q", res.Output)
		}
	})

	t.Run("default NoTrust=false retains trust preseed", func(t *testing.T) {
		t.Setenv("FAKE_PROMPT_MODE", "ok")
		work := t.TempDir()
		sock := filepath.Join(home, "oneshot-default.sock")

		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		res, err := Invoke(ctx, Options{
			Agent:       "faketrust",
			Instruction: "test",
			Full:        true,
			Cwd:         work,
			PTY:         true,
			CtlSock:     sock,
			ReadOnly:    true,
			NoTrust:     false,
		}, nil)
		if err != nil {
			t.Fatalf("Invoke default err = %v (out=%q)", err, res.Output)
		}
		b, err := os.ReadFile(claudeJSON)
		if err != nil {
			t.Fatalf("expected .claude.json preseed when NoTrust=false: %v", err)
		}
		if !strings.Contains(string(b), "hasTrustDialogAccepted") {
			t.Errorf(".claude.json missing trust entry: %s", string(b))
		}
	})
}
