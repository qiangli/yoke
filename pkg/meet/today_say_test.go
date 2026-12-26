package meet

import (
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/chat"
	"github.com/qiangli/yoke/pkg/role"
	"github.com/qiangli/yoke/pkg/room"
)

func TestTodayFollowUp(t *testing.T) {
	todayFixture(t)
	p := bus.ProvenCaller{Session: "manager", Start: "1"}
	todaySteer = func(_ room.Card, _, line string) (chat.SteerReceipt, error) {
		if !strings.Contains(line, "assistant say --json") {
			t.Error("missing command in brief")
		}
		return chat.SteerReceipt{TurnStarted: true}, nil
	}
	if !IsAssistantChatSubcommand("say") {
		t.Error("say not registered")
	}
	if _, err := todayMail("owner", p, "", "ready"); err != nil {
		t.Fatal(err)
	}
	if _, err := TodaySend(t.Context(), "owner", "manager:9", "question", "news?"); err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{"started", "finished"} {
		if _, err := todayMail("owner", p, "question", text); err != nil {
			t.Fatal(err)
		}
	}
	if mail, err := todayMail("owner", p, "", ""); err != nil || len(mail) != 0 {
		t.Fatal(mail, err)
	}
	for range 2 {
		_, msgs, _, err := AssistantChatMessages("owner")
		if err != nil || len(msgs) != 4 || msgs[1].Status != "answered" {
			t.Fatal(msgs, err)
		}
		for i, text := range []string{"ready", "news?", "started", "finished"} {
			m := msgs[i]
			if m.Text != text || m.Today.AgentKey != msgs[1].Today.AgentKey || i != 1 && m.Role != "agent" {
				t.Fatal(m)
			}
		}
	}
}
func TestTodaySayGuard(t *testing.T) {
	cards := windowFixture(t)
	role.SprintSeats = nil
	c := (*cards)[4]
	p := bus.ProvenCaller{Session: c.ID, Start: c.HolderStart}
	if _, err := todayMail("owner", p, "", "before"); err == nil {
		t.Error("uncontacted window")
	}
	todaySteer = func(room.Card, string, string) (chat.SteerReceipt, error) {
		return chat.SteerReceipt{TurnStarted: true}, nil
	}
	if _, err := TodaySend(t.Context(), "owner", "session:"+c.ID, "hello", "hello"); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []bus.ProvenCaller{{Person: true}, {Session: "shell:1", Start: "1"}, {Session: "stranger", Start: p.Start}, {Session: c.ID, Start: "old"}} {
		if _, err := todayMail("owner", bad, "", "wrong"); err == nil {
			t.Error("accepted", bad)
		}
	}
	for _, text := range []string{"  ", strings.Repeat("x", 32769)} {
		if _, err := todayMail("owner", p, "", text); err == nil || !strings.Contains(err.Error(), "say --json") {
			t.Error("bad text", err)
		}
	}
	if _, err := todayMail("owner", p, "", "update"); err != nil {
		t.Fatal(err)
	}
	replacement := (*cards)[14]
	replacement.ID = c.ID
	replacement.Mode = "interactive"
	*cards = []room.Card{replacement}
	if _, err := todayMail("owner", bus.ProvenCaller{Session: c.ID, Start: replacement.HolderStart}, "", "late"); err == nil {
		t.Error("replacement inherited owner contact")
	}
	_, msgs, _, err := AssistantChatMessages("owner")
	if err != nil || len(msgs) != 2 || msgs[0].Status == "answered" || msgs[1].Text != "update" {
		t.Fatal(msgs, err)
	}
}
func TestTodaySayLimit(t *testing.T) {
	todayFixture(t)
	old := nowFn
	t.Cleanup(func() { nowFn = old })
	now := time.Now().UTC().Truncate(time.Second)
	nowFn = func() time.Time { return now }
	p := bus.ProvenCaller{Session: "manager", Start: "1"}
	for range 10 {
		if _, err := todayMail("owner", p, "", "update"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := todayMail("owner", p, "", "extra"); err == nil || !strings.Contains(err.Error(), now.Add(10*time.Minute).Format(time.RFC3339)) {
		t.Fatal("missing retry time", err)
	}
	if _, err := todayMail("owner", bus.ProvenCaller{Session: "manual", Start: "1"}, "", "other"); err != nil {
		t.Fatal(err)
	}
	now = now.Add(10 * time.Minute)
	if _, err := todayMail("owner", p, "", "later"); err != nil {
		t.Fatal(err)
	}
	_, msgs, _, err := AssistantChatMessages("owner")
	if err != nil || len(msgs) != 12 {
		t.Fatal(len(msgs), err)
	}
}
