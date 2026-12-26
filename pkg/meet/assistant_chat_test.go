// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package meet

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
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

// A message sent while the assistant still answers the one before it waits, and
// then its brief holds that answer. It holds neither the message itself nor the
// ones sent after it: those have their own turns.
func TestAssistantChatWaitingMessageSeesTheAnswerBefore(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)
	t.Setenv("BASHY_HOME", filepath.Join(tmp, ".bashy"))
	t.Setenv("BASHY_AGENT_MEMORY_DIR", t.TempDir())
	holder := "fake-assistant"
	setupAssistantRoleHolder(t, &holder)

	prompts := make(chan string, 3)
	firstRuns, release := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	prevInvoke := invokeRelayDM
	invokeRelayDM = func(_ context.Context, opts chat.Options, _ chat.Runner) (chat.Result, error) {
		prompts <- opts.Instruction
		if calls.Add(1) == 1 {
			close(firstRuns)
			<-release
			return chat.Result{Output: "the shop opens at nine"}, nil
		}
		return chat.Result{Output: "answered"}, nil
	}
	t.Cleanup(func() { invokeRelayDM = prevInvoke })

	ctx := context.Background()
	send := func(text string) string {
		room, _, err := AssistantChatStartTurn(ctx, "owner", text)
		if err != nil {
			t.Fatal(err)
		}
		return room
	}
	room := send("when does it open")
	<-firstRuns
	send("and on sunday")
	send("thank you")
	close(release)
	deadline := time.Now().Add(20 * time.Second)
	for assistantIsWorking(room) {
		if time.Now().After(deadline) {
			t.Fatal("the waiting messages were never answered")
		}
		time.Sleep(5 * time.Millisecond)
	}
	<-prompts
	for range 2 {
		got := <-prompts
		if !strings.Contains(got, "the shop opens at nine") {
			t.Errorf("a waiting message was asked without the answer before it:\n%s", got)
		}
		if strings.HasSuffix(got, "and on sunday") && (strings.Contains(got, "thank you") || strings.Count(got, "and on sunday") != 1) {
			t.Errorf("the brief repeats the message or holds a later one:\n%s", got)
		}
	}
}

// A-11 (review-3): Two concurrent `dm assistant send` calls run through
// runRelayDMTurn's turn lock one after the other (max concurrent = 1), both are
// answered, the second sees the first in its brief, and `stop` reports nothing
// is running (no lasting assistant process).
func TestAssistantChatStartsAndStops(t *testing.T) {
	t.Run("clock rollback", testAssistantClock)

	tmp := t.TempDir()
	t.Setenv("HOME", tmp)
	t.Setenv("BASHY_HOME", filepath.Join(tmp, ".bashy"))
	t.Setenv("BASHY_AGENT_MEMORY_DIR", t.TempDir())
	t.Setenv("USER", "owner")

	holder := "fake-assistant"
	setupAssistantRoleHolder(t, &holder)

	firstStarted := make(chan struct{})
	var once sync.Once
	var inFlight, maxInFlight atomic.Int32
	var mu sync.Mutex
	var prompts []string
	prevInvoke := invokeRelayDM
	invokeRelayDM = func(_ context.Context, opts chat.Options, _ chat.Runner) (chat.Result, error) {
		cur := inFlight.Add(1)
		once.Do(func() { close(firstStarted) })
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
		var outBuf, errBuf bytes.Buffer
		cmd := newDMCmd()
		cmd.SetOut(&outBuf)
		cmd.SetErr(&errBuf)
		cmd.SetArgs(args)
		err := cmd.Execute()
		return outBuf.String(), err
	}

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		if out, err := runCLI("assistant", "send", "first question", "--json"); err != nil {
			t.Errorf("send 1 failed: %v (%s)", err, out)
		}
	}()
	select {
	case <-firstStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("first turn did not start")
	}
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
		var outBuf, errBuf bytes.Buffer
		cmd := newDMCmd()
		cmd.SetOut(&outBuf)
		cmd.SetErr(&errBuf)
		cmd.SetArgs(args)
		err := cmd.Execute()
		return outBuf.String(), err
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

// Review-4 #1 & #2: a failed turn exits non-zero with ok:false and names the
// next command; a successful turn returns THIS turn's own reply, never a stale
// earlier message from the room.
func TestAssistantChatSendErrorAndOwnReply(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)
	t.Setenv("BASHY_HOME", filepath.Join(tmp, ".bashy"))
	t.Setenv("BASHY_AGENT_MEMORY_DIR", t.TempDir())
	t.Setenv("USER", "owner")

	holder := "fake-agent"
	setupAssistantRoleHolder(t, &holder)

	prevInvoke := invokeRelayDM
	defer func() { invokeRelayDM = prevInvoke }()

	runCLI := func(args ...string) (string, error) {
		var outBuf, errBuf bytes.Buffer
		cmd := newDMCmd()
		cmd.SetOut(&outBuf)
		cmd.SetErr(&errBuf)
		cmd.SetArgs(args)
		err := cmd.Execute()
		return outBuf.String(), err
	}

	// Failed turn must fail loudly with ok:false and name the next command.
	invokeRelayDM = func(_ context.Context, _ chat.Options, _ chat.Runner) (chat.Result, error) {
		return chat.Result{}, errors.New("agent crashed")
	}
	out, err := runCLI("assistant", "send", "will fail", "--json")
	if err == nil {
		t.Fatalf("expected non-zero error on failed turn, got nil (out=%s)", out)
	}
	if !strings.Contains(err.Error(), "bashy meet dm assistant start --json") {
		t.Fatalf("error must name next command, got %v", err)
	}
	var errRes map[string]any
	if jerr := json.Unmarshal([]byte(out), &errRes); jerr != nil || errRes["ok"] != false {
		t.Fatalf("expected JSON with ok:false, got %q (err=%v)", out, jerr)
	}

	// A turn that cannot take the lock is refused, never run beside another.
	dm, err := ensureRelayDM("assistant", "owner")
	if err != nil {
		t.Fatal(err)
	}
	dir, err := storeDir(dm.room.ID)
	if err != nil {
		t.Fatal(err)
	}
	lock := filepath.Join(dir, "turn.lock")
	if err := errors.Join(os.RemoveAll(lock), os.Mkdir(lock, 0o700)); err != nil {
		t.Fatal(err)
	}
	invokeRelayDM = func(context.Context, chat.Options, chat.Runner) (chat.Result, error) {
		t.Error("answered without the lock")
		return chat.Result{}, nil
	}
	if out, err := runCLI("assistant", "send", "no lock", "--json"); err == nil || !strings.Contains(out, `"ok":false`) {
		t.Fatalf("a turn without the lock reported success: %q", out)
	}
	if err := os.Remove(lock); err != nil {
		t.Fatal(err)
	}

	// Successful turn returns its own reply, not a stale message.
	invokeRelayDM = func(_ context.Context, opts chat.Options, _ chat.Runner) (chat.Result, error) {
		return chat.Result{Output: "unique-reply-42"}, nil
	}
	out, err = runCLI("assistant", "send", "second try", "--json")
	if err != nil {
		t.Fatalf("send failed: %v (%s)", err, out)
	}
	var okRes map[string]any
	if jerr := json.Unmarshal([]byte(out), &okRes); jerr != nil || okRes["ok"] != true || okRes["reply"] != "unique-reply-42" {
		t.Fatalf("expected ok:true with unique-reply-42, got %q (err=%v)", out, jerr)
	}
}

// Helper subprocess for TestAssistantChatCrossProcessLock.
func TestHelperAssistantSendSubprocess(t *testing.T) {
	if os.Getenv("TODAY_ASSISTANT_HELPER") != "1" {
		return
	}
	holder := "fake-agent"
	setupAssistantRoleHolder(t, &holder)
	logFile := os.Getenv("TODAY_ASSISTANT_LOG")
	msg := os.Getenv("TODAY_ASSISTANT_MSG")

	prevInvoke := invokeRelayDM
	invokeRelayDM = func(context.Context, chat.Options, chat.Runner) (chat.Result, error) {
		// Written here and not by a shell script: Windows has none.
		note := func(what string) error {
			f, err := os.OpenFile(logFile, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
			if err != nil {
				return err
			}
			defer f.Close()
			_, err = fmt.Fprintf(f, "%s %s %d\n", what, msg, time.Now().UnixNano())
			return err
		}
		if err := note("start"); err != nil {
			return chat.Result{}, err
		}
		time.Sleep(150 * time.Millisecond)
		return chat.Result{Output: "reply-to-" + msg}, note("end")
	}
	defer func() { invokeRelayDM = prevInvoke }()

	var buf bytes.Buffer
	cmd := newDMCmd()
	cmd.SetOut(&buf)
	cmd.SetErr(&buf)
	cmd.SetArgs([]string{"assistant", "send", msg, "--json"})
	if err := cmd.Execute(); err != nil {
		fmt.Fprintf(os.Stderr, "helper send failed: %v\n%s\n", err, buf.String())
		os.Exit(1)
	}
	fmt.Print(buf.String())
}

// Review-4 #3 & #6 (A-11 cross-process): Two separate OS processes run
// `dm assistant send` at the same time. The file lock serializes them
// (zero overlap) and both are answered.
func TestAssistantChatCrossProcessLock(t *testing.T) {
	tmp := t.TempDir()
	bashyHome := filepath.Join(tmp, ".bashy")
	memDir := t.TempDir()
	logFile := filepath.Join(tmp, "events.log")

	spawn := func(msg string) *exec.Cmd {
		cmd := exec.Command(os.Args[0], "-test.run=TestHelperAssistantSendSubprocess")
		cmd.Env = append(os.Environ(),
			"TODAY_ASSISTANT_HELPER=1",
			"TODAY_ASSISTANT_LOG="+logFile,
			"TODAY_ASSISTANT_MSG="+msg,
			"HOME="+tmp,
			"BASHY_HOME="+bashyHome,
			"BASHY_AGENT_MEMORY_DIR="+memDir,
			"USER=owner",
		)
		return cmd
	}

	c1 := spawn("proc1")
	c2 := spawn("proc2")
	var o1, o2 bytes.Buffer
	c1.Stdout = &o1
	c2.Stdout = &o2
	if err := c1.Start(); err != nil {
		t.Fatal(err)
	}
	if err := c2.Start(); err != nil {
		t.Fatal(err)
	}
	e1 := c1.Wait()
	e2 := c2.Wait()
	if e1 != nil || e2 != nil {
		t.Fatalf("subprocesses failed: e1=%v (%s) e2=%v (%s)", e1, o1.String(), e2, o2.String())
	}
	if !strings.Contains(o1.String(), "reply-to-proc1") || !strings.Contains(o2.String(), "reply-to-proc2") {
		t.Fatalf("missing replies: o1=%q o2=%q", o1.String(), o2.String())
	}

	raw, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != 4 {
		t.Fatalf("expected 4 log lines (2 start + 2 end), got %d:\n%s", len(lines), raw)
	}
	parseTS := func(line string) int64 {
		fields := strings.Fields(line)
		n, err := strconv.ParseInt(fields[2], 10, 64)
		if err != nil {
			t.Fatalf("bad timestamp in %q: %v", line, err)
		}
		return n
	}
	// Strictly serialized: first end must be <= second start.
	if !strings.HasPrefix(lines[0], "start ") || !strings.HasPrefix(lines[1], "end ") ||
		!strings.HasPrefix(lines[2], "start ") || !strings.HasPrefix(lines[3], "end ") {
		t.Fatalf("turns overlapped across processes:\n%s", raw)
	}
	if parseTS(lines[1]) > parseTS(lines[2]) {
		t.Fatalf("second turn started before first ended:\n%s", raw)
	}
}

// Review-4 #5: `bashy meet dm assistant` with NO subcommand keeps rc.60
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
	// Exact rc.60 behavior: `meet dm assistant` with no subcommand reaches the
	// standard `dm <agent>` path (resolveSeatTarget), never runAssistantDM.
	if err == nil || !strings.Contains(err.Error(), "assistant is a role seat, not a personal one") {
		t.Fatalf("expected exact rc.60 role-seat error from `meet dm assistant`, got out=%q err=%v", buf.String(), err)
	}
}

// The name of the computer's owner is not always one plain word: Windows says
// PC\name, and account names hold spaces and letters of any language. The chat
// works for each of them, and stays one chat with and without the PC's name.
func TestAssistantChatOwnerNames(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)
	t.Setenv("BASHY_HOME", filepath.Join(tmp, ".bashy"))
	t.Setenv("BASHY_AGENT_MEMORY_DIR", t.TempDir())
	holder := "fake-assistant"
	setupAssistantRoleHolder(t, &holder)
	rooms := map[string]string{}
	for _, name := range []string{"owner", `DESK\owner`, "Ann Lee", `DESK\Ann Lee`, "Jürgen", "李强"} {
		room, _, _, err := AssistantChatMessages(name)
		if err != nil || room == "" {
			t.Errorf("%q: room %q, %v", name, room, err)
		}
		rooms[name] = room
	}
	if rooms["owner"] != rooms[`DESK\owner`] || rooms["Ann Lee"] != rooms[`DESK\Ann Lee`] {
		t.Errorf("one person has two chats: %v", rooms)
	}
	if rooms["owner"] == rooms["Ann Lee"] || rooms["Jürgen"] == rooms["李强"] {
		t.Errorf("two people share a chat: %v", rooms)
	}
}

func testAssistantClock(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)
	t.Setenv("BASHY_HOME", filepath.Join(tmp, ".bashy"))
	t.Setenv("BASHY_AGENT_MEMORY_DIR", t.TempDir())
	room, memory, err := openRoleDM("assistant", "owner")
	if err != nil {
		t.Fatal(err)
	}
	dm := relayDM{Agent: "assistant", room: room, memory: memory}
	now := time.Now()
	var prompts []func() (string, error)
	for i, text := range []string{"first request", "second request", "third request"} {
		stamp := now
		if i > 0 {
			stamp = stamp.Add(-time.Millisecond)
		}
		ev := relayDMEvent{request: newDMRequest(), Role: "user", Speaker: "owner", Text: text, TS: stamp}
		if err := appendRelayDMRoomEvent(room, "assistant", ev); err != nil {
			t.Fatal(err)
		}
		prompts = append(prompts, dm.promptAt(ev.request, text))
	}
	if err := appendRelayDMRoomEvent(room, "assistant", relayDMEvent{Speaker: "helper", Text: "first answer", TS: now}); err != nil {
		t.Fatal(err)
	}
	for i, get := range prompts {
		prompt, err := get()
		if err != nil || !strings.Contains(prompt, "first answer") {
			t.Fatal(prompt, err)
		}
		for j, text := range []string{"first request", "second request", "third request"} {
			want := 0
			if j <= i {
				want = 1
			}
			if strings.Count(prompt, text) != want {
				t.Fatalf("turn %d got %q", i, prompt)
			}
		}
	}
}
