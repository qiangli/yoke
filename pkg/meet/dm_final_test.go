package meet

import (
	"context"
	"strings"
	"testing"
	"time"
)

func waitDMText(t *testing.T, dm relayDM, text string) {
	t.Helper()
	deadline := time.Now().Add(4 * time.Second)
	for {
		events, err := relayDMRoomEvents(dm.room, false)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range events {
			if strings.Contains(e.Text, text) {
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("missing %q while process alive: %v", text, events)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestDMFinalBeforeExit(t *testing.T) {
	dm := dmProgram(t, `printf '%s\n' '{"type":"assistant","session_id":"s","message":{"content":[{"type":"text","text":"checking"},{"type":"tool_use"}]}}'
printf '%s\n' '{"type":"assistant","session_id":"s","message":{"stop_reason":"end_turn","content":[{"type":"text","text":"complete answer"}]}}'
exec sleep 30
`)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	var ev relayDMEvent
	go func() { defer close(done); ev = runRelayDMTurnResult(ctx, dm, dm.promptAt("", "question")) }()
	defer func() { cancel(); <-done }()
	waitDMText(t, dm, "complete answer")
	waitDMText(t, dm, "still working in the background")
	select {
	case <-done:
		t.Fatal("showing the answer stopped the agent")
	default:
	}
	cancel()
	<-done
	events, err := relayDMRoomEvents(dm.room, false)
	if err != nil || ev.Status != "ok" || !strings.Contains(ev.Text, "complete answer") {
		t.Fatal(ev, err)
	}
	n := 0
	for _, e := range events {
		if e.Status == "error" {
			t.Fatal(e)
		}
		if strings.Contains(e.Text, "complete answer") {
			n++
		}
	}
	if n != 1 {
		t.Fatal(events)
	}
}

func TestDMWaitingSince(t *testing.T) {
	dm := dmProgram(t, "echo done")
	lock := relayDMLock(dm.turnKey())
	lock.Lock()
	done := make(chan struct{})
	go func() { defer close(done); runRelayDMTurn(t.Context(), dm, "next") }()
	defer func() { lock.Unlock(); <-done }()
	waitDMText(t, dm, "Waiting for the previous turn since ")
}
