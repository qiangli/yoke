package steward

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/room"
)

func TestReachableSteward(t *testing.T) {
	t.Setenv("BASHY_ROOM_DIR", t.TempDir())
	if err := room.Join(room.Card{ID: "oneshot-1", Member: "worker", Nick: "worker", Mode: "oneshot", PID: os.Getpid()}); err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{ActionClaim, ActionTakeover} {
		s := newStore(t)
		change := s.Claim
		if action == ActionTakeover {
			mustClaim(t, s, agent("old"), t0)
			change = s.Takeover
		}
		who := agent("worker")
		g := mustGrant(t, s, who, action, at(1))
		if _, err := change(context.Background(), who, SeatRequest{GrantID: g.ID, Attended: true}, at(1)); err == nil || !strings.Contains(err.Error(), "bashy chat -i --agent worker") {
			t.Errorf("%s: %v", action, err)
		}
	}
}
