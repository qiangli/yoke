package chat

import (
	"bytes"
	"os"
	"strings"
	"testing"
)

// --no-yolo reaches the launcher as DenyUnsafe, the most specific setting.
func TestNoYoloReachesTheLauncher(t *testing.T) {
	if !toAgentLaunchOptions(Options{DenyUnsafe: true}).DenyUnsafe {
		t.Fatal("DenyUnsafe dropped on the way to agentlaunch")
	}
}

// --yolo and --no-yolo contradict each other: a usage error, never a silent pick.
func TestYoloAndNoYoloAreMutuallyExclusive(t *testing.T) {
	cmd := NewChatCmd()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs([]string{"--agent", "claude", "--yolo", "--no-yolo", "-m", "hi", "--dry-run"})
	err := cmd.Execute()
	if err == nil || !strings.Contains(err.Error(), "no-yolo") {
		t.Fatalf("want a mutual-exclusion error, got %v (%s)", err, out.String())
	}
}

func TestDelegateNoYoloKeepsClaudeApprovals(t *testing.T) {
	pinCatalog(t)
	// A dry run only needs a resolvable binary, never a vendor download.
	t.Setenv("BASHY_TOOL_BINARY_CLAUDE", os.Args[0])
	t.Setenv("BASHY_DELEGATE_ALLOW", "")
	t.Setenv("BASHY_DELEGATE_CALLER", "")
	cmd := NewDelegateCmd()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs([]string{"claude", "--no-yolo", "--dry-run", "diagnose"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "diagnose") || strings.Contains(out.String(), "--dangerously-skip-permissions") {
		t.Fatalf("unexpected delegate launch: %s", &out)
	}
}
