package meet

import (
	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/chat"
	"github.com/qiangli/yoke/pkg/role"
	"github.com/qiangli/yoke/pkg/room"
	"strings"
	"testing"
	"time"
)

func todayFixture(t *testing.T) *[]room.Card {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("BASHY_HOME", t.TempDir())
	t.Setenv("BASHY_AGENT_MEMORY_DIR", t.TempDir())
	old, c, send := role.SprintSeats, todayCards, todaySteer
	t.Cleanup(func() { role.SprintSeats, todayCards, todaySteer = old, c, send })
	role.SprintSeats = func(time.Time) ([]role.SprintSeat, error) {
		return []role.SprintSeat{{Number: 9, Open: true, Holder: "manager", Reviewer: "judge", ReviewerSession: "manual", ReviewerStart: "1", Title: "delivery"}, {Number: 10, Ended: true}}, nil
	}
	cards := []room.Card{{ID: "manager", HolderStart: "1", CtlSock: "a"}, {ID: "manual", HolderStart: "1", CtlSock: "b"}}
	todayCards = func() ([]room.Card, error) { return cards, nil }
	return &cards
}
func TestTodaySeats(t *testing.T) {
	todayFixture(t)
	seats, err := TodaySeats()
	if err != nil || len(seats) != 3 || seats[0].ID != "assistant" || seats[1].Task != "delivery" {
		t.Fatal(seats, err)
	}
	if _, err := TodaySend(t.Context(), "owner", "manual", "id", "hello"); err == nil {
		t.Fatal("raw address accepted")
	}
}
func TestTodaySteering(t *testing.T) {
	todayFixture(t)
	calls := 0
	text := "  --test a & b  "
	todaySteer = func(c room.Card, from, line string) (chat.SteerReceipt, error) {
		calls++
		if from != "owner" || !strings.HasSuffix(line, text) || !strings.Contains(line, "reply") {
			t.Fatal(from, line)
		}
		return chat.SteerReceipt{Queued: c.ID == "manual", TurnStarted: c.ID == "manager"}, nil
	}
	for _, x := range []struct{ seat, session, status string }{{"manager:9", "manager", "delivered"}, {"supervisor:9", "manual", "waiting"}} {
		for range 2 {
			r, err := TodaySend(t.Context(), "owner", x.seat, x.session, text)
			if err != nil || r.Status != x.status {
				t.Fatal(r, err)
			}
		}
		if _, err := todayMail("owner", bus.ProvenCaller{Session: x.session, Start: "1"}, x.session, "done"); err != nil {
			t.Fatal(err)
		}
	}
	_, m, _, err := AssistantChatMessages("owner")
	if err != nil || calls != 2 || len(m) != 4 || m[0].Status != "answered" || m[3].Speaker != "judge" || m[2].Text != text {
		t.Fatal(m, calls, err)
	}
}
func TestTodayInbox(t *testing.T) {
	cards := todayFixture(t)
	(*cards)[0].Turn = &room.TurnStop{State: "limit"}
	todaySteer = func(room.Card, string, string) (chat.SteerReceipt, error) {
		t.Fatal("steered stopped session")
		return chat.SteerReceipt{}, nil
	}
	for _, id := range []string{"limited", "offline"} {
		r, err := TodaySend(t.Context(), "owner", "manager:9", id, "hello")
		if err != nil || r.Status != "inbox" || r.Detail == "" {
			t.Fatal(r, err)
		}
		*cards = nil
	}
	*cards = []room.Card{{ID: "new", Member: "manager", CtlSock: "c"}}
	m, err := todayMail("owner", bus.ProvenCaller{Session: "new"}, "", "")
	if err != nil || len(m) != 2 {
		t.Fatal(m, err)
	}
}
func TestTodayAssistant(t *testing.T) {
	todayFixture(t)
	todaySteer = func(c room.Card, from, line string) (chat.SteerReceipt, error) {
		if c.ID != "manager" || !strings.HasSuffix(line, "do X!") {
			t.Fatal(line)
		}
		return chat.SteerReceipt{TurnStarted: true}, nil
	}
	if r, e := TodaySend(t.Context(), "owner", "assistant", "one", "Tell the manager of sprint 9 to do X!"); e != nil || r.Status != "delivered" {
		t.Fatal(r, e)
	}
	if _, e := TodaySend(t.Context(), "owner", "assistant", "two", "How is sprint 9 going?"); e != nil {
		t.Fatal(e)
	}
	_, m, _, _ := AssistantChatMessages("owner")
	if len(m) < 3 || !strings.Contains(m[len(m)-1].Text, "delivery") {
		t.Fatal(m)
	}
}
func TestTodayProof(t *testing.T) {
	todayFixture(t)
	if err := todayOwner(bus.ProvenCaller{Session: "manual"}, nil); err == nil {
		t.Fatal("agent sent as owner")
	}
	if _, err := todayMail("owner", bus.ProvenCaller{Session: "stranger"}, "id", "yes"); err == nil {
		t.Fatal("unmatched reply")
	}
}

func TestTodayNewSprint(t *testing.T) {
	todayFixture(t)
	previous := role.SprintSeats
	todaySteer = func(c room.Card, from, line string) (chat.SteerReceipt, error) {
		if c.ID != "manual" || !strings.HasSuffix(line, "Start a new sprint") {
			t.Fatal(c.ID, line)
		}
		role.SprintSeats = func(now time.Time) ([]role.SprintSeat, error) {
			s, _ := previous(now)
			return append(s, role.SprintSeat{Number: 11, Open: true, Title: "new plan", Holder: "new-manager", Reviewer: "judge"}), nil
		}
		return chat.SteerReceipt{TurnStarted: true}, nil
	}
	if _, err := TodaySend(t.Context(), "owner", "supervisor:9", "new", "Start a new sprint"); err != nil {
		t.Fatal(err)
	}
	list, err := TodaySeats()
	if err != nil || len(list) != 5 || list[3].Name != "new-manager" || list[4].Name != "judge" {
		t.Fatal(list, err)
	}
}
