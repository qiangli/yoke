package team

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/role"
	"github.com/qiangli/yoke/pkg/room"
	"github.com/qiangli/yoke/pkg/steward"
	"github.com/qiangli/yoke/pkg/teamrun"
)

func TestManagerCover(t *testing.T) {
	fixture(t)
	hostSeats = func(time.Time) (bus.HostRole, steward.Liveness, []steward.DeputyOccupancy) {
		return bus.HostRole{Label: "steward", Holder: "pat"}, steward.LivenessLive, nil
	}
	seat := role.SprintSeat{Number: 1014, Open: true, Holder: "alpha", Liveness: role.LivenessLive}
	original := seat
	var fault error
	role.SprintSeats = func(time.Time) ([]role.SprintSeat, error) { return []role.SprintSeat{seat}, fault }
	start := time.Now()
	tick := func(wall, awake time.Duration, count int) {
		t.Helper()
		e := observeManagers(start.Add(wall), time.Hour+awake, "olivia")
		if !errors.Is(e, fault) {
			t.Fatal(e)
		}
		posts, e := bus.Posts()
		if e != nil || len(posts) != count {
			t.Fatalf("at %v awake %v, got %v, %v", wall, awake, posts, e)
		}
		if count > 0 && (posts[0].To != "pat" || !strings.Contains(posts[0].Body, "1014") || !strings.Contains(posts[0].Body, "alpha")) {
			t.Fatal(posts)
		}
	}
	pause := func(on bool) {
		_, e := teamrun.Update(func(s *teamrun.State) error {
			s.Pauses = nil
			if on {
				s.Pauses = map[string]teamrun.PauseRequest{"one": {Name: "alpha", Ready: true}}
			}
			return nil
		})
		if e != nil {
			t.Fatal(e)
		}
	}
	tick(0, 0, 0)
	fault = errors.New("read failed")
	tick(time.Minute, time.Minute, 0)
	fault = nil
	tick(time.Hour, time.Hour, 0)
	pause(true)
	tick(time.Hour, time.Hour, 0)
	tick(2*time.Hour, time.Hour+29*time.Minute, 0)
	pause(false)
	tick(2*time.Hour, time.Hour+29*time.Minute, 0)
	pause(true)
	tick(2*time.Hour, time.Hour+30*time.Minute, 0)
	tick(2*time.Hour+10*time.Minute, time.Hour+40*time.Minute, 0)
	if e := teamrun.Pause("owner", "", start.Add(2*time.Hour+10*time.Minute)); e != nil {
		t.Fatal(e)
	}
	tick(3*time.Hour, 2*time.Hour+30*time.Minute, 0)
	if e := teamrun.Resume(); e != nil {
		t.Fatal(e)
	}
	tick(3*time.Hour, 2*time.Hour+30*time.Minute, 0)
	tick(4*time.Hour, 2*time.Hour+50*time.Minute-time.Second, 0)
	tick(4*time.Hour+time.Second, 2*time.Hour+50*time.Minute, 1)
	tick(5*time.Hour, 3*time.Hour, 1)
	if seat.Holder != original.Holder || seat.Liveness != original.Liveness {
		t.Fatal("lease changed")
	}
	pause(false)
	tick(6*time.Hour, 4*time.Hour, 1)
	pause(true)
	tick(7*time.Hour, 5*time.Hour, 1)
	seat.Holder = "beta"
	tick(8*time.Hour, 6*time.Hour, 1)
	seat.Holder = "alpha"
	tick(9*time.Hour, 7*time.Hour, 1)
	seat.Ended = true
	tick(10*time.Hour, 8*time.Hour, 1)
}

func TestBlockedCover(t *testing.T) {
	path := fixture(t)
	if e := os.MkdirAll(filepath.Dir(path), 0700); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(path, []byte(`{"assistant":"helper"}`), 0600); e != nil {
		t.Fatal(e)
	}
	role.SprintSeats = func(time.Time) ([]role.SprintSeat, error) {
		return []role.SprintSeat{{Number: 9, Open: true, Holder: "alpha", Liveness: role.LivenessLapsed}}, nil
	}
	now := time.Now()
	if e := observeManagers(now, time.Hour, "olivia"); e != nil {
		t.Fatal(e)
	}
	var wg sync.WaitGroup
	for range 3 {
		wg.Go(func() {
			if e := observeManagers(now.Add(time.Hour), 2*time.Hour, "olivia"); e != nil {
				t.Error(e)
			}
		})
	}
	wg.Wait()
	posts, e := bus.Posts()
	if e != nil || len(posts) != 1 || posts[0].To != "helper" {
		t.Fatal(posts, e)
	}
}

func TestCutOffManager(t *testing.T) {
	fixture(t)
	role.SprintSeats = func(time.Time) ([]role.SprintSeat, error) {
		return []role.SprintSeat{{Number: 9, Open: true, Holder: "alpha", Liveness: role.LivenessLive}}, nil
	}
	now := time.Now()
	lost := teamrun.Agent{Name: "alpha", ID: "cut", Start: "gone", PID: 99999999, Kind: "interactive"}
	if _, e := teamrun.Track(lost); e != nil {
		t.Fatal(e)
	}
	for _, awake := range []time.Duration{time.Hour, 2 * time.Hour} {
		if e := observeManagers(now, awake, "olivia"); e != nil {
			t.Fatal(e)
		}
	}
	posts, e := bus.Posts()
	if e != nil || len(posts) != 1 || posts[0].To != "olivia" {
		t.Fatal(posts, e)
	}
	teamrun.Forget(lost)
	if e := observeManagers(now, 3*time.Hour, "olivia"); e != nil {
		t.Fatal(e)
	}
	if s, e := teamrun.Load(); e != nil || len(s.Away) != 0 {
		t.Fatal(s, e)
	}
}

func TestManagerCoverAcrossStop(t *testing.T) {
	fixture(t)
	role.SprintSeats = func(time.Time) ([]role.SprintSeat, error) {
		return []role.SprintSeat{{Number: 9, Open: true, Holder: "alpha", Liveness: role.LivenessLapsed}}, nil
	}
	now := time.Now()
	tick := func(awake time.Duration, want int) {
		t.Helper()
		if e := observeManagers(now, awake, "olivia"); e != nil {
			t.Fatal(e)
		}
		posts, e := bus.Posts()
		if e != nil || len(posts) != want {
			t.Fatal(awake, posts, e)
		}
	}
	tick(time.Hour, 0)
	tick(time.Hour+20*time.Minute, 0)
	_, e := teamrun.Stop(t.Context(), nil, func() ([]teamrun.Agent, error) { return nil, nil }, teamrun.Options{Clock: func() time.Time { return now }, Sleep: func(d time.Duration) { now = now.Add(d) }})
	if e != nil {
		t.Fatal(e)
	}
	tick(4*time.Hour, 0)
	if _, e := teamrun.Open(); e != nil {
		t.Fatal(e)
	}
	tick(5*time.Hour, 0)
	tick(5*time.Hour+10*time.Minute-time.Second, 0)
	tick(5*time.Hour+10*time.Minute, 1)
}

func TestManagerPresence(t *testing.T) {
	for _, tc := range []struct {
		name                  string
		live, stopped, paused bool
		notices               int
	}{
		{"idle past lease", true, false, false, 0},
		{"reopened after stop", true, true, false, 0},
		{"lapsed without session", false, false, false, 1},
		{"stopped without session", false, true, false, 1},
		{"paused while open", true, false, true, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture(t)
			seat := role.SprintSeat{Number: 1014, Open: true, Holder: "alpha", Liveness: role.LivenessLapsed}
			if tc.stopped || tc.paused {
				seat.Liveness = role.LivenessLive
			}
			role.SprintSeats = func(time.Time) ([]role.SprintSeat, error) { return []role.SprintSeat{seat}, nil }
			if tc.live {
				joinOpenSession(t, "alpha")
			}
			_, err := teamrun.Update(func(s *teamrun.State) error {
				if tc.stopped {
					s.Named = priorStop("alpha")
				}
				if tc.paused {
					s.Pauses = map[string]teamrun.PauseRequest{"new-alpha": {Name: "alpha", ID: "new-alpha", Ready: true}}
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			now := time.Now()
			for _, elapsed := range []time.Duration{0, managerGrace, managerGrace + time.Minute} {
				if err := observeManagers(now.Add(elapsed), time.Hour+elapsed, "olivia"); err != nil {
					t.Fatal(err)
				}
			}
			posts, err := bus.Posts()
			if err != nil || len(posts) != tc.notices {
				t.Fatalf("got %d notices, want %d: %v", len(posts), tc.notices, err)
			}
			st, err := teamrun.Load()
			if err != nil || len(st.Away) != tc.notices {
				t.Fatal(st.Away, err)
			}
		})
	}
}
func joinOpenSession(t *testing.T, name string) {
	t.Helper()
	c := room.Card{ID: "new-" + name, Member: name, Mode: "interactive", PID: os.Getpid()}
	if err := room.Join(c); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { room.Leave(c.ID) })
}
func priorStop(name string) *teamrun.State {
	return &teamrun.State{State: teamrun.Stopped, Scoped: true, Agents: []teamrun.Agent{{ID: "old-" + name, Name: name, Kind: "interactive", State: teamrun.Ended}}}
}
func TestReopenedStewardReceivesQuestion(t *testing.T) {
	fixture(t)
	hostSeats = func(time.Time) (bus.HostRole, steward.Liveness, []steward.DeputyOccupancy) {
		return bus.HostRole{Label: "steward", Holder: "pat"}, steward.LivenessLive, nil
	}
	if _, err := teamrun.Update(func(s *teamrun.State) error { s.Named = priorStop("pat"); return nil }); err != nil {
		t.Fatal(err)
	}
	joinOpenSession(t, "pat")
	scope := RequestScope{At: "steward", Kind: "info", Delegate: "pat", Delegation: &Decisions{Kinds: []string{"info"}}}
	r, _, err := RouteRequest("", scope, time.Now())
	if err != nil || r.CurrentLink != "steward" || r.Holder != "pat" {
		t.Fatal(r, err)
	}
}

func TestManagerReopensBeforeNotice(t *testing.T) {
	fixture(t)
	role.SprintSeats = func(time.Time) ([]role.SprintSeat, error) {
		return []role.SprintSeat{{Number: 1014, Open: true, Holder: "alpha", Liveness: role.LivenessLive}}, nil
	}
	a := teamrun.ManagerAbsence{Holder: "alpha", Key: "prior", Elapsed: managerGrace}
	if _, err := teamrun.Update(func(s *teamrun.State) error {
		s.Named = priorStop("alpha")
		s.Away = map[int64]teamrun.ManagerAbsence{1014: a}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	joinOpenSession(t, "alpha")
	now := time.Now()
	if err := stepIn(1014, a, now, "olivia"); err != nil {
		t.Fatal(err)
	}
	if posts, err := bus.Posts(); err != nil || len(posts) != 0 {
		t.Fatal(posts, err)
	}
	scope := RequestScope{At: "conductor:1014", Sprint: "1014", Kind: "info"}
	if r, _, err := RouteRequest("", scope, now); err != nil || r.Holder != "alpha" {
		t.Fatal(r, err)
	}
}
