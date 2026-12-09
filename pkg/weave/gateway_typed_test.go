package weave

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/atlas"
	shapestate "github.com/qiangli/yoke/pkg/shape/state"
)

func typedEvent(t *testing.T, tool string, argv []string) Event {
	t.Helper()
	d := gatewayDirective{Verb: "run", TaskID: "task", IdempotencyKey: "key", Host: sessionHostName()}
	d.Args.Argv, d.Args.Tool, d.Args.Client = argv, tool, "Claude"
	b, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	return Event{ID: "1", Kind: "directive", Detail: b}
}

// A typed shape tool keeps its own gate on the pull route: the inspection
// tools and the budget-admitted wish run with no approval, activation and
// undo raise the digest-bound approval, and a directive whose argv is not
// the tool's own command line is refused before anything runs.
func TestGatewayTypedToolGate(t *testing.T) {
	for _, tc := range []struct {
		name, tool string
		argv       []string
		runs       bool
		state      string
	}{
		{"list", "shape_list", []string{"shape", "status", "notes", "--json"}, true, "done"},
		{"show", "shape_show", []string{"shape", "show", "notes", "c1", "--json"}, true, "done"},
		{"diff", "shape_diff", []string{"shape", "diff", "notes", "c1", "--json"}, true, "done"},
		{"preview", "shape_preview", []string{"shape", "preview", "notes", "c1", "--json"}, true, "done"},
		{"verify", "shape_verify", []string{"shape", "verify", "notes", "c1", "--json"}, true, "done"},
		{"wish", "shape_wish", []string{"shape", "wish", "notes", "bigger title", "--json"}, true, "done"},
		{"approve", "shape_approve", []string{"shape", "approve", "notes", "c1", "--json"}, false, "needs-approval"},
		{"undo", "shape_undo", []string{"shape", "undo", "notes", "--json"}, false, "needs-approval"},
		{"unknown tool", "shape_reject", []string{"shape", "reject", "notes", "c1", "--json"}, false, "failed"},
		{"other subcommand", "shape_show", []string{"shape", "approve", "notes", "c1", "--json"}, false, "failed"},
		{"other verb", "shape_show", []string{"rm", "show", "notes", "c1", "--json"}, false, "failed"},
		{"extra flag", "shape_show", []string{"shape", "show", "notes", "c1", "--user", "x", "--json"}, false, "failed"},
		{"flag operand", "shape_wish", []string{"shape", "wish", "notes", "--from=/tmp", "--json"}, false, "failed"},
		{"missing json", "shape_undo", []string{"shape", "undo", "notes", "--all"}, false, "failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolateGateway(t)
			gatewayApprovalWait = 5 * time.Second
			c := &gatewayTestClient{directiveMockSessionClient: &directiveMockSessionClient{}}
			g := newOwnerGatewayTestConductor(c, t.TempDir())
			runs := 0
			g.execute = func(context.Context, gatewayDirective) (string, int, bool) {
				runs++
				return "ok", 0, true
			}
			if err := g.apply(context.Background(), "task", typedEvent(t, tc.tool, tc.argv)); err != nil {
				t.Fatal(err)
			}
			if tc.state == "needs-approval" {
				waitGatewayState(t, g, "key", tc.state)
				deadline := time.Now().Add(10 * time.Second)
				for !hasApprovalEvent(c.snapshot()) && time.Now().Before(deadline) {
					time.Sleep(10 * time.Millisecond)
				}
				var approval struct {
					Digest  string   `json:"digest"`
					Effects []string `json:"effects"`
				}
				for _, emitted := range c.snapshot() {
					if emitted.Kind == "approval" {
						if err := json.Unmarshal(emitted.Detail, &approval); err != nil {
							t.Fatal(err)
						}
					}
				}
				if approval.Digest == "" || len(approval.Effects) != 1 || approval.Effects[0] != atlas.EffDestroy {
					t.Fatalf("approval = %+v, want a digest and effects [destroy]", approval)
				}
				if err := g.apply(context.Background(), "task", gatewayEvent(t, "cancel", "task", "key", "cancel")); err != nil {
					t.Fatal(err)
				}
			}
			g.wg.Wait()
			if (runs == 1) != tc.runs {
				t.Fatalf("execute calls = %d, want run=%v", runs, tc.runs)
			}
			if tc.state != "needs-approval" {
				r, err := readGatewayRecord(gatewayRecordPath(g.dir, "key"))
				if err != nil {
					t.Fatal(err)
				}
				if r.State != tc.state {
					t.Fatalf("record = %+v", r)
				}
				if tc.state == "failed" {
					wantReason := "gated-effect"
					if tc.name == "unknown tool" {
						wantReason = "unsupported-tool"
					}
					if r.Reason != wantReason {
						t.Fatalf("reason = %q, want %q", r.Reason, wantReason)
					}
				}
			}
		})
	}
}

// The plain run gate is unchanged by the typed table: `run shape verify`
// without a tool name still needs its approval.
func TestGatewayPlainShapeRunKeepsVerbGate(t *testing.T) {
	var d gatewayDirective
	d.Verb = "run"
	d.Args.Argv = []string{"shape", "verify", "notes", "c1", "--json"}
	_, gated, err := gatewayRunEffects(d)
	if err != nil || len(gated) == 0 {
		t.Fatalf("gated = %v, err = %v; want the verb's destroy/spend gate", gated, err)
	}
	d.Args.Tool = "shape_verify"
	_, gated, err = gatewayRunEffects(d)
	if err != nil || len(gated) != 0 {
		t.Fatalf("typed gated = %v, err = %v; want none", gated, err)
	}
}

// The calling client's name reaches the command the conductor runs, bounded
// to one clean line, so the shape decision log can attribute the change.
func TestGatewayDirectiveClientReachesCommand(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a shell script as the bashy on PATH")
	}
	bin := t.TempDir()
	out := filepath.Join(t.TempDir(), "client")
	script := "#!/bin/sh\nprintf '%s' \"$" + shapestate.ClientEnv + "\" > " + out + "\n"
	if err := os.WriteFile(filepath.Join(bin, "bashy"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	var d gatewayDirective
	d.Verb = "run"
	d.Args.Argv = []string{"shape", "undo", "notes", "--json"}
	d.Args.Client = "  Claude\nDesktop " + strings.Repeat("x", 100)
	if text, exit, _ := executeGatewayDirective(context.Background(), d, t.TempDir()); exit != 0 {
		t.Fatalf("exit %d: %s", exit, text)
	}
	got, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(got), "Claude Desktop xxx") || len(got) != 64 || strings.ContainsAny(string(got), "\n\r") {
		t.Fatalf("client = %q, want one line of 64 runes", got)
	}
}
