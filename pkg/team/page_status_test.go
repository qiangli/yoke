package team

import (
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/role"
	"github.com/qiangli/yoke/pkg/room"
)

func TestPageManagerStatus(t *testing.T) {
	now := time.Unix(2000000000, 0)
	var counts StatusCounts
	for _, tc := range []struct {
		column, holder string
		beat           time.Time
		want           string
	}{
		{"backlog", "gita", now, "live"},
		{"doing", "rilke", now, "live"},
		{"doing", "", now, "unassigned"},
		{"doing", "gita", now.Add(-time.Minute), "stale"},
		{"doing", "gita", time.Time{}, "unknown"},
		{"done", "rilke", now, "ended"},
	} {
		seat := role.Seat{Holder: tc.holder, HeartbeatAt: tc.beat, TTL: time.Minute}
		got := ManagerStatus(tc.column, tc.holder, seat.Live(now))
		if got != tc.want {
			t.Errorf("%+v got %q", tc, got)
		}
		counts.AddSprint(tc.column, got)
	}
	if counts != (StatusCounts{Doing: 4, Managers: 2}) {
		t.Fatal(counts)
	}
}

func TestPageCardsActivity(t *testing.T) {
	t.Setenv("BASHY_FLEET_DIR", t.TempDir())
	now := time.Unix(2000000000, 0)
	cards := PageCards([]room.Card{
		{ID: "gita", Mode: "foreman"},
		{ID: "instance:pin", Nick: "gita"},
		{ID: "shell", Mode: "shell"},
		{ID: "child", Member: "gita", Mode: "oneshot", Task: "check"},
		{ID: "late", Mode: "external", LeaseUntil: now.Format(time.RFC3339)},
		{ID: "invalid", Mode: "external", LeaseUntil: "bad"},
		{ID: "active", Mode: "external", Nick: "javier", LeaseUntil: now.Add(time.Second).Format(time.RFC3339)},
	}, now)
	if got := CountCards(cards); got != (StatusCounts{Agents: 2, Sessions: 3}) {
		t.Fatal(got)
	}
	for i, want := range []string{"idle", "working", "working"} {
		if got := SessionActivity(cards[i], nil, now); got != want {
			t.Errorf("%s %s want %s", cards[i].ID, got, want)
		}
	}
}
