package shape

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/agentlaunch"
	"github.com/qiangli/yoke/pkg/chat"
	"github.com/qiangli/yoke/pkg/fleet"
)

func TestMain(m *testing.M) {
	switch strings.TrimSuffix(filepath.Base(os.Args[0]), ".exe") {
	case "shape-delegate-fixture":
		os.Setenv("BASHY_FORCE_AGENT_SHELL", "0")
		os.Setenv("CLAUDE_CODE_OAUTH_TOKEN", "fixture-token")
		cmd := chat.NewDelegateCmd()
		cmd.SetArgs(os.Args[2:])
		if err := cmd.Execute(); err != nil {
			os.Exit(2)
		}
	case "claude":
		args := os.Args[1:]
		if slices.Contains(args, "auth") {
			fmt.Println(`{"loggedIn":true,"authMethod":"oauth_token"}`)
			return
		}
		argv, err := json.Marshal(args)
		if err == nil {
			err = os.WriteFile("argv.json", argv, 0o600)
		}
		if err == nil {
			err = os.WriteFile("index.html", []byte("Hello, Shaping!"), 0o600)
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	default:
		os.Exit(m.Run())
	}
}

func TestWishClaudeDelegate(t *testing.T) {
	if agentlaunch.Containerized() {
		t.Skip("requires a native host to exercise the launch guard")
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	link := func(name string) string {
		t.Helper()
		if runtime.GOOS == "windows" {
			name += ".exe"
		}
		path := filepath.Join(bin, name)
		if err := os.Link(exe, path); err != nil {
			t.Fatal(err)
		}
		return path
	}
	delegate := link("shape-delegate-fixture")
	link("claude")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("BASHY_DELEGATE_DEPTH", "")

	for _, tc := range []struct {
		name, extraArgs, fix string
	}{
		{name: "accept edits"},
		{name: "guard refusal", extraArgs: " --sandbox danger-full-access", fix: agentlaunch.UnsafeLaunchEnv + "=1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("BASHY_HOME", home)
			t.Setenv("HOME", home)
			t.Setenv("USERPROFILE", home)
			cat := fleet.New()
			claude, ok := cat.Tool("claude")
			if !ok {
				t.Fatal("missing Claude tool")
			}
			claude.CLI.Managed = nil // Resolve the fake on PATH.
			claude.CLI.Launch.Exec = strings.Replace(claude.CLI.Launch.Exec, " {prompt}", tc.extraArgs+" {prompt}", 1)
			if err := cat.SaveTool(claude); err != nil {
				t.Fatal(err)
			}
			svc, caller, _, _, _ := testService(t)
			svc.Options.Delegate = BashyDelegate{Bashy: delegate, Agent: "claude:test-model"}
			candidate, err := svc.Wish(t.Context(), caller, Wish{Request: "change greeting"})
			if tc.fix != "" {
				if err == nil || !strings.Contains(err.Error(), "refusing to launch") || !strings.Contains(err.Error(), tc.fix) {
					t.Fatalf("wish error = %v, want launch refusal with %q", err, tc.fix)
				}
				return
			}
			if err != nil || candidate.Status != Ready {
				t.Fatalf("wish status = %s, error = %v", candidate.Status, err)
			}
			data, err := os.ReadFile(filepath.Join(candidate.Workspace, "argv.json"))
			if err != nil {
				t.Fatal(err)
			}
			var argv []string
			if err := json.Unmarshal(data, &argv); err != nil {
				t.Fatal(err)
			}
			if i := slices.Index(argv, "--permission-mode"); i < 0 || i+1 >= len(argv) || argv[i+1] != "acceptEdits" {
				t.Fatalf("want --permission-mode acceptEdits, got %q", argv)
			}
			if slices.Contains(argv, "--dangerously-skip-permissions") {
				t.Fatalf("unexpected permission bypass in %q", argv)
			}
		})
	}
}
