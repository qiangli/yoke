package ask

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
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
	if title := r.Approval.Need.Title; !strings.Contains(title, "asks to run in the folder /x/shop: make ␠deploy ⏎ rm old") {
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

// Yes is offered only when the request shows everything that will happen.
func TestPermissionHookOffersYesOnlyForAllOfIt(t *testing.T) {
	dir := t.TempDir()
	old := filepath.Join(dir, "old.txt")
	if err := os.WriteFile(old, []byte("kept"), 0o600); err != nil {
		t.Fatal(err)
	}
	fresh, long := filepath.Join(dir, "new.txt"), strings.Repeat("word ", 200)
	for name, c := range map[string]struct {
		tool  string
		input map[string]any
		yes   bool
		shows []string
	}{
		"edit":              {"Edit", map[string]any{"file_path": old, "old_string": "blue", "new_string": "green\nred", "replace_all": true}, true, []string{old, `old_string "blue"`, `new_string "green\nred"`, "replace_all true"}},
		"long edit":         {"Edit", map[string]any{"file_path": old, "old_string": "a", "new_string": long}, false, []string{"too long"}},
		"new file":          {"Write", map[string]any{"file_path": fresh, "content": "hello"}, true, []string{fresh, `content "hello"`}},
		"long new file":     {"Write", map[string]any{"file_path": fresh, "content": long}, false, []string{"too long"}},
		"replaced file":     {"Write", map[string]any{"file_path": old, "content": "hello"}, false, []string{"present content is not shown"}},
		"new cell":          {"NotebookEdit", map[string]any{"notebook_path": fresh, "edit_mode": "insert", "new_source": "x = 2"}, true, []string{`new_source "x = 2"`}},
		"replaced cell":     {"NotebookEdit", map[string]any{"notebook_path": fresh, "cell_id": "c1", "new_source": "x = 2"}, false, []string{"present content is not shown"}},
		"several edits":     {"MultiEdit", map[string]any{"file_path": old, "edits": []any{map[string]any{"old_string": "a", "new_string": "b"}}}, true, []string{`"new_string":"b"`}},
		"other tool":        {"WebFetch", map[string]any{"url": "https://example.com/", "prompt": "title"}, true, []string{`url "https://example.com/"`, `prompt "title"`}},
		"long other tool":   {"mcp__x__send", map[string]any{"text": long}, false, []string{"too long"}},
		"command, settings": {"Bash", map[string]any{"command": "ls", "dangerouslyDisableSandbox": true}, true, []string{"dangerouslyDisableSandbox true", ": ls"}},
	} {
		t.Run(name, func(t *testing.T) {
			_, r := askHook(t, hookRecord(t, c.tool, c.input), 100*time.Millisecond, func(func(), Request) {})
			if got := len(r.Approval.Options) == 2; got != c.yes {
				t.Errorf("yes offered = %v, want %v: %s", got, c.yes, r.Approval.Need.Title)
			}
			for _, part := range c.shows {
				if !strings.Contains(r.Approval.Need.Title, part) {
					t.Errorf("title %q does not show %q", r.Approval.Need.Title, part)
				}
			}
			if c.yes && (r.Approval.Need.Question != "" || strings.Contains(r.Approval.Need.Title, "…")) {
				t.Errorf("a shortened text was offered for a yes: %q", r.Approval.Need.Title)
			}
		})
	}
	bad := `{"hook_event_name":"PermissionRequest","tool_name":"X","tool_input":[1]}`
	if _, r := askHook(t, bad, 100*time.Millisecond, func(func(), Request) {}); len(r.Approval.Options) != 1 {
		t.Error("an input that could not be read can be allowed")
	}
}

// One answer counts once, for its own question, while that question is open.
func TestPermissionHookAnswerCountsOnce(t *testing.T) {
	rec := hookRecord(t, "Bash", map[string]any{"command": "ls"})
	owner := func(r Request, option string) error {
		_, err := Decide(r.ID, Decision{Verdict: VerdictAllow, OptionID: option}, DecideOpts{Caller: Caller{Human: r.Approval.Need.Human}})
		return err
	}
	out, first := askHook(t, rec, 5*time.Second, func(_ func(), r Request) {
		if err := owner(r, hookNo); err != nil {
			t.Error(err)
		}
		if err := owner(r, hookYes); err == nil {
			t.Error("a second answer was taken")
		}
	})
	if !strings.Contains(out, `"behavior":"deny"`) {
		t.Errorf("no, then yes: %s", out)
	}
	// The same question again is a new request; the old answer is not used.
	out, second := askHook(t, rec, 300*time.Millisecond, func(_ func(), r Request) {
		if err := owner(first, hookYes); err == nil {
			t.Error("a finished question was answered again")
		}
	})
	if out != "" || first.ID == second.ID {
		t.Errorf("replayed: %q, same request %v", out, first.ID == second.ID)
	}
	if err := owner(second, hookYes); err == nil {
		t.Error("an answer after the end was taken")
	}
	if _, ok := LoadDecision(second.ID); ok {
		t.Error("an answer after the end was recorded")
	}
}

// A masked part is not shown, and masking must not make a long change short.
func TestPermissionHookMaskedOffersNoYes(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	key := "sk-" + strings.Repeat("a1B2", 10)
	file := filepath.Join(home, "src", "notes.txt")
	for name, c := range map[string]struct {
		tool  string
		input map[string]any
		yes   bool
	}{
		"long change made short": {"Edit", map[string]any{"file_path": "/x/notes.txt", "old_string": "a", "new_string": "sk-" + strings.Repeat("a1B2", 130)}, false},
		"key in a command":       {"Bash", map[string]any{"command": "curl https://example.com/ -d " + key}, false},
		"key in an edit":         {"Edit", map[string]any{"file_path": file, "old_string": "a", "new_string": key}, false},
		"home folder, no key":    {"Edit", map[string]any{"file_path": file, "old_string": "a", "new_string": "b"}, true},
	} {
		_, r := askHook(t, hookRecord(t, c.tool, c.input), 100*time.Millisecond, func(func(), Request) {})
		if got := len(r.Approval.Options) == 2; got != c.yes {
			t.Errorf("%s: yes offered = %v, want %v: %s", name, got, c.yes, r.Approval.Need.Title)
		}
		if strings.Contains(r.Approval.Need.Title, "a1B2a1B2") {
			t.Errorf("%s: the key is shown", name)
		}
	}
}

// The answer reaches the asking agent as the owner's own word, so not even the
// seated assistant gives one on instruction: neither yes nor no.
func TestPermissionHookRefusesTheSeatedAssistant(t *testing.T) {
	isolateNeeds(t)
	seatAssistant(t, "assistant-1")
	other := raise(t, "--kind", "approval", "--title", "Clear this old request?", "--risk", "access")
	out, r := askHook(t, hookRecord(t, "Bash", map[string]any{"command": "ls"}), time.Second, func(_ func(), r Request) {
		asAgent(t, "assistant-1")
		for name, d := range map[string]Decision{
			"no":         {Verdict: VerdictDeny},
			"no, chosen": {Verdict: VerdictDeny, OptionID: hookNo},
			"yes":        {Verdict: VerdictAllow, OptionID: hookYes},
		} {
			if _, err := Decide(r.ID, d, DecideOpts{Instruction: ownerWords}); !errors.Is(err, ErrNotYours) {
				t.Errorf("%s on instruction: %v, want ErrNotYours", name, err)
			}
			if _, err := Decide(r.ID, d, DecideOpts{}); !errors.Is(err, ErrNotYours) {
				t.Errorf("%s: %v, want ErrNotYours", name, err)
			}
		}
	})
	if _, ok := LoadDecision(r.ID); ok || out != "" {
		t.Errorf("an agent's answer reached the session: %q", out)
	}
	// Other requests keep the rule: a plain no on the person's words.
	if _, err := Decide(other, Decision{Verdict: VerdictDeny}, DecideOpts{Instruction: ownerWords}); err != nil {
		t.Errorf("plain no on an ordinary request: %v", err)
	}
}
