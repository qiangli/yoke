package toolcmd

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/agentlaunch"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/fleet/fleettest"
	"github.com/qiangli/yoke/pkg/room"
)

func TestConnectorServiceKeepsConnectorWhileOtherCommandsDisableIt(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell fake binary")
	}
	fleettest.Ring(t)
	t.Setenv("BASHY_ROOM_DIR", t.TempDir())
	t.Setenv("BASHY_HOME", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	t.Setenv("BASHY_FORCE_AGENT_SHELL", "0")
	t.Setenv("BASHY_NO_COACH", "1")
	t.Setenv(agentlaunch.UnsafeLaunchEnv, "1")
	t.Setenv("ENABLE_CLAUDEAI_MCP_SERVERS", "")

	dir := t.TempDir()
	claudeArgs := filepath.Join(dir, "claude.args")
	claudeEnv := filepath.Join(dir, "claude.env")
	claudeBin := filepath.Join(dir, "claude")
	claudeScript := `#!/bin/sh
printf '%s\n' "$@" > "` + claudeArgs + `"
env | sort > "` + claudeEnv + `"
printf '%s\n' '{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"mcp__claude_ai_Gmail__search_threads","input":{}}]}}'
printf '%s\n' '{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"ok"}]}}'
printf '%s\n' '{"type":"result","subtype":"success","is_error":false,"num_turns":1,"result":"3 messages","session_id":"s-1"}'
`
	if err := os.WriteFile(claudeBin, []byte(claudeScript), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BASHY_TOOL_BINARY_CLAUDE", claudeBin)

	codexArgs := filepath.Join(dir, "codex.args")
	codexBin := filepath.Join(dir, "codex")
	codexScript := `#!/bin/sh
printf '%s\n' "$@" > "` + codexArgs + `"
printf '%s\n' '{"type":"item.completed","item":{"type":"agent_message","text":"ok"}}'
printf '%s\n' '{"type":"turn.completed"}'
`
	if err := os.WriteFile(codexBin, []byte(codexScript), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BASHY_TOOL_BINARY_CODEX", codexBin)

	cat := fleet.New(fleet.WithoutLocalStore(), fleet.WithoutCloudOverlay())

	// 1. Declared connector service (email.read) keeps its connector.
	claude, ok := cat.Tool("claude")
	if !ok {
		t.Fatal("missing baseline claude tool")
	}
	emailCmd, ok := claude.Command("email.read")
	if !ok {
		t.Fatal("missing baseline claude:email.read")
	}
	res, err := Run(context.Background(), claude, emailCmd, "count", Options{Catalog: cat, Dir: t.TempDir()})
	if err != nil {
		t.Fatalf("claude:email.read failed: %v (%+v)", err, res)
	}
	envBytes, err := os.ReadFile(claudeEnv)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(envBytes), "ENABLE_CLAUDEAI_MCP_SERVERS=false") {
		t.Fatalf("connector service email.read disabled claude connectors:\n%s", envBytes)
	}

	// 2. Non-connector command (claude:plan) disables connectors when started by an agent/headless test.
	planCmd, ok := claude.Command("plan")
	if !ok {
		t.Fatal("missing baseline claude:plan")
	}
	if _, err := Run(context.Background(), claude, planCmd, "check", Options{Catalog: cat, Dir: t.TempDir()}); err != nil {
		t.Fatalf("claude:plan failed: %v", err)
	}
	envBytes, err = os.ReadFile(claudeEnv)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(envBytes), "ENABLE_CLAUDEAI_MCP_SERVERS=false") {
		t.Fatalf("non-connector claude:plan did not set ENABLE_CLAUDEAI_MCP_SERVERS=false:\n%s", envBytes)
	}

	// 3. Non-connector codex:review gets --disable apps after exec.
	codex, ok := cat.Tool("codex")
	if !ok {
		t.Fatal("missing baseline codex tool")
	}
	reviewCmd, ok := codex.Command("review")
	if !ok {
		t.Fatal("missing baseline codex:review")
	}
	if _, err := Run(context.Background(), codex, reviewCmd, "--uncommitted", Options{Catalog: cat, Dir: t.TempDir()}); err != nil {
		t.Fatalf("codex:review failed: %v", err)
	}
	argBytes, err := os.ReadFile(codexArgs)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(argBytes), "exec\n--disable\napps\n") {
		t.Fatalf("codex:review argv missing --disable apps after exec:\n%s", argBytes)
	}

	events, err := room.Timeline(0)
	if err != nil {
		t.Fatal(err)
	}
	var joins []room.Event
	for _, ev := range events {
		if ev.Type == room.EventJoin {
			joins = append(joins, ev)
		}
	}
	if len(joins) != 3 {
		t.Fatalf("join events = %d, want 3 (all: %+v)", len(joins), events)
	}
	if !strings.Contains(joins[0].Body, "connectors on because of email") {
		t.Fatalf("email.read start record = %+v, want connectors on because of email", joins[0])
	}
	if !strings.Contains(joins[1].Body, "connectors off") || !strings.Contains(joins[2].Body, "connectors off") {
		t.Fatalf("non-connector start records = %+v, want connectors off", joins[1:3])
	}
}
