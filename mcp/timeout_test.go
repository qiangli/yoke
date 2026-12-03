package mcp

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/qiangli/coreutils/tool"
)

func init() {
	// mcphang writes partial output, then hangs ignoring its context:
	// the worst case a per-call timeout must still answer for.
	tool.Register(&tool.Tool{
		Name:     "mcphang",
		Synopsis: "mcp timeout probe",
		Usage:    "mcphang",
		Run: func(rc *tool.RunContext, args []string) int {
			rc.Out.Write([]byte("partial-out"))
			rc.Err.Write([]byte("partial-err"))
			time.Sleep(30 * time.Second)
			return 0
		},
	})
}

func callTimeout(t *testing.T, cs *mcpsdk.ClientSession, ctx context.Context, name string, args any) (RunToolOutput, time.Duration) {
	t.Helper()
	start := time.Now()
	res, err := cs.CallTool(ctx, &mcpsdk.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatal(err)
	}
	return decodeStructured[RunToolOutput](t, res), time.Since(start)
}

func TestRunToolTimeoutMsReturns124WithPartialOutput(t *testing.T) {
	var mu sync.Mutex
	var records []Record
	srv := NewServerWithOptions("timeout", "test", Options{Policy: &Policy{Audit: func(r Record) {
		mu.Lock()
		records = append(records, r)
		mu.Unlock()
	}}})
	cs, ctx := policyClient(t, srv)
	out, elapsed := callTimeout(t, cs, ctx, "run_tool", RunToolInput{Name: "mcphang", TimeoutMs: 150})
	if out.ExitCode != TimeoutExitCode {
		t.Fatalf("exit = %d, want %d: %+v", out.ExitCode, TimeoutExitCode, out)
	}
	if out.Stdout != "partial-out" || !strings.Contains(out.Stderr, "partial-err") || !strings.Contains(out.Stderr, "timed out") {
		t.Fatalf("partial output lost: %+v", out)
	}
	if elapsed > 5*time.Second {
		t.Fatalf("call blocked %s past its 150ms timeout", elapsed)
	}
	// The audit record for the call carries the timeout exit.
	mu.Lock()
	defer mu.Unlock()
	found := false
	for _, r := range records {
		if r.Tool == "run_tool" && r.Command == "mcphang" && r.ExitCode == TimeoutExitCode {
			found = true
		}
	}
	if !found {
		t.Fatalf("no audit record with exit %d: %+v", TimeoutExitCode, records)
	}
}

func TestDirectToolTimeoutMs(t *testing.T) {
	srv := NewServerWithOptions("timeout", "test", Options{Tools: []string{"mcphang"}, Policy: &Policy{Audit: func(Record) {}}})
	cs, ctx := policyClient(t, srv)
	out, elapsed := callTimeout(t, cs, ctx, "mcphang", map[string]any{"timeout_ms": 150})
	if out.ExitCode != TimeoutExitCode || out.Stdout != "partial-out" {
		t.Fatalf("direct timeout: %+v", out)
	}
	if elapsed > 5*time.Second {
		t.Fatalf("direct call blocked %s", elapsed)
	}
}

func TestServeDefaultTimeoutAndPerCallOverride(t *testing.T) {
	srv := NewServerWithOptions("timeout", "test", Options{
		Policy:         &Policy{Audit: func(Record) {}},
		DefaultTimeout: 150 * time.Millisecond,
	})
	cs, ctx := policyClient(t, srv)
	// No timeout_ms: the serve-level default applies.
	out, elapsed := callTimeout(t, cs, ctx, "run_tool", RunToolInput{Name: "mcphang"})
	if out.ExitCode != TimeoutExitCode || elapsed > 5*time.Second {
		t.Fatalf("default timeout: %+v after %s", out, elapsed)
	}
	// A fast call under a generous per-call timeout still succeeds:
	// timeout_ms replaces the serve default for that call.
	out, _ = callTimeout(t, cs, ctx, "run_tool", RunToolInput{Name: "mcpprobe", TimeoutMs: 5000})
	if out.ExitCode != 0 {
		t.Fatalf("fast call with timeout_ms: %+v", out)
	}
}

func TestNegativeTimeoutMsRejected(t *testing.T) {
	srv := NewServerWithOptions("timeout", "test", Options{Policy: &Policy{Audit: func(Record) {}}})
	cs, ctx := policyClient(t, srv)
	out, _ := callTimeout(t, cs, ctx, "run_tool", RunToolInput{Name: "mcpprobe", TimeoutMs: -1})
	if out.ExitCode != 2 {
		t.Fatalf("negative timeout_ms exit = %d, want 2: %+v", out.ExitCode, out)
	}
}

func TestRegisteredAndScriptTimeout(t *testing.T) {
	hang := func(ctx context.Context, argv []string, stdin, dir string) (string, string, int) {
		time.Sleep(30 * time.Second) // ignores ctx on purpose
		return "late", "", 0
	}
	srv := NewServerWithOptions("timeout", "test", Options{
		Policy:     &Policy{Audit: func(Record) {}},
		Registered: func() []RegisteredCommand { return []RegisteredCommand{{Name: "reghang", Run: hang}} },
		RunScript: func(ctx context.Context, script, stdin, dir string) (string, string, int, error) {
			time.Sleep(30 * time.Second)
			return "late", "", 0, nil
		},
	})
	cs, ctx := policyClient(t, srv)
	out, elapsed := callTimeout(t, cs, ctx, "reghang", map[string]any{"timeout_ms": 150})
	if out.ExitCode != TimeoutExitCode || elapsed > 5*time.Second {
		t.Fatalf("registered timeout: %+v after %s", out, elapsed)
	}
	out, elapsed = callTimeout(t, cs, ctx, "bashy", map[string]any{"script": "sleep 30", "timeout_ms": 150})
	if out.ExitCode != TimeoutExitCode || elapsed > 5*time.Second {
		t.Fatalf("script timeout: %+v after %s", out, elapsed)
	}
}
