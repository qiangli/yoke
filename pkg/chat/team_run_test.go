package chat

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/teamrun"
)

func TestNoAgentStartsWhileStopped(t *testing.T) {
	t.Setenv("BASHY_HOME", t.TempDir())
	tries := map[string]func() error{
		"start":    func() error { _, err := Start(context.Background(), "nobody", SessionOptions{}); return err },
		"invoke":   func() error { _, err := Invoke(context.Background(), Options{Agent: "nobody"}, nil); return err },
		"interact": func() error { _, err := Interact(context.Background(), "nobody", InteractOptions{}); return err },
	}
	old := proveCaller
	t.Cleanup(func() { proveCaller = old })
	person := false
	proveCaller = func() (bus.ProvenCaller, error) { return bus.ProvenCaller{Person: person}, nil }
	check := func(want error) {
		t.Helper()
		for name, try := range tries {
			if err := try(); want != nil && !errors.Is(err, want) || want == nil && (errors.Is(err, teamrun.ErrDown) || errors.Is(err, teamrun.ErrPaused)) {
				t.Errorf("%s: %v, want %v", name, err, want)
			}
		}
	}
	check(nil)
	set := func(state string) {
		if _, err := teamrun.Update(func(s *teamrun.State) error { s.State = state; return nil }); err != nil {
			t.Fatal(err)
		}
	}
	for _, state := range []string{teamrun.Stopping, teamrun.Stopped} {
		set(state)
		check(teamrun.ErrDown)
	}
	person = true
	if err := tries["interact"](); errors.Is(err, teamrun.ErrDown) {
		t.Error("the person at a terminal is shut out")
	}
	person = false
	if _, err := teamrun.Open(); err != nil {
		t.Fatal(err)
	}
	check(nil)
	if err := teamrun.Pause("owner", "", time.Now()); err != nil {
		t.Fatal(err)
	}
	check(teamrun.ErrPaused)
}
