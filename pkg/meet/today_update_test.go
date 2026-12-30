package meet

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/agentpool"
	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/chat"
	"github.com/qiangli/yoke/pkg/room"
)

func TestTodayUpdateReply(t *testing.T) {
	cards := todayFixture(t)
	dir, err := agentpool.DefaultDir()
	if err != nil {
		t.Fatal(err)
	}
	if err = os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	state := `{"sessions":[{"id":"manager","agent":{"name":"worker"},"lease":"active","request":{"today":true}}]}`
	if err = os.WriteFile(filepath.Join(dir, "state.json"), []byte(state), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := todayMail("owner", bus.ProvenCaller{Session: "manager", Start: "1"}, "", "ready"); err != nil {
		t.Fatal(err)
	}
	view, err := TodayView("owner")
	if err != nil {
		t.Fatal(err)
	}
	update, _ := view["messages"].([]map[string]any)[0]["update_id"].(string)
	if update == "" {
		t.Fatal("no reply address")
	}
	calls := 0
	todaySteer = func(c room.Card, from, line string) (chat.SteerReceipt, error) {
		calls++
		if c.ID != "manager" || from != "owner" || !strings.Contains(line, "not approval") || !strings.HasSuffix(line, "continue") {
			t.Fatal(c.ID, from, line)
		}
		return chat.SteerReceipt{TurnStarted: true}, nil
	}
	for _, send := range []func(context.Context, string, string, string, string) (TodayReceipt, error){TodaySend, TodayPhoneSend} {
		r, err := send(t.Context(), "owner", update, "retry", "continue")
		if err != nil || r.Seat != "member:worker" {
			t.Fatal(r, err)
		}
		if _, err = send(t.Context(), "owner", "update.missing", "bad", "continue"); err == nil {
			t.Fatal("unknown update accepted")
		}
	}
	view, err = TodayView("owner")
	if err != nil || view["messages"].([]map[string]any)[1]["recipient"] != "member:worker" {
		t.Fatal(view, err)
	}
	dm, err := ensureRelayDM("assistant", "owner")
	if err != nil {
		t.Fatal(err)
	}
	(*cards)[0].HolderStart = "2"
	if _, err = TodayPhoneSend(t.Context(), "owner", update, "other", "continue"); err == nil {
		t.Fatal("redirected to replacement")
	}
	*cards = nil
	if _, err = TodayPhoneSend(t.Context(), "owner", update, "offline", "continue"); err == nil {
		t.Fatal("phone queued an offline reply")
	}
	if r, err := TodaySend(t.Context(), "owner", update, "offline", "continue"); err != nil || r.Status != "inbox" {
		t.Fatal(r, err)
	}
	if prompt := nextAssistantPrompt(t, dm); strings.Contains(prompt, "bashy mb send worker") {
		t.Fatal("answered update still open", prompt)
	}
	if calls != 1 {
		t.Fatal(calls)
	}
}

func TestTodayOpenUpdates(t *testing.T) {
	todayFixture(t)
	dm, err := ensureRelayDM("assistant", "owner")
	if err != nil {
		t.Fatal(err)
	}
	seat := TodaySeat{ID: "member:worker", Name: "worker", card: room.Card{ID: "worker", HolderStart: "1"}}
	if err = appendTodayUpdate(dm, seat, nil, "ready"); err != nil {
		t.Fatal(err)
	}
	prompt := nextAssistantPrompt(t, dm)
	if !strings.Contains(prompt, "bashy mb send worker") || !strings.Contains(prompt, "update.") {
		t.Fatal(prompt)
	}
}

func nextAssistantPrompt(t *testing.T, dm relayDM) string {
	t.Helper()
	if err := appendRelayDMRoomEvent(dm.room, dm.Agent, relayDMEvent{request: "q", Role: "user", Text: "continue"}); err != nil {
		t.Fatal(err)
	}
	prompt, err := dm.promptAt("q", "continue")()
	if err != nil {
		t.Fatal(err)
	}
	return prompt
}
