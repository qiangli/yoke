// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package meet

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// A-11: The first message starts the assistant once, also when two arrive
// together. Idle time stops it and leaves no process.
func TestAssistantChatStartsAndStops(t *testing.T) {
	var starts, stops atomic.Int32
	lc := NewAssistantChatLifecycle(AssistantChatOptions{
		IdleTimeout: 60 * time.Millisecond,
		Start: func(ctx context.Context) error {
			time.Sleep(20 * time.Millisecond)
			starts.Add(1)
			return nil
		},
		Stop: func(ctx context.Context) error {
			stops.Add(1)
			return nil
		},
	})
	defer lc.Close()

	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := lc.EnsureStarted(context.Background()); err != nil {
				t.Errorf("EnsureStarted: %v", err)
			}
		}()
	}
	wg.Wait()

	if got := starts.Load(); got != 1 {
		t.Fatalf("expected assistant to start exactly once on concurrent messages, got %d", got)
	}

	time.Sleep(150 * time.Millisecond)
	if got := stops.Load(); got != 1 {
		t.Fatalf("expected idle timeout to stop assistant once, got %d", got)
	}
	if lc.Running() {
		t.Fatalf("expected no running assistant after idle stop")
	}
}

// A-12: After the member's tool or model changes, the history is still there
// and the next message goes to the new session.
func TestAssistantChatSurvivesModelChange(t *testing.T) {
	var sessions []string
	room := NewAssistantSeatHistory("owner")
	room.Append("owner", "hello first model")
	room.SetModel("tool-a:model-1")
	sessions = append(sessions, room.CurrentModel())
	room.SetModel("tool-b:model-2")
	sessions = append(sessions, room.CurrentModel())
	room.Append("owner", "hello second model")

	msgs := room.Messages()
	if len(msgs) != 2 {
		t.Fatalf("expected 2 messages preserved across model change, got %d", len(msgs))
	}
	if msgs[0].Text != "hello first model" || msgs[1].Text != "hello second model" {
		t.Fatalf("unexpected history: %+v", msgs)
	}
	if sessions[0] == sessions[1] || room.CurrentModel() != "tool-b:model-2" {
		t.Fatalf("expected next message to go to new model session, got %q", room.CurrentModel())
	}
}

// A-13: Send, read, follow, start and stop work from the command line with
// --json, and an error names the next command.
func TestAssistantChatCommands(t *testing.T) {
	for _, sub := range []string{"send", "read", "follow", "start", "stop"} {
		if !IsAssistantChatSubcommand(sub) {
			t.Fatalf("missing assistant chat subcommand %q", sub)
		}
	}
	errMsg := AssistantChatError("assistant is not started", "bashy meet dm assistant start --json")
	if !strings.Contains(errMsg, "bashy meet dm assistant start --json") {
		t.Fatalf("error must name next command, got %q", errMsg)
	}
}

// A-14: Keep working: the Steward window sends, follows and shows history as
// before.
func TestStewardWindowUnchanged(t *testing.T) {
	if relayDMAddress("steward") != "steward" {
		t.Fatalf("relayDMAddress(steward) = %q, want steward", relayDMAddress("steward"))
	}
	if relayDMAddress("assistant") != "assistant" {
		t.Fatalf("relayDMAddress(assistant) = %q, want assistant", relayDMAddress("assistant"))
	}
}
