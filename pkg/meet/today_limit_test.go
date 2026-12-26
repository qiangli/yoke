package meet

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/chat"
	"github.com/qiangli/yoke/pkg/room"
)

func TestTodayLimitRetry(t *testing.T) {
	cards := todayFixture(t)
	t.Setenv("BASHY_MB_DIR", t.TempDir())
	t.Setenv("BASHY_ROOM_DIR", t.TempDir())
	const inbox = "chat-steer-retry"
	pid := os.Getpid()
	start, ok := room.PIDStart(pid)
	if !ok {
		t.Fatal("no holder start")
	}
	events := filepath.Join(t.TempDir(), "events")
	c := room.Card{ID: "retry", Tool: "fixture", Mode: "interactive", PID: pid, HolderStart: start, CtlSock: filepath.Join(t.TempDir(), "absent"), Caps: []string{chat.SteerInboxPrefix + inbox}, EventsPath: events, Turn: &room.TurnStop{State: "limit", Inferred: true, WindowEnd: time.Now().Add(-time.Hour)}}
	*cards = []room.Card{c}
	seats, err := TodaySeats()
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, s := range seats {
		if s.ID != "session:retry" {
			continue
		}
		b, _ := json.Marshal(s)
		found = s.CanReceiveNow() && strings.Contains(string(b), "plan limit reached earlier, may work again")
	}
	if !found {
		t.Fatal("expired estimate still blocks the session or hides the warning")
	}
	// A stand-in consumes the actual steer inbox and reports a turn start.
	woke := make(chan bool, 1)
	go func() {
		until := time.Now().Add(4 * time.Second)
		for time.Now().Before(until) {
			posts, _, _, err := bus.Unseen(inbox, 10)
			if err == nil && len(posts) == 1 {
				p := posts[0]
				woke <- p.From == "owner" && strings.Contains(p.Body, "Owner mail for session:retry") && strings.HasSuffix(p.Body, "try again") && os.WriteFile(events, []byte(`{"type":"turn.start","data":{}}`+"\n"), 0600) == nil
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
		woke <- false
	}()
	receipt, err := TodayPhoneSend(t.Context(), "owner", "session:retry", "retry1", "try again")
	if !<-woke || err != nil || receipt.Status != "delivered" {
		t.Fatal(receipt, err)
	}
	(*cards)[0].Caps = nil
	(*cards)[0].EventsPath = ""
	receipt, err = TodaySend(t.Context(), "owner", "session:retry", "retry2", "again")
	if err != nil || !strings.Contains(receipt.Detail, "Delivery unconfirmed") {
		t.Fatal(receipt, err)
	}
}
