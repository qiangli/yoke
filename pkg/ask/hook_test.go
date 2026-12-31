package ask

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func hookRecord(t *testing.T, tool string, input map[string]any) string {
	t.Helper()
	b, err := json.Marshal(map[string]any{"hook_event_name": "PermissionRequest", "cwd": "/x/shop", "tool_name": tool, "tool_input": input})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// askHook runs the hook, lets answer act on the open request and returns
// what the CLI would read.
func askHook(t *testing.T, record string, wait time.Duration, answer func(cancel func(), r Request)) (string, Request) {
	t.Helper()
	old := detectAgentTool
	detectAgentTool = func() (string, bool) { return "", false }
	t.Cleanup(func() { detectAgentTool = old })
	t.Setenv("BASHY_AGENT", "")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var out bytes.Buffer
	done := make(chan error, 1)
	go func() { done <- runPermissionHook(ctx, strings.NewReader(record), &out, wait) }()
	var r Request
	for end := time.Now().Add(5 * time.Second); r.ID == "" && time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		all, _ := PendingNeeds()
		for _, p := range all {
			if _, ok := p.TerminalQuestion(); ok {
				r = p
			}
		}
	}
	if r.ID == "" {
		t.Fatal("no request was raised")
	}
	answer(cancel, r)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	return out.String(), r
}

func ownerSays(t *testing.T, option string) func(func(), Request) {
	return func(_ func(), r Request) {
		if _, err := Decide(r.ID, Decision{Verdict: VerdictAllow, OptionID: option}, DecideOpts{Caller: Caller{Human: r.Approval.Need.Human}}); err != nil {
			t.Error(err)
		}
	}
}

func TestPermissionHookAnswers(t *testing.T) {
	rec := hookRecord(t, "Bash", map[string]any{"command": "make  deploy\nrm old"})
	out, r := askHook(t, rec, 5*time.Second, ownerSays(t, hookYes))
	if !strings.Contains(out, `"behavior":"allow"`) || !strings.Contains(out, `"hookEventName":"PermissionRequest"`) {
		t.Errorf("yes: %s", out)
	}
	if title := r.Approval.Need.Title; !strings.Contains(title, "run make ␠deploy ⏎ rm old in the folder shop") {
		t.Errorf("title = %q", title)
	}
	out, _ = askHook(t, rec, 5*time.Second, ownerSays(t, hookNo))
	if !strings.Contains(out, `"behavior":"deny"`) {
		t.Errorf("no: %s", out)
	}
}

// Silence, and an answer given in the terminal first, are never a yes and
// leave nothing behind in Needs you.
func TestPermissionHookSilenceIsNoAnswer(t *testing.T) {
	rec := hookRecord(t, "Bash", map[string]any{"command": "ls"})
	for name, act := range map[string]func(func(), Request){
		"nobody answers":         func(func(), Request) {},
		"terminal answers first": func(cancel func(), _ Request) { cancel() },
	} {
		out, r := askHook(t, rec, 400*time.Millisecond, act)
		if out != "" {
			t.Errorf("%s: %q, want no decision", name, out)
		}
		if _, err := Load(r.ID); err == nil {
			t.Errorf("%s: the request is still open", name)
		}
	}
}

// Only the person may answer: no agent, whatever the chain or a rule says.
func TestPermissionHookRefusesAnAgent(t *testing.T) {
	askHook(t, hookRecord(t, "Bash", map[string]any{"command": "ls"}), 500*time.Millisecond, func(_ func(), r Request) {
		t.Setenv("BASHY_AGENT", "helper")
		if _, err := Decide(r.ID, Decision{Verdict: VerdictAllow, OptionID: hookYes}, DecideOpts{}); err == nil {
			t.Error("an agent said yes for its owner")
		}
		if _, ok := LoadDecision(r.ID); ok {
			t.Error("a decision was recorded")
		}
	})
}

func TestPermissionHookShowsWhatItAsks(t *testing.T) {
	long := hookRecord(t, "Bash", map[string]any{"command": strings.Repeat("echo a; ", 100)})
	_, r := askHook(t, long, 300*time.Millisecond, func(func(), Request) {})
	if len(r.Approval.Options) != 1 || r.Approval.Options[0].ID != hookNo {
		t.Errorf("a command not shown in full can be allowed: %+v", r.Approval.Options)
	}
	key := "sk-" + strings.Repeat("a1B2", 10)
	what, _ := permissionQuestion{Tool: "Bash", ToolInput: json.RawMessage(`{"command":"use ` + key + ` a\u202eb\u200bc\u001b[2Kd"}`)}.shown()
	if strings.Contains(what, key) || !strings.Contains(what, `a\u{202e}b\u{200b}c\u{1b}[2Kd`) {
		t.Errorf("shown = %q", what)
	}
	for _, bad := range []string{"", "{}", `{"hook_event_name":"Stop","tool_name":"Bash"}`} {
		if err := runPermissionHook(context.Background(), strings.NewReader(bad), &bytes.Buffer{}, time.Second); err == nil {
			t.Errorf("%q was taken as a question", bad)
		}
	}
}
