package meet

import (
	"github.com/qiangli/yoke/pkg/chat"
	"github.com/qiangli/yoke/pkg/room"
	"strings"
	"testing"
)

func TestHostedHistory(t *testing.T) {
	cards := todayFixture(t)
	*cards = nil
	if _, err := TodaySend(t.Context(), "owner", "manager:9", "local", "message"); err != nil {
		t.Fatal(err)
	}
	v, err := TodayView("owner")
	if err != nil || v["messages"].([]map[string]any)[0]["text"] != "message" || v["can_start"] != nil {
		t.Fatal(v, err)
	}
}
func TestHostedTodayRetry(t *testing.T) {
	todayFixture(t)
	calls := 0
	text := "--approve && echo yes"
	todaySteer = func(c room.Card, from, line string) (chat.SteerReceipt, error) {
		calls++
		if !strings.HasSuffix(line, text) {
			t.Fatal(line)
		}
		return chat.SteerReceipt{TurnStarted: true}, nil
	}
	q := TodayRequest{Op: "send", Seat: "manager:9", ID: "retry", Text: text}
	for range 2 {
		if _, err := q.Run(t.Context(), "owner", nil); err != nil {
			t.Fatal(err)
		}
	}
	q.Text = strings.Repeat("x", 32769)
	if q.Valid() || calls != 1 {
		t.Fatal(calls)
	}
}
