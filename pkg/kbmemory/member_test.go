package kbmemory

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/fleet"
)

func TestMemberMemory(t *testing.T) {
	dir := isolate(t)
	now := time.Now().UTC()
	pin(t, func() time.Time { return now })
	cat := fleet.New(fleet.WithRoot(dir), fleet.WithoutCloudOverlay())
	target := loc("sqlite:file:" + filepath.Join(dir, "members.db"))
	must(t, Request{Verb: "init", Target: target})
	allow := func(action, target, id string) error { return nil }
	denied := errors.New("no approval")
	reject := func(action, target, id string) error { return denied }
	call := func(name, action string, body *string) memberView {
		t.Helper()
		out, err := memberMemory(t.Context(), cat, Request{Target: target, Body: body}, name, action, allow)
		if err != nil {
			t.Fatal(name, action, err)
		}
		return out
	}
	for _, name := range []string{"first-member", "second-member"} {
		if err := cat.SaveAgent(fleet.Agent{Name: name, Tool: "codex", Model: "fixed"}); err != nil {
			t.Fatal(err)
		}
		if name == "first-member" {
			call(name, "init", nil)
		}
		call(name, "add", str(name+" note"))
	}
	if err := cat.RenameAgent(t.Context(), "first-member", "new-name"); err != nil {
		t.Fatal(err)
	}
	if got := call("new-name", "recall", nil); got.Member != "first-member" || len(got.Records) != 1 || got.Records[0].Body != "first-member note" {
		t.Fatal(got)
	}
	for _, name := range []string{"new-name", "second-member"} {
		if _, err := memberMemory(t.Context(), cat, Request{Target: target}, name, "clear", reject); !errors.Is(err, denied) {
			t.Fatal(err)
		}
	}
	now = now.Add(time.Nanosecond)
	call("new-name", "clear", nil)
	if got := call("first-member", "recall", nil); len(got.Records) != 0 || got.Marker == nil {
		t.Fatal(got)
	}
	if got := call("second-member", "recall", nil); len(got.Records) != 1 {
		t.Fatal(got)
	}
	now = now.Add(time.Nanosecond)
	call("new-name", "add", str("later"))
	if got := call("new-name", "recall", nil); len(got.Records) != 1 || got.Records[0].Body != "later" {
		t.Fatal(got)
	}
	if _, err := memberMemory(t.Context(), cat, Request{Target: target}, "new-name", "undo", reject); !errors.Is(err, denied) {
		t.Fatal(err)
	}
	call("new-name", "undo", nil)
	if got := call("new-name", "recall", nil); len(got.Records) != 2 || got.Marker != nil {
		t.Fatal(got)
	}
	if _, err := memberMemory(t.Context(), cat, Request{Target: target}, "new-name", "undo", allow); err == nil {
		t.Fatal("undid a missing marker")
	}
	t.Setenv("BASHY_AGENT", "first-member")
	if err := confirmMemory("clear", target, "first-member"); err == nil {
		t.Fatal("agent authorized its own clear")
	}
}

func TestMemberMemoryBeforeFirstWrite(t *testing.T) {
	dir := isolate(t)
	cat := fleet.New(fleet.WithRoot(dir), fleet.WithoutCloudOverlay())
	if err := cat.SaveAgent(fleet.Agent{Name: "empty-member", Tool: "codex", Model: "small"}); err != nil {
		t.Fatal(err)
	}
	for _, memory := range []bool{false, true} {
		target := loc("sqlite:file:" + filepath.Join(dir, "empty.db"))
		if memory {
			target = loc("sqlite:mem:" + owner(t, dir) + "/empty")
		}
		run := func(action string, approve bool) (memberView, error) {
			return memberMemory(t.Context(), cat, Request{Target: target}, "empty-member", action, func(string, string, string) error {
				if !approve {
					return errors.New("denied")
				}
				return nil
			})
		}
		if _, err := run("recall", false); err == nil {
			t.Fatal("missing database looked empty")
		}
		must(t, Request{Verb: "init", Target: target})
		if got, err := run("recall", false); err != nil || len(got.Records) != 0 || got.Marker != nil {
			t.Fatal(got, err)
		}
		if _, err := run("undo", false); err == nil || !strings.Contains(err.Error(), "no active clear") {
			t.Fatal(err)
		}
		if _, err := run("clear", false); err == nil || err.Error() != "denied" {
			t.Fatal(err)
		}
		if got, err := run("clear", true); err != nil || got.Marker == nil {
			t.Fatal(got, err)
		}
		if got, err := run("undo", true); err != nil || got.Marker != nil {
			t.Fatal(got, err)
		}
	}
}
