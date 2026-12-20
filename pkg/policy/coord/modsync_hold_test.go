package coord

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/gomod"
	"github.com/qiangli/yoke/pkg/principal"
)

// S936.3 with two holders on the real claim store.
func TestModSyncHoldTwoHolders(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "coord")
	t.Setenv("BASHY_COORD_DIR", dir)
	if gomod.SyncHold == nil {
		t.Fatal("coord did not register the mod sync hold")
	}
	const consumer = "github.com/qiangli/bashy"
	name := gomod.SyncHoldName(consumer)

	// Uncontended: acquired, then released.
	release, err := gomod.SyncHold(consumer, "/w/bashy", "mod sync: bump yoke")
	if err != nil || release == nil {
		t.Fatalf("uncontended hold: %v", err)
	}
	if c := liveResource(t, dir, name); c == nil || c.Holder.Name != Self().Name {
		t.Fatalf("hold not taken by self: %+v", c)
	}
	// 4: an independent consumer is not blocked by this hold.
	other, err := gomod.SyncHold("github.com/qiangli/outpost", "/w/outpost", "mod sync: bump yoke")
	if err != nil {
		t.Fatalf("independent consumer blocked: %v", err)
	}
	other()
	release()
	if c := liveResource(t, dir, name); c != nil {
		t.Fatalf("hold not released: %+v", c)
	}

	// 2: a rival holds it -> refused with holder and intent.
	rival := principal.Ref{Name: "rival-agent"}
	if _, err := AcquireResource(dir, name, rival, "bump bashy pin for 935", false); err != nil {
		t.Fatal(err)
	}
	if _, err := gomod.SyncHold(consumer, "/w/bashy", "mod sync: bump yoke"); err == nil ||
		!strings.Contains(err.Error(), "rival-agent") || !strings.Contains(err.Error(), "bump bashy pin for 935") {
		t.Fatalf("rival refusal = %v", err)
	}
	if c := liveResource(t, dir, name); c == nil || c.Holder.Name != "rival-agent" {
		t.Fatalf("rival's hold disturbed: %+v", c)
	}
	if err := ReleaseResource(dir, name, rival); err != nil {
		t.Fatal(err)
	}

	// 3: a hold the caller already took by hand survives the sync.
	if _, err := AcquireResource(dir, name, Self(), "manual pin bump", false); err != nil {
		t.Fatal(err)
	}
	release, err = gomod.SyncHold(consumer, "/w/bashy", "mod sync: bump yoke")
	if err != nil || release != nil {
		t.Fatalf("own hold: release=%v err=%v", release != nil, err)
	}
	if c := liveResource(t, dir, name); c == nil || c.Intent != "manual pin bump" {
		t.Fatalf("own hold changed: %+v", c)
	}
}

func liveResource(t *testing.T, dir, name string) *Claim {
	t.Helper()
	claims, err := List(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range claims {
		if c.Resource == name {
			return c
		}
	}
	return nil
}

// Supervisor finding on a0226034: a seat with the same name but another
// episode is a rival, not the caller, and must be refused, not bypassed.
func TestModSyncHoldSameNameOtherEpisodeIsRival(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "coord")
	t.Setenv("BASHY_COORD_DIR", dir)
	const consumer = "github.com/qiangli/bashy"
	name := gomod.SyncHoldName(consumer)
	self := Self()
	twin := self
	twin.Episode = self.Episode + "-other"
	if _, err := AcquireResource(dir, name, twin, "twin seat bump", false); err != nil {
		t.Fatal(err)
	}
	release, err := gomod.SyncHold(consumer, "/w/bashy", "mod sync: bump yoke")
	if err == nil {
		if release != nil {
			release()
		}
		t.Fatal("same name, other episode bypassed the rival's hold")
	}
	if c := liveResource(t, dir, name); c == nil || c.Holder.Episode != twin.Episode {
		t.Fatalf("rival hold disturbed: %+v", c)
	}
}

// Release is fenced: a hold that changed hands after we took it is not ours
// to drop.
func TestModSyncHoldReleaseIsFenced(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "coord")
	t.Setenv("BASHY_COORD_DIR", dir)
	const consumer = "github.com/qiangli/bashy"
	name := gomod.SyncHoldName(consumer)
	release, err := gomod.SyncHold(consumer, "/w/bashy", "mod sync: bump yoke")
	if err != nil || release == nil {
		t.Fatalf("hold: %v", err)
	}
	other := principal.Ref{Name: "successor"}
	if _, err := AcquireResource(dir, name, other, "took over", true); err != nil {
		t.Fatal(err)
	}
	release()
	if c := liveResource(t, dir, name); c == nil || c.Holder.Name != "successor" {
		t.Fatalf("stale release dropped the successor's hold: %+v", c)
	}
}
