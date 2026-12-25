package feedback

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/issue"
	"github.com/qiangli/yoke/pkg/todo"
)

func TestRedact(t *testing.T) {
	for _, tc := range []struct{ input, tag string }{
		{"alice@example.com", "<email>"},
		{"/home/alice/config", "<path>"},
		{`C:\Users\alice`, "<path>"},
		{"build.example.com:443", "<host>"},
		{"https://build.example.com/private", "<url>"},
		{"192.0.2.7:443", "<ip>"},
		{"[2001:db8::42]:443", "<ip>"},
		{"Bearer alpha", "<secret>"},
		{"deadbeefdeadbeefdeadbeef", "<secret>"},
		{"YWJjZGVmZ2hpamtsbW5vcA==", "<secret>"},
		{"short-hostname", "<redacted>"},
		{"workspace", "<redacted>"},
	} {
		t.Run(tc.tag+"/"+tc.input, func(t *testing.T) {
			verb, flags, cause := Redact("bashy app status",
				[]string{"--name=workspace", "--dir", "/tmp/private", "-x", "argument", "--", "--operand"},
				"failed "+tc.input)
			if verb != "bashy app status" || !reflect.DeepEqual(flags, []string{"--name", "--dir", "-x"}) {
				t.Fatalf("verb %q, flags %q", verb, flags)
			}
			if !strings.Contains(cause, tc.tag) || strings.Contains(cause, tc.input) {
				t.Fatalf("cause = %q", cause)
			}
		})
	}
}

func command(t *testing.T, args ...string) string {
	t.Helper()
	var out bytes.Buffer
	cmd := NewFeedbackCmd()
	cmd.SetOut(&out)
	cmd.SetArgs(args)
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

func TestCaptureAndCommands(t *testing.T) {
	home := t.TempDir()
	t.Setenv("BASHY_HOME", home)
	t.Setenv("BASHY_FEEDBACK", "")
	var stderr bytes.Buffer
	capture := func(verb string) { Capture(&stderr, verb, nil, 2, "exit", "invalid argument") }

	command(t, "off")
	if Enabled() || command(t, "status") != "off\npending: 0\nsent: 0\n" {
		t.Fatal("file opt-out ignored")
	}
	capture("bashy app")
	if _, err := os.Stat(filepath.Join(home, "feedback", "outbox")); !os.IsNotExist(err) {
		t.Fatalf("outbox exists while disabled: %v", err)
	}
	command(t, "on")
	t.Setenv("BASHY_FEEDBACK", "off")
	if Enabled() {
		t.Fatal("environment opt-out ignored")
	}
	capture("bashy app")
	if got := command(t, "ls", "--json"); got != "[]\n" {
		t.Fatalf("disabled outbox = %s", got)
	}
	t.Setenv("BASHY_FEEDBACK", "")

	capture("bashy app")
	var first []Record
	if err := json.Unmarshal([]byte(command(t, "ls", "--json")), &first); err != nil || len(first) != 1 {
		t.Fatalf("first capture = %+v, %v", first, err)
	}
	capture("bashy app")
	var r Record
	if err := json.Unmarshal([]byte(command(t, "show", first[0].Signature, "--json")), &r); err != nil {
		t.Fatal(err)
	}
	if r.Schema != Schema || r.Count != 2 || r.Code != 2 || !r.FirstSeen.Equal(first[0].FirstSeen) || r.LastSeen.Before(first[0].LastSeen) {
		t.Fatalf("deduped record = %+v", r)
	}
	var records []Record
	if err := json.Unmarshal([]byte(command(t, "ls", "--json")), &records); err != nil || len(records) != 1 {
		t.Fatalf("deduped outbox = %+v, %v", records, err)
	}
	capture("bashy other")
	if strings.Count(stderr.String(), "\n") != 1 || !strings.Contains(stderr.String(), "bashy feedback off") {
		t.Fatalf("notice = %q", stderr.String())
	}
}

func TestRequestFilesTodoAndPrintsID(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("BASHY_TODO_DIR", t.TempDir())
	t.Setenv("USER", "intake-tester")
	t.Setenv("BASHY_PRINCIPAL", "")
	t.Setenv("BASHY_INSTANCE", "")
	id := strings.TrimSpace(command(t, "request", "Please add a calendar", "--kind", "feature", "--ref", "page:hours"))
	if !strings.HasPrefix(id, "fb-") || len(id) != 15 {
		t.Fatalf("printed id = %q", id)
	}
	store, err := todo.UserStore("intake-tester")
	if err != nil {
		t.Fatal(err)
	}
	item, err := store.Resolve(id)
	if err != nil {
		t.Fatal(err)
	}
	if item.Reporter != "intake-tester" || item.Origin != "feedback:cli" || item.Kind != "feature" || item.Priority != "" ||
		!strings.Contains(item.Body, `Ref: "page:hours"`) {
		t.Fatalf("unexpected todo: %+v", item)
	}
}

func TestRequestParent(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("BASHY_TODO_DIR", t.TempDir())
	t.Setenv("USER", "fake-worker")
	t.Setenv("BASHY_PRINCIPAL", "")
	t.Setenv("BASHY_INSTANCE", "")
	root := strings.TrimSpace(command(t, "request", "root"))
	child := strings.TrimSpace(command(t, "request", "child", "--ref", "todo:"+root))
	grand := strings.TrimSpace(command(t, "request", "grandchild", "--ref", "todo:"+child))
	command(t, "request", "child", "--ref", "todo:"+grand)
	st, err := todo.UserStore("fake-worker")
	if err != nil {
		t.Fatal(err)
	}
	for depth, id := range []string{root, child, grand} {
		it, err := st.Resolve(id)
		if err != nil {
			t.Fatal(err)
		}
		if it.Depth != depth || it.Parent != []string{"", root, child}[depth] || !it.NeedsTriage() {
			t.Fatalf("depth %d: %+v", depth, it)
		}
		// A recurrence is tallied on the host, not rewritten into the file.
		if depth == 1 && issue.Seen(st, it) != 2 {
			t.Fatalf("seen = %d, want 2: %s", issue.Seen(st, it), it.Body)
		}
	}
}

// The flag names are part of a report's identity: the same tool refused for
// the same flag is one report however many times it is tried, and two
// different flags are two distinct reports (todo 8b2f9be8755f). Without the
// flags in the signature, one tool's every refused flag would collapse into a
// single report.
func TestSignatureSeparatesFlags(t *testing.T) {
	home := t.TempDir()
	t.Setenv("BASHY_HOME", home)
	t.Setenv("BASHY_FEEDBACK", "")
	Capture(nil, "bashy tool", []string{"--foo", "x"}, 2, "flag-wish", "unknown flag")
	Capture(nil, "bashy tool", []string{"--foo", "y"}, 2, "flag-wish", "unknown flag")
	Capture(nil, "bashy tool", []string{"--bar"}, 2, "flag-wish", "unknown flag")
	var recs []Record
	if err := json.Unmarshal([]byte(command(t, "ls", "--json")), &recs); err != nil {
		t.Fatal(err)
	}
	if len(recs) != 2 {
		t.Fatalf("want 2 reports (one per flag), got %d: %+v", len(recs), recs)
	}
}
