package meet

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/chat"
	"github.com/qiangli/yoke/pkg/room"
	"github.com/qiangli/yoke/pkg/team"
)

func TestLiveAssistantChat(t *testing.T) {
	const instance = "ae8a7a01-7caa-4a0c-8326-557793c2e8ba"
	for _, kind := range []string{"name", "instance", "sibling-claim", "replacement", "launch", "failure", "wrong-launch", "missing-instance", "ambiguous", "stop"} {
		t.Run(kind, func(t *testing.T) {
			cards := todayFixture(t)
			t.Setenv("BASHY_MEET_DIR", t.TempDir())
			t.Setenv("BASHY_ROOM_DIR", t.TempDir())
			t.Setenv("BASHY_PRINCIPAL", "dhnt:person/owner")
			holder := "fern"
			if strings.Contains(kind, "instance") {
				holder = "instance/" + instance
			}
			cmd := team.NewTeamCmd()
			cmd.SetArgs([]string{"assign", "assistant", "--to", holder})
			if err := cmd.Execute(); err != nil {
				t.Fatal(err)
			}
			if got, _ := team.CurrentAssistant(); got != holder {
				t.Fatal(got)
			}
			start, _ := room.PIDStart(os.Getpid())
			c := room.Card{ID: "window", Member: "fern", Mode: "interactive", PID: os.Getpid(), HolderStart: start, CtlSock: "fixture"}
			*cards = []room.Card{{ID: "task", Member: "fern", Mode: "oneshot", PID: os.Getpid(), HolderStart: start}}
			if kind != "launch" && kind != "failure" && kind != "wrong-launch" {
				*cards = append(*cards, c)
			}
			if kind == "instance" {
				*cards = append(*cards, room.Card{ID: "instance:" + instance, Instance: instance, PID: c.PID, HolderStart: start})
			}
			if kind == "sibling-claim" {
				*cards = append(*cards, room.Card{ID: "instance:" + instance, Nick: "fern", PID: c.PID, HolderStart: start})
			}
			if kind == "ambiguous" {
				other := c
				other.ID = "other"
				*cards = append(*cards, other)
			}
			oldInvoke := invokeRelayDM
			invokeRelayDM = func(context.Context, chat.Options, chat.Runner) (chat.Result, error) {
				t.Error("one-shot invoked")
				return chat.Result{}, errors.New("one-shot")
			}
			oldInterrupt := todayInterrupt
			t.Cleanup(func() { invokeRelayDM = oldInvoke; todayInterrupt = oldInterrupt })
			starts, sends, interrupts := 0, 0, 0
			todayInterrupt = func(target room.Card, from string) error {
				if target.ID != "window" {
					t.Fatal(target)
				}
				interrupts++
				return nil
			}
			launch := func(_ context.Context, name string) (string, error) {
				starts++
				if name != "fern" || kind != "launch" && kind != "failure" && kind != "wrong-launch" {
					t.Fatalf("unexpected launch %s", name)
				}
				if kind == "failure" {
					return "", errors.New("launch failed")
				}
				*cards = append(*cards, c)
				if kind == "wrong-launch" {
					return "other", nil
				}
				return c.ID, nil
			}
			oldSteer := briefSteer
			t.Cleanup(func() { briefSteer = oldSteer })
			briefSteer = func(target room.Card, from, line string) (chat.SteerReceipt, error) {
				if target.ID != "window" || from != "owner" || !strings.Contains(line, "reply ") {
					t.Fatal(target, line)
				}
				sends++
				return chat.SteerReceipt{Queued: true}, nil
			}
			send := func(id string) error {
				_, err := TodaySendWithLauncher(t.Context(), "owner", "assistant", id, "question "+id, launch)
				return err
			}
			err := send("first")
			if kind == "wrong-launch" || kind == "failure" || kind == "missing-instance" || kind == "ambiguous" {
				if err == nil || sends != 0 {
					t.Fatalf("send %d %v", sends, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if err := send("first"); err != nil || sends != 1 {
				t.Fatal(err, sends)
			}
			if kind == "replacement" {
				(*cards)[1].ID = "other"
				if _, err := todayMail("owner", bus.ProvenCaller{Session: "other", Start: start}, "first", "wrong"); err == nil {
					t.Fatal("replacement replied")
				}
				if StopAssistantAnswer("owner", "first", windowKey(c)) == nil || interrupts != 0 {
					t.Fatal("replacement interrupted")
				}
				return
			}
			if kind == "stop" {
				if _, err := AssignTodayAssistant("owner", "other"); err != ErrAssistantAnswering {
					t.Fatal(err)
				}
				view, err := TodayView("owner")
				if err != nil || view["assistant_turn"] != "first" {
					t.Fatal(view, err)
				}
				key := windowKey(c)
				if StopAssistantAnswer("owner", "wrong", key) == nil || StopAssistantAnswer("owner", "first", "stale") == nil {
					t.Fatal("stale stop")
				}
				if err := StopAssistantAnswer("owner", "first", key); err != nil {
					t.Fatal(err)
				}
				if StopAssistantAnswer("owner", "first", key) == nil || interrupts != 1 {
					t.Fatal("stop replay")
				}
				return
			}
			if err := send("second"); err != nil || sends != 2 {
				t.Fatal(err, sends)
			}
			if (kind == "launch" && starts != 1) || (kind != "launch" && starts != 0) {
				t.Fatal(starts)
			}
			caller := bus.ProvenCaller{Session: c.ID, Start: start}
			if kind == "instance" {
				caller.Session = "instance:" + instance
			}
			if _, err := todayMail("owner", bus.ProvenCaller{Session: "task", Start: start}, "first", "wrong"); err == nil {
				t.Fatal("sibling replied")
			}
			for _, id := range []string{"first", "second"} {
				if _, err := todayMail("owner", caller, id, "answer "+id); err != nil {
					t.Fatal(err)
				}
			}
			_, msgs, _, err := AssistantChatMessages("owner")
			if err != nil || len(msgs) != 4 {
				t.Fatalf("%+v %v", msgs, err)
			}
			for i, m := range msgs {
				if m.Today == nil || m.Today.Seat != "assistant" || m.Status != "answered" || m.Today.AgentKey != team.ConversationKey(holder) {
					t.Fatal(i, m)
				}
			}
			view, err := TodayView("owner")
			if err != nil || view["assistant_turn"] != "" || view["working"] != false {
				t.Fatal(view, err)
			}
			if msgs[2].Text != "answer first" || msgs[3].Text != "answer second" {
				t.Fatal(msgs)
			}
		})
	}
}
