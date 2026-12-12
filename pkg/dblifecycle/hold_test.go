package dblifecycle

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/dbstore"
	"github.com/qiangli/yoke/pkg/policy/coord"
	"github.com/qiangli/yoke/pkg/principal"
)

// A hold honours its wait when another holder has the target's claim: it
// queues and takes the claim once released, rather than refusing at once.
// The early refusal made yoke TestIndependentDocClientsBothModes/persistent
// flake under load ("hold did not become active"): the hold met a readiness
// probe's brief exclusive claim and exited claim_held.
func TestAcquireHoldWaitsForAnotherHoldersClaim(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("BASHY_COORD_DIR", filepath.Join(dir, "coord"))
	target := dbstore.Target{Engine: "bbolt", Mode: dbstore.Persistent, Path: filepath.Join(dir, "store.db")}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if _, err := (Service{}).Create(ctx, target, time.Second); err != nil {
		t.Fatalf("create: %v", err)
	}
	identity, err := dbstore.Resolve(target)
	if err != nil {
		t.Fatal(err)
	}
	kind, name := identity.ClaimUse()
	ref := coord.Ref{Kind: kind, Name: name}
	other := principal.Ref{Name: "other", Episode: "other-hold-wait-test", Host: coord.Self().Host}
	grant, err := coord.AcquireRef(ctx, coord.Request{Ref: ref, Holder: other, Mode: coord.ModeLease})
	if err != nil {
		t.Fatal(err)
	}
	released := make(chan error, 1)
	go func() {
		time.Sleep(300 * time.Millisecond)
		released <- coord.ReleaseRef(context.Background(), ref, other, grant.Epoch)
	}()
	holder := principal.Ref{Name: "holder", Episode: "holder-hold-wait-test", Host: coord.Self().Host}
	h, err := (Service{Holder: holder}).AcquireHold(ctx, target, 10*time.Second)
	if err != nil {
		t.Fatalf("hold with a 10s wait refused while another holder had the claim for 300ms: %v", err)
	}
	if err := <-released; err != nil {
		t.Fatal(err)
	}
	if err := h.Release(ctx, h.Epoch); err != nil {
		t.Fatal(err)
	}
}
