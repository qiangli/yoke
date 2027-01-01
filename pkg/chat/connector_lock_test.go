package chat

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/room"
)

func writeFakeAgentBinary(t *testing.T, name string) (binPath, argsFile, envFile string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell fake binary")
	}
	dir := t.TempDir()
	argsFile = filepath.Join(dir, "args.txt")
	envFile = filepath.Join(dir, "env.txt")
	binPath = filepath.Join(dir, name)
	script := `#!/bin/sh
printf '%s\n' "$@" > "` + argsFile + `"
env | sort > "` + envFile + `"
echo "fake ` + name + ` ok"
`
	if err := os.WriteFile(binPath, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return binPath, argsFile, envFile
}

func stubCaller(t *testing.T, caller bus.ProvenCaller, err error) {
	t.Helper()
	prev := proveCaller
	proveCaller = func() (bus.ProvenCaller, error) { return caller, err }
	t.Cleanup(func() { proveCaller = prev })
}

func TestAgentStartedOneShotDisablesConnectorsWithFakePrograms(t *testing.T) {
	pinCatalog(t)
	permitUnsafeLaunch(t)
	isolatedRoom(t)
	t.Setenv("BASHY_FORCE_AGENT_SHELL", "0")
	t.Setenv("BASHY_NO_COACH", "1")
	t.Setenv("ENABLE_CLAUDEAI_MCP_SERVERS", "true")

	stubCaller(t, bus.ProvenCaller{Session: "claude-mgr", Start: "100"}, nil)

	codexBin, codexArgs, _ := writeFakeAgentBinary(t, "codex")
	t.Setenv("BASHY_TOOL_BINARY_CODEX", codexBin)

	res, err := Invoke(context.Background(), Options{
		Agent:       "codex",
		Instruction: "check repo",
		Cwd:         t.TempDir(),
	}, nil)
	if err != nil {
		t.Fatalf("codex Invoke: %v", err)
	}
	rawArgs, err := os.ReadFile(codexArgs)
	if err != nil {
		t.Fatal(err)
	}
	gotArgs := strings.Split(strings.TrimSuffix(string(rawArgs), "\n"), "\n")
	if len(gotArgs) < 3 || gotArgs[0] != "exec" || gotArgs[1] != "--disable" || gotArgs[2] != "apps" {
		t.Fatalf("fake codex argv = %q, want exec --disable apps ...", gotArgs)
	}
	if res.Connectors != "connectors off" {
		t.Fatalf("Result.Connectors = %q, want connectors off", res.Connectors)
	}

	claudeBin, _, claudeEnv := writeFakeAgentBinary(t, "claude")
	t.Setenv("BASHY_TOOL_BINARY_CLAUDE", claudeBin)

	res, err = Invoke(context.Background(), Options{
		Agent:       "claude",
		Instruction: "check repo",
		Cwd:         t.TempDir(),
	}, nil)
	if err != nil {
		t.Fatalf("claude Invoke: %v", err)
	}
	rawEnv, err := os.ReadFile(claudeEnv)
	if err != nil {
		t.Fatal(err)
	}
	envLines := strings.Split(strings.TrimSpace(string(rawEnv)), "\n")
	if !slices.Contains(envLines, "ENABLE_CLAUDEAI_MCP_SERVERS=false") {
		t.Fatalf("fake claude env missing ENABLE_CLAUDEAI_MCP_SERVERS=false:\n%s", rawEnv)
	}
	if slices.Contains(envLines, "ENABLE_CLAUDEAI_MCP_SERVERS=true") {
		t.Fatalf("fake claude env retained parent ENABLE_CLAUDEAI_MCP_SERVERS=true:\n%s", rawEnv)
	}
	if res.Connectors != "connectors off" {
		t.Fatalf("Result.Connectors = %q, want connectors off", res.Connectors)
	}

	// Start record in timeline carries one line saying connectors off.
	events, err := room.Timeline(0)
	if err != nil {
		t.Fatal(err)
	}
	joins := 0
	for _, ev := range events {
		if ev.Type == room.EventJoin {
			joins++
			if !strings.Contains(ev.Body, "connectors off") {
				t.Fatalf("join start record missing connectors off: %+v", ev)
			}
		}
	}
	if joins != 2 {
		t.Fatalf("join events = %d, want 2", joins)
	}
}

func TestOneShotConnectorsFlagKeepsConnectorsAndRecordsService(t *testing.T) {
	pinCatalog(t)
	permitUnsafeLaunch(t)
	isolatedRoom(t)
	t.Setenv("BASHY_FORCE_AGENT_SHELL", "0")
	t.Setenv("BASHY_NO_COACH", "1")
	t.Setenv("ENABLE_CLAUDEAI_MCP_SERVERS", "")

	stubCaller(t, bus.ProvenCaller{Tool: "claude"}, nil)

	claudeBin, _, claudeEnv := writeFakeAgentBinary(t, "claude")
	t.Setenv("BASHY_TOOL_BINARY_CLAUDE", claudeBin)

	// CLI --connectors flag asks for a connector by name and records why.
	prevRunner := chatRunnerOverride
	t.Cleanup(func() { chatRunnerOverride = prevRunner })
	chatRunnerOverride = nil

	cmd := NewChatCmd()
	var out, errb bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&errb)
	cmd.SetArgs([]string{"--agent", "claude", "--connectors", "email", "--explain", "--cwd", t.TempDir(), "-m", "check inbox"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("chat --connectors email: %v (%s)", err, errb.String())
	}
	rawEnv, err := os.ReadFile(claudeEnv)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawEnv), "ENABLE_CLAUDEAI_MCP_SERVERS=false") {
		t.Fatalf("--connectors email still disabled claude connectors:\n%s", rawEnv)
	}
	if !strings.Contains(errb.String(), "connectors on because of email") {
		t.Fatalf("explain stderr = %q, want connectors on because of email", errb.String())
	}
	events, err := room.Timeline(0)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) == 0 || !strings.Contains(events[0].Body, "connectors on because of email") {
		t.Fatalf("start record = %+v, want connectors on because of email", events)
	}
}

func TestPersonInteractiveSessionStaysAsIs(t *testing.T) {
	pinCatalog(t)
	permitUnsafeLaunch(t)
	t.Setenv("ENABLE_CLAUDEAI_MCP_SERVERS", "")

	// Interactive session of the person (Attended + Steer) stays untouched.
	codexSteer, err := resolveLaunch("codex", Options{Steer: true, Attended: true})
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(codexSteer.Args, "--disable") {
		t.Fatalf("interactive codex session got --disable: %q", codexSteer.Args)
	}
	claudeSteer, err := resolveLaunch("claude", Options{Steer: true, Attended: true})
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(claudeSteer.Env, "ENABLE_CLAUDEAI_MCP_SERVERS=false") {
		t.Fatalf("interactive claude session disabled connectors: %q", claudeSteer.Env)
	}
}

func TestOtherToolsHaveNoUnexpectedConnectorSwitches(t *testing.T) {
	pinCatalog(t)
	permitUnsafeLaunch(t)
	isolatedRoom(t)
	t.Setenv("BASHY_FORCE_AGENT_SHELL", "0")
	t.Setenv("BASHY_NO_COACH", "1")

	stubCaller(t, bus.ProvenCaller{Session: "mgr", Start: "1"}, nil)

	for _, tool := range []string{"agy", "opencode", "muse"} {
		t.Run(tool, func(t *testing.T) {
			bin, argsFile, envFile := writeFakeAgentBinary(t, tool)
			t.Setenv("BASHY_TOOL_BINARY_"+strings.ToUpper(tool), bin)
			res, err := Invoke(context.Background(), Options{
				Agent:       tool,
				Instruction: "hi",
				Cwd:         t.TempDir(),
			}, nil)
			if err != nil {
				t.Fatalf("%s Invoke: %v", tool, err)
			}
			if res.Connectors != "connectors off" {
				t.Fatalf("%s Result.Connectors = %q, want connectors off", tool, res.Connectors)
			}
			rawArgs, _ := os.ReadFile(argsFile)
			rawEnv, _ := os.ReadFile(envFile)
			if strings.Contains(string(rawArgs), "--disable apps") || strings.Contains(string(rawEnv), "ENABLE_CLAUDEAI_MCP_SERVERS") {
				t.Fatalf("%s received foreign connector switch: args=%q env=%q", tool, rawArgs, rawEnv)
			}
		})
	}
}

func TestOneShotConnectorsFlagUndoesAnInheritedOffSwitch(t *testing.T) {
	pinCatalog(t)
	permitUnsafeLaunch(t)
	isolatedRoom(t)
	t.Setenv("BASHY_FORCE_AGENT_SHELL", "0")
	t.Setenv("BASHY_NO_COACH", "1")
	t.Setenv("ENABLE_CLAUDEAI_MCP_SERVERS", "false")

	stubCaller(t, bus.ProvenCaller{Tool: "claude"}, nil)

	claudeBin, _, claudeEnv := writeFakeAgentBinary(t, "claude")
	t.Setenv("BASHY_TOOL_BINARY_CLAUDE", claudeBin)

	// The starter was itself started with its connectors off.
	prevRunner := chatRunnerOverride
	t.Cleanup(func() { chatRunnerOverride = prevRunner })
	chatRunnerOverride = nil

	cmd := NewChatCmd()
	var out, errb bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&errb)
	cmd.SetArgs([]string{"--agent", "claude", "--connectors", "email", "--explain", "--cwd", t.TempDir(), "-m", "check inbox"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("chat --connectors email: %v (%s)", err, errb.String())
	}
	rawEnv, err := os.ReadFile(claudeEnv)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawEnv), "ENABLE_CLAUDEAI_MCP_SERVERS=false") {
		t.Fatalf("--connectors email still disabled claude connectors:\n%s", rawEnv)
	}
	if !strings.Contains(errb.String(), "connectors on because of email") {
		t.Fatalf("explain stderr = %q, want connectors on because of email", errb.String())
	}
	events, err := room.Timeline(0)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) == 0 || !strings.Contains(events[0].Body, "connectors on because of email") {
		t.Fatalf("start record = %+v, want connectors on because of email", events)
	}
}
