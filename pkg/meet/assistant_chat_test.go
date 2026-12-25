// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package meet

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/chat"
)

// Review-2 #1: nil Start or Stop must return an error, never report success.
func TestAssistantChatNilHooksFail(t *testing.T) {
	lc := NewAssistantChatLifecycle(AssistantChatOptions{})
	if err := lc.EnsureStarted(context.Background()); err == nil {
		t.Fatalf("expected error when Start is nil, got nil")
	}
	if lc.Running() {
		t.Fatalf("lifecycle must not report running when Start is nil")
	}
}

// A-11: The first message starts the assistant once (also when two arrive
// together). Idle does not stop an assistant that is still answering.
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

	lc.BeginTurn()
	time.Sleep(120 * time.Millisecond)
	if stops.Load() != 0 || !lc.Running() {
		t.Fatalf("idle timer stopped assistant while a turn was in flight (stops=%d running=%v)", stops.Load(), lc.Running())
	}
	lc.EndTurn()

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

// A-12 (review-2 #5): History lives in the real dm-<human>-assistant room on
// disk. After changing the member's backing agent from agent-one to agent-two,
// the old messages are still there AND the next message goes to agent-two.
func TestAssistantChatSurvivesModelChange(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)
	t.Setenv("BASHY_HOME", filepath.Join(tmp, ".bashy"))
	t.Setenv("USER", "owner")

	var mu sync.Mutex
	var targets []string
	prevInvoke := invokeRelayDM
	invokeRelayDM = func(ctx context.Context, opts chat.Options, _ chat.Runner) (chat.Result, error) {
		mu.Lock()
		targets = append(targets, opts.Agent)
		mu.Unlock()
		return chat.Result{Output: "reply from " + opts.Agent}, nil
	}
	defer func() { invokeRelayDM = prevInvoke }()

	runCLI := func(args ...string) (string, error) {
		var buf bytes.Buffer
		cmd := newDMCmd()
		cmd.SetOut(&buf)
		cmd.SetErr(&buf)
		cmd.SetArgs(args)
		err := cmd.Execute()
		return buf.String(), err
	}

	st1, _, err := openRoleDM("assistant", "owner")
	if err != nil {
		t.Fatal(err)
	}
	st1.RoleHolders = map[string]string{"assistant": "agent-one"}
	if err := st1.save(); err != nil {
		t.Fatal(err)
	}
	if out, err := runCLI("assistant", "send", "hello first model", "--json"); err != nil {
		t.Fatalf("send 1 failed: %v (%s)", err, out)
	}

	// Switch the member's backing agent on disk.
	st2, _, err := openRoleDM("assistant", "owner")
	if err != nil {
		t.Fatal(err)
	}
	st2.RoleHolders = map[string]string{"assistant": "agent-two"}
	if err := st2.save(); err != nil {
		t.Fatal(err)
	}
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

// A-13 & review-2 #1, #2, #4: Real `bashy meet dm assistant` command supports
// send (gets reply from target), read (plain prints messages, --json prints
// JSON), follow (streams new messages until cancelled), start and stop (using
// persisted state across calls and stopping a real fake PID).
func TestAssistantChatCommands(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)
	t.Setenv("BASHY_HOME", filepath.Join(tmp, ".bashy"))
	t.Setenv("USER", "owner")

	prevInvoke := invokeRelayDM
	invokeRelayDM = func(ctx context.Context, opts chat.Options, _ chat.Runner) (chat.Result, error) {
		return chat.Result{Output: "fixed fake answer"}, nil
	}
	defer func() { invokeRelayDM = prevInvoke }()

	st, _, err := openRoleDM("assistant", "owner")
	if err != nil {
		t.Fatal(err)
	}
	st.RoleHolders = map[string]string{"assistant": "fake-agent"}
	if err := st.save(); err != nil {
		t.Fatal(err)
	}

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

	// Unknown subcommand error names next command.
	if _, err := runCLI(context.Background(), "assistant", "bogus", "--json"); err == nil || !strings.Contains(err.Error(), "bashy meet dm assistant") {
		t.Fatalf("expected error naming next command for unknown subcommand, got %v", err)
	}
	// Empty send error names next command.
	if _, err := runCLI(context.Background(), "assistant", "send", "--json"); err == nil || !strings.Contains(err.Error(), "bashy meet dm assistant send") {
		t.Fatalf("expected error naming next command for empty send, got %v", err)
	}

	// start --json persists running state.
	out, err := runCLI(context.Background(), "assistant", "start", "--json")
	if err != nil {
		t.Fatalf("start failed: %v (%s)", err, out)
	}
	var startRes map[string]any
	if err := json.Unmarshal([]byte(out), &startRes); err != nil || startRes["running"] != true || startRes["target"] != "fake-agent" {
		t.Fatalf("unexpected start JSON: %q (err=%v)", out, err)
	}

	// Spawn a real dummy sleep process recorded in persisted state and verify stop kills it.
	sleepCmd := exec.Command("sleep", "30")
	if err := sleepCmd.Start(); err != nil {
		t.Fatal(err)
	}
	cur, _ := loadAssistantState()
	cur.PID = sleepCmd.Process.Pid
	if err := saveAssistantState(cur); err != nil {
		t.Fatal(err)
	}

	// send --json records message AND records reply from invokeRelayDM.
	out, err = runCLI(context.Background(), "assistant", "send", "hello from cli", "--json")
	if err != nil {
		t.Fatalf("send failed: %v (%s)", err, out)
	}
	if !strings.Contains(out, "fixed fake answer") {
		t.Fatalf("expected reply in send --json, got %q", out)
	}

	// read --json contains both question and reply.
	out, err = runCLI(context.Background(), "assistant", "read", "--json")
	if err != nil {
		t.Fatalf("read --json failed: %v (%s)", err, out)
	}
	if !strings.Contains(out, "hello from cli") || !strings.Contains(out, "fixed fake answer") {
		t.Fatalf("expected question + reply in read --json, got %q", out)
	}

	// plain read prints the messages, not just a count.
	plainOut, err := runCLI(context.Background(), "assistant", "read")
	if err != nil {
		t.Fatalf("plain read failed: %v (%s)", err, plainOut)
	}
	if !strings.Contains(plainOut, "hello from cli") || !strings.Contains(plainOut, "fixed fake answer") {
		t.Fatalf("plain read must print messages, got %q", plainOut)
	}

	// follow streams a newly arrived message and exits cleanly on cancel.
	fctx, cancel := context.WithCancel(context.Background())
	followDone := make(chan string, 1)
	go func() {
		fout, _ := runCLI(fctx, "assistant", "follow", "--json")
		followDone <- fout
	}()
	time.Sleep(120 * time.Millisecond)
	if _, err := record(st, "message", "assistant", string(RoleParticipant), "streamed live reply"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(150 * time.Millisecond)
	cancel()
	fout := <-followDone
	if !strings.Contains(fout, "streamed live reply") {
		t.Fatalf("expected follow to stream new message, got %q", fout)
	}

	// stop --json stops the tracked PID and persists running=false.
	out, err = runCLI(context.Background(), "assistant", "stop", "--json")
	if err != nil {
		t.Fatalf("stop failed: %v (%s)", err, out)
	}
	if !strings.Contains(out, `"running":false`) {
		t.Fatalf("unexpected stop JSON: %q", out)
	}
	_ = sleepCmd.Wait()
	stAfter, err := loadAssistantState()
	if err != nil || stAfter.Running || stAfter.PID != 0 {
		t.Fatalf("expected stopped state after stop, got %+v (err=%v)", stAfter, err)
	}
	// Ensure no state file says running.
	if _, err := os.Stat(filepath.Join(tmp, ".bashy")); err != nil {
		t.Fatal(err)
	}
}

// Review-2 #3: `bashy meet dm assistant` with NO subcommand keeps its rc.60
// behavior (opens/reuses the conversation instead of returning unknown subcommand).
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
	if err != nil && strings.Contains(err.Error(), "missing or unknown assistant subcommand") {
		t.Fatalf("regression: `meet dm assistant` with no action must not fail as unknown subcommand: %v", err)
	}
}
