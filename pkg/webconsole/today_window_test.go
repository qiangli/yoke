package webconsole

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/room"
)

func TestTodayWindowPhone(t *testing.T) {
	t.Setenv("BASHY_ROOM_DIR", t.TempDir())
	h, _, cookie, _ := todayPhoneFixture(t)
	c := room.Card{ID: "claude-00000002", Tool: "claude", CtlSock: "fixture", Mode: "interactive", Joined: time.Now().UTC().Format(time.RFC3339), PID: os.Getpid()}
	c.HolderStart, _ = room.PIDStart(c.PID)
	if err := room.Join(c); err != nil {
		t.Fatal(err)
	}
	check := func(want bool) {
		t.Helper()
		w := teamReq(h, "GET", "/api/today/chat/messages", "localhost", "", "", cookie, false)
		if w.Code != 200 || strings.Contains(w.Body.String(), "session:"+c.ID) != want {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	check(true)
	if err := room.SetTurn(c, &room.TurnStop{State: "terminal"}); err != nil {
		t.Fatal(err)
	}
	check(false)
}
