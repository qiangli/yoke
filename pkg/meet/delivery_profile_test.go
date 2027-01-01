package meet

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/chat"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/role"
	"github.com/qiangli/yoke/pkg/room"
	"github.com/qiangli/yoke/pkg/team"
)

// Reuse the same window and message IDs in two independent profiles.
// Only the control transport is captured. Selection and delivery run normally.
func TestDeliveryFollowsLocalRole(t *testing.T) {
	for _, p := range []struct{ user, host, tool string }{{"river", "laptop", "codex"}, {"sky", "desktop", "claude"}} {
		t.Run(p.user, func(t *testing.T) {
			cards := todayFixture(t)
			t.Setenv("USER", p.user)
			t.Setenv("BASHY_HOST_ID", p.host)
			t.Setenv("BASHY_PRINCIPAL", "dhnt:person/"+p.user)
			t.Setenv("BASHY_ROOM_DIR", t.TempDir())
			t.Setenv("BASHY_MEET_DIR", t.TempDir())
			role.SprintSeats = func(time.Time) ([]role.SprintSeat, error) { return nil, nil }
			cat := fleet.New()
			for _, name := range []string{"before", "delegate"} {
				if err := cat.SaveAgent(fleet.Agent{Name: name, Tool: p.tool, Model: "fixture"}); err != nil {
					t.Fatal(err)
				}
			}
			if err := cat.RenameAgent(t.Context(), "before", "after"); err != nil {
				t.Fatal(err)
			}
			start, _ := room.PIDStart(os.Getpid())
			window := room.Card{ID: "window", Member: "after", Tool: p.tool, Mode: "interactive", PID: os.Getpid(), HolderStart: start, CtlSock: "fixture"}
			delegate := window
			// A delegate with a colliding session name still has its own member identity.
			delegate.ID, delegate.Member = "after", "delegate"
			stale := window
			stale.ID, stale.HolderStart = "stale", "old"
			foreign := window
			foreign.ID = "foreign"
			local := todayLocalOwner
			todayLocalOwner = func(c room.Card) bool { return c.ID != foreign.ID && local(c) }
			t.Cleanup(func() { todayLocalOwner = local })
			*cards = []room.Card{delegate, window, stale, foreign}
			old := briefSteer
			t.Cleanup(func() { briefSteer = old })
			var target, line string
			capture := func(c room.Card, from, msg string) (chat.SteerReceipt, error) {
				if target != "" {
					t.Fatal("unexpected extra delivery")
				}
				target, line = c.ID, msg
				return chat.SteerReceipt{Queued: true}, nil
			}
			briefSteer, todaySteer = capture, capture
			send := func(seat, id, want string, brief bool) {
				t.Helper()
				target, line = "", ""
				_, err := TodaySend(t.Context(), p.user, seat, id, "question "+id)
				if err != nil || target != want || !strings.Contains(line, "question "+id) || strings.Contains(line, role.OwnerFirst) != brief || strings.Contains(line, role.DeliveryBrief) != brief {
					t.Fatalf("send %s to %s got %s %v %s", id, want, target, err, line)
				}
			}
			assign := func(name string) {
				t.Helper()
				cmd := team.NewTeamCmd()
				cmd.SetArgs([]string{"assign", "assistant", "--to", name})
				if err := cmd.Execute(); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := TodaySend(t.Context(), p.user, "assistant", "vacant", "hello"); err == nil || target != "" {
				t.Fatal("vacant assistant redirected", target)
			}
			send("session:window", "ordinary", "window", false)
			assign("before")
			*cards = []room.Card{delegate, stale, foreign}
			target = ""
			if _, err := TodaySend(t.Context(), p.user, "assistant", "absent", "hello"); err == nil || target != "" {
				t.Fatal("absent holder redirected", target)
			}
			*cards = append(*cards, window)
			send("assistant", "assigned", "window", true)
			send("session:after", "independent", "after", false)
			assign("delegate")
			send("assistant", "transfer", "after", true)
			send("session:window", "former", "window", false)
		})
	}
}
