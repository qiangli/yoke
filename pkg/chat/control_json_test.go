package chat

import (
	"bytes"
	"encoding/json"
	"os"
	"testing"

	"github.com/qiangli/yoke/pkg/agentpty"
	"github.com/qiangli/yoke/pkg/room"
)

func TestChatSteerAndInterruptJSON(t *testing.T) {
	frames := steerAPIEnv(t)
	card := room.Card{ID: "test-session", PID: os.Getpid(), CtlSock: "ctl"}
	if err := room.Join(card); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		args  []string
		key   string
		value any
		frame string
	}{
		{[]string{"hello"}, "queued", false, agentpty.TextFrame("[steer] from conductor: hello")},
		{[]string{"--enter"}, "turn_started", false, agentpty.EnterFrame(false)},
		{nil, "sent", "ESC", agentpty.VerbatimFrame([]byte{0x1b})},
	} {
		cmd := newChatSteerCmd()
		if tt.args == nil {
			cmd = newChatInterruptCmd()
		}
		var out, stderr bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetErr(&stderr)
		cmd.SetArgs(append([]string{"--json", card.ID}, tt.args...))
		if err := cmd.Execute(); err != nil {
			t.Fatal(err)
		}
		var got map[string]any
		if err := json.Unmarshal(out.Bytes(), &got); err != nil || got["id"] != card.ID || got[tt.key] != tt.value || stderr.Len() != 0 {
			t.Fatalf("receipt=%s stderr=%s err=%v", out.String(), stderr.String(), err)
		}
		if len(*frames) != 1 || (*frames)[0] != "ctl|"+tt.frame {
			t.Fatalf("sent %q", *frames)
		}
		*frames = nil
	}
}
