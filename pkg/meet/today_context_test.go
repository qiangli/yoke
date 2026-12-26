package meet

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/role"
	"github.com/qiangli/yoke/pkg/room"
)

func TestTodayWindowShellContext(t *testing.T) {
	cards := windowFixture(t)
	// Reuse the fixture's processes as shell cards with a synthetic process tree.
	outer, inner := (*cards)[4], (*cards)[6]
	joined := time.Now().Add(-10 * time.Minute)
	shell := func(index int) room.Card {
		c := (*cards)[index]
		return room.Card{ID: fmt.Sprintf("shell:claude:%d", c.PID), Mode: "shell", Tool: "claude", PID: c.PID, HolderStart: c.HolderStart, Joined: joined.UTC().Format(time.RFC3339)}
	}
	child, stale, unrelated, foreign := shell(0), shell(2), shell(8), shell(10)
	stale.HolderStart = "old"
	*cards = []room.Card{outer, inner, child, stale, unrelated, foreign}
	oldParent, owner := bus.ParentProcess, todayLocalOwner
	t.Cleanup(func() { bus.ParentProcess, todayLocalOwner = oldParent, owner })
	todayLocalOwner = func(c room.Card) bool { return c.ID != foreign.ID && owner(c) }
	bus.ParentProcess = func(pid int) (int, bool) {
		switch pid {
		case child.PID, stale.PID, foreign.PID:
			return inner.PID, true
		case inner.PID:
			return outer.PID, true
		default:
			return 0, false
		}
	}
	role.SprintSeats = func(time.Time) ([]role.SprintSeat, error) {
		return []role.SprintSeat{
			{Number: 989, LastWrite: map[string]time.Time{child.ID: joined.Add(time.Minute)}},
			{Number: 990, Title: "Orchard", LastWrite: map[string]time.Time{child.ID: joined.Add(2 * time.Minute)}},
			{Number: 991, LastWrite: map[string]time.Time{stale.ID: joined.Add(3 * time.Minute), unrelated.ID: joined.Add(4 * time.Minute), foreign.ID: joined.Add(5 * time.Minute)}},
		}, nil
	}
	check := func(want string) {
		t.Helper()
		rows, err := TodaySeats()
		if err != nil || len(rows) != 3 {
			t.Fatal(rows, err)
		}
		for _, s := range rows[1:] {
			expected := "garden"
			if s.card.ID == inner.ID {
				expected = want
			}
			if !strings.HasPrefix(s.Context, expected+" · started ") || strings.Contains(s.ID, "shell:") {
				t.Errorf("%s got %q, want %q", s.ID, s.Context, expected)
			}
		}
	}
	check("Sprint 990 · Orchard")
	// A recycled PID can have the same shell address. Its predecessor's
	// comments must not become this launch's work.
	(*cards)[2].Joined = joined.Add(6 * time.Minute).UTC().Format(time.RFC3339)
	check("garden")
}

func TestTodayWindowSprintContext(t *testing.T) {
	cards := windowFixture(t)
	c := (*cards)[4]
	now := time.Now()
	board := []role.SprintSeat{}
	for i, n := range []int64{961, 987, 986, 995} {
		s := role.SprintSeat{Open: true, Number: n, Title: "Orchard", Reviewer: "judge", ReviewerSession: c.ID, ReviewerStart: c.HolderStart,
			LastWrite: map[string]time.Time{c.ID: now.Add(time.Duration(i-4) * time.Minute)}}
		if n == 987 {
			s.Holder = c.ID
		}
		if n == 995 {
			s.Ended = true
		}
		board = append(board, s)
	}
	role.SprintSeats = func(time.Time) ([]role.SprintSeat, error) { return board, nil }
	check := func(count int, want string) {
		t.Helper()
		rows, err := TodaySeats()
		if err != nil {
			t.Fatal(err)
		}
		seen := 0
		for _, s := range rows {
			if s.card.ID != c.ID {
				continue
			}
			seen++
			if !strings.HasPrefix(s.Context, want+" · started ") {
				t.Errorf("%s got %q, want %q", s.ID, s.Context, want)
			}
		}
		if seen != count {
			t.Fatalf("got %d seats, want %d", seen, count)
		}
	}
	check(4, "Sprints 986, 987, 961")
	board[0], board[2] = board[2], board[0]
	check(4, "Sprints 986, 987, 961")
	// Another writer added a comment on 961, leaving our own stamps
	// unchanged. Reorder by sprint activity, with newer numbers breaking ties.
	board[2].Activity = now
	check(4, "Sprints 961, 986, 987")
	board[1].Activity = now
	check(4, "Sprints 987, 961, 986")
	board = board[:1]
	check(1, "Sprint 986 · Orchard")
}

func TestTodayWindowStartDate(t *testing.T) {
	// Keep the fixture independent of midnight on the judge machine.
	now := time.Date(2026, 1, 1, 0, 30, 0, 0, time.Local)
	for _, tc := range []struct {
		age  time.Duration
		want string
	}{
		{10 * time.Minute, "started 00:20"},
		{5*time.Hour + 41*time.Minute, "started yesterday 18:49"},
		{25 * time.Hour, "started 2025-12-30 23:30"},
	} {
		c := room.Card{ID: "test", Tool: "claude", PID: 42, HolderStart: "1", CtlSock: "fixture", Joined: now.Add(-tc.age).UTC().Format(time.RFC3339)}
		rows := todayWindows([]TodaySeat{{ID: "assistant"}}, []room.Card{c}, nil, nil, "", now)
		if len(rows) != 2 {
			t.Fatal("missing test window")
		}
		if rows[1].Context != tc.want {
			t.Errorf("got %q, want %q", rows[1].Context, tc.want)
		}
	}
	// Crossing the clocks back can make yesterday more than 24 hours ago.
	zone, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	after := time.Date(2026, 11, 1, 23, 30, 0, 0, zone)
	before := time.Date(2026, 10, 31, 23, 45, 0, 0, zone)
	if got := windowStart(before.UTC(), after); got != "started yesterday 23:45" {
		t.Error(got)
	}
}
