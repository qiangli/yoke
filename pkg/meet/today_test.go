package meet

import (
	"encoding/json"
	"fmt"
	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/chat"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/role"
	"github.com/qiangli/yoke/pkg/room"
	"github.com/qiangli/yoke/pkg/team"
	"os"
	"strings"
	"testing"
	"time"
)

func todayFixture(t *testing.T) *[]room.Card {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("BASHY_HOME", t.TempDir())
	t.Setenv("BASHY_AGENT_MEMORY_DIR", t.TempDir())
	for _, key := range []string{"BASHY_AGENT", "BASHY_AGENT_ID", "WEAVE_AGENT", "BASHY_INSTANCE", "BASHY_PRINCIPAL"} {
		t.Setenv(key, "")
	}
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
	cards := todayFixture(t)
	seats, err := TodaySeats()
	if err != nil || len(seats) != 3 || seats[0].ID != "assistant" || seats[1].Task != "delivery" {
		t.Fatal(seats, err)
	}
	for _, live := range []bool{true, false} {
		raw, _ := json.Marshal(seats[1])
		if !strings.Contains(string(raw), fmt.Sprintf(`"live":%t`, live)) {
			t.Fatalf("live=%t expected in %s", live, raw)
		}
		*cards = nil
		seats, err = TodaySeats()
		if err != nil || len(seats) != 3 {
			t.Fatal(seats, err)
		}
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

const (
	keptStartAssistant  = "No live session. Your message is kept. Start your assistant on your computer so it can read it."
	keptResumeAssistant = "Session stopped or limited. Your message is kept. Resume your assistant on your computer so it can read it."
	keptStartManager    = "No live session. Your message is kept. Start the manager of sprint 9 (manager) on your computer so it can read it."
	keptResumeManager   = "Session stopped or limited. Your message is kept. Resume the manager of sprint 9 (manager) on your computer so it can read it."
)

// The assistant is refused before a message is kept unless its session can
// take mail, so its two sentences are checked where they are built.
func checkKeptAssistant(t *testing.T) {
	t.Helper()
	dest := TodaySeat{ID: "assistant", Name: "helper"}
	if got := todayKeptDetail(dest, false); got != keptStartAssistant {
		t.Fatal(got)
	}
	if got := todayKeptDetail(dest, true); got != keptResumeAssistant {
		t.Fatal(got)
	}
}

func TestTodayInbox(t *testing.T) {
	cards := todayFixture(t)
	(*cards)[0].Turn = &room.TurnStop{State: "limit"}
	todaySteer = func(room.Card, string, string) (chat.SteerReceipt, error) {
		t.Fatal("steered stopped session")
		return chat.SteerReceipt{}, nil
	}
	checkKeptAssistant(t)
	for _, x := range []struct{ id, detail string }{{"limited", keptResumeManager}, {"offline", keptStartManager}} {
		r, err := TodaySend(t.Context(), "owner", "manager:9", x.id, "hello")
		// The page shows this line, also on a phone away from the computer:
		// it says what to do there and to whom, not which command to type.
		if err != nil || r.Status != "inbox" || r.Detail != x.detail {
			t.Fatal(r, err)
		}
		*cards = nil
	}
	*cards = []room.Card{{ID: "new", Member: "manager", CtlSock: "c", HolderStart: "2"}}
	m, err := todayMail("owner", bus.ProvenCaller{Session: "new", Start: "2"}, "", "")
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

func TestTodaySender(t *testing.T) {
	todayFixture(t)
	for _, tc := range []struct {
		p    bus.ProvenCaller
		want string
	}{{bus.ProvenCaller{Person: true}, "owner"}, {bus.ProvenCaller{Session: "manager", Start: "live"}, "manager"}, {bus.ProvenCaller{}, "Unverified caller"}} {
		e := assistantSender("owner", tc.p, nil)
		if e.Speaker != tc.want || (e.Role == "user") != tc.p.Person {
			t.Fatal(e)
		}
	}
}
func TestTodayInboxResume(t *testing.T) {
	cards := todayFixture(t)
	t.Setenv("USER", "owner")
	checkKeptAssistant(t)
	*cards = []room.Card{{ID: "manager", HolderStart: "1", CtlSock: "sock", Turn: &room.TurnStop{State: "limit"}}}
	if r, err := TodaySend(t.Context(), "owner", "manager:9", "stopped", "first"); err != nil || r.Detail != keptResumeManager {
		t.Fatal(r, err)
	}
	if _, err := todayMail("owner", bus.ProvenCaller{Session: "manager", Start: "1"}, "stopped", "done"); err != nil {
		t.Fatal(err)
	}
	*cards = nil
	if r, err := TodaySend(t.Context(), "owner", "manager:9", "queued", "finish work"); err != nil || r.Detail != keptStartManager {
		t.Fatal(r, err)
	}
	*cards = []room.Card{{ID: "manager", HolderStart: "1", CtlSock: "sock"}}
	if got := resumeTodayMail("manager"); !strings.Contains(got, `"finish work"`) || !strings.Contains(got, "reply queued") {
		t.Fatal(got)
	}
	if got := resumeTodayMail("other"); got != "" {
		t.Fatal(got)
	}
	if _, err := todayMail("owner", bus.ProvenCaller{Session: "manager", Start: "1"}, "queued", "done"); err != nil {
		t.Fatal(err)
	}
	if got := resumeTodayMail("manager"); got != "" {
		t.Fatal(got)
	}
}

func TestTodayBoardReader(t *testing.T) {
	cards := todayFixture(t)
	t.Setenv("BASHY_PRINCIPAL", "dhnt:person/owner")
	cmd := team.NewTeamCmd()
	cmd.SetArgs([]string{"assign", "assistant", "--to", "helper"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	start, _ := room.PIDStart(os.Getpid())
	*cards = append(*cards, room.Card{ID: "helper", PID: os.Getpid(), HolderStart: start, CtlSock: "fixture"})
	before, run := role.SprintProgress, briefSteer
	t.Cleanup(func() { role.SprintProgress = before; briefSteer = run })
	role.SprintProgress = func(n int64) string {
		if n != 9 {
			t.Fatal(n)
		}
		return "1 done, 2 in work, 3 blocked. Last note: waiting for review"
	}
	briefSteer = func(c room.Card, from, line string) (chat.SteerReceipt, error) {
		if !strings.Contains(line, "bashy sprint show") || !strings.Contains(line, "waiting for review") {
			t.Fatal(line)
		}
		return chat.SteerReceipt{Queued: true}, nil
	}
	if _, e := TodaySend(t.Context(), "owner", "assistant", "one", "How is sprint 9 going?"); e != nil {
		t.Fatal(e)
	}
	if _, e := TodaySend(t.Context(), "owner", "assistant", "two", "What is blocking sprint 9 now?"); e != nil {
		t.Fatal(e)
	}
	if _, err := todayMail("owner", bus.ProvenCaller{Session: "helper", Start: start}, "two", "ready for review"); err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(2 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		_, msgs, busy, err := AssistantChatMessages("owner")
		if !busy {
			if err != nil || len(msgs) != 4 || !strings.Contains(msgs[1].Text, "3 blocked") || msgs[3].Text != "ready for review" {
				t.Fatal(msgs, err)
			}
			break
		}
		if time.Now().After(end) {
			t.Fatal("still working")
		}
	}
}

func TestTodayAgentName(t *testing.T) {
	todayFixture(t)
	t.Setenv("BASHY_FLEET_DIR", t.TempDir())
	if err := fleet.New().SaveAgent(fleet.Agent{Name: "seat-opaque", Nick: "Maya", Tool: "claude", Model: "fixture"}); err != nil {
		t.Fatal(err)
	}
	dm, err := ensureRelayDM("assistant", "owner")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"seat-opaque", "expired-session"} {
		if err = appendRelayDMRoomEvent(dm.room, "assistant", relayDMEvent{Speaker: name, Role: "agent", Text: "question"}); err != nil {
			t.Fatal(err)
		}
	}
	v, err := TodayView("owner")
	if err != nil {
		t.Fatal(err)
	}
	msgs := v["messages"].([]map[string]any)
	if len(msgs) != 2 || msgs[0]["speaker"] != "Maya" || msgs[1]["speaker"] != "Agent" {
		t.Fatal(msgs)
	}
}

func TestTodayPinnedManager(t *testing.T) {
	cards := todayFixture(t)
	pid := os.Getpid()
	start, ok := room.PIDStart(pid)
	if !ok || start == "" {
		t.Skip("no process start time")
	}
	const pin = "1b48ac73-a409-4eea-8251-b250bb6472ad"
	role.SprintSeats = func(time.Time) ([]role.SprintSeat, error) {
		return []role.SprintSeat{{Number: 9, Open: true, Holder: "manager", HolderInstance: pin}}, nil
	}
	*cards = []room.Card{{ID: "instance:" + pin, Nick: "manager", PID: pid, HolderStart: start}, {ID: "manager", PID: pid, HolderStart: start, CtlSock: "control"}}
	calls := 0
	todaySteer = func(c room.Card, from, text string) (chat.SteerReceipt, error) {
		calls++
		if c.ID != "manager" || c.CtlSock != "control" {
			t.Fatal("wrong session")
		}
		return chat.SteerReceipt{TurnStarted: true}, nil
	}
	receipt, err := TodaySend(t.Context(), "owner", "manager:9", "hello", "Check progress")
	if err != nil || receipt.Status != "delivered" || calls != 1 {
		t.Fatal(receipt.Status, err, calls)
	}
}

func TestTodayAssistantFinishesFirst(t *testing.T) {
	todayFixture(t)
	dm, err := ensureRelayDM("assistant", "owner")
	if err != nil {
		t.Fatal(err)
	}
	assistantMarkWorking(dm.room.ID, 1)
	defer assistantMarkWorking(dm.room.ID, -1)
	if _, err := AssignTodayAssistant("owner", "other"); err != ErrAssistantAnswering {
		t.Fatalf("during a turn: %v", err)
	}
}

func TestTodayPhoneDelivery(t *testing.T) {
	cards := todayFixture(t)
	calls := 0
	todaySteer = func(c room.Card, from, line string) (chat.SteerReceipt, error) {
		calls++
		if c.ID != "manager" || !strings.HasSuffix(line, "hello") {
			t.Fatal(c.ID, line)
		}
		return chat.SteerReceipt{TurnStarted: true}, nil
	}
	if rec, err := TodayPhoneSend(t.Context(), "owner", "manager:9", "phone1", "hello"); err != nil || rec.Status != "delivered" {
		t.Fatal(rec, err)
	}
	*cards = nil
	for _, seat := range []string{"manager:9", "assistant", "", "unknown"} {
		if _, err := TodayPhoneSend(t.Context(), "owner", seat, "phone2", "tell manager 9 to work"); err == nil {
			t.Fatal(seat)
		}
	}
	_, msgs, _, err := AssistantChatMessages("owner")
	if err != nil || calls != 1 || len(msgs) != 1 {
		t.Fatal(err, calls, len(msgs))
	}
}
