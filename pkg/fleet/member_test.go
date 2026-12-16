package fleet

import (
	"os"
	"strings"
	"testing"
	"testing/fstest"
)

func TestMemberRename(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		root := t.TempDir()
		opts := []Option{WithRoot(root), WithoutCloudOverlay()}
		if legacy {
			opts = append(opts, WithBaselineFS(fstest.MapFS{"baseline/agents/first.yaml": &fstest.MapFile{Data: []byte("agents:\n- name: first\n  tool: codex\n  model: small\n")}}))
		}
		cat := New(opts...)
		if !legacy {
			seedParent(t, cat, Agent{Name: "first", Tool: "codex", Model: "small"})
		}
		first, ok := cat.Agent("first")
		if !ok || first.ID == "" {
			t.Fatal(first)
		}
		clone, err := cat.CloneAgent("first", "second", false, "")
		if err != nil || clone.ID == first.ID {
			t.Fatal(clone.ID, err)
		}
		if err := cat.SaveAgent(clone); err != nil {
			t.Fatal(err)
		}
		if err := cat.RenameAgent(t.Context(), "first", "second"); err == nil {
			t.Fatal("replaced a member")
		}
		for _, args := range [][]string{{"rename", "first", "middle"}, {"rename", "middle", "last"}, {"set", "last", "--model", "large", "--nick", "Robin"}, {"retire", "last"}, {"unretire", "last"}} {
			if _, err := runCmd(t, NewAgentsCmd(opts...), args...); err != nil {
				t.Fatalf("legacy=%v %v: %v", legacy, args, err)
			}
			a, ok := New(opts...).Agent(first.ID)
			if !ok || a.ID != first.ID || a.IsRetired() != (args[0] == "retire") {
				t.Fatalf("legacy=%v %v: %+v", legacy, args, a)
			}
		}
		a, ok := New(opts...).Agent("middle")
		if !ok || a.ID != first.ID || a.Name != "last" || a.Nick != "Robin" || a.Model != "large" {
			t.Fatalf("legacy=%v %+v", legacy, a)
		}
		if _, err := runCmd(t, NewAgentsCmd(opts...), "set", "last", "--set", "id=other"); err == nil {
			t.Fatal("id changed")
		}
	}
}

func TestMemberEditorKeepsIdentity(t *testing.T) {
	path := t.TempDir() + "/member.yaml"
	if err := os.WriteFile(path, []byte("agents: [{name: robin, id: first}]"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"other", "first"} {
		err := editMemberFile(path, func(p string) error {
			return os.WriteFile(p, []byte("agents: [{name: robin, id: "+id+", nick: Bird}]"), 0600)
		})
		if (err == nil) != (id == "first") {
			t.Fatal(id, err)
		}
	}
}

func TestMemberRenamedInLowerRing(t *testing.T) {
	opts := []Option{WithRoot(t.TempDir()), WithoutCloudOverlay(), WithBaselineFS(fstest.MapFS{"baseline/agents/shared.yaml": &fstest.MapFile{Data: []byte("agents:\n- id: first\n  name: middle\n  tool: codex\n  model: small\n- name: sibling\n  tool: codex\n  model: small\n")}})}
	for _, next := range []string{"last", "first", "last"} {
		c := New(opts...)
		if err := c.RenameAgent(t.Context(), "first", next); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"first", "middle", "last"} {
			a, ok := New(opts...).Agent(name)
			if !ok || a.ID != "first" || a.Name != next {
				t.Fatalf("lost %q after rename to %q: %+v", name, next, a)
			}
		}
		if a, ok := New(opts...).Agent("sibling"); !ok || a.ID != "sibling" {
			t.Fatal("overwrote sibling")
		}
	}
	for _, name := range []string{"middle", "FIRST"} {
		if err := New(opts...).SaveAgent(Agent{Name: name, Tool: "codex", Model: "small"}); err == nil {
			t.Fatal("reused historical address", name)
		}
	}
}

func TestMemberRenameBareFilename(t *testing.T) {
	opts := []Option{WithRoot(t.TempDir()), WithoutCloudOverlay(), WithBaselineFS(fstest.MapFS{"baseline/agents/first.yaml": &fstest.MapFile{Data: []byte("tool: codex\nmodel: small\n")}})}
	if err := New(opts...).RenameAgent(t.Context(), "first", "last"); err != nil {
		t.Fatal(err)
	}
	if a, ok := New(opts...).Agent("last"); !ok || a.ID != "first" {
		t.Fatal(a)
	}
}
func TestMemberRoster(t *testing.T) {
	opts := []Option{WithRoot(t.TempDir()), WithoutCloudOverlay()}
	c := New(opts...)
	for _, nick := range []string{"Bob", "Alice"} {
		if err := c.SaveAgent(Agent{Name: "member-" + nick, Nick: nick, Tool: "codex", Model: "one", Role: &AgentRole{Scope: "reviewer"}}); err != nil {
			t.Fatal(err)
		}
	}
	out, err := runCmd(t, NewAgentsCmd(opts...), "roster")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"Alice", "Bob"} {
		if !strings.Contains(out, name+" · reviewer · Codex") {
			t.Fatal(out)
		}
	}
}
