package chat

import (
	"bytes"
	"os"
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/room"
)

func TestSteerTurnReceipt(t *testing.T) {
	t.Setenv("BASHY_ROOM_DIR", t.TempDir())
	path := t.TempDir() + "/events"
	event := []byte("{\"type\":\"turn.start\"}\n")
	if err := os.WriteFile(path, event, 0600); err != nil {
		t.Fatal(err)
	}
	if err := room.Join(room.Card{ID: "seat", Nick: "seat", Mode: "interactive", PID: os.Getpid(), CtlSock: "fake", EventsPath: path, Events: true}); err != nil {
		t.Fatal(err)
	}
	old := steerSend
	t.Cleanup(func() { steerSend = old })
	for _, started := range []bool{false, true} {
		steerSend = func(string, string) error {
			if started {
				return os.WriteFile(path, append(event, event...), 0600)
			}
			return nil
		}
		cmd := newChatSteerCmd()
		var b bytes.Buffer
		cmd.SetErr(&b)
		cmd.SetArgs([]string{"seat", "work"})
		if err := cmd.Execute(); err != nil {
			t.Fatal(err)
		}
		want := "bashy chat steer seat --enter"
		if started {
			want = "turn started"
		}
		if !strings.Contains(b.String(), want) {
			t.Errorf("want %s, got %s", want, b.String())
		}
	}
}
