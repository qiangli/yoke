package chat

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/agentlaunch"
	"github.com/qiangli/yoke/pkg/binmgr"
)

// TestPickAgentConflict — --agent with --band/--tool is a contradiction, not a
// silent precedence.
func TestPickAgentConflict(t *testing.T) {
	if _, err := PickAgent(Selector{Agent: "claude", Band: 3}); err == nil {
		t.Fatal("expected an error for --agent + --band, got nil")
	}
	if _, err := PickAgent(Selector{Agent: "claude", Tool: "codex"}); err == nil {
		t.Fatal("expected an error for --agent + --tool, got nil")
	}
}

// TestPickAgentSpecific — a specific name passes through (canonicalized when the
// catalog knows it, verbatim when it is a bare tool).
// A BARE TOOL IS NOT AN AGENT. This asserted the opposite until sprint #111:
// `--agent claude` passed through and minted a launch identity no `bashy agent`
// record owned — an address bus and inbox could never route to.
//
// The contract change is deliberate and scoped to THIS call site. `chat --agent`
// claims an identity: the session is addressable, keeps a conversation store and
// answers mail under that name. weave's `-- claude` is a raw command that claims
// no identity and is untouched — its own tests say rewriting it "would silently
// change every conductor script".
func TestPickAgentRefusesABareToolAsAnIdentity(t *testing.T) {
	_, err := PickAgent(Selector{Agent: "claude"})
	if err == nil {
		t.Fatal("a bare tool was accepted as an agent identity")
	}
	// The refusal has to be actionable, not merely correct.
	for _, want := range []string{"not a registered Bashy agent", "bashy agent add claude"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("refusal is missing %q:\n%v", want, err)
		}
	}
}

// --tool SELECTS among registered agents rather than naming one, so it is
// unaffected by the rule above. Pinning it here because the two read alike and
// a later reader could easily "tidy" one into the other.
func TestPickAgentStillSelectsByTool(t *testing.T) {
	if _, err := PickAgent(Selector{Tool: "claude"}); err != nil {
		if strings.Contains(err.Error(), "not a registered Bashy agent") {
			t.Fatalf("--tool was refused as if it named an identity: %v", err)
		}
	}
}

// TestPickAgentEmpty — no selector means "use the default", signalled by "".
func TestPickAgentEmpty(t *testing.T) {
	got, err := PickAgent(Selector{})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got != "" {
		t.Fatalf("empty selector should return \"\", got %q", got)
	}
}

// TestPickAgentBandRange — an out-of-range band is rejected loudly.
func TestPickAgentBandRange(t *testing.T) {
	if _, err := PickAgent(Selector{Band: 99}); err == nil {
		t.Fatal("expected out-of-range band error, got nil")
	}
}

func TestInteractiveBinaryManagedInstallFailureIsExplicit(t *testing.T) {
	t.Setenv("BASHY_HOME", t.TempDir())
	l := Launch{ToolName: "agy", Tool: "/nonexistent/agy",
		ManagedTool: &binmgr.Tool{Name: "agy", Version: "1.5.13", Assets: map[string]binmgr.Asset{}}}
	_, err := interactiveBinary(context.Background(), l)
	if err == nil || !strings.Contains(err.Error(), "BASHY_TOOL_BINARY_AGY") || !strings.Contains(err.Error(), "1.5.13") {
		t.Fatalf("want explicit managed-install failure naming pin and override, got %v", err)
	}
}

func TestInteractiveBinaryUnmanagedKeepsPath(t *testing.T) {
	p, err := interactiveBinary(context.Background(), Launch{Tool: "/some/abs/tool"})
	if err != nil || p != "/some/abs/tool" {
		t.Fatalf("got %q, %v", p, err)
	}
}

func TestSpawnErrorNamesPathAndOverride(t *testing.T) {
	l := Launch{ToolName: "agy", ManagedTool: &binmgr.Tool{Version: "1.5.13"}}
	cause := errors.New("fork/exec: no such file or directory")
	err := spawnError(l, "/cache/agy/1.5.13/agy", cause)
	for _, want := range []string{"/cache/agy/1.5.13/agy", "1.5.13", "BASHY_TOOL_BINARY_AGY", "no such file"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("missing %q in %v", want, err)
		}
	}
	if !errors.Is(err, cause) {
		t.Error("cause not wrapped")
	}
	if got := spawnError(Launch{ToolName: "x"}, "/p/x", cause).Error(); strings.Contains(got, "BASHY_TOOL_BINARY") {
		t.Errorf("unmanaged error should not offer an override: %s", got)
	}
}

func TestManagedLaunchPreservesSetupWrapperAcrossChatPaths(t *testing.T) {
	binName := binmgr.BinaryName("pinnedtool")
	// Reject --bashsharp if chat overwrites the setup shell argv[0] with the managed binary.
	payload := []byte("#!/bin/sh\nif [ \"$1\" = \"--bashsharp\" ]; then echo \"Unknown option '--bashsharp'\" >&2; exit 2; fi\necho \"MANAGED_OK:${SETUP_RAN:-no}:$*\"\n")
	var zbuf bytes.Buffer
	zw := zip.NewWriter(&zbuf)
	zf, err := zw.Create(binName)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := zf.Write(payload); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	archive := zbuf.Bytes()
	sum := sha256.Sum256(archive)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(archive)
	}))
	defer srv.Close()

	wrapperDir := t.TempDir()
	wrapperShell := filepath.Join(wrapperDir, "fake-bashy")
	wrapperScript := "#!/bin/sh\nif [ \"$1\" != \"--bashsharp\" ] || [ \"$2\" != \"-c\" ]; then echo \"bad wrapper args: $*\" >&2; exit 3; fi\nscript=\"$3\"; name=\"$4\"; shift 4\nexec /bin/sh -c \"$script\" \"$name\" \"$@\"\n"
	if err := os.WriteFile(wrapperShell, []byte(wrapperScript), 0o755); err != nil {
		t.Fatal(err)
	}
	prevShell := agentlaunch.SetupShell
	agentlaunch.SetupShell = func() (string, error) { return wrapperShell, nil }
	t.Cleanup(func() { agentlaunch.SetupShell = prevShell })

	t.Setenv("BASHY_HOME", t.TempDir())
	t.Setenv("BASHY_FORCE_AGENT_SHELL", "0")
	bt := &binmgr.Tool{
		Name:    "pinnedtool",
		Version: "1.0.0",
		Assets: map[string]binmgr.Asset{
			binmgr.Platform(): {URL: srv.URL + "/pinnedtool.zip", SHA256: hex.EncodeToString(sum[:]), Binary: binName},
		},
	}
	makeWrapped := func(t *testing.T) agentlaunch.Launch {
		t.Helper()
		t.Setenv("BASHY_BIN_CACHE", t.TempDir())
		target, err := binmgr.InstallPath(*bt)
		if err != nil {
			t.Fatal(err)
		}
		return agentlaunch.Launch{
			Tool:         wrapperShell,
			SetupWrapped: target,
			ToolName:     "wrapped-managed",
			Args:         []string{"--bashsharp", "-c", "export SETUP_RAN=yes\nexec \"$@\"", "wrapped-managed-setup", target, "-p"},
			ManagedTool:  bt,
		}
	}

	t.Run("setup-wrapped managed tool keeps wrapper as argv0", func(t *testing.T) {
		// Path 1: interactiveBinary
		al := makeWrapped(t)
		l := fromAgentLaunch(al)
		ibin, err := interactiveBinary(context.Background(), l)
		if err != nil {
			t.Fatalf("interactiveBinary: %v", err)
		}
		if ibin != wrapperShell {
			t.Fatalf("interactiveBinary = %q, want setup wrapper %q", ibin, wrapperShell)
		}
		if _, err := os.Stat(al.SetupWrapped); err != nil {
			t.Fatalf("interactiveBinary did not install managed binary at %q: %v", al.SetupWrapped, err)
		}

		// Path 2: agentCommand
		al = makeWrapped(t)
		l = fromAgentLaunch(al)
		ctx := withLaunch(context.Background(), l)
		cmd := agentCommand(ctx, l.Tool, l.Args, t.TempDir())
		if cmd.Path != wrapperShell {
			t.Fatalf("agentCommand Path = %q, want setup wrapper %q", cmd.Path, wrapperShell)
		}
		if _, err := os.Stat(al.SetupWrapped); err != nil {
			t.Fatalf("agentCommand did not install managed binary at %q: %v", al.SetupWrapped, err)
		}

		// Path 3: execRunner.Run
		al = makeWrapped(t)
		l = fromAgentLaunch(al)
		ctx = withLaunch(context.Background(), l)
		out, code, err := (execRunner{}).Run(ctx, l.Tool, append(append([]string(nil), l.Args...), "hello"), t.TempDir())
		if err != nil || code != 0 || !strings.Contains(out, "MANAGED_OK:yes:-p hello") {
			t.Fatalf("execRunner.Run: code=%d err=%v out=%q", code, err, out)
		}
	})

	t.Run("no-setup managed tool installs and uses managed binary as argv0", func(t *testing.T) {
		t.Setenv("BASHY_BIN_CACHE", t.TempDir())
		wantPath, err := binmgr.InstallPath(*bt)
		if err != nil {
			t.Fatal(err)
		}
		// Simulate callers holding a bare tool name before EnsureManaged resolves the cache path.
		l := fromAgentLaunch(agentlaunch.Launch{
			Tool:        "pinnedtool",
			ToolName:    "plain-managed",
			Args:        []string{"-p"},
			ManagedTool: bt,
		})

		ibin, err := interactiveBinary(context.Background(), l)
		if err != nil || ibin != wantPath {
			t.Fatalf("interactiveBinary = %q, %v; want %q", ibin, err, wantPath)
		}

		ctx := withLaunch(context.Background(), l)
		cmd := agentCommand(ctx, l.Tool, l.Args, t.TempDir())
		if cmd.Path != wantPath {
			t.Fatalf("agentCommand Path = %q, want %q", cmd.Path, wantPath)
		}

		out, code, err := (execRunner{}).Run(ctx, l.Tool, append(append([]string(nil), l.Args...), "hello"), t.TempDir())
		if err != nil || code != 0 || !strings.Contains(out, "MANAGED_OK:no:-p hello") {
			t.Fatalf("execRunner.Run: code=%d err=%v out=%q", code, err, out)
		}
	})
}
