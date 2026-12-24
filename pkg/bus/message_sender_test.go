package bus

import (
	"os"
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/room"
)

func TestBoardSender(t *testing.T) {
	t.Run("accepted author", func(t *testing.T) {
		boardInTempHome(t)
		if err := room.Join(room.Card{ID: "unrelated", Tool: "other", PID: os.Getpid()}); err != nil {
			t.Fatal(err)
		}
		if err := room.Join(room.Card{ID: "resolved", Tool: "selected", PID: os.Getpid()}); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"resolved", "unrelated"} {
			sender := currentMessageSender(name, true)
			if sender.Name != name || sender.Identity == nil || sender.Identity.Session != name {
				t.Fatal(sender)
			}
		}
	})
	for _, tc := range []struct {
		name        string
		speaker     ProcessSpeaker
		cards       []room.Card
		want, chain string
	}{
		{"terminal", ProcessSpeaker{}, nil, "person", ""},
		{"registered", ProcessSpeaker{"person", "tool"}, []room.Card{{ID: "shell:tool", Tool: "tool", PID: 42}, {ID: "reviewer", Tool: "tool", Model: "small", PID: 42}}, "reviewer", "started by owner:person"},
		{"unregistered", ProcessSpeaker{"person", "tool"}, nil, "tool:unknown", "started by owner:person"},
		{"dispatch", ProcessSpeaker{Name: "worker"}, []room.Card{{ID: "job", Member: "worker", Tool: "tool", PID: 42, Principal: "manager"}, {ID: "manager", Role: "conductor", Principal: "person"}}, "worker", "started by manager:manager"},
		{"unknown", ProcessSpeaker{}, nil, "unknown", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			boardInTempHome(t)
			sender := messageSender(tc.speaker, tc.speaker.Name != "", tc.cards, ancestorOnly(42), "person", tc.name == "terminal")
			if sender.Name != tc.want || !strings.Contains(sender.Label(), tc.chain) {
				t.Fatal(sender.Label())
			}
			if err := room.Join(room.Card{ID: "receiver", PID: os.Getpid(), CtlSock: "fake"}); err != nil {
				t.Fatal(err)
			}
			if err := MarkSeen("receiver", 1); err != nil {
				t.Fatal(err)
			}
			var line string
			old := SteerFrame
			SteerFrame = func(_, s string) error { line = s; return nil }
			t.Cleanup(func() { SteerFrame = old })
			if _, err := Send(SendRequest{From: "person", sender: &sender, To: "receiver", Body: "decision"}); err != nil {
				t.Fatal(err)
			}
			posts, err := Posts()
			if err != nil || len(posts) != 1 || posts[0].From != tc.want || posts[0].Identity == nil || !strings.Contains(posts[0].Identity.String(), tc.chain) {
				t.Fatal(posts, err)
			}
			if !strings.HasPrefix(line, "[mb] from "+tc.want) || !strings.Contains(line, tc.chain) {
				t.Fatal(line)
			}
			events, _ := room.Timeline(0)
			last := events[len(events)-1]
			if last.Type != room.EventSteer || last.Actor != tc.want || last.Body != line {
				t.Fatal(last)
			}
		})
	}
}
