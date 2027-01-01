package steward

import (
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/room"
)

func TestReachableSteward(t *testing.T) {
	for _, action := range []string{ActionClaim, ActionTakeover} {
		t.Run(action, func(t *testing.T) {
			t.Setenv("BASHY_ROOM_DIR", t.TempDir())
			s := newStore(t)
			change := s.Claim
			if action == ActionTakeover {
				mustClaim(t, s, agent("old"), t0)
				change = s.Takeover
			}
			who := agent("worker")
			grant := mustGrant(t, s, who, action, at(1))
			req := SeatRequest{GrantID: grant.ID, Attended: true}
			before, err := s.Status(at(1))
			if err != nil {
				t.Fatal(err)
			}
			task := room.Card{ID: "oneshot-1", Member: who.Name, Mode: "oneshot", PID: os.Getpid()}
			if err := task.RecordDispatch(os.Getpid(), who.Name); err != nil {
				t.Fatal(err)
			}
			if _, err := change(t.Context(), who, req, at(1)); err == nil || !strings.Contains(err.Error(), "bashy chat -i --agent worker") {
				t.Fatalf("one-shot caller: %v", err)
			}
			after, err := s.Status(at(1))
			if err != nil || !reflect.DeepEqual(before.Authority, after.Authority) {
				t.Fatalf("authority changed: %+v -> %+v (%v)", before.Authority, after.Authority, err)
			}
			// The launcher now acts independently of the same member's task.
			if err := room.Join(task); err != nil {
				t.Fatal(err)
			}
			if _, err := change(t.Context(), who, req, at(1)); err != nil {
				t.Fatalf("same-member task blocked launch: %v", err)
			}
		})
	}
}
