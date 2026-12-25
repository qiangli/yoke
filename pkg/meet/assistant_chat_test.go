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

	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/chat"
)

func setupAssistantRoleHolder(t *testing.T, holder *string) {
	t.Helper()
	prev := bus.HostRoles
	bus.HostRoles = func() []bus.HostRole {
		return []bus.HostRole{{Label: "assistant", Topic: "assistant.host", Holder: *holder}}
	}
	t.Cleanup(func() { bus.HostRoles = prev })
}

// A-11 (review-3): Two concurrent `dm assistant send` calls run through
// runRelayDMTurn's turn lock one after the other (max concurrent = 1), both are
// answered, the second sees the first in its brief, and `stop` reports nothing
// is running (no lasting assistant process).
func TestAssistantChatStartsAndStops(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)
	t.Setenv("BASHY_HOME", filepath.Join(tmp, ".bashy"))
	t.Setenv("BASHY_AGENT_MEMORY_DIR", t.TempDir())
	t.Setenv("USER", "owner")

	holder := "fake-assistant"
	setupAssistantRoleHolder(t, &holder)

	var inFlight, maxInFlight atomic.Int32
	var mu sync.Mutex
	var prompts []string
	prevInvoke := invokeRelayDM
	invokeRelayDM = func(_ context.Context, opts chat.Options, _ chat.Runner) (chat.Result, error) {
		cur := inFlight.Add(1)
		for {
			m := maxInFlight.Load()
			if cur <= m || maxInFlight.CompareAndSwap(m, cur) {
				break
			}
		}
		time.Sleep(25 * time.Millisecond)
		mu.Lock()
		prompts = append(prompts, opts.Instruction)
		mu.Unlock()
		inFlight.Add(-1)
		return chat.Result{Output: "answered"}, nil
	}
	t.Cleanup(func() { invokeRelayDM = prevInvoke })

	runCLI := func(args ...string) (string, error) {
		var buf bytes.Buffer
		cmd := newDMCmd()
		cmd.SetOut(&buf)
		cmd.SetErr(&buf)
		cmd.SetArgs(args)
		err := cmd.Execute()
		return buf.String(), err
	}

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		if out, err := runCLI("assistant", "send", "first question", "--json"); err != nil {
			t.Errorf("send 1 failed: %v (%s)", err, out)
		}
	}()
	time.Sleep(10 * time.Millisecond)
	go func() {
		defer wg.Done()
		if out, err := runCLI("assistant", "send", "second question", "--json"); err != nil {
			t.Errorf("send 2 failed: %v (%s)", err, out)
		}
	}()
	wg.Wait()

	if got := maxInFlight.Load(); got != 1 {
		t.Fatalf("expected concurrent sends serialized (maxInFlight=1), got %d", got)
	}
	mu.Lock()
	if len(prompts) != 2 {
		mu.Unlock()
		t.Fatalf("expected 2 prompts, got %d", len(prompts))
	}
	secondPrompt := prompts[1]
	mu.Unlock()
	if !strings.Contains(secondPrompt, "first question") {
		t.Fatalf("expected second turn's brief to contain first question, got %q", secondPrompt)
	}

	stopOut, err := runCLI("assistant", "stop", "--json")
	if err != nil {
		t.Fatalf("stop failed: %v (%s)", err, stopOut)
	}
	if !strings.Contains(stopOut, "Nothing is running.") {
		t.Fatalf("expected stop to state nothing is running, got %q", stopOut)
	}
}

// A-12 (review-3): History lives in the real dm-<human>-assistant room on disk.
// After changing the role holder from agent-one to agent-two, the old messages
// remain and the next message goes to agent-two.
func TestAssistantChatSurvivesModelChange(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)
	t.Setenv("BASHY_HOME", filepath.Join(tmp, ".bashy"))
	t.Setenv("BASHY_AGENT_MEMORY_DIR", t.TempDir())
	t.Setenv("USER", "owner")

	holder := "agent-one"
	setupAssistantRoleHolder(t, &holder)

	var mu sync.Mutex
	var targets []string
	prevInvoke := invokeRelayDM
	invokeRelayDM = func(_ context.Context, opts chat.Options, _ chat.Runner) (chat.Result, error) {
		mu.Lock()
		targets = append(targets, opts.Agent)
		mu.Unlock()
		return chat.Result{Output: "reply from " + opts.Agent}, nil
	}
	t.Cleanup(func() { invokeRelayDM = prevInvoke })

	runCLI := func(args ...string) (string, error) {
		var buf bytes.Buffer
		cmd := newDMCmd()
		cmd.SetOut(&buf)
		cmd.SetErr(&buf)
		cmd.SetArgs(args)
		err := cmd.Execute()
		return buf.String(), err
	}

	if out, err := runCLI("assistant", "send", "hello first model", "--json"); err != nil {
		t.Fatalf("send 1 failed: %v (%s)", err, out)
	}
	holder = "agent-two"
	if out, err := runCLI("assistant", "send", "hello second model", "--json"); err != nil {
		t.Fatalf("send 2 failed: %v (%s)", err, out)
	}

	readOut, err := runCLI("assistant", "read", "--json")
	if err != nil {
		t.Fatalf("read failed: %v (%s)", err, readOut)
	}
	for _, want := range []string{"hello first model", "reply from agent-one", "hello second model", "reply from agent-two"} {
		if !strings.Contains(readOut, want) {
			t.Fatalf("expected %q in read --json, got %s", want, readOut)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(targets) != 2 || targets[0] != "agent-one" || targets[1] != "agent-two" {
		t.Fatalf("expected turns routed to [agent-one agent-two], got %v", targets)
	}
}

// A-13 (review-3): Real `bashy meet dm assistant` command supports start (says
// who will answer without claiming a running process), send (uses runRelayDMTurn),
// read (plain prints messages, --json prints JSON), follow (streams new messages
// at observePoll until cancelled), and stop (says nothing is running).
func TestAssistantChatCommands(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)
	t.Setenv("BASHY_HOME", filepath.Join(tmp, ".bashy"))
	t.Setenv("BASHY_AGENT_MEMORY_DIR", t.TempDir())
	t.Setenv("USER", "owner")

	holder := "fake-agent"
	setupAssistantRoleHolder(t, &holder)

	prevInvoke := invokeRelayDM
	invokeRelayDM = func(_ context.Context, opts chat.Options, _ chat.Runner) (chat.Result, error) {
		return chat.Result{Output: "fixed fake answer"}, nil
	}
	t.Cleanup(func() { invokeRelayDM = prevInvoke })

	runCLI := func(ctx context.Context, args ...string) (string, error) {
		var buf bytes.Buffer
		cmd := newDMCmd()
		cmd.SetOut(&buf)
		cmd.SetErr(&buf)
		cmd.SetArgs(args)
		cmd.SetContext(ctx)
		err := cmd.Execute()
		return buf.String(), err
	}

	if _, err := runCLI(context.Background(), "assistant", "bogus", "--json"); err == nil || !strings.Contains(err.Error(), "bashy meet dm assistant") {
		t.Fatalf("expected error naming next command for unknown subcommand, got %v", err)
	}
	if _, err := runCLI(context.Background(), "assistant", "send", "--json"); err == nil || !strings.Contains(err.Error(), "bashy meet dm assistant send") {
		t.Fatalf("expected error naming next command for empty send, got %v", err)
	}

	out, err := runCLI(context.Background(), "assistant", "start", "--json")
	if err != nil {
		t.Fatalf("start failed: %v (%s)", err, out)
	}
	var startRes map[string]any
	if err := json.Unmarshal([]byte(out), &startRes); err != nil || startRes["running"] != false || startRes["target"] != "fake-agent" {
		t.Fatalf("unexpected start JSON: %q (err=%v)", out, err)
	}

	out, err = runCLI(context.Background(), "assistant", "send", "hello from cli", "--json")
	if err != nil {
		t.Fatalf("send failed: %v (%s)", err, out)
	}
	if !strings.Contains(out, "fixed fake answer") {
		t.Fatalf("expected reply in send --json, got %q", out)
	}

	out, err = runCLI(context.Background(), "assistant", "read", "--json")
	if err != nil {
		t.Fatalf("read --json failed: %v (%s)", err, out)
	}
	if !strings.Contains(out, "hello from cli") || !strings.Contains(out, "fixed fake answer") {
		t.Fatalf("expected question + reply in read --json, got %q", out)
	}

	plainOut, err := runCLI(context.Background(), "assistant", "read")
	if err != nil {
		t.Fatalf("plain read failed: %v (%s)", err, plainOut)
	}
	if !strings.Contains(plainOut, "hello from cli") || !strings.Contains(plainOut, "fixed fake answer") {
		t.Fatalf("plain read must print messages, got %q", plainOut)
	}

	dm, err := ensureRelayDM("assistant", "owner")
	if err != nil {
		t.Fatal(err)
	}
	fctx, cancel := context.WithCancel(context.Background())
	followDone := make(chan string, 1)
	go func() {
		fout, _ := runCLI(fctx, "assistant", "follow", "--json")
		followDone <- fout
	}()
	time.Sleep(observePoll / 2)
	if err := appendRelayDMRoomEvent(dm.room, "assistant", relayDMEvent{
		Speaker: "assistant", Role: "assistant", Text: "streamed live reply", Status: "ok",
	}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(observePoll + 150*time.Millisecond)
	cancel()
	fout := <-followDone
	if !strings.Contains(fout, "streamed live reply") {
		t.Fatalf("expected follow to stream new message, got %q", fout)
	}

	out, err = runCLI(context.Background(), "assistant", "stop", "--json")
	if err != nil {
		t.Fatalf("stop failed: %v (%s)", err, out)
	}
	if !strings.Contains(out, `"running":false`) || !strings.Contains(out, "Nothing is running.") {
		t.Fatalf("unexpected stop JSON: %q", out)
	}
}

// Review-3 #6: `bashy meet dm assistant` with NO subcommand keeps rc.60
// behavior — opens/reuses the cold Meet DM conversation.
func TestAssistantDMNoActionStillOpensConversation(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)
	t.Setenv("BASHY_HOME", filepath.Join(tmp, ".bashy"))
	t.Setenv("USER", "owner")
	t.Setenv("BASHY_AGENT_ID", "owner")

	prevLive := dmPeerLive
	dmPeerLive = func(string) (bool, error) { return false, nil }
	defer func() { dmPeerLive = prevLive }()

	var buf bytes.Buffer
	cmd := newDMCmd()
	cmd.SetOut(&buf)
	cmd.SetErr(&buf)
	cmd.SetArgs([]string{"assistant"})
	err := cmd.Execute()
	if err != nil {
		// On a sandbox without assistant in the fleet catalog, rc.60's resolveSeatTarget
		// returns its normal seat error (never "missing or unknown assistant subcommand").
		if strings.Contains(err.Error(), "missing or unknown assistant subcommand") {
			t.Fatalf("regression: `meet dm assistant` with no action routed to runAssistantDM: %v", err)
		}
		return
	}
	if !strings.Contains(buf.String(), "Meet DM with assistant") {
		t.Fatalf("expected rc.60 DM output, got %q", buf.String())
	}
}
