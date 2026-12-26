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
	err = saveWeaveQueue(dir, &weaveQueue{Stories: []*weaveStory{{ID: 91, Title: "Orchard", Thread: []weaveComment{
		{At: now, Identity: session, Body: "status"},
		{At: now.Add(-time.Hour), Identity: session, Body: "older"},
		{At: now.Add(time.Hour), Author: "ada", Body: "unproven alias"},
	}}}})
	if err != nil {
		t.Fatal(err)
	}
	seats, err := sprintSeats(now)
	if err != nil || len(seats) != 1 || !seats[0].LastWrite["ada"].Equal(now) {
		t.Fatal(seats, err)
	}
}
