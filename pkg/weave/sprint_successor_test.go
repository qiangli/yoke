package weave

import (
	"path/filepath"
	"strings"
	"testing"

	todopkg "github.com/qiangli/yoke/pkg/todo"
)

func TestSprintEndSuccessor(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		args       []string
	}{
		{"default", todopkg.DefaultOwner, nil},
		{"named", "next-agent", []string{"--successor", "next-agent"}},
		{"unknown", "", []string{"--successor", "unknown-successor"}},
		{"retiring seat", "", []string{"--successor", "retiring-agent"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("USERPROFILE", home)
			t.Setenv("BASHY_AGENTIC", "")
			t.Setenv("WEAVE_CONDUCTOR", "retiring-agent")
			seedLiveAgent(t, "retiring-agent")
			seedAgent(t, "next-agent")
			root := mustStoryRoot(t)
			if out, code := runSprint(t, "add", "succession"); code != 0 {
				t.Fatal(out)
			}
			if out, code := runSprint(t, "start", "1", "--owner", "retiring-agent", "--for", "1h"); code != 0 {
				t.Fatal(out)
			}
			store := todopkg.RepoStore(root)
			it, err := todopkg.Add(store, "pending work", "", "p1", nil, "", "")
			if err != nil {
				t.Fatal(err)
			}
			args := append([]string{"end", "1"}, tc.args...)
			if tc.name == "named" {
				args = append(args, "--follow-up", it.ID)
			}
			out, code := runSprint(t, args...)
			q, err := loadWeaveQueue(filepath.Join(home, ".bashy", "sprint"))
			if err != nil {
				t.Fatal(err)
			}
			s := findWeaveStory(q, 1)
			if tc.want == "" {
				if code == 0 || !strings.Contains(out, "bashy agent list") || s.Column == "done" || s.Lease == nil || s.Successor != "" {
					t.Fatalf("invalid successor exit=%d sprint=%+v output=%s", code, s, out)
				}
				return
			}
			if code != 0 || s.Column != "done" || s.Lease != nil || s.Owner != "retiring-agent" || s.Successor != tc.want || !strings.Contains(s.Thread[len(s.Thread)-1].Body, "successor: "+tc.want) {
				t.Fatalf("exit=%d sprint=%+v output=%s", code, s, out)
			}
			follow, err := todopkg.ResolveRef(store, it.ID)
			if err != nil {
				t.Fatal(err)
			}
			if tc.name == "named" {
				if follow.Assignee != tc.want || !strings.Contains(out, it.ID) {
					t.Fatalf("follow-up owner=%q output=%s", follow.Assignee, out)
				}
			} else if follow.Assignee != "" {
				t.Fatalf("unlisted todo assigned to %s", follow.Assignee)
			}
		})
	}
}

func TestSprintEndFollowUpsRespectOwnership(t *testing.T) {
	store := todopkg.RepoStore(mustStoryRoot(t))
	s := &weaveStory{ID: 1, Owner: "retiring-agent"}
	first, err := todopkg.Add(store, "unassigned", "", "p1", nil, "", "")
	if err != nil {
		t.Fatal(err)
	}
	other, err := todopkg.Add(store, "in progress", "", "p1", nil, "", "")
	if err != nil {
		t.Fatal(err)
	}
	other.Assignee = "another-agent"
	if _, err := store.Save(other); err != nil {
		t.Fatal(err)
	}
	refs := []string{first.ID, other.ID}
	if _, err := assignSprintFollowUps(s, "next-agent", refs); err == nil || !strings.Contains(err.Error(), "another-agent") {
		t.Fatalf("expected ownership conflict, got %v", err)
	}
	current, err := todopkg.ResolveRef(store, first.ID)
	if err != nil {
		t.Fatal(err)
	}
	if current.Assignee != "" {
		t.Fatalf("partially transferred list to %s", current.Assignee)
	}
	other.Assignee = s.Owner
	other.Sprint = s.ID
	if _, err := store.Save(other); err != nil {
		t.Fatal(err)
	}
	if _, err := assignSprintFollowUps(s, "next-agent", refs); err == nil {
		t.Fatal("open story in ending sprint cannot become a follow-up")
	}
	other.Sprint = 0
	other.Status = todopkg.StatusDone
	if _, err := store.Save(other); err != nil {
		t.Fatal(err)
	}
	ids, err := assignSprintFollowUps(s, "next-agent", refs)
	if err != nil || len(ids) != 1 || ids[0] != first.ID {
		t.Fatalf("assigned %v, want only open follow-up: %v", ids, err)
	}
	current, err = todopkg.ResolveRef(store, other.ID)
	if err != nil {
		t.Fatal(err)
	}
	if current.Assignee != s.Owner {
		t.Fatal("closed item changed owner")
	}
}
