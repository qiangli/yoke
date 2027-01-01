//go:build !windows

package chat

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/acp"
	"github.com/qiangli/yoke/pkg/agentlaunch"
	"github.com/qiangli/yoke/pkg/fleet"
)

func TestNoTrustSkipsPreseedAndStopsPermissionPTY(t *testing.T) {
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
stty -echo -icanon min 1 time 0 2>/dev/null || true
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
    printf 'Do you want to allow running /private/secret-cmd?\r\n  1. Allow once\r\n  2. Always allow\r\n  3. Deny\r\n'
    key=$(dd bs=1 count=1 2>/dev/null || true)
    if [ -n "$key" ]; then
      echo "ACCEPTED:$key" >> "$FAKE_TRACE"
    fi
    exit 0
    ;;
  *)
    printf 'ready\r\n'
    if [ "${1:-}" != "-p" ]; then
      IFS= read -r _line || true
    fi
    printf 'clean answer\r\n'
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
	// Save into both the pinned catalog and the host catalog used by agentctl.ProfileFor.
	if err := newCatalog().SaveTool(tool); err != nil {
		t.Fatal(err)
	}
	if err := fleet.New().SaveTool(tool); err != nil {
		t.Fatal(err)
	}

	claudeJSON := filepath.Join(home, ".claude.json")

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
		if strings.Contains(res.Output, "secret-chat-trust") || res.Output != "" {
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
	})

	t.Run("session PTY NoTrust skips preseed and stops approval prompt", func(t *testing.T) {
		trace := filepath.Join(t.TempDir(), "trace")
		t.Setenv("FAKE_TRACE", trace)
		t.Setenv("FAKE_PROMPT_MODE", "approval")
		work := t.TempDir()

		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		s, err := Start(ctx, "faketrust", SessionOptions{
			RoomID:          "room-test",
			Prompt:          "hello",
			Cwd:             work,
			ReadOnly:        true,
			NoTrust:         true,
			OpeningSendOnce: true,
		})
		if err == nil && s != nil {
			defer s.Close()
			err = s.WaitIdle(ctx, 5*time.Second)
		}
		if !errors.Is(err, ErrPermissionRequired) {
			t.Fatalf("Start/WaitIdle err = %v, want ErrPermissionRequired", err)
		}
		if _, statErr := os.Stat(claudeJSON); !os.IsNotExist(statErr) {
			t.Errorf(".claude.json was created under NoTrust: %v", statErr)
		}
		b, readErr := os.ReadFile(trace)
		if readErr != nil || !strings.Contains(string(b), "PROMPTED") {
			t.Fatalf("approval stand-in trace = %q (err=%v), want PROMPTED", string(b), readErr)
		}
		if strings.Contains(string(b), "ACCEPTED") {
			t.Errorf("approval prompt was auto-accepted: trace=%q", string(b))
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

func TestACPNoTrustSkipsPreseedAndStopsPermission(t *testing.T) {
	// 1. Handler-level check: with noTrust=true, NO permission request is ever
	// auto-approved — even read/search under auto mode — and the driver marks
	// the turn permission-blocked.
	for _, kind := range []string{"read", "search", "edit", "execute", "delete", ""} {
		drv := &acpDriver{ctx: context.Background(), end: make(chan acpTurn, 1)}
		drv.beginLocked()
		h := newACPHandler(drv, "auto")
		h.readOnly = true
		h.noTrust = true
		req := acp.PermissionRequest{
			ToolCall: acp.ToolCall{ID: "tc-1", Kind: kind, Title: "test"},
			Options: []acp.PermissionOption{
				{ID: "yes", Kind: acp.PermissionAllowOnce},
				{ID: "no", Kind: acp.PermissionRejectOnce},
			},
		}
		resp, err := h.RequestPermission(context.Background(), req)
		if err != nil {
			t.Fatalf("kind %q: unexpected err %v", kind, err)
		}
		if !resp.Cancelled || resp.OptionID != "" {
			t.Errorf("kind %q: resp = %+v, want Cancelled=true without selecting any option", kind, resp)
		}
		drv.mu.Lock()
		blocked := drv.permBlocked
		drv.mu.Unlock()
		if !blocked {
			t.Errorf("kind %q: expected driver.permBlocked=true", kind)
		}
	}

	// 2. End-to-end synthetic ACP subprocess check: NoTrust=true skips
	// ApplyTrustPreseed in startACPSession, while NoTrust=false keeps it.
	pinACPCatalog(t)
	t.Setenv(agentlaunch.ACPEnv, "1")

	tool, ok := newCatalog().Tool("fakeacp")
	if !ok {
		t.Fatal("fakeacp missing")
	}
	tool.CLI.Launch.TrustPreseed = "opencode.json"
	if err := newCatalog().SaveTool(tool); err != nil {
		t.Fatal(err)
	}
	if err := fleet.New().SaveTool(tool); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	noTrustWork := t.TempDir()
	s1, err := Start(ctx, "fakeacp", SessionOptions{
		RoomID:   "group-room-1",
		Prompt:   "hello",
		Cwd:      noTrustWork,
		ReadOnly: true,
		NoTrust:  true,
	})
	if err != nil {
		t.Fatalf("Start ACP NoTrust=true: %v", err)
	}
	if err := s1.WaitIdle(ctx, 5*time.Second); err != nil {
		s1.Close()
		t.Fatalf("WaitIdle ACP NoTrust=true: %v", err)
	}
	s1.Close()
	if _, err := os.Stat(filepath.Join(noTrustWork, "opencode.json")); !os.IsNotExist(err) {
		t.Errorf("ACP NoTrust=true created opencode.json: %v", err)
	}

	defaultWork := t.TempDir()
	s2, err := Start(ctx, "fakeacp", SessionOptions{
		Prompt:   "hello",
		Cwd:      defaultWork,
		ReadOnly: true,
		NoTrust:  false,
	})
	if err != nil {
		t.Fatalf("Start ACP NoTrust=false: %v", err)
	}
	if err := s2.WaitIdle(ctx, 5*time.Second); err != nil {
		s2.Close()
		t.Fatalf("WaitIdle ACP NoTrust=false: %v", err)
	}
	s2.Close()
	if _, err := os.Stat(filepath.Join(defaultWork, "opencode.json")); err != nil {
		t.Errorf("ACP NoTrust=false should retain opencode.json preseed: %v", err)
	}
}
