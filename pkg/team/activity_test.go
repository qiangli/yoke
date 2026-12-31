package team

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/room"
)

func TestTeamVisible(t *testing.T) {
	fixture(t)
	t.Setenv("BASHY_ROOM_DIR", t.TempDir())
	if err := fleet.New().SaveAgent(fleet.Agent{Name: "tm-lark", Nick: "Lark", Tool: "claude", Model: "m1"}); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(t.TempDir(), "capture")
	if err := os.WriteFile(log, []byte("checking files"), 0600); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	card := room.Card{ID: "oneshot-lark", Member: "Lark", PID: os.Getpid(), Mode: "oneshot", LogPath: log, Joined: now.Add(-time.Hour).Format(time.RFC3339), Task: "Sprint #27 · Check files", LaunchedBy: "Moss"}
	card.Sprint = room.TaskSprint(card.Task)
	if err := room.Join(card); err != nil {
		t.Fatal(err)
	}
	defer room.Leave(card.ID)
	rows, err := PeekMembers()
	if err != nil || len(rows) != 1 {
		t.Fatalf("%+v %v", rows, err)
	}
	m := rows[0]
	if !m.Working() || !m.OneShot || m.Sprint != 27 || m.Task != card.Task || m.Since.IsZero() || m.Starter != "Moss" || m.ReportsTo != "conductor:27" || m.Activity != "working" {
		t.Fatalf("%+v", m)
	}
	c, _ := room.PeekMember(card.ID)
	if !room.LocalOwner(c) {
		t.Skip("no local PID proof")
	}
	m.applyActivity(c, map[string]string{"Lark": "waiting_member"}, now)
	if m.Activity != "waiting_member" {
		t.Fatal(m.Activity)
	}
	m.applyActivity(c, nil, m.LastOutput.Add(QuietFor-time.Nanosecond))
	if m.Activity != "working" {
		t.Fatal(m.Activity)
	}
	m.applyActivity(c, nil, m.LastOutput.Add(QuietFor))
	if m.Activity != "quiet" {
		t.Fatal(m)
	}
	m.applyActivity(c, map[string]string{card.ID: "waiting_owner"}, now.Add(time.Hour))
	if m.Activity != "waiting_owner" {
		t.Fatal(m.Activity)
	}
	// A one-shot member's log is JSON event lines, not a terminal: help text
	// that looks like a question must never turn into "waits for you".
	if err := os.WriteFile(log, []byte("Continue? (y/n)"), 0600); err != nil {
		t.Fatal(err)
	}
	m.applyActivity(c, nil, now.Add(time.Hour))
	if m.Activity != "quiet" {
		t.Fatal(m.Activity)
	}
	lines, err := Reporting()
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range lines {
		if l.Kind == "worker" && l.Member == m.Name && l.ReportsTo == m.ReportsTo {
			return
		}
	}
	t.Fatalf("missing worker %+v", lines)
}

func TestTeamVisibleGroupWork(t *testing.T) {
	now := time.Now()
	old := Member{Name: "Lark", Session: "before", State: "live", Activity: "waiting_owner", Joined: now.Add(-time.Hour)}
	latest := Member{Name: "Lark", Session: "after", State: "live", Activity: "working", Joined: now}
	rows := GroupWork([]Member{{Name: "Free", State: "idle", Activity: "free"}, latest, old})
	if len(rows) != 2 || rows[0].Session != "before" || rows[0].Newest.Session != "after" || len(rows[0].Sessions) != 2 || len(rows[1].Sessions) != 0 {
		t.Fatal(rows)
	}
	// The turn that answers the person is newer, but takes no message. A member
	// with one-shots only keeps the newest of them.
	turn := Member{Name: "Lark", Session: "turn", State: "live", Activity: "working", OneShot: true, Joined: now.Add(time.Minute)}
	for _, order := range [][]Member{{turn, latest, old}, {old, latest, turn}, {latest, turn, old}} {
		if got := GroupWork(order)[0]; got.Newest.Session != "after" || len(got.Sessions) != 3 {
			t.Fatalf("chat would open %q", got.Newest.Session)
		}
	}
	stopped := Member{Name: "Lark", Session: "stopped", State: "live", Activity: "waiting_owner", Turn: &room.TurnStop{State: "limit"}, Joined: now.Add(time.Minute)}
	for _, order := range [][]Member{{stopped, latest, turn}, {turn, latest, stopped}} {
		if got := GroupWork(order)[0].Newest.Session; got != "after" {
			t.Fatalf("a stopped session wins: %q", got)
		}
	}
	first := turn
	first.Session, first.Joined = "first", now
	if got := GroupWork([]Member{first, turn})[0].Newest.Session; got != "turn" {
		t.Fatalf("one-shots only: %q", got)
	}
	if room.TaskTodo("Sprint 27 todo #108 garden") != "108" || room.TaskTodo("todo 1 todo 2") != "" || room.TaskSprint("Sprint 27 Sprint 28") != 0 {
		t.Fatal("ambiguous assignment")
	}
}
