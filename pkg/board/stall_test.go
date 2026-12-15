package board

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	git "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/fleet/fleettest"
	"github.com/qiangli/yoke/pkg/room"
	"github.com/qiangli/yoke/pkg/weave"
)

func TestSessionStall(t *testing.T) {
	fleettest.Ring(t)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("BASHY_MB_DIR", t.TempDir())
	t.Setenv("BASHY_HOME", t.TempDir())
	t.Setenv("BASHY_ROOM_DIR", t.TempDir())
	t.Setenv("BASHY_STEWARD_DIR", t.TempDir())
	t.Setenv("BASHY_SESSION_STALL_AFTER", "")
	dir := t.TempDir()
	t.Setenv("BASHY_SPRINT_DIR", dir)
	if err := os.WriteFile(filepath.Join(dir, "queue.json"), []byte(`{"stories":[{"id":1,"column":"doing","reviewer":"claude-fable5"}]}`), 0600); err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	now := start.Add(10 * time.Minute)
	sprint := Sprint{ID: 1, Column: "doing", LeaseHolder: "manager", Reviewer: "claude-fable5"}
	card := room.Card{ID: "session-a", Nick: "manager", Joined: start.Format(time.RFC3339)}
	sample := func(state string, wakes int) {
		t.Helper()
		src := SourceFunc{SourceName: "fixture", Func: func(_ context.Context, b *Board, _ Options) error {
			b.GeneratedAt = now
			card.Updated = now.Format(time.RFC3339)
			b.dashboard.cards = []room.Card{card}
			b.Sprints = []Sprint{sprint}
			row := sessionsPanel().Build(b).Rows[0]
			if row[8] != state || state == "stalled" && (len(row) < 13 || row[12] != "601") {
				t.Errorf("want %s, got %v", state, row)
			}
			return nil
		}}
		cmd := gaugesCommand([]Source{src})
		cmd.SetOut(io.Discard)
		cmd.SetArgs([]string{"--json"})
		if err := cmd.Execute(); err != nil {
			t.Fatal(err)
		}
		posts, err := bus.Posts()
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, p := range posts {
			if p.To == "claude-fable5" && strings.Contains(p.Body, "session-a") && strings.Contains(p.Body, "bashy chat attach") {
				n++
			}
		}
		if n != wakes {
			t.Errorf("want %d wakes, got %d", wakes, n)
		}
	}
	sample("live", 0)
	now = now.Add(time.Second)
	sample("stalled", 1)
	sample("stalled", 1)
	sprint.thread = []weave.SprintThreadEntry{{Author: "manager", Kind: "progress", At: now}}
	sample("live", 1)
	now = now.Add(601 * time.Second)
	sample("stalled", 2)
	card.LogPath = filepath.Join(dir, "capture")
	if err := os.WriteFile(card.LogPath, []byte("progress"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(card.LogPath, now, now); err != nil {
		t.Fatal(err)
	}
	sample("live", 2)
}

func TestSessionStallCommit(t *testing.T) {
	t.Setenv("BASHY_SESSION_STALL_AFTER", "2m")
	dir := t.TempDir()
	repo, err := git.PlainInit(dir, false)
	if err != nil {
		t.Fatal(err)
	}
	wt, err := repo.Worktree()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	b := &Board{GeneratedAt: now, Sprints: []Sprint{{ID: 1, Column: "doing", LeaseHolder: "manager"}}}
	b.dashboard.cards = []room.Card{{ID: "manager", Cwd: dir, Joined: now.Add(-3 * time.Minute).Format(time.RFC3339)}}
	if row := sessionsPanel().Build(b).Rows[0]; row[8] != "stalled" {
		t.Fatal(row)
	}
	if _, err = wt.Commit("progress", &git.CommitOptions{Author: &object.Signature{Name: "worker", When: now}, AllowEmptyCommits: true}); err != nil {
		t.Fatal(err)
	}
	if row := sessionsPanel().Build(b).Rows[0]; row[8] != "live" || row[9] != now.Format(time.RFC3339) {
		t.Fatal(row)
	}
}
