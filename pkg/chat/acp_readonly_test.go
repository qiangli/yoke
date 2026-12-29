package chat

import (
	"context"
	"slices"
	"testing"

	"github.com/qiangli/yoke/pkg/acp"
	"github.com/qiangli/yoke/pkg/fleet"
)

// A read-only session refuses every request that is not to read, also for an
// agent whose record allows everything.
func TestACPHandlerReadOnly(t *testing.T) {
	for _, c := range []struct {
		kind  string
		allow bool
	}{{"read", true}, {"search", true}, {"edit", false}, {"execute", false}, {"delete", false}, {"", false}} {
		h := newACPHandler(nil, "auto")
		h.readOnly = true
		req := acp.PermissionRequest{ToolCall: acp.ToolCall{Kind: c.kind}, Options: []acp.PermissionOption{
			{ID: "yes", Kind: acp.PermissionAllowOnce}, {ID: "no", Kind: acp.PermissionRejectOnce},
		}}
		got, err := h.RequestPermission(context.Background(), req)
		if err != nil || (got.OptionID == "yes") != c.allow || !c.allow && got.OptionID != "no" {
			t.Errorf("kind %q: %+v, %v, want allow=%v", c.kind, got, err, c.allow)
		}
	}
}

// A tool that cannot stay read-only over ACP takes its ordinary launch then.
func TestServesACPReadOnly(t *testing.T) {
	t.Setenv("BASHY_ACP", "1")
	var tool fleet.Tool
	tool.CLI.Launch.ACPExec = "x acp"
	for _, c := range []struct {
		mode           string
		readOnly, want bool
	}{{"", true, true}, {"plan", true, true}, {fleet.ACPReadOnlyNone, true, false}, {fleet.ACPReadOnlyNone, false, true}} {
		tool.CLI.Launch.ACPReadOnly = c.mode
		if got := servesACP(tool, c.readOnly); got != c.want {
			t.Errorf("mode %q, read-only %v: %v, want %v", c.mode, c.readOnly, got, c.want)
		}
	}
}

// The agent's PWD is the folder it was sent to, not the launcher's.
func TestAgentCommandPWD(t *testing.T) {
	dir := t.TempDir()
	cmd := agentCommand(context.Background(), "true", nil, dir)
	if cmd.Dir != dir || !slices.Contains(cmd.Env, "PWD="+dir) {
		t.Fatalf("dir %q, PWD not set to %q", cmd.Dir, dir)
	}
}
