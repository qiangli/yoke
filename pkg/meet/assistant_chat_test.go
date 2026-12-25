// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package meet

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// A-11: The first message starts the assistant once (also when two arrive
// together). Idle does not stop an assistant that is still answering. A
// message arriving while Stop is running waits until Stop returns and starts a
// new session that the old Stop does not end.
func TestAssistantChatStartsAndStops(t *testing.T) {
	var starts, stops atomic.Int32
	lc := NewAssistantChatLifecycle(AssistantChatOptions{
		IdleTimeout: 60 * time.Millisecond,
		Start: func(ctx context.Context) error {
			time.Sleep(15 * time.Millisecond)
			starts.Add(1)
			return nil
		},
		Stop: func(ctx context.Context) error {
			stops.Add(1)
			return nil
		},
	})
	defer lc.Close()

	// Concurrent first messages start exactly once.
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
		t.Fatalf("expected 1 start on concurrent messages, got %d", got)
	}

	// Idle must NOT stop while a turn is in flight.
	lc.BeginTurn()
	time.Sleep(120 * time.Millisecond)
	if stops.Load() != 0 || !lc.Running() {
		t.Fatalf("idle timer stopped assistant while a turn was in flight (stops=%d running=%v)", stops.Load(), lc.Running())
	}
	lc.EndTurn()

	// After the last turn ends, idle stops it once.
	time.Sleep(130 * time.Millisecond)
	if got := stops.Load(); got != 1 || lc.Running() {
		t.Fatalf("expected idle stop after turn ended (stops=%d running=%v)", got, lc.Running())
	}
}

// Review-1 #3 regression test: a message arriving during Stop waits for Stop
// to finish before starting a new session, so the old Stop cannot kill it.
func TestAssistantChatStoppingGapRace(t *testing.T) {
	stopEntered := make(chan struct{})
	releaseStop := make(chan struct{})
	var starts, stops atomic.Int32
	lc := NewAssistantChatLifecycle(AssistantChatOptions{
		IdleTimeout: 40 * time.Millisecond,
		Start: func(ctx context.Context) error {
			starts.Add(1)
			return nil
		},
		Stop: func(ctx context.Context) error {
			n := stops.Add(1)
			if n == 1 {
				close(stopEntered)
				<-releaseStop
			}
			return nil
		},
	})
	defer lc.Close()

	if err := lc.EnsureStarted(context.Background()); err != nil {
		t.Fatal(err)
	}
	<-stopEntered

	// While Stop #1 is still running, a new message arrives.
	errCh := make(chan error, 1)
	go func() {
		errCh <- lc.EnsureStarted(context.Background())
	}()
	time.Sleep(30 * time.Millisecond)
	if got := starts.Load(); got != 1 {
		t.Fatalf("EnsureStarted started a new session BEFORE old Stop returned (starts=%d)", got)
	}
	close(releaseStop)
	if err := <-errCh; err != nil {
		t.Fatal(err)
	}
	if got := starts.Load(); got != 2 || !lc.Running() {
		t.Fatalf("expected new session running after Stop returned (starts=%d running=%v)", got, lc.Running())
	}
}

// A-12: History lives in the real dm-<human>-assistant room on disk and
// survives changing the role holder (tool/model) and reopening from disk.
func TestAssistantChatSurvivesModelChange(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)
	t.Setenv("BASHY_HOME", filepath.Join(tmp, ".bashy"))
	t.Setenv("USER", "owner")

	st1, _, err := openRoleDM("assistant", "owner")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := record(st1, "human", "owner", string(RoleHuman), "hello first model"); err != nil {
		t.Fatal(err)
	}
	// Simulate model/holder change on the room state and save to disk.
	st1.RoleHolders = map[string]string{"assistant": "model-1"}
	if err := st1.save(); err != nil {
		t.Fatal(err)
	}

	// Reopen from disk with a new holder.
	st2, _, err := openRoleDM("assistant", "owner")
	if err != nil {
		t.Fatal(err)
	}
	st2.RoleHolders = map[string]string{"assistant": "model-2"}
	if err := st2.save(); err != nil {
		t.Fatal(err)
	}
	if _, err := record(st2, "human", "owner", string(RoleHuman), "hello second model"); err != nil {
		t.Fatal(err)
	}

	reopened, _, err := openRoleDM("assistant", "owner")
	if err != nil {
		t.Fatal(err)
	}
	if reopened.ID != st1.ID {
		t.Fatalf("expected same durable room ID, got %q vs %q", reopened.ID, st1.ID)
	}
	if reopened.RoleHolders["assistant"] != "model-2" {
		t.Fatalf("expected updated holder model-2, got %q", reopened.RoleHolders["assistant"])
	}
	events, err := readRoomTranscript(reopened.ID)
	if err != nil {
		t.Fatal(err)
	}
	var texts []string
	for _, ev := range events {
		if ev.Kind == "human" {
			texts = append(texts, ev.Text)
		}
	}
	if len(texts) != 2 || texts[0] != "hello first model" || texts[1] != "hello second model" {
		t.Fatalf("expected both messages preserved on disk, got %v", texts)
	}
}

// A-13: Real `bashy meet dm assistant` command supports send, read, follow,
// start and stop with --json, and errors name the next command.
func TestAssistantChatCommands(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)
	t.Setenv("BASHY_HOME", filepath.Join(tmp, ".bashy"))
	t.Setenv("USER", "owner")

	prev := assistantChatController
	assistantChatController = NewAssistantChatLifecycle(AssistantChatOptions{IdleTimeout: time.Minute})
	defer func() {
		_ = assistantChatController.Close()
		assistantChatController = prev
	}()

	runCLI := func(args ...string) (string, error) {
		var buf bytes.Buffer
		cmd := newDMCmd()
		cmd.SetOut(&buf)
		cmd.SetErr(&buf)
		cmd.SetArgs(args)
		err := cmd.Execute()
		return buf.String(), err
	}

	// Unknown subcommand error names the next command.
	if _, err := runCLI("assistant", "bogus", "--json"); err == nil || !strings.Contains(err.Error(), "bashy meet dm assistant") {
		t.Fatalf("expected error naming next command for unknown subcommand, got %v", err)
	}

	// Empty send error names the next command.
	if _, err := runCLI("assistant", "send", "--json"); err == nil || !strings.Contains(err.Error(), "bashy meet dm assistant send") {
		t.Fatalf("expected error naming next command for empty send, got %v", err)
	}

	// start --json
	out, err := runCLI("assistant", "start", "--json")
	if err != nil {
		t.Fatalf("start failed: %v (%s)", err, out)
	}
	var startRes map[string]any
	if err := json.Unmarshal([]byte(out), &startRes); err != nil || startRes["running"] != true {
		t.Fatalf("unexpected start JSON: %q (err=%v)", out, err)
	}

	// send --json
	out, err = runCLI("assistant", "send", "hello from cli", "--json")
	if err != nil {
		t.Fatalf("send failed: %v (%s)", err, out)
	}
	if !strings.Contains(out, `"ok":true`) {
		t.Fatalf("unexpected send JSON: %q", out)
	}

	// read --json
	out, err = runCLI("assistant", "read", "--json")
	if err != nil {
		t.Fatalf("read failed: %v (%s)", err, out)
	}
	if !strings.Contains(out, "hello from cli") {
		t.Fatalf("expected sent message in read --json, got %q", out)
	}

	// follow --json
	out, err = runCLI("assistant", "follow", "--json")
	if err != nil {
		t.Fatalf("follow failed: %v (%s)", err, out)
	}
	if !strings.Contains(out, "hello from cli") {
		t.Fatalf("expected sent message in follow --json, got %q", out)
	}

	// stop --json
	out, err = runCLI("assistant", "stop", "--json")
	if err != nil {
		t.Fatalf("stop failed: %v (%s)", err, out)
	}
	if !strings.Contains(out, `"running":false`) {
		t.Fatalf("unexpected stop JSON: %q", out)
	}
}

// A-14: Keep working placeholder check (full Steward window route checks wait
// for M2 merge).
func TestStewardWindowUnchanged(t *testing.T) {
	if relayDMAddress("steward") != "steward" {
		t.Fatalf("relayDMAddress(steward) = %q, want steward", relayDMAddress("steward"))
	}
	if relayDMAddress("assistant") != "assistant" {
		t.Fatalf("relayDMAddress(assistant) = %q, want assistant", relayDMAddress("assistant"))
	}
}
