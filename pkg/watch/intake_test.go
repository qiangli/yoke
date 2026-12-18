package watch_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/coreutils/tool"
	_ "github.com/qiangli/yoke/cmds/watch"
	"github.com/qiangli/yoke/internal/textfence"
	"github.com/qiangli/yoke/pkg/issue"
	"github.com/qiangli/yoke/pkg/todo"
	"github.com/qiangli/yoke/pkg/watch"
)

// The poll command reads a fixture from its invocation directory on every OS.
func TestIntakeFixtureCommand(t *testing.T) {
	if os.Getenv("WATCH_INTAKE_FIXTURE") != "1" {
		return
	}
	b, err := os.ReadFile("records.json")
	if err != nil {
		t.Fatal(err)
	}
	fmt.Print(string(b))
	os.Exit(0)
}

func TestWatchIntake(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CACHE_HOME", dir)
	t.Setenv("BASHY_HOME", filepath.Join(dir, ".bashy"))
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	command, err := json.Marshal([]string{exe, "-test.run=^TestIntakeFixtureCommand$"})
	if err != nil {
		t.Fatal(err)
	}
	rule := fmt.Sprintf(`{"sources":[{"type":"poll","command":%s}],"rules":[{"type":"match"}],"sinks":[{"type":"intake","kind":"bug","source":"fixture","signature":"{{.id}}","text":"{{.body}}","app":"demo","untrusted":true}]}`, command)
	write := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("rule.json", rule)
	const payload = "$(touch INTAKE_EXECUTED); & | `touch INTAKE_EXECUTED` {{.id}}"
	records := []map[string]string{{"id": "a", "body": payload}, {"id": "b", "body": "second"}}
	fixture := func() {
		t.Helper()
		data, err := json.Marshal(records)
		if err != nil {
			t.Fatal(err)
		}
		write("records.json", string(data))
	}
	fixture()
	run := func(wantCode int, flags ...string) string {
		t.Helper()
		var out, diag bytes.Buffer
		rc := &tool.RunContext{Ctx: t.Context(), Dir: dir, Env: append(os.Environ(), "WATCH_INTAKE_FIXTURE=1"), Stdio: tool.Stdio{Out: &out, Err: &diag}}
		args := append([]string{"-x", "--rules", "rule.json", "--until", "--timeout", "5s"}, flags...)
		if code := tool.Lookup("watch").Run(rc, args); code != wantCode {
			t.Fatalf("watch %v exited %d: %s", args, code, diag.String())
		}
		return diag.String()
	}
	store := todo.AppStore(os.Getenv("BASHY_HOME"), "demo")
	preview := run(0)
	if strings.Count(preview, "would file") != 2 || !strings.Contains(preview, payload) || !strings.Contains(preview, "second") {
		t.Fatalf("preview: %s", preview)
	}
	if _, err := os.Stat(store.Dir()); !os.IsNotExist(err) {
		t.Fatalf("preview created store: %v", err)
	}
	run(0, "--apply")
	verify := func(count int) {
		t.Helper()
		items, err := store.List()
		if err != nil || len(items) != 2 {
			t.Fatalf("got %d items, err=%v", len(items), err)
		}
		for _, item := range items {
			want := 1
			switch item.Title {
			case payload:
				want = count
				if !strings.Contains(item.Body, strings.TrimSpace(textfence.FenceUntrusted("REQUEST", payload))) {
					t.Fatalf("lost fenced text: %q", item.Body)
				}
			case "second":
			default:
				t.Fatalf("unexpected item %q", item.Title)
			}
			if item.Origin != "feedback:fixture" || !strings.HasPrefix(item.Body, fmt.Sprintf("seen %d times,", want)) {
				t.Fatalf("unexpected item: %+v", item)
			}
		}
	}
	verify(1)
	digest := sha256.Sum256([]byte("fixture\x00a"))
	id := fmt.Sprintf("fb-%x", digest[:6])
	item, err := store.Resolve(id)
	if err != nil {
		t.Fatal(err)
	}
	item.Status = "done"
	if _, err := store.Save(item); err != nil {
		t.Fatal(err)
	}
	run(0, "--apply")
	item, err = store.Resolve(id)
	if err != nil || item.Status != "done" {
		t.Fatalf("unchanged snapshot reopened item: %+v, %v", item, err)
	}
	verify(1)
	if preview := run(0); strings.Contains(preview, "would file") {
		t.Fatal(preview)
	}
	records[0]["state"] = "reopened"
	fixture()
	run(0, "--apply")
	verify(2)
	item, err = store.Resolve(id)
	if err != nil || item.Status != "todo" {
		t.Fatalf("changed snapshot did not reopen item: %+v, %v", item, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "INTAKE_EXECUTED")); !os.IsNotExist(err) {
		t.Fatalf("payload executed: %v", err)
	}
	write("rule.json", strings.Replace(rule, "{{.body}}", "{{.missing}}", 1))
	if msg := run(1, "--apply"); !strings.Contains(msg, "missing") || !strings.Contains(msg, "bashy watch --rules 'rule.json'") {
		t.Fatalf("unactionable error: %s", msg)
	}
}

func TestLiveIntakeKeepsTransitionSinkBehavior(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("XDG_CACHE_HOME", root)
	store := todo.RepoStore(root)
	file, err := watch.ParseRuleFile([]byte(`{"sources":[{"type":"poll","command":["fixture"]}],"rules":[{"type":"match"}],"sinks":[{"type":"intake","kind":"bug","source":"fixture","signature":"{{.id}}","text":"{{.id}}"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	snapshots := []string{
		`[{"id":"a"}]`,
		`[{"id":"a","x":1,"y":2},{"id":"b"},{"id":"c"}]`,
	}
	plan, err := file.Build(watch.BuildOptions{
		Apply:       true,
		IntakeStore: func(string) (*issue.Store, error) { return store, nil },
		Command: func([]string) (watch.Runner, error) {
			return func(context.Context) ([]byte, int, error) {
				out := snapshots[0]
				snapshots = snapshots[1:]
				return []byte(out), 0, nil
			}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	var alerts []watch.Alert
	sinks := append(plan.Sinks, watch.FuncSink(func(a watch.Alert) error { alerts = append(alerts, a); return nil }))
	engine := watch.New(watch.Config{Sources: plan.Sources, Rules: plan.Rules, Sinks: sinks, MaxCycles: 2,
		Sleep:   func(context.Context, time.Duration) bool { return true },
		OnError: func(src string, err error) { t.Errorf("%s: %v", src, err) },
	})
	if code := engine.Run(t.Context()); code != 0 {
		t.Fatalf("watch exited %d", code)
	}
	if len(alerts) != 1 || alerts[0].Event.Kind != watch.KindChanged {
		t.Fatalf("transition sink got %+v", alerts)
	}
	items, err := store.List()
	if err != nil || len(items) != 3 {
		t.Fatalf("got %d items, err=%v", len(items), err)
	}
	for _, it := range items {
		count := 1
		if it.Title == "a" {
			count = 2
		}
		if !strings.HasPrefix(it.Body, fmt.Sprintf("seen %d times,", count)) {
			t.Errorf("%s: %s", it.Title, it.Body)
		}
	}
}

func TestWatchIntakeKindWord(t *testing.T) {
	st := todo.RepoStore(t.TempDir())
	opts := watch.BuildOptions{Apply: true, IntakeStore: func(string) (*issue.Store, error) { return st, nil }}
	file, err := watch.ParseRuleFile([]byte(`{"sources":[{"type":"mb"}],"rules":[{"type":"match"}],"sinks":[{"type":"intake","source":"feed","kind":"idea","signature":"{{.id}}","text":"{{.text}}"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	plan, err := file.Build(opts)
	if err != nil {
		t.Fatal(err)
	}
	if err := plan.Sinks[0].Deliver(watch.Alert{Fields: map[string]any{"id": "a", "text": "Saturday hours"}}); err != nil {
		t.Fatal(err)
	}
	items, err := st.List()
	if err != nil || len(items) != 1 || items[0].Kind != "idea" {
		t.Fatal(items, err)
	}
	file.Sinks[0].Kind = "bad kind"
	if _, err := file.Build(opts); err == nil || !strings.Contains(err.Error(), "bashy watch --rules") {
		t.Fatal(err)
	}
}
