package room

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/prune"
)

// Story 9b2455a99009 room fixture: three card files in a temp room —
// one dead and old, one dead but young, one live and old.
func writeRoomFixture(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("BASHY_ROOM_DIR", dir)
	members := filepath.Join(dir, "members")
	if err := os.MkdirAll(members, 0o755); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-30 * 24 * time.Hour).UTC().Format(time.RFC3339)
	young := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
	cards := []Card{
		{ID: "dead-old", PID: 999999, OwnerPID: 999999, Joined: old},
		{ID: "dead-young", PID: 999999, OwnerPID: 999999, Joined: young},
		{ID: "live-old", PID: os.Getpid(), OwnerPID: os.Getpid(), Joined: old},
	}
	for _, c := range cards {
		line, err := json.Marshal(c)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(members, c.ID+".json"), line, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return members
}

// Preview lists only the dead-and-old card; a live card and a young
// dead card are never candidates. Apply removes exactly the preview.
func TestRoomPrunePreviewAndApply(t *testing.T) {
	members := writeRoomFixture(t)
	p := &RoomPruner{}
	ctx := context.Background()

	items, err := p.DryRun(ctx, prune.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].ID != "dead-old" || items[0].Noun != "room" {
		t.Fatalf("candidates = %+v, want only dead-old", items)
	}
	// Preview removed nothing.
	for _, id := range []string{"dead-old", "dead-young", "live-old"} {
		if _, err := os.Stat(filepath.Join(members, id+".json")); err != nil {
			t.Fatalf("preview removed %s: %v", id, err)
		}
	}

	counts, err := p.Apply(ctx, items)
	if err != nil {
		t.Fatal(err)
	}
	if counts.Removed != 1 {
		t.Fatalf("removed = %d, want 1", counts.Removed)
	}
	if _, err := os.Stat(filepath.Join(members, "dead-old.json")); !os.IsNotExist(err) {
		t.Fatalf("dead-old still present: %v", err)
	}
	for _, id := range []string{"dead-young", "live-old"} {
		if _, err := os.Stat(filepath.Join(members, id+".json")); err != nil {
			t.Fatalf("apply removed %s: %v", id, err)
		}
	}

	// A wider window after the fact changes nothing already applied:
	// applying the same items again removes nothing more.
	if counts, err := p.Apply(ctx, items); err != nil || counts.Removed != 0 {
		t.Fatalf("second apply = %+v, %v", counts, err)
	}
}
