package weave

import (
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/principal"
)

func TestTodayWindowAttribution(t *testing.T) {
	t.Setenv("BASHY_HOME", t.TempDir())
	t.Setenv("BASHY_SPRINT_DIR", t.TempDir())
	dir, err := sprintStoreDir()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	session := &principal.Identity{Session: "ada", Tool: "fixture"}
	err = saveWeaveQueue(dir, &weaveQueue{Stories: []*weaveStory{{ID: 91, Title: "Orchard", UpdatedAt: now.Add(2 * time.Hour), Thread: []weaveComment{
		{At: now, Identity: session, Body: "status"},
		{At: now.Add(time.Hour), Author: "ada", Body: "unproven alias"},
		{At: now.Add(-time.Hour), Identity: session, Body: "older"},
	}}}})
	if err != nil {
		t.Fatal(err)
	}
	seats, err := sprintSeats(now)
	if err != nil || len(seats) != 1 || !seats[0].LastWrite["ada"].Equal(now) {
		t.Fatal(seats, err)
	}
	if !seats[0].Activity.Equal(now.Add(time.Hour)) {
		t.Fatalf("activity should use the latest thread entry, got %s", seats[0].Activity)
	}
}
