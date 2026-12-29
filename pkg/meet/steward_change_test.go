package meet

import (
	"context"
	"errors"
	"testing"
)

func TestChangeSteward(t *testing.T) {
	dmEnv(t)
	t.Setenv("BASHY_AGENT_MEMORY_DIR", t.TempDir())
	var switched string
	old := SwitchPermanentRole
	t.Cleanup(func() { SwitchPermanentRole = old })
	SwitchPermanentRole = func(ctx context.Context, role, agent string) error {
		if role != "steward" || SwitchReplyRoom(ctx) == "" {
			t.Errorf("switch %s, reply room %q", role, SwitchReplyRoom(ctx))
		}
		switched = agent
		return nil
	}
	host := &fakeStewardHost{status: StewardStatus{Seat: "vacant", Epoch: 3, Agents: []StewardAgentOption{{Name: "codex-a"}, {Name: "codex-b"}}}}
	installFakeStewardHost(t, host)
	me := humanName()

	for _, tc := range []struct{ human, agent, confirm string }{
		{"somebody-else", "codex-a", "3"},
		{me, "stranger", "3"},
		{me, "codex-a", ""},
		{me, "codex-a", "2"},
	} {
		if _, err := ChangeSteward(t.Context(), tc.human, tc.agent, tc.confirm); err == nil || host.starts != 0 || switched != "" {
			t.Fatalf("%+v was not refused: %v", tc, err)
		}
	}
	if _, err := ChangeSteward(t.Context(), me, "codex-a", "2"); !errors.Is(err, ErrStewardConfirm) {
		t.Fatal(err)
	}
	if how, err := ChangeSteward(t.Context(), me, "codex-a", "3"); err != nil || how != "start" || host.startAgent != "codex-a" || host.confirm != "3" || host.auto || host.reply == "" {
		t.Fatalf("start: %s %v %+v", how, err, host)
	}
	host.status.Running, host.status.Agent = true, "codex-a"
	if _, err := ChangeSteward(t.Context(), me, "codex-a", ""); err == nil || switched != "" {
		t.Fatal("the current steward was changed to itself")
	}
	// A member the window does not list can still take the seat.
	host.status.Agents, host.status.Members = host.status.Agents[:1], map[string]string{"codex-b": StewardMemberOK, "codex-c": StewardMemberNoQuota}
	if _, err := ChangeSteward(t.Context(), me, "codex-c", ""); err == nil || switched != "" {
		t.Fatal("a member without quota became steward")
	}
	if how, err := ChangeSteward(t.Context(), me, "codex-b", ""); err != nil || how != "handover" || switched != "codex-b" || host.starts != 1 {
		t.Fatalf("handover: %s %v %s", how, err, switched)
	}
}
