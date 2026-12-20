package gomod

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/qiangli/coreutils/pkg/weavecli"
)

// S936.3: mod sync holds the consumer from before the first write through
// the last, and a rival's hold refuses it before anything is written.
func TestSyncHoldsConsumerAroundWrites(t *testing.T) {
	root, ws := fixture(t)
	a := ws.Module(filepath.Join(root, "a"))
	var events []string
	prev := SyncHold
	t.Cleanup(func() { SyncHold = prev })
	SyncHold = func(modulePath, dir, intent string) (func(), error) {
		events = append(events, "hold "+modulePath)
		if !strings.Contains(intent, "mod sync") || dir != a.Dir {
			t.Errorf("hold intent %q dir %s", intent, dir)
		}
		return func() { events = append(events, "release") }, nil
	}
	run := func(_ context.Context, _ string, _ []string, args ...string) ([]byte, error) {
		events = append(events, "go "+args[0])
		return nil, nil
	}
	// 1 + 3 (success): hold first, every write inside, release last.
	if _, err := ws.Sync(context.Background(), a, nil, fakeGit(root), run); err != nil {
		t.Fatal(err)
	}
	if len(events) < 3 || events[0] != "hold "+a.Path || events[len(events)-1] != "release" {
		t.Fatalf("events %q", events)
	}
	// 3 (error): a failing write still releases.
	events = nil
	fail := func(_ context.Context, _ string, _ []string, args ...string) ([]byte, error) {
		events = append(events, "go "+args[0])
		return nil, errors.New("go " + args[0] + " failed")
	}
	if _, err := ws.Sync(context.Background(), a, nil, fakeGit(root), fail); err == nil {
		t.Fatal("want the go failure")
	}
	if events[0] != "hold "+a.Path || events[len(events)-1] != "release" {
		t.Fatalf("error path events %q", events)
	}
	// 4: nothing stale takes no hold.
	events = nil
	if _, err := ws.Sync(context.Background(), a, []string{"c"}, fakeGit(root), run); err != nil || events != nil {
		t.Fatalf("uncontended no-op took a hold: %q %v", events, err)
	}
	// 2: a rival's hold refuses before any write, nonzero, with the next command.
	events = nil
	SyncHold = func(string, string, string) (func(), error) {
		return nil, errors.New(`rival already holds name:mod-sync@example.com/a on this host (bump bashy pin)`)
	}
	_, err := ws.Sync(context.Background(), a, nil, fakeGit(root), run)
	var e *Error
	if !errors.As(err, &e) || e.Code != weavecli.ExitPrecondFail {
		t.Fatalf("refusal = %v, want a precondition failure", err)
	}
	for _, want := range []string{"rival", "bump bashy pin", "Nothing was changed", "bashy claim show mod-sync@" + a.Path, "bashy mod sync " + a.Dir} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("refusal lacks %q:\n%s", want, err)
		}
	}
	if events != nil {
		t.Fatalf("refused sync still wrote: %q", events)
	}
}
